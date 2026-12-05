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
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

type dstOwner struct {
	apiID  string
	uid    types.UID
	tenant string
}

type dstAcceptedOperation struct {
	id      int
	owner   dstOwner
	creates bool
}

type dstCreatedResource struct {
	owner  dstOwner
	object client.Object
}

// The operation and effect receipts are separate from the provider's active
// job map, cleanup targets, and CR status. Terminal and removal events update
// separate indexes without altering the original receipts.
type dstOwnershipEvidence struct {
	accepted  []dstAcceptedOperation
	settled   map[int]bool
	created   []dstCreatedResource
	removed   map[types.UID]bool
	sentinels []client.Object
}

type dstViolationKind string

const (
	dstLifecycleViolation dstViolationKind = "lifecycle invariant"
	dstModelViolation     dstViolationKind = "provider model"
)

type dstViolation struct {
	kind    dstViolationKind
	message string
}

func (v *dstViolation) Error() string { return string(v.kind) + ": " + v.message }

func dstViolationf(kind dstViolationKind, format string, args ...any) error {
	return &dstViolation{kind: kind, message: fmt.Sprintf(format, args...)}
}

func dstSentinelMeta(name string, uid types.UID) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Namespace: "dst-other-tenant", Name: name, UID: uid,
		Labels:      map[string]string{computeInstanceIDVMLabel: dstAPIID},
		Annotations: map[string]string{osacTenantKey: "dst-other-tenant"},
	}
}

func (s *dstSimulation) checkOwnership(ci *v1alpha1.ComputeInstance) error {
	for _, sentinel := range s.evidence.sentinels {
		current := sentinel.DeepCopyObject().(client.Object)
		key := client.ObjectKeyFromObject(sentinel)
		err := s.store.Get(s.ctx, key, current)
		if err != nil && !apierrors.IsNotFound(err) {
			return dstViolationf(dstModelViolation, "read sentinel %s: %v", key, err)
		}
		if err != nil || !equality.Semantic.DeepEqual(current, sentinel) {
			return dstViolationf(dstLifecycleViolation, "unrelated tenant sentinel changed: %T %s", sentinel, key)
		}
	}

	for _, accepted := range s.evidence.accepted {
		if !accepted.creates || s.evidence.settled[accepted.id] {
			continue
		}
		active := s.aap.operations[accepted.id]
		if active == nil || !active.canCreate || active.owner != accepted.owner {
			return dstViolationf(dstModelViolation, "accepted create-capable job missing from provider accounting: %d", accepted.id)
		}
		if !dstOwnerHasFinalizer(ci, accepted.owner) {
			return dstViolationf(dstLifecycleViolation, "cleanup finalizer removed with live provisioning or resources: job=%d owner=%s uid=%s",
				accepted.id, accepted.owner.apiID, accepted.owner.uid)
		}
	}

	activeResources := make(map[types.UID]bool, len(s.resources))
	for _, resource := range s.resources {
		activeResources[resource.GetUID()] = true
	}
	for _, receipt := range s.evidence.created {
		current := receipt.object.DeepCopyObject().(client.Object)
		key := client.ObjectKeyFromObject(receipt.object)
		err := s.store.Get(s.ctx, key, current)
		if err != nil && !apierrors.IsNotFound(err) {
			return dstViolationf(dstModelViolation, "read provider resource %s: %v", key, err)
		}
		if s.evidence.removed[receipt.object.GetUID()] {
			if err == nil && current.GetUID() == receipt.object.GetUID() {
				return dstViolationf(dstModelViolation, "provider reported removal but resource remains: %T %s uid=%s",
					receipt.object, key, receipt.object.GetUID())
			}
			continue
		}
		if err != nil || current.GetUID() != receipt.object.GetUID() ||
			current.GetLabels()[computeInstanceIDVMLabel] != receipt.owner.apiID ||
			current.GetAnnotations()[osacTenantKey] != receipt.owner.tenant {
			return dstViolationf(dstLifecycleViolation, "provider resource changed outside its owner's effects: %T %s uid=%s owner=%s",
				receipt.object, key, receipt.object.GetUID(), receipt.owner.apiID)
		}
		if !activeResources[receipt.object.GetUID()] {
			return dstViolationf(dstModelViolation, "live provider resource missing from cleanup accounting: %T %s uid=%s",
				receipt.object, key, receipt.object.GetUID())
		}
		if !dstOwnerHasFinalizer(ci, receipt.owner) {
			return dstViolationf(dstLifecycleViolation, "cleanup finalizer removed with live provisioning or resources: %T %s uid=%s owner=%s",
				receipt.object, key, receipt.object.GetUID(), receipt.owner.apiID)
		}
		delete(activeResources, receipt.object.GetUID())
	}
	if len(activeResources) != 0 {
		return dstViolationf(dstModelViolation, "cleanup accounting contains resources with no corresponding provider receipts")
	}
	return nil
}

func dstOwnerHasFinalizer(ci *v1alpha1.ComputeInstance, owner dstOwner) bool {
	return ci != nil && ci.UID == owner.uid && ci.Labels[osacComputeInstanceIDLabel] == owner.apiID &&
		ci.Annotations[osacTenantKey] == owner.tenant && controllerutil.ContainsFinalizer(ci, osacComputeInstanceFinalizer)
}
