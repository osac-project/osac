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

// Pure FlashBlade create-outcome handling for the Volume controller. Pure is
// the only provider that checkpoints its create intent before the CSI call, so
// its reasons, predicates and failure classifier live here rather than in
// volume_controller.go.

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

const (
	pureReasonConfigurationUnavailable = "ConfigurationUnavailable"
	pureReasonCreateStarted            = "CreateStarted"
)

// vendorTenantConfigValidator reads and validates a provider's per-tenant
// configuration without contacting the vendor. The Volume controller calls it
// before it commits a create-intent checkpoint, so a tenant that is simply
// misconfigured fails terminally instead of leaving a checkpoint behind that
// would block its own cleanup.
type vendorTenantConfigValidator interface {
	ValidateTenantConfig(ctx context.Context, tenant string) error
}

// handlePureCreateCheckpoint runs the Pure preflight and records the
// create-intent checkpoint before the first CSI call. It reports handled=true
// when the caller must return instead of dispatching CreateVolume.
//
// The tenant configuration is validated while no checkpoint exists yet. Once
// one is recorded it can no longer be withdrawn, because a later preflight
// failure cannot prove the array stayed untouched, so a tenant that is merely
// misconfigured has to fail here while nothing blocks its own cleanup.
func (r *VolumeReconciler) handlePureCreateCheckpoint(
	ctx context.Context, vol *v1alpha1.Volume, provisioner VendorProvisioner,
) (ctrl.Result, error, bool) {
	if !isPureVolume(vol) || pureCreateMayHaveReachedVendor(vol) {
		return ctrl.Result{}, nil, false
	}

	if validator, ok := provisioner.(vendorTenantConfigValidator); ok {
		if err := validator.ValidateTenantConfig(ctx, vol.GetAnnotations()[osacTenantKey]); err != nil {
			if res, handled := r.handlePureCreateFailure(ctx, vol, err); handled {
				return res, nil, true
			}
			ctrllog.FromContext(ctx).Error(err, "Pure tenant configuration is not usable")
			res, failErr := r.failProvisioning(vol, err.Error())
			return res, failErr, true
		}
	}

	// Checkpoint the create intent before the CSI call. The Volume status is
	// persisted before the request leaves the operator, so a create that
	// succeeds while the status update races with deletion still keeps the
	// finalizer in place.
	setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
		pureReasonCreateStarted, "Pure create may have started; the operator will retry with the same volume name.")
	return ctrl.Result{RequeueAfter: statusStampPollInterval}, nil, true
}

// handlePureCreateFailure classifies a failed Pure CreateVolume. It reports
// handled=true when the failure was resolved to a retry or a terminal phase.
//
// The controlling invariant is that an unresolved create checkpoint is never
// downgraded. Once CreateStarted or CreateOutcomeUnknown is recorded, the array
// may hold a filesystem the operator cannot see, and only a reason that
// pureCreateMayHaveReachedVendor still accepts keeps deletion from dropping the
// finalizer and orphaning it.
func (r *VolumeReconciler) handlePureCreateFailure(ctx context.Context, vol *v1alpha1.Volume, err error) (ctrl.Result, bool) {
	if !isPureVolume(vol) {
		return ctrl.Result{}, false
	}
	log := ctrllog.FromContext(ctx)

	// ErrVendorCreateOutcomeUnknown means the call succeeded without a volume
	// id, and an ambiguous gRPC status does not prove the array rejected it.
	// Both leave a filesystem possibly created, so keep the unresolved
	// condition and retry instead of failing to a deletable phase.
	if errors.Is(err, ErrVendorCreateOutcomeUnknown) || pureTransientCreateError(err) {
		log.Info("Pure create outcome is not confirmed; retrying with the same volume identity",
			"grpcCode", grpcstatus.Code(err).String())
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
			vastNFSReasonCreateOutcomeUnknown, "The Pure controller did not confirm CreateVolume; the operator will retry with the same volume name.")
		return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, true
	}

	if errors.Is(err, ErrPureTenantConfig) {
		// Preflight failures happen before the CSI request, so they say nothing
		// about an earlier attempt. Keep the recorded checkpoint rather than
		// replacing it with a reason that no longer blocks cleanup.
		if pureCreateMayHaveReachedVendor(vol) {
			log.Info("Pure create outcome is not confirmed; retrying after a configuration failure")
			vol.Status.Phase = v1alpha1.VolumePhaseProgressing
			return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, true
		}
		if pureTransientConfigError(err) {
			log.Info("Pure tenant configuration is temporarily unavailable; retrying")
			vol.Status.Phase = v1alpha1.VolumePhaseProgressing
			setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
				pureReasonConfigurationUnavailable, "The Pure tenant configuration could not be read; provisioning will retry.")
			return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, true
		}
		return ctrl.Result{}, false
	}

	// A definitive rejection resolves only the attempt that produced it. When an
	// earlier attempt already returned without a volume ID, the array may still
	// hold the filesystem, so stop retrying but keep cleanup blocked instead of
	// failing to a reason that lets deletion remove the finalizer.
	if pureCreateOutcomeUnresolved(vol) {
		log.Info("Pure create was rejected after an unconfirmed attempt; blocking cleanup",
			"grpcCode", grpcstatus.Code(err).String())
		vol.Status.Phase = v1alpha1.VolumePhaseFailed
		now := metav1.Now()
		vol.Status.StateTransitionTime = &now
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
			vastNFSReasonCleanupBlocked,
			"An earlier Pure create did not return a volume ID and a later attempt was rejected. Verify the Pure controller and array state before removing this Volume.")
		return ctrl.Result{}, true
	}

	return ctrl.Result{}, false
}

func isPureVolume(vol *v1alpha1.Volume) bool {
	return vol != nil && vol.Status.Provider == storageProviderPure
}

// pureTransientCreateError reports whether a Pure CreateVolume failure is a
// transport or availability failure worth retrying. CSI CreateVolume is
// idempotent for a given volume name, so a retry after an ambiguous failure
// returns an already-created volume instead of provisioning a second one.
// Permanent request errors (for example InvalidArgument or PermissionDenied)
// stay terminal.
func pureTransientCreateError(err error) bool {
	if _, ok := grpcstatus.FromError(err); !ok {
		return false
	}
	switch grpcstatus.Code(err) {
	// These codes do not prove the array rejected the request: the call may
	// have created the filesystem and then lost or mangled its response.
	// Treat them as unresolved so cleanup stays blocked until the array state
	// is verified.
	case codes.Canceled, codes.DeadlineExceeded, codes.Unavailable,
		codes.Internal, codes.Unknown, codes.Aborted, codes.ResourceExhausted:
		return true
	default:
		return false
	}
}

// pureCreateOutcomeUnresolved reports whether an earlier Pure create may have
// reached the vendor and still needs to be reconciled with the same identity.
func pureCreateOutcomeUnresolved(vol *v1alpha1.Volume) bool {
	condition := apimeta.FindStatusCondition(
		vol.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned),
	)
	return condition != nil && condition.Reason == vastNFSReasonCreateOutcomeUnknown
}

// pureCreateMayHaveReachedVendor reports whether a Pure create was started and
// has no definitive result: the intent checkpoint, an unconfirmed response, or
// a cleanup that is already blocked.
func pureCreateMayHaveReachedVendor(vol *v1alpha1.Volume) bool {
	condition := apimeta.FindStatusCondition(
		vol.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned),
	)
	if condition == nil || condition.Status == metav1.ConditionTrue {
		return false
	}
	switch condition.Reason {
	case pureReasonCreateStarted, vastNFSReasonCreateOutcomeUnknown, vastNFSReasonCleanupBlocked:
		return true
	default:
		return false
	}
}

// pureTransientConfigError reports whether a failure before the CSI call is a
// transient Kubernetes API or context error worth retrying. Validation errors
// (missing annotation or Secret key, for example) stay terminal.
func pureTransientConfigError(err error) bool {
	return apierrors.IsServerTimeout(err) || apierrors.IsTimeout(err) ||
		apierrors.IsTooManyRequests(err) || apierrors.IsServiceUnavailable(err) ||
		apierrors.IsConflict(err) || apierrors.IsInternalError(err) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}
