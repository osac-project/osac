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
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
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
	maasCredentialsUnavailableMessage = "Could not load the registered MaaS Hub credentials."
	maasHubUnavailableMessage         = "Could not query the registered MaaS Hub."
	maasSpokeUnavailableMessage       = "Could not read the registered ManagedCluster from the MaaS Hub."
)

var managedClusterGVR = schema.GroupVersionResource{
	Group: "cluster.open-cluster-management.io", Version: "v1", Resource: "managedclusters",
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
		return ctrl.Result{}, r.observeRegisteredSpoke(ctx, registration)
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
		r.reportHubObservation(ctx, registration, false, "CredentialsUnavailable", maasCredentialsUnavailableMessage)
		r.markSpokesUnreachable(ctx, registration.Name)
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, nil
	}
	if _, err := remote.Resource(managedClusterGVR).List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		r.stopWatcher(registration.Name)
		r.reportHubObservation(ctx, registration, false, "MaaSHubUnreachable", maasHubUnavailableMessage)
		r.markSpokesUnreachable(ctx, registration.Name)
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, nil
	}

	r.reportHubObservation(ctx, registration, true, "Reachable", "MaaS Hub and ManagedCluster API are reachable.")
	if err := r.ensureInformer(registration, secretVersion, remote); err != nil {
		return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, err
	}
	return ctrl.Result{RequeueAfter: maasHubHealthCheckInterval}, nil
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
			cr.Spec.MaasSpokeConfig.AutoDiscovered != config.GetAutoDiscovered() {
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
	genericInformer := dynamicinformer.NewFilteredDynamicInformer(
		remote, managedClusterGVR, "", 0, cache.Indexers{}, nil,
	)
	informer := genericInformer.Informer()
	if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(object any) { r.reconcileManagedClusterEvent(hub.Namespace, hub, object) },
		UpdateFunc: func(_, object any) { r.reconcileManagedClusterEvent(hub.Namespace, hub, object) },
		DeleteFunc: func(object any) { r.reconcileManagedClusterDeleteEvent(hub.Namespace, hub, object) },
	}); err != nil {
		cancel()
		return fmt.Errorf("watch MaaS ManagedClusters: %w", err)
	}
	r.watchers[hub.Name] = maasHubWatcher{cancel: cancel, secretVersion: secretVersion}
	go informer.Run(watchCtx.Done())
	return nil
}

func (r *MaaSWorkloadClusterReconciler) stopWatcher(hubID string) {
	if current, ok := r.watchers[hubID]; ok {
		current.cancel()
		delete(r.watchers, hubID)
	}
}

func (r *MaaSWorkloadClusterReconciler) reconcileManagedClusterEvent(namespace string, hub *v1alpha1.WorkloadCluster, object any) {
	managedCluster, ok := object.(*unstructured.Unstructured)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.reconcileManagedCluster(ctx, namespace, hub, managedCluster, true); err != nil {
		ctrl.Log.Error(err, "failed to reconcile MaaS ManagedCluster", "name", managedCluster.GetName())
	}
}

func (r *MaaSWorkloadClusterReconciler) reconcileManagedClusterDeleteEvent(
	namespace string, hub *v1alpha1.WorkloadCluster, object any,
) {
	if deleted, ok := object.(cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	} else if deleted, ok := object.(*cache.DeletedFinalStateUnknown); ok {
		object = deleted.Obj
	}
	managedCluster, ok := object.(*unstructured.Unstructured)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	registrations, err := r.listRegistrations(ctx, hub.Name, managedCluster.GetName())
	if err != nil {
		ctrl.Log.Error(err, "failed to list WorkloadClusters for deleted ManagedCluster")
		return
	}
	for _, registration := range registrations {
		if !matchesManagedClusterSpoke(registration, hub.Name, managedCluster.GetName()) {
			continue
		}
		spoke := registration.GetSpec().GetMaasSpokeConfig()
		if spoke.GetAutoDiscovered() {
			_, err = r.WorkloadClustersClient.Delete(ctx,
				privatev1.WorkloadClustersDeleteRequest_builder{Id: registration.GetId()}.Build())
		} else {
			err = r.updateSpokeFailure(ctx, registration.GetId(), "ManagedClusterNotFound", "ACM ManagedCluster was deleted", false)
		}
		if err != nil {
			ctrl.Log.Error(err, "failed to process deleted ManagedCluster", "name", managedCluster.GetName())
		}
	}
}

func (r *MaaSWorkloadClusterReconciler) observeRegisteredSpoke(ctx context.Context, spoke *v1alpha1.WorkloadCluster) error {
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
		name = spoke.Name
	}
	managedCluster, err := remote.Resource(managedClusterGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return r.updateSpokeFailure(ctx, spoke.Name, "ManagedClusterNotFound", "ACM ManagedCluster was not found", false)
		}
		return r.updateSpokeFailure(ctx, spoke.Name, "MaaSHubUnreachable", maasSpokeUnavailableMessage, true)
	}
	return r.reconcileManagedCluster(ctx, spoke.Namespace, hub, managedCluster, true)
}

func (r *MaaSWorkloadClusterReconciler) reconcileManagedCluster(
	ctx context.Context, namespace string, hub *v1alpha1.WorkloadCluster,
	managedCluster *unstructured.Unstructured, allowDiscovery bool,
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
		matched, err = r.createDiscoveredSpoke(ctx, hub, managedCluster)
		if err != nil {
			return err
		}
	}
	labels := managedCluster.GetLabels()
	if !eligibleForDiscovery(labels) && matched.GetSpec().GetMaasSpokeConfig().GetAutoDiscovered() {
		_, err := r.WorkloadClustersClient.Delete(ctx, privatev1.WorkloadClustersDeleteRequest_builder{Id: matched.GetId()}.Build())
		return err
	}
	return r.updateRegistrationObservation(ctx, matched, managedCluster)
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
	ctx context.Context, registration *privatev1.WorkloadCluster, managedCluster *unstructured.Unstructured,
) error {
	current, updated, err := r.workloadClusterForUpdate(ctx, registration.GetId())
	if err != nil {
		return err
	}
	setObservationConditions(updated.GetStatus(), managedCluster)
	mergeAIGridLabels(updated, managedCluster.GetLabels())
	paths := []string{feedbackStatusConditionsPath, "metadata.labels"}
	if updated.GetSpec().GetMaasSpokeConfig().GetAutoDiscovered() {
		role, ok := roleFromLabels(managedCluster.GetLabels())
		if ok && updated.GetSpec().GetMaasSpokeConfig().GetRole() != role {
			updated.GetSpec().GetMaasSpokeConfig().SetRole(role)
			paths = append(paths, "spec.maas_spoke_config.role")
		}
	}
	return r.updateWorkloadCluster(ctx, current, updated, paths)
}

func (r *MaaSWorkloadClusterReconciler) workloadClusterForUpdate(
	ctx context.Context, id string,
) (*privatev1.WorkloadCluster, *privatev1.WorkloadCluster, error) {
	response, err := r.WorkloadClustersClient.Get(ctx, privatev1.WorkloadClustersGetRequest_builder{Id: id}.Build())
	if err != nil {
		return nil, nil, err
	}
	current := response.GetObject()
	updated := proto.Clone(current).(*privatev1.WorkloadCluster)
	if !updated.HasStatus() {
		updated.SetStatus(&privatev1.WorkloadClusterStatus{})
	}
	return current, updated, nil
}

func (r *MaaSWorkloadClusterReconciler) updateWorkloadCluster(
	ctx context.Context, current, updated *privatev1.WorkloadCluster, paths []string,
) error {
	if proto.Equal(current, updated) {
		return nil
	}
	_, err := r.WorkloadClustersClient.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
		Object: updated, UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
	}.Build())
	if err != nil {
		return err
	}
	_, err = r.WorkloadClustersClient.Signal(ctx,
		privatev1.WorkloadClustersSignalRequest_builder{Id: updated.GetId()}.Build())
	return err
}

func mergeAIGridLabels(registration *privatev1.WorkloadCluster, observed map[string]string) {
	metadata := registration.GetMetadata()
	labels := maps.Clone(metadata.GetLabels())
	if labels == nil {
		labels = make(map[string]string)
	}
	for key := range labels {
		if strings.HasPrefix(key, "ai-grid/") {
			delete(labels, key)
		}
	}
	for key, value := range observed {
		if strings.HasPrefix(key, "ai-grid/") {
			labels[key] = value
		}
	}
	metadata.SetLabels(labels)
}

func (r *MaaSWorkloadClusterReconciler) updateSpokeFailure(
	ctx context.Context, id, reason, message string, unreachable bool,
) error {
	current, updated, err := r.workloadClusterForUpdate(ctx, id)
	if err != nil {
		return err
	}
	if hasFailureConditions(updated.GetStatus(), reason, unreachable) {
		return nil
	}
	setFailureConditions(updated.GetStatus(), reason, message, unreachable, "Capability checks are not implemented.")
	if proto.Equal(current.GetStatus(), updated.GetStatus()) {
		if reason != "ManagedClusterNotFound" || !clearAIGridLabels(updated) {
			return nil
		}
	} else if reason == "ManagedClusterNotFound" {
		clearAIGridLabels(updated)
	}
	paths := []string{feedbackStatusConditionsPath}
	if !proto.Equal(current.GetMetadata(), updated.GetMetadata()) {
		paths = append(paths, "metadata.labels")
	}
	return r.updateWorkloadCluster(ctx, current, updated, paths)
}

func clearAIGridLabels(registration *privatev1.WorkloadCluster) bool {
	metadata := registration.GetMetadata()
	labels := maps.Clone(metadata.GetLabels())
	if labels == nil {
		return false
	}
	changed := false
	for key := range labels {
		if strings.HasPrefix(key, "ai-grid/") {
			delete(labels, key)
			changed = true
		}
	}
	if changed {
		metadata.SetLabels(labels)
	}
	return changed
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
) {
	current, updated, err := r.workloadClusterForUpdate(ctx, hub.Name)
	if err != nil {
		return
	}
	if reachable {
		setCondition(updated.GetStatus(), "Available", workloadClusterStatusTrue, "Reachable", message)
		setCondition(updated.GetStatus(), "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.")
		setCondition(updated.GetStatus(), "CapabilityMissing", "Unknown", "NotEvaluated", "Capability checks are not implemented.")
	} else {
		setFailureConditions(updated.GetStatus(), reason, message, true, "MaaS capabilities could not be checked.")
	}
	_ = r.updateWorkloadCluster(ctx, current, updated, []string{feedbackStatusConditionsPath})
}

func (r *MaaSWorkloadClusterReconciler) markSpokesUnreachable(ctx context.Context, hubID string) {
	for offset := int32(0); ; {
		response, err := r.listRegistrationPage(ctx, hubID, "", offset)
		if err != nil {
			return
		}
		for _, registration := range response.GetItems() {
			spoke := registration.GetSpec().GetMaasSpokeConfig()
			if spoke != nil && spoke.GetMaasHub().GetId() == hubID &&
				!hasFailureConditions(registration.GetStatus(), "MaaSHubUnreachable", true) {
				_ = r.updateSpokeFailure(ctx, registration.GetId(), "MaaSHubUnreachable", "selected MaaS Hub is unreachable", true)
			}
		}
		if len(response.GetItems()) == 0 || offset+int32(len(response.GetItems())) >= response.GetTotal() {
			return
		}
		offset += int32(len(response.GetItems()))
	}
}

func setObservationConditions(statusObject *privatev1.WorkloadClusterStatus, managedCluster *unstructured.Unstructured) {
	available, reason, message := managedClusterAvailability(managedCluster)
	setCondition(statusObject, "Available", available, reason, message)
	setCondition(statusObject, "Unreachable", workloadClusterStatusFalse, "Reachable", "MaaS Hub is reachable.")
	setCondition(statusObject, "CapabilityMissing", "Unknown", "NotEvaluated", "Capability checks are not implemented.")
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
	setCondition(statusObject, "CapabilityMissing", "Unknown", "NotEvaluated", capabilityMessage)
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
	conditions, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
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
	return "Unknown", "ManagedClusterConditionMissing", "ManagedCluster availability condition is not present."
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
