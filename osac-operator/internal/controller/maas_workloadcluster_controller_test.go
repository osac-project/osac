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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestEligibleForDiscovery(t *testing.T) {
	for _, test := range []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{name: "inference", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "inference"}, want: true},
		{name: "ingress", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "ingress"}, want: true},
		{name: "combined", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "combined"}, want: true},
		{name: "disabled", labels: map[string]string{aiGridEnabledLabel: "false", aiGridRoleLabel: "inference"}},
		{name: "missing role", labels: map[string]string{aiGridEnabledLabel: "true"}},
		{name: "unknown role", labels: map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "hub"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.want, eligibleForDiscovery(test.labels))
		})
	}
}

func TestAutoSpokeNameIsDNSLabelAndStable(t *testing.T) {
	name := autoSpokeName("maas-hub-id", strings.Repeat("cluster-name-", 20))
	require.LessOrEqual(t, len(name), 63)
	require.Regexp(t, regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`), name)
	require.Equal(t, name, autoSpokeName("maas-hub-id", strings.Repeat("cluster-name-", 20)))
	require.NotEqual(t, name, autoSpokeName("another-hub-id", strings.Repeat("cluster-name-", 20)))
}

func TestMatchesManagedClusterSpoke(t *testing.T) {
	for _, test := range []struct {
		name               string
		observedName       string
		managedClusterName string
		registrationName   string
		hubID              string
		want               bool
	}{
		{name: "configured ManagedCluster name", observedName: "acm-spoke", managedClusterName: "acm-spoke", registrationName: "registration", hubID: "hub-1", want: true},
		{name: "registration name fallback", observedName: "registration", registrationName: "registration", hubID: "hub-1", want: true},
		{name: "different hub", observedName: "acm-spoke", managedClusterName: "acm-spoke", registrationName: "registration", hubID: "hub-2"},
		{name: "different ManagedCluster", observedName: "acm-spoke", managedClusterName: "other", registrationName: "registration", hubID: "hub-1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			registration := privatev1.WorkloadCluster_builder{
				Metadata: privatev1.Metadata_builder{Name: test.registrationName}.Build(),
				Spec: privatev1.WorkloadClusterSpec_builder{
					MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
						MaasHub:            privatev1.WorkloadClusterLocalReference_builder{Id: test.hubID}.Build(),
						ManagedClusterName: &test.managedClusterName,
					}.Build(),
				}.Build(),
			}.Build()
			require.Equal(t, test.want, matchesManagedClusterSpoke(registration, "hub-1", test.observedName))
		})
	}
}

func TestManagedClusterAvailability(t *testing.T) {
	object := &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ManagedClusterConditionAvailable", "status": "False", "reason": "KubeAPINotReachable", "message": "probe failed",
		}}},
	}}
	available, reason, message := managedClusterAvailability(object)
	require.Equal(t, "False", available)
	require.Equal(t, "KubeAPINotReachable", reason)
	require.Equal(t, "probe failed", message)
}

func TestMergeAIGridLabelsPreservesUnrelatedLabels(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Metadata: privatev1.Metadata_builder{Labels: map[string]string{
			"owner": "provider", "ai-grid/role": "ingress", "ai-grid/old": "stale",
		}}.Build(),
	}.Build()
	mergeAIGridLabels(registration, map[string]string{aiGridEnabledLabel: "true", aiGridRoleLabel: "inference"})
	require.Equal(t, map[string]string{
		"owner": "provider", aiGridEnabledLabel: "true", aiGridRoleLabel: "inference",
	}, registration.GetMetadata().GetLabels())
}

func TestSetConditionKeepsTransitionTimeWhenStatusAndReasonAreStable(t *testing.T) {
	transition := time.Now().Add(-time.Hour).UTC()
	status := &privatev1.WorkloadClusterStatus{}
	setCondition(status, "Available", "True", "ManagedClusterAvailable", "available")
	status.GetConditions()[0].SetLastTransitionTime(timestamppb.New(transition))
	setCondition(status, "Available", "True", "ManagedClusterAvailable", "still available")
	require.Equal(t, transition.Unix(), status.GetConditions()[0].GetLastTransitionTime().AsTime().Unix())
	require.Equal(t, "still available", status.GetConditions()[0].GetMessage())
	require.True(t, status.GetConditions()[0].GetLastObservedTime().AsTime().After(transition))
}

func TestSetFailureConditionsUsesCapabilityMessage(t *testing.T) {
	status := &privatev1.WorkloadClusterStatus{}
	setFailureConditions(status, "MaaSHubUnreachable", "connection failed", true, "MaaS capabilities could not be checked.")

	require.Len(t, status.GetConditions(), 3)
	require.Equal(t, "connection failed", findWorkloadClusterCondition(t, status, "Available").GetMessage())
	require.Equal(t, "MaaS capabilities could not be checked.", findWorkloadClusterCondition(t, status, "CapabilityMissing").GetMessage())
}

func TestHasFailureConditionsRequiresAvailableAndUnreachable(t *testing.T) {
	status := &privatev1.WorkloadClusterStatus{}
	setFailureConditions(status, "MaaSHubUnreachable", "connection failed", true, "capabilities unknown")
	require.True(t, hasFailureConditions(status, "MaaSHubUnreachable", true))

	status.SetConditions(status.GetConditions()[1:])
	require.False(t, hasFailureConditions(status, "MaaSHubUnreachable", true))
}

func findWorkloadClusterCondition(
	t *testing.T, status *privatev1.WorkloadClusterStatus, conditionType string,
) *privatev1.WorkloadClusterCondition {
	t.Helper()
	for _, condition := range status.GetConditions() {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	require.FailNow(t, "condition %q not found", conditionType)
	return nil
}

func TestReconcileStopsWatchingUnmanagedHub(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "hub",
			Namespace:   "osac",
			Finalizers:  []string{maasHubObserverFinalizer},
			Annotations: map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged},
		},
		Spec: v1alpha1.WorkloadClusterSpec{ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub}},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()

	watchContext, cancel := context.WithCancel(context.Background())
	r := &MaaSWorkloadClusterReconciler{
		Client:       client,
		namespace:    "osac",
		watchers:     map[string]maasHubWatcher{"hub": {cancel: cancel}},
		watchContext: watchContext,
	}
	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "hub", Namespace: "osac"}})
	require.NoError(t, err)
	require.Empty(t, result)
	require.Empty(t, r.watchers)

	select {
	case <-watchContext.Done():
	default:
		t.Fatal("unmanaged hub watcher was not stopped")
	}

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(context.Background(), types.NamespacedName{Name: "hub", Namespace: "osac"}, stored))
	require.Contains(t, stored.Finalizers, maasHubObserverFinalizer)
}

func TestReconcileIgnoresWorkloadClusterOutsideFulfillmentProjection(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "unprojected-hub", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
			Secret:       "arbitrary-secret-id",
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	r := &MaaSWorkloadClusterReconciler{
		Client: client, WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}},
		namespace: "osac",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Name: hub.Name, Namespace: hub.Namespace,
	}})
	require.NoError(t, err)

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(context.Background(), types.NamespacedName{Name: hub.Name, Namespace: hub.Namespace}, stored))
	require.Empty(t, stored.Finalizers)
}

func TestReconcileSkipsWorkloadClusterWithoutMaaSType(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	cluster := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "vmaas-registration", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeVMaaS},
		},
	}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster).Build()
	workloadClustersClient := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: workloadClustersClient, namespace: "osac",
	}

	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Name: cluster.Name, Namespace: cluster.Namespace,
	}})
	require.NoError(t, err)

	workloadClustersClient.mu.Lock()
	defer workloadClustersClient.mu.Unlock()
	require.Zero(t, workloadClustersClient.getCalls)
}

func TestReconcileRejectsMismatchedFulfillmentProjection(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "hub-id", Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub:     "source-hub-id",
			Secret:        "secret-id",
			ClusterTypes:  []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
			MaasHubConfig: &v1alpha1.MaasHubConfig{Namespace: "ai-grid"},
		},
	}
	registration := privatev1.WorkloadCluster_builder{
		Id:       hub.Name,
		Metadata: privatev1.Metadata_builder{Name: "hub", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: "different-source-hub-id"}.Build(),
			Secret:       privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
			MaasHubConfig: privatev1.MaasHubConfig_builder{
				Namespace: "ai-grid",
			}.Build(),
		}.Build(),
	}.Build()
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	workloadClustersClient := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{registration.GetId(): registration},
	}
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: workloadClustersClient, namespace: "osac",
	}

	_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Name: hub.Name, Namespace: hub.Namespace,
	}})
	require.NoError(t, err)

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Name: hub.Name, Namespace: hub.Namespace}, stored))
	require.Empty(t, stored.Finalizers)
	require.Empty(t, reconciler.watchers)
}

func TestHubOutageMarksSpokesUnavailableAndRecoveryRestartsWatcher(t *testing.T) {
	var apiAvailable atomic.Bool
	watchRequests := make(chan struct{}, 2)
	managedCluster := map[string]any{
		"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedCluster",
		"metadata": map[string]any{"name": "spoke-cluster"},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined",
			"message": "ManagedCluster is available.",
		}}},
	}
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/cluster.open-cluster-management.io/v1/managedclusters" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("watch") == "true" {
			select {
			case watchRequests <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			encoder := json.NewEncoder(w)
			_ = encoder.Encode(map[string]any{"type": "ADDED", "object": managedCluster})
			_ = encoder.Encode(map[string]any{"type": "BOOKMARK", "object": map[string]any{
				"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedCluster",
				"metadata": map[string]any{
					"resourceVersion": "1",
					"annotations":     map[string]string{"k8s.io/initial-events-end": "true"},
				},
			}})
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-r.Context().Done()
			return
		}
		if !apiAvailable.Load() {
			http.Error(w, "MaaS API unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedClusterList",
			"metadata": map[string]string{"resourceVersion": "1"}, "items": []any{managedCluster},
		})
	}))

	kubeconfig, err := clientcmd.Write(clientcmdapi.Config{
		Clusters:       map[string]*clientcmdapi.Cluster{"maas": {Server: apiServer.URL}},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"maas": {}},
		Contexts:       map[string]*clientcmdapi.Context{"maas": {Cluster: "maas", AuthInfo: "maas"}},
		CurrentContext: "maas",
	})
	require.NoError(t, err)

	hubRegistration := privatev1.WorkloadCluster_builder{
		Id: "hub-id",
		Metadata: privatev1.Metadata_builder{
			Name: "hub", Tenant: sharedTenant,
		}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:     privatev1.HubLocalReference_builder{Id: "source-hub-id"}.Build(),
			Secret:        privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
			MaasHubConfig: privatev1.MaasHubConfig_builder{Namespace: "ai-grid"}.Build(),
		}.Build(),
	}.Build()
	managedClusterName := "spoke-cluster"
	spokeRegistration := privatev1.WorkloadCluster_builder{
		Id:       "spoke-id",
		Metadata: privatev1.Metadata_builder{Name: "spoke", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub:            privatev1.WorkloadClusterLocalReference_builder{Id: hubRegistration.GetId()}.Build(),
				ManagedClusterName: &managedClusterName,
			}.Build(),
		}.Build(),
	}.Build()
	workloadClusters := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{
			hubRegistration.GetId():   hubRegistration,
			spokeRegistration.GetId(): spokeRegistration,
		},
	}
	secrets := &maasTestSecretsClient{secret: privatev1.Secret_builder{
		Metadata: privatev1.Metadata_builder{Version: 1}.Build(),
		Data:     map[string][]byte{"kubeconfig": kubeconfig},
	}.Build()}

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:       hubRegistration.GetId(),
			Namespace:  "osac",
			Finalizers: []string{maasHubObserverFinalizer},
		},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub:     "source-hub-id",
			ClusterTypes:  []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
			Secret:        "secret-id",
			MaasHubConfig: &v1alpha1.MaasHubConfig{Namespace: "ai-grid"},
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	watchContext, stopWatchers := context.WithCancel(context.Background())
	r := &MaaSWorkloadClusterReconciler{
		Client:                 client,
		SecretsClient:          secrets,
		WorkloadClustersClient: workloadClusters,
		namespace:              "osac",
		watchContext:           watchContext,
		stopWatchers:           stopWatchers,
		watchers:               make(map[string]maasHubWatcher),
	}
	t.Cleanup(func() {
		stopWatchers()
		apiServer.Close()
	})

	request := ctrl.Request{NamespacedName: types.NamespacedName{Name: hub.Name, Namespace: hub.Namespace}}
	apiAvailable.Store(true)
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, watchRequests)
	require.Contains(t, r.watchers, hub.Name)
	require.Equal(t, "True", maasTestConditionStatus(t, workloadClusters, hubRegistration.GetId(), "Available"))
	require.Eventually(t, func() bool {
		return maasTestConditionStatus(t, workloadClusters, spokeRegistration.GetId(), "Available") == "True"
	}, 5*time.Second, 10*time.Millisecond, "informer should observe the existing spoke")

	apiAvailable.Store(false)
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	require.NotContains(t, r.watchers, hub.Name)
	require.Equal(t, "False", maasTestConditionStatus(t, workloadClusters, hubRegistration.GetId(), "Available"))
	require.Equal(t, "True", maasTestConditionStatus(t, workloadClusters, hubRegistration.GetId(), "Unreachable"))
	require.Equal(t, "False", maasTestConditionStatus(t, workloadClusters, spokeRegistration.GetId(), "Available"))
	require.Equal(t, "True", maasTestConditionStatus(t, workloadClusters, spokeRegistration.GetId(), "Unreachable"))

	apiAvailable.Store(true)
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, watchRequests)
	require.Contains(t, r.watchers, hub.Name)
	require.Equal(t, "True", maasTestConditionStatus(t, workloadClusters, hubRegistration.GetId(), "Available"))
	require.Equal(t, "False", maasTestConditionStatus(t, workloadClusters, hubRegistration.GetId(), "Unreachable"))
	require.Eventually(t, func() bool {
		return maasTestConditionStatus(t, workloadClusters, spokeRegistration.GetId(), "Available") == "True" &&
			maasTestConditionStatus(t, workloadClusters, spokeRegistration.GetId(), "Unreachable") == "False"
	}, 5*time.Second, 10*time.Millisecond, "informer should restore the spoke observation after hub recovery")
}

type maasTestSecretsClient struct {
	privatev1.SecretsClient
	secret *privatev1.Secret
}

func (c *maasTestSecretsClient) Get(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	return privatev1.SecretsGetResponse_builder{Object: proto.Clone(c.secret).(*privatev1.Secret)}.Build(), nil
}

type maasTestWorkloadClustersClient struct {
	privatev1.WorkloadClustersClient
	mu            sync.Mutex
	registrations map[string]*privatev1.WorkloadCluster
	updateErr     error
	getCalls      int
	signalCalls   int
}

func (c *maasTestWorkloadClustersClient) Get(_ context.Context, request *privatev1.WorkloadClustersGetRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersGetResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	registration := c.registrations[request.GetId()]
	if registration == nil {
		return nil, grpcstatus.Error(codes.NotFound, fmt.Sprintf("WorkloadCluster %q not found", request.GetId()))
	}
	return privatev1.WorkloadClustersGetResponse_builder{Object: proto.Clone(registration).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) List(context.Context, *privatev1.WorkloadClustersListRequest, ...grpc.CallOption) (*privatev1.WorkloadClustersListResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	items := make([]*privatev1.WorkloadCluster, 0, len(c.registrations))
	for _, registration := range c.registrations {
		if registration.GetSpec().GetMaasSpokeConfig() != nil {
			items = append(items, proto.Clone(registration).(*privatev1.WorkloadCluster))
		}
	}
	return privatev1.WorkloadClustersListResponse_builder{Items: items, Size: int32(len(items)), Total: int32(len(items))}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Update(_ context.Context, request *privatev1.WorkloadClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersUpdateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.updateErr != nil {
		return nil, c.updateErr
	}
	updated := proto.Clone(request.GetObject()).(*privatev1.WorkloadCluster)
	c.registrations[updated.GetId()] = updated
	return privatev1.WorkloadClustersUpdateResponse_builder{Object: proto.Clone(updated).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Signal(context.Context, *privatev1.WorkloadClustersSignalRequest, ...grpc.CallOption) (*privatev1.WorkloadClustersSignalResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signalCalls++
	return privatev1.WorkloadClustersSignalResponse_builder{}.Build(), nil
}

func TestUpdateWorkloadClusterSignalsUpdatedRegistration(t *testing.T) {
	current := privatev1.WorkloadCluster_builder{
		Id:       "registration-id",
		Metadata: privatev1.Metadata_builder{Name: "registration", Tenant: sharedTenant}.Build(),
	}.Build()
	updated := proto.Clone(current).(*privatev1.WorkloadCluster)
	updated.GetMetadata().SetLabels(map[string]string{"ai-grid/role": "inference"})
	client := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{current.GetId(): current},
	}
	reconciler := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}

	err := reconciler.updateWorkloadCluster(context.Background(), current, updated, []string{"metadata.labels"})
	require.NoError(t, err)

	client.mu.Lock()
	defer client.mu.Unlock()
	require.Equal(t, 1, client.signalCalls)
}

func TestUpdateWorkloadClusterDoesNotSignalWhenUnchanged(t *testing.T) {
	current := privatev1.WorkloadCluster_builder{Id: "registration-id"}.Build()
	client := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
	reconciler := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}

	err := reconciler.updateWorkloadCluster(context.Background(), current, proto.Clone(current).(*privatev1.WorkloadCluster), nil)
	require.NoError(t, err)

	client.mu.Lock()
	defer client.mu.Unlock()
	require.Zero(t, client.signalCalls)
}

func TestUpdateWorkloadClusterDoesNotSignalWhenUpdateFails(t *testing.T) {
	current := privatev1.WorkloadCluster_builder{Id: "registration-id"}.Build()
	updated := proto.Clone(current).(*privatev1.WorkloadCluster)
	updated.SetMetadata(privatev1.Metadata_builder{Labels: map[string]string{"ai-grid/role": "inference"}}.Build())
	expectedErr := fmt.Errorf("update failed")
	client := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{},
		updateErr:     expectedErr,
	}
	reconciler := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}

	err := reconciler.updateWorkloadCluster(context.Background(), current, updated, []string{"metadata.labels"})
	require.ErrorIs(t, err, expectedErr)

	client.mu.Lock()
	defer client.mu.Unlock()
	require.Zero(t, client.signalCalls)
}

func maasTestConditionStatus(t *testing.T, client *maasTestWorkloadClustersClient, id, conditionType string) string {
	t.Helper()
	response, err := client.Get(context.Background(), privatev1.WorkloadClustersGetRequest_builder{Id: id}.Build())
	require.NoError(t, err)
	for _, condition := range response.GetObject().GetStatus().GetConditions() {
		if condition.GetType() == conditionType {
			return condition.GetStatus()
		}
	}
	return ""
}

func waitForMaaSWatch(t *testing.T, watchRequests <-chan struct{}) {
	t.Helper()
	select {
	case <-watchRequests:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the MaaS ManagedCluster informer to start watching")
	}
}
