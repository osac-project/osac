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
	"maps"
	"time"

	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllerutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// osacVolumeFinalizer is the finalizer the Volume resource controller adds so
// it can deprovision the backend volume before the CR is deleted. It is owned
// by this controller only, so it lives here rather than in volume_names.go
// (which holds identifiers shared with the feedback controller).
const (
	osacVolumeFinalizer  = "osac.openshift.io/volume-finalizer"
	volumeControllerName = "volume-controller"
)

const (
	vastNFSReasonCleanupBlocked                 = "CleanupBlocked"
	vastNFSReasonCreateOutcomeUnknown           = "CreateOutcomeUnknown"
	vastNFSReasonPreparationMissingDuringDelete = "PreparationMissingDuringDelete"
	vastNFSReasonVendorControllerNotConfigured  = "VendorControllerNotConfigured"
	vastNFSReasonDeletionConfigInvalid          = "VendorNFSDeletionConfigInvalid"
	pureReasonConfigurationUnavailable          = "ConfigurationUnavailable"
	pureReasonCreateStarted                     = "CreateStarted"
)

// statusStampPollInterval is the requeue delay when provider/protocol have not
// yet been stamped by the fulfillment-service. Kept short because the stamp
// typically lands within a second of CR creation.
const statusStampPollInterval = 2 * time.Second

// vastNFSRetryInterval is used while tenant-prepared VAST NFS configuration is
// missing or while a CSI create outcome is uncertain.
const vastNFSRetryInterval = 30 * time.Second

// VendorProvisioner abstracts vendor storage array operations. Unlike other
// OSAC resources that provision through AAP (RunProvisioningLifecycle), volumes
// are provisioned by calling the vendor CSI controller directly. This interface
// decouples the controller from the vendor implementation, allowing a mock for
// testing and development while the real vendor CSI client is wired in PR #3.
type VendorProvisioner interface {
	CreateVolume(ctx context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error)
	DeleteVolume(ctx context.Context, req VendorDeleteVolumeRequest) error
}

type vendorRouteValidator interface {
	ValidateRoute(provider string, protocol v1alpha1.VolumeProtocol) error
}

// vendorTenantConfigValidator reads and validates a provider's per-tenant
// configuration without contacting the vendor. The Volume controller calls it
// before it commits a create-intent checkpoint, so a tenant that is simply
// misconfigured fails terminally instead of leaving a checkpoint behind that
// would block its own cleanup.
type vendorTenantConfigValidator interface {
	ValidateTenantConfig(ctx context.Context, tenant string) error
}

// VendorCreateVolumeRequest carries the provider-neutral parameters needed to
// provision a volume. Provider and Protocol are resolved by the
// fulfillment-service before the Volume CR is created; the operator passes
// them through to the selected implementation without re-resolving.
// Tenant and Tier let the vendor implementation select per-tenant credentials
// and construct per-tenant/per-tier vendor resource references (for example,
// the VAST subsystem/view name) without re-deriving them. The endpoint-only
// VAST NFS path also receives its resolved SecretsService config in memory.
type VendorCreateVolumeRequest struct {
	Name       string
	UID        string
	Provider   string
	Tenant     string
	Tier       string
	SizeGiB    int64
	AccessMode v1alpha1.VolumeAccessMode
	Protocol   v1alpha1.VolumeProtocol
	Topology   v1alpha1.VolumeTopology

	// VendorContext contains opaque state returned by a previous create call.
	// It lets asynchronous provisioners resume an in-progress operation without
	// creating a second backend resource after a reconcile.
	VendorContext map[string]string

	// NFS carries the per-tenant, per-tier NFS settings a file volume is created
	// with. It is required when Protocol is NFS and ignored otherwise.
	NFS *VendorNFSParams

	// VASTNFSConfig carries the resolved per-tenant SecretsService input for the
	// endpoint-only VAST NFS path. It is kept in memory and is never persisted in
	// Volume status or forwarded to AAP or the guest cluster.
	VASTNFSConfig *VASTNFSConfig
}

// VendorNFSParams are the backend settings an NFS volume is created under. They
// come from the tenant's storage configuration on the hub, never from the
// consuming cluster.
type VendorNFSParams struct {
	// RootExport is the export path under which the volume's directory is created.
	RootExport string
	// ViewPolicy is the backend view policy applied to the volume's view.
	ViewPolicy string
	// VipPoolFQDN is the DNS name of the virtual IP pool clients mount from.
	VipPoolFQDN string
	// QoSPolicy is the optional backend QoS policy for the volume.
	QoSPolicy string
}

// VendorCreateVolumeResponse carries the vendor-assigned identifiers that the
// feedback controller syncs back to the fulfillment-service inventory.
type VendorCreateVolumeResponse struct {
	VendorVolumeID string
	Protocol       string
	// Pending indicates that the vendor resource exists but is not ready yet.
	// The volume controller persists VendorContext and waits for the vendor
	// resource watch to report a state change.
	Pending bool

	// VendorContext holds the backend-specific attach parameters used for this vendor's
	// CreateVolume call (for example VAST's "subsystem" and "vip_pool_name"). Opaque to the
	// operator: synced to fulfillment-service and forwarded unchanged by osac-csi-driver to the
	// vendor CSI controller's ControllerPublishVolume, since that call needs the same parameters
	// CreateVolume used and has no other way to obtain them.
	VendorContext map[string]string
}

// VendorDeleteVolumeRequest identifies the vendor volume to deprovision. Tenant
// lets the vendor implementation select the per-tenant credentials needed to
// authenticate the deprovision call.
type VendorDeleteVolumeRequest struct {
	// Name is the OSAC Volume resource name and is the authoritative owner
	// identity for CR-based provisioners.
	Name string
	// UID is the immutable UID of the OSAC Volume resource.
	UID            string
	VendorVolumeID string
	Provider       string
	// Protocol selects the vendor controller instance that owns the volume. An
	// empty value is treated as block, for volumes recorded before it was set.
	Protocol      v1alpha1.VolumeProtocol
	Tenant        string
	VendorContext map[string]string
	// VASTNFSConfig is freshly resolved from the tier's current backend during deletion.
	VASTNFSConfig *VASTNFSConfig
}

// VolumeReconciler reconciles Volume CRs created by the fulfillment-service
// reconciler. It selects a provider-specific VendorProvisioner to create volumes on the backend
// storage array and updates the CR status with vendor-assigned identifiers.
// The feedback controller then syncs that status back to fulfillment-service.
//
// Unlike networking and compute controllers that use AAP for provisioning,
// this controller invokes a provider-specific provisioner directly. A
// provisioner may complete synchronously or persist backend state and ask the
// controller to requeue while that state becomes ready.
type VolumeReconciler struct {
	client.Client
	Scheme             *runtime.Scheme
	mgr                mcmanager.Manager
	VolumeNamespace    string
	VendorProvisioners VendorProvisionerRegistry
	Recorder           events.EventRecorder
	TiersClient        StorageTiersLister
	BackendsClient     StorageBackendsClient
	SecretsClient      VASTNFSSecretsClient
}

// NewVolumeReconciler creates a new reconciler for Volume resources. The
// volumeNamespace controls which namespace the controller watches; in
// production this is set via OSAC_VOLUME_NAMESPACE (same as the Helm release
// namespace), defaulting to "osac-volume" for local development.
func NewVolumeReconciler(
	mgr mcmanager.Manager,
	volumeNamespace string,
	provisioners VendorProvisionerRegistry,
) *VolumeReconciler {
	if mgr == nil {
		panic("mgr must not be nil")
	}
	if volumeNamespace == "" {
		volumeNamespace = defaultVolumeNamespace
	}
	return &VolumeReconciler{
		Client:             mgr.GetLocalManager().GetClient(),
		Scheme:             mgr.GetLocalManager().GetScheme(),
		mgr:                mgr,
		VolumeNamespace:    volumeNamespace,
		VendorProvisioners: provisioners,
	}
}

// +kubebuilder:rbac:groups=osac.openshift.io,resources=volumes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=osac.openshift.io,resources=volumes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=volumes/finalizers,verbs=update
// +kubebuilder:rbac:groups=topolvm.io,resources=logicalvolumes,verbs=get;list;watch;create;delete

// Reconcile is part of the main Kubernetes reconciliation loop. It drives
// Volume CRs through the provisioning lifecycle: Progressing -> Ready (on
// success) or Failed (on vendor error), and handles deletion by calling
// the vendor to deprovision before removing the finalizer.
func (r *VolumeReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	vol := &v1alpha1.Volume{}
	if err := r.volumeReader().Get(ctx, req.NamespacedName, vol); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Skip unmanaged resources, but still allow deletion to proceed so a
	// finalizer left by an earlier managed reconcile can be removed safely.
	if val, exists := vol.Annotations[osacManagementStateAnnotation]; vol.ObjectMeta.DeletionTimestamp.IsZero() && exists && val == ManagementStateUnmanaged {
		ctrllog.FromContext(ctx).Info("skipping volume reconciliation — management state is Unmanaged")
		return ctrl.Result{}, nil
	}

	log.Info("start reconcile")

	oldstatus := vol.Status.DeepCopy()
	deleting := !vol.ObjectMeta.DeletionTimestamp.IsZero()

	var res ctrl.Result
	var err error
	if !deleting {
		res, err = r.handleUpdate(ctx, vol)
	} else {
		res, err = r.handleDelete(ctx, vol)
	}

	if !deleting && !equality.Semantic.DeepEqual(vol.Status, *oldstatus) {
		log.Info("status requires update")
		if updateErr := r.updateStatusWithConflictRetry(ctx, vol, oldstatus); updateErr != nil {
			// On the delete path the object may already be gone once its last
			// finalizer was removed; tolerate NotFound and preserve any
			// reconcile error alongside a genuine status-update failure.
			return res, errors.Join(err, client.IgnoreNotFound(updateErr))
		}
	}
	if deleting && !equality.Semantic.DeepEqual(vol.Status, *oldstatus) {
		log.Info("status requires update during deletion")
		if updateErr := r.Status().Update(ctx, vol); updateErr != nil {
			return res, errors.Join(err, client.IgnoreNotFound(updateErr))
		}
	}

	log.Info("end reconcile")
	return res, err
}

// updateStatusWithConflictRetry persists the status produced by this
// reconciler after re-fetching the current object on every attempt. The
// volume and feedback controllers both manage finalizers on the same CR, so a
// vendor create can finish while the other controller changes the object
// resourceVersion. Retrying the stale object would keep failing; retrying with
// a fresh object preserves the successful vendor result and prevents a second
// vendor create on the next reconcile.
func (r *VolumeReconciler) updateStatusWithConflictRetry(ctx context.Context, vol *v1alpha1.Volume, observedStatus *v1alpha1.VolumeStatus) error {
	desiredStatus := vol.Status.DeepCopy()

	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		current := &v1alpha1.Volume{}
		if err := r.volumeReader().Get(ctx, client.ObjectKeyFromObject(vol), current); err != nil {
			return err
		}
		if current.UID != vol.UID || !current.DeletionTimestamp.IsZero() || !equality.Semantic.DeepEqual(current.Status, *observedStatus) {
			return fmt.Errorf("volume %s changed during provisioning; reconcile again before updating status", vol.Name)
		}
		current.Status = *desiredStatus
		return r.Status().Update(ctx, current)
	})
}

func (r *VolumeReconciler) volumeReader() client.Reader {
	// Child watch events can arrive before the parent cache observes persisted
	// vendor context. Provisioning must read that context from the API server.
	if r.mgr != nil {
		return r.mgr.GetLocalManager().GetAPIReader()
	}
	return r.Client
}

// handleUpdate runs on every non-deleted reconcile. It ensures the finalizer
// is present, sets the initial phase to Progressing, and delegates to
// handleProvisioning if the volume has not yet reached Ready.
func (r *VolumeReconciler) handleUpdate(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	if controllerutil.AddFinalizer(vol, osacVolumeFinalizer) {
		if err := r.Update(ctx, vol); err != nil {
			return ctrl.Result{}, err
		}
	}

	// Provider and protocol are stamped by the fulfillment-service in a separate
	// Status().Update() after it creates the Volume CR. If the operator reconciles
	// before that stamp lands, these fields are empty. Requeue WITHOUT writing
	// status (no phase change) to avoid clobbering FS's concurrent stamp with a
	// resourceVersion bump.
	if vol.Status.Provider == "" || vol.Status.Protocol == "" {
		log.Info("provider/protocol not yet populated by fulfillment-service, requeueing")
		return ctrl.Result{RequeueAfter: statusStampPollInterval}, nil
	}

	previousPhase := vol.Status.Phase
	if vol.Status.Phase == "" {
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
	}
	if vol.Status.Phase != previousPhase {
		now := metav1.Now()
		vol.Status.StateTransitionTime = &now
	}

	if vol.Status.Phase == v1alpha1.VolumePhaseReady {
		return ctrl.Result{}, nil
	}

	// Failed is terminal: vendor provisioning is not auto-retried, to avoid
	// spamming the vendor API with a persistent configuration error. Recovery
	// requires recreating the Volume (the fulfillment-service reconciler creates
	// a fresh CR), which starts over from an empty phase. There is no in-place
	// reset to Progressing here. A transient Pure create never enters Failed;
	// it stays Progressing and retries with the same volume name.
	if vol.Status.Phase == v1alpha1.VolumePhaseFailed {
		return ctrl.Result{}, nil
	}

	return r.handleProvisioning(ctx, vol)
}

// handleProvisioning calls the vendor provisioner to create the volume on the
// backend. On success it transitions the phase to Ready and sets the
// VendorProvisioned condition. A pending response persists vendor context and
// relies on the backend resource watch to trigger the next reconcile. On
// failure it transitions to Failed and returns nil (no retry) so the error is
// visible in the condition; the feedback controller will sync this state to
// the fulfillment-service. A transient Pure transport failure keeps the Volume
// Progressing and requeues instead, because CSI CreateVolume is idempotent for
// a given volume name.
func (r *VolumeReconciler) handleProvisioning(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	// No vendor provisioner configured (OSAC_VENDOR_CONTROLLERS unset). Leave the
	// volume in Progressing and skip provisioning instead of dereferencing a nil
	// provisioner. Most setups (including LVMS/dev) run without a vendor storage
	// backend configured; the Volume controller must not take the operator or
	// other controllers down when it is unconfigured. Provisioning resumes once a
	// vendor controller is configured.
	if len(r.VendorProvisioners) == 0 {
		return r.handleNoVendorProvisioners(ctx, vol), nil
	}

	provider := resolvedVolumeProvider(vol)
	provisioner, err := r.VendorProvisioners.Lookup(provider)
	if err != nil {
		return r.handleUnregisteredVendorProvisioner(ctx, vol, provider, err)
	}

	var vastNFSConfig *VASTNFSConfig
	if isVASTNFSVolume(vol) {
		apimeta.RemoveStatusCondition(&vol.Status.Conditions, string(v1alpha1.VolumeConditionVASTNFSPreparationReady))
		if routeValidator, ok := provisioner.(vendorRouteValidator); ok {
			if routeErr := routeValidator.ValidateRoute(provider, vol.Status.Protocol); routeErr != nil {
				vol.Status.Phase = v1alpha1.VolumePhaseProgressing
				if !vastNFSCreateMayHaveReachedVendor(vol) {
					setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
						vastNFSReasonVendorControllerNotConfigured, "The vendor controller route is not configured; provisioning will retry.")
				}
				return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
			}
		}

		_, config, resolveErr := resolveVASTNFSVolumeConfig(
			ctx,
			r.TiersClient,
			r.BackendsClient,
			r.SecretsClient,
			vol.GetAnnotations()[osacTenantKey],
			vol.Spec.StorageTier,
		)
		if resolveErr != nil {
			if isTerminalVASTNFSResolutionError(resolveErr) {
				message := grpcstatus.Convert(resolveErr).Message()
				if vastNFSCreateMayHaveReachedVendor(vol) {
					vol.Status.Phase = v1alpha1.VolumePhaseProgressing
					setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
						vastNFSReasonCreateOutcomeUnknown,
						fmt.Sprintf("VAST NFS create outcome remains unresolved; correct the configuration before retrying: %s. Keep the tier and preparation unchanged while unresolved.", message))
					return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
				}
				return r.failProvisioning(vol, message)
			}
			setVASTNFSPreparationNotReady(vol)
			vol.Status.Phase = v1alpha1.VolumePhaseProgressing
			return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
		}

		if !vastNFSCreateMayHaveReachedVendor(vol) {
			// Checkpoint intent in the existing VendorProvisioned condition before
			// the CSI request. No new Volume status field is needed to make an
			// interrupted create visible to deletion handling.
			setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
				"CreateStarted", "VAST NFS create may have started; the operator will retry with the same volume name.")
			return ctrl.Result{RequeueAfter: statusStampPollInterval}, nil
		}
		vastNFSConfig = &config
	}

	if isPureVolume(vol) && !pureCreateMayHaveReachedVendor(vol) {
		// Validate the tenant configuration before the checkpoint exists. Once
		// a checkpoint is recorded it can no longer be withdrawn, because a
		// later preflight failure cannot prove the array stayed untouched. A
		// tenant that is merely misconfigured must therefore fail here, while
		// it still has no checkpoint blocking its own cleanup.
		if validator, ok := provisioner.(vendorTenantConfigValidator); ok {
			if err := validator.ValidateTenantConfig(ctx, vol.GetAnnotations()[osacTenantKey]); err != nil {
				if res, handled := r.handlePureCreateFailure(ctx, vol, err); handled {
					return res, nil
				}
				log.Error(err, "Pure tenant configuration is not usable")
				return r.failProvisioning(vol, err.Error())
			}
		}
		// Checkpoint the create intent before the CSI call. The Volume status
		// is persisted before the request leaves the operator, so a create that
		// succeeds while the status update races with deletion still keeps the
		// finalizer in place.
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
			pureReasonCreateStarted, "Pure create may have started; the operator will retry with the same volume name.")
		return ctrl.Result{RequeueAfter: statusStampPollInterval}, nil
	}

	resp, err := provisioner.CreateVolume(ctx, VendorCreateVolumeRequest{
		Name:          vol.Name,
		UID:           string(vol.UID),
		Provider:      provider,
		Tenant:        vol.GetAnnotations()[osacTenantKey],
		Tier:          vol.Spec.StorageTier,
		SizeGiB:       vol.Spec.SizeGiB,
		AccessMode:    vol.Spec.AccessMode,
		Protocol:      vol.Status.Protocol,
		Topology:      copyVolumeTopology(vol.Spec.Topology),
		VendorContext: maps.Clone(vol.Status.VendorContext),
		VASTNFSConfig: vastNFSConfig,
	})
	if err != nil {
		if errors.Is(err, ErrVendorControllerEndpointNotConfigured) {
			if vastNFSConfig != nil && vastNFSCreateOutcomeIsUnresolved(vol) {
				vol.Status.Phase = v1alpha1.VolumePhaseProgressing
				setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
					vastNFSReasonCreateOutcomeUnknown, "VAST has not returned a definitive result for this NFS volume; the operator will retry. Keep its tier and preparation unchanged while unresolved.")
				return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
			}
			vol.Status.Phase = v1alpha1.VolumePhaseProgressing
			setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
				vastNFSReasonVendorControllerNotConfigured, "The vendor controller route is not configured; provisioning will retry.")
			return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
		}
		if result, handled := r.handlePureCreateFailure(ctx, vol, err); handled {
			return result, nil
		}
		if vastNFSConfig != nil {
			if vastNFSCreateOutcomeUncertain(err) || errors.Is(err, ErrVendorCreateOutcomeUnknown) {
				log.Info("VAST NFS create outcome is uncertain; retrying with the same volume identity",
					"grpcCode", grpcstatus.Code(err).String())
				vol.Status.Phase = v1alpha1.VolumePhaseProgressing
				setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
					vastNFSReasonCreateOutcomeUnknown, "VAST has not returned a definitive result for this NFS volume; the operator will retry. Keep its tier and preparation unchanged while unresolved.")
				return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
			}
			if vastNFSCreateOutcomeIsUnresolved(vol) {
				log.Info("VAST NFS create remains unresolved after a retry")
				vol.Status.Phase = v1alpha1.VolumePhaseProgressing
				setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
					vastNFSReasonCreateOutcomeUnknown, "VAST has not returned a definitive result for this NFS volume; the operator will retry. Keep its tier and preparation unchanged while unresolved.")
				return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
			}
			log.Info("VAST NFS create failed", "grpcCode", grpcstatus.Code(err).String())
			vol.Status.Phase = v1alpha1.VolumePhaseFailed
			now := metav1.Now()
			vol.Status.StateTransitionTime = &now
			setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
				"ProvisioningFailed", "VAST rejected the NFS volume request; check the vendor controller logs.")
			return ctrl.Result{}, nil
		}
		log.Error(err, "vendor provisioning failed")
		vol.Status.Phase = v1alpha1.VolumePhaseFailed
		now := metav1.Now()
		vol.Status.StateTransitionTime = &now
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "ProvisioningFailed", err.Error())
		return ctrl.Result{}, nil
	}
	vol.Status.VendorContext = resp.VendorContext
	if resp.Pending {
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
		return ctrl.Result{}, nil
	}
	if resp.VendorVolumeID == "" {
		if vastNFSConfig != nil {
			vol.Status.Phase = v1alpha1.VolumePhaseProgressing
			setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
				vastNFSReasonCreateOutcomeUnknown, "VAST has not returned a volume ID for this NFS volume; the operator will retry. Keep its tier and preparation unchanged while unresolved.")
			return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
		}
		return r.failProvisioning(vol, "vendor CreateVolume returned an empty volume ID")
	}
	if vol.Status.VendorVolumeID != "" && vol.Status.VendorVolumeID != resp.VendorVolumeID {
		return r.failProvisioning(vol, fmt.Sprintf("vendor volume ID changed from %q to %q", vol.Status.VendorVolumeID, resp.VendorVolumeID))
	}

	vol.Status.VendorVolumeID = resp.VendorVolumeID
	vol.Status.Protocol = v1alpha1.VolumeProtocol(resp.Protocol)
	vol.Status.ProvisionedSizeGiB = vol.Spec.SizeGiB
	vol.Status.Phase = v1alpha1.VolumePhaseReady
	now := metav1.Now()
	vol.Status.StateTransitionTime = &now
	setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionTrue, "Provisioned", "Volume provisioned on vendor storage array")

	log.Info("vendor provisioning succeeded",
		"vendorVolumeID", resp.VendorVolumeID,
		"provider", provider,
		"protocol", resp.Protocol,
	)

	return ctrl.Result{}, nil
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

// handleNoVendorProvisioners keeps a Volume with no configured provisioner
// Progressing. With an empty registry there is nothing to look up, so a create
// that may already have reached the array must still be retried explicitly;
// otherwise the Volume reconciles only on unrelated events.
func (r *VolumeReconciler) handleNoVendorProvisioners(ctx context.Context, vol *v1alpha1.Volume) ctrl.Result {
	log := ctrllog.FromContext(ctx)

	if volumeCreateOutcomeOutstanding(vol) {
		log.Info("no vendor provisioner configured while a create outcome is outstanding; keeping the checkpoint and retrying")
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
		return ctrl.Result{RequeueAfter: vastNFSRetryInterval}
	}

	log.Info("no vendor provisioner configured; leaving volume in Progressing (provisioning skipped)")
	vol.Status.Phase = v1alpha1.VolumePhaseProgressing
	return ctrl.Result{}
}

// handleUnregisteredVendorProvisioner decides what to do when the Volume's
// provider has no registered provisioner. A registry entry can vanish while a
// create is outstanding, for example when the operator restarts without that
// provider configured. Marking the Volume Failed would overwrite the create
// checkpoint and let deletion remove the finalizer without touching a
// filesystem an earlier attempt may have left on the array, so such a Volume
// keeps the checkpoint and retries until the provider returns. A Volume with no
// outstanding create has nothing to clean up and still fails fast.
func (r *VolumeReconciler) handleUnregisteredVendorProvisioner(
	ctx context.Context, vol *v1alpha1.Volume, provider string, lookupErr error,
) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	if volumeCreateOutcomeOutstanding(vol) {
		log.Info("vendor provisioner is not registered while a create outcome is outstanding; keeping the checkpoint and retrying",
			"provider", provider)
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
		return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
	}

	log.Error(lookupErr, "volume provider is not implemented", "provider", provider)
	vol.Status.Phase = v1alpha1.VolumePhaseFailed
	setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "ProviderNotImplemented", lookupErr.Error())
	return ctrl.Result{}, nil
}

func (r *VolumeReconciler) failProvisioning(vol *v1alpha1.Volume, message string) (ctrl.Result, error) {
	vol.Status.Phase = v1alpha1.VolumePhaseFailed
	now := metav1.Now()
	vol.Status.StateTransitionTime = &now
	setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "ProvisioningFailed", message)
	return ctrl.Result{}, nil
}

// handleDelete runs when the Volume CR has a deletion timestamp. It calls the
// vendor to deprovision the volume from the backend array, then removes the
// resource controller's finalizer. If deprovisioning fails the error is
// returned so the reconciler retries on the next cycle.
func (r *VolumeReconciler) handleDelete(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	log.Info("deleting volume")

	if vol.Status.Phase == v1alpha1.VolumePhaseDeleted {
		if controllerutil.RemoveFinalizer(vol, osacVolumeFinalizer) {
			if err := r.Update(ctx, vol); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	phaseChanged := vol.Status.Phase != v1alpha1.VolumePhaseDeleting
	if phaseChanged {
		vol.Status.Phase = v1alpha1.VolumePhaseDeleting
		now := metav1.Now()
		vol.Status.StateTransitionTime = &now
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(vol, osacVolumeFinalizer) {
		return ctrl.Result{}, nil
	}

	if isPureVolume(vol) && vol.Status.VendorVolumeID == "" && pureCreateMayHaveReachedVendor(vol) {
		// A create may have reached the array without returning its volume ID.
		// Removing the finalizer here would leave a filesystem with no record
		// of its identity. Require an operator to verify the array first.
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
			vastNFSReasonCleanupBlocked, "Deletion is blocked because a Pure create may have succeeded without returning its volume id. Verify the Pure controller and array state before removing this Volume.")
		return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
	}

	if isVASTNFSVolume(vol) && vol.Status.VendorVolumeID == "" && vastNFSCreateMayHaveReachedVendor(vol) {
		// Do not repeat CreateVolume during deletion: the Volume does not pin its
		// selected backend/configuration, so a retry after tier or preparation
		// changes could create a share on a different array. OSAC-8271 tracks the
		// storage-identity decision needed for automated recovery.
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
			vastNFSReasonCleanupBlocked, "Deletion is blocked because a VAST NFS create may have succeeded without returning its volume ID. Verify the VAST controller and array state before removing this Volume.")
		return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
	}

	// A provisioned volume (VendorVolumeID set) must be deprovisioned on the
	// vendor array before the finalizer is removed. If no provisioner is
	// configured we refuse to remove the finalizer; otherwise the backend
	// volume would leak silently. The reconcile requeues until a provisioner
	// is available. Volumes that failed before vendor provisioning have no
	// VendorVolumeID, so they fall through to finalizer removal.
	if vol.Status.VendorVolumeID != "" || len(vol.Status.VendorContext) > 0 {
		if len(r.VendorProvisioners) == 0 {
			return ctrl.Result{}, fmt.Errorf(
				"volume %q has vendor state but no vendor provisioner is configured; "+
					"refusing to remove finalizer to avoid leaking the backend volume",
				vol.Name)
		}
		provider := resolvedVolumeProvider(vol)
		provisioner, err := r.VendorProvisioners.Lookup(provider)
		if err != nil {
			return ctrl.Result{}, err
		}
		var vastNFSConfig *VASTNFSConfig
		if isVASTNFSVolume(vol) {
			_, config, resolveErr := resolveVASTNFSVolumeConfig(
				ctx,
				r.TiersClient,
				r.BackendsClient,
				r.SecretsClient,
				vol.GetAnnotations()[osacTenantKey],
				vol.Spec.StorageTier,
			)
			if resolveErr != nil {
				if isVASTNFSPreparationSecretNotFound(resolveErr) {
					r.setVASTNFSPreparationMissingDuringDelete(vol)
				} else if isTerminalVASTNFSResolutionError(resolveErr) {
					setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse,
						vastNFSReasonDeletionConfigInvalid, grpcstatus.Convert(resolveErr).Message())
				} else {
					setVASTNFSPreparationNotReady(vol)
				}
				// Retain the finalizer and keep checking: the backend volume must
				// not be treated as deleted until cleanup succeeds. The condition
				// above distinguishes a permanent configuration problem from a
				// missing preparation or transient lookup failure.
				return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
			}
			vastNFSConfig = &config
			apimeta.RemoveStatusCondition(&vol.Status.Conditions, string(v1alpha1.VolumeConditionVASTNFSPreparationReady))
		}
		err = provisioner.DeleteVolume(ctx, VendorDeleteVolumeRequest{
			Name:           vol.Name,
			UID:            string(vol.UID),
			VendorVolumeID: vol.Status.VendorVolumeID,
			Provider:       provider,
			Protocol:       vol.Status.Protocol,
			Tenant:         vol.GetAnnotations()[osacTenantKey],
			VendorContext:  vol.Status.VendorContext,
			VASTNFSConfig:  vastNFSConfig,
		})
		if err != nil {
			if vastNFSConfig != nil {
				log.Info("VAST NFS delete failed; cleanup will retry", "grpcCode", grpcstatus.Code(err).String())
				if errors.Is(err, ErrVendorNFSDeletionFallbackConfig) {
					reason, message := deleteFailureCondition(err)
					setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, reason, message)
					return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
				}
				reason, message := "DeletionRetrying", "VAST has not confirmed NFS volume deletion; cleanup will retry."
				setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, reason, message)
				return ctrl.Result{RequeueAfter: vastNFSRetryInterval}, nil
			}
			log.Error(err, "vendor deprovisioning failed")
			reason, message := deleteFailureCondition(err)
			setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, reason, message)
			return ctrl.Result{}, err
		}
		log.Info("vendor deprovisioning succeeded", "vendorVolumeID", vol.Status.VendorVolumeID)
		if vastNFSConfig != nil {
			setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionTrue, "Deleted", "VAST NFS volume deleted")
		}
	}

	vol.Status.Phase = v1alpha1.VolumePhaseDeleted
	now := metav1.Now()
	vol.Status.StateTransitionTime = &now

	return ctrl.Result{}, nil
}

func isVASTNFSVolume(vol *v1alpha1.Volume) bool {
	return vol != nil && vol.Status.Provider == storageProviderVAST && vol.Status.Protocol == v1alpha1.VolumeProtocolNFS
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

// volumeCreateOutcomeOutstanding reports whether a vendor create may have
// reached the array and has no definitive result yet, for any provider. Pure
// and VAST record the same checkpoint reasons, so either predicate answers for
// both.
func volumeCreateOutcomeOutstanding(vol *v1alpha1.Volume) bool {
	return pureCreateMayHaveReachedVendor(vol) || vastNFSCreateMayHaveReachedVendor(vol)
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

func setVASTNFSPreparationNotReady(vol *v1alpha1.Volume) {
	setVASTNFSPreparationCondition(vol, "PreparationNotReady",
		"Waiting for valid VAST NFS tenant preparation for the selected backend.")
}

func setVASTNFSPreparationCondition(vol *v1alpha1.Volume, reason, message string) {
	apimeta.SetStatusCondition(&vol.Status.Conditions, metav1.Condition{
		Type:               string(v1alpha1.VolumeConditionVASTNFSPreparationReady),
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: vol.Generation,
	})
}

func (r *VolumeReconciler) setVASTNFSPreparationMissingDuringDelete(vol *v1alpha1.Volume) {
	const message = "The VAST NFS preparation Secret is missing while deleting this volume. Recreate the tenant/backend Secret to allow cleanup to retry."
	condition := apimeta.FindStatusCondition(
		vol.Status.Conditions, string(v1alpha1.VolumeConditionVASTNFSPreparationReady),
	)
	setVASTNFSPreparationCondition(vol, vastNFSReasonPreparationMissingDuringDelete, message)
	if r.Recorder != nil && (condition == nil || condition.Reason != vastNFSReasonPreparationMissingDuringDelete) {
		r.Recorder.Eventf(vol, nil, corev1.EventTypeWarning,
			vastNFSReasonPreparationMissingDuringDelete, "Delete", message)
	}
}

func vastNFSCreateMayHaveReachedVendor(vol *v1alpha1.Volume) bool {
	condition := apimeta.FindStatusCondition(
		vol.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned),
	)
	if condition == nil || condition.Status == metav1.ConditionTrue {
		return false
	}
	switch condition.Reason {
	case "CreateStarted", vastNFSReasonCreateOutcomeUnknown, vastNFSReasonCleanupBlocked:
		return true
	default:
		return false
	}
}

func vastNFSCreateOutcomeIsUnresolved(vol *v1alpha1.Volume) bool {
	condition := apimeta.FindStatusCondition(
		vol.Status.Conditions, string(v1alpha1.VolumeConditionVendorProvisioned),
	)
	return condition != nil && (condition.Reason == vastNFSReasonCreateOutcomeUnknown ||
		condition.Reason == vastNFSReasonCleanupBlocked)
}

func vastNFSCreateOutcomeUncertain(err error) bool {
	// Only a gRPC response from the CSI call represents an ambiguous remote
	// outcome. Local validation, endpoint selection and configuration errors are
	// ordinary Go errors and are known failures that must not be retried as if
	// the array may already have created a share.
	if _, ok := grpcstatus.FromError(err); !ok {
		return false
	}
	switch grpcstatus.Code(err) {
	case codes.Canceled, codes.DeadlineExceeded, codes.Internal, codes.Unknown, codes.Unavailable, codes.Aborted:
		return true
	default:
		return false
	}
}

// resolvedVolumeProvider returns the provider stamped by the fulfillment-service.
func resolvedVolumeProvider(vol *v1alpha1.Volume) string {
	return vol.Status.Provider
}

func copyVolumeTopology(topology *v1alpha1.VolumeTopology) v1alpha1.VolumeTopology {
	if topology == nil {
		return v1alpha1.VolumeTopology{}
	}
	segments := make(map[string]string, len(topology.Segments))
	for key, value := range topology.Segments {
		segments[key] = value
	}
	return v1alpha1.VolumeTopology{Segments: segments}
}

// VolumeNamespacePredicate filters events to only those in the configured
// volume namespace, preventing the controller from reacting to Volume CRs
// in other namespaces.
func VolumeNamespacePredicate(namespace string) predicate.Predicate {
	return predicate.NewPredicateFuncs(
		func(obj client.Object) bool {
			return obj.GetNamespace() == namespace
		},
	)
}

// SetupWithManager registers the Volume controller with the manager. It always
// watches Volume CRs, and watches owned TopoLVM LogicalVolumes only when an
// LVMS provisioner is configured. TopoLVM is optional, so registering that
// watch without LVMS would make manager startup depend on an absent CRD.
func (r *VolumeReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.Recorder == nil {
		r.Recorder = mgr.GetLocalManager().GetEventRecorder(volumeControllerName)
	}
	builder := mcbuilder.ControllerManagedBy(mgr).
		For(&v1alpha1.Volume{},
			mcbuilder.WithPredicates(VolumeNamespacePredicate(r.VolumeNamespace)),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false))

	if r.hasLVMSProvisioner() {
		logicalVolumeMetadata := &metav1.PartialObjectMetadata{}
		logicalVolumeMetadata.SetGroupVersionKind(logicalVolumeGVK)
		builder = builder.WatchesMetadata(
			logicalVolumeMetadata,
			mchandler.EnqueueRequestsFromMapFunc(r.mapLogicalVolumeToVolume),
			mcbuilder.WithPredicates(logicalVolumeOwnerPredicate()),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false),
		)
	}

	return builder.Complete(r)
}

func (r *VolumeReconciler) hasLVMSProvisioner() bool {
	_, err := r.VendorProvisioners.Lookup(lvmsProvider)
	return err == nil
}

func logicalVolumeOwnerPredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj.GetAnnotations()[logicalVolumeOwnerAnnotation] != ""
	})
}

func (r *VolumeReconciler) mapLogicalVolumeToVolume(_ context.Context, obj client.Object) []reconcile.Request {
	volumeName := obj.GetAnnotations()[logicalVolumeOwnerAnnotation]
	if volumeName == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: r.VolumeNamespace,
		Name:      volumeName,
	}}}
}

// setVendorProvisionedCondition upserts the VendorProvisioned condition.
// Uses apimeta.SetStatusCondition which preserves LastTransitionTime when
// the status hasn't changed, but always updates Reason and Message so
// repeated failures reflect the latest error.
// deleteFailureCondition maps a vendor delete error to the VendorProvisioned
// condition reason and message. Messages are fixed text: vendor errors can
// carry backend detail, so they stay in the operator log only.
func deleteFailureCondition(err error) (reason, message string) {
	if errors.Is(err, ErrVendorNFSDeletionFallbackConfig) {
		return vastNFSReasonDeletionConfigInvalid, vastNFSDeletionFallbackConfigMessage
	}
	// Pure deletion cannot proceed when the tenant no longer resolves to the
	// allocation that holds the filesystem. That needs a human, and the message
	// names both Realms.
	if errors.Is(err, ErrPureTenantConfig) {
		return pureReasonConfigurationUnavailable, err.Error()
	}
	return "VendorDeleteFailed", "Vendor volume deletion failed; see operator logs"
}

func setVendorProvisionedCondition(conditions *[]metav1.Condition, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(conditions, metav1.Condition{
		Type:    string(v1alpha1.VolumeConditionVendorProvisioned),
		Status:  status,
		Reason:  reason,
		Message: message,
	})
}
