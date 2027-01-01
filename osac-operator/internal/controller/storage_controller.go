/*
Copyright 2025.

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
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"google.golang.org/grpc"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	crsource "sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mc "sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	storageFinalizer                       = "osac.openshift.io/storage"
	clusterStorageFinalizer                = "osac.openshift.io/cluster-storage"
	storageControllerName                  = "storage-controller"
	cspManagedTenantValue                  = "csp-managed"
	tenantReasonVASTNFSPreparationNotReady = "VASTNFSPreparationNotReady"
)

// StorageBackendsClient is a narrow subset of the generated privatev1.StorageBackendsClient
// used to check whether any storage backend is registered (List) and to resolve a single
// backend's provider and connection details by ID (Get). The generated client satisfies
// this interface automatically; it is defined here to allow test mocking.
type StorageBackendsClient interface {
	List(ctx context.Context, in *privatev1.StorageBackendsListRequest, opts ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error)
	Get(ctx context.Context, in *privatev1.StorageBackendsGetRequest, opts ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error)
}

// StorageTiersLister is a narrow subset of the generated privatev1.StorageTiersClient
// used to list tier definitions. The generated client satisfies this interface
// automatically; it is defined here to allow test mocking (mirrors StorageBackendsClient).
type StorageTiersLister interface {
	List(ctx context.Context, in *privatev1.StorageTiersListRequest, opts ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error)
}

// SecretsClient is a narrow subset of the generated privatev1.SecretsClient used to
// resolve a storage backend's password from a referenced Secret (Get) when the backend
// supplies password_secret instead of an inline password. The generated client satisfies
// this interface automatically; it is defined here to allow test mocking (mirrors
// StorageBackendsClient).
type SecretsClient interface {
	Get(ctx context.Context, in *privatev1.SecretsGetRequest, opts ...grpc.CallOption) (*privatev1.SecretsGetResponse, error)
}

// StorageReconciler reconciles storage lifecycle on Tenant CRs.
// It owns StorageBackendReady, ClusterStorageReady, and StorageReady conditions,
// status.storageClasses, status.storageBackendJobs, and status.clusterStorageJobs on the Tenant CR.
type StorageReconciler struct {
	client.Client
	APIReader              client.Reader
	Scheme                 *runtime.Scheme
	Recorder               events.EventRecorder
	tenantNamespace        string
	mgr                    mcmanager.Manager
	targetCluster          mc.ClusterName
	BackendProvider        provisioning.ProvisioningProvider
	ClusterStorageProvider provisioning.ProvisioningProvider
	StatusPollInterval     time.Duration
	MaxJobHistory          int
	// BackendsClient queries the fulfillment service Backend API to determine whether
	// a storage backend is registered (List, via backendRegistered()) and to resolve
	// a backend's connection details by ID (Get, via resolveTierDefinitions). When
	// nil (no gRPC connection configured), both backward compatible with
	// environments that run without a fulfillment service connection (e.g.
	// prepare-tenant.sh).
	BackendsClient StorageBackendsClient
	// TiersClient queries the fulfillment service Tier API. When nil, tier
	// validation and extra_vars injection are both skipped — backward compatible
	// with environments without a fulfillment service connection.
	TiersClient StorageTiersLister
	// SecretsClient resolves a storage backend's password from a referenced Secret
	// when the backend supplies password_secret instead of an inline password. When
	// nil, backends that rely on password_secret are skipped (see resolveTierDefinitions);
	// backends with an inline password are unaffected.
	SecretsClient SecretsClient
	// CSIInstallEnabled reports whether the CSIInstallReconciler launches a
	// CSI install job for each Ready ClusterOrder. When true, handleCaaSUpdate
	// launches no cluster storage job for a ClusterOrder until its
	// CSIDriverReady condition is True.
	CSIInstallEnabled bool
	// VMaaSCSIDriverInstallEnabled reports whether the Tenant storage-dispatch AAP
	// jobs receive the csi_driver_install_enabled extra var, which makes the
	// osac.service.csi_driver_install role install the OSAC CSI driver during
	// tenant onboarding. Stage 1 (backend provisioning) and the Tenant call
	// site of Stage 2 (cluster storage) both carry the flag; the
	// ClusterOrder/CaaS call site never does, because its playbook path never
	// runs the install role.
	VMaaSCSIDriverInstallEnabled bool
	// VASTNFSSecretsClient resolves the tenant's VAST NFS configuration bundle.
	// It is separate from SecretsClient because backend password resolution only
	// needs Get, while the tenant bundle lookup requires a bounded List followed
	// by Get.
	VASTNFSSecretsClient VASTNFSSecretsClient

	catalogMu     sync.RWMutex
	cachedCatalog *storageCatalogSnapshot
	catalogEvents chan event.TypedGenericEvent[*v1alpha1.Tenant]
}

// +kubebuilder:rbac:groups=osac.openshift.io,resources=tenants,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=tenants/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=tenants/finalizers,verbs=update
// +kubebuilder:rbac:groups=osac.openshift.io,resources=clusterorders,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=computeinstances,verbs=get;list;watch
// +kubebuilder:rbac:groups=osac.openshift.io,resources=volumes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups=hypershift.openshift.io,resources=hostedcontrolplanes,verbs=get;list;watch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

func NewStorageReconciler(
	mgr mcmanager.Manager,
	tenantNamespace string,
	targetCluster mc.ClusterName,
	backendProvider provisioning.ProvisioningProvider,
	clusterStorageProvider provisioning.ProvisioningProvider,
	statusPollInterval time.Duration,
	maxJobHistory int,
) *StorageReconciler {
	if mgr == nil {
		panic("mgr must not be nil")
	}

	if statusPollInterval == 0 {
		statusPollInterval = 30 * time.Second
	}

	if maxJobHistory <= 0 {
		maxJobHistory = provisioning.DefaultMaxJobHistory
	}

	return &StorageReconciler{
		Client:                 mgr.GetLocalManager().GetClient(),
		APIReader:              mgr.GetLocalManager().GetAPIReader(),
		Scheme:                 mgr.GetLocalManager().GetScheme(),
		Recorder:               mgr.GetLocalManager().GetEventRecorder(storageControllerName),
		tenantNamespace:        tenantNamespace,
		mgr:                    mgr,
		targetCluster:          targetCluster,
		BackendProvider:        backendProvider,
		ClusterStorageProvider: clusterStorageProvider,
		StatusPollInterval:     statusPollInterval,
		MaxJobHistory:          maxJobHistory,
		catalogEvents:          make(chan event.TypedGenericEvent[*v1alpha1.Tenant], 1),
	}
}

func (r *StorageReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	tenant := &v1alpha1.Tenant{}
	if err := r.Get(ctx, req.NamespacedName, tenant); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if val, exists := tenant.Annotations[osacManagementStateAnnotation]; tenant.ObjectMeta.DeletionTimestamp.IsZero() && exists && val == ManagementStateUnmanaged {
		log.Info("skipping storage reconciliation — management state is Unmanaged")
		return ctrl.Result{}, nil
	}

	if tenant.Status.Phase != v1alpha1.TenantPhaseReady && tenant.ObjectMeta.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	log.Info("start storage reconcile")

	oldstatus := tenant.Status.DeepCopy()

	var res ctrl.Result
	var err error
	if tenant.ObjectMeta.DeletionTimestamp.IsZero() {
		res, err = r.handleUpdate(ctx, tenant)
	} else {
		res, err = r.handleDelete(ctx, tenant)
	}

	if !equality.Semantic.DeepEqual(tenant.Status, *oldstatus) {
		log.Info("storage status requires update")
		if updateErr := r.patchTenantStorageStatus(ctx, client.ObjectKeyFromObject(tenant), tenant.Status); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
	}

	log.Info("end storage reconcile")
	return res, err
}

var storageOwnedConditionTypes = []v1alpha1.TenantConditionType{
	v1alpha1.TenantConditionStorageReady,
	v1alpha1.TenantConditionStorageBackendReady,
	v1alpha1.TenantConditionClusterStorageReady,
}

// patchTenantStorageStatus persists computed storage fields from a fresh read so
// concurrent status fields owned by other controllers are preserved.
func (r *StorageReconciler) patchTenantStorageStatus(ctx context.Context, key client.ObjectKey, computed v1alpha1.TenantStatus) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &v1alpha1.Tenant{}
		if err := r.APIReader.Get(ctx, key, latest); err != nil {
			return err
		}
		base := latest.DeepCopy()
		latest.Status.StorageClasses = computed.StorageClasses
		latest.Status.StorageBackends = computed.StorageBackends
		latest.Status.ClusterStorage = computed.ClusterStorage
		latest.Status.StorageBackendJobs = computed.StorageBackendJobs
		latest.Status.ClusterStorageJobs = computed.ClusterStorageJobs
		for _, condType := range storageOwnedConditionTypes {
			if c := apimeta.FindStatusCondition(computed.Conditions, string(condType)); c != nil {
				apimeta.SetStatusCondition(&latest.Status.Conditions, *c)
			} else {
				apimeta.RemoveStatusCondition(&latest.Status.Conditions, string(condType))
			}
		}
		return r.Status().Patch(ctx, latest, client.MergeFrom(base))
	})
}

func (r *StorageReconciler) patchClusterOrderStorageStatus(ctx context.Context, key client.ObjectKey, computed v1alpha1.ClusterOrderStatus) error {
	_, err := r.writeClusterOrderStorageStatus(ctx, key, computed, false)
	return err
}

// patchProvisioningClusterOrderStorageStatus is patchClusterOrderStorageStatus
// for the provisioning path, which runs only once the CSI gate is open or
// disabled. It also replaces a ClusterStorageReady reason the gate left, which
// a lagging cached copy may not show, and sets the written ClusterStorageReady
// condition on co so the Tenant summary matches the ClusterOrder.
func (r *StorageReconciler) patchProvisioningClusterOrderStorageStatus(ctx context.Context, co *v1alpha1.ClusterOrder) error {
	written, err := r.writeClusterOrderStorageStatus(ctx, client.ObjectKeyFromObject(co), co.Status, true)
	if err != nil {
		return err
	}
	if written != nil {
		apimeta.SetStatusCondition(&co.Status.Conditions, *written)
	}
	return nil
}

// writeClusterOrderStorageStatus writes the computed storage jobs and
// conditions onto the latest ClusterOrder. With clearHold it also replaces a
// held ClusterStorageReady reason and returns the ClusterStorageReady
// condition as written.
func (r *StorageReconciler) writeClusterOrderStorageStatus(ctx context.Context, key client.ObjectKey, computed v1alpha1.ClusterOrderStatus, clearHold bool) (*metav1.Condition, error) {
	var written *metav1.Condition
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &v1alpha1.ClusterOrder{}
		if err := r.APIReader.Get(ctx, key, latest); err != nil {
			return err
		}
		base := latest.DeepCopy()
		latest.Status.ClusterStorageJobs = computed.ClusterStorageJobs
		for _, c := range computed.Conditions {
			apimeta.SetStatusCondition(&latest.Status.Conditions, c)
		}
		written = nil
		if clearHold {
			clearHeldClusterStorageReason(latest)
			if cond := apimeta.FindStatusCondition(latest.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionClusterStorageReady)); cond != nil {
				written = cond.DeepCopy()
			}
		}
		return r.Status().Patch(ctx, latest, client.MergeFrom(base))
	})
	return written, err
}

// withVMaaSCSIDriverInstallEnabled returns ctx carrying the
// csi_driver_install_enabled AAP extra var when the tenant-dispatch CSI
// driver install gate is enabled. The AAP provider merges the context's
// extra vars into the job launch payload as top-level variables, which is
// what playbook_osac_create_tenant_storage_backend.yml and the Tenant call
// site of playbook_osac_create_tenant_cluster_storage.yml read. The role's
// own convergence pre-check makes repeated launches safe.
func (r *StorageReconciler) withVMaaSCSIDriverInstallEnabled(ctx context.Context) context.Context {
	if !r.VMaaSCSIDriverInstallEnabled {
		return ctx
	}
	return provisioning.WithAAPExtraVars(ctx, map[string]any{
		"csi_driver_install_enabled": true,
	})
}

// handleBackendReadinessWithVASTNFS evaluates backend readiness and updates
// StorageBackendReady. It returns (hubSecretReady, result, stop, error):
//   - hubSecretReady: whether the hub Secret exists (needed for Stage 2 retry logic)
//   - result: ctrl.Result to return when stop is true
//   - stop: when true, the caller should return (result, err) immediately
//   - error: any unexpected failure
//
// tierDefinitions carries the resolved tier catalog from the Tier API.
func (r *StorageReconciler) handleBackendReadinessWithVASTNFS(
	ctx context.Context,
	tenant *v1alpha1.Tenant,
	tenantName string,
	tierDefinitions []provisioning.TierDefinition,
	preparations *tenantVASTNFSPreparationResolution,
) (hubSecretReady bool, result ctrl.Result, stop bool, err error) {
	readiness, err := r.storageBackendReadiness(ctx, tenantName, tierDefinitions, preparations)
	if err != nil {
		return false, ctrl.Result{}, true, err
	}
	tenant.Status.StorageBackends = readiness.statuses
	hubSecretReady = readiness.hubSecretsReady
	readinessMessage := formatStorageBackendReadinessMessage(readiness.statuses, readiness.allReady)
	var delegatedBackends map[string]struct{}
	if preparations != nil {
		delegatedBackends = preparations.DelegatedBackends
	}

	if readiness.allReady {
		tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
			metav1.ConditionTrue,
			v1alpha1.TenantReasonFound,
			readinessMessage)
		return true, ctrl.Result{}, false, nil
	}

	// A missing or invalid VAST NFS preparation record must hold only the NFS
	// path. It is not repaired by the legacy backend job (which cannot create the
	// customer-owned record), so let unrelated VMaaS/CaaS work continue while
	// reporting backend readiness as false.
	if hubSecretReady {
		tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
			metav1.ConditionFalse,
			tenantReasonVASTNFSPreparationNotReady,
			readinessMessage)
		return true, ctrl.Result{}, false, nil
	}

	// Hub Secret absent: query Backend API to decide the provisioning path.
	// This avoids triggering AAP when AAP is configured for compute provisioning
	// but no storage backend is registered.
	backendRegistered, err := r.backendRegistered(ctx)
	if err != nil {
		return false, ctrl.Result{}, true, fmt.Errorf("check backend registration: %w", err)
	}
	switch {
	case backendRegistered && r.BackendProvider != nil:
		// Backend registered and AAP available: provision the hub Secret.
		tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
			metav1.ConditionFalse,
			v1alpha1.TenantReasonNotFound,
			fmt.Sprintf("%s; Hub Secret for tenant %q not found", readinessMessage, tenantName))
		// Tenant-prepared VAST NFS tiers do not use the legacy backend
		// provisioning job. Exclude them and their otherwise-unused backend
		// connections so the job only receives inputs it can provision.
		backendTiers := tiersWithoutDelegatedVASTNFS(tierDefinitions, delegatedBackends)
		backendCtx := r.withVMaaSCSIDriverInstallEnabled(withStorageCatalogForTiers(
			ctx,
			backendTiers,
			delegatedBackendIDsNotUsedByTiers(backendTiers, delegatedBackends),
		))
		provResult, provErr := r.handleBackendProvisioning(backendCtx, tenant)
		return false, provResult, true, provErr
	case backendRegistered:
		// Backend registered but no AAP: cannot provision hub Secret.
		tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
			metav1.ConditionFalse,
			v1alpha1.TenantReasonBackendConfiguredNoProvider,
			fmt.Sprintf("%s; storage backend is registered but no AAP is configured to provision the hub Secret for tenant %q", readinessMessage, tenantName))
		return false, ctrl.Result{}, true, nil
	default:
		// Fall through to Stage 2 so the controller resolves StorageClasses from
		// manually labeled SCs. Distinguish the two sub-states so operators can tell
		// whether the fulfillment service is reachable.
		if r.BackendsClient == nil {
			// No gRPC connection configured: backend status is unknown.
			// Normal for prepare-tenant.sh environments without a fulfillment service.
			tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
				metav1.ConditionFalse,
				v1alpha1.TenantReasonNoProvider,
				readinessMessage+"; no fulfillment service connection configured; storage backend status unknown")
		} else {
			// Connected to fulfillment service but no backend is registered yet.
			tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
				metav1.ConditionFalse,
				v1alpha1.TenantReasonNoProvider,
				readinessMessage+"; no storage backend registered")
		}
		return false, ctrl.Result{}, false, nil
	}
}

// handleUpdate reconciles Tenant storage readiness and provisioning across the
// VMaaS target cluster and any CaaS ClusterOrders owned by the Tenant.
func (r *StorageReconciler) handleUpdate(ctx context.Context, tenant *v1alpha1.Tenant) (result ctrl.Result, resultErr error) {
	log := ctrllog.FromContext(ctx)
	tenantName := tenant.GetName()

	log.Info("handling storage update for Tenant", "name", tenantName)

	if !controllerutil.ContainsFinalizer(tenant, storageFinalizer) {
		controllerutil.AddFinalizer(tenant, storageFinalizer)
		if err := r.Update(ctx, tenant); err != nil {
			return ctrl.Result{}, err
		}
	}

	// Resolved once here, before Stage 1 (which can return early via
	// backend readiness), so both tier-coverage validation and
	// every downstream AAP call in this reconcile see the same result without
	// re-fetching.
	ctx, osacTiers, cspTiers, skippedOSACTiers, tierErr := r.resolveTenantTierContext(ctx, tenantName)

	// Handle individual ClusterOrder deletions while the Tenant is still
	// alive. When a ClusterOrder is deleted, mapClusterOrderToTenant
	// triggers Tenant reconciliation, and we clean up cluster-side storage
	// for that specific cluster here.
	//
	// This runs BEFORE Stage 1 so that early returns from backend readiness
	// or StorageClass resolution cannot prevent CaaS cluster cleanup.
	// When the HostedControlPlane is already gone (kubeconfig==nil), there
	// is nothing to deprovision on the cluster side and the finalizer can
	// be removed immediately. When no ClusterStorageProvider is configured,
	// the finalizer is also removed without attempting AAP cleanup (OSAC-4340).
	caasDelResult, caasDelErr := r.handleCaaSDelete(ctx, tenant, false)
	if caasDelErr != nil || caasDelResult.RequeueAfter > 0 {
		return caasDelResult, caasDelErr
	}

	// Guard: when tier resolution failed, do not proceed — downstream AAP
	// calls would run without storage_tier_definitions and
	// storage_backend_connections, and pure-CSP reconciles would fall through
	// with empty tierDefinitions and wipe status.storageClasses.
	// CaaS cluster deletion (above) already ran and is unaffected.
	if tierErr != nil {
		log.Error(tierErr, "tier resolution failed, deferring storage provisioning until fulfillment service recovers",
			"tenant", tenantName)
		tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
			metav1.ConditionFalse,
			"TierResolutionFailed",
			fmt.Sprintf("Storage tier definitions could not be resolved from the fulfillment service: %v", tierErr))
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}

	// Resolve tenant preparation only after per-ClusterOrder teardown has had a
	// chance to run. SecretsService latency or a temporarily unavailable
	// backend lookup must not delay cluster cleanup.
	vastNFSPreparations := resolveTenantVASTNFSPreparations(
		ctx, tenantName, osacTiers, r.BackendsClient, r.VASTNFSSecretsClient,
	)
	defer func() {
		if resultErr == nil {
			result = r.pollVASTNFSPreparations(result, vastNFSPreparations)
		}
	}()
	vmaasTiers := tiersWithoutDelegatedVASTNFS(osacTiers, vastNFSPreparations.DelegatedBackends)
	caasTiers := tiersWithReadyVASTNFSPreparation(osacTiers, vastNFSPreparations.UnreadyBackends)
	vmaasCtx := r.withVMaaSCSIDriverInstallEnabled(withStorageCatalogForTiers(
		ctx, vmaasTiers,
		delegatedBackendIDsNotUsedByTiers(vmaasTiers, vastNFSPreparations.DelegatedBackends),
	))
	// Keep prepared NFS tiers in the Stage 2 catalog so AAP can create their
	// StorageClasses, but do not send their unused backend-admin connections.
	// If that backend also serves another tier, retain its connection for that
	// non-delegated tier.
	caasConnectionTiers := tiersWithoutDelegatedVASTNFS(caasTiers, vastNFSPreparations.DelegatedBackends)
	caasCtx := withStorageCatalogForTiers(
		ctx, caasTiers,
		delegatedBackendIDsNotUsedByTiers(caasConnectionTiers, vastNFSPreparations.DelegatedBackends),
	)

	cspResolved, pureCSP, err := r.handleCSPStorageOnboarding(ctx, tenant, tenantName, osacTiers, cspTiers, skippedOSACTiers)
	if err != nil || pureCSP {
		return ctrl.Result{}, err
	}

	// Stage 1: check hub Secret and route provisioning based on backend registration.
	// stop is always true when err is non-nil (readiness handler invariant).
	hubSecretReady, stageResult, stop, err := r.handleBackendReadinessWithVASTNFS(
		ctx, tenant, tenantName, osacTiers, vastNFSPreparations,
	)
	if stop {
		return stageResult, err
	}
	// Stage 2: resolve StorageClasses on target cluster.
	targetClient, err := getTargetClient(ctx, r.mgr, r.targetCluster)
	if err != nil {
		return ctrl.Result{}, err
	}

	clusterName := string(r.targetCluster)

	scResult, err := getTenantStorageClasses(ctx, targetClient, tenantName)
	if err != nil {
		return ctrl.Result{}, err
	}

	for _, msg := range scResult.duplicateMessages {
		r.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, eventReasonDuplicateStorageClass, eventActionDetectDuplicate, "%s", msg)
	}

	var vmaasResult ctrl.Result
	var vmaasErr error
	vmaasHandled := false
	var hasMissingTiers bool

	if len(scResult.resolved) == 0 {
		reason := v1alpha1.TenantReasonNotFound
		if len(scResult.duplicateMessages) > 0 {
			reason = v1alpha1.TenantReasonMultipleFound
		}
		condMsg := r.appendMissingTierWarnings(tenant, vmaasTiers, nil, scResult.ambiguousTiers, scResult.conditionMessage())
		tenant.SetStatusCondition(v1alpha1.TenantConditionClusterStorageReady,
			metav1.ConditionFalse,
			reason,
			condMsg)
		tenant.Status.StorageClasses = mergeResolvedStorageClasses(cspResolved, nil)
		r.updateTenantVMaaSStorage(tenant, clusterName, false, reason)
		vmaasHandled = true
		if len(scResult.duplicateMessages) == 0 && r.ClusterStorageProvider != nil {
			vmaasResult, vmaasErr = r.handleClusterStorageProvisioning(vmaasCtx, tenant, hubSecretReady)
		}
	} else {
		condMsg := r.appendMissingTierWarnings(tenant, vmaasTiers, scResult.resolved, scResult.ambiguousTiers, scResult.conditionMessage())

		// hasMissingTiers drives the Stage 4 retry
		// (handleClusterStorageProvisioning) and sets the Tenant's VMaaS
		// ClusterStorageReady condition and its VMaaS entry in
		// status.clusterStorage. handleCaaSUpdateWithTiers does not read it; each
		// ClusterOrder's ClusterStorageReady is set there independently.
		missing := missingTierNames(vmaasTiers, scResult.resolved, scResult.ambiguousTiers)
		hasMissingTiers = len(missing) > 0

		condStatus := metav1.ConditionTrue
		vmaasReason := v1alpha1.TenantReasonFound
		if hasMissingTiers {
			condStatus = metav1.ConditionFalse
			vmaasReason = v1alpha1.TenantReasonNotFound
		}
		tenant.SetStatusCondition(v1alpha1.TenantConditionClusterStorageReady, condStatus, vmaasReason, condMsg)
		tenant.Status.StorageClasses = mergeResolvedStorageClasses(cspResolved, scResult.resolved)
		r.updateTenantVMaaSStorage(tenant, clusterName, !hasMissingTiers, vmaasReason)
	}

	if r.ClusterStorageProvider == nil {
		return vmaasResult, vmaasErr
	}

	// Stage 3: provision cluster-side storage on CaaS clusters owned by this tenant.
	// With a ClusterStorageProvider configured, this stage runs when a VMaaS
	// StorageClass resolved. When none resolved, caasBlockedWithoutVMaaSClass
	// decides whether it runs. A failed StorageClass lookup on the VMaaS target
	// returns before this point, so it still blocks this stage. The Tenant's
	// ClusterStorageReady (VMaaS) and each ClusterOrder's ClusterStorageReady
	// are independent of each other.
	if vmaasHandled && r.caasBlockedWithoutVMaaSClass(ctx, tenant, tenantName, hubSecretReady, osacTiers, skippedOSACTiers) {
		return vmaasResult, vmaasErr
	}
	caasResult, caasErr := r.handleCaaSUpdateWithTiers(
		caasCtx, tenant, caasTiers, osacTiers,
		vastNFSPreparations.transientlyUnready(),
		skippedOSACTiers,
	)
	if vmaasHandled {
		return combineStageResults(vmaasResult, vmaasErr, caasResult, caasErr)
	}
	// A cluster that waits or fails must not hold back the Tenant's own storage.
	vmaasResult, vmaasErr = r.pollOrRetryVMaaSStorage(ctx, vmaasCtx, tenant, hubSecretReady, hasMissingTiers)
	return combineStageResults(vmaasResult, vmaasErr, caasResult, caasErr)
}

// pollVASTNFSPreparations requeues the Tenant while it uses a VAST NFS backend
// whose preparation is in SecretsService. SecretsService sends no events, so only
// a poll notices that a preparation was created, corrected or deleted.
func (r *StorageReconciler) pollVASTNFSPreparations(result ctrl.Result, preparations *tenantVASTNFSPreparationResolution) ctrl.Result {
	if len(preparations.DelegatedBackends) == 0 {
		return result
	}
	interval := r.StatusPollInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	return mergeReconcileResult(result, ctrl.Result{RequeueAfter: interval})
}

// pollOrRetryVMaaSStorage follows the Tenant's running class job, or retries
// provisioning for storage tiers that failed to resolve. It runs after the CaaS
// stage so that cluster lifecycle management is never blocked by it.
func (r *StorageReconciler) pollOrRetryVMaaSStorage(
	ctx, vmaasCtx context.Context,
	tenant *v1alpha1.Tenant,
	hubSecretReady, hasMissingTiers bool,
) (ctrl.Result, error) {
	latestClassJob := provisioning.FindLatestJobByType(tenant.Status.ClusterStorageJobs, v1alpha1.JobTypeProvision)
	if latestClassJob != nil && !latestClassJob.State.IsTerminal() {
		return provisioning.PollJob(ctx, r.ClusterStorageProvider, tenant,
			&provisioning.State{Jobs: &tenant.Status.ClusterStorageJobs},
			latestClassJob, r.StatusPollInterval, nil)
	}

	// Dispatch when classes are missing (class management), or when the
	// VMaaS install gate is enabled and no provision job has succeeded for
	// the current config version: the first dispatch is then guaranteed to
	// reach the installer regardless of tier resolution, and a failed job
	// retries through the lifecycle's backoff while its backend is ready.
	// The job itself decides what work remains — the CSI install converges
	// an already-installed release and class management creates only
	// missing classes, so a dispatch with nothing to do is a cheap no-op.
	// A succeeded job with the current version satisfies the check, so
	// reconciles stop dispatching once the work is done. Without the gate
	// there is nothing to install, and fully-resolved tenants stay
	// dispatch-free as before.
	if hasMissingTiers || r.VMaaSCSIDriverInstallEnabled {
		if !hasMissingTiers {
			desiredVersion, err := provisioning.ComputeDesiredConfigVersion(
				provisioning.StorageTierDefinitionsFromContext(vmaasCtx))
			if err != nil {
				// An unreadable version cannot prove the work is done, so
				// dispatch: the idempotent job is the safe fallback.
				ctrllog.FromContext(ctx).Error(err, "failed to compute the storage config version; dispatching without the skip check")
			} else if provisioning.IsConfigApplied(&tenant.Status.ClusterStorageJobs, desiredVersion) {
				return ctrl.Result{}, nil
			}
		}
		return r.handleClusterStorageProvisioning(vmaasCtx, tenant, hubSecretReady)
	}

	return ctrl.Result{}, nil
}

// caasBlockedWithoutVMaaSClass reports whether the CaaS stage must not run when
// no VMaaS StorageClass resolved. The stage runs only when at least one OSAC
// tier definition resolved, no catalog tier was skipped during resolution, and
// Stage 1 reports the storage backends ready (hubSecretReady). When a skipped
// tier holds it back, including when every tier was skipped, it logs the tenant
// and emits a StorageTiersSkipped Warning event.
func (r *StorageReconciler) caasBlockedWithoutVMaaSClass(
	ctx context.Context,
	tenant *v1alpha1.Tenant,
	tenantName string,
	hubSecretReady bool,
	osacTiers []provisioning.TierDefinition,
	skippedOSACTiers bool,
) bool {
	if hubSecretReady && skippedOSACTiers {
		ctrllog.FromContext(ctx).Info("CaaS cluster storage is waiting: a catalog storage tier was skipped during resolution",
			"tenant", tenantName)
		r.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, "StorageTiersSkipped", "Provision",
			"%s", "CaaS cluster storage is waiting: one or more storage tiers in the catalog could not be resolved; the operator log names the tier and backend")
	}
	return !hubSecretReady || len(osacTiers) == 0 || skippedOSACTiers
}

// combineStageResults merges the results of the VMaaS and CaaS stages when both
// ran in one reconcile. A VMaaS error is returned with the VMaaS result;
// otherwise a CaaS error is returned with the CaaS result; otherwise
// RequeueAfter is the smaller positive value of the two, or zero when neither
// is positive.
func combineStageResults(vmaasResult ctrl.Result, vmaasErr error, caasResult ctrl.Result, caasErr error) (ctrl.Result, error) {
	if vmaasErr != nil {
		return vmaasResult, vmaasErr
	}
	if caasErr != nil {
		return caasResult, caasErr
	}
	return mergeReconcileResult(mergeReconcileResult(ctrl.Result{}, vmaasResult), caasResult), nil
}

// clearOSACManagedStorageStatus clears OSAC-managed storage backend status and
// storage conditions when a tenant uses exclusively CSP-managed storage tiers.
func clearOSACManagedStorageStatus(tenant *v1alpha1.Tenant) {
	tenant.Status.StorageBackends = nil
	apimeta.RemoveStatusCondition(&tenant.Status.Conditions, string(v1alpha1.TenantConditionStorageBackendReady))
	apimeta.RemoveStatusCondition(&tenant.Status.Conditions, string(v1alpha1.TenantConditionClusterStorageReady))
}

// canProvisionOSACStorage reports whether OSAC-managed AAP provisioning can proceed.
// When tier and backend gRPC clients are configured, at least one OSAC-managed
// tier must have resolved into ctx; otherwise AAP would be invoked with empty
// storage_tier_definitions and storage_backend_connections.
func (r *StorageReconciler) canProvisionOSACStorage(ctx context.Context) bool {
	if r.TiersClient == nil || r.BackendsClient == nil {
		return true
	}
	return len(provisioning.StorageTierDefinitionsFromContext(ctx)) > 0
}

func tiersWithoutDelegatedVASTNFS(
	tiers []provisioning.TierDefinition,
	delegatedBackends map[string]struct{},
) []provisioning.TierDefinition {
	filtered := make([]provisioning.TierDefinition, 0, len(tiers))
	for _, tier := range tiers {
		_, delegated := delegatedBackends[tier.BackendID]
		if delegated && tier.Provider == storageProviderVAST && tier.Protocol == storageProtocolNFS {
			continue
		}
		filtered = append(filtered, tier)
	}
	return filtered
}

func tiersWithReadyVASTNFSPreparation(
	tiers []provisioning.TierDefinition,
	unreadyBackends map[string]struct{},
) []provisioning.TierDefinition {
	filtered := make([]provisioning.TierDefinition, 0, len(tiers))
	for _, tier := range tiers {
		_, unready := unreadyBackends[tier.BackendID]
		if unready && tier.Provider == storageProviderVAST && tier.Protocol == storageProtocolNFS {
			continue
		}
		filtered = append(filtered, tier)
	}
	return filtered
}

func delegatedBackendIDsNotUsedByTiers(
	tiers []provisioning.TierDefinition,
	delegatedBackends map[string]struct{},
) map[string]struct{} {
	used := make(map[string]struct{}, len(tiers))
	for _, tier := range tiers {
		used[tier.BackendID] = struct{}{}
	}
	drop := make(map[string]struct{})
	for backendID := range delegatedBackends {
		if _, stillUsed := used[backendID]; !stillUsed {
			drop[backendID] = struct{}{}
		}
	}
	return drop
}

func withStorageCatalogForTiers(
	ctx context.Context,
	tiers []provisioning.TierDefinition,
	dropBackendConnections map[string]struct{},
) context.Context {
	ctx = provisioning.WithStorageTierDefinitions(ctx, tiers)
	connections := provisioning.StorageBackendConnectionsFromContext(ctx)
	filtered := make(map[string]provisioning.BackendConnection, len(connections))
	for backendID, connection := range connections {
		if _, drop := dropBackendConnections[backendID]; !drop {
			filtered[backendID] = connection
		}
	}
	return provisioning.WithStorageBackendConnections(ctx, filtered)
}

// handleCaaSUpdateWithTiers provisions cluster-side storage on CaaS clusters
// belonging to this tenant using the eligible tier definitions. allTiers also
// holds the tiers left out because their storage preparation is not ready. A
// cluster is judged by the tiers its class job was launched with, and reports
// the others as skipped, so a tier that becomes ready while the job runs does
// not hold it back. No job is launched while no tier is ready, or while a lookup
// fails transiently, so a tier is never skipped because of a temporary error; the
// ClusterOrder then reports why it waits. A job already launched is still
// followed to its end.
func (r *StorageReconciler) handleCaaSUpdateWithTiers(
	ctx context.Context,
	tenant *v1alpha1.Tenant,
	caasTiers []provisioning.TierDefinition,
	allTiers []provisioning.TierDefinition,
	lookupUnavailable bool,
	skippedOSACTiers bool,
) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	tenantName := tenant.GetName()

	// Tiers dispatched to CaaS guest clusters exclude providers that must
	// never run there (lvms): the guest gets no StorageClass or
	// operator for them, so they are also excluded from the readiness
	// expectation after provisioning. The vmaas target keeps every tier.
	// The filters apply to the NFS-preparation-filtered tiers passed in, so
	// a tier withheld for unready NFS preparation still holds the cluster
	// instead of being reported as skipped.
	caasTiers = filterCaasProvisionableTiers(caasTiers)
	provisionableAllTiers := filterCaasProvisionableTiers(allTiers)

	clusterOrders := &v1alpha1.ClusterOrderList{}
	if err := r.List(ctx, clusterOrders); err != nil {
		return ctrl.Result{}, fmt.Errorf("list ClusterOrders: %w", err)
	}

	retryLookup := false
	for i := range clusterOrders.Items {
		co := &clusterOrders.Items[i]

		if !shouldProcessCaaSStorageCluster(co, tenantName) {
			continue
		}
		if len(allTiers) == 0 && !lookupUnavailable && !r.canProvisionOSACStorage(ctx) &&
			!keepsClusterStorageJob(co.Status.ClusterStorageJobs) {
			continue
		}

		// No storage finalizer is added while the cluster waits: before its first
		// class job there is nothing to clean up, so it can be deleted.
		if reason, message, held := r.clusterStorageHold(ctx, co, lookupUnavailable); held {
			if err := r.patchClusterStorageHeld(ctx, client.ObjectKeyFromObject(co), reason, message); err != nil {
				return ctrl.Result{}, fmt.Errorf("update ClusterOrder %s status: %w", co.Name, err)
			}
			r.upsertTenantClusterStorage(tenant, co.Name, false, reason)
			retryLookup = retryLookup || lookupUnavailable
			continue
		}

		handled, err := r.handleCaaSCatalogState(ctx, tenant, co, allTiers, caasTiers, provisionableAllTiers, skippedOSACTiers)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("update ClusterOrder %s status: %w", co.Name, err)
		}
		if handled {
			continue
		}

		log.Info("processing CaaS cluster storage", "clusterOrder", co.Name, "tenant", tenantName)

		process, err := r.ensureCaaSStorageFinalizer(ctx, co, tenantName)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !process {
			continue
		}

		persistStorageStatus := func() error {
			if err := r.patchProvisioningClusterOrderStorageStatus(ctx, co); err != nil {
				return err
			}
			r.updateTenantClusterStorage(tenant, co)
			return nil
		}

		kubeconfig, err := r.getClusterKubeconfig(ctx, co)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("get kubeconfig for ClusterOrder %s: %w", co.Name, err)
		}

		// Continue to the next ClusterOrder rather than returning so that
		// other clusters for this tenant can still be provisioned. The
		// HostedControlPlane may not be ready yet for this cluster.
		if kubeconfig == nil {
			co.SetStatusCondition(
				string(v1alpha1.ClusterOrderConditionClusterStorageReady),
				metav1.ConditionFalse,
				"Kubeconfig not yet available for CaaS cluster",
				"KubeConfigNotAvailable")
			if err := persistStorageStatus(); err != nil {
				return ctrl.Result{}, fmt.Errorf("update ClusterOrder %s status: %w", co.Name, err)
			}
			continue
		}

		provCtx := provisioning.WithAdminKubeconfig(ctx, string(kubeconfig))
		provCtx = provisioning.WithStorageTierDefinitions(provCtx, caasTiers)
		// Tenant deletion can tear down guest storage while the ClusterOrder is still active.
		provCtx = provisioning.WithAAPExtraVars(provCtx, map[string]any{
			"osac_storage_tenant": map[string]any{
				fieldMetadata: map[string]string{
					fieldName: tenant.Name, fieldNamespace: tenant.Namespace, "uid": string(tenant.UID),
				},
			},
		})

		provResult, provErr := provisioning.RunProvisioningLifecycle(provCtx, r.ClusterStorageProvider, co,
			&provisioning.State{
				Jobs:                 &co.Status.ClusterStorageJobs,
				DesiredConfigVersion: clusterStorageConfigVersion(co.Status.ClusterStorageJobs, caasTiers),
			},
			r.MaxJobHistory, r.StatusPollInterval, nil,
			func() bool {
				return provisioning.CheckAPIServerForNonTerminalProvisionJob(ctx, r.Client,
					client.ObjectKeyFromObject(co), &v1alpha1.ClusterOrder{},
					func(obj client.Object) []v1alpha1.JobStatus {
						return obj.(*v1alpha1.ClusterOrder).Status.ClusterStorageJobs
					})
			},
			func() error {
				return r.patchProvisioningClusterOrderStorageStatus(ctx, co)
			},
		)
		if provErr != nil {
			co.SetStatusCondition(
				string(v1alpha1.ClusterOrderConditionClusterStorageReady),
				metav1.ConditionFalse,
				fmt.Sprintf("Provisioning failed: %v", provErr),
				"ProvisionFailed")
			if updateErr := persistStorageStatus(); updateErr != nil {
				log.Error(updateErr, "failed to update ClusterOrder status after provision error", "clusterOrder", co.Name)
			}
			return provResult, provErr
		}

		if provResult.RequeueAfter > 0 {
			if err := persistStorageStatus(); err != nil {
				return ctrl.Result{}, fmt.Errorf("update ClusterOrder %s status: %w", co.Name, err)
			}
			return provResult, nil
		}

		// Provisioning complete: discover StorageClasses on the CaaS cluster
		caasClient, err := r.buildClientFromKubeconfig(kubeconfig)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("build CaaS client for ClusterOrder %s: %w", co.Name, err)
		}

		// Judge and discover by the tiers this job was launched with (the
		// current list when the job records none), lvms filtered out.
		launchedTiers := launchedStorageTiers(co.Status.ClusterStorageJobs, caasTiers)
		eligibleTiers := filterLaunchedCaasTiers(launchedTiers, allTiers)

		// Only classes for CaaS-provisionable tiers count toward readiness:
		// a leftover local/lvms class from an earlier install must not mark
		// the cluster ready while the network-attached tiers are still
		// missing. A job that launched only excluded tiers counts no class,
		// so the cluster stays not ready; the unrestricted lookup runs only
		// when the launch carries no tier information at all.
		var scResult tierResolutionResult
		switch {
		case len(eligibleTiers) > 0:
			scResult, err = getCaaSStorageClassesForTiers(ctx, caasClient, tenantName, eligibleTiers)
		case len(launchedTiers) > 0:
			scResult = tierResolutionResult{
				errorMessages: []string{
					"the storage job launched only tiers excluded from the CaaS target"},
			}
		default:
			scResult, err = getCaaSStorageClasses(ctx, caasClient, tenantName)
		}
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("get StorageClasses on CaaS cluster %s: %w", co.Name, err)
		}

		for _, msg := range scResult.duplicateMessages {
			r.Recorder.Eventf(co, nil, corev1.EventTypeWarning, eventReasonDuplicateStorageClass, eventActionDetectDuplicate, "%s", msg)
		}

		installedTiers := eligibleTiers
		r.setCaaSStorageReadinessCondition(tenant, co, installedTiers, skippedTierNames(provisionableAllTiers, installedTiers), scResult)

		if err := persistStorageStatus(); err != nil {
			return ctrl.Result{}, fmt.Errorf("update ClusterOrder %s status: %w", co.Name, err)
		}
	}

	if retryLookup {
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}
	return ctrl.Result{}, nil
}

// holdCaaSClusterWithoutReadyTiers holds a cluster whose catalog holds
// CaaS-provisionable tiers while none is ready yet (e.g. its VAST NFS
// preparation is pending) and every ready tier is excluded from the CaaS
// target (lvms). No job is dispatched with an empty tier list: such a job
// could not install the withheld tiers, and a succeeded one would lock the
// cluster at a classless install, because tiers apply only at install. A
// cluster with a kept job is not held; its job is still polled. The
// pollVASTNFSPreparations requeue brings the cluster back once the withheld
// preparation appears. It reports whether the cluster was held.
func (r *StorageReconciler) holdCaaSClusterWithoutReadyTiers(
	ctx context.Context,
	tenant *v1alpha1.Tenant,
	co *v1alpha1.ClusterOrder,
	caasTiers, provisionableAllTiers []provisioning.TierDefinition,
) (bool, error) {
	if len(caasTiers) != 0 || len(provisionableAllTiers) == 0 ||
		keepsClusterStorageJob(co.Status.ClusterStorageJobs) {
		return false, nil
	}
	withheld := skippedTierNames(provisionableAllTiers, caasTiers)
	ctrllog.FromContext(ctx).Info("no CaaS-provisionable tier is ready yet, holding cluster storage provisioning",
		"clusterOrder", co.Name, "tenant", tenant.GetName(), "withheldTiers", withheld)
	message := fmt.Sprintf(
		"Waiting for storage tiers to become ready before provisioning on the guest cluster; not ready: %s",
		strings.Join(withheld, ", "))
	if err := r.patchClusterStorageHeld(ctx, client.ObjectKeyFromObject(co),
		clusterStorageReasonNoReadyTiers, message); err != nil {
		return false, err
	}
	r.upsertTenantClusterStorage(tenant, co.Name, false, clusterStorageReasonNoReadyTiers)
	return true, nil
}

// handleCaaSCatalogState handles a cluster whose dispatch list is empty
// because of the CaaS tier filters, and reports whether it did:
//   - No catalog tier is provisionable on the guest (e.g. only the local/lvms
//     tier is registered for VMaaS disk tests): nothing is provisioned, so
//     the cluster is marked ready (NoProvisionableTiers) instead of
//     dispatching a job with an empty tier list — such a job could never
//     turn ClusterStorageReady=True.
//   - Provisionable tiers exist but none is ready yet (e.g. its VAST NFS
//     preparation is pending): the cluster is held
//     (NoReadyProvisionableTiers), so no empty-tier job locks the guest at a
//     classless install — tiers apply only at install.
//
// Tiers merely held back by unready NFS preparation trigger neither while a
// ready provisionable tier remains. A cluster with a kept job is not held;
// its job is still polled.
func (r *StorageReconciler) handleCaaSCatalogState(
	ctx context.Context,
	tenant *v1alpha1.Tenant,
	co *v1alpha1.ClusterOrder,
	allTiers, caasTiers, provisionableAllTiers []provisioning.TierDefinition,
	skippedOSACTiers bool,
) (bool, error) {
	if len(allTiers) > 0 && len(provisionableAllTiers) == 0 {
		message := "All OSAC-managed storage tiers are excluded from the CaaS target; nothing to provision on the guest cluster"
		if skippedOSACTiers {
			message += "; some storage tiers were skipped during resolution and are not counted"
		}
		// The guest re-enters the loop while the condition stays unchanged,
		// so write only when it changed.
		if co.SetStatusCondition(
			string(v1alpha1.ClusterOrderConditionClusterStorageReady),
			metav1.ConditionTrue,
			message,
			clusterStorageReasonNoProvisionableTiers) {
			ctrllog.FromContext(ctx).Info("all OSAC-managed tiers excluded from the CaaS target, nothing to provision",
				"clusterOrder", co.Name, "tenant", tenant.GetName())
			if err := r.patchClusterStorageReadyCondition(ctx, client.ObjectKeyFromObject(co),
				metav1.ConditionTrue, message, clusterStorageReasonNoProvisionableTiers); err != nil {
				return false, err
			}
		}
		r.updateTenantClusterStorage(tenant, co)
		return true, nil
	}

	return r.holdCaaSClusterWithoutReadyTiers(ctx, tenant, co, caasTiers, provisionableAllTiers)
}

// clusterStorageReasonCSIDriverInstallPending is the ClusterStorageReady
// reason while the ClusterOrder's CSI install job has not succeeded or failed.
const clusterStorageReasonCSIDriverInstallPending = "CSIDriverInstallPending"

// clusterStorageReasonProvisioning is the ClusterStorageReady reason that
// replaces the reason of a held order once it is released, until the storage
// job result or StorageClass discovery sets the condition.
const clusterStorageReasonProvisioning = "ClusterStorageProvisioning"

// clusterStorageReasonNoReadyTiers is the ClusterStorageReady reason while the
// catalog holds CaaS-provisionable tiers but none is ready yet, so no
// provisioning job is launched and the cluster waits for them.
const clusterStorageReasonNoReadyTiers = "NoReadyProvisionableTiers"

// clusterStorageReasonNoProvisionableTiers marks a guest nothing was ever
// provisioned on, so it re-enters provisioning when a provisionable tier appears.
const clusterStorageReasonNoProvisionableTiers = "NoProvisionableTiers"

// clearHeldClusterStorageReason replaces a ClusterStorageReady reason set
// while the order was held for the CSI driver, the VAST NFS preparation or
// tiers that were not ready or provisionable, so it no longer reports that
// once its provisioning runs. Other reasons are left for the storage path to
// update.
func clearHeldClusterStorageReason(co *v1alpha1.ClusterOrder) {
	cond := apimeta.FindStatusCondition(co.Status.Conditions, string(v1alpha1.ClusterOrderConditionClusterStorageReady))
	if cond == nil || (cond.Reason != clusterStorageReasonCSIDriverInstallPending &&
		cond.Reason != v1alpha1.ClusterOrderReasonCSIDriverInstallFailed &&
		cond.Reason != tenantReasonVASTNFSPreparationNotReady &&
		cond.Reason != clusterStorageReasonNoReadyTiers &&
		cond.Reason != clusterStorageReasonNoProvisionableTiers) {
		return
	}
	co.SetStatusCondition(string(v1alpha1.ClusterOrderConditionClusterStorageReady),
		metav1.ConditionFalse, "Provisioning cluster storage", clusterStorageReasonProvisioning)
}

// csiDriverGate reports whether the ClusterOrder's CSIDriverReady condition
// is True and, when it is not, the ClusterStorageReady reason and message.
func csiDriverGate(co *v1alpha1.ClusterOrder) (reason, message string, ready bool) {
	cond := apimeta.FindStatusCondition(co.Status.Conditions, string(v1alpha1.ClusterOrderConditionCSIDriverReady))
	switch {
	case cond != nil && cond.Status == metav1.ConditionTrue:
		return "", "", true
	case cond != nil && cond.Reason == v1alpha1.ClusterOrderReasonCSIDriverInstallFailed:
		return v1alpha1.ClusterOrderReasonCSIDriverInstallFailed,
			fmt.Sprintf("CSI driver install failed: %s", cond.Message), false
	default:
		return clusterStorageReasonCSIDriverInstallPending,
			"Waiting for the CSI install job to install the CSI driver", false
	}
}

// clusterStorageHold reports whether storage work on the cluster must wait, and
// the ClusterStorageReady reason and message for it. The storage job needs the
// CSI driver on the cluster; a CSIDriverReady change requeues the Tenant through
// mapClusterOrderToTenant. A new job also needs at least one ready tier and a
// complete tier lookup.
func (r *StorageReconciler) clusterStorageHold(
	ctx context.Context, co *v1alpha1.ClusterOrder, lookupUnavailable bool,
) (reason, message string, held bool) {
	if r.CSIInstallEnabled {
		if reason, message, ready := csiDriverGate(co); !ready {
			return reason, message, true
		}
	}
	switch {
	case keepsClusterStorageJob(co.Status.ClusterStorageJobs):
		return "", "", false
	case lookupUnavailable:
		return tenantReasonVASTNFSPreparationNotReady, "VAST NFS preparation could not be read, retrying", true
	case !r.canProvisionOSACStorage(ctx):
		return tenantReasonVASTNFSPreparationNotReady, "Waiting for VAST NFS preparation in SecretsService", true
	default:
		return "", "", false
	}
}

// patchClusterStorageHeld sets ClusterStorageReady=False on the latest
// ClusterOrder read from the API server, via patchClusterStorageReadyCondition.
func (r *StorageReconciler) patchClusterStorageHeld(ctx context.Context, key client.ObjectKey, reason, message string) error {
	return r.patchClusterStorageReadyCondition(ctx, key, metav1.ConditionFalse, message, reason)
}

// patchClusterStorageReadyCondition writes only the ClusterStorageReady
// condition onto the latest ClusterOrder read from the API server, so a
// lagging cached copy cannot overwrite conditions other reconcilers own, such
// as the CSIDriverReady the CSIInstallReconciler writes. The patch carries
// the read's resourceVersion, so a write landing after the read causes a
// conflict and a reread instead of being replaced. It skips the write when
// nothing changes, and when the ClusterOrder is already gone although the
// cache still listed it.
func (r *StorageReconciler) patchClusterStorageReadyCondition(
	ctx context.Context,
	key client.ObjectKey,
	conditionStatus metav1.ConditionStatus,
	message, reason string,
) error {
	return client.IgnoreNotFound(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &v1alpha1.ClusterOrder{}
		if err := r.APIReader.Get(ctx, key, latest); err != nil {
			return err
		}
		base := latest.DeepCopy()
		if !latest.SetStatusCondition(string(v1alpha1.ClusterOrderConditionClusterStorageReady),
			conditionStatus, message, reason) {
			return nil
		}
		return r.Status().Patch(ctx, latest, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
	}))
}

// shouldProcessCaaSStorageCluster reports whether the ClusterOrder's storage
// still needs work. Tiers apply when a cluster's storage is installed: once
// ClusterStorageReady is True with installed storage, later tier or
// preparation changes of the tenant do not reprocess the cluster, because its
// class job would not run again. A True condition with reason
// NoProvisionableTiers is not installed storage — nothing was ever
// provisioned — so the cluster re-enters provisioning when a provisionable
// tier appears in the catalog.
func shouldProcessCaaSStorageCluster(co *v1alpha1.ClusterOrder, tenantName string) bool {
	annotation, exists := co.GetAnnotations()[osacTenantKey]
	if !exists || annotation != tenantName || co.Status.Phase != v1alpha1.ClusterOrderPhaseReady ||
		!co.DeletionTimestamp.IsZero() {
		return false
	}
	return !caasStorageReadyTerminal(co)
}

// caasStorageReadyTerminal reports whether co's ClusterStorageReady condition
// is True with a reason that ends the cluster's storage lifecycle: a tier
// install completed, so the one-shot rule applies. A True condition with
// reason NoProvisionableTiers is not terminal: nothing was provisioned, so
// the cluster is reprocessed when the catalog gains a provisionable tier.
func caasStorageReadyTerminal(co *v1alpha1.ClusterOrder) bool {
	cond := apimeta.FindStatusCondition(co.Status.Conditions, string(v1alpha1.ClusterOrderConditionClusterStorageReady))
	if cond == nil || cond.Status != metav1.ConditionTrue {
		return false
	}
	return cond.Reason != clusterStorageReasonNoProvisionableTiers
}

func (r *StorageReconciler) ensureCaaSStorageFinalizer(
	ctx context.Context,
	co *v1alpha1.ClusterOrder,
	tenantName string,
) (bool, error) {
	if controllerutil.ContainsFinalizer(co, clusterStorageFinalizer) {
		return true, nil
	}

	// Refresh before the metadata update so we preserve concurrent status and
	// finalizer changes.
	latest := &v1alpha1.ClusterOrder{}
	reader := client.Reader(r.Client)
	if r.APIReader != nil {
		reader = r.APIReader
	}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(co), latest); err != nil {
		return false, fmt.Errorf("refresh ClusterOrder %s before finalizer update: %w", co.Name, err)
	}
	latestTenant, hasTenant := latest.GetAnnotations()[osacTenantKey]
	if latest.UID != co.UID || !hasTenant || latestTenant != tenantName ||
		latest.Status.Phase != v1alpha1.ClusterOrderPhaseReady || !latest.DeletionTimestamp.IsZero() ||
		caasStorageReadyTerminal(latest) {
		// The object changed after it was listed. Let the next reconcile handle
		// its current owner, lifecycle phase, and storage readiness.
		return false, nil
	}
	*co = *latest
	controllerutil.AddFinalizer(co, clusterStorageFinalizer)
	if err := r.Update(ctx, co); err != nil {
		return false, fmt.Errorf("add storage finalizer to ClusterOrder %s: %w", co.Name, err)
	}
	return true, nil
}

func (r *StorageReconciler) setCaaSStorageReadinessCondition(
	tenant *v1alpha1.Tenant,
	co *v1alpha1.ClusterOrder,
	tiers []provisioning.TierDefinition,
	skippedTiers []string,
	classes tierResolutionResult,
) {
	missing := missingTierNames(tiers, classes.resolved, classes.ambiguousTiers)
	if caasStorageClassesReady(tiers, missing, classes) {
		co.SetStatusCondition(
			string(v1alpha1.ClusterOrderConditionClusterStorageReady),
			metav1.ConditionTrue,
			withSkippedTiers(classes.conditionMessage(), skippedTiers),
			v1alpha1.TenantReasonFound)
		r.Recorder.Eventf(co, nil, corev1.EventTypeNormal, "ClusterStorageProvisioned", "Provision",
			"Storage provisioned on CaaS cluster %s", co.Name)
		if len(skippedTiers) > 0 {
			r.Recorder.Eventf(co, nil, corev1.EventTypeWarning, eventReasonStorageTiersSkipped, "Provision",
				"%s", withSkippedTiers("Storage installed without some tiers", skippedTiers))
		}
		return
	}

	reason := v1alpha1.TenantReasonNotFound
	if len(classes.duplicateMessages) > 0 || len(classes.ambiguousTiers) > 0 {
		reason = v1alpha1.TenantReasonMultipleFound
	}
	message := r.appendMissingTierWarnings(tenant, tiers, classes.resolved, classes.ambiguousTiers, classes.conditionMessage())
	co.SetStatusCondition(
		string(v1alpha1.ClusterOrderConditionClusterStorageReady),
		metav1.ConditionFalse,
		withSkippedTiers(message, skippedTiers),
		reason)
}

// eventReasonStorageTiersSkipped is the ClusterOrder event reason for a
// cluster whose storage was installed without the tiers that were not ready.
const eventReasonStorageTiersSkipped = "StorageTiersSkipped"

// withSkippedTiers appends the skipped tier names to a ClusterOrder message.
// ClusterOrder conditions other than Progressing and ClusterAvailable stay on
// the hub, so the names reach the cloud provider but not the tenant.
func withSkippedTiers(message string, skippedTiers []string) string {
	if len(skippedTiers) == 0 {
		return message
	}
	quoted := make([]string, 0, len(skippedTiers))
	for _, name := range skippedTiers {
		quoted = append(quoted, strconv.Quote(name))
	}
	return fmt.Sprintf("%s; tiers that were not ready when storage was installed were skipped: %s",
		message, strings.Join(quoted, ", "))
}

// storageTiersVersionPrefix starts the ConfigVersion of a ClusterOrder class
// job, which lists the names of the tiers the job was launched with. The job
// record and its tiers are therefore written together.
const storageTiersVersionPrefix = "tiers:"

// keepsClusterStorageJob reports whether the latest class job is running or
// succeeded, so that no new one is launched.
func keepsClusterStorageJob(jobs []v1alpha1.JobStatus) bool {
	latest := provisioning.FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
	return provisioning.HasJobID(latest) && (!latest.State.IsTerminal() || latest.State.IsSuccessful())
}

// clusterStorageConfigVersion returns the ConfigVersion for the next class job
// evaluation. Tiers apply only at install, so a running or succeeded job keeps
// its own version and is never relaunched for a tier change. A first launch,
// or a relaunch after a failure, uses the tiers that are ready now.
func clusterStorageConfigVersion(jobs []v1alpha1.JobStatus, tiers []provisioning.TierDefinition) string {
	if keepsClusterStorageJob(jobs) {
		return provisioning.FindLatestJobByType(jobs, v1alpha1.JobTypeProvision).ConfigVersion
	}
	if len(tiers) == 0 {
		return ""
	}
	names := make([]string, 0, len(tiers))
	for _, tier := range tiers {
		names = append(names, tier.Name)
	}
	sort.Strings(names)
	return storageTiersVersionPrefix + strings.Join(slices.Compact(names), ",")
}

// launchedStorageTiers returns the tiers the latest class job was launched
// with, or current when the job does not record them (launched by an earlier
// operator version, or without a tier catalog).
func launchedStorageTiers(jobs []v1alpha1.JobStatus, current []provisioning.TierDefinition) []provisioning.TierDefinition {
	latest := provisioning.FindLatestJobByType(jobs, v1alpha1.JobTypeProvision)
	if latest == nil {
		return current
	}
	list, ok := strings.CutPrefix(latest.ConfigVersion, storageTiersVersionPrefix)
	if !ok {
		return current
	}
	names := strings.Split(list, ",")
	launched := make([]provisioning.TierDefinition, 0, len(names))
	for _, name := range names {
		launched = append(launched, provisioning.TierDefinition{Name: name})
	}
	return launched
}

// skippedTierNames returns the sorted names of the tiers in all that are not
// in installed.
func skippedTierNames(all, installed []provisioning.TierDefinition) []string {
	kept := make(map[string]struct{}, len(installed))
	for _, tier := range installed {
		kept[tier.Name] = struct{}{}
	}
	var skipped []string
	for _, tier := range all {
		if _, ok := kept[tier.Name]; !ok {
			skipped = append(skipped, tier.Name)
		}
	}
	sort.Strings(skipped)
	return slices.Compact(skipped)
}

func caasStorageClassesReady(
	tiers []provisioning.TierDefinition,
	missing []string,
	classes tierResolutionResult,
) bool {
	if len(classes.errorMessages) > 0 {
		return false
	}
	if len(tiers) == 0 {
		return len(classes.resolved) > 0
	}
	return len(missing) == 0
}

func (r *StorageReconciler) buildClientFromKubeconfig(kubeconfig []byte) (client.Client, error) {
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("parse kubeconfig: %w", err)
	}
	c, err := client.New(restConfig, client.Options{Scheme: r.Scheme})
	if err != nil {
		return nil, fmt.Errorf("create client: %w", err)
	}
	return c, nil
}

// updateTenantVMaaSStorage upserts the VMaaS target-cluster status while
// preserving status entries for other clusters.
func (r *StorageReconciler) updateTenantVMaaSStorage(tenant *v1alpha1.Tenant, clusterName string, ready bool, reason string) {
	r.upsertTenantClusterStorage(tenant, clusterName, ready, reason)
}

// updateTenantClusterStorage adds or updates the CaaS cluster entry in
// Tenant.status.clusterStorage without overwriting existing entries.
func (r *StorageReconciler) updateTenantClusterStorage(tenant *v1alpha1.Tenant, co *v1alpha1.ClusterOrder) {
	clusterName := co.Name
	ready := co.IsStatusConditionTrue(string(v1alpha1.ClusterOrderConditionClusterStorageReady))
	reason := v1alpha1.TenantReasonNotFound
	if ready {
		reason = v1alpha1.TenantReasonFound
	} else if cond := apimeta.FindStatusCondition(co.Status.Conditions, string(v1alpha1.ClusterOrderConditionClusterStorageReady)); cond != nil {
		reason = cond.Reason
	}

	r.upsertTenantClusterStorage(tenant, clusterName, ready, reason)
}

// upsertTenantClusterStorage updates the status entry for clusterName or appends
// one when that cluster is not yet represented.
func (r *StorageReconciler) upsertTenantClusterStorage(tenant *v1alpha1.Tenant, clusterName string, ready bool, reason string) {
	for i, cs := range tenant.Status.ClusterStorage {
		if cs.ClusterName == clusterName {
			tenant.Status.ClusterStorage[i].Ready = ready
			tenant.Status.ClusterStorage[i].Reason = reason
			return
		}
	}
	tenant.Status.ClusterStorage = append(tenant.Status.ClusterStorage, v1alpha1.ClusterStorageStatus{
		ClusterName: clusterName,
		Ready:       ready,
		Reason:      reason,
	})
}

// hasActiveTenantWorkloads reports the number of ComputeInstance and Volume
// CRs on the hub cluster that still belong to tenantName (including CRs
// with a DeletionTimestamp whose own finalizers are still running).
func (r *StorageReconciler) hasActiveTenantWorkloads(ctx context.Context, tenantName string) (int, int, error) {
	computeInstances := &v1alpha1.ComputeInstanceList{}
	if err := r.List(ctx, computeInstances); err != nil {
		return 0, 0, fmt.Errorf("list ComputeInstances for tenant %s: %w", tenantName, err)
	}
	ciCount := 0
	for i := range computeInstances.Items {
		if computeInstances.Items[i].GetAnnotations()[osacTenantKey] == tenantName {
			ciCount++
		}
	}

	volumes := &v1alpha1.VolumeList{}
	if err := r.List(ctx, volumes); err != nil {
		return 0, 0, fmt.Errorf("list Volumes for tenant %s: %w", tenantName, err)
	}
	volCount := 0
	for i := range volumes.Items {
		if volumes.Items[i].GetAnnotations()[osacTenantKey] == tenantName {
			volCount++
		}
	}

	return ciCount, volCount, nil
}

// handleDelete tears down CaaS and VMaaS storage resources for a deleting Tenant
// and removes the storage finalizer once cleanup completes.
func (r *StorageReconciler) handleDelete(ctx context.Context, tenant *v1alpha1.Tenant) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	log.Info("handling storage delete for Tenant", "name", tenant.Name)

	if !controllerutil.ContainsFinalizer(tenant, storageFinalizer) {
		return ctrl.Result{}, nil
	}

	ciCount, volCount, err := r.hasActiveTenantWorkloads(ctx, tenant.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if ciCount > 0 || volCount > 0 {
		log.Info("waiting for tenant workloads and volumes to finish deleting before tearing down storage",
			"tenant", tenant.Name, "computeInstances", ciCount, "volumes", volCount, "retryAfter", r.StatusPollInterval)
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}

	// Resolved independently from handleUpdate's resolution (no caching between
	// create and delete paths), before the first AAP-triggering call in this
	// function, so every downstream call in this reconcile sees the same result.
	ctx, _, _, skippedOSACTiers, tierErr := resolveAndPartitionTierContext(ctx, r.TiersClient, r.BackendsClient, r.SecretsClient, "tenant", tenant.Name)
	if tierErr != nil {
		log.Error(tierErr, "tier resolution failed during deletion", "tenant", tenant.Name)
	}

	// Guard: when tier resolution failed or any OSAC tier was skipped, do not
	// strip CaaS ClusterOrder finalizers or start/retry tenant deprovisioning
	// AAP jobs — they would run without complete backend connections or tier
	// definitions. A skipped tier means the storage catalog is misconfigured,
	// so deletion waits until the catalog is fixed.
	if (tierErr != nil || skippedOSACTiers) && (r.ClusterStorageProvider != nil || r.BackendProvider != nil) {
		log.Info("tier resolution failed or incomplete during deletion, retaining finalizer and requeueing",
			"tenant", tenant.Name, "skippedOSACTiers", skippedOSACTiers, "retryAfter", r.StatusPollInterval)
		if tierErr != nil {
			r.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, "TierResolutionFailed", "Teardown",
				"Storage tier resolution failed during deletion, deferring deprovisioning: %v", tierErr)
		} else {
			r.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, "TierResolutionFailed", "Teardown",
				"One or more storage tiers could not be resolved during deletion, deferring deprovisioning")
		}
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}

	// Guard: when no OSAC tier resolves, the deprovisioning jobs cannot run, so
	// handleCaaSDelete would strip ClusterOrder finalizers without cluster-side
	// cleanup and the Stage 1 and Stage 2 helpers would skip deprovisioning.
	// Removing finalizers in that case would orphan any OSAC storage the tenant
	// still has (hub Secret, CSI Secrets, StorageClasses, backend resources).
	// Retain the finalizer and requeue until the tier is restored or the
	// leftovers are cleaned up manually. Active deprovision jobs are still
	// polled to completion below.
	if (r.ClusterStorageProvider != nil || r.BackendProvider != nil) &&
		!r.canProvisionOSACStorage(ctx) &&
		!hasActiveDeprovisionJob(tenant.Status.ClusterStorageJobs) &&
		!hasActiveDeprovisionJob(tenant.Status.StorageBackendJobs) {
		found, err := r.mayHaveOSACStorageFootprint(ctx, tenant)
		if err != nil {
			return ctrl.Result{}, err
		}
		if len(found) > 0 {
			log.Info("no OSAC storage tiers resolve but tenant may still have OSAC storage, retaining finalizer and requeueing",
				"tenant", tenant.Name, "found", found, "retryAfter", r.StatusPollInterval)
			r.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, "StorageTeardownBlocked", "Teardown",
				"Tenant may still have OSAC storage but no OSAC storage tiers resolve (found: %s). "+
					"Restore the storage tier to run teardown, or clean up manually and remove the %s finalizer",
				strings.Join(found, ", "), storageFinalizer)
			return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
		}
	}

	// CaaS cleanup: remove cluster-side storage (StorageClasses, CSI) from
	// all CaaS clusters and remove our finalizer from their ClusterOrders.
	// The ClusterOrders themselves are not being deleted (they have no
	// OwnerReference to the Tenant), but the storage backend is about to be
	// torn down so cluster-side resources must be removed first.
	//
	// This runs independently of ClusterStorageProvider: when the
	// HostedControlPlane is already gone the finalizer is removed without
	// triggering AAP deprovisioning (OSAC-4340).
	// handleCaaSDelete already guards against empty backend connections (OSAC-4855).
	caasResult, caasErr := r.handleCaaSDelete(ctx, tenant, true)
	if caasErr != nil || caasResult.RequeueAfter > 0 {
		return caasResult, caasErr
	}

	// Stage 1: class cleanup
	classDeprovJob := provisioning.FindLatestJobByType(tenant.Status.ClusterStorageJobs, v1alpha1.JobTypeDeprovision)
	classCleanupDone := classDeprovJob != nil && classDeprovJob.State.IsTerminal() && classDeprovJob.State.IsSuccessful()

	if !classCleanupDone {
		result, err := r.handleClusterStorageDeprovisioning(ctx, tenant)
		if err != nil {
			return result, err
		}
		if result.RequeueAfter > 0 {
			return result, nil
		}
		// Class cleanup just completed successfully — fall through to backend
	}

	// Stage 2: backend teardown
	result, err := r.handleBackendDeprovisioning(ctx, tenant)
	if err != nil {
		return result, err
	}
	if result.RequeueAfter > 0 {
		return result, nil
	}

	controllerutil.RemoveFinalizer(tenant, storageFinalizer)
	if err := r.Update(ctx, tenant); err != nil {
		return ctrl.Result{}, err
	}

	log.Info("storage finalizer removed, deletion will proceed")
	return ctrl.Result{}, nil
}

// --- Stage 1: Backend provisioning ---

func (r *StorageReconciler) handleBackendProvisioning(ctx context.Context, tenant *v1alpha1.Tenant) (ctrl.Result, error) {
	if !r.canProvisionOSACStorage(ctx) {
		return ctrl.Result{}, nil
	}
	desiredVersion, _ := provisioning.ComputeDesiredConfigVersion(provisioning.StorageTierDefinitionsFromContext(ctx))
	latestJob := provisioning.FindLatestJobByType(tenant.Status.StorageBackendJobs, v1alpha1.JobTypeProvision)
	if latestJob != nil && latestJob.State == v1alpha1.JobStateFailed && !provisioning.IsRetryableHubLookupJob(latestJob) &&
		(latestJob.ConfigVersion == "" || latestJob.ConfigVersion == desiredVersion) {
		ctrllog.FromContext(ctx).Info("latest backend provision job failed, waiting for external trigger to retry",
			"message", latestJob.Message)
		return ctrl.Result{}, nil
	}

	return provisioning.RunProvisioningLifecycle(ctx, r.BackendProvider, tenant,
		&provisioning.State{
			Jobs:                 &tenant.Status.StorageBackendJobs,
			DesiredConfigVersion: desiredVersion,
		},
		r.MaxJobHistory, r.StatusPollInterval, &provisioning.PollCallbacks{RetryHubLookupFailures: true},
		func() bool {
			return provisioning.CheckAPIServerForNonTerminalProvisionJob(ctx, r.Client,
				client.ObjectKeyFromObject(tenant), &v1alpha1.Tenant{},
				func(obj client.Object) []v1alpha1.JobStatus {
					return obj.(*v1alpha1.Tenant).Status.StorageBackendJobs
				})
		},
		func() error {
			return r.patchTenantStorageStatus(ctx, client.ObjectKeyFromObject(tenant), tenant.Status)
		},
	)
}

// --- Stage 2: Cluster storage provisioning ---

// handleClusterStorageProvisioning triggers or polls the AAP job that creates
// StorageClasses on the target cluster and installs the OSAC CSI driver when
// the VMaaS install gate is enabled. The job is idempotent: class management
// creates only missing classes, and the CSI install converges an already
// installed release, so a dispatch with nothing to do is a cheap no-op.
// hubSecretReady indicates whether the storage backend hub Secret already
// exists for this tenant; when true, a failed job is retried with backoff
// because the backend is provisioned and the failure is likely transient.
// When false (no backend registered), the controller waits for an external
// trigger before retrying — the failure is likely the missing backend, and
// retrying cannot succeed until it appears.
func (r *StorageReconciler) handleClusterStorageProvisioning(ctx context.Context, tenant *v1alpha1.Tenant, hubSecretReady bool) (ctrl.Result, error) {
	if !r.canProvisionOSACStorage(ctx) {
		return ctrl.Result{}, nil
	}
	desiredVersion, _ := provisioning.ComputeDesiredConfigVersion(provisioning.StorageTierDefinitionsFromContext(ctx))
	latestJob := provisioning.FindLatestJobByType(tenant.Status.ClusterStorageJobs, v1alpha1.JobTypeProvision)
	if latestJob != nil && latestJob.State == v1alpha1.JobStateFailed && !provisioning.IsRetryableHubLookupJob(latestJob) &&
		(latestJob.ConfigVersion == "" || latestJob.ConfigVersion == desiredVersion) && !hubSecretReady {
		ctrllog.FromContext(ctx).Info("latest cluster storage provision job failed, waiting for external trigger to retry",
			"message", latestJob.Message)
		return ctrl.Result{}, nil
	}

	return provisioning.RunProvisioningLifecycle(ctx, r.ClusterStorageProvider, tenant,
		&provisioning.State{
			Jobs:                 &tenant.Status.ClusterStorageJobs,
			DesiredConfigVersion: desiredVersion,
		},
		r.MaxJobHistory, r.StatusPollInterval, &provisioning.PollCallbacks{RetryHubLookupFailures: true},
		func() bool {
			return provisioning.CheckAPIServerForNonTerminalProvisionJob(ctx, r.Client,
				client.ObjectKeyFromObject(tenant), &v1alpha1.Tenant{},
				func(obj client.Object) []v1alpha1.JobStatus {
					return obj.(*v1alpha1.Tenant).Status.ClusterStorageJobs
				})
		},
		func() error {
			return r.patchTenantStorageStatus(ctx, client.ObjectKeyFromObject(tenant), tenant.Status)
		},
	)
}

// --- CaaS Deprovisioning ---

// handleCaaSDelete removes cluster-side storage from CaaS clusters that have
// the storage finalizer.
//
// When tenantDeleting=true (called from handleDelete): processes ALL ClusterOrders
// with our finalizer because the backend is about to be torn down.
//
// When tenantDeleting=false (called from handleUpdate): processes only ClusterOrders
// with a DeletionTimestamp, handling the case where a single cluster is being
// destroyed while the Tenant is still alive.
//
// If the HostedControlPlane is already gone (cluster destroyed outside OSAC),
// cleanup is skipped because there are no cluster-side resources left to remove.
func (r *StorageReconciler) handleCaaSDelete(ctx context.Context, tenant *v1alpha1.Tenant, tenantDeleting bool) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	tenantName := tenant.GetName()

	// Teardown dispatches the same tier list as provisioning, so tiers
	// excluded from the CaaS target (lvms) are skipped symmetrically.
	caasTeardownTiers := filterCaasProvisionableTiers(provisioning.StorageTierDefinitionsFromContext(ctx))

	clusterOrders := &v1alpha1.ClusterOrderList{}
	if err := r.List(ctx, clusterOrders); err != nil {
		return ctrl.Result{}, fmt.Errorf("list ClusterOrders for CaaS teardown: %w", err)
	}
	r.dropDeletedClusterStorageEntries(tenant, clusterOrders.Items)

	for i := range clusterOrders.Items {
		co := &clusterOrders.Items[i]

		if !controllerutil.ContainsFinalizer(co, clusterStorageFinalizer) {
			continue
		}

		annotation, exists := co.GetAnnotations()[osacTenantKey]
		if !exists || annotation != tenantName {
			continue
		}

		// When called from handleUpdate, only process ClusterOrders that are
		// actively being deleted. When the Tenant itself is being deleted, we
		// process all ClusterOrders to clean up before backend teardown.
		if !tenantDeleting && co.DeletionTimestamp.IsZero() {
			continue
		}

		log.Info("tearing down CaaS cluster storage", "clusterOrder", co.Name, "tenant", tenantName)

		kubeconfig, err := r.getClusterKubeconfig(ctx, co)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("get kubeconfig for teardown of ClusterOrder %s: %w", co.Name, err)
		}

		if kubeconfig == nil {
			// HostedControlPlane is gone, so the cluster no longer exists.
			// Nothing to clean up on the cluster side.
			log.Info("HostedControlPlane not found during teardown, skipping cluster-side cleanup",
				"clusterOrder", co.Name, "tenant", tenantName)
			r.Recorder.Eventf(co, nil, corev1.EventTypeWarning, "KubeConfigNotAvailable", "Teardown",
				"HostedControlPlane not found during storage teardown, skipping cleanup")
		} else if r.ClusterStorageProvider == nil {
			// Cluster still exists but no storage provider is configured, so
			// we cannot run an AAP deprovisioning job. Remove the finalizer
			// without attempting cleanup (OSAC-4340).
			log.Info("no cluster storage provider configured, skipping CaaS cluster-side cleanup",
				"clusterOrder", co.Name, "tenant", tenantName)
		} else if shouldDeferCaaSDeprovisioningWithoutConnections(ctx, co.Status.ClusterStorageJobs) {
			// A previous failed deprovision job explicitly blocks deletion. Do not
			// discard that guard when the catalog or backend connections are
			// temporarily unavailable, and do not launch a replacement job without
			// its required inputs. Keep the finalizer until the inputs recover.
			log.Info("blocking CaaS storage finalizer until backend connections are available",
				"clusterOrder", co.Name, "tenant", tenantName)
			r.Recorder.Eventf(co, nil, corev1.EventTypeWarning, "DeprovisionBlocked", "Teardown",
				"A previous CaaS storage deprovision job failed and blocks deletion; waiting for storage configuration to recover")
			return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
		} else if shouldSkipCaaSDeprovisioningWithoutConnections(ctx, co.Status.ClusterStorageJobs) {
			// Backend connections are unavailable (fulfillment service down,
			// tier resolution failed, or clients not configured). The AAP
			// deprovisioning job would receive no credentials and fail, and
			// BlockDeletionOnFailure would prevent finalizer removal,
			// leaving the ClusterOrder stuck in Deleting. Skip the job and
			// fall through to finalizer removal — the CaaS cluster is being
			// torn down anyway (OSAC-4855).
			log.Info("backend connections unavailable during CaaS teardown, skipping deprovisioning job",
				"clusterOrder", co.Name, "tenant", tenantName)
			r.Recorder.Eventf(co, nil, corev1.EventTypeWarning, "BackendConnectionsUnavailable", "Teardown",
				"Storage backend connections could not be resolved during teardown, skipping deprovisioning job")
		} else if len(provisioning.StorageTierDefinitionsFromContext(ctx)) > 0 && len(caasTeardownTiers) == 0 {
			// Every OSAC-managed tier is excluded from the CaaS target, so
			// nothing was provisioned on this guest. Skip the deprovisioning
			// job — its playbook requires a non-empty tier list — and fall
			// through to finalizer removal; the cluster is being torn down.
			log.Info("all OSAC-managed tiers excluded from the CaaS target, skipping deprovisioning job",
				"clusterOrder", co.Name, "tenant", tenantName)
			r.Recorder.Eventf(co, nil, corev1.EventTypeNormal, "NoProvisionableTiers", "Teardown",
				"All OSAC-managed storage tiers are excluded from the CaaS target, skipping deprovisioning job")
		} else {
			provCtx := provisioning.WithAdminKubeconfig(ctx, string(kubeconfig))
			if len(caasTeardownTiers) > 0 {
				provCtx = provisioning.WithStorageTierDefinitions(provCtx, caasTeardownTiers)
			}

			var result ctrl.Result
			var done bool
			if canLaunchCaaSDeprovisioning(ctx) {
				result, done, err = provisioning.RunDeprovisioningLifecycle(provCtx, r.ClusterStorageProvider, co,
					&co.Status.ClusterStorageJobs, r.MaxJobHistory, r.StatusPollInterval)
			} else {
				result, done, err = provisioning.PollDeprovisioningWithoutLaunch(provCtx, r.ClusterStorageProvider, co,
					&co.Status.ClusterStorageJobs, r.StatusPollInterval)
			}
			if err != nil {
				if updateErr := r.patchClusterOrderStorageStatus(ctx, client.ObjectKeyFromObject(co), co.Status); updateErr != nil {
					log.Error(updateErr, "failed to update ClusterOrder status after teardown error", "clusterOrder", co.Name)
				}
				return result, err
			}
			if !done {
				if updateErr := r.patchClusterOrderStorageStatus(ctx, client.ObjectKeyFromObject(co), co.Status); updateErr != nil {
					log.Error(updateErr, "failed to update ClusterOrder status during teardown", "clusterOrder", co.Name)
				}
				return result, nil
			}
		}

		r.removeTenantClusterStorageEntry(tenant, co.Name)

		controllerutil.RemoveFinalizer(co, clusterStorageFinalizer)
		if err := r.Update(ctx, co); err != nil {
			return ctrl.Result{}, fmt.Errorf("remove storage finalizer from ClusterOrder %s: %w", co.Name, err)
		}

		log.Info("CaaS cluster storage teardown complete", "clusterOrder", co.Name, "tenant", tenantName)
	}

	return ctrl.Result{}, nil
}

func canDeprovisionConnectionlessVASTNFS(ctx context.Context) bool {
	if !tierResolutionCompleteFromContext(ctx) {
		return false
	}
	tiers := provisioning.StorageTierDefinitionsFromContext(ctx)
	if len(tiers) == 0 {
		return false
	}
	for _, tier := range tiers {
		if tier.Provider != storageProviderVAST || tier.Protocol != storageProtocolNFS {
			return false
		}
	}
	return true
}

func shouldSkipCaaSDeprovisioningWithoutConnections(ctx context.Context, jobs []v1alpha1.JobStatus) bool {
	return !canLaunchCaaSDeprovisioning(ctx) && !hasActiveDeprovisionJob(jobs)
}

func shouldDeferCaaSDeprovisioningWithoutConnections(ctx context.Context, jobs []v1alpha1.JobStatus) bool {
	if canLaunchCaaSDeprovisioning(ctx) {
		return false
	}
	latestJob := provisioning.FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision)
	return latestJob != nil && latestJob.State.IsTerminal() &&
		!latestJob.State.IsSuccessful() && latestJob.BlockDeletionOnFailure
}

func canLaunchCaaSDeprovisioning(ctx context.Context) bool {
	return len(provisioning.StorageBackendConnectionsFromContext(ctx)) != 0 || canDeprovisionConnectionlessVASTNFS(ctx)
}

func (r *StorageReconciler) removeTenantClusterStorageEntry(tenant *v1alpha1.Tenant, clusterName string) {
	filtered := make([]v1alpha1.ClusterStorageStatus, 0, len(tenant.Status.ClusterStorage))
	for _, cs := range tenant.Status.ClusterStorage {
		if cs.ClusterName != clusterName {
			filtered = append(filtered, cs)
		}
	}
	tenant.Status.ClusterStorage = filtered
}

// dropDeletedClusterStorageEntries removes the Tenant's entries of clusters that
// no longer exist. A cluster deleted while it waited for its first storage job
// has no storage finalizer, so no teardown removes its entry.
func (r *StorageReconciler) dropDeletedClusterStorageEntries(tenant *v1alpha1.Tenant, clusterOrders []v1alpha1.ClusterOrder) {
	tenant.Status.ClusterStorage = slices.DeleteFunc(tenant.Status.ClusterStorage, func(cs v1alpha1.ClusterStorageStatus) bool {
		return cs.ClusterName != string(r.targetCluster) &&
			!slices.ContainsFunc(clusterOrders, func(co v1alpha1.ClusterOrder) bool {
				return co.Name == cs.ClusterName && co.GetAnnotations()[osacTenantKey] == tenant.GetName()
			})
	})
}

// --- VMaaS Deprovisioning ---

func (r *StorageReconciler) handleClusterStorageDeprovisioning(
	ctx context.Context,
	tenant *v1alpha1.Tenant,
) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)
	if r.ClusterStorageProvider == nil {
		log.Info("no class provider configured, skipping cluster-side cleanup")
		return ctrl.Result{}, nil
	}

	if r.canSkipOSACDeprovisioning(ctx, tenant.Status.ClusterStorageJobs) {
		log.Info("no OSAC storage tiers resolved, skipping cluster storage deprovisioning job", "tenant", tenant.Name)
		return ctrl.Result{}, nil
	}

	result, done, err := provisioning.RunDeprovisioningLifecycle(ctx, r.ClusterStorageProvider, tenant,
		&tenant.Status.ClusterStorageJobs, r.MaxJobHistory, r.StatusPollInterval)
	if err != nil || !done {
		return result, err
	}
	return ctrl.Result{}, nil
}

func (r *StorageReconciler) handleBackendDeprovisioning(ctx context.Context, tenant *v1alpha1.Tenant) (ctrl.Result, error) {
	log := ctrllog.FromContext(ctx)

	if r.BackendProvider == nil {
		log.Info("no backend provider configured, skipping backend teardown")
		return ctrl.Result{}, nil
	}

	if r.canSkipOSACDeprovisioning(ctx, tenant.Status.StorageBackendJobs) {
		log.Info("no OSAC storage tiers resolved, skipping backend deprovisioning job", "tenant", tenant.Name)
		return ctrl.Result{}, nil
	}

	hubSecretReady, err := r.hubSecretExists(ctx, tenant.GetName())
	if err != nil {
		log.Error(err, "failed to check hub Secret existence, requeueing")
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}, nil
	}

	if !hubSecretReady && !hasActiveOrBlockingDeprovisionJob(tenant.Status.StorageBackendJobs) {
		return ctrl.Result{}, nil
	}

	result, done, err := provisioning.RunDeprovisioningLifecycle(ctx, r.BackendProvider, tenant,
		&tenant.Status.StorageBackendJobs, r.MaxJobHistory, r.StatusPollInterval)
	if err != nil || !done {
		return result, err
	}
	return ctrl.Result{}, nil
}

// --- Helpers ---

type storageBackendReadinessResult struct {
	statuses        []v1alpha1.StorageBackendStatus
	allReady        bool
	hubSecretsReady bool
}

// vastNFSPreparationState describes a backend's VAST NFS preparation in its
// hub StorageBackendStatus message.
func vastNFSPreparationState(
	preparations *tenantVASTNFSPreparationResolution,
	backendID string,
	backendLookupUnavailable, preparationReady bool,
) string {
	readUnavailable := false
	if preparations != nil {
		_, readUnavailable = preparations.PreparationReadUnavailable[backendID]
	}
	switch {
	case backendLookupUnavailable:
		return "backend lookup unavailable"
	case readUnavailable:
		return "temporarily unreadable from SecretsService"
	case preparationReady:
		return "ready"
	default:
		return "missing or invalid"
	}
}

func (r *StorageReconciler) storageBackendReadiness(
	ctx context.Context,
	tenantName string,
	tierDefinitions []provisioning.TierDefinition,
	preparations *tenantVASTNFSPreparationResolution,
) (storageBackendReadinessResult, error) {
	backendProviders := make(map[string]string)
	backendNeedsHubSecret := make(map[string]bool)
	backendNeedsVASTNFSPreparation := make(map[string]bool)
	for _, tier := range tierDefinitions {
		if tier.BackendID != "" && tier.Provider != "" {
			backendProviders[tier.BackendID] = tier.Provider
			delegated := false
			backendLookupUnavailable := false
			if preparations != nil {
				_, delegated = preparations.DelegatedBackends[tier.BackendID]
				_, backendLookupUnavailable = preparations.BackendLookupUnavailable[tier.BackendID]
			}
			if backendLookupUnavailable || (delegated && tier.Provider == storageProviderVAST && tier.Protocol == storageProtocolNFS) {
				backendNeedsVASTNFSPreparation[tier.BackendID] = true
			} else {
				backendNeedsHubSecret[tier.BackendID] = true
			}
		}
	}

	backendSecrets, anySecret, err := r.hubSecretsByBackendID(ctx, tenantName)
	if err != nil {
		return storageBackendReadinessResult{}, err
	}
	if len(backendProviders) == 0 {
		return storageBackendReadinessResult{
			allReady:        anySecret,
			hubSecretsReady: anySecret,
		}, nil
	}

	backendIDs := make([]string, 0, len(backendProviders))
	for backendID := range backendProviders {
		backendIDs = append(backendIDs, backendID)
	}
	sort.Strings(backendIDs)

	statuses := make([]v1alpha1.StorageBackendStatus, 0, len(backendIDs))
	allReady := true
	hubSecretsReady := true
	for _, backendID := range backendIDs {
		provider := backendProviders[backendID]
		needsHubSecret := backendNeedsHubSecret[backendID]
		needsPreparation := backendNeedsVASTNFSPreparation[backendID]
		backendLookupUnavailable := false
		if preparations != nil {
			_, backendLookupUnavailable = preparations.BackendLookupUnavailable[backendID]
		}
		preparationReady := !needsPreparation
		if needsPreparation && preparations != nil {
			_, preparationReady = preparations.Configs[backendID]
		}
		hubSecretReady := !needsHubSecret || backendSecrets[backendID]
		if !hubSecretReady {
			hubSecretsReady = false
		}
		ready := hubSecretReady && preparationReady && !backendLookupUnavailable
		if !ready {
			allReady = false
		}

		var message string
		preparationState := vastNFSPreparationState(preparations, backendID, backendLookupUnavailable, preparationReady)
		switch {
		case needsHubSecret && needsPreparation:
			hubSecretState := "not found"
			if backendSecrets[backendID] {
				hubSecretState = "exists"
			}
			message = fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) %s; VAST NFS preparation is %s",
				backendID, provider, tenantName, hubSecretState, preparationState)
		case needsHubSecret:
			if backendSecrets[backendID] {
				message = fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", backendID, provider, tenantName)
			} else {
				message = fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) not found", backendID, provider, tenantName)
			}
		case needsPreparation:
			message = fmt.Sprintf("VAST NFS preparation for backend %q (provider %q, tenant %q) is %s",
				backendID, provider, tenantName, preparationState)
		}
		statuses = append(statuses, v1alpha1.StorageBackendStatus{
			Name:     backendID,
			Provider: provider,
			Ready:    ready,
			Message:  message,
		})
	}

	return storageBackendReadinessResult{
		statuses:        statuses,
		allReady:        allReady,
		hubSecretsReady: hubSecretsReady,
	}, nil
}

// formatStorageBackendReadinessMessage summarizes backend readiness, falling
// back to the legacy tenant-wide Secret result when backend details are absent.
func formatStorageBackendReadinessMessage(statuses []v1alpha1.StorageBackendStatus, legacyHubSecretReady bool) string {
	if len(statuses) == 0 {
		fallbackResult := "no Secret found"
		if legacyHubSecretReady {
			fallbackResult = "found a Secret"
		}
		return fmt.Sprintf("No storage backend entries are available to evaluate (ready: 0; not ready: 0); legacy tenant-wide Hub Secret check: %s", fallbackResult)
	}

	ready := make([]string, 0, len(statuses))
	notReady := make([]string, 0, len(statuses))
	for _, backend := range statuses {
		backendAndProvider := fmt.Sprintf("%s: %s", backend.Name, backend.Provider)
		if backend.Ready {
			ready = append(ready, backendAndProvider)
		} else {
			notReady = append(notReady, backendAndProvider)
		}
	}
	sort.Strings(ready)
	sort.Strings(notReady)

	readyNames := "none"
	if len(ready) > 0 {
		readyNames = strings.Join(ready, ", ")
	}
	notReadyNames := "none"
	if len(notReady) > 0 {
		notReadyNames = strings.Join(notReady, ", ")
	}

	readinessName := "Hub Secret readiness"
	for _, backend := range statuses {
		if strings.Contains(backend.Message, "VAST NFS preparation") {
			readinessName = "Storage preparation readiness"
			break
		}
	}
	message := fmt.Sprintf("%s by backend: ready (%d): %s; not ready (%d): %s", readinessName, len(ready), readyNames, len(notReady), notReadyNames)
	if len(ready) == 0 {
		if readinessName == "Hub Secret readiness" {
			message += "; no backend Hub Secrets are ready"
		} else {
			message += "; no storage preparation is ready"
		}
	}
	return message
}

// hubSecretsByBackendID lists a tenant's Hub Secrets and reports readiness by
// backend ID together with whether any matching Secret exists.
func (r *StorageReconciler) hubSecretsByBackendID(ctx context.Context, tenantName string) (map[string]bool, bool, error) {
	labels := map[string]string{osacTenantKey: tenantName}
	var secretList corev1.SecretList
	if err := r.List(ctx, &secretList,
		client.InNamespace(storageConfigNamespace()),
		client.MatchingLabels(labels),
	); err != nil {
		return nil, false, err
	}

	backends := make(map[string]bool)
	for _, secret := range secretList.Items {
		if backendID := secret.Labels[osacStorageBackendIDLabel]; backendID != "" {
			backends[backendID] = true
		}
	}
	return backends, len(secretList.Items) > 0, nil
}

func (r *StorageReconciler) hubSecretExists(ctx context.Context, tenantName string) (bool, error) {
	labels := map[string]string{osacTenantKey: tenantName}
	var secretList corev1.SecretList
	if err := r.List(ctx, &secretList,
		client.InNamespace(storageConfigNamespace()),
		client.MatchingLabels(labels),
	); err != nil {
		return false, err
	}
	return len(secretList.Items) > 0, nil
}

// backendRegistered reports whether at least one non-cspManaged StorageBackend is
// registered in the fulfillment service (when Items are populated in the List
// response, backends with spec.csp_managed=true are excluded). When BackendsClient
// is nil (no gRPC connection configured), it returns (false, nil) — preserving the
// existing behavior for deployments that run without a fulfillment service
// connection. On transient gRPC failure the error is returned so the caller can
// requeue rather than silently falling back.
func (r *StorageReconciler) backendRegistered(ctx context.Context) (bool, error) {
	r.catalogMu.RLock()
	snap := r.cachedCatalog
	r.catalogMu.RUnlock()
	if snap != nil && snap.resolutionErr == nil {
		return snap.backendRegistered, nil
	}
	return r.fetchBackendRegistered(ctx)
}

func (r *StorageReconciler) fetchBackendRegistered(ctx context.Context) (bool, error) {
	if r.BackendsClient == nil {
		return false, nil
	}
	req := &privatev1.StorageBackendsListRequest{}
	req.SetLimit(tierListLimit)
	resp, err := r.BackendsClient.List(ctx, req)
	if err != nil {
		return false, fmt.Errorf("list storage backends: %w", err)
	}
	if items := resp.GetItems(); len(items) > 0 {
		for _, item := range items {
			if !item.GetSpec().GetCspManaged() {
				return true, nil
			}
		}
		return false, nil
	}
	return resp.GetTotal() > 0, nil
}

// storageConfigNamespace returns the namespace where storage config Secrets are stored.
// In production, OSAC_STORAGE_CONFIG_NAMESPACE is set by the Helm chart or kustomize
// overlay to match the deployment namespace. The fallback is for local development only.
func storageConfigNamespace() string {
	if ns := os.Getenv("OSAC_STORAGE_CONFIG_NAMESPACE"); ns != "" {
		return ns
	}
	return "osac-system"
}

// --- Watch mapping ---

// mapStorageClassToTenant maps StorageClass events to the affected Tenant(s),
// fanning out to all Tenants in r.tenantNamespace when the StorageClass
// carries the csp-managed tenant label.
func (r *StorageReconciler) mapStorageClassToTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	log := ctrllog.FromContext(ctx)

	tenantName, exists := obj.GetLabels()[osacTenantKey]
	if !exists || tenantName == "" {
		return nil
	}

	if tenantName == cspManagedTenantValue {
		tenantList := &v1alpha1.TenantList{}
		if err := r.List(ctx, tenantList, client.InNamespace(r.tenantNamespace)); err != nil {
			log.Error(err, "unable to list Tenants for csp-managed StorageClass",
				"storageClass", obj.GetName(), "namespace", r.tenantNamespace)
			return nil
		}
		requests := make([]reconcile.Request, 0, len(tenantList.Items))
		for i := range tenantList.Items {
			requests = append(requests, reconcile.Request{
				NamespacedName: client.ObjectKeyFromObject(&tenantList.Items[i]),
			})
		}
		return requests
	}

	tenant := &v1alpha1.Tenant{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: r.tenantNamespace, Name: tenantName}, tenant); err != nil {
		if client.IgnoreNotFound(err) != nil {
			log.Error(err, "unable to get Tenant for StorageClass",
				"storageClass", obj.GetName(), "tenant", tenantName)
		}
		return nil
	}

	return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(tenant)}}
}

// mapSecretToTenant maps storage hub Secret events to the owning Tenant.
func (r *StorageReconciler) mapSecretToTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	tenantName, exists := obj.GetLabels()[osacTenantKey]
	if !exists || tenantName == "" {
		return nil
	}

	tenant := &v1alpha1.Tenant{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: r.tenantNamespace, Name: tenantName}, tenant); err != nil {
		return nil
	}

	return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(tenant)}}
}

// mapClusterOrderToTenant maps ClusterOrder events to the owning Tenant so the
// storage controller can evaluate CaaS cluster storage provisioning/teardown.
func (r *StorageReconciler) mapClusterOrderToTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	log := ctrllog.FromContext(ctx)

	tenantName, exists := obj.GetAnnotations()[osacTenantKey]
	if !exists || tenantName == "" {
		return nil
	}

	tenant := &v1alpha1.Tenant{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: r.tenantNamespace, Name: tenantName}, tenant); err != nil {
		if client.IgnoreNotFound(err) != nil {
			log.Error(err, "unable to get Tenant for ClusterOrder",
				"clusterOrder", obj.GetName(), "tenant", tenantName)
		}
		return nil
	}

	return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(tenant)}}
}

// getClusterKubeconfig retrieves the admin kubeconfig for a CaaS cluster by
// reading the HostedControlPlane's kubeConfig Secret reference. Returns nil
// without error if the HostedControlPlane or Secret is not yet available.
func (r *StorageReconciler) getClusterKubeconfig(ctx context.Context, clusterOrder *v1alpha1.ClusterOrder) ([]byte, error) {
	log := ctrllog.FromContext(ctx)
	ref := clusterOrder.Status.ClusterReference
	if ref == nil || ref.Namespace == "" || ref.HostedClusterName == "" {
		log.V(1).Info("no cluster reference on ClusterOrder", "clusterOrder", clusterOrder.Name)
		return nil, nil
	}

	// HyperShift places the HostedControlPlane in {HostedCluster-namespace}-{HostedCluster-name}.
	hcpNamespace := ref.Namespace + "-" + ref.HostedClusterName

	hcp := &hypershiftv1beta1.HostedControlPlane{}
	if err := r.Get(ctx, types.NamespacedName{
		Namespace: hcpNamespace,
		Name:      ref.HostedClusterName,
	}, hcp); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return nil, fmt.Errorf("get HostedControlPlane %s/%s: %w", hcpNamespace, ref.HostedClusterName, err)
		}
		log.Info("HostedControlPlane not found", "clusterOrder", clusterOrder.Name,
			"namespace", hcpNamespace, "hostedClusterName", ref.HostedClusterName)
		return nil, nil
	}

	if hcp.Status.KubeConfig == nil || hcp.Status.KubeConfig.Name == "" {
		log.Info("HostedControlPlane kubeConfig reference not yet populated",
			"clusterOrder", clusterOrder.Name, "hostedControlPlane", hcp.Name)
		return nil, nil
	}

	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{
		Namespace: hcpNamespace,
		Name:      hcp.Status.KubeConfig.Name,
	}, secret); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return nil, fmt.Errorf("get kubeconfig Secret %s/%s: %w", hcpNamespace, hcp.Status.KubeConfig.Name, err)
		}
		log.Info("kubeconfig Secret not found", "clusterOrder", clusterOrder.Name,
			"secret", hcp.Status.KubeConfig.Name, "namespace", hcpNamespace)
		return nil, nil
	}

	kubeconfig, exists := secret.Data[hcp.Status.KubeConfig.Key]
	if !exists || len(kubeconfig) == 0 {
		log.Info("kubeconfig key missing or empty in Secret", "clusterOrder", clusterOrder.Name,
			"secret", secret.Name, "key", hcp.Status.KubeConfig.Key)
		return nil, nil
	}

	return kubeconfig, nil
}

// handleCSPStorageOnboarding evaluates CSP-managed StorageClass onboarding for
// the given tenant, updates TenantConditionStorageReady, and
// reports whether the tenant is pure-CSP (no active or retained OSAC storage).
func (r *StorageReconciler) handleCSPStorageOnboarding(
	ctx context.Context,
	tenant *v1alpha1.Tenant,
	tenantName string,
	osacTiers []provisioning.TierDefinition,
	cspTiers []provisioning.TierDefinition,
	skippedOSACTiers bool,
) ([]v1alpha1.ResolvedStorageClass, bool, error) {
	if len(cspTiers) == 0 {
		apimeta.RemoveStatusCondition(&tenant.Status.Conditions, string(v1alpha1.TenantConditionStorageReady))
		return nil, false, nil
	}
	targetClient, err := getTargetClient(ctx, r.mgr, r.targetCluster)
	if err != nil {
		return nil, false, err
	}
	cspResult, err := getCSPStorageClasses(ctx, targetClient, cspTiers)
	if err != nil {
		return nil, false, err
	}

	for _, msg := range cspResult.duplicateMessages {
		r.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, eventReasonDuplicateStorageClass, eventActionDetectDuplicate, "%s", msg)
	}

	missing := missingTierNames(cspTiers, cspResult.resolved, cspResult.ambiguousTiers)

	condMsg := cspResult.conditionMessage()
	if condMsg == "" {
		condMsg = fmt.Sprintf("no csp-managed StorageClass found for tenant %q", tenantName)
	}
	condMsg = r.appendMissingTierWarnings(tenant, cspTiers, cspResult.resolved, cspResult.ambiguousTiers, condMsg)

	if len(missing) == 0 && len(cspResult.duplicateMessages) == 0 {
		tenant.SetStatusCondition(v1alpha1.TenantConditionStorageReady,
			metav1.ConditionTrue,
			v1alpha1.TenantReasonFound,
			condMsg)
	} else if existing := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady); existing == nil || existing.Status != metav1.ConditionTrue {
		reason := v1alpha1.TenantReasonNotFound
		if len(missing) == 0 {
			reason = v1alpha1.TenantReasonMultipleFound
		}
		tenant.SetStatusCondition(v1alpha1.TenantConditionStorageReady,
			metav1.ConditionFalse,
			reason,
			condMsg)
	}

	retainedOSAC := retainOSACStorageClasses(tenant.Status.StorageClasses, cspTiers, osacTiers, skippedOSACTiers)
	pureCSP, err := r.isPureCSPTenant(ctx, targetClient, tenant, osacTiers, retainedOSAC, skippedOSACTiers)
	if err != nil {
		return nil, false, err
	}
	if pureCSP {
		tenant.Status.StorageClasses = mergeResolvedStorageClasses(cspResult.resolved, nil)
		clearOSACManagedStorageStatus(tenant)
		r.removeTenantClusterStorageEntry(tenant, string(r.targetCluster))
		return cspResult.resolved, true, nil
	}
	tenant.Status.StorageClasses = mergeResolvedStorageClasses(cspResult.resolved, retainedOSAC)
	return cspResult.resolved, false, nil
}

// isPureCSPTenant reports whether a Tenant with configured CSP-managed tiers has
// no active or retained OSAC-managed storage state and should take the pure-CSP
// reconciliation path.
func (r *StorageReconciler) isPureCSPTenant(
	ctx context.Context,
	targetClient client.Client,
	tenant *v1alpha1.Tenant,
	osacTiers []provisioning.TierDefinition,
	retainedOSAC []v1alpha1.ResolvedStorageClass,
	skippedOSACTiers bool,
) (bool, error) {
	if len(osacTiers) > 0 {
		return false, nil
	}
	if !skippedOSACTiers {
		return true, nil
	}
	if len(retainedOSAC) > 0 ||
		len(tenant.Status.StorageBackendJobs) > 0 ||
		len(tenant.Status.ClusterStorageJobs) > 0 {
		return false, nil
	}
	osacBackendRegistered, err := r.backendRegistered(ctx)
	if err != nil {
		return false, err
	}
	if osacBackendRegistered {
		return false, nil
	}
	hubSecretReady, err := r.hubSecretExists(ctx, tenant.GetName())
	if err != nil {
		return false, err
	}
	if hubSecretReady {
		return false, nil
	}
	scResult, err := getTenantStorageClasses(ctx, targetClient, tenant.GetName())
	if err != nil {
		return false, err
	}
	return len(scResult.resolved) == 0 && len(scResult.duplicateMessages) == 0, nil
}

// Labels that OSAC teardown requires before it deletes a tenant StorageClass.
// StorageClasses without one of them were created outside OSAC and are never
// deleted by tenant teardown.
var osacManagedStorageClassLabels = []map[string]string{
	{"app.kubernetes.io/managed-by": "osac-aap"},
	{"osac.openshift.io/managed-by": "osac-csi-driver"},
}

// mayHaveOSACStorageFootprint lists the OSAC-managed storage a deleting Tenant
// may still have on the hub and target cluster. The check is conservative: job
// history counts until the latest deprovision job for that stage succeeded,
// because backend resources can outlive the hub Secret. An empty result means
// skipping deprovisioning cannot orphan anything OSAC created.
func (r *StorageReconciler) mayHaveOSACStorageFootprint(ctx context.Context, tenant *v1alpha1.Tenant) ([]string, error) {
	var found []string
	if mayHaveStorageFromJobs(tenant.Status.ClusterStorageJobs) {
		found = append(found, "cluster storage job history")
	}
	if mayHaveStorageFromJobs(tenant.Status.StorageBackendJobs) {
		found = append(found, "storage backend job history")
	}

	hubSecretReady, err := r.hubSecretExists(ctx, tenant.GetName())
	if err != nil {
		return nil, err
	}
	if hubSecretReady {
		found = append(found, "hub Secret")
	}

	targetClient, err := getTargetClient(ctx, r.mgr, r.targetCluster)
	if err != nil {
		return nil, err
	}
	managedClasses := 0
	for _, managedBy := range osacManagedStorageClassLabels {
		selector := client.MatchingLabels{osacTenantKey: tenant.GetName()}
		maps.Copy(selector, managedBy)
		var classes storagev1.StorageClassList
		if err := targetClient.List(ctx, &classes, selector); err != nil {
			return nil, fmt.Errorf("list OSAC-managed StorageClasses for tenant %s: %w", tenant.GetName(), err)
		}
		managedClasses += len(classes.Items)
	}
	if managedClasses > 0 {
		found = append(found, fmt.Sprintf("%d OSAC-managed StorageClass(es)", managedClasses))
	}

	return found, nil
}

// mayHaveStorageFromJobs reports whether a stage's job history shows storage
// that has not been deprovisioned yet.
func mayHaveStorageFromJobs(jobs []v1alpha1.JobStatus) bool {
	if len(jobs) == 0 {
		return false
	}
	latestDeprov := provisioning.FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision)
	return latestDeprov == nil || !latestDeprov.State.IsTerminal() || !latestDeprov.State.IsSuccessful()
}

// canSkipOSACDeprovisioning reports whether Tenant deletion can safely bypass
// OSAC-managed deprovisioning for the given job history. It returns true when
// tier and backend gRPC clients are configured, no OSAC-managed tiers resolved
// into ctx, and no deprovision job is currently active or blocking deletion.
// handleDelete only reaches this point with no OSAC tiers after
// mayHaveOSACStorageFootprint found nothing left to clean up.
func (r *StorageReconciler) canSkipOSACDeprovisioning(ctx context.Context, jobs []v1alpha1.JobStatus) bool {
	return !r.canProvisionOSACStorage(ctx) && !hasActiveOrBlockingDeprovisionJob(jobs)
}

func hasActiveDeprovisionJob(jobs []v1alpha1.JobStatus) bool {
	latestJob := provisioning.FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision)
	return latestJob != nil && latestJob.JobID != "" && !latestJob.State.IsTerminal()
}

func hasActiveOrBlockingDeprovisionJob(jobs []v1alpha1.JobStatus) bool {
	if hasActiveDeprovisionJob(jobs) {
		return true
	}
	latestJob := provisioning.FindLatestJobByType(jobs, v1alpha1.JobTypeDeprovision)
	return latestJob != nil && latestJob.State.IsTerminal() && !latestJob.State.IsSuccessful() && latestJob.BlockDeletionOnFailure
}

// mergeResolvedStorageClasses merges CSP-managed and OSAC-managed resolved
// StorageClasses, deduplicating by Tier (with cspResolved taking precedence)
// and returning nil when empty or a slice sorted ascending by Tier.
func mergeResolvedStorageClasses(cspResolved, osacResolved []v1alpha1.ResolvedStorageClass) []v1alpha1.ResolvedStorageClass {
	if len(cspResolved) == 0 && len(osacResolved) == 0 {
		return nil
	}
	byTier := make(map[string]v1alpha1.ResolvedStorageClass, len(cspResolved)+len(osacResolved))
	for _, sc := range osacResolved {
		byTier[sc.Tier] = sc
	}
	for _, sc := range cspResolved {
		byTier[sc.Tier] = sc
	}
	merged := make([]v1alpha1.ResolvedStorageClass, 0, len(byTier))
	for _, sc := range byTier {
		merged = append(merged, sc)
	}
	sort.Slice(merged, func(i, j int) bool {
		return merged[i].Tier < merged[j].Tier
	})
	return merged
}

// retainOSACStorageClasses returns existing resolved StorageClasses whose Tier
// matches one of the configured OSAC-managed tiers (or any non-CSP tier when
// an OSAC tier was skipped during resolution) so Stage 1 early stops or
// transient errors before Stage 2 do not clobber previously resolved OSAC
// StorageClasses on a comingled Tenant.
func retainOSACStorageClasses(
	existing []v1alpha1.ResolvedStorageClass,
	cspTiers []provisioning.TierDefinition,
	osacTiers []provisioning.TierDefinition,
	skippedOSACTiers bool,
) []v1alpha1.ResolvedStorageClass {
	if len(existing) == 0 || (!skippedOSACTiers && len(osacTiers) == 0) {
		return nil
	}
	cspSet := tierNameSet(cspTiers)
	osacSet := tierNameSet(osacTiers)
	var retained []v1alpha1.ResolvedStorageClass
	for _, sc := range existing {
		tier := strings.ToLower(sc.Tier)
		_, isCSP := cspSet[tier]
		_, isOSAC := osacSet[tier]
		if (skippedOSACTiers && !isCSP) || (!skippedOSACTiers && isOSAC) {
			retained = append(retained, sc)
		}
	}
	return retained
}

// mapCatalogEventToTenants fans out a storage catalog change notification to
// all Tenants in r.tenantNamespace.
func (r *StorageReconciler) mapCatalogEventToTenants(ctx context.Context, _ *v1alpha1.Tenant) []mcreconcile.Request {
	tenantList := &v1alpha1.TenantList{}
	if err := r.List(ctx, tenantList, client.InNamespace(r.tenantNamespace)); err != nil {
		ctrllog.FromContext(ctx).Error(err, "unable to list Tenants for storage catalog sync",
			"namespace", r.tenantNamespace)
		return nil
	}
	requests := make([]mcreconcile.Request, 0, len(tenantList.Items))
	for i := range tenantList.Items {
		requests = append(requests, mcreconcile.Request{
			Request: reconcile.Request{
				NamespacedName: client.ObjectKeyFromObject(&tenantList.Items[i]),
			},
		})
	}
	return requests
}

// SetupWithManager registers StorageReconciler, its Tenant, ClusterOrder,
// ComputeInstance, Volume, StorageClass, Secret, and catalog-change watches,
// and the periodic storage catalog sync runnable with the multicluster manager.
func (r *StorageReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.catalogEvents == nil {
		r.catalogEvents = make(chan event.TypedGenericEvent[*v1alpha1.Tenant], 1)
	}
	if err := mcbuilder.ControllerManagedBy(mgr).
		For(&v1alpha1.Tenant{},
			mcbuilder.WithPredicates(tenantNamespacePredicate(r.tenantNamespace)),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false)).
		Named("storage").
		Watches(
			&v1alpha1.ClusterOrder{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapClusterOrderToTenant),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false),
		).
		Watches(
			&v1alpha1.ComputeInstance{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapTenantWorkloadToDeletingTenant),
			mcbuilder.WithPredicates(tenantWorkloadDeletePredicate()),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false),
		).
		Watches(
			&v1alpha1.Volume{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapTenantWorkloadToDeletingTenant),
			mcbuilder.WithPredicates(tenantWorkloadDeletePredicate()),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false),
		).
		Watches(
			&storagev1.StorageClass{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapStorageClassToTenant),
			mcbuilder.WithPredicates(storageClassTenantPredicate()),
		).
		Watches(
			&corev1.Secret{},
			mchandler.EnqueueRequestsFromMapFunc(r.mapSecretToTenant),
			mcbuilder.WithPredicates(secretTenantPredicate()),
			mcbuilder.WithEngageWithLocalCluster(true),
			mcbuilder.WithEngageWithProviderClusters(false),
		).
		WatchesRawSource(
			crsource.TypedChannel(
				r.catalogEvents,
				handler.TypedEnqueueRequestsFromMapFunc(r.mapCatalogEventToTenants),
			),
		).
		Complete(r); err != nil {
		return err
	}

	if localMgr := mgr.GetLocalManager(); localMgr != nil {
		if err := localMgr.Add(NewStorageCatalogSyncRunnable(r, r.StatusPollInterval)); err != nil {
			return fmt.Errorf("storage catalog sync runnable: %w", err)
		}
	}
	return nil
}

// mapTenantWorkloadToDeletingTenant maps a deleted ComputeInstance or Volume CR
// to its owning Tenant only when that Tenant is actively being deleted, so
// StorageReconciler wakes immediately when the last workload drains.
func (r *StorageReconciler) mapTenantWorkloadToDeletingTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	tenantName := obj.GetAnnotations()[osacTenantKey]
	if tenantName == "" {
		return nil
	}

	tenant := &v1alpha1.Tenant{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: r.tenantNamespace, Name: tenantName}, tenant); err != nil {
		return nil
	}
	if tenant.DeletionTimestamp.IsZero() {
		return nil
	}

	return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(tenant)}}
}

// tenantWorkloadDeletePredicate passes only Delete events on resources carrying
// a non-empty osac.openshift.io/tenant annotation.
func tenantWorkloadDeletePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		UpdateFunc:  func(event.UpdateEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		DeleteFunc: func(e event.DeleteEvent) bool {
			return e.Object != nil && e.Object.GetAnnotations()[osacTenantKey] != ""
		},
	}
}

// secretTenantPredicate filters Secret watch events to storage config Secrets
// in the configured storage config namespace that carry the osac tenant label.
func secretTenantPredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		if obj.GetNamespace() != storageConfigNamespace() {
			return false
		}
		_, exists := obj.GetLabels()[osacTenantKey]
		return exists
	})
}
