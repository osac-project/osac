/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	availableCondition                = "Available"
	labelsReconciledCondition         = "LabelsReconciled"
	maasHubHealthCheckInterval        = 5 * time.Minute
	maasReconciliationTimeout         = 30 * time.Second
	maasHubProbeTimeout               = 10 * time.Second
	maasSpokeRequestTimeout           = 10 * time.Second
	maasPolicyReadTimeout             = 5 * time.Second
	maasGPURefreshInterval            = time.Minute
	maasGPUInventoryMaxAge            = 5 * time.Minute
	maasReadyPolicyNamespace          = "ai-grid-policies"
	maasReadyPolicyName               = "ai-grid-ready"
	managedClusterReadFailed          = "ManagedClusterReadFailed"
	managedClusterNotFoundReason      = "ManagedClusterNotFound"
	managedClusterReconciledCondition = "ManagedClusterReconciled"
	maasSpokeUnreachableReason        = "Unreachable"
	maasHubUnreachableReason          = "MaaSHubUnreachable"
	maasHubObserverFinalizer          = "osac.openshift.io/maas-hub-observer"
	aiGridEnabledLabel                = "ai-grid/enabled"
	aiGridRoleLabel                   = "ai-grid/role"
	aiGridRoleInference               = "inference"
	aiGridRoleIngress                 = "ingress"
	aiGridRoleCombined                = "combined"
	workloadClusterStatusTrue         = "True"
	workloadClusterStatusFalse        = "False"
	maasHubRegistrationsPageSize      = 200
	sharedTenant                      = "shared"
	metadataField                     = "metadata"
	maasCredentialsUnavailableMessage = "Could not load the registered MaaS Hub credentials."
	maasHubUnavailableMessage         = "Could not query the registered MaaS Hub."
	maasSpokeUnavailableMessage       = "Could not read the registered ManagedCluster from the MaaS Hub."
	managedClusterIdentityClaim       = "id.k8s.io"
	maasHubWatchUnavailableReason     = "MaaSHubWatchUnavailable"
	maasHubWatchUnavailableMessage    = "OSAC cannot maintain a watch on the MaaS Hub ManagedCluster API."
)

var errInactiveMaaSHub = errors.New("MaaS Hub projection is no longer managed")

var managedClusterGVR = schema.GroupVersionResource{
	Group: "cluster.open-cluster-management.io", Version: "v1", Resource: "managedclusters",
}

var maasPolicyGVR = schema.GroupVersionResource{
	Group: "policy.open-cluster-management.io", Version: "v1", Resource: "policies",
}

// MaaSWorkloadClusterReconciler owns MaaS observation on the OSAC Hub. A MaaS
// Hub is checked periodically; its ManagedCluster informer drives spoke updates,
// while the ready Policy informer refreshes provisioning status.
type MaaSWorkloadClusterReconciler struct {
	Client                 clnt.Client
	projectionReader       clnt.Reader
	SecretsClient          privatev1.SecretsClient
	WorkloadClustersClient privatev1.WorkloadClustersClient
	namespace              string

	// informer lifecycle is serialized by MaxConcurrentReconciles=1. Event
	// callbacks do not read or mutate this map.
	watchContext context.Context
	stopWatchers context.CancelFunc
	watchers     map[string]maasHubWatcher
	// Probe reconciliation and each watch worker own separate sweep cursors.
	probeSweeps map[string]maasOutageSweep
}

type maasHubWatcher struct {
	hubUID           types.UID
	cancel           context.CancelFunc
	searchCancel     context.CancelFunc
	secretVersion    int32
	kubeconfigDigest [sha256.Size]byte
	searchEndpoint   string
	searchTrustID    [sha256.Size]byte
	searchEnabled    bool
	searchDone       chan struct{}
	queue            workqueue.TypedRateLimitingInterface[maasQueueKey]
	policyQueue      workqueue.TypedRateLimitingInterface[bool]
	searchQueue      workqueue.TypedRateLimitingInterface[maasGPUSearchKey]
}

func NewMaaSWorkloadClusterReconciler(
	client clnt.Client, conn grpc.ClientConnInterface, namespace string,
) *MaaSWorkloadClusterReconciler {
	return &MaaSWorkloadClusterReconciler{
		Client:                 client,
		SecretsClient:          privatev1.NewSecretsClient(conn),
		WorkloadClustersClient: privatev1.NewWorkloadClustersClient(conn),
		namespace:              namespace,
		watchers:               make(map[string]maasHubWatcher),
	}
}

func (r *MaaSWorkloadClusterReconciler) setupWatcherLifecycle(mgr mcmanager.Manager) error {
	local := mgr.GetLocalManager()
	if local == nil {
		return errors.New("local manager is nil")
	}
	r.projectionReader = local.GetAPIReader()
	r.watchContext, r.stopWatchers = context.WithCancel(context.Background())
	if err := local.Add(manager.RunnableFunc(func(ctx context.Context) error {
		<-ctx.Done()
		r.stopWatchers()
		return nil
	})); err != nil {
		r.stopWatchers()
		return fmt.Errorf("register MaaS Hub watcher lifecycle: %w", err)
	}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, maasReconciliationTimeout)
	defer cancel()

	registration := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, request.NamespacedName, registration); err != nil {
		return ctrl.Result{}, clnt.IgnoreNotFound(err)
	}
	return r.reconcileRegistration(ctx, registration)
}

func (r *MaaSWorkloadClusterReconciler) reconcileRegistration(
	ctx context.Context, registration *v1alpha1.WorkloadCluster,
) (ctrl.Result, error) {
	if registration.Namespace != r.namespace {
		return ctrl.Result{}, nil
	}
	isHub := hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSHub)
	isSpoke := hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSSpoke)
	if !isHub || registration.DeletionTimestamp != nil || registration.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged {
		r.forgetHub(registration.Name)
	}
	if registration.DeletionTimestamp != nil {
		if slices.Contains(registration.Finalizers, maasHubObserverFinalizer) {
			registration.Finalizers = slices.DeleteFunc(registration.Finalizers, func(value string) bool {
				return value == maasHubObserverFinalizer
			})
			if err := r.Client.Update(ctx, registration); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}
	if registration.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged {
		return ctrl.Result{}, nil
	}
	if !isHub && !isSpoke {
		return ctrl.Result{}, nil
	}
	response, err := r.WorkloadClustersClient.Get(ctx,
		privatev1.WorkloadClustersGetRequest_builder{Id: registration.Name}.Build())
	if err != nil {
		if status.Code(err) == codes.NotFound {
			r.forgetHub(registration.Name)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("verify Fulfillment WorkloadCluster registration: %w", err)
	}
	if !workloadClusterMatchesRegistration(registration, response.GetObject()) {
		r.forgetHub(registration.Name)
		return ctrl.Result{}, nil
	}
	if !isHub {
		r.enqueueRegisteredSpoke(response.GetObject())
		return ctrl.Result{}, nil
	}
	if !slices.Contains(registration.Finalizers, maasHubObserverFinalizer) {
		registration.Finalizers = append(registration.Finalizers, maasHubObserverFinalizer)
		if err := r.Client.Update(ctx, registration); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	probeCtx, cancelProbe := context.WithTimeout(ctx, maasHubProbeTimeout)
	secretVersion, kubeconfigDigest, hubConfig, remote, err := workloadClusterClient(probeCtx, r.SecretsClient, registration.Spec.Secret)
	if err != nil {
		cancelProbe()
		r.stopWatcher(registration.Name)
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, r.reportProbeOutage(ctx, registration, "CredentialsUnavailable", maasCredentialsUnavailableMessage)
	}
	_, err = remote.Resource(managedClusterGVR).List(probeCtx, metav1.ListOptions{Limit: 1})
	cancelProbe()
	if err != nil {
		r.stopWatcher(registration.Name)
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, r.reportProbeOutage(ctx, registration, "MaaSHubUnreachable", maasHubUnavailableMessage)
	}
	r.stopSearchWorkerOnCredentialRotation(registration.Name, registration.UID, secretVersion, kubeconfigDigest)
	searchCtx, cancelSearch := context.WithTimeout(ctx, maasHubProbeTimeout)
	searchEndpoint, routeErr := discoverMaaSSearchEndpoint(searchCtx, remote)
	cancelSearch()
	var search maasGPUSearch
	if routeErr != nil {
		fields := make([]any, 0, 10)
		fields = append(fields, "hub", registration.Name, "searchNamespace", maasSearchNamespace, "service", maasSearchServiceName)
		fields = append(fields, maaSSearchRouteConflictLogFields(routeErr)...)
		ctrl.Log.Error(safeMaaSErrorForLog(routeErr), "ACM Search Route lookup failed; preserving Search only with current credentials and trust", fields...)
		if current, ok := r.watchers[registration.Name]; ok {
			// Keep the healthy core watch across a transient Route lookup failure.
			// Rebuild Search trust from the current Hub credentials before reuse;
			// ensureInformerWithSearch replaces the watcher if trust changed.
			searchEndpoint = maasSearchEndpointForRouteLookupFailure(current,
				maasWatcherCredentialsUnchanged(current, registration.UID, secretVersion, kubeconfigDigest))
			if searchEndpoint != "" {
				searchClient, setupErr := newMaaSSearchClient(searchEndpoint, hubConfig)
				if setupErr != nil {
					ctrl.Log.Error(safeMaaSErrorForLog(setupErr), "MaaS GPU inventory is disabled because ACM Search setup failed", "hub", registration.Name)
					searchEndpoint = ""
				} else {
					search = searchClient
				}
			}
		}
	} else if searchEndpoint == "" {
		ctrl.Log.Info("ACM Search Route is unavailable; GPU inventory search is skipped",
			"hub", registration.Name, "namespace", maasSearchNamespace, "service", maasSearchServiceName)
	} else {
		searchClient, err := newMaaSSearchClient(searchEndpoint, hubConfig)
		if err != nil {
			ctrl.Log.Error(safeMaaSErrorForLog(err), "MaaS GPU inventory is disabled because ACM Search setup failed", "hub", registration.Name)
		} else if searchClient != nil {
			search = searchClient
		}
	}
	delete(r.probeSweeps, registration.Name)
	if err := r.ensureInformerWithSearch(registration, secretVersion, kubeconfigDigest, remote, search, searchEndpoint); err != nil {
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, err
	}
	if err := r.reportCatalogApplications(ctx, registration.Name, remote); err != nil {
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, err
	}
	return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, nil
}

func (r *MaaSWorkloadClusterReconciler) reportProbeOutage(ctx context.Context, hub *v1alpha1.WorkloadCluster, reason, message string) error {
	err := r.reportHubObservation(ctx, hub, false, reason, message, time.Now(), false)
	if errors.Is(err, errInactiveMaaSHub) {
		return nil
	}
	return errors.Join(err, r.markSpokesUnreachable(ctx, hub, maasHubUnreachableReason, "selected MaaS Hub is unreachable"))
}

func (r *MaaSWorkloadClusterReconciler) enqueueRegisteredSpoke(registration *privatev1.WorkloadCluster) {
	config := registration.GetSpec().GetMaasSpokeConfig()
	if watcher, ok := r.watchers[config.GetMaasHub().GetId()]; ok && watcher.queue != nil && !watcher.queue.ShuttingDown() {
		watcher.queue.Add(maasQueueKey{spoke: effectiveManagedClusterName(registration)})
	}
	// If the hub has no watcher, its recovery snapshot picks up the registration.
}

// Keep completed pages with this watch generation. A slow Fulfillment page or
// status write can then be retried without repeating the successful ACM List.
func (r *MaaSWorkloadClusterReconciler) collectSpokeSnapshot(
	ctx context.Context, hubID string, remote dynamic.Interface, recovery *maasWatchRecovery,
) error {
	for !recovery.acmListed {
		if err := ctx.Err(); err != nil {
			return err
		}
		list, err := remote.Resource(managedClusterGVR).List(ctx, metav1.ListOptions{
			Limit: maasHubRegistrationsPageSize, Continue: recovery.continueToken,
		})
		if err != nil {
			if apierrors.IsResourceExpired(err) {
				recovery.names = nil
				recovery.continueToken = ""
			}
			return err
		}
		if recovery.names == nil {
			recovery.names = make(map[string]struct{}, len(list.Items))
		}
		for i := range list.Items {
			if name := list.Items[i].GetName(); name != "" {
				recovery.names[name] = struct{}{}
			}
		}
		recovery.continueToken = list.GetContinue()
		recovery.acmListed = recovery.continueToken == ""
	}
	for !recovery.listed {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := r.listRegistrationPage(ctx, hubID, "", recovery.after)
		if err != nil {
			return fmt.Errorf("list registered MaaS spokes: %w", err)
		}
		items := page.GetItems()
		for _, registration := range items {
			if registration.GetSpec().GetMaasSpokeConfig().GetMaasHub().GetId() == hubID {
				if name := effectiveManagedClusterName(registration); name != "" {
					recovery.names[name] = struct{}{}
				}
			}
		}
		recovery.listed = len(items) == 0 || int32(len(items)) >= page.GetTotal()
		if len(items) > 0 {
			recovery.after = items[len(items)-1].GetId()
		}
	}
	return ctx.Err()
}

func effectiveManagedClusterName(registration *privatev1.WorkloadCluster) string {
	name := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetName()
	if name == "" {
		return registration.GetMetadata().GetName()
	}
	return name
}

func workloadClusterMatchesRegistration(cr *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster) bool {
	metadata := registration.GetMetadata()
	if cr.Name != registration.GetId() || metadata.GetTenant() != sharedTenant {
		return false
	}
	spec := registration.GetSpec()
	if cr.Spec.SourceHub != spec.GetSourceHub().GetId() || cr.Spec.Secret != spec.GetSecret().GetId() ||
		!workloadClusterTypesMatch(cr.Spec.ClusterTypes, spec.GetClusterTypes()) {
		return false
	}
	if (cr.Spec.MaasHubConfig == nil) != (spec.GetMaasHubConfig() == nil) {
		return false
	}
	if (cr.Spec.MaasSpokeConfig == nil) != (spec.GetMaasSpokeConfig() == nil) {
		return false
	}
	if config := spec.GetMaasSpokeConfig(); config != nil {
		registrationName := effectiveManagedClusterName(registration)
		if registrationName == "" {
			registrationName = registration.GetId()
		}
		if cr.Spec.MaasSpokeConfig.MaasHub != config.GetMaasHub().GetId() ||
			cr.Spec.MaasSpokeConfig.AutoDiscovered != config.GetAutoDiscovered() ||
			!maasManagedClusterConfigMatches(cr.Spec.MaasSpokeConfig.ManagedCluster, config.GetManagedCluster(), registrationName) {
			return false
		}
	}
	return true
}

func maasManagedClusterConfigMatches(
	actual *v1alpha1.MaasManagedClusterConfig, desired *privatev1.MaasManagedClusterConfig,
	registrationName string,
) bool {
	if (actual == nil) != (desired == nil) {
		return false
	}
	if desired == nil {
		return true
	}
	desiredName := desired.GetName()
	if desiredName == "" {
		desiredName = registrationName
	}
	return actual.Name == desiredName && maps.Equal(actual.Labels, desired.GetLabels()) &&
		maps.Equal(actual.Annotations, desired.GetAnnotations()) &&
		optionalBoolEqual(actual.HubAcceptsClient, desired.HasHubAcceptsClient(), desired.GetHubAcceptsClient())
}

func workloadClusterTypesMatch(actual []v1alpha1.WorkloadClusterType, desired []privatev1.ClusterType) bool {
	if len(actual) != len(desired) {
		return false
	}
	for _, clusterType := range desired {
		var expected v1alpha1.WorkloadClusterType
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			expected = v1alpha1.WorkloadClusterTypeMaaSHub
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			expected = v1alpha1.WorkloadClusterTypeMaaSSpoke
		case privatev1.ClusterType_CLUSTER_TYPE_VMAAS:
			expected = v1alpha1.WorkloadClusterTypeVMaaS
		case privatev1.ClusterType_CLUSTER_TYPE_CLAAS:
			expected = v1alpha1.WorkloadClusterTypeCLaaS
		default:
			return false
		}
		if !slices.Contains(actual, expected) {
			return false
		}
	}
	return true
}

func hasWorkloadClusterType(object *v1alpha1.WorkloadCluster, wanted v1alpha1.WorkloadClusterType) bool {
	for _, clusterType := range object.Spec.ClusterTypes {
		if clusterType == wanted {
			return true
		}
	}
	return false
}

func (r *MaaSWorkloadClusterReconciler) ensureInformer(
	hub *v1alpha1.WorkloadCluster, secretVersion int32, kubeconfigDigest [sha256.Size]byte, remote dynamic.Interface,
) error {
	return r.ensureInformerWithSearch(hub, secretVersion, kubeconfigDigest, remote, nil, "")
}

func (r *MaaSWorkloadClusterReconciler) ensureInformerWithSearch(
	hub *v1alpha1.WorkloadCluster, secretVersion int32, kubeconfigDigest [sha256.Size]byte, remote dynamic.Interface,
	search maasGPUSearch, searchEndpoint string,
) error {
	if search == nil {
		searchEndpoint = ""
	}
	if r.watchContext == nil {
		return errors.New("MaaS Hub watcher context is not initialized")
	}
	current, replacing := r.watchers[hub.Name]
	credentialsUnchanged := replacing && maasWatcherCredentialsUnchanged(current, hub.UID, secretVersion, kubeconfigDigest)
	var searchTrustID [sha256.Size]byte
	if search != nil {
		searchTrustID = search.SearchTrustID()
	}
	if replacing && current.cancel != nil && current.queue != nil && !current.queue.ShuttingDown() &&
		current.hubUID == hub.UID && current.secretVersion == secretVersion &&
		current.kubeconfigDigest == kubeconfigDigest && current.searchEndpoint == searchEndpoint {
		// A failed setup must disable the old client: it may trust a stale Search
		// CA bundle. Reuse only when the desired Search state matches the watcher.
		if (search == nil && !current.searchEnabled) ||
			(search != nil && current.searchEnabled && current.searchTrustID == searchTrustID) {
			return nil
		}
	}
	r.stopWatcher(hub.Name)
	watchCtx, cancel := context.WithCancel(r.watchContext)
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
	policyQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[bool]())
	var searchQueue workqueue.TypedRateLimitingInterface[maasGPUSearchKey]
	var searchCtx context.Context
	var cancelSearch context.CancelFunc
	var searchDone chan struct{}
	if search != nil {
		searchCtx, cancelSearch = context.WithCancel(watchCtx)
		searchQueue = workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
		searchDone = make(chan struct{})
	}
	shutdownQueues := func() {
		queue.ShutDown()
		policyQueue.ShutDown()
		if cancelSearch != nil {
			cancelSearch()
		}
		if searchQueue != nil {
			searchQueue.ShutDown()
		}
	}
	health := &maasWatchHealth{queue: queue, watcher: watchCtx}
	listWatch := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			listCtx, cancelList := context.WithTimeout(ctx, maasReconciliationTimeout)
			defer cancelList()
			return remote.Resource(managedClusterGVR).List(listCtx, options)
		},
		WatchFuncWithContext: health.watch(remote.Resource(managedClusterGVR).Watch),
	}
	// Keep discovery event-driven. A full informer resync would enqueue unrelated
	// ManagedClusters; events refresh registered spokes and Policy changes refresh
	// provisioning status.
	informer := cache.NewSharedIndexInformer(
		cache.ToListWatcherWithWatchListSemantics(listWatch, remote),
		&unstructured.Unstructured{}, 0, cache.Indexers{},
	)
	if err := informer.SetWatchErrorHandlerWithContext(func(ctx context.Context, _ *cache.Reflector, err error) {
		ctrl.Log.Error(errors.New("remote ManagedCluster watch request failed"), "MaaS Hub ManagedCluster watch failed",
			"hub", hub.Name, "reason", apierrors.ReasonForError(err))
		health.unavailable(ctx, 0)
	}); err != nil {
		cancel()
		shutdownQueues()
		return fmt.Errorf("configure MaaS ManagedCluster watch health: %w", err)
	}
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(object any) { enqueueManagedCluster(queue, object) },
		UpdateFunc: func(_, object any) { enqueueManagedCluster(queue, object) },
		DeleteFunc: func(object any) { enqueueManagedCluster(queue, object) },
	}); err != nil {
		cancel()
		shutdownQueues()
		return fmt.Errorf("watch MaaS ManagedClusters: %w", err)
	}
	policyInformer, err := newMaaSReadyPolicyInformer(remote, policyQueue)
	if err != nil {
		cancel()
		shutdownQueues()
		return fmt.Errorf("watch AI Grid ready Policy: %w", err)
	}
	if err := policyInformer.SetWatchErrorHandlerWithContext(func(_ context.Context, _ *cache.Reflector, err error) {
		ctrl.Log.Error(safeMaaSErrorForLog(err), "AI Grid ready Policy watch failed", "hub", hub.Name)
	}); err != nil {
		cancel()
		shutdownQueues()
		return fmt.Errorf("configure AI Grid ready Policy watch health: %w", err)
	}
	r.watchers[hub.Name] = maasHubWatcher{
		hubUID: hub.UID, cancel: cancel, searchCancel: cancelSearch,
		secretVersion: secretVersion, kubeconfigDigest: kubeconfigDigest,
		searchEndpoint: searchEndpoint, searchTrustID: searchTrustID,
		searchEnabled: search != nil, searchDone: searchDone,
		queue: queue, policyQueue: policyQueue, searchQueue: searchQueue,
	}
	go func() {
		<-watchCtx.Done()
		shutdownQueues()
	}()
	if replacing && current.hubUID == hub.UID && !credentialsUnchanged {
		// The worker retries this write independently until the new watch reports health.
		queue.Add(maasQueueKey{health: watchCtx, rotated: true, observedAt: time.Now()})
	}
	go informer.RunWithContext(watchCtx)
	runMaaSReadyPolicyInformer(watchCtx, policyInformer, policyQueue)
	go r.runManagedClusterQueueWithSearch(hub, remote, search, queue, searchQueue, policyQueue)
	go r.runMaaSPolicyQueue(watchCtx, hub, remote, policyQueue)
	if searchQueue != nil {
		go func() {
			defer close(searchDone)
			r.runMaaSGPUSearchQueue(searchCtx, hub.Name, hub.UID, remote, searchEndpoint, search, searchQueue)
		}()
	}
	return nil
}

// Stop Search work as soon as a successful Hub probe observes rotated credentials.
// The core ManagedCluster watcher remains active until its normal replacement.
func (r *MaaSWorkloadClusterReconciler) stopSearchWorkerOnCredentialRotation(
	hubID string, hubUID types.UID, secretVersion int32, kubeconfigDigest [sha256.Size]byte,
) {
	current, ok := r.watchers[hubID]
	if !ok || maasWatcherCredentialsUnchanged(current, hubUID, secretVersion, kubeconfigDigest) {
		return
	}
	r.stopMaaSSearchWorker(current)
	current.searchCancel = nil
	current.searchQueue = nil
	current.searchDone = nil
	current.searchEnabled = false
	r.watchers[hubID] = current
}

func (r *MaaSWorkloadClusterReconciler) stopMaaSSearchWorker(current maasHubWatcher) {
	if current.searchCancel != nil {
		current.searchCancel()
	}
	if current.searchQueue != nil {
		current.searchQueue.ShutDown()
	}
	if current.searchDone != nil {
		<-current.searchDone
	}
}

func newMaaSReadyPolicyInformer(
	remote dynamic.Interface, queue workqueue.TypedRateLimitingInterface[bool],
) (cache.SharedIndexInformer, error) {
	selector := fields.OneTermEqualSelector("metadata.name", maasReadyPolicyName).String()
	listWatch := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			listCtx, cancel := context.WithTimeout(ctx, maasReconciliationTimeout)
			defer cancel()
			options.FieldSelector = selector
			return remote.Resource(maasPolicyGVR).Namespace(maasReadyPolicyNamespace).List(listCtx, options)
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			options.FieldSelector = selector
			return boundedMaaSPolicyWatch(func(watchCtx context.Context, watchOptions metav1.ListOptions) (watch.Interface, error) {
				return remote.Resource(maasPolicyGVR).Namespace(maasReadyPolicyNamespace).Watch(watchCtx, watchOptions)
			})(ctx, options)
		},
	}
	informer := cache.NewSharedIndexInformer(
		cache.ToListWatcherWithWatchListSemantics(listWatch, remote), &unstructured.Unstructured{}, 0, cache.Indexers{},
	)
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { queue.Add(true) },
		UpdateFunc: func(any, any) { queue.Add(true) },
		DeleteFunc: func(any) { queue.Add(true) },
	}); err != nil {
		return nil, err
	}
	return informer, nil
}

func runMaaSReadyPolicyInformer(
	ctx context.Context, informer cache.SharedIndexInformer, queue workqueue.TypedRateLimitingInterface[bool],
) {
	go informer.RunWithContext(ctx)
	go func() {
		if cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
			queue.Add(true)
		}
	}()
}

func boundedMaaSPolicyWatch(open cache.WatchFuncWithContext) cache.WatchFuncWithContext {
	return boundedMaaSWatch(open, maasHubProbeTimeout)
}

func boundedMaaSWatch(open cache.WatchFuncWithContext, handshakeTimeout time.Duration) cache.WatchFuncWithContext {
	return func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
		streamCtx, cancel := context.WithCancel(ctx)
		timer := time.AfterFunc(handshakeTimeout, cancel)
		stream, err := open(streamCtx, options)
		if !timer.Stop() {
			if stream != nil {
				stream.Stop()
			}
			err = context.DeadlineExceeded
		}
		if err != nil {
			cancel()
			return nil, err
		}
		if seconds := ptr.Deref(options.TimeoutSeconds, 0); seconds > 0 {
			timer.Reset(time.Duration(seconds)*time.Second + handshakeTimeout)
		}
		return &maasManagedClusterStream{Interface: stream, events: stream.ResultChan(), onStop: func() {
			timer.Stop()
			cancel()
		}}, nil
	}
}

func readMaaSProvisioning(ctx context.Context, remote dynamic.Interface) (map[string]string, error) {
	policy, err := remote.Resource(maasPolicyGVR).Namespace(maasReadyPolicyNamespace).Get(
		ctx, maasReadyPolicyName, metav1.GetOptions{},
	)
	if apierrors.IsNotFound(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	entries, found, err := unstructured.NestedSlice(policy.Object, "status", "status")
	if err != nil {
		return nil, fmt.Errorf("read AI Grid ready Policy status: %w", err)
	}
	provisioning := map[string]string{}
	if !found {
		return provisioning, nil
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name, _ := entry["clustername"].(string)
		if name == "" {
			continue
		}
		switch compliance, _ := entry["compliant"].(string); compliance {
		case "Compliant", "NonCompliant":
			provisioning[name] = compliance
		default:
			provisioning[name] = "Pending"
		}
	}
	return provisioning, nil
}

func safeMaaSErrorForLog(err error) error {
	reason := apierrors.ReasonForError(err)
	switch reason {
	case metav1.StatusReasonUnauthorized, metav1.StatusReasonForbidden,
		metav1.StatusReasonNotFound, metav1.StatusReasonAlreadyExists,
		metav1.StatusReasonConflict, metav1.StatusReasonGone,
		metav1.StatusReasonInvalid, metav1.StatusReasonServerTimeout,
		metav1.StatusReasonTimeout, metav1.StatusReasonTooManyRequests,
		metav1.StatusReasonBadRequest, metav1.StatusReasonMethodNotAllowed,
		metav1.StatusReasonNotAcceptable, metav1.StatusReasonRequestEntityTooLarge,
		metav1.StatusReasonUnsupportedMediaType, metav1.StatusReasonInternalError,
		metav1.StatusReasonServiceUnavailable:
		return errors.New(string(reason))
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("request deadline exceeded")
	}
	if errors.Is(err, context.Canceled) {
		return errors.New("request canceled")
	}
	return errors.New("remote request failed")
}

func maasWatcherCredentialsUnchanged(
	current maasHubWatcher, hubUID types.UID, secretVersion int32, kubeconfigDigest [sha256.Size]byte,
) bool {
	return current.hubUID == hubUID && current.secretVersion == secretVersion && current.kubeconfigDigest == kubeconfigDigest
}

func maasSearchEndpointForRouteLookupFailure(current maasHubWatcher, credentialsUnchanged bool) string {
	if credentialsUnchanged && current.searchEnabled {
		return current.searchEndpoint
	}
	return ""
}

// The reflector calls Stop when it finishes consuming an established stream,
// including a normal EOF that never reaches its watch-error handler.
type maasManagedClusterStream struct {
	watch.Interface
	events <-chan watch.Event
	onStop func()
}

func (s *maasManagedClusterStream) ResultChan() <-chan watch.Event {
	return s.events
}

// A streaming list delivers its initial objects as watch events. Forward them
// to the reflector before starting recovery at the initial-events-end bookmark.
func watchListEvents(ctx context.Context, events <-chan watch.Event, synced func()) <-chan watch.Event {
	result := make(chan watch.Event)
	go func() {
		defer close(result)
		initTimer := time.NewTimer(maasReconciliationTimeout)
		defer initTimer.Stop()
		// EOF before the bookmark makes the reflector retry the same streaming
		// list. A terminal error lets it fall back to a regular List and Watch.
		reportIncomplete := func(status *apierrors.StatusError) {
			select {
			case result <- watch.Event{Type: watch.Error, Object: &status.ErrStatus}:
			case <-ctx.Done():
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-initTimer.C:
				reportIncomplete(apierrors.NewTimeoutError("timed out waiting for initial ManagedCluster events", 0))
				return
			case event, ok := <-events:
				if !ok {
					if synced != nil && ctx.Err() == nil {
						reportIncomplete(apierrors.NewServiceUnavailable("ManagedCluster watch closed before the initial-events-end bookmark"))
					}
					return
				}
				var initialEventsEnd bool
				if synced != nil && event.Type == watch.Bookmark {
					obj, ok := event.Object.(metav1.Object)
					initialEventsEnd = ok && obj.GetAnnotations()[metav1.InitialEventsAnnotationKey] == labelValueTrue
				}
				select {
				case <-ctx.Done():
					return
				case <-initTimer.C:
					reportIncomplete(apierrors.NewTimeoutError("timed out waiting for initial ManagedCluster events", 0))
					return
				case result <- event:
				}
				if initialEventsEnd {
					initTimer.Stop()
					synced()
					synced = nil
				}
			}
		}
	}()
	return result
}

func (s *maasManagedClusterStream) Stop() {
	s.onStop()
	s.Interface.Stop()
}

// Spoke keys are deduplicated by name. A health event carries a context that
// expires on the next transition or when the hub watcher stops.
type maasQueueKey struct {
	spoke       string
	health      context.Context
	rotated     bool
	recovery    *maasWatchRecovery
	forceOutage bool
	observedAt  time.Time
}

type maasGPUSearchKey struct {
	registrationID string
	cluster        string
	identity       string
}

// A watch renewal gets one grace interval, including its recovery List.
// Only a completed snapshot starts a new interval on the next close.
const (
	maasRecovering uint32 = iota
	maasRecovered
	maasClosed
)

type maasWatchRecovery struct {
	deadline     time.Time
	state        atomic.Uint32
	outage       context.Context
	cancelOutage context.CancelFunc
	// Only the queue worker accesses snapshot progress.
	acmListed     bool
	continueToken string
	names         map[string]struct{}
	after         string
	listed        bool
}

type maasWatchHealth struct {
	queue        workqueue.TypedRateLimitingInterface[maasQueueKey]
	current      context.Context
	cancel       context.CancelFunc
	recoverBy    time.Time
	watcher      context.Context
	outage       context.Context
	cancelOutage context.CancelFunc
}

func (h *maasWatchHealth) transition(ctx context.Context) context.Context {
	if h.cancel != nil {
		h.cancel()
	}
	h.current, h.cancel = context.WithCancel(ctx)
	return h.current
}

// An interrupted recovery keeps the original outage deadline across streams.
func (h *maasWatchHealth) ensureOutage(ctx context.Context, delay time.Duration) {
	if h.outage != nil && h.outage.Err() == nil {
		return
	}
	if h.watcher != nil {
		ctx = h.watcher
	}
	h.outage, h.cancelOutage = context.WithCancel(ctx)
	h.recoverBy = time.Now().Add(delay)
	h.queue.AddAfter(maasQueueKey{health: h.outage, observedAt: h.recoverBy}, delay)
}

func (h *maasWatchHealth) unavailable(ctx context.Context, delay time.Duration) {
	if h.cancel != nil {
		h.cancel()
	}
	active := h.outage != nil && h.outage.Err() == nil
	h.ensureOutage(ctx, delay)
	if active && delay == 0 {
		// A rejected ordinary Watch is a distinct observation and bypasses grace.
		h.recoverBy = time.Now()
		h.queue.Add(maasQueueKey{health: h.outage, observedAt: h.recoverBy})
	}
}

func (h *maasWatchHealth) watch(open cache.WatchFuncWithContext) cache.WatchFuncWithContext {
	return func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
		streamCtx, cancel := context.WithCancel(ctx)
		// Bound the handshake independently of the established stream.
		timer := time.AfterFunc(maasHubProbeTimeout, cancel)
		stream, err := open(streamCtx, options)
		if !timer.Stop() {
			if stream != nil {
				stream.Stop()
			}
			err = context.DeadlineExceeded
		}
		if err != nil {
			cancel()
			var grace time.Duration
			if ptr.Deref(options.SendInitialEvents, false) {
				grace = maasHubProbeTimeout
			}
			h.unavailable(ctx, grace)
			return nil, err
		}
		// The reflector requests server-side renewal. Also cancel the HTTP
		// stream locally if the server never closes it.
		if seconds := ptr.Deref(options.TimeoutSeconds, 0); seconds > 0 {
			timer.Reset(time.Duration(seconds)*time.Second + maasHubProbeTimeout)
		}
		lifetime := h.transition(ctx)
		h.ensureOutage(ctx, maasHubProbeTimeout)
		recovery := &maasWatchRecovery{deadline: h.recoverBy, outage: h.outage, cancelOutage: h.cancelOutage}
		enqueueRecovery := func() { h.queue.Add(maasQueueKey{health: lifetime, recovery: recovery}) }
		events := stream.ResultChan()
		if ptr.Deref(options.SendInitialEvents, false) {
			events = watchListEvents(lifetime, events, enqueueRecovery)
		} else {
			enqueueRecovery()
		}
		return &maasManagedClusterStream{Interface: stream, events: events, onStop: func() {
			timer.Stop()
			if h.current == lifetime {
				if recovery.state.Swap(maasClosed) == maasRecovered {
					// The completed recovery ended the previous outage interval.
					recovery.cancelOutage()
				}
				h.unavailable(ctx, maasHubProbeTimeout)
			}
			cancel()
		}}, nil
	}
}

func enqueueManagedCluster(queue workqueue.TypedRateLimitingInterface[maasQueueKey], object any) {
	if deleted, ok := object.(cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	} else if deleted, ok := object.(*cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	}
	managedCluster, ok := object.(*unstructured.Unstructured)
	if ok && managedCluster.GetName() != "" {
		queue.Add(maasQueueKey{spoke: managedCluster.GetName()})
	}
}

func (r *MaaSWorkloadClusterReconciler) runManagedClusterQueue(
	hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, queue workqueue.TypedRateLimitingInterface[maasQueueKey],
) {
	r.runManagedClusterQueueWithSearch(hub, remote, nil, queue, nil, nil)
}

func (r *MaaSWorkloadClusterReconciler) runManagedClusterQueueWithSearch(
	hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, search maasGPUSearch,
	queue workqueue.TypedRateLimitingInterface[maasQueueKey],
	searchQueue workqueue.TypedRateLimitingInterface[maasGPUSearchKey],
	policyQueue workqueue.TypedRateLimitingInterface[bool],
) {
	var ready context.Context
	deferredSpokes := map[string]struct{}{}
	var publishedOutage context.Context
	var sweep maasOutageSweep
	for {
		key, shutdown := queue.Get()
		if shutdown {
			return
		}
		lifetime := key.health
		if lifetime == nil {
			lifetime = ready
			if lifetime == nil || lifetime.Err() != nil {
				if key.spoke != "" {
					deferredSpokes[key.spoke] = struct{}{}
				}
				lifetime = publishedOutage
			}
		}
		if lifetime == nil || lifetime.Err() != nil {
			queue.Forget(key)
			queue.Done(key)
			continue
		}
		ctx, cancel := context.WithTimeout(lifetime, maasReconciliationTimeout)
		var err error
		switch {
		case key.rotated:
			if ready == nil && publishedOutage == nil {
				err = r.reportHubObservation(ctx, hub, false, maasHubWatchUnavailableReason, maasHubWatchUnavailableMessage, key.observedAt, false)
			}
		case key.recovery != nil:
			if ready == lifetime {
				break
			}
			err = r.processMaaSRecovery(ctx, hub, remote, key.recovery, lifetime, publishedOutage != nil,
				&ready, &publishedOutage, &sweep, deferredSpokes, queue, policyQueue)
		case key.health != nil:
			// A successful snapshot supersedes the queued renewal deadline.
			publishedOutage, err = r.processMaaSHealthFailure(ctx, hub, key, lifetime, ready, publishedOutage, &sweep)
		case lifetime == publishedOutage:
			_, err = r.reportSpokeReadFailure(ctx, hub, key.spoke, sweep.observedAt, maasHubWatchUnavailableReason,
				"selected MaaS Hub watch is unavailable")
		default:
			err = r.processMaaSSpokeQueueKey(ctx, hub, remote, key.spoke, search, searchQueue, policyQueue)
		}
		if err == nil {
			err = ctx.Err()
		}
		cancel()
		if err != nil && lifetime.Err() == nil && !errors.Is(err, errInactiveMaaSHub) {
			ctrl.Log.Error(errors.New("MaaS ManagedCluster reconciliation failed"), "failed to reconcile MaaS ManagedCluster",
				"spoke", key.spoke, "reason", apierrors.ReasonForError(err))
			queue.AddRateLimited(key)
		} else {
			queue.Forget(key)
		}
		queue.Done(key)
	}
}

func (r *MaaSWorkloadClusterReconciler) processMaaSSpokeQueueKey(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, name string,
	search maasGPUSearch,
	searchQueue workqueue.TypedRateLimitingInterface[maasGPUSearchKey],
	policyQueue workqueue.TypedRateLimitingInterface[bool],
) error {
	needsPolicyRefresh, _, observationEstablished, err := r.reconcileSpokeWithSearch(ctx, hub, remote, name, nil, search, searchQueue)
	if needsPolicyRefresh && observationEstablished && policyQueue != nil {
		policyQueue.Add(true)
	}
	return err
}

func (r *MaaSWorkloadClusterReconciler) processMaaSRecovery(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, recovery *maasWatchRecovery,
	lifetime context.Context, outagePublished bool, ready *context.Context, publishedOutage *context.Context,
	sweep *maasOutageSweep, deferredSpokes map[string]struct{}, queue workqueue.TypedRateLimitingInterface[maasQueueKey],
	policyQueue workqueue.TypedRateLimitingInterface[bool],
) error {
	correctReady, err := r.recoverWatch(ctx, hub, remote, recovery, outagePublished)
	if correctReady && recovery.outage != nil {
		// A canceled Ready patch can still arrive. Force the corrective
		// outage even if that late write has a newer observation time.
		queue.Add(maasQueueKey{health: recovery.outage, forceOutage: true, observedAt: time.Now()})
	}
	if err != nil {
		return err
	}
	*ready = lifetime
	if policyQueue != nil {
		policyQueue.Add(true)
	}
	for name := range recovery.names {
		queue.Add(maasQueueKey{spoke: name})
	}
	recovery.names = nil
	for name := range deferredSpokes {
		queue.Add(maasQueueKey{spoke: name})
	}
	clear(deferredSpokes)
	*publishedOutage = nil
	*sweep = maasOutageSweep{}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) processMaaSHealthFailure(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, key maasQueueKey, lifetime, ready, publishedOutage context.Context,
	sweep *maasOutageSweep,
) (context.Context, error) {
	if ready == lifetime {
		return publishedOutage, nil
	}
	hubErr := r.reportHubObservation(ctx, hub, false, maasHubWatchUnavailableReason, maasHubWatchUnavailableMessage,
		key.observedAt, key.forceOutage)
	if errors.Is(hubErr, errInactiveMaaSHub) {
		return publishedOutage, nil
	}
	if hubErr == nil {
		publishedOutage = lifetime
	}
	err := hubErr
	if !sweep.complete {
		if sweep.observedAt.IsZero() {
			sweep.observedAt = key.observedAt
		}
		err = errors.Join(err, r.sweepUnreachableSpokes(ctx, sweep, hub, maasHubWatchUnavailableReason,
			"selected MaaS Hub watch is unavailable"))
	}
	return publishedOutage, err
}

func (r *MaaSWorkloadClusterReconciler) refreshMaaSProvisioning(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface,
) error {
	listCtx, cancelList := context.WithTimeout(ctx, maasReconciliationTimeout)
	registrations, err := r.listRegistrations(listCtx, hub.Name, "")
	cancelList()
	if err != nil {
		return fmt.Errorf("list MaaS spoke registrations for Policy update: %w", err)
	}
	var refreshErr error
	type policyTarget struct {
		registration *privatev1.WorkloadCluster
		identity     string
	}
	targets := make([]policyTarget, 0, len(registrations))
	for _, registration := range registrations {
		name := effectiveManagedClusterName(registration)
		if !matchesManagedClusterSpoke(registration, hub.Name, name) {
			continue
		}
		spokeCtx, cancelSpoke := context.WithTimeout(ctx, maasSpokeRequestTimeout)
		projected, pending, projectionErr := r.policyManagedProjection(
			spokeCtx, clnt.ObjectKey{Namespace: r.namespace, Name: registration.GetId()},
		)
		if projectionErr != nil {
			refreshErr = errors.Join(refreshErr, fmt.Errorf("snapshot MaaS spoke %q before ready Policy read: %w", name, projectionErr))
		} else if pending {
			refreshErr = errors.Join(refreshErr, fmt.Errorf("projected MaaS spoke %q is not available for Policy refresh", name))
		} else if projected == nil {
			// Unmanaged and deleting projections are intentionally excluded.
		} else if !workloadClusterMatchesRegistration(projected, registration) {
			refreshErr = errors.Join(refreshErr, fmt.Errorf("projected MaaS spoke %q has not caught up with its registration", name))
		} else {
			if identity := observedManagedClusterIdentity(projected.Status); identity != "" {
				targets = append(targets, policyTarget{registration: registration, identity: identity})
			}
		}
		cancelSpoke()
	}
	policyCtx, cancelPolicy := context.WithTimeout(ctx, maasPolicyReadTimeout)
	provisioning, err := readMaaSProvisioning(policyCtx, remote)
	cancelPolicy()
	if err != nil {
		return errors.Join(refreshErr, fmt.Errorf("read AI Grid ready Policy: %w", err))
	}
	for _, target := range targets {
		registration := target.registration
		name := effectiveManagedClusterName(registration)
		spokeCtx, cancelSpoke := context.WithTimeout(ctx, maasSpokeRequestTimeout)
		if err := r.updateSpokeProvisioning(spokeCtx, hub, remote, registration, target.identity, provisioning[name]); err != nil {
			refreshErr = errors.Join(refreshErr, fmt.Errorf("refresh MaaS spoke %q from ready Policy: %w", name, err))
		}
		cancelSpoke()
	}
	return refreshErr
}

func (r *MaaSWorkloadClusterReconciler) runMaaSPolicyQueue(
	watchCtx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface,
	queue workqueue.TypedRateLimitingInterface[bool],
) {
	for {
		key, shutdown := queue.Get()
		if shutdown {
			return
		}
		err := r.refreshMaaSProvisioning(watchCtx, hub, remote)
		if err != nil && watchCtx.Err() == nil {
			ctrl.Log.Error(safeMaaSErrorForLog(err), "refresh MaaS provisioning from Ready Policy", "hub", hub.Name)
			queue.AddRateLimited(key)
		} else {
			queue.Forget(key)
		}
		queue.Done(key)
	}
}

func (r *MaaSWorkloadClusterReconciler) updateSpokeProvisioning(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface,
	registration *privatev1.WorkloadCluster, expectedIdentity, provisioning string,
) error {
	active, err := r.hubStillManaged(ctx, hub)
	if err != nil || !active {
		return err
	}
	response, err := r.WorkloadClustersClient.Get(ctx,
		privatev1.WorkloadClustersGetRequest_builder{Id: registration.GetId()}.Build(),
	)
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("recheck MaaS spoke registration before Policy update: %w", err)
	}
	currentRegistration := response.GetObject()
	if currentRegistration == nil || !matchesManagedClusterSpoke(currentRegistration, hub.Name, effectiveManagedClusterName(registration)) {
		return nil
	}
	if !proto.Equal(currentRegistration.GetSpec(), registration.GetSpec()) {
		return errors.New("MaaS spoke registration changed during Policy refresh")
	}
	if currentIdentity := registeredManagedClusterIdentity(currentRegistration.GetStatus()); currentIdentity != "" && currentIdentity != expectedIdentity {
		return nil
	}
	key := clnt.ObjectKey{Namespace: r.namespace, Name: registration.GetId()}
	projected, pending, err := r.policyManagedProjection(ctx, key)
	if err != nil {
		return err
	}
	if pending {
		return errors.New("projected MaaS spoke is not available for Policy refresh")
	}
	if projected == nil {
		return nil
	}
	if !workloadClusterMatchesRegistration(projected, currentRegistration) {
		return errors.New("projected MaaS spoke has not caught up with its registration")
	}
	if observedManagedClusterIdentity(projected.Status) != expectedIdentity {
		return nil
	}
	if projected.Status.MaaSSpokeStatus != nil && projected.Status.MaaSSpokeStatus.ManagedCluster != nil &&
		projected.Status.MaaSSpokeStatus.ManagedCluster.Provisioning == provisioning {
		return nil
	}
	managedCluster, err := remote.Resource(managedClusterGVR).Get(ctx, effectiveManagedClusterName(registration), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// Apply the absence to the projection snapshot used for this Policy read.
		// An intervening core observation then conflicts instead of being erased.
		return r.updateSpokeFailureObject(ctx, currentRegistration, projected, managedClusterNotFoundReason,
			"ACM ManagedCluster was not found", false, time.Now())
	}
	if err != nil {
		return fmt.Errorf("read ManagedCluster identity before Policy update: %w", err)
	}
	identity, found := managedClusterIdentity(managedCluster)
	if !found || identity != expectedIdentity {
		return nil
	}
	return r.updateWorkloadClusterStatusObjectPreservingGeneration(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
		spoke := statusObject.GetMaasSpokeStatus()
		if spoke == nil {
			spoke = privatev1.MaasSpokeStatus_builder{}.Build()
		} else {
			spoke = proto.Clone(spoke).(*privatev1.MaasSpokeStatus)
		}
		managedCluster := spoke.GetManagedCluster()
		if managedCluster == nil {
			managedCluster = privatev1.MaasManagedClusterStatus_builder{}.Build()
		} else {
			managedCluster = proto.Clone(managedCluster).(*privatev1.MaasManagedClusterStatus)
		}
		managedCluster.SetProvisioning(provisioning)
		spoke.SetManagedCluster(managedCluster)
		statusObject.SetMaasSpokeStatus(spoke)
	})
}

func (r *MaaSWorkloadClusterReconciler) runMaaSGPUSearchQueue(
	watchCtx context.Context, hubID string, hubUID types.UID, remote dynamic.Interface, searchEndpoint string, search maasGPUSearch,
	searchQueue workqueue.TypedRateLimitingInterface[maasGPUSearchKey],
) {
	for {
		key, shutdown := searchQueue.Get()
		if shutdown {
			return
		}
		ctx, cancel := context.WithTimeout(watchCtx, maasReconciliationTimeout)
		current, ownershipErr := r.maasGPUSearchKeyCurrent(ctx, hubID, hubUID, remote, key)
		var routeErr error
		var inventory *privatev1.MaasGPUInventory
		var checkedProjection *v1alpha1.WorkloadCluster
		err := ownershipErr
		if err == nil && current {
			routeErr = validateMaaSSearchRoute(ctx, remote, searchEndpoint)
			err = routeErr
		}
		if err == nil && current {
			inventory, err = search.SearchGPUs(ctx, key.cluster)
		}
		if err == nil && !current {
			cancel()
			searchQueue.Forget(key)
			searchQueue.Done(key)
			continue
		}
		if watchCtx.Err() == nil && (current || err != nil) {
			// The Search request may consume its whole work-item budget. Give the
			// ownership recheck and status write a fresh, bounded budget.
			publishCtx, cancelPublish := context.WithTimeout(watchCtx, maasSpokeRequestTimeout)
			// Search is keyed by cluster name. Recheck ownership and identity after
			// the request before publishing or scheduling another refresh.
			var stillCurrent bool
			var checkErr error
			checkedProjection, stillCurrent, checkErr = r.maasGPUSearchProjectionCurrent(publishCtx, hubID, hubUID, remote, key)
			if checkErr != nil {
				err = errors.Join(err, fmt.Errorf("verify Search registration after query: %w", checkErr))
				current = true
			} else if !stillCurrent {
				current = false
				err = nil
			} else {
				current = true
				if err == nil {
					if inventory == nil {
						inventory = privatev1.MaasGPUInventory_builder{}.Build()
					}
					inventory.SetObservedAt(timestamppb.Now())
					err = r.publishMaaSGPUInventory(publishCtx, remote, key, inventory, checkedProjection)
				} else {
					err = errors.Join(err, r.expireMaaSGPUInventory(publishCtx, remote, key, checkedProjection, time.Now()))
				}
			}
			cancelPublish()
		}
		if err != nil && watchCtx.Err() == nil {
			fields := make([]any, 0, 8)
			fields = append(fields, "hub", hubID, "managedCluster", key.cluster)
			fields = append(fields, maaSSearchRouteConflictLogFields(routeErr)...)
			ctrl.Log.Error(safeMaaSErrorForLog(err), "ACM GPU inventory query failed", fields...)
		} else if err == nil {
			searchQueue.Forget(key)
		}
		if watchCtx.Err() == nil && current {
			delay := maasGPURefreshInterval
			if err != nil {
				delay = maaSGPURefreshDelay(checkedProjection, time.Now())
			}
			searchQueue.AddAfter(key, delay)
		}
		cancel()
		searchQueue.Done(key)
	}
}

func maaSGPURefreshDelay(projected *v1alpha1.WorkloadCluster, now time.Time) time.Duration {
	delay := maasGPURefreshInterval
	if projected == nil {
		return delay
	}
	gpus := privateWorkloadClusterStatus(projected.Status).GetMaasSpokeStatus().GetManagedCluster().GetGpus()
	if gpus == nil || gpus.GetObservedAt() == nil {
		return delay
	}
	untilExpiry := gpus.GetObservedAt().AsTime().Add(maasGPUInventoryMaxAge).Sub(now)
	if untilExpiry > 0 && untilExpiry < delay {
		return untilExpiry
	}
	return delay
}

func (r *MaaSWorkloadClusterReconciler) expireMaaSGPUInventory(
	ctx context.Context, remote dynamic.Interface, key maasGPUSearchKey, projected *v1alpha1.WorkloadCluster, now time.Time,
) error {
	if projected == nil {
		return nil
	}
	gpus := privateWorkloadClusterStatus(projected.Status).GetMaasSpokeStatus().GetManagedCluster().GetGpus()
	if gpus == nil {
		return nil
	}
	if gpus.GetObservedAt() != nil && now.Before(gpus.GetObservedAt().AsTime().Add(maasGPUInventoryMaxAge)) {
		return nil
	}
	// Reuse the Search publication checks so stale results are cleared only
	// while the registration still owns the same accepted ManagedCluster.
	return r.publishMaaSGPUInventory(ctx, remote, key, nil, projected)
}

func (r *MaaSWorkloadClusterReconciler) publishMaaSGPUInventory(
	ctx context.Context, remote dynamic.Interface, key maasGPUSearchKey, inventory *privatev1.MaasGPUInventory,
	projected *v1alpha1.WorkloadCluster,
) error {
	managedCluster, err := remote.Resource(managedClusterGVR).Get(ctx, key.cluster, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("verify ManagedCluster identity before publishing GPU inventory: %w", err)
	}
	identity, found := managedClusterIdentity(managedCluster)
	if !found || identity != key.identity ||
		!managedClusterConditionTrue(managedClusterConditions(managedCluster), "HubAcceptedManagedCluster") {
		return nil
	}
	if projected == nil || observedManagedClusterIdentity(projected.Status) != key.identity {
		return nil
	}
	if inventory != nil && projected.Status.MaaSSpokeStatus != nil &&
		projected.Status.MaaSSpokeStatus.ManagedCluster != nil &&
		projected.Status.MaaSSpokeStatus.ManagedCluster.State == managedClusterNotAcceptedState {
		return nil
	}
	return r.setMaaSGPUInventory(ctx, projected, inventory)
}

func (r *MaaSWorkloadClusterReconciler) setMaaSGPUInventory(
	ctx context.Context, projected *v1alpha1.WorkloadCluster, inventory *privatev1.MaasGPUInventory,
) error {
	return r.updateWorkloadClusterStatusObjectPreservingGeneration(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
		spoke := statusObject.GetMaasSpokeStatus()
		if spoke == nil {
			spoke = privatev1.MaasSpokeStatus_builder{}.Build()
		} else {
			spoke = proto.Clone(spoke).(*privatev1.MaasSpokeStatus)
		}
		managedCluster := spoke.GetManagedCluster()
		if managedCluster == nil {
			managedCluster = privatev1.MaasManagedClusterStatus_builder{}.Build()
		} else {
			managedCluster = proto.Clone(managedCluster).(*privatev1.MaasManagedClusterStatus)
		}
		managedCluster.SetGpus(inventory)
		spoke.SetManagedCluster(managedCluster)
		statusObject.SetMaasSpokeStatus(spoke)
	})
}

func (r *MaaSWorkloadClusterReconciler) maasGPUSearchKeyCurrent(
	ctx context.Context, hubID string, hubUID types.UID, remote dynamic.Interface, key maasGPUSearchKey,
) (bool, error) {
	_, current, err := r.maasGPUSearchProjectionCurrent(ctx, hubID, hubUID, remote, key)
	return current, err
}

func (r *MaaSWorkloadClusterReconciler) maasGPUSearchProjectionCurrent(
	ctx context.Context, hubID string, hubUID types.UID, remote dynamic.Interface, key maasGPUSearchKey,
) (*v1alpha1.WorkloadCluster, bool, error) {
	hub, err := r.liveManagedProjection(ctx, clnt.ObjectKey{Namespace: r.namespace, Name: hubID})
	if err != nil || hub == nil || hub.UID != hubUID || !hasWorkloadClusterType(hub, v1alpha1.WorkloadClusterTypeMaaSHub) {
		return nil, false, err
	}
	response, err := r.WorkloadClustersClient.Get(ctx,
		privatev1.WorkloadClustersGetRequest_builder{Id: key.registrationID}.Build(),
	)
	if status.Code(err) == codes.NotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get WorkloadCluster registration %q before GPU Search: %w", key.registrationID, err)
	}
	registration := response.GetObject()
	if !matchesManagedClusterSpoke(registration, hubID, key.cluster) {
		return nil, false, nil
	}
	projected, err := r.liveManagedProjection(ctx, clnt.ObjectKey{Namespace: r.namespace, Name: key.registrationID})
	if err != nil || projected == nil {
		return nil, false, err
	}
	if !workloadClusterMatchesRegistration(projected, registration) ||
		observedManagedClusterIdentity(projected.Status) != key.identity {
		return nil, false, nil
	}
	managedCluster, err := remote.Resource(managedClusterGVR).Get(ctx, key.cluster, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("verify ACM ManagedCluster %q before GPU Search: %w", key.cluster, err)
	}
	if !managedClusterConditionTrue(managedClusterConditions(managedCluster), "HubAcceptedManagedCluster") {
		return nil, false, nil
	}
	identity, found := managedClusterIdentity(managedCluster)
	return projected, found && identity == key.identity, nil
}

// recoverWatch returns whether a submitted Ready write could have outlived its stream.
func (r *MaaSWorkloadClusterReconciler) recoverWatch(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, recovery *maasWatchRecovery,
	outagePublished bool,
) (bool, error) {
	if !outagePublished {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, recovery.deadline)
		defer cancel()
	}
	if err := r.collectSpokeSnapshot(ctx, hub.Name, remote, recovery); err != nil {
		return false, err
	}
	attempted, err := r.writeHubObservation(ctx, hub, true, "Reachable", "MaaS Hub and ManagedCluster watch are reachable.", time.Now(), false)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return attempted && (ctx.Err() != nil || recovery.state.Load() == maasClosed), err
	}
	if !recovery.state.CompareAndSwap(maasRecovering, maasRecovered) {
		return attempted, context.Canceled
	}
	if recovery.cancelOutage != nil {
		recovery.cancelOutage()
	}
	return false, nil
}

func (r *MaaSWorkloadClusterReconciler) forgetHub(id string) {
	r.stopWatcher(id)
	delete(r.probeSweeps, id)
}

func (r *MaaSWorkloadClusterReconciler) stopWatcher(hubID string) {
	if current, ok := r.watchers[hubID]; ok {
		r.stopMaaSSearchWorker(current)
		if current.cancel != nil {
			current.cancel()
		}
		if current.queue != nil {
			current.queue.ShutDown()
		}
		if current.policyQueue != nil {
			current.policyQueue.ShutDown()
		}
		delete(r.watchers, hubID)
	}
}

func (r *MaaSWorkloadClusterReconciler) reconcileSpokeWithSearch(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface, name string,
	provisioning map[string]string, search maasGPUSearch,
	searchQueues ...workqueue.TypedRateLimitingInterface[maasGPUSearchKey],
) (bool, bool, bool, error) {
	getCtx, cancel := context.WithTimeout(ctx, maasSpokeRequestTimeout)
	mc, err := remote.Resource(managedClusterGVR).Get(getCtx, name, metav1.GetOptions{})
	cancel()
	switch {
	case ctx.Err() != nil:
		return false, false, false, ctx.Err()
	case err == nil:
		return r.reconcileManagedClusterWithProvisioning(ctx, hub, remote, mc, true, provisioning, search, searchQueues...)
	case apierrors.IsForbidden(err):
		_, reportErr := r.reportSpokeReadFailure(ctx, hub, name, time.Now(), maasSpokeUnreachableReason,
			"MaaS credentials are not authorized to read the registered ACM ManagedCluster.")
		return false, false, false, errors.Join(err, reportErr)
	case apierrors.IsNotFound(err):
		registered, reportErr := r.reportSpokeReadFailure(ctx, hub, name, time.Now(), managedClusterNotFoundReason,
			"ACM ManagedCluster was not found")
		return false, registered, false, reportErr
	default:
		_, reportErr := r.reportSpokeReadFailure(ctx, hub, name, time.Now(), managedClusterReadFailed, maasSpokeUnavailableMessage)
		return false, false, false, errors.Join(err, reportErr)
	}
}

func (r *MaaSWorkloadClusterReconciler) reportSpokeReadFailure(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, name string, observedAt time.Time, reason, message string,
) (bool, error) {
	registrations, err := r.listRegistrations(ctx, hub.Name, name)
	if err != nil {
		return false, fmt.Errorf("list WorkloadClusters for ManagedCluster %q: %w", name, err)
	}
	registered := false
	for _, registration := range registrations {
		if !matchesManagedClusterSpoke(registration, hub.Name, name) {
			continue
		}
		registered = true
		active, err := r.hubStillManaged(ctx, hub)
		if err != nil || !active {
			return registered, err
		}
		if err := r.updateSpokeFailure(ctx, registration, reason, message, reason == maasHubWatchUnavailableReason, observedAt); err != nil {
			return registered, fmt.Errorf("report ManagedCluster %q registration %q: %w", name, registration.GetId(), err)
		}
	}
	return registered, nil
}

func (r *MaaSWorkloadClusterReconciler) reconcileManagedCluster(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, allowDiscovery bool,
) error {
	_, _, _, err := r.reconcileManagedClusterWithProvisioning(ctx, hub, remote, managedCluster, allowDiscovery,
		nil, nil)
	return err
}

func (r *MaaSWorkloadClusterReconciler) reconcileManagedClusterWithProvisioning(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, allowDiscovery bool, provisioning map[string]string,
	search maasGPUSearch,
	searchQueues ...workqueue.TypedRateLimitingInterface[maasGPUSearchKey],
) (bool, bool, bool, error) {
	managedClusterName := managedCluster.GetName()
	registrations, err := r.listRegistrations(ctx, hub.Name, managedClusterName)
	if err != nil {
		return false, false, false, err
	}
	var matched *privatev1.WorkloadCluster
	for _, registration := range registrations {
		if matchesManagedClusterSpoke(registration, hub.Name, managedClusterName) {
			matched = registration
			break
		}
	}
	if matched == nil {
		if !allowDiscovery || !eligibleForDiscovery(managedCluster.GetLabels()) {
			return false, false, false, nil
		}
		accepted, _, _ := managedClusterAcceptance(managedCluster)
		_, identityFound := managedClusterIdentity(managedCluster)
		return accepted && identityFound, false, false, r.createDiscoveredSpoke(ctx, hub, managedCluster)
	}
	projected, err := r.liveManagedProjection(ctx, clnt.ObjectKey{Namespace: r.namespace, Name: matched.GetId()})
	if err != nil || projected == nil {
		return false, false, false, err
	}
	var provisioningValue *string
	if value, found := provisioning[managedClusterName]; found {
		provisioningValue = &value
	}
	needsPolicyRefresh, observationEstablished, err := r.updateRegistrationObservationWithSearch(
		ctx, hub, matched, remote, managedCluster, provisioningValue, search, searchQueues...,
	)
	return needsPolicyRefresh, true, observationEstablished, err
}

func matchesManagedClusterSpoke(registration *privatev1.WorkloadCluster, hubID, managedClusterName string) bool {
	spoke := registration.GetSpec().GetMaasSpokeConfig()
	if spoke == nil || spoke.GetMaasHub().GetId() != hubID {
		return false
	}
	name := spoke.GetManagedCluster().GetName()
	if name == "" {
		name = registration.GetMetadata().GetName()
	}
	return name == managedClusterName
}

func spokeNeedsMaaSPolicyRefresh(
	projected *v1alpha1.WorkloadCluster, currentManagedCluster *unstructured.Unstructured,
) bool {
	if projected == nil || observedManagedClusterIdentity(projected.Status) == "" {
		return true
	}
	if projected.Generation != projected.Status.ObservedGeneration {
		return true
	}
	if projected.Status.MaaSSpokeStatus == nil {
		return true
	}
	managedCluster := projected.Status.MaaSSpokeStatus.ManagedCluster
	if managedCluster == nil || managedCluster.State == "" {
		return true
	}
	if managedCluster.State == managedClusterNotAcceptedState {
		if currentManagedCluster == nil {
			return false
		}
		accepted, _, _ := managedClusterAcceptance(currentManagedCluster)
		identity, found := managedClusterIdentity(currentManagedCluster)
		return accepted && found && identity == observedManagedClusterIdentity(projected.Status)
	}
	return slices.ContainsFunc(projected.Status.Conditions, func(condition v1alpha1.WorkloadClusterCondition) bool {
		return condition.Type == availableCondition &&
			(condition.Reason == managedClusterNotFoundReason || condition.Reason == managedClusterReadFailed)
	})
}

func eligibleForDiscovery(labels map[string]string) bool {
	if labels[aiGridEnabledLabel] != labelValueTrue {
		return false
	}
	switch labels[aiGridRoleLabel] {
	case aiGridRoleInference, aiGridRoleIngress, aiGridRoleCombined:
		return true
	default:
		return false
	}
}

func (r *MaaSWorkloadClusterReconciler) createDiscoveredSpoke(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, managedCluster *unstructured.Unstructured,
) error {
	// Wait for the same ACM observation to supply both the labels and a
	// trusted identity. A later informer event retries pending clusters.
	accepted, _, _ := managedClusterAcceptance(managedCluster)
	identity, found := managedClusterIdentity(managedCluster)
	if !accepted || !found {
		return nil
	}
	name := autoSpokeName(hub.Name, managedCluster.GetName())
	spoke := privatev1.WorkloadCluster_builder{
		Status: privatev1.WorkloadClusterStatus_builder{MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{
			ManagedCluster: privatev1.MaasManagedClusterStatus_builder{Identity: identity}.Build(),
		}.Build()}.Build(),
		Metadata: privatev1.Metadata_builder{
			Name: name, Tenant: "shared",
		}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: hub.Spec.SourceHub}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: hub.Name}.Build(), AutoDiscovered: true,
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
					Name:        ptr.To(managedCluster.GetName()),
					Labels:      desiredManagedClusterLabelsFromObserved(managedCluster.GetLabels()),
					Annotations: desiredManagedClusterAnnotationsFromObserved(managedCluster.GetAnnotations()),
				}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
	active, err := r.hubStillManaged(ctx, hub)
	if err != nil || !active {
		return err
	}
	_, err = r.WorkloadClustersClient.Create(ctx,
		privatev1.WorkloadClustersCreateRequest_builder{Object: spoke}.Build())
	if err != nil {
		return fmt.Errorf("register discovered ManagedCluster %q: %w", managedCluster.GetName(), err)
	}
	return nil
}

func autoSpokeName(hubID, managedClusterName string) string {
	name := strings.ToLower(managedClusterName)
	name = strings.NewReplacer(".", "-", "_", "-", "/", "-").Replace(name)
	name = strings.Trim(name, "-")
	if len(name) > 42 {
		name = name[:42]
	}
	sum := sha256.Sum256([]byte(hubID + "/" + managedClusterName))
	return "spoke-" + name + "-" + hex.EncodeToString(sum[:5])
}

func (r *MaaSWorkloadClusterReconciler) listRegistrations(
	ctx context.Context, hubID, managedClusterName string,
) ([]*privatev1.WorkloadCluster, error) {
	var result []*privatev1.WorkloadCluster
	for after := ""; ; {
		response, err := r.listRegistrationPage(ctx, hubID, managedClusterName, after)
		if err != nil {
			return nil, err
		}
		result = append(result, response.GetItems()...)
		if len(response.GetItems()) == 0 || int32(len(response.GetItems())) >= response.GetTotal() {
			return result, nil
		}
		after = result[len(result)-1].GetId()
	}
}

func (r *MaaSWorkloadClusterReconciler) listRegistrationPage(
	ctx context.Context, hubID, managedClusterName, after string,
) (*privatev1.WorkloadClustersListResponse, error) {
	filter := fmt.Sprintf(
		`has(this.spec.maas_spoke_config) && this.spec.maas_spoke_config.maas_hub.id == %q`, hubID,
	)
	if after != "" {
		filter += fmt.Sprintf(` && this.id > %q`, after)
	}
	if managedClusterName != "" {
		filter += fmt.Sprintf(
			` && ((has(this.spec.maas_spoke_config.managed_cluster) && has(this.spec.maas_spoke_config.managed_cluster.name) && this.spec.maas_spoke_config.managed_cluster.name != "" && this.spec.maas_spoke_config.managed_cluster.name == %q) || ((!has(this.spec.maas_spoke_config.managed_cluster) || !has(this.spec.maas_spoke_config.managed_cluster.name) || this.spec.maas_spoke_config.managed_cluster.name == "") && this.metadata.name == %q))`,
			managedClusterName, managedClusterName,
		)
	}
	return r.WorkloadClustersClient.List(ctx, privatev1.WorkloadClustersListRequest_builder{
		Filter: &filter, Limit: ptr.To(int32(maasHubRegistrationsPageSize)),
	}.Build())
}

// A missing projection can still be in flight from Fulfillment. Both missing
// and unmanaged projections are skipped until the next registration event.
func managedProjection(ctx context.Context, reader clnt.Reader, key clnt.ObjectKey) (*v1alpha1.WorkloadCluster, error) {
	object := &v1alpha1.WorkloadCluster{}
	if err := reader.Get(ctx, key, object); err != nil {
		return nil, clnt.IgnoreNotFound(err)
	}
	if object.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged || object.DeletionTimestamp != nil {
		return nil, nil
	}
	return object, nil
}

func (r *MaaSWorkloadClusterReconciler) liveManagedProjection(ctx context.Context, key clnt.ObjectKey) (*v1alpha1.WorkloadCluster, error) {
	reader := r.projectionReader
	if reader == nil {
		reader = r.Client
	}
	return managedProjection(ctx, reader, key)
}

// policyManagedProjection distinguishes a projection still pending creation
// from one that is intentionally excluded from MaaS reconciliation.
func (r *MaaSWorkloadClusterReconciler) policyManagedProjection(
	ctx context.Context, key clnt.ObjectKey,
) (*v1alpha1.WorkloadCluster, bool, error) {
	reader := r.projectionReader
	if reader == nil {
		reader = r.Client
	}
	object := &v1alpha1.WorkloadCluster{}
	if err := reader.Get(ctx, key, object); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if object.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged || object.DeletionTimestamp != nil {
		return nil, false, nil
	}
	return object, false, nil
}

func (r *MaaSWorkloadClusterReconciler) verifyCurrentSpokeProjection(
	ctx context.Context, key clnt.ObjectKey, expected *v1alpha1.WorkloadCluster,
	registration *privatev1.WorkloadCluster,
) (bool, error) {
	current, err := r.liveManagedProjection(ctx, key)
	if err != nil || current == nil {
		return false, err
	}
	if current.UID != expected.UID || current.ResourceVersion != expected.ResourceVersion ||
		!workloadClusterMatchesRegistration(current, registration) {
		return false, fmt.Errorf("projected spoke %q changed during observation", key.Name)
	}
	return true, nil
}

func (r *MaaSWorkloadClusterReconciler) hubStillManaged(ctx context.Context, hub *v1alpha1.WorkloadCluster) (bool, error) {
	current, err := r.liveManagedProjection(ctx, clnt.ObjectKeyFromObject(hub))
	return current != nil && current.UID == hub.UID, err
}

func (r *MaaSWorkloadClusterReconciler) updateRegistrationObservation(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured,
) error {
	_, _, err := r.updateRegistrationObservationWithSearch(ctx, hub, registration, remote, managedCluster, nil, nil)
	return err
}

func (r *MaaSWorkloadClusterReconciler) updateRegistrationObservationWithSearch(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, provisioning *string, search maasGPUSearch,
	searchQueues ...workqueue.TypedRateLimitingInterface[maasGPUSearchKey],
) (bool, bool, error) {
	key := clnt.ObjectKey{Namespace: r.namespace, Name: registration.GetId()}
	projected, err := r.liveManagedProjection(ctx, key)
	if err != nil || projected == nil {
		return false, false, err
	}
	needsPolicyRefresh := spokeNeedsMaaSPolicyRefresh(projected, managedCluster)
	active, err := r.hubStillManaged(ctx, hub)
	if err != nil || !active {
		return needsPolicyRefresh, false, err
	}
	current, err := r.verifyCurrentSpokeProjection(ctx, key, projected, registration)
	if err != nil || !current {
		return needsPolicyRefresh, false, err
	}
	accepted, acceptanceReason, acceptanceMessage := managedClusterAcceptance(managedCluster)
	identity, proceed, err := r.prepareManagedClusterIdentity(
		ctx, hub, registration, remote, managedCluster, provisioning, key, projected, accepted,
	)
	if err != nil || !proceed {
		return needsPolicyRefresh, false, err
	}
	current, err = r.verifyCurrentSpokeProjection(ctx, key, projected, registration)
	if err != nil || !current {
		return needsPolicyRefresh, false, err
	}
	if !accepted {
		observationEstablished, err := r.recordUnacceptedManagedCluster(
			ctx, hub, registration, remote, managedCluster, projected, identity,
			provisioning, acceptanceReason, acceptanceMessage,
		)
		return needsPolicyRefresh, observationEstablished, err
	}
	observationEstablished, err := r.reconcileAcceptedManagedCluster(
		ctx, hub, registration, remote, managedCluster, provisioning, search, searchQueues, key, projected, identity,
	)
	return needsPolicyRefresh, observationEstablished, err
}

func (r *MaaSWorkloadClusterReconciler) prepareManagedClusterIdentity(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, provisioning *string, key clnt.ObjectKey, projected *v1alpha1.WorkloadCluster,
	accepted bool,
) (string, bool, error) {
	identity, identityFound := managedClusterIdentity(managedCluster)
	registeredIdentity := registeredManagedClusterIdentity(registration.GetStatus())
	if registeredIdentity == "" {
		registeredIdentity = observedManagedClusterIdentity(projected.Status)
	}
	if !identityFound {
		managed := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
		if registeredIdentity == "" && managed != nil && managed.GetName() != "" && managedCluster.GetName() == managed.GetName() &&
			!registration.GetSpec().GetMaasSpokeConfig().GetAutoDiscovered() &&
			managed.HasHubAcceptsClient() && managed.GetHubAcceptsClient() {
			// Before ACM accepts a manually named ManagedCluster, its agent may
			// not yet be able to publish id.k8s.io. The explicit name on this
			// selected Hub is the bootstrap trust source; bind the claim only
			// after ACM reports it. A previously pinned identity still blocks
			// acceptance when its claim disappears.
			active, err := r.hubStillManaged(ctx, hub)
			if err != nil || !active {
				return "", false, err
			}
			current, err := r.verifyCurrentSpokeProjection(ctx, key, projected, registration)
			if err != nil || !current {
				return "", false, err
			}
			patchCtx, cancelPatch := maasManagedClusterPatchContext(ctx)
			observedManagedCluster, _, patchErr := patchManagedClusterAcceptance(patchCtx, remote, managedCluster, registration)
			cancelPatch()
			if observedManagedCluster == nil {
				observedManagedCluster = managedCluster
			}
			var observationErr error
			statusErr := r.updateWorkloadClusterStatusObject(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
				setManagedClusterIdentityFailure(statusObject, "", "ManagedClusterIdentityUnavailable",
					"ACM ManagedCluster does not report the id.k8s.io cluster identity claim")
				observationErr = setManagedClusterObservation(statusObject, observedManagedCluster, nil, provisioning)
			})
			return "", false, errors.Join(statusErr, patchErr, observationErr)
		}
		if !accepted {
			// Until ACM accepts the cluster, its identity claim may not exist.
			// Publish the acceptance condition without binding or configuring it.
			return "", true, nil
		}
		err := r.updateWorkloadClusterStatusObject(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
			setManagedClusterIdentityFailure(statusObject, registeredIdentity, "ManagedClusterIdentityUnavailable",
				"ACM ManagedCluster does not report the id.k8s.io cluster identity claim")
		})
		return "", false, err
	}
	if registeredIdentity != "" && identity != registeredIdentity {
		err := r.updateWorkloadClusterStatusObject(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
			setManagedClusterIdentityFailure(statusObject, registeredIdentity, "ManagedClusterIdentityMismatch",
				"ACM ManagedCluster identity changed for this registered name; desired labels were not applied")
		})
		return "", false, err
	}
	if registeredIdentity == "" && registration.GetSpec().GetMaasSpokeConfig().GetAutoDiscovered() {
		// An older discovered registration may predate identity capture. Its
		// labels cannot be attributed to the cluster currently using the name.
		err := r.updateWorkloadClusterStatusObject(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
			setManagedClusterIdentityFailure(statusObject, "", "ManagedClusterIdentityUnavailable",
				"No ManagedCluster identity was recorded at discovery; desired labels were not applied")
		})
		return "", false, err
	}
	if registeredIdentity == "" && accepted {
		// Only pin the first identity after ACM accepts the ManagedCluster. A
		// rejected same-name object must not block a later accepted replacement.
		base := projected.DeepCopy()
		projected.Status.MaaSSpokeStatus = &v1alpha1.MaaSSpokeStatus{}
		setObservedManagedClusterIdentity(&projected.Status, identity)
		if _, err := r.patchWorkloadClusterStatus(ctx, base, projected); err != nil {
			return "", false, err
		}
	}
	return identity, true, nil
}

func (r *MaaSWorkloadClusterReconciler) recordUnacceptedManagedCluster(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, projected *v1alpha1.WorkloadCluster, identity string, provisioning *string, reason, message string,
) (bool, error) {
	pinnedIdentity := registeredManagedClusterIdentity(registration.GetStatus())
	if pinnedIdentity == "" {
		pinnedIdentity = observedManagedClusterIdentity(projected.Status)
	}
	active, err := r.hubStillManaged(ctx, hub)
	if err != nil || !active {
		return false, err
	}
	current, err := r.verifyCurrentSpokeProjection(ctx, clnt.ObjectKeyFromObject(projected), projected, registration)
	if err != nil || !current {
		return false, err
	}
	observedManagedCluster := managedCluster
	var patchErr error
	if identity != "" {
		patchCtx, cancelPatch := maasManagedClusterPatchContext(ctx)
		observedManagedCluster, _, patchErr = patchManagedClusterAcceptance(patchCtx, remote, managedCluster, registration)
		cancelPatch()
	}
	labelsObserved := observedManagedCluster != nil
	if observedManagedCluster == nil {
		observedManagedCluster = managedCluster
	}
	desired := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
	identityVerified := identity != "" && (pinnedIdentity == "" || identity == pinnedIdentity)
	labelsApplied := labelsObserved && desired != nil &&
		len(managedClusterLabelsPatch(observedManagedCluster.GetLabels(), desired.GetLabels())) == 0
	annotationsApplied := desired != nil && len(managedClusterAnnotationsPatch(
		observedManagedCluster.GetAnnotations(), desired.GetAnnotations(),
	)) == 0
	acceptanceApplied := desired != nil
	if desired != nil && desired.HasHubAcceptsClient() {
		observedAcceptance, found, readErr := unstructured.NestedBool(observedManagedCluster.Object, "spec", "hubAcceptsClient")
		acceptanceApplied = readErr == nil && found && observedAcceptance == desired.GetHubAcceptsClient()
	}
	configurationApplied := identityVerified && patchErr == nil && labelsApplied && annotationsApplied && acceptanceApplied
	var observationErr error
	statusErr := r.updateWorkloadClusterStatusObject(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
		setUnacceptedManagedClusterConditions(statusObject, identityVerified, labelsApplied, labelsObserved,
			patchErr, configurationApplied, desired != nil, reason, message)
		if pinnedIdentity == "" || identity == pinnedIdentity {
			observationErr = setManagedClusterObservation(statusObject, observedManagedCluster, nil, provisioning)
		}
		setRegisteredManagedClusterIdentity(statusObject, pinnedIdentity)
	})
	return pinnedIdentity != "" && identity == pinnedIdentity && statusErr == nil,
		errors.Join(statusErr, patchErr, observationErr)
}

func setUnacceptedManagedClusterConditions(
	statusObject *privatev1.WorkloadClusterStatus, identityVerified, labelsApplied, labelsObserved bool,
	patchErr error, configurationApplied, hasDesiredConfig bool, reason, message string,
) {
	setFailureConditions(statusObject, reason, message, false,
		"Capability checks are not implemented.", time.Now())
	if identityVerified && labelsApplied {
		setCondition(statusObject, labelsReconciledCondition, workloadClusterStatusTrue, "LabelsApplied",
			"Desired labels are already applied to the ACM ManagedCluster.")
	} else if patchErr != nil && !labelsObserved {
		setCondition(statusObject, labelsReconciledCondition, string(metav1.ConditionUnknown),
			"ManagedClusterConfigurationFailed", "Could not confirm desired labels because the acceptance patch returned no ManagedCluster.")
	} else if !hasDesiredConfig {
		setCondition(statusObject, labelsReconciledCondition, string(metav1.ConditionUnknown),
			"ManagedClusterConfigurationUnmanaged", "No desired ManagedCluster configuration is set.")
		setCondition(statusObject, managedClusterReconciledCondition, string(metav1.ConditionUnknown),
			"ManagedClusterConfigurationUnmanaged", "No desired ManagedCluster configuration is set.")
	} else {
		setCondition(statusObject, labelsReconciledCondition, workloadClusterStatusFalse, reason,
			"Desired labels were not applied because the ACM Hub has not accepted this ManagedCluster.")
	}
	if configurationApplied {
		setCondition(statusObject, managedClusterReconciledCondition, workloadClusterStatusTrue, "ConfigurationApplied",
			"Desired ManagedCluster labels, annotations, and hub acceptance are applied.")
	} else if !hasDesiredConfig {
		setCondition(statusObject, managedClusterReconciledCondition, string(metav1.ConditionUnknown),
			"ManagedClusterConfigurationUnmanaged", "No desired ManagedCluster configuration is set.")
	} else {
		setCondition(statusObject, managedClusterReconciledCondition, workloadClusterStatusFalse, reason, message)
	}
}

func (r *MaaSWorkloadClusterReconciler) reconcileAcceptedManagedCluster(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, provisioning *string, search maasGPUSearch,
	searchQueues []workqueue.TypedRateLimitingInterface[maasGPUSearchKey], key clnt.ObjectKey,
	projected *v1alpha1.WorkloadCluster, identity string,
) (bool, error) {
	active, err := r.hubStillManaged(ctx, hub)
	if err != nil || !active {
		return false, err
	}
	current, err := r.verifyCurrentSpokeProjection(ctx, key, projected, registration)
	if err != nil || !current {
		return false, err
	}
	enqueueSearch := func() {
		if search != nil && len(searchQueues) > 0 && searchQueues[0] != nil {
			searchQueues[0].AddAfter(maasGPUSearchKey{
				registrationID: registration.GetId(), cluster: managedCluster.GetName(), identity: identity,
			}, maasGPURefreshInterval)
		}
	}
	// Even after slow reads, leave time to record a failed remote patch.
	patchCtx, cancelPatch := maasManagedClusterPatchContext(ctx)
	observedManagedCluster, err := patchManagedCluster(patchCtx, remote, managedCluster, registration)
	cancelPatch()
	var gpus *privatev1.MaasGPUInventory
	if search != nil {
		gpus = privateWorkloadClusterStatus(projected.Status).GetMaasSpokeStatus().GetManagedCluster().GetGpus()
	}
	if err != nil {
		reason, message := managedClusterLabelsFailure(err)
		labelsObserved := observedManagedCluster != nil
		desiredLabels := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels()
		labelsPatchRequired := len(managedClusterLabelsPatch(managedCluster.GetLabels(), desiredLabels)) > 0
		if observedManagedCluster == nil {
			observedManagedCluster = managedCluster
		}
		labelsApplied := false
		if labelsObserved {
			labelsApplied = len(managedClusterLabelsPatch(observedManagedCluster.GetLabels(), desiredLabels)) == 0
		}
		labelsStatus := workloadClusterStatusFalse
		if !labelsObserved && (!labelsPatchRequired || apierrors.IsConflict(err)) {
			labelsStatus = string(metav1.ConditionUnknown)
		}
		reconciledReason, reconciledMessage := reason, message
		labelsReason, labelsMessage := reason, message
		if !labelsPatchRequired {
			reconciledReason = "ManagedClusterConfigurationFailed"
			reconciledMessage = "Could not apply the desired ManagedCluster configuration."
			labelsReason = reconciledReason
			labelsMessage = "Could not confirm the observed labels because another ManagedCluster setting failed to reconcile."
		}
		if labelsApplied {
			reconciledReason = "ManagedClusterConfigurationFailed"
			reconciledMessage = "Could not apply the desired ManagedCluster configuration."
		}
		var observationErr error
		statusErr := r.updateWorkloadClusterStatusObject(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
			setRegisteredManagedClusterIdentity(statusObject, identity)
			setObservationConditions(statusObject, observedManagedCluster)
			if labelsApplied {
				setCondition(statusObject, labelsReconciledCondition, workloadClusterStatusTrue, "LabelsApplied",
					"Desired labels are already applied; another ManagedCluster setting failed to reconcile.")
			} else {
				setCondition(statusObject, labelsReconciledCondition, labelsStatus, labelsReason, labelsMessage)
			}
			setCondition(statusObject, managedClusterReconciledCondition, workloadClusterStatusFalse, reconciledReason, reconciledMessage)
			observationErr = setManagedClusterObservation(statusObject, observedManagedCluster, gpus, provisioning)
		})
		if statusErr == nil {
			enqueueSearch()
		}
		return statusErr == nil, errors.Join(statusErr, err, observationErr)
	}
	var observationErr error
	statusErr := r.updateWorkloadClusterStatusObject(ctx, projected, func(statusObject *privatev1.WorkloadClusterStatus) {
		setRegisteredManagedClusterIdentity(statusObject, identity)
		setObservationConditions(statusObject, managedCluster)
		if registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster() == nil {
			setCondition(statusObject, labelsReconciledCondition, string(metav1.ConditionUnknown),
				"ManagedClusterConfigurationUnmanaged", "No desired ManagedCluster configuration is set.")
			setCondition(statusObject, managedClusterReconciledCondition, string(metav1.ConditionUnknown),
				"ManagedClusterConfigurationUnmanaged", "No desired ManagedCluster configuration is set.")
		} else {
			setCondition(statusObject, labelsReconciledCondition, workloadClusterStatusTrue, "LabelsApplied",
				"Desired labels are applied to the ACM ManagedCluster.")
			setCondition(statusObject, managedClusterReconciledCondition, workloadClusterStatusTrue, "ConfigurationApplied",
				"Desired ManagedCluster labels, annotations, and hub acceptance are applied.")
		}
		observationErr = setManagedClusterObservation(statusObject, observedManagedCluster, gpus, provisioning)
	})
	if statusErr == nil {
		enqueueSearch()
	}
	return statusErr == nil, errors.Join(statusErr, observationErr)
}

func maasManagedClusterPatchContext(ctx context.Context) (context.Context, context.CancelFunc) {
	patchBudget := maasSpokeRequestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		patchBudget = min(patchBudget, time.Until(deadline)/2)
	}
	return context.WithTimeout(ctx, patchBudget)
}

func managedClusterLabelsFailure(err error) (string, string) {
	if apierrors.IsForbidden(err) {
		return "LabelPatchForbidden", "MaaS credentials are not authorized to patch ManagedCluster labels."
	}
	return "LabelReconciliationFailed", "Could not apply desired labels to the ACM ManagedCluster."
}

func managedClusterIdentity(managedCluster *unstructured.Unstructured) (string, bool) {
	claims, found, err := unstructured.NestedSlice(managedCluster.Object, "status", "clusterClaims")
	if err != nil || !found {
		return "", false
	}
	for _, claim := range claims {
		fields, ok := claim.(map[string]any)
		if !ok || fields["name"] != managedClusterIdentityClaim {
			continue
		}
		identity, ok := fields["value"].(string)
		if ok && identity != "" {
			return identity, true
		}
	}
	return "", false
}

func managedClusterAcceptance(managedCluster *unstructured.Unstructured) (bool, string, string) {
	conditions, found, err := unstructured.NestedSlice(managedCluster.Object, "status", "conditions")
	if err != nil || !found {
		return false, "ManagedClusterAcceptanceMissing", "ACM Hub acceptance condition is not present."
	}
	for _, item := range conditions {
		condition, ok := item.(map[string]any)
		if !ok || condition["type"] != "HubAcceptedManagedCluster" {
			continue
		}
		message, _ := condition["message"].(string)
		if message == "" {
			message = "ACM Hub has not accepted the ManagedCluster."
		}
		if condition["status"] == workloadClusterStatusTrue {
			return true, "HubAccepted", message
		}
		reason, _ := condition["reason"].(string)
		if reason == "" {
			reason = "ManagedClusterNotAccepted"
		}
		return false, reason, message
	}
	return false, "ManagedClusterAcceptanceMissing", "ACM Hub acceptance condition is not present."
}

func setManagedClusterIdentityFailure(
	statusObject *privatev1.WorkloadClusterStatus, identity, reason, message string,
) {
	statusObject.SetMaasSpokeStatus(privatev1.MaasSpokeStatus_builder{ManagedCluster: privatev1.MaasManagedClusterStatus_builder{
		Identity: identity,
	}.Build()}.Build())
	setFailureConditions(statusObject, reason, message, false, "Capability checks are not implemented.", time.Now())
	setCondition(statusObject, labelsReconciledCondition, workloadClusterStatusFalse, reason,
		"Desired labels were not applied because the ManagedCluster identity could not be verified.")
	setCondition(statusObject, managedClusterReconciledCondition, workloadClusterStatusFalse, reason, message)
}

func (r *MaaSWorkloadClusterReconciler) updateSpokeFailure(
	ctx context.Context, registration *privatev1.WorkloadCluster, reason, message string, hubUnreachable bool, observedAt time.Time,
) error {
	id := registration.GetId()
	object := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: id, Namespace: r.namespace}, object); err != nil {
		return fmt.Errorf("get projected WorkloadCluster %q for failure status update: %w", id, err)
	}
	return r.updateSpokeFailureObject(ctx, registration, object, reason, message, hubUnreachable, observedAt)
}

func (r *MaaSWorkloadClusterReconciler) updateSpokeFailureObject(
	ctx context.Context, registration *privatev1.WorkloadCluster, object *v1alpha1.WorkloadCluster,
	reason, message string, hubUnreachable bool, observedAt time.Time,
) error {
	if object.Annotations[osacManagementStateAnnotation] == ManagementStateUnmanaged {
		return nil
	}
	if !workloadClusterMatchesRegistration(object, registration) {
		return nil
	}
	// Outage sweeps can retry completed spokes. A Get that confirms absence
	// is a fresh observation even when the conditions have not transitioned.
	if hubUnreachable {
		sameOutage := hasSpokeOutageConditions(privateWorkloadClusterStatus(object.Status), reason, observedAt)
		if hasNewerAvailability(object.Status, observedAt) && !sameOutage {
			return nil
		}
		if object.Status.ObservedGeneration != object.Generation {
			observedAt = time.Now()
		} else if sameOutage {
			return nil
		}
	}
	return r.updateWorkloadClusterStatusObject(ctx, object, func(statusObject *privatev1.WorkloadClusterStatus) {
		if reason == managedClusterNotFoundReason {
			identity := statusObject.GetMaasSpokeStatus().GetManagedCluster().GetIdentity()
			statusObject.SetMaasSpokeStatus(privatev1.MaasSpokeStatus_builder{
				ManagedCluster: privatev1.MaasManagedClusterStatus_builder{Identity: identity}.Build(),
			}.Build())
		}
		readFailed := reason == managedClusterReadFailed || reason == maasSpokeUnreachableReason
		setFailureConditions(statusObject, reason, message, hubUnreachable || readFailed, "Capability checks are not implemented.", observedAt)
		if readFailed {
			setConditionAt(statusObject, labelsReconciledCondition, string(metav1.ConditionUnknown), reason, message, observedAt)
		} else if reason == managedClusterNotFoundReason {
			setConditionAt(statusObject, labelsReconciledCondition, workloadClusterStatusFalse, reason,
				"The ACM ManagedCluster was not found, so its desired labels could not be applied.", observedAt)
		} else if hubUnreachable {
			setConditionAt(statusObject, labelsReconciledCondition, string(metav1.ConditionUnknown), reason,
				"Cannot verify desired labels while the MaaS Hub is unreachable.", observedAt)
		}
		if reason == managedClusterNotFoundReason {
			setConditionAt(statusObject, managedClusterReconciledCondition, workloadClusterStatusFalse, reason, message, observedAt)
		} else if readFailed || hubUnreachable {
			setConditionAt(statusObject, managedClusterReconciledCondition, string(metav1.ConditionUnknown), reason, message, observedAt)
		}
	})
}

func patchManagedCluster(
	ctx context.Context, remote dynamic.Interface, managedCluster *unstructured.Unstructured,
	registration *privatev1.WorkloadCluster,
) (*unstructured.Unstructured, error) {
	spoke := registration.GetSpec().GetMaasSpokeConfig()
	managed := spoke.GetManagedCluster()
	if managed == nil {
		return managedCluster, nil
	}
	desired := maps.Clone(managed.GetLabels())
	if desired == nil {
		desired = make(map[string]string)
	}
	metadataPatch := map[string]any{}
	labelPatch := managedClusterLabelsPatch(managedCluster.GetLabels(), desired)
	if len(labelPatch) > 0 {
		metadataPatch["labels"] = labelPatch
	}
	annotations := maps.Clone(managed.GetAnnotations())
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotationPatch := managedClusterAnnotationsPatch(managedCluster.GetAnnotations(), annotations)
	if len(annotationPatch) > 0 {
		metadataPatch["annotations"] = annotationPatch
	}
	patchObject := map[string]any{}
	if managed != nil && managed.HasHubAcceptsClient() {
		observed, found, err := unstructured.NestedBool(managedCluster.Object, "spec", "hubAcceptsClient")
		if err != nil {
			return nil, fmt.Errorf("read ManagedCluster hub acceptance: %w", err)
		}
		if !found || observed != managed.GetHubAcceptsClient() {
			patchObject["spec"] = map[string]any{"hubAcceptsClient": managed.GetHubAcceptsClient()}
		}
	}
	if len(metadataPatch) > 0 {
		patchObject[metadataField] = metadataPatch
	}
	if len(patchObject) == 0 {
		return managedCluster, nil
	}
	if resourceVersion := managedCluster.GetResourceVersion(); resourceVersion != "" {
		metadataPatch["resourceVersion"] = resourceVersion
		patchObject[metadataField] = metadataPatch
	}
	body, err := json.Marshal(patchObject)
	if err != nil {
		return nil, fmt.Errorf("marshal desired ManagedCluster configuration patch: %w", err)
	}
	updated, err := remote.Resource(managedClusterGVR).Patch(ctx, managedCluster.GetName(), types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return nil, fmt.Errorf("apply desired configuration to existing ManagedCluster %q: %w", managedCluster.GetName(), err)
	}
	if updated == nil {
		return nil, fmt.Errorf("ManagedCluster %q patch returned no object", managedCluster.GetName())
	}
	if len(managedClusterLabelsPatch(updated.GetLabels(), desired)) != 0 ||
		len(managedClusterAnnotationsPatch(updated.GetAnnotations(), annotations)) != 0 {
		return updated, fmt.Errorf("ManagedCluster %q did not retain the desired labels or annotations after patch", managedCluster.GetName())
	}
	if managed != nil && managed.HasHubAcceptsClient() {
		observed, found, err := unstructured.NestedBool(updated.Object, "spec", "hubAcceptsClient")
		if err != nil || !found || observed != managed.GetHubAcceptsClient() {
			return updated, fmt.Errorf("ManagedCluster %q did not retain the desired hub acceptance setting", managedCluster.GetName())
		}
	}
	return updated, nil
}

func patchManagedClusterAcceptance(
	ctx context.Context, remote dynamic.Interface, managedCluster *unstructured.Unstructured,
	registration *privatev1.WorkloadCluster,
) (*unstructured.Unstructured, bool, error) {
	managed := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
	if managed == nil || !managed.HasHubAcceptsClient() {
		return managedCluster, false, nil
	}
	desired := managed.GetHubAcceptsClient()
	observed, found, err := unstructured.NestedBool(managedCluster.Object, "spec", "hubAcceptsClient")
	if err != nil {
		return nil, false, fmt.Errorf("read ManagedCluster hub acceptance: %w", err)
	}
	if found && observed == desired {
		return managedCluster, false, nil
	}
	patchObject := map[string]any{"spec": map[string]any{"hubAcceptsClient": desired}}
	resourceVersion := managedCluster.GetResourceVersion()
	if resourceVersion != "" {
		patchObject[metadataField] = map[string]any{"resourceVersion": resourceVersion}
	}
	body, err := json.Marshal(patchObject)
	if err != nil {
		return nil, false, fmt.Errorf("marshal ManagedCluster acceptance patch: %w", err)
	}
	updated, err := remote.Resource(managedClusterGVR).Patch(ctx, managedCluster.GetName(), types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return nil, false, fmt.Errorf("patch ManagedCluster hub acceptance: %w", err)
	}
	if updated == nil {
		return nil, false, fmt.Errorf("ManagedCluster %q acceptance patch returned no object", managedCluster.GetName())
	}
	actual, found, err := unstructured.NestedBool(updated.Object, "spec", "hubAcceptsClient")
	if err != nil || !found || actual != desired {
		return updated, false, fmt.Errorf("ManagedCluster %q did not retain the desired hub acceptance setting", managedCluster.GetName())
	}
	return updated, true, nil
}

func optionalBoolEqual(current *bool, desiredSet, desired bool) bool {
	return (current != nil) == desiredSet && (current == nil || *current == desired)
}

func managedClusterLabelsPatch(current, desired map[string]string) map[string]any {
	patch := make(map[string]any)
	for key := range current {
		if isMaaSManagedLabel(key) {
			if _, exists := desired[key]; !exists {
				patch[key] = nil
			}
		}
	}
	for key, value := range desired {
		currentValue, exists := current[key]
		if !exists || currentValue != value {
			patch[key] = value
		}
	}
	return patch
}

func managedClusterAnnotationsPatch(current, desired map[string]string) map[string]any {
	patch := make(map[string]any)
	// An empty map means the registration does not manage annotations. This
	// preserves annotations written directly to ACM by older registrations.
	if len(desired) == 0 {
		return patch
	}
	for key := range current {
		if strings.HasPrefix(key, "ai-grid/") {
			if _, exists := desired[key]; !exists {
				patch[key] = nil
			}
		}
	}
	for key, value := range desired {
		if currentValue, exists := current[key]; !exists || currentValue != value {
			patch[key] = value
		}
	}
	return patch
}

func isMaaSManagedLabel(key string) bool {
	return strings.HasPrefix(key, "ai-grid/") || key == "location"
}

func desiredManagedClusterLabelsFromObserved(observed map[string]string) map[string]string {
	desired := make(map[string]string)
	for key, value := range observed {
		if isMaaSManagedLabel(key) {
			desired[key] = value
		}
	}
	return desired
}

func desiredManagedClusterAnnotationsFromObserved(observed map[string]string) map[string]string {
	if _, _, _, problem := managedClusterAnnotationCoordinates(observed); problem != "" {
		return nil
	}
	desired := make(map[string]string)
	for key, value := range observed {
		if strings.HasPrefix(key, "ai-grid/") {
			desired[key] = value
		}
	}
	return desired
}

func (r *MaaSWorkloadClusterReconciler) updateWorkloadClusterStatusObject(
	ctx context.Context, object *v1alpha1.WorkloadCluster, update func(*privatev1.WorkloadClusterStatus),
) error {
	return r.updateWorkloadClusterStatusObjectWithGeneration(ctx, object, update, object.Generation)
}

func (r *MaaSWorkloadClusterReconciler) updateWorkloadClusterStatusObjectPreservingGeneration(
	ctx context.Context, object *v1alpha1.WorkloadCluster, update func(*privatev1.WorkloadClusterStatus),
) error {
	return r.updateWorkloadClusterStatusObjectWithGeneration(ctx, object, update, object.Status.ObservedGeneration)
}

func (r *MaaSWorkloadClusterReconciler) updateWorkloadClusterStatusObjectWithGeneration(
	ctx context.Context, object *v1alpha1.WorkloadCluster, update func(*privatev1.WorkloadClusterStatus), observedGeneration int64,
) error {
	base := object.DeepCopy()
	statusObject := privateWorkloadClusterStatus(object.Status)
	update(statusObject)
	object.Status = kubernetesWorkloadClusterStatus(statusObject)
	object.Status.ObservedGeneration = observedGeneration
	_, err := r.patchWorkloadClusterStatus(ctx, base, object)
	return err
}

func (r *MaaSWorkloadClusterReconciler) patchWorkloadClusterStatus(ctx context.Context, base, object *v1alpha1.WorkloadCluster) (bool, error) {
	if reflect.DeepEqual(base.Status, object.Status) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := r.Client.Status().Patch(ctx, object, clnt.MergeFromWithOptions(base, clnt.MergeFromWithOptimisticLock{})); err != nil {
		return true, fmt.Errorf("update projected WorkloadCluster %q status: %w", object.Name, err)
	}
	return true, nil
}

func privateWorkloadClusterStatus(statusObject v1alpha1.WorkloadClusterStatus) *privatev1.WorkloadClusterStatus {
	result := privatev1.WorkloadClusterStatus_builder{}.Build()
	if statusObject.MaaSSpokeStatus != nil {
		result.SetMaasSpokeStatus(privateMaaSSpokeStatus(statusObject.MaaSSpokeStatus))
	}
	if identity := legacyManagedClusterIdentity(statusObject); identity != "" && result.GetMaasSpokeStatus().GetManagedCluster().GetIdentity() == "" {
		setRegisteredManagedClusterIdentity(result, identity)
	}
	for _, condition := range statusObject.Conditions {
		converted := privatev1.WorkloadClusterCondition_builder{
			Type: condition.Type, Status: string(condition.Status), Reason: condition.Reason, Message: condition.Message,
		}.Build()
		if !condition.LastTransitionTime.IsZero() {
			converted.SetLastTransitionTime(timestamppb.New(condition.LastTransitionTime.Time))
		}
		if condition.LastObservedTime != nil {
			converted.SetLastObservedTime(timestamppb.New(condition.LastObservedTime.Time))
		}
		result.Conditions = append(result.Conditions, converted)
	}
	return result
}

func kubernetesWorkloadClusterStatus(statusObject *privatev1.WorkloadClusterStatus) v1alpha1.WorkloadClusterStatus {
	result := v1alpha1.WorkloadClusterStatus{}
	if statusObject.GetMaasSpokeStatus() != nil {
		result.MaaSSpokeStatus = kubernetesMaaSSpokeStatus(statusObject.GetMaasSpokeStatus())
	}
	for _, condition := range statusObject.GetConditions() {
		converted := v1alpha1.WorkloadClusterCondition{
			Type: condition.GetType(), Status: metav1.ConditionStatus(condition.GetStatus()),
			Reason: condition.GetReason(), Message: condition.GetMessage(),
		}
		if condition.GetLastTransitionTime() != nil {
			converted.LastTransitionTime = metav1.NewTime(condition.GetLastTransitionTime().AsTime())
		}
		if condition.GetLastObservedTime() != nil {
			converted.LastObservedTime = &v1alpha1.WorkloadClusterObservationTime{Time: condition.GetLastObservedTime().AsTime()}
		}
		result.Conditions = append(result.Conditions, converted)
	}
	return result
}

func hasNewerAvailability(status v1alpha1.WorkloadClusterStatus, observedAt time.Time) bool {
	return slices.ContainsFunc(status.Conditions, func(condition v1alpha1.WorkloadClusterCondition) bool {
		return condition.Type == availableCondition && condition.LastObservedTime != nil && condition.LastObservedTime.After(observedAt)
	})
}

func hasOutageConditions(statusObject *privatev1.WorkloadClusterStatus, reason string) bool {
	availableFound, unreachableFound := false, false
	for _, condition := range statusObject.GetConditions() {
		switch condition.GetType() {
		case availableCondition:
			availableFound = true
			if condition.GetStatus() != workloadClusterStatusFalse || condition.GetReason() != reason {
				return false
			}
		case "Unreachable":
			unreachableFound = true
			if condition.GetStatus() != workloadClusterStatusTrue || condition.GetReason() != reason {
				return false
			}
		}
	}
	return availableFound && unreachableFound
}

func hasSpokeOutageConditions(statusObject *privatev1.WorkloadClusterStatus, reason string, observedAt time.Time) bool {
	if !hasOutageConditions(statusObject, reason) {
		return false
	}
	for _, condition := range statusObject.GetConditions() {
		if condition.GetType() == labelsReconciledCondition {
			return condition.GetStatus() == string(metav1.ConditionUnknown) && condition.GetReason() == reason &&
				condition.GetLastObservedTime() != nil && !condition.GetLastObservedTime().AsTime().Before(observedAt)
		}
	}
	return false
}

func (r *MaaSWorkloadClusterReconciler) reportHubObservation(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, reachable bool, reason, message string, observedAt time.Time, forceOutage bool,
) error {
	_, err := r.writeHubObservation(ctx, hub, reachable, reason, message, observedAt, forceOutage)
	return err
}

func (r *MaaSWorkloadClusterReconciler) writeHubObservation(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, reachable bool, reason, message string, observedAt time.Time, forceOutage bool,
) (bool, error) {
	object, err := r.liveManagedProjection(ctx, clnt.ObjectKeyFromObject(hub))
	if err != nil {
		return false, fmt.Errorf("read projected MaaS Hub: %w", err)
	}
	if object == nil || object.UID != hub.UID {
		return false, errInactiveMaaSHub
	}
	// An older outage retry may still need its spoke sweep, but it cannot
	// supersede a newer Hub observation. A recovery that may have submitted a
	// late Ready patch explicitly queues one corrective outage.
	if !reachable && !forceOutage && hasNewerAvailability(object.Status, observedAt) {
		return false, nil
	}
	base := object.DeepCopy()
	statusObject := privateWorkloadClusterStatus(object.Status)
	if reachable {
		setConditionAt(statusObject, availableCondition, workloadClusterStatusTrue, "Reachable", message, observedAt)
		setConditionAt(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.", observedAt)
		setConditionAt(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", "Capability checks are not implemented.", observedAt)
	} else {
		setFailureConditions(statusObject, reason, message, true, "MaaS capabilities could not be checked.", observedAt)
	}
	observedGeneration := object.Status.ObservedGeneration
	object.Status = kubernetesWorkloadClusterStatus(statusObject)
	object.Status.ObservedGeneration = observedGeneration
	attempted, err := r.patchWorkloadClusterStatus(ctx, base, object)
	if err != nil {
		return attempted, fmt.Errorf("report MaaS Hub observation: %w", err)
	}
	return attempted, nil
}

// Registration pages are ordered by ID. Keep the last processed ID across
// timeouts so already-marked spokes cannot exhaust the next attempt's budget.
type maasOutageSweep struct {
	after        string
	firstFailure error
	observedAt   time.Time
	complete     bool
}

func (r *MaaSWorkloadClusterReconciler) markSpokesUnreachable(ctx context.Context, hub *v1alpha1.WorkloadCluster, reason, message string) error {
	hubID := hub.Name
	sweep := r.probeSweeps[hubID]
	err := r.sweepUnreachableSpokes(ctx, &sweep, hub, reason, message)
	if err == nil {
		delete(r.probeSweeps, hubID)
	} else {
		if r.probeSweeps == nil {
			r.probeSweeps = make(map[string]maasOutageSweep)
		}
		r.probeSweeps[hubID] = sweep
	}
	return err
}

func (r *MaaSWorkloadClusterReconciler) sweepUnreachableSpokes(
	ctx context.Context, sweep *maasOutageSweep, hub *v1alpha1.WorkloadCluster, reason, message string,
) error {
	hubID := hub.Name
	if sweep.observedAt.IsZero() {
		sweep.observedAt = time.Now()
	}
	for {
		active, err := r.hubStillManaged(ctx, hub)
		if err != nil || !active {
			return err
		}
		response, err := r.listRegistrationPage(ctx, hubID, "", sweep.after)
		if err != nil {
			return fmt.Errorf("list spokes for MaaS Hub %q outage: %w", hubID, err)
		}
		for _, registration := range response.GetItems() {
			if err := ctx.Err(); err != nil {
				return err
			}
			id := registration.GetId()
			if registration.GetSpec().GetMaasSpokeConfig().GetMaasHub().GetId() == hubID {
				spokeCtx, cancel := context.WithTimeout(ctx, maasSpokeRequestTimeout)
				err := r.updateSpokeFailure(spokeCtx, registration, reason, message, true, sweep.observedAt)
				cancel()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				// Finish the other spokes even if one write fails. Returning its
				// error at the end starts a new pass and retries the failed write.
				if err != nil && !apierrors.IsNotFound(err) && sweep.firstFailure == nil {
					sweep.firstFailure = fmt.Errorf("mark spoke %q unreachable: %w", id, err)
				}
			}
			sweep.after = id
		}
		if len(response.GetItems()) == 0 || int32(len(response.GetItems())) >= response.GetTotal() {
			err := sweep.firstFailure
			*sweep = maasOutageSweep{observedAt: sweep.observedAt, complete: err == nil}
			return err
		}
	}
}

func setObservationConditions(statusObject *privatev1.WorkloadClusterStatus, managedCluster *unstructured.Unstructured) {
	available, reason, message := managedClusterAvailability(managedCluster)
	setCondition(statusObject, availableCondition, available, reason, message)
	setCondition(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.")
	setCondition(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", "Capability checks are not implemented.")
}

func setFailureConditions(
	statusObject *privatev1.WorkloadClusterStatus, reason, message string, unreachable bool, capabilityMessage string, observedAt time.Time,
) {
	available := workloadClusterStatusFalse
	if reason == managedClusterReadFailed {
		available = string(metav1.ConditionUnknown)
	}
	setConditionAt(statusObject, availableCondition, available, reason, message, observedAt)
	if unreachable {
		setConditionAt(statusObject, "Unreachable", workloadClusterStatusTrue, reason, message, observedAt)
	} else {
		setConditionAt(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.", observedAt)
	}
	setConditionAt(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", capabilityMessage, observedAt)
}

func setCondition(statusObject *privatev1.WorkloadClusterStatus, conditionType, conditionStatus, reason, message string) {
	setConditionAt(statusObject, conditionType, conditionStatus, reason, message, time.Now())
}

func setConditionAt(statusObject *privatev1.WorkloadClusterStatus, conditionType, conditionStatus, reason, message string, observedAt time.Time) {
	var existing *privatev1.WorkloadClusterCondition
	for _, condition := range statusObject.GetConditions() {
		if condition.GetType() == conditionType {
			existing = condition
			break
		}
	}
	transition := observedAt
	if existing != nil && existing.GetStatus() == conditionStatus && existing.GetReason() == reason {
		if existing.GetLastTransitionTime() != nil {
			transition = existing.GetLastTransitionTime().AsTime()
		}
	}
	updated := privatev1.WorkloadClusterCondition_builder{
		Type: conditionType, Status: conditionStatus, Reason: reason, Message: message,
		LastTransitionTime: timestamppb.New(transition), LastObservedTime: timestamppb.New(observedAt),
	}.Build()
	conditions := make([]*privatev1.WorkloadClusterCondition, 0, len(statusObject.GetConditions())+1)
	replaced := false
	for _, condition := range statusObject.GetConditions() {
		if condition.GetType() == conditionType {
			conditions = append(conditions, updated)
			replaced = true
		} else {
			conditions = append(conditions, condition)
		}
	}
	if !replaced {
		conditions = append(conditions, updated)
	}
	statusObject.SetConditions(conditions)
}

func managedClusterAvailability(object *unstructured.Unstructured) (string, string, string) {
	conditions, found, err := unstructured.NestedSlice(object.Object, "status", "conditions")
	if err != nil {
		return string(metav1.ConditionUnknown), "ManagedClusterConditionsMalformed", "ACM ManagedCluster conditions are malformed."
	}
	if !found {
		return string(metav1.ConditionUnknown), "ManagedClusterConditionMissing", "ManagedCluster availability condition is not present."
	}
	for _, item := range conditions {
		condition, ok := item.(map[string]any)
		if !ok {
			continue
		}
		conditionType, _ := condition["type"].(string)
		if conditionType != "ManagedClusterConditionAvailable" && conditionType != "Available" {
			continue
		}
		conditionStatus, _ := condition["status"].(string)
		reason, _ := condition["reason"].(string)
		message, _ := condition["message"].(string)
		switch conditionStatus {
		case workloadClusterStatusTrue:
			return workloadClusterStatusTrue, "ManagedClusterAvailable", message
		case workloadClusterStatusFalse, string(metav1.ConditionUnknown):
			// Preserve the reason and message reported by ACM.
		default:
			return string(metav1.ConditionUnknown), "ManagedClusterConditionsMalformed", "ACM ManagedCluster availability status is invalid."
		}
		if reason == "" {
			reason = "ManagedClusterUnavailable"
		}
		if message == "" {
			message = "ACM reports the ManagedCluster is unavailable."
		}
		return conditionStatus, reason, message
	}
	return string(metav1.ConditionUnknown), "ManagedClusterConditionMissing", "ManagedCluster availability condition is not present."
}
