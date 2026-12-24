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

package networktask

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// Annotations of the physical-attachment Lease: the task that holds the slot
// (contract §4.7 Concurrency). holderIdentity is the AAP job label.
const (
	leaseResourceIDAnnotation  = "osac.openshift.io/resource-id"
	leaseResourceUIDAnnotation = "osac.openshift.io/resource-uid"
	leaseTaskAnnotation        = "osac.openshift.io/task"
	leaseAttemptAnnotation     = "osac.openshift.io/attempt"
	leaseJobIDAnnotation       = "osac.openshift.io/job-id"
)

// physicalReservation is how long a Lease blocks other tasks while its
// holder has no Running entry yet: the time between taking the Lease and
// writing the entry. Afterwards the Running entry holds the slot, however long
// the job runs, and a Lease whose holder does not run can be taken over.
const physicalReservation = time.Minute

// messageSlotLost is the failure of an attempt that another task overtook: it
// launched no job and is retried.
const messageSlotLost = "another attachment took the physical-attachment slot before the job was launched"

// PhysicalLeaseName is the Lease of a Fabric Manager's physical-attachment slot.
func PhysicalLeaseName(fabricManager string) string {
	// A manager name may hold capitals and underscores, an object name may not.
	return "osac-physical-attachment-" + strings.ReplaceAll(strings.ToLower(fabricManager), "_", "-")
}

func isPhysicalTask(task string) bool {
	return task == ApplyNetworkAttachment || task == DeleteNetworkAttachment
}

// takePhysicalSlot reserves the physical-attachment slot of the request's
// Fabric Manager for attempt: at most one physical apply or delete job of a
// manager runs at a time, because each rewrites port lists that all hosts
// share. It returns false while another attachment holds the slot.
//
// The Lease is read before the attachments are listed and written with its
// resourceVersion, so a holder that takes the slot in between causes a
// conflict. The Running entries decide whether a holder still runs: this also
// covers a Lease that was not released (a crash) and a job started by an
// operator version without the Lease.
//
// A holder that outlived its reservation may still record its Running entry.
// It then checks the Lease before it launches (keepsPhysicalSlot), and a task
// that took over the Lease lists the entries once more: whichever acts second
// sees the other one.
func (e *Engine) takePhysicalSlot(ctx context.Context, obj v1alpha1.NetworkTaskObject, req Request, attempt int32) (bool, error) {
	// The cache answers most waits; a stale one only delays by a retry.
	if held, err := e.physicalSlotHeld(ctx, e.client, obj, req, ""); held || err != nil {
		return false, err
	}
	lease, err := e.readPhysicalLease(ctx, obj, req)
	if err != nil {
		return false, err
	}
	takeover := lease != nil && leaseHeld(lease) && !leaseHeldBy(lease, obj.GetUID())
	reservedBy := ""
	if takeover && lease.Spec.RenewTime != nil &&
		e.clock.Now().Before(lease.Spec.RenewTime.Add(physicalReservation)) {
		reservedBy = lease.Annotations[leaseResourceUIDAnnotation]
	}
	if held, err := e.physicalSlotHeld(ctx, e.apiReader, obj, req, reservedBy); held || err != nil {
		return false, err
	}
	err = e.writePhysicalLease(ctx, obj, req, lease, attempt, "")
	if apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
		return false, nil // another task took the slot first
	}
	if err != nil || !takeover {
		return err == nil, err
	}
	held, err := e.physicalSlotHeld(ctx, e.apiReader, obj, req, "")
	if held || err != nil {
		e.releasePhysicalSlot(ctx, obj, req)
		return false, err
	}
	return true, nil
}

// keepsPhysicalSlot reports whether obj still holds the Lease.
func (e *Engine) keepsPhysicalSlot(ctx context.Context, obj v1alpha1.NetworkTaskObject, req Request) (bool, error) {
	lease, err := e.readPhysicalLease(ctx, obj, req)
	return err == nil && lease != nil && leaseHeldBy(lease, obj.GetUID()), err
}

// physicalSlotHeld reports whether another attachment runs a physical task of
// the Fabric Manager, or is reservedBy, the UID of a fresh Lease's holder.
func (e *Engine) physicalSlotHeld(ctx context.Context, reader client.Reader, obj v1alpha1.NetworkTaskObject, req Request, reservedBy string) (bool, error) {
	list := &v1alpha1.NetworkAttachmentList{}
	if err := reader.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		return false, fmt.Errorf("listing NetworkAttachments for the physical slot: %w", err)
	}
	for i := range list.Items {
		other := &list.Items[i]
		if other.UID == obj.GetUID() {
			continue
		}
		if runsPhysicalTask(other, req.ManagerRef.Name) || (reservedBy != "" && string(other.UID) == reservedBy) {
			ctrllog.FromContext(ctx).Info("Waiting for the physical-attachment slot",
				"fabricManager", req.ManagerRef.Name, "holder", other.Name)
			return true, nil
		}
	}
	return false, nil
}

func runsPhysicalTask(na *v1alpha1.NetworkAttachment, fabricManager string) bool {
	ref := ManagerRef(na.Status.NetworkManagers, v1alpha1.NetworkJobManagerFabric)
	if na.Spec.Interface.Type != v1alpha1.NetworkInterfacePhysical || ref == nil || ref.Name != fabricManager {
		return false
	}
	for _, job := range na.Status.Jobs {
		if job.Manager == v1alpha1.NetworkJobManagerFabric && isPhysicalTask(job.Task) && job.State == v1alpha1.NetworkJobStateRunning {
			return true
		}
	}
	return false
}

// syncPhysicalSlot follows a persisted entry: it records the job ID of a
// Running one in the Lease and releases the Lease of any other. An error is
// only logged, because takePhysicalSlot does not depend on this write.
func (e *Engine) syncPhysicalSlot(ctx context.Context, obj v1alpha1.NetworkTaskObject, req Request) {
	entry := FindJob(obj.GetNetworkJobs(), req.Task, req.Manager)
	if entry == nil || entry.State != v1alpha1.NetworkJobStateRunning {
		e.releasePhysicalSlot(ctx, obj, req)
		return
	}
	lease, err := e.readPhysicalLease(ctx, obj, req)
	stale := func() bool {
		return leaseHeldBy(lease, obj.GetUID()) && (lease.Annotations[leaseJobIDAnnotation] != entry.JobID ||
			lease.Annotations[leaseAttemptAnnotation] != strconv.Itoa(int(entry.Attempt)))
	}
	if err == nil && (lease == nil || !leaseHeld(lease) || stale()) {
		err = e.writePhysicalLease(ctx, obj, req, lease, entry.Attempt, entry.JobID)
	}
	if err != nil {
		ctrllog.FromContext(ctx).Error(err, "Failed to update the physical-attachment Lease", "lease", PhysicalLeaseName(req.ManagerRef.Name))
	}
}

// releasePhysicalSlot releases the Lease if obj holds it.
func (e *Engine) releasePhysicalSlot(ctx context.Context, obj v1alpha1.NetworkTaskObject, req Request) {
	lease, err := e.readPhysicalLease(ctx, obj, req)
	if err == nil && lease != nil && leaseHeldBy(lease, obj.GetUID()) {
		err = e.clearPhysicalLease(ctx, lease)
	}
	if err != nil {
		ctrllog.FromContext(ctx).Error(err, "Failed to release the physical-attachment Lease", "lease", PhysicalLeaseName(req.ManagerRef.Name))
	}
}

// readPhysicalLease reads the Lease from the API server, or returns nil.
func (e *Engine) readPhysicalLease(ctx context.Context, obj v1alpha1.NetworkTaskObject, req Request) (*coordinationv1.Lease, error) {
	lease := &coordinationv1.Lease{}
	key := client.ObjectKey{Namespace: obj.GetNamespace(), Name: PhysicalLeaseName(req.ManagerRef.Name)}
	if err := e.apiReader.Get(ctx, key, lease); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading Lease %s: %w", key.Name, err)
	}
	return lease, nil
}

// writePhysicalLease records obj as the holder, creating the Lease when current is nil.
func (e *Engine) writePhysicalLease(ctx context.Context, obj v1alpha1.NetworkTaskObject, req Request, current *coordinationv1.Lease, attempt int32, jobID string) error {
	lease := current
	if lease == nil {
		lease = &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{
			Namespace: obj.GetNamespace(), Name: PhysicalLeaseName(req.ManagerRef.Name),
		}}
	}
	lease.Spec.HolderIdentity = ptr.To(e.label(obj, req, attempt))
	lease.Spec.RenewTime = ptr.To(metav1.NewMicroTime(e.clock.Now()))
	if lease.Annotations == nil {
		lease.Annotations = map[string]string{}
	}
	lease.Annotations[leaseResourceIDAnnotation] = req.apiID(obj)
	lease.Annotations[leaseResourceUIDAnnotation] = string(obj.GetUID())
	lease.Annotations[leaseTaskAnnotation] = req.Task
	lease.Annotations[leaseAttemptAnnotation] = strconv.Itoa(int(attempt))
	lease.Annotations[leaseJobIDAnnotation] = jobID
	if current == nil {
		return e.client.Create(ctx, lease)
	}
	return e.client.Update(ctx, lease)
}

// clearPhysicalLease releases the Lease; its resourceVersion keeps a newer holder.
func (e *Engine) clearPhysicalLease(ctx context.Context, lease *coordinationv1.Lease) error {
	lease.Spec.HolderIdentity = nil
	lease.Spec.RenewTime = nil
	for _, key := range []string{leaseResourceIDAnnotation, leaseResourceUIDAnnotation, leaseTaskAnnotation,
		leaseAttemptAnnotation, leaseJobIDAnnotation} {
		delete(lease.Annotations, key)
	}
	return e.client.Update(ctx, lease)
}

func leaseHeld(lease *coordinationv1.Lease) bool {
	return ptr.Deref(lease.Spec.HolderIdentity, "") != ""
}

func leaseHeldBy(lease *coordinationv1.Lease, uid types.UID) bool {
	return leaseHeld(lease) && lease.Annotations[leaseResourceUIDAnnotation] == string(uid)
}
