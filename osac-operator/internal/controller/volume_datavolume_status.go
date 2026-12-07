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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// dataVolumeObservationInterval is the safety-net requeue for a
// ComputeInstance-owned volume that has not reached a terminal phase: the
// DataVolume watch accelerates observation, but a volume must converge on
// this interval alone when the watch is not registered.
const dataVolumeObservationInterval = 30 * time.Second

// dataVolumeStorageVolumeIDAnnotation identifies the fulfillment Volume that
// owns a DataVolume. A DataVolume carrying a different volume's annotation is
// foreign storage: its state must never be mapped onto this Volume.
const dataVolumeStorageVolumeIDAnnotation = "osac.openshift.io/storage-volume-id"

// Reasons for the DataVolumeProvisioned condition. The create path owns
// Created/Adopted when it distinguishes a fresh create from adopting an
// existing disk; the observation path defaults to Created and never
// downgrades an already-True condition.
const (
	dataVolumeReasonCreated      = "Created"
	dataVolumeReasonAdopted      = "Adopted"
	dataVolumeReasonCreateFailed = "CreateFailed"
	dataVolumeReasonDeleting     = "Deleting"
)

// dataVolumePhaseToVolumePhase maps a CDI DataVolume phase to a Volume CR
// phase. The boolean reports whether the phase is in the mapped table; false
// means the caller should surface the raw phase name so an unmapped phase
// cannot stall or fail the volume silently.
func dataVolumePhaseToVolumePhase(phase cdiv1.DataVolumePhase) (v1alpha1.VolumePhaseType, bool) {
	switch phase {
	case cdiv1.Succeeded:
		return v1alpha1.VolumePhaseReady, true
	case cdiv1.Failed:
		return v1alpha1.VolumePhaseFailed, true
	case cdiv1.Pending, cdiv1.PVCBound, cdiv1.ImportScheduled, cdiv1.ImportInProgress, cdiv1.WaitForFirstConsumer:
		return v1alpha1.VolumePhaseProgressing, true
	default:
		return v1alpha1.VolumePhaseProgressing, false
	}
}

// dataVolumeDetail returns the DataVolume condition detail that explains
// the disk's current state, joined as "<reason>: <message>" with empty
// parts omitted. CDI writes the Bound condition before Ready and Running,
// so slice order cannot decide: a successful binding's message must not
// mask the import error a False condition carries, and while an import
// runs, Running's progress is more informative than Bound's binding note.
// While the volume is CREATING the detail is informational only; on a
// failed import it is the authoritative failure reason.
func dataVolumeDetail(dv *cdiv1.DataVolume) string {
	var running, other string
	for i := range dv.Status.Conditions {
		condition := &dv.Status.Conditions[i]
		detail := conditionDetail(condition)
		if detail == "" {
			continue
		}
		switch {
		case condition.Status == corev1.ConditionFalse:
			return detail
		case condition.Type == cdiv1.DataVolumeRunning && running == "":
			running = detail
		case other == "":
			other = detail
		}
	}
	if running != "" {
		return running
	}
	return other
}

// conditionDetail joins a DataVolume condition's reason and message,
// omitting empty parts.
func conditionDetail(condition *cdiv1.DataVolumeCondition) string {
	reason := strings.TrimSpace(condition.Reason)
	message := strings.TrimSpace(condition.Message)
	switch {
	case reason != "" && message != "":
		return reason + ": " + message
	case reason != "":
		return reason
	case message != "":
		return message
	}
	return ""
}

// dataVolumeNameForVolume derives the DataVolume name for a
// ComputeInstance-owned volume.
func dataVolumeNameForVolume(vol *v1alpha1.Volume) string {
	return "ci-" + vol.Spec.ComputeInstance.ID + "-" + vol.Spec.DiskKey
}

// applyDataVolumeStatus maps the DataVolume's observed state onto the Volume
// CR status: the phase (stamping StateTransitionTime on change) and the
// DataVolumeProvisioned condition, whose message carries the DataVolume
// condition detail or, for an unmapped phase, the raw phase name. A failed
// import does not flip the condition to False — the disk exists, so the
// condition reports the provisioned object while the phase reports the
// import outcome. The mapping is level-triggered: a phase improvement on a
// later pass overwrites an earlier failure. Returns whether the status
// changed.
func applyDataVolumeStatus(vol *v1alpha1.Volume, dv *cdiv1.DataVolume) bool {
	changed := false

	phase, listed := dataVolumePhaseToVolumePhase(dv.Status.Phase)
	if vol.Status.Phase != phase {
		vol.Status.Phase = phase
		now := metav1.Now()
		vol.Status.StateTransitionTime = &now
		changed = true
	}

	message := dataVolumeDetail(dv)
	if !listed {
		message = fmt.Sprintf("DataVolume phase %s", dv.Status.Phase)
	}

	condition := apimeta.FindStatusCondition(vol.Status.Conditions, string(v1alpha1.VolumeConditionDataVolumeProvisioned))
	switch {
	case condition == nil:
		setDataVolumeProvisionedCondition(&vol.Status.Conditions, metav1.ConditionTrue, dataVolumeReasonCreated, message)
		changed = true
	case condition.Status != metav1.ConditionTrue:
		setDataVolumeProvisionedCondition(&vol.Status.Conditions, metav1.ConditionTrue, dataVolumeReasonCreated, message)
		changed = true
	case condition.Message != message:
		condition.Message = message
		changed = true
	}

	return changed
}

// setDataVolumeProvisionedCondition upserts the DataVolumeProvisioned
// condition. SetStatusCondition preserves LastTransitionTime when the status
// is unchanged, and always updates Reason and Message so the latest
// DataVolume detail is reflected.
func setDataVolumeProvisionedCondition(conditions *[]metav1.Condition, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(conditions, metav1.Condition{
		Type:    string(v1alpha1.VolumeConditionDataVolumeProvisioned),
		Status:  status,
		Reason:  reason,
		Message: message,
	})
}

// observeOwnedVolume drives the ComputeInstance-owned branch of the Volume
// reconcile: it stamps Progressing on pickup (the signal the feedback bridge
// persists as PENDING → CREATING) and maps the DataVolume's observed state
// onto the CR. A DataVolume that does not exist yet, or that belongs to
// another volume, leaves the volume Progressing — provisioning is the create
// path's responsibility and a missing disk is a wait, not a failure. A
// non-terminal volume requeues on an interval so the CR converges even when
// the DataVolume watch is not registered (a target cluster without the CDI
// API at operator startup).
func (r *VolumeReconciler) observeOwnedVolume(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	oldstatus := vol.Status.DeepCopy()

	if vol.Status.Phase == "" {
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
		now := metav1.Now()
		vol.Status.StateTransitionTime = &now
	}

	if vol.Status.VMNamespace != "" {
		dv, err := r.fetchOwnedDataVolume(ctx, vol)
		if err != nil && !apierrors.IsNotFound(err) {
			// Persist the pickup before surfacing the error: the operator has
			// taken the volume and is retrying, so fulfillment must report
			// CREATING while the target is unreachable, not PENDING.
			if !apiequality.Semantic.DeepEqual(vol.Status, *oldstatus) {
				if updateErr := r.updateStatusWithConflictRetry(ctx, vol, oldstatus); updateErr != nil {
					return ctrl.Result{}, errors.Join(err, updateErr)
				}
			}
			return ctrl.Result{}, err
		}
		if dv != nil {
			applyDataVolumeStatus(vol, dv)
		}
	}

	result := ctrl.Result{}
	if vol.Status.Phase == v1alpha1.VolumePhaseProgressing {
		result.RequeueAfter = dataVolumeObservationInterval
	}
	if apiequality.Semantic.DeepEqual(vol.Status, *oldstatus) {
		return result, nil
	}
	return result, r.updateStatusWithConflictRetry(ctx, vol, oldstatus)
}

// markOwnedVolumeDeleting records the Deleting phase on an owned Volume CR
// that received a deletion request. The DataVolume cleanup itself belongs to
// the deletion cascade; the feedback bridge reports DELETING for the
// duration.
func (r *VolumeReconciler) markOwnedVolumeDeleting(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	if vol.Status.Phase == v1alpha1.VolumePhaseDeleting {
		return ctrl.Result{}, nil
	}
	vol.Status.Phase = v1alpha1.VolumePhaseDeleting
	now := metav1.Now()
	vol.Status.StateTransitionTime = &now
	return ctrl.Result{}, client.IgnoreNotFound(r.Status().Update(ctx, vol))
}

// fetchOwnedDataVolume reads the Volume's DataVolume from the VM target
// cluster. It returns a NotFound error when the disk is absent or belongs to
// another volume, so a name collision can never map foreign state onto this
// Volume.
func (r *VolumeReconciler) fetchOwnedDataVolume(ctx context.Context, vol *v1alpha1.Volume) (*cdiv1.DataVolume, error) {
	cluster, err := r.mgr.GetCluster(ctx, r.targetCluster)
	if err != nil {
		return nil, fmt.Errorf("get VM target cluster %q: %w", r.targetCluster, err)
	}
	key := client.ObjectKey{Namespace: vol.Status.VMNamespace, Name: dataVolumeNameForVolume(vol)}
	dv := &cdiv1.DataVolume{}
	if err := cluster.GetAPIReader().Get(ctx, key, dv); err != nil {
		return nil, err
	}
	if id := dv.Annotations[dataVolumeStorageVolumeIDAnnotation]; id == "" || id != vol.Labels[osacVolumeIDLabel] {
		return nil, apierrors.NewNotFound(cdiv1.SchemeGroupVersion.WithResource("datavolumes").GroupResource(), key.Name)
	}
	return dv, nil
}

// mapDataVolumeToVolume maps a DataVolume watch event to the Volume CRs it
// belongs to, matching the derived disk name inside the recorded VM
// namespace.
func (r *VolumeReconciler) mapDataVolumeToVolume(ctx context.Context, obj client.Object) []reconcile.Request {
	volumes := &v1alpha1.VolumeList{}
	if err := r.Client.List(ctx, volumes, client.InNamespace(r.VolumeNamespace)); err != nil {
		ctrllog.FromContext(ctx).Error(err, "failed to list volumes for DataVolume event",
			"dataVolume", client.ObjectKeyFromObject(obj))
		return nil
	}
	var requests []reconcile.Request
	for i := range volumes.Items {
		vol := &volumes.Items[i]
		if vol.Spec.ComputeInstance == nil {
			continue
		}
		if vol.Status.VMNamespace != obj.GetNamespace() {
			continue
		}
		if dataVolumeNameForVolume(vol) != obj.GetName() {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: vol.Namespace,
			Name:      vol.Name,
		}})
	}
	return requests
}
