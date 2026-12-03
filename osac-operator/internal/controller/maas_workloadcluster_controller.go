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
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	maasHubHealthCheckInterval        = 5 * time.Minute
	maasReconciliationTimeout         = 30 * time.Second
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
	aiGridReadyPolicyNamespace        = "ai-grid-policies"
	aiGridReadyPolicyName             = "ai-grid-ready"
	policyRefreshQueueKey             = "\x00ai-grid-ready-policy-refresh"
	defaultCatalogAppNamespace        = "openshift-gitops"
	defaultCatalogModelsAppSet        = "acm-models-catalog-models"
	defaultCatalogIngressAppSet       = "acm-models-catalog-ingress"
	defaultCatalogSubscriptionsAppSet = "acm-models-catalog-subscriptions"
)

var managedClusterGVR = schema.GroupVersionResource{
	Group: "cluster.open-cluster-management.io", Version: "v1", Resource: "managedclusters",
}

var aiGridPolicyGVR = schema.GroupVersionResource{
	Group: "policy.open-cluster-management.io", Version: "v1", Resource: "policies",
}

var catalogApplicationsGVR = schema.GroupVersionResource{
	Group: "argoproj.io", Version: "v1alpha1", Resource: "applications",
}

// MaaSWorkloadClusterReconciler owns MaaS observation on the OSAC Hub. A MaaS
// Hub is checked periodically; its ManagedCluster informer drives all spoke
// updates, including manual registrations and label-based discovery.
type MaaSWorkloadClusterReconciler struct {
	Client                 clnt.Client
	SecretsClient          privatev1.SecretsClient
	WorkloadClustersClient privatev1.WorkloadClustersClient
	namespace              string

	// informer lifecycle is serialized by MaxConcurrentReconciles=1. Event
	// callbacks do not read or mutate this map.
	watchContext context.Context
	stopWatchers context.CancelFunc
	watchers     map[string]maasHubWatcher
}

type maasHubWatcher struct {
	cancel        context.CancelFunc
	secretVersion int32
	queue         workqueue.TypedRateLimitingInterface[string]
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

func (r *MaaSWorkloadClusterReconciler) SetupWithManager(mgr mcmanager.Manager) error {
	if r.namespace == "" {
		return errors.New("MaaS WorkloadCluster controller namespace is required")
	}
	local := mgr.GetLocalManager()
	if local == nil {
		return errors.New("local manager is nil")
	}
	r.watchContext, r.stopWatchers = context.WithCancel(context.Background())
	if err := local.Add(manager.RunnableFunc(func(ctx context.Context) error {
		<-ctx.Done()
		r.stopWatchers()
		return nil
	})); err != nil {
		r.stopWatchers()
		return fmt.Errorf("register MaaS Hub watcher lifecycle: %w", err)
	}
	changed := predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return true },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldObject, oldOK := e.ObjectOld.(*v1alpha1.WorkloadCluster)
			newObject, newOK := e.ObjectNew.(*v1alpha1.WorkloadCluster)
			if !oldOK || !newOK {
				return true
			}
			return oldObject.Generation != newObject.Generation ||
				!slices.Equal(oldObject.Finalizers, newObject.Finalizers) ||
				oldObject.Annotations[osacManagementStateAnnotation] != newObject.Annotations[osacManagementStateAnnotation] ||
				(oldObject.DeletionTimestamp == nil) != (newObject.DeletionTimestamp == nil)
		},
	}
	projectedNamespace := predicate.NewPredicateFuncs(func(object clnt.Object) bool {
		return object.GetNamespace() == r.namespace
	})
	return ctrl.NewControllerManagedBy(local).
		Named("maas-workloadcluster").
		For(&v1alpha1.WorkloadCluster{}, builder.WithPredicates(changed, projectedNamespace)).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Complete(r)
}

func (r *MaaSWorkloadClusterReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, maasReconciliationTimeout)
	defer cancel()

	registration := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, request.NamespacedName, registration); err != nil {
		return ctrl.Result{}, clnt.IgnoreNotFound(err)
	}
	if registration.Namespace != r.namespace {
		return ctrl.Result{}, nil
	}
	isHub := hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSHub)
	isSpoke := hasWorkloadClusterType(registration, v1alpha1.WorkloadClusterTypeMaaSSpoke)
	if registration.DeletionTimestamp != nil {
		if slices.Contains(registration.Finalizers, maasHubObserverFinalizer) {
			r.stopWatcher(registration.Name)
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
		if isHub {
			r.stopWatcher(registration.Name)
		}
		return ctrl.Result{}, nil
	}
	if !isHub && !isSpoke {
		return ctrl.Result{}, nil
	}
	response, err := r.WorkloadClustersClient.Get(ctx,
		privatev1.WorkloadClustersGetRequest_builder{Id: registration.Name}.Build())
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("verify Fulfillment WorkloadCluster registration: %w", err)
	}
	if !workloadClusterMatchesRegistration(registration, response.GetObject()) {
		return ctrl.Result{}, nil
	}
	if !isHub {
		return ctrl.Result{}, r.observeRegisteredSpoke(ctx, registration, response.GetObject())
	}
	if !slices.Contains(registration.Finalizers, maasHubObserverFinalizer) {
		registration.Finalizers = append(registration.Finalizers, maasHubObserverFinalizer)
		if err := r.Client.Update(ctx, registration); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	secretVersion, remote, err := r.remoteClient(ctx, registration)
	if err != nil {
		r.stopWatcher(registration.Name)
		statusErr := r.reportHubObservation(ctx, registration, false, "CredentialsUnavailable", maasCredentialsUnavailableMessage)
		spokesErr := r.markSpokesUnreachable(ctx, registration.Name)
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, errors.Join(statusErr, spokesErr)
	}
	_, watching := r.watchers[registration.Name]
	listOptions := metav1.ListOptions{Limit: 1}
	if !watching {
		listOptions = metav1.ListOptions{}
	}
	remoteSnapshot, err := remote.Resource(managedClusterGVR).List(ctx, listOptions)
	if err != nil {
		r.stopWatcher(registration.Name)
		statusErr := r.reportHubObservation(ctx, registration, false, "MaaSHubUnreachable", maasHubUnavailableMessage)
		spokesErr := r.markSpokesUnreachable(ctx, registration.Name)
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, errors.Join(statusErr, spokesErr)
	}
	if !watching {
		if err := r.reconcileSpokeSnapshot(ctx, registration.Name, remoteSnapshot.Items); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile registered spokes from MaaS Hub snapshot: %w", err)
		}
	}
	statusErr := r.reportHubObservation(ctx, registration, true, "Reachable", "MaaS Hub and ManagedCluster API are reachable.")
	if err := r.ensureInformer(registration, secretVersion, remote); err != nil {
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, errors.Join(statusErr, err)
	}
	catalogErr := r.reportCatalogApplications(ctx, registration.Name, remote)
	return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, errors.Join(statusErr, catalogErr)
}

func (r *MaaSWorkloadClusterReconciler) reconcileSpokeSnapshot(
	ctx context.Context, hubID string, managedClusters []unstructured.Unstructured,
) error {
	present := make(map[string]struct{}, len(managedClusters))
	for index := range managedClusters {
		present[managedClusters[index].GetName()] = struct{}{}
	}
	var failures []error
	for offset := int32(0); ; {
		response, err := r.listRegistrationPage(ctx, hubID, "", offset)
		if err != nil {
			return errors.Join(append(failures, fmt.Errorf("list registered MaaS spokes: %w", err))...)
		}
		for _, registration := range response.GetItems() {
			spoke := registration.GetSpec().GetMaasSpokeConfig()
			if spoke == nil || spoke.GetMaasHub().GetId() != hubID {
				continue
			}
			managedClusterName := spoke.GetManagedClusterName()
			if managedClusterName == "" {
				managedClusterName = registration.GetMetadata().GetName()
			}
			if _, ok := present[managedClusterName]; ok {
				continue
			}
			if spoke.GetAutoDiscovered() {
				_, err = r.WorkloadClustersClient.Delete(ctx,
					privatev1.WorkloadClustersDeleteRequest_builder{Id: registration.GetId()}.Build())
				if status.Code(err) == codes.NotFound {
					err = nil
				}
			} else {
				err = r.updateSpokeFailure(ctx, registration.GetId(), "ManagedClusterNotFound",
					"ACM ManagedCluster was not found", false)
			}
			if err != nil {
				failures = append(failures, fmt.Errorf("reconcile missing ManagedCluster %q: %w", managedClusterName, err))
			}
		}
		if len(response.GetItems()) == 0 || offset+int32(len(response.GetItems())) >= response.GetTotal() {
			return errors.Join(failures...)
		}
		offset += int32(len(response.GetItems()))
	}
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
	if config := spec.GetMaasHubConfig(); config != nil && cr.Spec.MaasHubConfig.Namespace != config.GetNamespace() {
		return false
	}
	if (cr.Spec.MaasSpokeConfig == nil) != (spec.GetMaasSpokeConfig() == nil) {
		return false
	}
	if config := spec.GetMaasSpokeConfig(); config != nil {
		role := v1alpha1.AIGridRoleInference
		switch config.GetRole() {
		case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
			role = v1alpha1.AIGridRoleIngress
		case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
			role = v1alpha1.AIGridRoleCombined
		}
		if cr.Spec.MaasSpokeConfig.MaasHub != config.GetMaasHub().GetId() ||
			cr.Spec.MaasSpokeConfig.Role != role ||
			cr.Spec.MaasSpokeConfig.ManagedClusterName != config.GetManagedClusterName() ||
			cr.Spec.MaasSpokeConfig.AutoDiscovered != config.GetAutoDiscovered() ||
			!maps.Equal(cr.Spec.MaasSpokeConfig.ManagedClusterLabels, config.GetManagedClusterLabels()) {
			return false
		}
	}
	return true
}

func workloadClusterTypesMatch(actual []v1alpha1.WorkloadClusterType, desired []privatev1.ClusterType) bool {
	if len(actual) != len(desired) {
		return false
	}
	for index, clusterType := range desired {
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
		if actual[index] != expected {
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

func (r *MaaSWorkloadClusterReconciler) remoteClient(ctx context.Context, hub *v1alpha1.WorkloadCluster) (int32, dynamic.Interface, error) {
	if hub.Spec.Secret == "" {
		return 0, nil, errors.New("MaaS Hub has no kubeconfig Secret reference")
	}
	response, err := r.SecretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{Id: hub.Spec.Secret}.Build())
	if err != nil {
		return 0, nil, fmt.Errorf("read MaaS Hub kubeconfig Secret: %w", err)
	}
	secret := response.GetObject()
	if secret == nil || len(secret.GetData()["kubeconfig"]) == 0 {
		return 0, nil, errors.New("MaaS Hub kubeconfig Secret has no kubeconfig data")
	}
	kubeconfig := secret.GetData()["kubeconfig"]
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return 0, nil, fmt.Errorf("parse MaaS Hub kubeconfig: %w", err)
	}
	remote, err := dynamic.NewForConfig(config)
	if err != nil {
		return 0, nil, fmt.Errorf("create MaaS Hub client: %w", err)
	}
	return secret.GetMetadata().GetVersion(), remote, nil
}

func (r *MaaSWorkloadClusterReconciler) ensureInformer(
	hub *v1alpha1.WorkloadCluster, secretVersion int32, remote dynamic.Interface,
) error {
	if r.watchContext == nil {
		return errors.New("MaaS Hub watcher context is not initialized")
	}
	if current, ok := r.watchers[hub.Name]; ok && current.secretVersion == secretVersion {
		return nil
	}
	r.stopWatcher(hub.Name)
	watchCtx, cancel := context.WithCancel(r.watchContext)
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())
	genericInformer := dynamicinformer.NewFilteredDynamicInformer(
		remote, managedClusterGVR, "", 0, cache.Indexers{}, nil,
	)
	informer := genericInformer.Informer()
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(object any) { enqueueManagedCluster(queue, object) },
		UpdateFunc: func(_, object any) { enqueueManagedCluster(queue, object) },
		DeleteFunc: func(object any) { enqueueManagedCluster(queue, object) },
	}); err != nil {
		cancel()
		queue.ShutDown()
		return fmt.Errorf("watch MaaS ManagedClusters: %w", err)
	}
	policyDynamicInformer := dynamicinformer.NewFilteredDynamicInformer(
		remote, aiGridPolicyGVR, aiGridReadyPolicyNamespace, 0, cache.Indexers{}, nil,
	)
	policyInformer := policyDynamicInformer.Informer()
	if _, err := policyInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(object any) { enqueueAIGridPolicyRefresh(queue, object) },
		UpdateFunc: func(_, object any) { enqueueAIGridPolicyRefresh(queue, object) },
		DeleteFunc: func(object any) { enqueueAIGridPolicyRefresh(queue, object) },
	}); err != nil {
		cancel()
		queue.ShutDown()
		return fmt.Errorf("watch AI Grid readiness Policy: %w", err)
	}
	r.watchers[hub.Name] = maasHubWatcher{cancel: cancel, secretVersion: secretVersion, queue: queue}
	go informer.Run(watchCtx.Done())
	go policyInformer.Run(watchCtx.Done())
	queue.Add(policyRefreshQueueKey)
	go r.runManagedClusterQueue(watchCtx, hub.Namespace, hub, remote, policyInformer, queue)
	return nil
}

func enqueueManagedCluster(queue workqueue.TypedRateLimitingInterface[string], object any) {
	if deleted, ok := object.(cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	} else if deleted, ok := object.(*cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	}
	managedCluster, ok := object.(*unstructured.Unstructured)
	if ok && managedCluster.GetName() != "" {
		queue.Add(managedCluster.GetName())
	}
}

func enqueueAIGridPolicyRefresh(queue workqueue.TypedRateLimitingInterface[string], object any) {
	if deleted, ok := object.(cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	} else if deleted, ok := object.(*cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	}
	policy, ok := object.(*unstructured.Unstructured)
	if ok && policy.GetName() == aiGridReadyPolicyName {
		queue.Add(policyRefreshQueueKey)
	}
}

func (r *MaaSWorkloadClusterReconciler) runManagedClusterQueue(
	watchCtx context.Context, namespace string, hub *v1alpha1.WorkloadCluster,
	remote dynamic.Interface, policyInformer cache.SharedIndexInformer,
	queue workqueue.TypedRateLimitingInterface[string],
) {
	if !cache.WaitForCacheSync(watchCtx.Done(), policyInformer.HasSynced) {
		return
	}
	for {
		name, shutdown := queue.Get()
		if shutdown {
			return
		}
		ctx, cancel := context.WithTimeout(watchCtx, maasReconciliationTimeout)
		var err error
		if name == policyRefreshQueueKey {
			err = enqueueAllManagedClusters(ctx, remote, queue)
		} else {
			var managedCluster *unstructured.Unstructured
			managedCluster, err = remote.Resource(managedClusterGVR).Get(ctx, name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				err = r.reconcileDeletedManagedCluster(ctx, hub.Name, name)
			} else if err == nil {
				err = r.reconcileManagedCluster(ctx, namespace, hub, remote, managedCluster, true, cachedAIGridReadyPolicy(policyInformer))
			}
		}
		cancel()
		queue.Done(name)
		if err != nil {
			ctrl.Log.Error(err, "failed to reconcile MaaS ManagedCluster", "name", name)
			queue.AddRateLimited(name)
			continue
		}
		queue.Forget(name)
	}
}

func enqueueAllManagedClusters(
	ctx context.Context, remote dynamic.Interface, queue workqueue.TypedRateLimitingInterface[string],
) error {
	clusters, err := remote.Resource(managedClusterGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list ManagedClusters while refreshing AI Grid readiness: %w", err)
	}
	for index := range clusters.Items {
		queue.Add(clusters.Items[index].GetName())
	}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) reportCatalogApplications(
	ctx context.Context, hubID string, remote dynamic.Interface,
) error {
	namespace := os.Getenv("AI_GRID_CATALOG_APP_NAMESPACE")
	if namespace == "" {
		namespace = defaultCatalogAppNamespace
	}
	applications, err := remote.Resource(catalogApplicationsGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list catalog Applications on MaaS Hub: %w", err)
	}
	observed := make([]*privatev1.CatalogApplicationObservation, 0, len(applications.Items))
	for index := range applications.Items {
		observed = append(observed, catalogApplicationObservation(&applications.Items[index]))
	}
	response, err := r.WorkloadClustersClient.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: hubID}.Build())
	if err != nil {
		return fmt.Errorf("read MaaS Hub WorkloadCluster before reporting catalog status: %w", err)
	}
	current := response.GetObject()
	if currentObservation := current.GetStatus().GetCatalogApplications(); currentObservation != nil {
		if currentObservation.GetObservedAt() != nil &&
			time.Since(currentObservation.GetObservedAt().AsTime()) < maasHubHealthCheckInterval &&
			catalogApplicationObservationsEqual(currentObservation.GetApplications(), observed) {
			return nil
		}
	}
	observation := privatev1.CatalogApplicationsObservation_builder{
		ObservedAt:   timestamppb.Now(),
		Applications: observed,
	}.Build()
	_, err = r.WorkloadClustersClient.Signal(ctx, privatev1.WorkloadClustersSignalRequest_builder{
		Id:              hubID,
		ObservedCatalog: observation,
		ResourceVersion: current.GetMetadata().GetVersion(),
	}.Build())
	if err != nil {
		return fmt.Errorf("report catalog Application observations to Fulfillment: %w", err)
	}
	return nil
}

func catalogApplicationObservationsEqual(
	left, right []*privatev1.CatalogApplicationObservation,
) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if !proto.Equal(left[index], right[index]) {
			return false
		}
	}
	return true
}

func catalogApplicationObservation(app *unstructured.Unstructured) *privatev1.CatalogApplicationObservation {
	applicationSet, cluster := catalogApplicationOwner(app)
	phase, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "phase")
	message, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "message")
	retryCount, _, _ := unstructured.NestedInt64(app.Object, "status", "operationState", "retryCount")
	operationRevision, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "syncResult", "revision")
	desiredRevision, _, _ := unstructured.NestedString(app.Object, "status", "sync", "revision")
	resourceEntries, _, _ := unstructured.NestedSlice(app.Object, "status", "resources")
	resources := make([]*privatev1.CatalogResourceObservation, 0, len(resourceEntries))
	relevantKinds := map[string]struct{}{
		"LLMInferenceService": {}, "NetworkPolicy": {}, "ExternalModel": {}, "MaaSModelRef": {},
		"MaaSSubscription": {}, "MaaSAuthPolicy": {},
	}
	for _, raw := range resourceEntries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind, _ := entry["kind"].(string)
		if _, relevant := relevantKinds[kind]; !relevant {
			continue
		}
		name, _ := entry["name"].(string)
		namespace, _ := entry["namespace"].(string)
		syncStatus, _ := entry["status"].(string)
		healthStatus, _, _ := unstructured.NestedString(entry, "health", "status")
		healthMessage, _, _ := unstructured.NestedString(entry, "health", "message")
		requiresPruning, _ := entry["requiresPruning"].(bool)
		resources = append(resources, privatev1.CatalogResourceObservation_builder{
			Kind: kind, Namespace: namespace, Name: name, SyncStatus: syncStatus,
			HealthStatus: healthStatus, HealthMessage: healthMessage, RequiresPruning: requiresPruning,
		}.Build())
	}
	return privatev1.CatalogApplicationObservation_builder{
		Name: app.GetName(), ApplicationSet: applicationSet, Cluster: cluster,
		OperationPhase: phase, OperationMessage: message, RetryCount: retryCount,
		OperationRevision: operationRevision, DesiredRevision: desiredRevision, Resources: resources,
	}.Build()
}

func catalogApplicationOwner(app *unstructured.Unstructured) (string, string) {
	knownSets := []string{
		catalogAppSetName("AI_GRID_CATALOG_MODELS_APPSET", defaultCatalogModelsAppSet),
		catalogAppSetName("AI_GRID_CATALOG_INGRESS_APPSET", defaultCatalogIngressAppSet),
		catalogAppSetName("AI_GRID_CATALOG_SUBSCRIPTIONS_APPSET", defaultCatalogSubscriptionsAppSet),
	}
	for _, owner := range app.GetOwnerReferences() {
		if owner.Kind != "ApplicationSet" {
			continue
		}
		if !slices.Contains(knownSets, owner.Name) {
			return owner.Name, ""
		}
		cluster, found := strings.CutPrefix(app.GetName(), owner.Name+"-")
		if found && cluster != "" {
			return owner.Name, cluster
		}
		return owner.Name, ""
	}
	return "", ""
}

func catalogAppSetName(envName, fallback string) string {
	if value := os.Getenv(envName); value != "" {
		return value
	}
	return fallback
}

func cachedAIGridReadyPolicy(informer cache.SharedIndexInformer) *unstructured.Unstructured {
	if informer == nil {
		return nil
	}
	object, exists, err := informer.GetStore().GetByKey(aiGridReadyPolicyNamespace + "/" + aiGridReadyPolicyName)
	if err != nil || !exists {
		return nil
	}
	policy, _ := object.(*unstructured.Unstructured)
	return policy
}

func (r *MaaSWorkloadClusterReconciler) stopWatcher(hubID string) {
	if current, ok := r.watchers[hubID]; ok {
		current.cancel()
		if current.queue != nil {
			current.queue.ShutDown()
		}
		delete(r.watchers, hubID)
	}
}

func (r *MaaSWorkloadClusterReconciler) reconcileDeletedManagedCluster(ctx context.Context, hubID, name string) error {
	registrations, err := r.listRegistrations(ctx, hubID, name)
	if err != nil {
		return fmt.Errorf("list WorkloadClusters for deleted ManagedCluster %q: %w", name, err)
	}
	for _, registration := range registrations {
		if !matchesManagedClusterSpoke(registration, hubID, name) {
			continue
		}
		spoke := registration.GetSpec().GetMaasSpokeConfig()
		if spoke.GetAutoDiscovered() {
			_, err = r.WorkloadClustersClient.Delete(ctx,
				privatev1.WorkloadClustersDeleteRequest_builder{Id: registration.GetId()}.Build())
			if status.Code(err) == codes.NotFound {
				err = nil
			}
		} else {
			err = r.updateSpokeFailure(ctx, registration.GetId(), "ManagedClusterNotFound", "ACM ManagedCluster was deleted", false)
		}
		if err != nil {
			return fmt.Errorf("process deleted ManagedCluster %q registration %q: %w", name, registration.GetId(), err)
		}
	}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) observeRegisteredSpoke(
	ctx context.Context, spoke *v1alpha1.WorkloadCluster, registration *privatev1.WorkloadCluster,
) error {
	if spoke.Spec.MaasSpokeConfig == nil || spoke.Spec.MaasSpokeConfig.MaasHub == "" {
		return nil
	}
	hub := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: spoke.Spec.MaasSpokeConfig.MaasHub, Namespace: spoke.Namespace}, hub); err != nil {
		if apierrors.IsNotFound(err) {
			return r.updateSpokeFailure(ctx, spoke.Name, "MaaSHubNotFound", "selected MaaS Hub WorkloadCluster was not found", false)
		}
		return err
	}
	_, remote, err := r.remoteClient(ctx, hub)
	if err != nil {
		return r.updateSpokeFailure(ctx, spoke.Name, "MaaSHubUnreachable", maasCredentialsUnavailableMessage, true)
	}
	name := spoke.Spec.MaasSpokeConfig.ManagedClusterName
	if name == "" {
		name = registration.GetMetadata().GetName()
	}
	managedCluster, err := remote.Resource(managedClusterGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return r.updateSpokeFailure(ctx, spoke.Name, "ManagedClusterNotFound", "ACM ManagedCluster was not found", false)
		}
		return r.updateSpokeFailure(ctx, spoke.Name, "MaaSHubUnreachable", maasSpokeUnavailableMessage, true)
	}
	policy, policyErr := remote.Resource(aiGridPolicyGVR).Namespace(aiGridReadyPolicyNamespace).
		Get(ctx, aiGridReadyPolicyName, metav1.GetOptions{})
	if apierrors.IsNotFound(policyErr) {
		policy, policyErr = nil, nil
	}
	statusErr := r.reconcileManagedCluster(ctx, spoke.Namespace, hub, remote, managedCluster, true, policy)
	if policyErr != nil {
		return errors.Join(statusErr, fmt.Errorf("read AI Grid readiness Policy: %w", policyErr))
	}
	return statusErr
}

func (r *MaaSWorkloadClusterReconciler) reconcileManagedCluster(
	ctx context.Context, namespace string, hub *v1alpha1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, allowDiscovery bool, policy *unstructured.Unstructured,
) error {
	managedClusterName := managedCluster.GetName()
	registrations, err := r.listRegistrations(ctx, hub.Name, managedClusterName)
	if err != nil {
		return err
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
			return nil
		}
		_, err = r.createDiscoveredSpoke(ctx, hub, managedCluster)
		if err != nil {
			return err
		}
		// Fulfillment projects the new registration before the OSAC Hub operator
		// can reconcile it. The projected CR event will apply labels and status.
		return nil
	}
	return r.updateRegistrationObservation(ctx, matched, remote, managedCluster, policy)
}

func matchesManagedClusterSpoke(registration *privatev1.WorkloadCluster, hubID, managedClusterName string) bool {
	spoke := registration.GetSpec().GetMaasSpokeConfig()
	if spoke == nil || spoke.GetMaasHub().GetId() != hubID {
		return false
	}
	name := spoke.GetManagedClusterName()
	if name == "" {
		name = registration.GetMetadata().GetName()
	}
	return name == managedClusterName
}

func eligibleForDiscovery(labels map[string]string) bool {
	_, ok := roleFromLabels(labels)
	return ok
}

func (r *MaaSWorkloadClusterReconciler) createDiscoveredSpoke(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, managedCluster *unstructured.Unstructured,
) (*privatev1.WorkloadCluster, error) {
	role, _ := roleFromLabels(managedCluster.GetLabels())
	name := autoSpokeName(hub.Name, managedCluster.GetName())
	spoke := privatev1.WorkloadCluster_builder{
		Metadata: privatev1.Metadata_builder{
			Name: name, Tenant: "shared",
		}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: hub.Spec.SourceHub}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: hub.Name}.Build(),
				Role:    role, ManagedClusterName: ptr.To(managedCluster.GetName()), AutoDiscovered: true,
				ManagedClusterLabels: desiredManagedClusterLabelsFromObserved(managedCluster.GetLabels()),
			}.Build(),
		}.Build(),
	}.Build()
	response, err := r.WorkloadClustersClient.Create(ctx,
		privatev1.WorkloadClustersCreateRequest_builder{Object: spoke}.Build())
	if err != nil {
		return nil, fmt.Errorf("register discovered ManagedCluster %q: %w", managedCluster.GetName(), err)
	}
	return response.GetObject(), nil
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
	for offset := int32(0); ; {
		response, err := r.listRegistrationPage(ctx, hubID, managedClusterName, offset)
		if err != nil {
			return nil, err
		}
		result = append(result, response.GetItems()...)
		if int32(len(result)) >= response.GetTotal() || len(response.GetItems()) == 0 {
			return result, nil
		}
		offset += int32(len(response.GetItems()))
	}
}

func (r *MaaSWorkloadClusterReconciler) listRegistrationPage(
	ctx context.Context, hubID, managedClusterName string, offset int32,
) (*privatev1.WorkloadClustersListResponse, error) {
	filter := fmt.Sprintf(
		`has(this.spec.maas_spoke_config) && this.spec.maas_spoke_config.maas_hub.id == %q`, hubID,
	)
	if managedClusterName != "" {
		filter += fmt.Sprintf(
			` && ((has(this.spec.maas_spoke_config.managed_cluster_name) && this.spec.maas_spoke_config.managed_cluster_name == %q) || (!has(this.spec.maas_spoke_config.managed_cluster_name) && this.metadata.name == %q))`,
			managedClusterName, managedClusterName,
		)
	}
	return r.WorkloadClustersClient.List(ctx, privatev1.WorkloadClustersListRequest_builder{
		Filter: &filter, Offset: ptr.To(offset), Limit: ptr.To(int32(maasHubRegistrationsPageSize)),
	}.Build())
}

func (r *MaaSWorkloadClusterReconciler) updateRegistrationObservation(
	ctx context.Context, registration *privatev1.WorkloadCluster, remote dynamic.Interface,
	managedCluster *unstructured.Unstructured, policy *unstructured.Unstructured,
) error {
	if err := patchManagedClusterLabels(ctx, remote, managedCluster, registration); err != nil {
		return err
	}
	return r.updateWorkloadClusterStatus(ctx, registration.GetId(), func(statusObject *privatev1.WorkloadClusterStatus) {
		setObservationConditions(statusObject, managedCluster, policy)
	})
}

func (r *MaaSWorkloadClusterReconciler) updateSpokeFailure(
	ctx context.Context, id, reason, message string, unreachable bool,
) error {
	return r.updateWorkloadClusterStatus(ctx, id, func(statusObject *privatev1.WorkloadClusterStatus) {
		setFailureConditions(statusObject, reason, message, unreachable, "Capability checks are not implemented.")
	})
}

func patchManagedClusterLabels(
	ctx context.Context, remote dynamic.Interface, managedCluster *unstructured.Unstructured,
	registration *privatev1.WorkloadCluster,
) error {
	spoke := registration.GetSpec().GetMaasSpokeConfig()
	desired := maps.Clone(spoke.GetManagedClusterLabels())
	if desired == nil {
		desired = make(map[string]string)
	}
	desired[aiGridRoleLabel] = roleLabelValue(spoke.GetRole())
	patch := managedClusterLabelsPatch(managedCluster.GetLabels(), desired)
	if len(patch) == 0 {
		return nil
	}
	body, err := json.Marshal(map[string]any{metadataField: map[string]any{"labels": patch}})
	if err != nil {
		return fmt.Errorf("marshal desired ManagedCluster labels: %w", err)
	}
	_, err = remote.Resource(managedClusterGVR).Patch(ctx, managedCluster.GetName(), types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("apply desired labels to existing ManagedCluster %q: %w", managedCluster.GetName(), err)
	}
	return nil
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
		if current[key] != value {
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
		if isMaaSManagedLabel(key) && key != aiGridRoleLabel {
			desired[key] = value
		}
	}
	return desired
}

func roleLabelValue(role privatev1.AIGridRole) string {
	switch role {
	case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
		return aiGridRoleIngress
	case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
		return aiGridRoleCombined
	default:
		return aiGridRoleInference
	}
}

func (r *MaaSWorkloadClusterReconciler) updateWorkloadClusterStatus(
	ctx context.Context, id string, update func(*privatev1.WorkloadClusterStatus),
) error {
	object := &v1alpha1.WorkloadCluster{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: id, Namespace: r.namespace}, object); err != nil {
		return fmt.Errorf("get projected WorkloadCluster %q for status update: %w", id, err)
	}
	base := object.DeepCopy()
	before := object.Status
	statusObject := privateWorkloadClusterStatus(object.Status)
	update(statusObject)
	object.Status = kubernetesWorkloadClusterStatus(statusObject)
	if reflect.DeepEqual(before, object.Status) {
		return nil
	}
	if err := r.Client.Status().Patch(ctx, object, clnt.MergeFrom(base)); err != nil {
		return fmt.Errorf("update projected WorkloadCluster %q status: %w", id, err)
	}
	return nil
}

func privateWorkloadClusterStatus(statusObject v1alpha1.WorkloadClusterStatus) *privatev1.WorkloadClusterStatus {
	result := &privatev1.WorkloadClusterStatus{}
	if spoke := statusObject.MaasSpoke; spoke != nil {
		result.SetMaasSpoke(privatev1.MaasSpokeObservation_builder{
			AiGridEnabled: spoke.AIGridEnabled,
			AiGridRole:    aiGridRoleToProto(spoke.AIGridRole),
			Location:      spoke.Location,
			Site:          spoke.Site,
		}.Build())
	}
	for _, condition := range statusObject.Conditions {
		converted := privatev1.WorkloadClusterCondition_builder{
			Type: condition.Type, Status: string(condition.Status), Reason: condition.Reason, Message: condition.Message,
		}.Build()
		if !condition.LastTransitionTime.IsZero() {
			converted.SetLastTransitionTime(timestamppb.New(condition.LastTransitionTime.Time))
		}
		if !condition.LastObservedTime.IsZero() {
			converted.SetLastObservedTime(timestamppb.New(condition.LastObservedTime.Time))
		}
		result.Conditions = append(result.Conditions, converted)
	}
	return result
}

func kubernetesWorkloadClusterStatus(statusObject *privatev1.WorkloadClusterStatus) v1alpha1.WorkloadClusterStatus {
	result := v1alpha1.WorkloadClusterStatus{}
	if spoke := statusObject.GetMaasSpoke(); spoke != nil {
		result.MaasSpoke = &v1alpha1.MaasSpokeObservation{
			AIGridEnabled: spoke.GetAiGridEnabled(),
			AIGridRole:    aiGridRoleFromProto(spoke.GetAiGridRole()),
			Location:      spoke.GetLocation(),
			Site:          spoke.GetSite(),
		}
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
			converted.LastObservedTime = metav1.NewTime(condition.GetLastObservedTime().AsTime())
		}
		result.Conditions = append(result.Conditions, converted)
	}
	return result
}

func hasFailureConditions(statusObject *privatev1.WorkloadClusterStatus, reason string, unreachable bool) bool {
	available, unreachableStatus := workloadClusterStatusFalse, workloadClusterStatusFalse
	if unreachable {
		unreachableStatus = workloadClusterStatusTrue
	}
	availableFound, unreachableFound := false, false
	for _, condition := range statusObject.GetConditions() {
		switch condition.GetType() {
		case "Available":
			availableFound = true
			if condition.GetStatus() != available || condition.GetReason() != reason {
				return false
			}
		case "Unreachable":
			unreachableFound = true
			if condition.GetStatus() != unreachableStatus || (unreachable && condition.GetReason() != reason) {
				return false
			}
		}
	}
	return availableFound && unreachableFound
}

func (r *MaaSWorkloadClusterReconciler) reportHubObservation(
	ctx context.Context, hub *v1alpha1.WorkloadCluster, reachable bool, reason, message string,
) error {
	err := r.updateWorkloadClusterStatus(ctx, hub.Name, func(statusObject *privatev1.WorkloadClusterStatus) {
		if reachable {
			setCondition(statusObject, "Available", workloadClusterStatusTrue, "Reachable", message)
			setCondition(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.")
			setCondition(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", "Capability checks are not implemented.")
		} else {
			setFailureConditions(statusObject, reason, message, true, "MaaS capabilities could not be checked.")
		}
	})
	if err != nil {
		return fmt.Errorf("report MaaS Hub observation: %w", err)
	}
	return nil
}

func (r *MaaSWorkloadClusterReconciler) markSpokesUnreachable(ctx context.Context, hubID string) error {
	var failures []error
	for offset := int32(0); ; {
		response, err := r.listRegistrationPage(ctx, hubID, "", offset)
		if err != nil {
			failures = append(failures, fmt.Errorf("list spokes for MaaS Hub %q outage: %w", hubID, err))
			return errors.Join(failures...)
		}
		for _, registration := range response.GetItems() {
			spoke := registration.GetSpec().GetMaasSpokeConfig()
			if spoke != nil && spoke.GetMaasHub().GetId() == hubID &&
				!hasFailureConditions(registration.GetStatus(), "MaaSHubUnreachable", true) {
				if err := r.updateSpokeFailure(ctx, registration.GetId(), "MaaSHubUnreachable", "selected MaaS Hub is unreachable", true); err != nil {
					failures = append(failures, fmt.Errorf("mark spoke %q unreachable: %w", registration.GetId(), err))
				}
			}
		}
		if len(response.GetItems()) == 0 || offset+int32(len(response.GetItems())) >= response.GetTotal() {
			return errors.Join(failures...)
		}
		offset += int32(len(response.GetItems()))
	}
}

func setObservationConditions(statusObject *privatev1.WorkloadClusterStatus, managedCluster, policy *unstructured.Unstructured) {
	available, reason, message := managedClusterAvailability(managedCluster)
	setCondition(statusObject, "Available", available, reason, message)
	setCondition(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.")
	setCondition(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", "Capability checks are not implemented.")
	labels := managedCluster.GetLabels()
	role := aiGridRoleFromLabel(labels[aiGridRoleLabel])
	statusObject.SetMaasSpoke(privatev1.MaasSpokeObservation_builder{
		AiGridEnabled: labels[aiGridEnabledLabel] == labelValueTrue,
		AiGridRole:    aiGridRoleToProto(role),
		Location:      labels["location"],
		Site:          labels["ai-grid/site"],
	}.Build())
	ready, readyReason, readyMessage := aiGridReadyCondition(policy, managedCluster.GetName())
	setCondition(statusObject, "AIGridReady", ready, readyReason, readyMessage)
}

func setFailureConditions(
	statusObject *privatev1.WorkloadClusterStatus, reason, message string, unreachable bool, capabilityMessage string,
) {
	setCondition(statusObject, "Available", workloadClusterStatusFalse, reason, message)
	if unreachable {
		setCondition(statusObject, "Unreachable", workloadClusterStatusTrue, reason, message)
	} else {
		setCondition(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.")
	}
	setCondition(statusObject, "CapabilityMissing", string(metav1.ConditionUnknown), "NotEvaluated", capabilityMessage)
	setCondition(statusObject, "AIGridReady", string(metav1.ConditionUnknown), "ObservationUnavailable", "AI Grid readiness could not be observed.")
}

func aiGridReadyCondition(policy *unstructured.Unstructured, managedClusterName string) (string, string, string) {
	if policy == nil {
		return string(metav1.ConditionUnknown), "PolicyNotFound", "AI Grid readiness Policy was not found."
	}
	entries, found, err := unstructured.NestedSlice(policy.Object, "status", "status")
	if err != nil {
		return string(metav1.ConditionUnknown), "PolicyStatusMalformed", "AI Grid readiness Policy status is malformed."
	}
	if !found {
		return string(metav1.ConditionUnknown), "PolicyStatusMissing", "AI Grid readiness Policy has no status entries."
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cluster, _ := entry["clustername"].(string)
		if cluster != managedClusterName {
			continue
		}
		compliance, _ := entry["compliant"].(string)
		switch compliance {
		case "Compliant":
			return string(metav1.ConditionTrue), "Compliant", "AI Grid readiness Policy reports Compliant."
		case "NonCompliant":
			return string(metav1.ConditionFalse), "NonCompliant", "AI Grid readiness Policy reports NonCompliant."
		default:
			return string(metav1.ConditionUnknown), "CompliancePending", "AI Grid readiness Policy has not reported compliance yet."
		}
	}
	return string(metav1.ConditionUnknown), "ClusterNotReported", "AI Grid readiness Policy has not reported this ManagedCluster."
}

func aiGridRoleFromLabel(label string) v1alpha1.AIGridRole {
	switch label {
	case aiGridRoleInference:
		return v1alpha1.AIGridRoleInference
	case aiGridRoleIngress:
		return v1alpha1.AIGridRoleIngress
	case aiGridRoleCombined:
		return v1alpha1.AIGridRoleCombined
	default:
		return ""
	}
}

func aiGridRoleToProto(role v1alpha1.AIGridRole) privatev1.AIGridRole {
	switch role {
	case v1alpha1.AIGridRoleInference:
		return privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE
	case v1alpha1.AIGridRoleIngress:
		return privatev1.AIGridRole_AI_GRID_ROLE_INGRESS
	case v1alpha1.AIGridRoleCombined:
		return privatev1.AIGridRole_AI_GRID_ROLE_COMBINED
	default:
		return privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED
	}
}

func aiGridRoleFromProto(role privatev1.AIGridRole) v1alpha1.AIGridRole {
	switch role {
	case privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE:
		return v1alpha1.AIGridRoleInference
	case privatev1.AIGridRole_AI_GRID_ROLE_INGRESS:
		return v1alpha1.AIGridRoleIngress
	case privatev1.AIGridRole_AI_GRID_ROLE_COMBINED:
		return v1alpha1.AIGridRoleCombined
	default:
		return ""
	}
}

func setCondition(statusObject *privatev1.WorkloadClusterStatus, conditionType, conditionStatus, reason, message string) {
	now := time.Now().UTC()
	var existing *privatev1.WorkloadClusterCondition
	for _, condition := range statusObject.GetConditions() {
		if condition.GetType() == conditionType {
			existing = condition
			break
		}
	}
	transition := now
	if existing != nil && existing.GetStatus() == conditionStatus && existing.GetReason() == reason {
		if existing.GetLastTransitionTime() != nil {
			transition = existing.GetLastTransitionTime().AsTime()
		}
	}
	updated := privatev1.WorkloadClusterCondition_builder{
		Type: conditionType, Status: conditionStatus, Reason: reason, Message: message,
		LastTransitionTime: timestamppb.New(transition), LastObservedTime: timestamppb.New(now),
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
		if conditionStatus == workloadClusterStatusTrue {
			return workloadClusterStatusTrue, "ManagedClusterAvailable", message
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

func roleFromLabels(labels map[string]string) (privatev1.AIGridRole, bool) {
	if labels[aiGridEnabledLabel] != labelValueTrue {
		return privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED, false
	}
	switch labels[aiGridRoleLabel] {
	case aiGridRoleInference:
		return privatev1.AIGridRole_AI_GRID_ROLE_INFERENCE, true
	case aiGridRoleIngress:
		return privatev1.AIGridRole_AI_GRID_ROLE_INGRESS, true
	case aiGridRoleCombined:
		return privatev1.AIGridRole_AI_GRID_ROLE_COMBINED, true
	default:
		return privatev1.AIGridRole_AI_GRID_ROLE_UNSPECIFIED, false
	}
}
