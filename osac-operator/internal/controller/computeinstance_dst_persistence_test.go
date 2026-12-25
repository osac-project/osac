/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var (
	errDSTWriteRejected = errors.New("simulated write rejected before commit")
	errDSTResponseLost  = errors.New("simulated response lost after commit")
)

type dstWriteMode string

const (
	dstReject       dstWriteMode = "reject"
	dstConflict     dstWriteMode = "conflict"
	dstLoseResponse dstWriteMode = "lose-response"
)

type dstWriteFault struct {
	name    string
	status  bool
	mode    dstWriteMode
	matches func(*v1alpha1.ComputeInstance) bool
	check   func(before, after *v1alpha1.ComputeInstance, err error)
}

// dstPersistence decorates just the writes used by the lifecycle. The fake
// store continues to own resource versions, status and finalizer semantics.
type dstPersistence struct {
	client.Client
	fault          *dstWriteFault
	afterCommit    func(before, after *v1alpha1.ComputeInstance)
	cachedInstance *v1alpha1.ComputeInstance
	record         func(string, ...any)
}

func (p *dstPersistence) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if ci, ok := obj.(*v1alpha1.ComputeInstance); ok && p.cachedInstance != nil &&
		key == client.ObjectKeyFromObject(p.cachedInstance) {
		*ci = *p.cachedInstance.DeepCopy()
		p.cachedInstance = nil
		p.record("served stale ComputeInstance uid=%s rv=%s", ci.UID, ci.ResourceVersion)
		return nil
	}
	return p.Client.Get(ctx, key, obj, opts...)
}

func (p *dstPersistence) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	return p.write(ctx, obj, false, func(obj client.Object) error {
		return p.Client.Update(ctx, obj, opts...)
	})
}

func (p *dstPersistence) Status() client.SubResourceWriter {
	return dstStatusWriter{SubResourceWriter: p.Client.Status(), persistence: p}
}

type dstStatusWriter struct {
	client.SubResourceWriter
	persistence *dstPersistence
}

func (w dstStatusWriter) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	return w.persistence.write(ctx, obj, true, func(obj client.Object) error {
		return w.SubResourceWriter.Update(ctx, obj, opts...)
	})
}

func (p *dstPersistence) current(ctx context.Context, key client.ObjectKey) (*v1alpha1.ComputeInstance, error) {
	current := &v1alpha1.ComputeInstance{}
	err := p.Client.Get(ctx, key, current)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return current, err
}

func (p *dstPersistence) write(ctx context.Context, obj client.Object, status bool, commit func(client.Object) error) error {
	ci, isCI := obj.(*v1alpha1.ComputeInstance)
	if !isCI {
		return commit(obj)
	}
	key := client.ObjectKeyFromObject(ci)
	current, err := p.current(ctx, key)
	if err != nil {
		return err
	}
	// Fake clients may reuse versions across same-name replacements. Reject
	// writes to a different incarnation even if the model's versions collide.
	if current != nil && current.UID != ci.UID {
		return apierrors.NewConflict(v1alpha1.GroupVersion.WithResource("computeinstances").GroupResource(),
			ci.Name, errors.New("ComputeInstance incarnation changed"))
	}
	fault := p.fault
	if fault == nil || fault.status != status || !fault.matches(ci) {
		err := commit(obj)
		if err == nil && p.afterCommit != nil {
			p.afterCommit(current, ci)
		}
		return err
	}
	p.fault = nil
	p.record("write-fault=%s mode=%s rv=%s", fault.name, fault.mode, ci.ResourceVersion)
	switch fault.mode {
	case dstReject:
		err = errDSTWriteRejected
	case dstConflict:
		// A separate writer wins against the version read by the reconciler.
		winner := current.DeepCopy()
		annotations := winner.GetAnnotations()
		if annotations == nil {
			annotations = make(map[string]string)
		}
		annotations["dst.test/concurrent-write"] = fault.name
		winner.SetAnnotations(annotations)
		if err := p.Client.Update(ctx, winner); err != nil {
			return fmt.Errorf("persist competing write: %w", err)
		}
		err = commit(obj)
	case dstLoseResponse:
		// Commit a copy so the caller receives neither the new version nor the
		// rest of the server response.
		err = commit(ci.DeepCopy())
		if err == nil {
			err = errDSTResponseLost
		}
	}
	after, readErr := p.current(ctx, key)
	if readErr != nil {
		return readErr
	}
	fault.check(current, after, err)
	return err
}
