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

	"k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	cluster "sigs.k8s.io/controller-runtime/pkg/cluster"
	controllerutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mc "sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// osacVolumeFinalizer is the finalizer the Volume resource controller adds so
// it can deprovision the backend volume before the CR is deleted. It is owned
// by this controller only, so it lives here rather than in volume_names.go
// (which holds identifiers shared with the feedback controller).
const osacVolumeFinalizer = "osac.openshift.io/volume-finalizer"

// statusStampPollInterval is the requeue delay when provider/protocol have not
// yet been stamped by the fulfillment-service. Kept short because the stamp
// typically lands within a second of CR creation.
const statusStampPollInterval = 2 * time.Second

// VendorProvisioner abstracts vendor storage array operations. Unlike other
// OSAC resources that provision through AAP (RunProvisioningLifecycle), volumes
// are provisioned by calling the vendor CSI controller directly. This interface
// decouples the controller from the vendor implementation, allowing a mock for
// testing and development while the real vendor CSI client is wired in PR #3.
type VendorProvisioner interface {
	CreateVolume(ctx context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error)
	DeleteVolume(ctx context.Context, req VendorDeleteVolumeRequest) error
}

// VendorCreateVolumeRequest carries the provider-neutral parameters needed to
// provision a volume. Provider and Protocol are resolved by the
// fulfillment-service before the Volume CR is created; the operator passes
// them through to the selected implementation without re-resolving.
// Tenant and Tier let the vendor implementation select the per-tenant
// credentials and construct the per-tenant/per-tier vendor resource references
// (e.g. the VAST subsystem/view name) without re-deriving them.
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
	Tenant         string
	VendorContext  map[string]string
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
	targetCluster      mc.ClusterName
}

// NewVolumeReconciler creates a new reconciler for Volume resources. The
// volumeNamespace controls which namespace the controller watches; in
// production this is set via OSAC_VOLUME_NAMESPACE (same as the Helm release
// namespace), defaulting to "osac-volume" for local development.
func NewVolumeReconciler(
	mgr mcmanager.Manager,
	volumeNamespace string,
	targetCluster mc.ClusterName,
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
		targetCluster:      targetCluster,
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

// volumeIsOwnedByComputeInstance reports whether a Volume carries a
// ComputeInstance owner — the VMaaS flavor, whose storage is a DataVolume
// rather than a vendor volume.
func volumeIsOwnedByComputeInstance(vol *v1alpha1.Volume) bool {
	return vol.Spec.ComputeInstance != nil
}

// handleUpdate dispatches a non-deleted Volume to the handler of its flavor.
// Update and delete are the only lifecycle phases; owner kinds are the axis
// that grows (ComputeInstance today, Cluster and BareMetalInstance later),
// so the dispatch on the owner lives here rather than in Reconcile.
func (r *VolumeReconciler) handleUpdate(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	switch {
	case volumeIsOwnedByComputeInstance(vol):
		// Owned VM disks follow the DataVolume lifecycle: their phase and
		// failure reasons are derived from the DataVolume on the VM target
		// cluster, never from the vendor provisioner.
		return r.observeOwnedVolume(ctx, vol)
	default:
		return r.handleVendorUpdate(ctx, vol)
	}
}

// handleDelete dispatches a deleting Volume to the handler of its flavor.
// See handleUpdate for why the owner dispatch lives here.
func (r *VolumeReconciler) handleDelete(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	switch {
	case volumeIsOwnedByComputeInstance(vol):
		return r.markOwnedVolumeDeleting(ctx, vol)
	default:
		return r.handleVendorDelete(ctx, vol)
	}
}

// handleVendorUpdate runs the ownerless (CaaS/CSI) lifecycle: it ensures the
// finalizer is present, sets the initial phase to Progressing, and delegates
// to vendor provisioning if the volume has not yet reached Ready.
func (r *VolumeReconciler) handleVendorUpdate(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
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
	// reset to Progressing here.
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
// the fulfillment-service.
func (r *VolumeReconciler) handleProvisioning(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	// No vendor provisioner configured (OSAC_VENDOR_CONTROLLERS unset). Leave the
	// volume in Progressing and skip provisioning instead of dereferencing a nil
	// provisioner. Most setups (including LVMS/dev) run without a vendor storage
	// backend configured; the Volume controller must not take the operator or
	// other controllers down when it is unconfigured. Provisioning resumes once a
	// vendor controller is configured.
	if len(r.VendorProvisioners) == 0 {
		log.Info("no vendor provisioner configured; leaving volume in Progressing (provisioning skipped)")
		vol.Status.Phase = v1alpha1.VolumePhaseProgressing
		return ctrl.Result{}, nil
	}

	provider := resolvedVolumeProvider(vol)
	provisioner, err := r.VendorProvisioners.Lookup(provider)
	if err != nil {
		log.Error(err, "volume provider is not implemented", "provider", provider)
		vol.Status.Phase = v1alpha1.VolumePhaseFailed
		setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "ProviderNotImplemented", err.Error())
		return ctrl.Result{}, nil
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
	})
	if err != nil {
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

func (r *VolumeReconciler) failProvisioning(vol *v1alpha1.Volume, message string) (ctrl.Result, error) {
	vol.Status.Phase = v1alpha1.VolumePhaseFailed
	now := metav1.Now()
	vol.Status.StateTransitionTime = &now
	setVendorProvisionedCondition(&vol.Status.Conditions, metav1.ConditionFalse, "ProvisioningFailed", message)
	return ctrl.Result{}, nil
}

// handleVendorDelete runs the ownerless (CaaS/CSI) deletion: it calls the
// vendor to deprovision the volume from the backend array, then removes the
// resource controller's finalizer. If deprovisioning fails the error is
// returned so the reconciler retries on the next cycle.
func (r *VolumeReconciler) handleVendorDelete(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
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
		err = provisioner.DeleteVolume(ctx, VendorDeleteVolumeRequest{
			Name:           vol.Name,
			UID:            string(vol.UID),
			VendorVolumeID: vol.Status.VendorVolumeID,
			Provider:       provider,
			Tenant:         vol.GetAnnotations()[osacTenantKey],
			VendorContext:  vol.Status.VendorContext,
		})
		if err != nil {
			log.Error(err, "vendor deprovisioning failed")
			return ctrl.Result{}, err
		}
		log.Info("vendor deprovisioning succeeded", "vendorVolumeID", vol.Status.VendorVolumeID)
	}

	vol.Status.Phase = v1alpha1.VolumePhaseDeleted
	now := metav1.Now()
	vol.Status.StateTransitionTime = &now

	return ctrl.Result{}, nil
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

	// Watch DataVolumes on the VM target cluster so import progress and
	// failures reach the Volume CR without waiting for a periodic re-sync.
	// The cluster filter keeps the watch on the configured target only; the
	// engagement defaults resolve the local-cluster case (no remote
	// kubeconfig configured) versus the provider-cluster case. Like the
	// optional TopoLVM watch above, the registration is skipped when the
	// watched cluster does not serve the CDI API: vendor-only installs run
	// the Volume controller without CDI, and a watch on an absent CRD would
	// fail operator startup.
	if r.targetClusterServesDataVolumes() {
		dataVolumeMetadata := &metav1.PartialObjectMetadata{}
		dataVolumeMetadata.SetGroupVersionKind(cdiv1.SchemeGroupVersion.WithKind("DataVolume"))
		builder = builder.WatchesMetadata(
			dataVolumeMetadata,
			mchandler.EnqueueRequestsFromMapFunc(r.mapDataVolumeToVolume),
			mcbuilder.WithPredicates(dataVolumeOwnerPredicate()),
			mcbuilder.WithClusterFilter(func(name mc.ClusterName, _ cluster.Cluster) bool {
				return name == r.targetCluster
			}),
		)
	}

	return builder.Complete(r)
}

// targetClusterServesDataVolumes reports whether the configured VM target
// cluster exposes the CDI DataVolume API. A target without the API (a
// vendor-only install) disables the watch, not the controller; a target
// that cannot be queried at startup also skips the watch but says so —
// observation keeps converging on the requeue interval until the operator
// restarts with the target reachable.
func (r *VolumeReconciler) targetClusterServesDataVolumes() bool {
	log := ctrllog.Log.WithName("volume-controller")
	cluster, err := r.mgr.GetCluster(context.Background(), r.targetCluster)
	if err != nil {
		log.Error(err, "cannot resolve the VM target cluster; DataVolume watch disabled",
			"cluster", r.targetCluster)
		return false
	}
	dataVolumeKind := cdiv1.SchemeGroupVersion.WithKind("DataVolume").GroupKind()
	_, err = cluster.GetRESTMapper().RESTMapping(dataVolumeKind, cdiv1.SchemeGroupVersion.Version)
	switch {
	case err == nil:
		return true
	case apimeta.IsNoMatchError(err):
		log.Info("VM target cluster does not serve the CDI API; DataVolume watch disabled",
			"cluster", r.targetCluster)
		return false
	default:
		log.Error(err, "cannot query the VM target cluster for the CDI API; DataVolume watch disabled",
			"cluster", r.targetCluster)
		return false
	}
}

// dataVolumeOwnerPredicate passes DataVolumes carrying the storage-volume-id
// annotation — only disks the operator's create path manages can map back to
// a Volume CR.
func dataVolumeOwnerPredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj.GetAnnotations()[dataVolumeStorageVolumeIDAnnotation] != ""
	})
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
func setVendorProvisionedCondition(conditions *[]metav1.Condition, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(conditions, metav1.Condition{
		Type:    string(v1alpha1.VolumeConditionVendorProvisioned),
		Status:  status,
		Reason:  reason,
		Message: message,
	})
}
