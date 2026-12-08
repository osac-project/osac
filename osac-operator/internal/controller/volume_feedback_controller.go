/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/controller/feedback"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// VolumeFeedbackReconciler syncs Volume CR status from the hub cluster back
// to the fulfillment-service via the private Volumes gRPC API. It maps CRD
// phases to proto states and copies vendor-assigned fields (vendorVolumeID,
// provider, protocol, and the VendorProvisioned condition failure message)
// so the fulfillment-service inventory stays current.
type VolumeFeedbackReconciler struct {
	bridge          *feedback.Bridge[*v1alpha1.Volume, *privatev1.Volume]
	volumeNamespace string
}

// NewVolumeFeedbackReconciler creates a feedback reconciler that syncs Volume
// CR status to the fulfillment-service. The volumeNamespace controls which
// namespace this controller watches, matching the resource controller's scope.
func NewVolumeFeedbackReconciler(hubClient clnt.Client, grpcConn grpc.ClientConnInterface, volumeNamespace string) *VolumeFeedbackReconciler {
	if volumeNamespace == "" {
		volumeNamespace = defaultVolumeNamespace
	}
	volClient := privatev1.NewVolumesClient(grpcConn)
	r := &VolumeFeedbackReconciler{volumeNamespace: volumeNamespace}
	r.bridge = &feedback.Bridge[*v1alpha1.Volume, *privatev1.Volume]{
		Client:    hubClient,
		Finalizer: osacVolumeFeedbackFinalizer,
		IDLabel:   osacVolumeIDLabel,
		Kind:      "Volume",
		IDKey:     "volumeID",
		NewObject: func() *v1alpha1.Volume { return &v1alpha1.Volume{} },
		Fetch: func(ctx context.Context, id string) (*privatev1.Volume, error) {
			response, err := volClient.Get(ctx, privatev1.VolumesGetRequest_builder{Id: id}.Build())
			if err != nil {
				return nil, err
			}
			vol := response.GetObject()
			if vol == nil {
				return nil, errors.New("volume response contained nil object")
			}
			if !vol.HasSpec() {
				vol.SetSpec(&privatev1.VolumeSpec{})
			}
			if !vol.HasStatus() {
				vol.SetStatus(&privatev1.VolumeStatus{})
			}
			return vol, nil
		},
		Save: func(ctx context.Context, remote *privatev1.Volume) error {
			_, err := volClient.Update(ctx, privatev1.VolumesUpdateRequest_builder{
				Object: remote,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{
					feedbackStatusStatePath, "status.message", "status.vendor_volume_id", "status.vendor_context", "status.protocol", "status.provider", "status.state_transition_time", "status.provisioned_size_gib",
				}},
			}.Build())
			return err
		},
		Signal: func(ctx context.Context, id string) error {
			_, err := volClient.Signal(ctx, privatev1.VolumesSignalRequest_builder{
				Id: id,
			}.Build())
			return err
		},
		SyncUpdate: syncVolumeUpdate,
		SyncDelete: syncVolumeDelete,
	}
	return r
}

// SetupWithManager registers the feedback controller with the manager. It
// watches Volume CRs in the configured namespace on the local (hub) cluster.
func (r *VolumeFeedbackReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	localMgr := mgr.GetLocalManager()
	if localMgr == nil {
		return fmt.Errorf("local manager is nil")
	}

	return ctrl.NewControllerManagedBy(localMgr).
		Named("volume-feedback").
		For(&v1alpha1.Volume{}, builder.WithPredicates(VolumeNamespacePredicate(r.volumeNamespace))).
		Complete(r)
}

// Reconcile delegates to the shared feedback Bridge which handles the
// finalizer lifecycle, clone-compare-save, and last-finalizer Signal.
func (r *VolumeFeedbackReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	return r.bridge.Reconcile(ctx, request)
}

// syncVolumeUpdate maps Volume CR status to the fulfillment-service proto on
// the non-delete path, including phase, failure message, vendor fields, and
// state transition time.
func syncVolumeUpdate(_ context.Context, obj *v1alpha1.Volume, remote *privatev1.Volume) error {
	if err := syncVolumePhase(obj, remote); err != nil {
		return err
	}
	syncVolumeStatusMessage(obj, remote)
	if err := syncVolumeVendorFields(obj, remote); err != nil {
		return err
	}
	if err := syncVolumeStateTransitionTime(obj, remote); err != nil {
		return err
	}
	return nil
}

// syncVolumeDelete maps Volume CR status during deletion. Failed volumes report FAILED,
// volumes whose vendor cleanup completed report DELETED, and everything else reports
// DELETING: a volume whose deletion timestamp is set is going away whatever phase its
// status still carries, including the empty phase of a volume deleted before any
// controller status write. Erroring on those phases would wedge the delete on data the
// window cannot have.
//
// The state and its time come from the same place. A phase the CR records (Failed,
// Deleted) dates its own transition, an event the controller observed. The DELETING
// reported for every other phase is forced: the phase predates the deletion, so its
// time is not the deletion's — the deletion started at the deletion timestamp, and
// dating the report at the old phase's time would erase the billed span up to the
// deletion. A volume deleted before any controller status write has no phase time
// either, and the deletion timestamp covers it.
func syncVolumeDelete(_ context.Context, obj *v1alpha1.Volume, remote *privatev1.Volume) error {
	var at *timestamppb.Timestamp
	switch obj.Status.Phase {
	case v1alpha1.VolumePhaseFailed:
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_FAILED)
		at = stateTransitionTimeOf(obj.Status.StateTransitionTime, obj.DeletionTimestamp)
	case v1alpha1.VolumePhaseDeleted:
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_DELETED)
		at = stateTransitionTimeOf(obj.Status.StateTransitionTime, obj.DeletionTimestamp)
	default:
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_DELETING)
		at = laterTransitionTimeOf(obj.Status.StateTransitionTime, obj.DeletionTimestamp)
	}
	if at == nil {
		if remote.GetStatus().GetStateTransitionTime() != nil {
			syncVolumeStatusMessage(obj, remote)
			return nil
		}
		return fmt.Errorf("volume %s has no state transition time", remote.GetId())
	}
	remote.GetStatus().SetStateTransitionTime(at)
	syncVolumeStatusMessage(obj, remote)
	return nil
}

func syncVolumeStateTransitionTime(obj *v1alpha1.Volume, remote *privatev1.Volume) error {
	if obj.Status.StateTransitionTime == nil {
		if remote.GetStatus().GetStateTransitionTime() != nil {
			return nil
		}
		return fmt.Errorf("volume %s has no state transition time", remote.GetId())
	}
	remote.GetStatus().SetStateTransitionTime(timestamppb.New(obj.Status.StateTransitionTime.Time))
	return nil
}

// syncVolumePhase converts the CRD phase to the proto state enum.
//
// CRD Phase      -> Proto State
// (empty)        -> PENDING    (record exists, operator has not picked up the CR)
// Progressing    -> CREATING   (volume is being provisioned on vendor array)
// Ready          -> AVAILABLE  (vendor provisioned, ready for use)
// Failed         -> FAILED     (vendor provisioning failed)
// Deleting       -> DELETING   (volume is being deprovisioned)
// Deleted        -> DELETED    (vendor cleanup completed)
func syncVolumePhase(obj *v1alpha1.Volume, remote *privatev1.Volume) error {
	switch obj.Status.Phase {
	case "":
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_PENDING)
	case v1alpha1.VolumePhaseProgressing:
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_CREATING)
	case v1alpha1.VolumePhaseReady:
		// A ComputeInstance-owned volume has no vendor storage array behind
		// it — its storage is a DataVolume — so there is no vendor volume ID
		// to require. Vendor volumes keep the guard: reporting AVAILABLE
		// without the vendor's identifier would lose inventory data.
		if obj.Status.VendorVolumeID == "" && !volumeIsOwnedByComputeInstance(obj) {
			return fmt.Errorf("cannot report AVAILABLE without vendor volume ID")
		}
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_AVAILABLE)
	case v1alpha1.VolumePhaseFailed:
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_FAILED)
	case v1alpha1.VolumePhaseDeleting:
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_DELETING)
	case v1alpha1.VolumePhaseDeleted:
		remote.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_DELETED)
	default:
		return fmt.Errorf("unknown volume phase %q", obj.Status.Phase)
	}
	return nil
}

// syncVolumeStatusMessage copies the volume's failure reason to the
// fulfillment API. On Failed the DataVolumeProvisioned condition message is
// authoritative (it carries the DataVolume condition's reason and message);
// the VendorProvisioned condition serves vendor volumes, and the generic
// text is the last resort. While Progressing the DataVolumeProvisioned
// message is carried as informational context — it never drives a state
// transition and the volume stays retryable. Stale messages are cleared
// once the volume is no longer failed or in progress.
func syncVolumeStatusMessage(obj *v1alpha1.Volume, remote *privatev1.Volume) {
	switch obj.Status.Phase {
	case v1alpha1.VolumePhaseFailed:
		remote.GetStatus().SetMessage(volumeFailureMessage(obj.Status.Conditions))
	case v1alpha1.VolumePhaseProgressing:
		if message := dataVolumeProvisionedMessage(obj.Status.Conditions); message != "" {
			remote.GetStatus().SetMessage(message)
			return
		}
		fallthrough
	default:
		remote.GetStatus().ClearMessage()
	}
}

// volumeFailureMessage returns the failure reason for a Failed volume: the
// DataVolumeProvisioned condition message first, then the VendorProvisioned
// condition message, then a stable generic fallback.
func volumeFailureMessage(conditions []metav1.Condition) string {
	if message := dataVolumeProvisionedMessage(conditions); message != "" {
		return message
	}
	return failedProvisioningMessage(conditions)
}

// dataVolumeProvisionedMessage returns the DataVolumeProvisioned condition's
// message, which carries the DataVolume's current condition reason and
// message (or the raw phase name for an unmapped phase).
func dataVolumeProvisionedMessage(conditions []metav1.Condition) string {
	for i := range conditions {
		if conditions[i].Type == string(v1alpha1.VolumeConditionDataVolumeProvisioned) && conditions[i].Message != "" {
			return conditions[i].Message
		}
	}
	return ""
}

// failedProvisioningMessage returns the message of the VendorProvisioned
// condition when it reports False, copied as-is without parsing. It falls
// back to a stable generic message when no such condition exists, the
// condition is not False, or its message is empty.
func failedProvisioningMessage(conditions []metav1.Condition) string {
	for i := range conditions {
		if conditions[i].Type == string(v1alpha1.VolumeConditionVendorProvisioned) &&
			conditions[i].Status == metav1.ConditionFalse && conditions[i].Message != "" {
			return conditions[i].Message
		}
	}
	return "volume provisioning failed"
}

// syncVolumeVendorFields copies the vendor-assigned identifiers (and vendor
// attach context) from the CR status to the proto status so the
// fulfillment-service inventory reflects the actual storage array state.
func syncVolumeVendorFields(obj *v1alpha1.Volume, remote *privatev1.Volume) error {
	if obj.Status.VendorVolumeID != "" {
		remote.GetStatus().SetVendorVolumeId(obj.Status.VendorVolumeID)
	}
	if obj.Status.Provider != "" {
		remote.GetStatus().SetProvider(obj.Status.Provider)
	}
	if len(obj.Status.VendorContext) > 0 {
		remote.GetStatus().SetVendorContext(obj.Status.VendorContext)
	} else {
		remote.GetStatus().SetVendorContext(nil)
	}
	if obj.Status.Protocol != "" {
		// Only sync a protocol the switch recognizes. An unrecognized CRD value
		// maps to UNSPECIFIED; writing that would silently overwrite a valid
		// protocol the fulfillment-service already recorded (losing inventory
		// data is worse than skipping the field until the switch learns it). A
		// value reaching here that the switch doesn't know means the CRD enum
		// was extended without updating crdProtocolToProto, so log it.
		if protocol := crdProtocolToProto(obj.Status.Protocol); protocol != privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED {
			remote.GetStatus().SetProtocol(protocol)
		} else {
			return fmt.Errorf("unknown volume protocol %q", obj.Status.Protocol)
		}
	}
	if obj.Status.ProvisionedSizeGiB > 0 {
		remote.GetStatus().SetProvisionedSizeGib(obj.Status.ProvisionedSizeGiB)
	}
	return nil
}

// crdProtocolToProto converts the CRD VolumeProtocol typed string (e.g.
// "Block", "NFS") to the proto StorageProtocol enum. A direct map lookup
// would fail because the proto keys are "STORAGE_PROTOCOL_BLOCK", not "Block".
func crdProtocolToProto(protocol v1alpha1.VolumeProtocol) privatev1.StorageProtocol {
	switch protocol {
	case v1alpha1.VolumeProtocolBlock:
		return privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK
	case v1alpha1.VolumeProtocolNFS:
		return privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS
	default:
		return privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED
	}
}
