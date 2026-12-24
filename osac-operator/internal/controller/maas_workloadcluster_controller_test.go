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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clientfeatures "k8s.io/client-go/features"
	clientfeaturestesting "k8s.io/client-go/features/testing"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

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
						MaasHub:        privatev1.WorkloadClusterLocalReference_builder{Id: test.hubID}.Build(),
						ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Name: &test.managedClusterName}.Build(),
					}.Build(),
				}.Build(),
			}.Build()
			require.Equal(t, test.want, matchesManagedClusterSpoke(registration, "hub-1", test.observedName))
		})
	}
}

func TestAutoDiscoveredSpokeUsesRegistrationNameWhenManagedClusterNameIsUnset(t *testing.T) {
	registration := testMaaSSpokeRegistration("registration-id", "")
	registration.GetMetadata().SetName("discovered-site")
	registration.GetSpec().GetMaasSpokeConfig().SetAutoDiscovered(true)
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetLabels(map[string]string{aiGridEnabledLabel: "true"})

	require.Equal(t, "discovered-site", effectiveManagedClusterName(registration))
}

func TestWorkloadClusterMatchesRegistrationRequiresProjectedMaaSConfig(t *testing.T) {
	newPair := func() (*v1alpha1.WorkloadCluster, *privatev1.WorkloadCluster) {
		registration := testMaaSSpokeRegistration("spoke-id", "")
		managed := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
		managed.SetName("site-a")
		managed.SetAnnotations(map[string]string{"ai-grid/site-name": "west"})
		managed.SetHubAcceptsClient(true)
		projected := testProjectedSpoke(registration.GetId(), "")
		projectedManaged := projected.Spec.MaasSpokeConfig.ManagedCluster
		projectedManaged.Name = managed.GetName()
		projectedManaged.Annotations = map[string]string{"ai-grid/site-name": "west"}
		projectedManaged.HubAcceptsClient = ptr.To(managed.GetHubAcceptsClient())
		return projected, registration
	}

	projected, registration := newPair()
	require.True(t, workloadClusterMatchesRegistration(projected, registration))

	t.Run("legacy projection missing nested name", func(t *testing.T) {
		projected, registration := newPair()
		projected.Spec.MaasSpokeConfig.ManagedCluster.Name = ""
		require.False(t, workloadClusterMatchesRegistration(projected, registration))
	})
	t.Run("registration-name default is explicit for pre-identity acceptance", func(t *testing.T) {
		registration := testMaaSSpokeRegistration("spoke-id", "")
		registration.GetMetadata().SetName("site-a")
		registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
		projected := testProjectedSpoke("spoke-id", "")
		projected.Spec.MaasSpokeConfig.ManagedCluster.Name = "site-a"
		projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
		require.Equal(t, registration.GetMetadata().GetName(), projected.Spec.MaasSpokeConfig.ManagedCluster.Name)
		require.True(t, workloadClusterMatchesRegistration(projected, registration))
	})
	t.Run("annotation change", func(t *testing.T) {
		projected, registration := newPair()
		registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetAnnotations(map[string]string{"ai-grid/site-name": "east"})
		require.False(t, workloadClusterMatchesRegistration(projected, registration))
	})
	t.Run("acceptance change", func(t *testing.T) {
		projected, registration := newPair()
		registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(false)
		require.False(t, workloadClusterMatchesRegistration(projected, registration))
	})
	t.Run("absent acceptance differs from explicit false", func(t *testing.T) {
		projected, registration := newPair()
		projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = nil
		registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(false)
		require.False(t, workloadClusterMatchesRegistration(projected, registration))
	})
}

func TestManagedClusterAvailability(t *testing.T) {
	for _, tc := range []struct{ reported, want, reason string }{
		{"True", "True", "ManagedClusterAvailable"},
		{"False", "False", "ACMReason"},
		{"Unknown", "Unknown", "ACMReason"},
		{"invalid", "Unknown", "ManagedClusterConditionsMalformed"},
		{"", "Unknown", "ManagedClusterConditionsMalformed"},
	} {
		condition := map[string]any{"type": "ManagedClusterConditionAvailable", "reason": "ACMReason", "message": "ACM message"}
		if tc.reported != "" {
			condition["status"] = tc.reported
		}
		object := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": []any{condition}}}}
		status, reason, message := managedClusterAvailability(object)
		require.Equal(t, tc.want, status)
		require.Equal(t, tc.reason, reason)
		if tc.reported == tc.want {
			require.Equal(t, "ACM message", message)
		}
	}
}

func TestManagedClusterAcceptanceRequiresHubAcceptedCondition(t *testing.T) {
	for _, test := range []struct {
		name       string
		conditions []any
		accepted   bool
		reason     string
	}{
		{name: "accepted", conditions: []any{map[string]any{"type": "HubAcceptedManagedCluster", "status": "True"}}, accepted: true, reason: "HubAccepted"},
		{name: "denied", conditions: []any{map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminDenied"}}, reason: "HubClusterAdminDenied"},
		{name: "missing", conditions: []any{map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True"}}, reason: "ManagedClusterAcceptanceMissing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			managedCluster := &unstructured.Unstructured{Object: map[string]any{
				"status": map[string]any{"conditions": test.conditions},
			}}
			accepted, reason, _ := managedClusterAcceptance(managedCluster)
			require.Equal(t, test.accepted, accepted)
			require.Equal(t, test.reason, reason)
		})
	}
}

func TestManagedClusterIdentityReadsIDClaim(t *testing.T) {
	for _, test := range []struct {
		name   string
		claims []any
		want   string
		found  bool
	}{
		{name: "id claim", claims: []any{map[string]any{"name": "id.k8s.io", "value": "cluster-identity-1"}}, want: "cluster-identity-1", found: true},
		{name: "other claim", claims: []any{map[string]any{"name": "product.example/id", "value": "not-the-id"}}},
		{name: "empty id claim", claims: []any{map[string]any{"name": "id.k8s.io", "value": ""}}},
		{name: "missing claims"},
	} {
		t.Run(test.name, func(t *testing.T) {
			object := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"clusterClaims": test.claims}}}
			if test.name == "missing claims" {
				object.Object["status"] = map[string]any{}
			}
			identity, found := managedClusterIdentity(object)
			require.Equal(t, test.want, identity)
			require.Equal(t, test.found, found)
		})
	}
}

type maaSGPUSearchStub struct {
	clusters []string
	result   *privatev1.MaasGPUInventory
	err      error
	onQuery  func(string)
	trustID  [sha256.Size]byte
}

func (s *maaSGPUSearchStub) SearchGPUs(_ context.Context, cluster string) (*privatev1.MaasGPUInventory, error) {
	s.clusters = append(s.clusters, cluster)
	if s.onQuery != nil {
		s.onQuery(cluster)
	}
	return s.result, s.err
}

func (s *maaSGPUSearchStub) SearchTrustID() [sha256.Size]byte { return s.trustID }

type blockedMaaSGPUSearch struct {
	mu       sync.Mutex
	clusters []string
	value    *privatev1.MaasGPUInventory
	entered  chan struct{}
	release  <-chan struct{}
	inFlight bool
	once     sync.Once
}

func (s *blockedMaaSGPUSearch) SearchGPUs(ctx context.Context, cluster string) (*privatev1.MaasGPUInventory, error) {
	s.mu.Lock()
	s.clusters = append(s.clusters, cluster)
	s.mu.Unlock()
	if cluster != "slow-search" {
		return nil, nil
	}
	s.mu.Lock()
	s.inFlight = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight = false
		s.mu.Unlock()
	}()
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	value := privatev1.MaasGPUInventory_builder{Total: 1}.Build()
	s.value = value
	s.mu.Unlock()
	return value, nil
}

func (s *blockedMaaSGPUSearch) requestInFlight() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight
}

func (s *blockedMaaSGPUSearch) SearchTrustID() [sha256.Size]byte { return [sha256.Size]byte{} }

func (s *blockedMaaSGPUSearch) lastQuery() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.clusters) - 1; i >= 0; i-- {
		if s.clusters[i] == "slow-search" {
			return s.clusters[i]
		}
	}
	return ""
}

func TestMaaSGPUSearchWorkerDoesNotPublishInventoryAfterIdentityChanges(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "spoke", identity: "identity-a"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "spoke", "spoke")
	remote := maasSearchRemote(managedCluster,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	search := &maaSGPUSearchStub{
		result: privatev1.MaasGPUInventory_builder{Total: 1}.Build(),
		onQuery: func(string) {
			current, err := remote.Resource(managedClusterGVR).Get(t.Context(), key.cluster, metav1.GetOptions{})
			if err != nil {
				t.Errorf("get ManagedCluster during Search: %v", err)
				return
			}
			claims := []any{map[string]any{"name": managedClusterIdentityClaim, "value": "identity-b"}}
			if err := unstructured.SetNestedSlice(current.Object, claims, "status", "clusterClaims"); err != nil {
				t.Errorf("set replacement identity: %v", err)
				return
			}
			if _, err := remote.Resource(managedClusterGVR).Update(t.Context(), current, metav1.UpdateOptions{}); err != nil {
				t.Errorf("update replacement ManagedCluster: %v", err)
			}
		},
	}
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	observedQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: searchQueue, done: make(chan maasGPUSearchKey, 1), after: make(chan time.Duration, 1),
	}
	workerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		searchQueue.ShutDown()
		select {
		case <-workerDone:
		case <-time.After(maasTestWatchdog(t)):
			t.Error("Search worker did not stop during test cleanup")
		}
	})
	go func() {
		defer close(workerDone)
		(&MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}).runMaaSGPUSearchQueue(
			watchCtx, "hub", types.UID("hub-uid"), remote, "https://search.example/searchapi/graphql", search, observedQueue,
		)
	}()
	searchQueue.Add(key)
	select {
	case <-observedQueue.done:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search worker did not finish the replaced ManagedCluster request")
	}
	require.Equal(t, []string{"spoke"}, search.clusters)
	require.Nil(t, getWorkloadClusterForTest(t, client, key.registrationID).Status.MaaSSpokeStatus.ManagedCluster.GPUs,
		"unverified inventory must not be published under the previous identity")
	assertNoMaaSSearchRetry(t, observedQueue)
}

func TestMaaSGPUSearchWorkerChecksRouteBeforeSendingCredentials(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "spoke", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "spoke", "spoke")
	remote := maasSearchRemote(managedCluster,
		maasSearchRoute("other-service", maasSearchServiceName, "search.example"),
	)
	search := &maaSGPUSearchStub{}
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	observedQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: searchQueue, done: make(chan maasGPUSearchKey, 1),
		after: make(chan time.Duration, 1), recordOnlyAfter: true,
	}
	workerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		searchQueue.ShutDown()
		select {
		case <-workerDone:
		case <-time.After(maasTestWatchdog(t)):
			t.Error("Search worker did not stop")
		}
	})
	go func() {
		defer close(workerDone)
		(&MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}).runMaaSGPUSearchQueue(
			watchCtx, "hub", types.UID("hub-uid"), remote, "https://search.example/searchapi/graphql", search, observedQueue,
		)
	}()
	searchQueue.Add(key)
	select {
	case delay := <-observedQueue.after:
		require.Equal(t, maasGPURefreshInterval, delay)
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("invalid Route did not schedule the next periodic Search")
	}
	require.Empty(t, search.clusters, "credentials must not be sent when the discovered Route is invalid")
	routeLists := 0
	for _, action := range remote.Actions() {
		if action.GetVerb() == "list" && action.GetResource().Resource == maasSearchRouteGVR.Resource {
			routeLists++
		}
	}
	require.Equal(t, 1, routeLists)
}

func TestMaaSSpokeObservationIncludesOptionalGPUInventory(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	managedCluster := testIdentityManagedCluster("identity", map[string]any{"owner": "acm"})
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), "identity")
	inventory := privatev1.MaasGPUInventory_builder{
		Total: 2, NodeCount: 1,
		Nodes: []*privatev1.MaasGPUNode{privatev1.MaasGPUNode_builder{Name: "gpu-node", Count: 2}.Build()},
	}.Build()
	projected := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	projected.Status.MaaSSpokeStatus.ManagedCluster.GPUs = kubernetesMaaSGPUs(inventory)
	require.NoError(t, kubeClient.Status().Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	_, _, err := reconciler.updateRegistrationObservationWithSearch(
		t.Context(), testObservationHub(), registration, remote, managedCluster, ptr.To("Compliant"), &maaSGPUSearchStub{},
	)
	require.NoError(t, err)
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), clnt.ObjectKey{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, int32(2), stored.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total)
	require.Equal(t, "gpu-node", stored.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Nodes[0].Name)
	_, _, err = reconciler.updateRegistrationObservationWithSearch(
		t.Context(), testObservationHub(), registration, remote, managedCluster, nil, nil,
	)
	require.NoError(t, err)
	require.NoError(t, kubeClient.Get(t.Context(), clnt.ObjectKey{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Nil(t, stored.Status.MaaSSpokeStatus.ManagedCluster.GPUs,
		"a ManagedCluster observation without Search must clear inventory from a disabled Search source")
}

func TestAcceptedSpokeSchedulesPeriodicSearchAfterObservation(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	remote := maasSearchRemote(managedCluster)
	hub := getWorkloadClusterForTest(t, client, "hub")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	projected.Status.MaaSSpokeStatus.ManagedCluster.State = ""
	require.NoError(t, client.Status().Update(t.Context(), projected))
	baseQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	defer baseQueue.ShutDown()
	statusWrittenBeforeSchedule := false
	searchQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: baseQueue, after: make(chan time.Duration, 1), recordOnlyAfter: true,
		onAddAfter: func(maasGPUSearchKey, time.Duration) {
			stored := &v1alpha1.WorkloadCluster{}
			if err := client.Get(t.Context(), clnt.ObjectKey{Namespace: "osac", Name: key.registrationID}, stored); err != nil {
				t.Errorf("read projection from Search scheduling callback: %v", err)
				return
			}
			statusWrittenBeforeSchedule = stored.Status.MaaSSpokeStatus != nil &&
				stored.Status.MaaSSpokeStatus.ManagedCluster != nil && stored.Status.MaaSSpokeStatus.ManagedCluster.State != ""
		},
	}
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}
	search := &maaSGPUSearchStub{}

	_, _, _, err := reconciler.reconcileSpokeWithSearch(
		t.Context(), hub, remote, key.cluster, nil, search, searchQueue,
	)
	require.NoError(t, err)
	require.Empty(t, baseQueue.Len(), "ManagedCluster events schedule Search at the polling interval")
	projected = getWorkloadClusterForTest(t, client, key.registrationID)
	require.NotEmpty(t, projected.Status.Conditions,
		"the Search refresh is scheduled only after the spoke observation has been written")
	require.True(t, statusWrittenBeforeSchedule,
		"the AddAfter callback must observe the persisted spoke status")
	select {
	case delay := <-searchQueue.after:
		require.Equal(t, maasGPURefreshInterval, delay)
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("accepted spoke did not schedule its periodic Search")
	}
	require.Empty(t, search.clusters, "the reconciler queues Search; its worker performs the request")
}

func TestAcceptedSpokeDoesNotScheduleSearchWhenStatusWriteFails(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	remote := maasSearchRemote(managedCluster)
	hub := getWorkloadClusterForTest(t, client, "hub")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	failingClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub, projected).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(context.Context, clnt.Client, string, clnt.Object, clnt.Patch, ...clnt.SubResourcePatchOption) error {
				return errors.New("injected status write failure")
			},
		}).Build()
	baseQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	defer baseQueue.ShutDown()
	searchQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: baseQueue, after: make(chan time.Duration, 1), recordOnlyAfter: true,
	}
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: failingClient, WorkloadClustersClient: workloadClusters, namespace: "osac",
	}

	_, _, _, err := reconciler.reconcileSpokeWithSearch(
		t.Context(), hub, remote, key.cluster, nil, &maaSGPUSearchStub{}, searchQueue,
	)
	require.ErrorContains(t, err, "injected status write failure")
	require.Empty(t, baseQueue.Len())
	select {
	case delay := <-searchQueue.after:
		t.Fatalf("failed status write scheduled Search after %s", delay)
	default:
	}
}

func TestPartialAnnotationPatchReportsRetainedLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetAnnotations(map[string]string{"ai-grid/site-name": "west"})
	managedCluster := testIdentityManagedCluster("identity", map[string]any{
		"ai-grid/enabled": "false", "ai-grid/role": "inference", "location": "west",
	})
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		partial := managedCluster.DeepCopy()
		partial.SetLabels(registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().GetLabels())
		return true, partial, nil
	})
	kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), "identity")
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
	projected.Spec.MaasSpokeConfig.ManagedCluster.Annotations = map[string]string{"ai-grid/site-name": "west"}
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.Error(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Equal(t, metav1.ConditionTrue,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), labelsReconciledCondition).Status,
		"annotation failure must not mark already-matching labels unreconciled")
	managedClusterCondition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "ManagedClusterReconciled")
	require.Equal(t, metav1.ConditionFalse, managedClusterCondition.Status)
	require.Equal(t, "ManagedClusterConfigurationFailed", managedClusterCondition.Reason)
	stored := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	require.True(t, stored.Status.MaaSSpokeStatus.ManagedCluster.AIGridMember)
	require.Equal(t, "inference", stored.Status.MaaSSpokeStatus.ManagedCluster.Role)
	require.Equal(t, "west", stored.Status.MaaSSpokeStatus.ManagedCluster.LocationLabel,
		"status should report normalized label values from the partial patch response")
}

func TestUpdateRegistrationObservationDoesNotPinIdentityForStaleProjection(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("observed-identity", nil)
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	projected := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	projected.Spec.MaasSpokeConfig.ManagedCluster.Name = "different-managed-cluster"
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)
	require.ErrorContains(t, err, "changed during observation")
	require.Empty(t, remote.Actions(), "stale projected configuration must not trigger ManagedCluster writes")
	require.Empty(t, observedManagedClusterIdentity(getWorkloadClusterForTest(t, kubeClient, registration.GetId()).Status),
		"a stale registration must not pin the observed ManagedCluster identity")
}

func TestUpdateRegistrationObservationUsesLiveProjectionSnapshot(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	liveProjection := testProjectedSpokeForRegistration(t, registration, "identity")
	liveProjection.ResourceVersion = "2"
	cachedProjection := liveProjection.DeepCopy()
	cachedProjection.ResourceVersion = "1"

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).
		WithObjects(liveProjection, testObservationHub()).Build()
	staleClient := staleWorkloadClusterGetClient{
		Client: client, key: clnt.ObjectKeyFromObject(liveProjection), object: cachedProjection,
	}
	managedCluster := testIdentityManagedCluster("identity", nil)
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: staleClient, projectionReader: client, namespace: "osac",
	}

	err := reconciler.updateRegistrationObservation(
		t.Context(), testObservationHub(), registration, remote, managedCluster,
	)

	require.NoError(t, err, "cache lag in ResourceVersion must not look like a concurrent projection edit")
	updated, err := remote.Resource(managedClusterGVR).Get(t.Context(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "true", updated.GetLabels()[aiGridEnabledLabel])
}

type staleWorkloadClusterGetClient struct {
	clnt.Client
	key    clnt.ObjectKey
	object *v1alpha1.WorkloadCluster
}

func (c staleWorkloadClusterGetClient) Get(
	ctx context.Context, key clnt.ObjectKey, object clnt.Object, options ...clnt.GetOption,
) error {
	if key == c.key {
		workloadCluster, ok := object.(*v1alpha1.WorkloadCluster)
		if !ok {
			return fmt.Errorf("unexpected object type %T", object)
		}
		*workloadCluster = *c.object.DeepCopy()
		return nil
	}
	return c.Client.Get(ctx, key, object, options...)
}

func TestDiscoveryLeavesAnnotationsUnmanagedWhenCoordinatesAreInvalid(t *testing.T) {
	observed := map[string]string{
		"ai-grid/site-name": "north", maasLatitudeAnnotation: "north", maasLongitudeAnnotation: "-74.0",
	}
	got := desiredManagedClusterAnnotationsFromObserved(observed)
	require.Empty(t, got, "invalid coordinates must not become desired annotations on discovery")
	require.Empty(t, managedClusterAnnotationsPatch(observed, got),
		"leaving annotations unmanaged must not remove values already on ACM")
	require.NotEmpty(t, managedClusterObservedLocation(observed, "", "").Problem,
		"the status builder reports the invalid location separately")

	valid := map[string]string{"ai-grid/site-name": "north", maasLatitudeAnnotation: "40.7", maasLongitudeAnnotation: "-74.0"}
	require.Equal(t, valid, desiredManagedClusterAnnotationsFromObserved(valid),
		"discovery copies valid MaaS annotations")
}

func TestUpdateRegistrationObservationBindsIdentityAndAppliesDesiredLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetAnnotations(map[string]string{
		"ai-grid/site-name": "west", "ai-grid/latitude": "40.7", "ai-grid/longitude": "-74.0",
	})
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(false)
	managedCluster := testIdentityManagedCluster("cluster-identity-1", map[string]any{"owner": "acm"})
	managedCluster.SetAnnotations(map[string]string{"owner": "acm", "ai-grid/old": "remove"})
	created := metav1.NewTime(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	managedCluster.SetCreationTimestamp(created)
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"name": managedClusterIdentityClaim, "value": "cluster-identity-1"},
		map[string]any{"name": "region.open-cluster-management.io", "value": "us-east-2"},
	}, "status", "clusterClaims"))
	conditions, _, err := unstructured.NestedSlice(managedCluster.Object, "status", "conditions")
	require.NoError(t, err)
	conditions = append(conditions, map[string]any{"type": "ManagedClusterJoined", "status": "True", "reason": "Joined"})
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, conditions, "status", "conditions"))
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, true, "spec", "hubAcceptsClient"))
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, "v1.34.9", "status", "version", "kubernetes"))
	require.NoError(t, unstructured.SetNestedMap(managedCluster.Object, map[string]any{"cpu": "8", "nvidia.com/gpu": "2"}, "status", "capacity"))
	require.NoError(t, unstructured.SetNestedMap(managedCluster.Object, map[string]any{"cpu": "7", "nvidia.com/gpu": "2"}, "status", "allocatable"))
	managedCluster.SetResourceVersion("7")
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	var patchBody []byte
	remote.PrependReactor("patch", "managedclusters", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patchBody = action.(k8stesting.PatchAction).GetPatch()
		return false, nil, nil
	})
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
	projected.Spec.MaasSpokeConfig.ManagedCluster.Annotations = map[string]string{
		"ai-grid/site-name": "west", "ai-grid/latitude": "40.7", "ai-grid/longitude": "-74.0",
	}
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(false)
	require.NoError(t, kubeClient.Update(context.Background(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	var patchObject map[string]any
	require.NoError(t, json.Unmarshal(patchBody, &patchObject))
	metadataPatch, found, err := unstructured.NestedMap(patchObject, "metadata")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "7", metadataPatch["resourceVersion"], "label changes are bound to the identity-checked ManagedCluster version")
	require.Equal(t, map[string]any{
		"ai-grid/old": nil, "ai-grid/site-name": "west", "ai-grid/latitude": "40.7", "ai-grid/longitude": "-74.0",
	}, metadataPatch["annotations"])
	require.Equal(t, map[string]any{"hubAcceptsClient": false}, patchObject["spec"])
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "cluster-identity-1", observedManagedClusterIdentity(stored.Status))
	observed := stored.Status.MaaSSpokeStatus.ManagedCluster
	require.Equal(t, "cluster-identity-1", observed.Identity)
	require.True(t, observed.AIGridMember)
	require.Equal(t, "inference", observed.Role)
	require.Equal(t, "west", observed.LocationLabel)
	require.Equal(t, "v1.34.9", observed.KubernetesVersion)
	require.True(t, observed.CreationTimestamp.Equal(&created))
	require.Equal(t, map[string]string{"cpu": "8", "nvidia.com/gpu": "2"}, observed.Capacity)
	require.Equal(t, "READY", observed.State)
	require.Equal(t, "west", observed.Location.SiteName)
	require.Equal(t, "ANNOTATIONS", observed.Location.Source)
	require.Equal(t, "us-east-2", observed.Location.Region)
	require.NotNil(t, observed.Location.Latitude)
	require.NotNil(t, observed.Location.Longitude)
	require.Equal(t, 40.7, *observed.Location.Latitude)
	require.Equal(t, -74.0, *observed.Location.Longitude)
	require.Empty(t, observed.Location.Problem)
	require.Equal(t, "True", string(projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status))
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	}, updated.GetLabels())
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/site-name": "west", "ai-grid/latitude": "40.7", "ai-grid/longitude": "-74.0",
	}, updated.GetAnnotations())
	acceptsClient, found, err := unstructured.NestedBool(updated.Object, "spec", "hubAcceptsClient")
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, acceptsClient)
	// A subsequent observation with the same claim remains normal even if Fulfillment feedback
	// has not populated the registration status yet; the projected CR carries the first identity.
	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, updated))
	require.Equal(t, "True", string(projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status))
}

func TestSpokeRetriesWhenProjectionHasNewerDesiredLabels(t *testing.T) {
	reg := testMaaSSpokeRegistration("spoke", "id")
	kube := projectedSpokeTestClientWithIdentity(t, reg.GetId(), "id")
	cr := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kube.Get(t.Context(), clnt.ObjectKey{Namespace: "osac", Name: reg.GetId()}, cr))
	cr.Spec.MaasSpokeConfig.ManagedCluster.Labels["location"] = "east"
	require.NoError(t, kube.Update(t.Context(), cr))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: cr.Namespace}
	err := r.updateRegistrationObservation(t.Context(), testObservationHub(), reg, remote, testIdentityManagedCluster("id", nil))
	require.ErrorContains(t, err, "changed during observation")
	require.Empty(t, remote.Actions())
	require.NoError(t, kube.Get(t.Context(), clnt.ObjectKeyFromObject(cr), cr))
	require.Empty(t, cr.Status.Conditions)
}

func TestAcceptedSpokeWithoutManagedClusterConfigLeavesLabelsUnmanaged(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	registration.GetSpec().GetMaasSpokeConfig().SetManagedCluster(nil)
	managedCluster := testIdentityManagedCluster("identity", map[string]any{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(
		t.Context(), testObservationHub(), registration, remote, managedCluster,
	))

	require.Empty(t, remote.Actions(), "without a desired managed_cluster configuration, the operator must not patch ACM labels")
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	}, managedCluster.GetLabels())
	for _, conditionType := range []string{labelsReconciledCondition, managedClusterReconciledCondition} {
		condition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), conditionType)
		require.Equal(t, metav1.ConditionUnknown, condition.Status)
		require.Equal(t, "ManagedClusterConfigurationUnmanaged", condition.Reason)
	}
}

func TestUnmanagedHubPreventsPatchingRegisteredSpoke(t *testing.T) {
	reg := testMaaSSpokeRegistration("spoke-id", "identity")
	client := projectedSpokeTestClientWithIdentity(t, reg.GetId(), "identity")
	hub := testObservationHub()
	current := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(hub), current))
	current.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
	require.NoError(t, client.Update(t.Context(), current))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	r := &MaaSWorkloadClusterReconciler{Client: client, namespace: "osac"}
	require.NoError(t, r.updateRegistrationObservation(t.Context(), hub, reg, remote, testIdentityManagedCluster("identity", nil)))
	denied := testIdentityManagedCluster("identity", nil)
	unstructured.RemoveNestedField(denied.Object, "status", "conditions")
	require.NoError(t, r.updateRegistrationObservation(t.Context(), hub, reg, remote, denied))
	_, observed := projectedMaaSTestConditionIfExists(t, client, hub.Namespace, reg.GetId(), "Available")
	require.False(t, observed)
	require.Empty(t, remote.Actions())
}

func TestSpokeOptOutPreventsRemoteLabels(t *testing.T) {
	for _, stage := range []string{"managed", "before binding", "after binding", "already bound", "already bound unaccepted", "already bound unaccepted managed"} {
		t.Run(stage, func(t *testing.T) {
			reg := testMaaSSpokeRegistration("spoke", "")
			cr := testProjectedSpoke(reg.GetId(), "")
			hub := testObservationHub()
			if stage == "already bound" || stage == "already bound unaccepted" || stage == "already bound unaccepted managed" {
				setRegisteredManagedClusterIdentity(reg.GetStatus(), "identity")
				setObservedManagedClusterIdentity(&cr.Status, "identity")
			}
			if stage == "already bound unaccepted" || stage == "already bound unaccepted managed" {
				reg.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
				cr.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
			}
			if stage == "before binding" {
				cr.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
			}
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha1.AddToScheme(scheme))
			client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, hub).WithStatusSubresource(cr).
				WithInterceptorFuncs(interceptor.Funcs{
					SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
						if err := c.SubResource(sub).Patch(ctx, obj, patch, opts...); err != nil || stage != "after binding" {
							return err
						}
						obj.SetAnnotations(map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged})
						return c.Update(ctx, obj)
					},
				}).Build()
			r := &MaaSWorkloadClusterReconciler{Client: client, projectionReader: client, namespace: cr.Namespace}
			if stage == "already bound" || stage == "already bound unaccepted" {
				// The cached object is still managed, but the API server has the opt-out.
				live := cr.DeepCopy()
				live.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
				r.projectionReader = fake.NewClientBuilder().WithScheme(scheme).WithObjects(live, hub).Build()
			}
			managedCluster := testIdentityManagedCluster("identity", map[string]any{})
			if stage == "already bound unaccepted" || stage == "already bound unaccepted managed" {
				require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
				require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
					map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
				}, "status", "conditions"))
			}
			remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
			require.NoError(t, r.updateRegistrationObservation(t.Context(), hub, reg, remote, managedCluster))
			if stage == "already bound unaccepted managed" {
				require.Len(t, remote.Actions(), 1)
				require.True(t, remote.Actions()[0].Matches("patch", "managedclusters"))
				updated, err := remote.Resource(managedClusterGVR).Get(t.Context(), managedCluster.GetName(), metav1.GetOptions{})
				require.NoError(t, err)
				accepts, found, err := unstructured.NestedBool(updated.Object, "spec", "hubAcceptsClient")
				require.NoError(t, err)
				require.True(t, found)
				require.True(t, accepts, "the matching managed projection must apply desired acceptance")
				return
			}
			if stage == "managed" {
				require.Len(t, remote.Actions(), 1)
				require.True(t, remote.Actions()[0].Matches("patch", "managedclusters"))
				return
			}
			require.Empty(t, remote.Actions())
			stored := &v1alpha1.WorkloadCluster{}
			require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(cr), stored))
			require.Empty(t, stored.Status.Conditions)
			if stage == "before binding" {
				require.Empty(t, observedManagedClusterIdentity(stored.Status))
			} else {
				require.Equal(t, "identity", observedManagedClusterIdentity(stored.Status))
			}
		})
	}
}

func TestUpdateRegistrationObservationRejectsReplacementBeforeApplyingLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	registration.GetMetadata().SetName("registered-spoke")
	registration.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: "source-hub-id"}.Build())
	registration.GetSpec().SetClusterTypes([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE})
	registration.GetSpec().GetMaasSpokeConfig().SetMaasHub(
		privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
	)
	registration.GetSpec().GetMaasSpokeConfig().SetAutoDiscovered(true)
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName("registered-spoke")
	managedCluster := testIdentityManagedCluster("replacement-identity", map[string]any{
		"owner": "replacement", "ai-grid/enabled": "false", "ai-grid/role": "ingress", "location": "east",
	})
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "original-identity")
	seedStaleSpokeObservation(t, kubeClient, registration.GetId(), "original-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "original-identity", observedManagedClusterIdentity(stored.Status))
	require.Equal(t, "ManagedClusterIdentityMismatch", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Unreachable").Status)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "ManagedClusterReconciled").Status)
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "original-identity", observedManagedClusterIdentity(stored.Status))
	require.Empty(t, stored.Status.MaaSSpokeStatus.ManagedCluster.Role)
	require.Nil(t, stored.Status.MaaSSpokeStatus.ManagedCluster.GPUs)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"owner": "replacement", "ai-grid/enabled": "false", "ai-grid/role": "ingress", "location": "east",
	}, updated.GetLabels(), "identity mismatch must not patch labels on the replacement ManagedCluster")

	original := testIdentityManagedCluster("original-identity", map[string]any{"owner": "original"})
	original, err = remote.Resource(managedClusterGVR).Update(t.Context(), original, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, original))
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
}

func TestDiscoveredSpokeWithoutRecordedIdentityDoesNotApplyLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	registration.GetSpec().GetMaasSpokeConfig().SetAutoDiscovered(true)
	managedCluster := testIdentityManagedCluster("unverified", map[string]any{"owner": "acm"})
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	client := projectedSpokeTestClientForRegistration(t, registration, "")
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Empty(t, remote.Actions())
	require.Equal(t, "ManagedClusterIdentityUnavailable", projectedMaaSTestCondition(t, client, "osac", registration.GetId(), "LabelsReconciled").Reason)
}

func TestUpdateRegistrationObservationWithoutIdentityDoesNotBindOrApplyLabels(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "acm"})
	delete(managedCluster.Object["status"].(map[string]any), "clusterClaims")
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Empty(t, observedManagedClusterIdentity(stored.Status))
	require.Equal(t, "ManagedClusterIdentityUnavailable", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "acm"}, updated.GetLabels())
}

func TestUnacceptedManagedClusterWithoutIdentityReportsHubAcceptance(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "acm"})
	unstructured.RemoveNestedField(managedCluster.Object, "status", "clusterClaims")
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	stored := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	require.Empty(t, observedManagedClusterIdentity(stored.Status))
	require.Equal(t, "HubClusterAdminPending", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, "NOT_ACCEPTED", stored.Status.MaaSSpokeStatus.ManagedCluster.State)
	for _, action := range remote.Actions() {
		require.NotEqual(t, "patch", action.GetVerb(), "a cluster without an identity claim must not receive desired configuration")
	}
}

func TestUpdateRegistrationObservationDoesNotReportUnacceptedManagedClusterAvailable(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	managedCluster := testIdentityManagedCluster("pinned-identity", map[string]any{"owner": "acm"})
	conditions, _, err := unstructured.NestedSlice(managedCluster.Object, "status", "conditions")
	require.NoError(t, err)
	conditions[0].(map[string]any)["status"] = "False"
	conditions[0].(map[string]any)["reason"] = "HubClusterAdminDenied"
	conditions[0].(map[string]any)["message"] = "Rejected by hub administrator."
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, conditions, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), "pinned-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "pinned-identity", observedManagedClusterIdentity(stored.Status))
	require.Equal(t, "HubClusterAdminDenied", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "ManagedClusterReconciled").Status)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "acm"}, updated.GetLabels())
}

func TestExplicitDeacceptanceCanBeReconciledWhileUnavailable(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(false)
	managedCluster := testIdentityManagedCluster("pinned-identity", map[string]any{
		"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminDenied"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "pinned-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Equal(t, metav1.ConditionFalse,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionTrue,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
	require.Equal(t, metav1.ConditionTrue,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "ManagedClusterReconciled").Status)
}

func TestUnacceptedManagedClusterWithoutDesiredAcceptanceCanBeReconciled(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	managedCluster := testIdentityManagedCluster("pinned-identity", map[string]any{
		"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "pinned-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Empty(t, remote.Actions(), "an omitted acceptance setting must leave ACM acceptance unmanaged")
	require.Equal(t, metav1.ConditionFalse,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionTrue,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "ManagedClusterReconciled").Status)
}

func TestUnacceptedManagedClusterWithoutIdentityPreservesPinnedObservation(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetAnnotations(map[string]string{"ai-grid/site-name": "west"})
	managedCluster := testIdentityManagedCluster("", map[string]any{
		"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	managedCluster.SetAnnotations(map[string]string{"ai-grid/site-name": "west"})
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	unstructured.RemoveNestedField(managedCluster.Object, "status", "clusterClaims")
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "pinned-identity")
	seedStaleSpokeObservation(t, kubeClient, registration.GetId(), "pinned-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(
		t.Context(), testObservationHub(), registration, remote, managedCluster,
	))

	stored := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	observed := stored.Status.MaaSSpokeStatus.ManagedCluster
	require.Equal(t, "pinned-identity", observed.Identity)
	require.Equal(t, "READY", observed.State, "the unverified replacement must not overwrite the pinned cluster observation")
	require.Equal(t, int32(1), observed.GPUs.Total)
	require.Equal(t, "HubClusterAdminPending", projectedMaaSTestCondition(
		t, kubeClient, "osac", registration.GetId(), "Available",
	).Reason)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(
		t, kubeClient, "osac", registration.GetId(), labelsReconciledCondition,
	).Status, "matching configuration on an unverified replacement is not reconciled")
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(
		t, kubeClient, "osac", registration.GetId(), managedClusterReconciledCondition,
	).Status, "matching configuration on an unverified replacement is not reconciled")
}

func TestFirstAcceptedManagedClusterIdentityPinClearsPriorObservation(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("new-identity", nil)
	client := projectedSpokeTestClientForRegistration(t, registration, "")
	projected := getWorkloadClusterForTest(t, client, registration.GetId())
	projected.Status.MaaSSpokeStatus = &v1alpha1.MaaSSpokeStatus{ManagedCluster: &v1alpha1.MaaSManagedClusterStatus{
		State: "READY", Role: "inference", GPUs: &v1alpha1.MaaSGPUInventory{Total: 2},
	}}
	projected.Status.Conditions = []v1alpha1.WorkloadClusterCondition{{
		Type: availableCondition, Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
	}}
	require.NoError(t, client.Status().Update(t.Context(), projected))
	projected = getWorkloadClusterForTest(t, client, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, namespace: "osac"}

	identity, verified, err := reconciler.prepareManagedClusterIdentity(
		t.Context(), testObservationHub(), registration, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()),
		managedCluster, nil, types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected, true,
	)

	require.NoError(t, err)
	require.True(t, verified)
	require.Equal(t, "new-identity", identity)
	stored := getWorkloadClusterForTest(t, client, registration.GetId())
	observed := stored.Status.MaaSSpokeStatus.ManagedCluster
	require.Equal(t, "new-identity", observed.Identity)
	require.Empty(t, observed.State, "the first pin must not retain an observation from an unbound cluster")
	require.Empty(t, observed.Role)
	require.Nil(t, observed.GPUs)
	require.Equal(t, "ManagedClusterAvailable", stored.Status.Conditions[0].Reason,
		"pinning the MaaS observation must preserve generic WorkloadCluster conditions")
}

func TestUnacceptedUnboundSpokeDoesNotPinManagedClusterIdentity(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("unaccepted-identity", map[string]any{"owner": "acm"})
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(managedCluster.GetName())
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "Pending"},
		map[string]any{"type": "ManagedClusterJoined", "status": "True"},
		map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	projected := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	projected.Spec.MaasSpokeConfig.ManagedCluster.Name = managedCluster.GetName()
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	stored := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	require.Empty(t, observedManagedClusterIdentity(stored.Status),
		"the identity becomes a pin only after ACM reports acceptance")
	require.Equal(t, "Pending", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), availableCondition).Reason)

	updated, err := remote.Resource(managedClusterGVR).Get(t.Context(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	conditions, _, err := unstructured.NestedSlice(updated.Object, "status", "conditions")
	require.NoError(t, err)
	conditions[0].(map[string]any)["status"] = "True"
	conditions[0].(map[string]any)["reason"] = "HubClusterAdminAccepted"
	require.NoError(t, unstructured.SetNestedSlice(updated.Object, conditions, "status", "conditions"))
	updated, err = remote.Resource(managedClusterGVR).Update(t.Context(), updated, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, updated))
	require.Equal(t, "unaccepted-identity", observedManagedClusterIdentity(
		getWorkloadClusterForTest(t, kubeClient, registration.GetId()).Status))
}

func TestUnacceptedSpokeWithoutManagedClusterConfigReportsUnmanaged(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("unaccepted-identity", map[string]any{"owner": "acm"})
	registration.GetMetadata().SetName(managedCluster.GetName())
	registration.GetSpec().GetMaasSpokeConfig().SetManagedCluster(nil)
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "Pending"},
		map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Equal(t, metav1.ConditionFalse,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), availableCondition).Status,
		"Hub acceptance remains unavailable while pending")
	for _, conditionType := range []string{labelsReconciledCondition, managedClusterReconciledCondition} {
		condition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), conditionType)
		require.Equal(t, metav1.ConditionUnknown, condition.Status)
		require.Equal(t, "ManagedClusterConfigurationUnmanaged", condition.Reason)
	}
}

func TestUnacceptedManagedClusterPatchFailureStillUpdatesStatus(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	managedCluster := testIdentityManagedCluster("pinned-identity", map[string]any{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminDenied"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), managedCluster.GetName(), errors.New("acceptance patch denied"))
	})
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "pinned-identity")
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	seedStaleSpokeObservation(t, kubeClient, registration.GetId(), "pinned-identity")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)
	require.ErrorContains(t, err, "acceptance patch denied")
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, "HubClusterAdminDenied", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "ManagedClusterReconciled").Status)
	labelsCondition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled")
	require.Equal(t, metav1.ConditionUnknown, labelsCondition.Status,
		"a failed acceptance patch without a returned object cannot confirm labels from the fallback snapshot")
	require.Equal(t, "ManagedClusterConfigurationFailed", labelsCondition.Reason)
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "pinned-identity", observedManagedClusterIdentity(stored.Status))
	require.Nil(t, stored.Status.MaaSSpokeStatus.ManagedCluster.GPUs)
	require.Equal(t, "pinned-identity", stored.Status.MaaSSpokeStatus.ManagedCluster.Identity)
}

func TestAcceptedManagedClusterAcceptancePatchFailureReportsConfigurationFailure(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	managedCluster := testIdentityManagedCluster("pinned-identity", map[string]any{
		"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), managedCluster.GetName(), errors.New("acceptance patch denied"))
	})
	kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), "pinned-identity")
	projected := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)
	require.ErrorContains(t, err, "acceptance patch denied")
	labelsCondition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), labelsReconciledCondition)
	require.Equal(t, metav1.ConditionUnknown, labelsCondition.Status)
	require.Equal(t, "ManagedClusterConfigurationFailed", labelsCondition.Reason)
	condition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "ManagedClusterReconciled")
	require.Equal(t, metav1.ConditionFalse, condition.Status)
	require.Equal(t, "ManagedClusterConfigurationFailed", condition.Reason)
}

func TestManualPendingSpokeCanRequestAcceptanceBeforeIdentityClaim(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "acm"})
	managedCluster.SetResourceVersion("17")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(managedCluster.GetName())
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	delete(managedCluster.Object["status"].(map[string]any), "clusterClaims")
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
	projected.Spec.MaasSpokeConfig.ManagedCluster.Name = managedCluster.GetName()
	accept := true
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = &accept
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	actions := remote.Actions()
	require.Len(t, actions, 1)
	patch, ok := actions[0].(k8stesting.PatchAction)
	require.True(t, ok)
	var body map[string]any
	require.NoError(t, json.Unmarshal(patch.GetPatch(), &body))
	require.Equal(t, map[string]any{"hubAcceptsClient": true}, body["spec"])
	require.Equal(t, map[string]any{"resourceVersion": "17"}, body["metadata"],
		"identity bootstrap uses a resource-version lock without permitting label or annotation writes")
	require.Equal(t, "ManagedClusterIdentityUnavailable", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Empty(t, observedManagedClusterIdentity(stored.Status))
	updated, err := remote.Resource(managedClusterGVR).Get(t.Context(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.NoError(t, unstructured.SetNestedSlice(updated.Object, []any{
		map[string]any{"name": managedClusterIdentityClaim, "value": "accepted-identity"},
	}, "status", "clusterClaims"))
	require.NoError(t, unstructured.SetNestedSlice(updated.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "True", "reason": "HubClusterAdminAccepted"},
		map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined"},
	}, "status", "conditions"))
	updated, err = remote.Resource(managedClusterGVR).Update(t.Context(), updated, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, updated))
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
	require.Equal(t, "accepted-identity", observedManagedClusterIdentity(getWorkloadClusterForTest(t, kubeClient, registration.GetId()).Status))
}

func TestManualPendingSpokeWithoutExplicitManagedClusterNameCannotRequestAcceptance(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "acm"})
	registration.GetMetadata().SetName(managedCluster.GetName())
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	delete(managedCluster.Object["status"].(map[string]any), "clusterClaims")
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "")
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Empty(t, remote.Actions(), "the registration-name fallback must not authorize pre-identity acceptance")
	require.Equal(t, "ManagedClusterIdentityUnavailable",
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
}

func TestAcceptanceVerificationFailureRetainsPatchedManagedClusterObservation(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "acm"})
	registration.GetMetadata().SetName(managedCluster.GetName())
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(managedCluster.GetName())
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		admitted := managedCluster.DeepCopy()
		admitted.SetAnnotations(map[string]string{"ai-grid/site-name": "West"})
		return true, admitted, nil
	})
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "")
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)

	require.ErrorContains(t, err, "did not retain the desired hub acceptance setting")
	stored := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	require.Equal(t, "West", stored.Status.MaaSSpokeStatus.ManagedCluster.Location.SiteName,
		"observation should include the normalized site name added by admission even when acceptance verification fails")
}

type maaSHubOptOutOnSecondRead struct {
	clnt.Reader
	reads int
}

func (r *maaSHubOptOutOnSecondRead) Get(
	ctx context.Context, key clnt.ObjectKey, object clnt.Object, options ...clnt.GetOption,
) error {
	if err := r.Reader.Get(ctx, key, object, options...); err != nil {
		return err
	}
	if key.Name == "hub-id" && key.Namespace == "osac" {
		r.reads++
		if r.reads == 2 {
			object.SetAnnotations(map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged})
		}
	}
	return nil
}

func TestAcceptancePatchesRecheckThatTheHubIsManaged(t *testing.T) {
	for _, missingIdentity := range []bool{true, false} {
		name := "accepted cluster without identity"
		if !missingIdentity {
			name = "identity known but ACM acceptance pending"
		}
		t.Run(name, func(t *testing.T) {
			registration := testMaaSSpokeRegistration("spoke-id", "")
			registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
			managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "acm"})
			if missingIdentity {
				registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(managedCluster.GetName())
				delete(managedCluster.Object["status"].(map[string]any), "clusterClaims")
			} else {
				require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
					map[string]any{"name": managedClusterIdentityClaim, "value": "cluster-identity"},
				}, "status", "clusterClaims"))
				require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
					map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "Pending"},
				}, "status", "conditions"))
			}
			require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
			remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
			kubeClient := projectedSpokeTestClient(t, registration.GetId())
			if !missingIdentity {
				registration.SetStatus(&privatev1.WorkloadClusterStatus{})
				setRegisteredManagedClusterIdentity(registration.GetStatus(), "cluster-identity")
				kubeClient = projectedSpokeTestClientWithIdentity(t, registration.GetId(), "cluster-identity")
			}
			projected := &v1alpha1.WorkloadCluster{}
			require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
			projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
			if missingIdentity {
				projected.Spec.MaasSpokeConfig.ManagedCluster.Name = managedCluster.GetName()
			}
			require.NoError(t, kubeClient.Update(t.Context(), projected))

			liveHub := testObservationHub()
			liveSpoke := projected.DeepCopy()
			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha1.AddToScheme(scheme))
			liveReader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(liveHub, liveSpoke).Build()
			reconciler := &MaaSWorkloadClusterReconciler{
				Client: kubeClient, projectionReader: &maaSHubOptOutOnSecondRead{Reader: liveReader}, namespace: "osac",
			}
			require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
			require.Empty(t, remote.Actions(), "a Hub opt-out before the acceptance write must prevent the patch")
		})
	}
}

type maaSSpokeOptOutDuringHubRead struct {
	clnt.Reader
	spokeName         string
	optOutOnHubRead   int
	hubReads          int
	spokeOptOutActive bool
}

func (r *maaSSpokeOptOutDuringHubRead) Get(
	ctx context.Context, key clnt.ObjectKey, object clnt.Object, options ...clnt.GetOption,
) error {
	if err := r.Reader.Get(ctx, key, object, options...); err != nil {
		return err
	}
	if key.Name == "hub-id" && key.Namespace == "osac" {
		r.hubReads++
		if r.hubReads == r.optOutOnHubRead {
			r.spokeOptOutActive = true
		}
	}
	if key.Name == r.spokeName && r.spokeOptOutActive {
		annotations := maps.Clone(object.GetAnnotations())
		if annotations == nil {
			annotations = make(map[string]string)
		}
		annotations[osacManagementStateAnnotation] = ManagementStateUnmanaged
		object.SetAnnotations(annotations)
	}
	return nil
}

func TestManagedClusterWritesRecheckSpokeOptOutAfterHubRead(t *testing.T) {
	for _, path := range []string{"bootstrap-acceptance", "pending-acceptance", "desired-configuration"} {
		t.Run(path, func(t *testing.T) {
			identity := "cluster-identity"
			if path == "bootstrap-acceptance" {
				identity = ""
			}
			registration := testMaaSSpokeRegistration("spoke-id", identity)
			managedCluster := testIdentityManagedCluster(identity, map[string]any{"owner": "acm"})
			switch path {
			case "bootstrap-acceptance":
				registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(managedCluster.GetName())
				delete(managedCluster.Object["status"].(map[string]any), "clusterClaims")
			case "pending-acceptance":
				require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
				require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
					map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "Pending"},
				}, "status", "conditions"))
			}
			registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
			remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
			kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), identity)
			projected := &v1alpha1.WorkloadCluster{}
			require.NoError(t, kubeClient.Get(t.Context(), clnt.ObjectKey{Namespace: "osac", Name: registration.GetId()}, projected))
			projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
			if path == "bootstrap-acceptance" {
				projected.Spec.MaasSpokeConfig.ManagedCluster.Name = managedCluster.GetName()
			}
			require.NoError(t, kubeClient.Update(t.Context(), projected))

			scheme := runtime.NewScheme()
			require.NoError(t, v1alpha1.AddToScheme(scheme))
			liveReader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(testObservationHub(), projected.DeepCopy()).Build()
			r := &MaaSWorkloadClusterReconciler{
				Client: kubeClient,
				projectionReader: &maaSSpokeOptOutDuringHubRead{
					Reader: liveReader, spokeName: projected.Name, optOutOnHubRead: 2,
				},
				namespace: "osac",
			}

			require.NoError(t, r.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
			require.Empty(t, remote.Actions(), "a spoke that opted out during the Hub read must not be patched remotely")
		})
	}
}

func TestPinnedSpokeWithoutIdentityDoesNotRequestAcceptance(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "pinned-identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	managedCluster := testIdentityManagedCluster("", map[string]any{"owner": "replacement"})
	delete(managedCluster.Object["status"].(map[string]any), "clusterClaims")
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClientWithIdentity(t, registration.GetId(), "pinned-identity")
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, projected))
	accept := true
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = &accept
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	require.Empty(t, remote.Actions(), "a missing claim cannot authorize changing acceptance for a pinned registration")
	stored := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	require.Equal(t, "pinned-identity", observedManagedClusterIdentity(stored.Status))
	require.Equal(t, "HubClusterAdminPending", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
}

func TestUpdateRegistrationObservationReportsLabelPatchFailureAndRecovers(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managedCluster := testIdentityManagedCluster("cluster-identity-1", map[string]any{"owner": "acm"})
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	patchAttempts := 0
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		patchAttempts++
		if patchAttempts == 1 {
			return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), managedCluster.GetName(), errors.New("patch denied"))
		}
		if patchAttempts == 2 {
			// Admission accepted the request but stripped a desired label.
			return true, managedCluster.DeepCopy(), nil
		}
		return false, nil, nil
	})
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster)
	require.ErrorContains(t, err, "patch denied")
	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "osac", Name: registration.GetId()}, stored))
	require.Equal(t, "cluster-identity-1", observedManagedClusterIdentity(stored.Status),
		"bind the first observed identity before attempting label mutation")
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Unreachable").Status)
	labelsCondition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled")
	require.Equal(t, metav1.ConditionFalse, labelsCondition.Status)
	require.Equal(t, "LabelPatchForbidden", labelsCondition.Reason)
	updated, err := remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "acm"}, updated.GetLabels())

	err = reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)
	require.ErrorContains(t, err, "did not retain")
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)

	require.NoError(t, reconciler.updateRegistrationObservation(context.Background(), testObservationHub(), registration, remote, managedCluster))
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
	labelsCondition = projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled")
	require.Equal(t, metav1.ConditionTrue, labelsCondition.Status)
	require.Equal(t, "LabelsApplied", labelsCondition.Reason)
	updated, err = remote.Resource(managedClusterGVR).Get(context.Background(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	}, updated.GetLabels())
}

func TestUpdateRegistrationObservationDoesNotConfirmLabelsFromConflictedSnapshot(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managed := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
	managed.SetAnnotations(map[string]string{"ai-grid/site-name": "west"})
	managedCluster := testIdentityManagedCluster("cluster-identity-1", nil)
	managedCluster.SetLabels(maps.Clone(managed.GetLabels()))
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(managedClusterGVR.GroupResource(), managedCluster.GetName(), errors.New("concurrent update"))
	})
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)

	require.ErrorContains(t, err, "concurrent update")
	condition := projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled")
	require.Equal(t, metav1.ConditionUnknown, condition.Status)
}

func TestDeniedAnnotationPatchLeavesLabelsUnknownWhenSnapshotCanBeStale(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "")
	managed := registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster()
	managed.SetAnnotations(map[string]string{"ai-grid/site-name": "west"})
	managedCluster := testIdentityManagedCluster("cluster-identity-1", map[string]any{
		"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	}, managedCluster)
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), managedCluster.GetName(), errors.New("annotation patch denied"))
	})
	kubeClient := projectedSpokeTestClientForRegistration(t, registration, "")
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	err := reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster)

	require.ErrorContains(t, err, "annotation patch denied")
	require.Equal(t, metav1.ConditionUnknown,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "LabelsReconciled").Status)
	require.Equal(t, metav1.ConditionTrue,
		projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Status)
}

func TestLabelPatchTimeoutLeavesTimeToRecordFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), maasReconciliationTimeout)
		defer cancel()
		// Earlier reads have consumed most of this worker attempt.
		time.Sleep(maasReconciliationTimeout - 4*time.Second)
		remote, err := dynamic.NewForConfigAndClient(&rest.Config{Host: "https://maas.test"},
			restfake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}))
		require.NoError(t, err)
		reg := testMaaSSpokeRegistration("spoke-id", "identity")
		kube := projectedSpokeTestClient(t, reg.GetId())
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: "osac"}
		err = r.updateRegistrationObservation(ctx, testObservationHub(), reg, remote, testIdentityManagedCluster("identity", nil))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, ctx.Err())
		require.Equal(t, "LabelReconciliationFailed", projectedMaaSTestCondition(t, kube, "osac", reg.GetId(), "LabelsReconciled").Reason)
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, "osac", reg.GetId(), "Available"))
	})
}

func testMaaSSpokeRegistration(id, identity string) *privatev1.WorkloadCluster {
	status := privatev1.WorkloadClusterStatus_builder{MaasSpokeStatus: privatev1.MaasSpokeStatus_builder{
		ManagedCluster: privatev1.MaasManagedClusterStatus_builder{Identity: identity}.Build(),
	}.Build()}.Build()
	return privatev1.WorkloadCluster_builder{
		Id: id, Metadata: privatev1.Metadata_builder{Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Labels: map[string]string{
				"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
			}}.Build(),
		}.Build()}.Build(),
		Status: status,
	}.Build()
}

func testProjectedMaaSSpokeRegistration(
	t *testing.T, id, managedClusterName, identity string,
) (*privatev1.WorkloadCluster, clnt.Client) {
	t.Helper()
	registration := testMaaSSpokeRegistration(id, identity)
	registration.GetMetadata().SetName(managedClusterName)
	registration.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: "source-hub"}.Build())
	registration.GetSpec().SetClusterTypes([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE})
	spoke := registration.GetSpec().GetMaasSpokeConfig()
	spoke.SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build())
	spoke.GetManagedCluster().SetName(managedClusterName)
	return registration, projectedSpokeTestClientForRegistration(t, registration, identity)
}

func TestListRegistrationsUsesRegistrationNameForExplicitlyEmptyManagedClusterName(t *testing.T) {
	registration := testMaaSSpokeRegistration("registration-id", "")
	registration.GetMetadata().SetName("site-a")
	registration.GetSpec().SetClusterTypes([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE})
	registration.GetSpec().GetMaasSpokeConfig().SetMaasHub(
		privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
	)
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName("")
	client := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{
		registration.GetId(): registration,
	}}
	reconciler := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}

	registrations, err := reconciler.listRegistrations(t.Context(), "hub-id", "site-a")

	require.NoError(t, err)
	require.Len(t, registrations, 1)
	require.Equal(t, registration.GetId(), registrations[0].GetId())
}

func testIdentityManagedCluster(identity string, labels map[string]any) *unstructured.Unstructured {
	claims := []any{}
	if identity != "" {
		claims = append(claims, map[string]any{"name": managedClusterIdentityClaim, "value": identity})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cluster.open-cluster-management.io/v1",
		"kind":       "ManagedCluster",
		"metadata":   map[string]any{"name": "registered-spoke", "labels": labels},
		"status": map[string]any{"clusterClaims": claims, "conditions": []any{
			map[string]any{"type": "HubAcceptedManagedCluster", "status": "True", "reason": "HubClusterAdminAccepted"},
			map[string]any{"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined", "message": "available"},
		}},
	}}
}

func TestManagedClusterLabelsPatchReconcilesDesiredKeysAndPreservesUnmanagedKeys(t *testing.T) {
	patch := managedClusterLabelsPatch(map[string]string{
		"owner": "provider", "ai-grid/role": "ingress", "ai-grid/stale": "old", "location": "west",
	}, map[string]string{
		"ai-grid/role": "inference", "ai-grid/enabled": "true", "location": "east",
	})
	require.Equal(t, map[string]any{
		"ai-grid/role": "inference", "ai-grid/stale": nil,
		"ai-grid/enabled": "true", "location": "east",
	}, patch)
	require.False(t, isMaaSManagedLabel("owner"))
	require.True(t, isMaaSManagedLabel("ai-grid/unmanaged-by-another-component"))
	require.True(t, isMaaSManagedLabel("location"))
}

func TestManagedClusterLabelsPatchAppliesRequestedEmptyValueToAbsentKey(t *testing.T) {
	patch := managedClusterLabelsPatch(map[string]string{"owner": "provider"}, map[string]string{"location": ""})
	require.Equal(t, map[string]any{"location": ""}, patch)
}

func TestManagedClusterAnnotationsPatchReconcilesOnlyAIGirdKeys(t *testing.T) {
	patch := managedClusterAnnotationsPatch(
		map[string]string{"owner": "provider", "ai-grid/old": "remove", "ai-grid/site-name": "west"},
		map[string]string{"ai-grid/site-name": "east", "ai-grid/latitude": "40.7"},
	)
	require.Equal(t, map[string]any{"ai-grid/old": nil, "ai-grid/site-name": "east", "ai-grid/latitude": "40.7"}, patch)
}

func TestManagedClusterAnnotationsPatchLeavesAnnotationsUnmanagedWhenDesiredIsEmpty(t *testing.T) {
	current := map[string]string{"owner": "provider", "ai-grid/site-name": "west"}
	require.Empty(t, managedClusterAnnotationsPatch(current, nil))
	require.Empty(t, managedClusterAnnotationsPatch(current, map[string]string{}))
}

func TestDiscoveryBindsDesiredLabelsToObservedManagedCluster(t *testing.T) {
	client := &maasTestWorkloadClustersClient{registrations: make(map[string]*privatev1.WorkloadCluster)}
	hub := testObservationHub()
	hub.Spec.SourceHub = "source-hub-id"
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	reconciler := &MaaSWorkloadClusterReconciler{Client: kube, WorkloadClustersClient: client}
	ctx := t.Context()
	labels := map[string]any{
		"ai-grid/enabled": "true", "ai-grid/role": "ingress", "ai-grid/site": "west", "location": "west", "owner": "acm",
	}
	pending := testIdentityManagedCluster("", labels)
	require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, pending))
	require.Nil(t, client.createRequest)
	unaccepted := testIdentityManagedCluster("untrusted", labels)
	unstructured.RemoveNestedField(unaccepted.Object, "status", "conditions")
	require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, unaccepted))
	require.Nil(t, client.createRequest)
	managedCluster := testIdentityManagedCluster("original-identity", labels)
	managedCluster.SetAnnotations(map[string]string{"ai-grid/site-name": "west", "owner": "acm"})
	for _, state := range []string{"unmanaged", "recreated", "deleting", "absent"} {
		t.Run(state, func(t *testing.T) {
			current := hub.DeepCopy()
			switch state {
			case "unmanaged":
				current.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
			case "recreated":
				current.UID = "replacement"
			case "deleting":
				now := metav1.Now()
				current.DeletionTimestamp = &now
				current.Finalizers = []string{"example.com/protect"}
			}
			builder := fake.NewClientBuilder().WithScheme(scheme)
			if state != "absent" {
				builder.WithObjects(current)
			}
			reconciler.projectionReader = builder.Build()
			require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, managedCluster))
			require.Nil(t, client.createRequest)
		})
	}
	reconciler.projectionReader = nil
	require.NoError(t, reconciler.createDiscoveredSpoke(ctx, hub, managedCluster))
	request := client.createRequest
	require.NotNil(t, request)
	require.Equal(t, "source-hub-id", request.GetObject().GetSpec().GetSourceHub().GetId())
	require.Equal(t, "original-identity", registeredManagedClusterIdentity(request.GetObject().GetStatus()))
	spoke := request.GetObject().GetSpec().GetMaasSpokeConfig()
	require.Equal(t, "ingress", spoke.GetManagedCluster().GetLabels()[aiGridRoleLabel])
	require.Equal(t, map[string]string{
		"ai-grid/enabled": "true", "ai-grid/role": "ingress", "ai-grid/site": "west", "location": "west",
	}, spoke.GetManagedCluster().GetLabels())
	require.Equal(t, map[string]string{"ai-grid/site-name": "west"}, spoke.GetManagedCluster().GetAnnotations())
	require.Empty(t, request.GetObject().GetMetadata().GetLabels())

	// The ACM object was replaced before Fulfillment projected the new spoke.
	registration := client.registrations["discovered-id"]
	reconciler.namespace = "osac"
	reconciler.Client = projectedSpokeTestClientForRegistration(t, registration, registeredManagedClusterIdentity(registration.GetStatus()))
	replacement := testIdentityManagedCluster("replacement-identity", map[string]any{"owner": "replacement"})
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), replacement)
	require.NoError(t, reconciler.reconcileManagedCluster(ctx, hub, remote, replacement, true))
	require.Empty(t, remote.Actions(), "the replacement must not receive the original cluster's labels")
	require.Equal(t, "ManagedClusterIdentityMismatch", projectedMaaSTestCondition(t, reconciler.Client, "osac", registration.GetId(), "Available").Reason)
}

func TestPatchManagedClusterLeavesHubAcceptanceAloneWhenUnset(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	managedCluster := testIdentityManagedCluster("identity", map[string]any{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, true, "spec", "hubAcceptsClient"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	updated, err := patchManagedCluster(t.Context(), remote, managedCluster, registration)
	require.NoError(t, err)
	require.Equal(t, 0, len(remote.Actions()), "the role label is already present and no other desired field was set")
	accepted, found, err := unstructured.NestedBool(updated.Object, "spec", "hubAcceptsClient")
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, accepted, "unset hubAcceptsClient must not imply false")
}

func TestPatchManagedClusterSkipsMatchingHubAcceptance(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	managedCluster := testIdentityManagedCluster("identity", map[string]any{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, true, "spec", "hubAcceptsClient"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)

	_, err := patchManagedCluster(t.Context(), remote, managedCluster, registration)
	require.NoError(t, err)
	require.Empty(t, remote.Actions(), "matching desired state should not issue an optimistic-lock patch")
}

func TestUpdateRegistrationObservationAppliesHubAcceptanceBeforeAcceptanceGate(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(true)
	managedCluster := testIdentityManagedCluster("identity", map[string]any{"owner": "acm"})
	managedCluster.SetResourceVersion("17")
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, false, "spec", "hubAcceptsClient"))
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminPending"},
	}, "status", "conditions"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	kubeClient := projectedSpokeTestClient(t, registration.GetId())
	projected := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(t.Context(), clnt.ObjectKey{Namespace: "osac", Name: registration.GetId()}, projected))
	projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(true)
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateRegistrationObservation(t.Context(), testObservationHub(), registration, remote, managedCluster))
	actions := remote.Actions()
	require.Len(t, actions, 1)
	patchAction, ok := actions[0].(k8stesting.PatchAction)
	require.True(t, ok)
	var patch map[string]any
	require.NoError(t, json.Unmarshal(patchAction.GetPatch(), &patch))
	require.Equal(t, map[string]any{"hubAcceptsClient": true}, patch["spec"])
	require.Equal(t, map[string]any{"resourceVersion": "17"}, patch["metadata"],
		"acceptance uses a resource-version lock without permitting label or annotation writes")
	updated, err := remote.Resource(managedClusterGVR).Get(t.Context(), managedCluster.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"owner": "acm"}, updated.GetLabels())
	require.Equal(t, "HubClusterAdminPending", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	stored := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	require.Equal(t, "NOT_ACCEPTED", stored.Status.MaaSSpokeStatus.ManagedCluster.State,
		"status should reflect the normalized ACM condition while acceptance is pending")
}

func TestPatchManagedClusterLocksHubAcceptanceOnlyUpdates(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetHubAcceptsClient(false)
	managedCluster := testIdentityManagedCluster("identity", map[string]any{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	})
	managedCluster.SetResourceVersion("17")
	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, true, "spec", "hubAcceptsClient"))
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	var patchBody []byte
	remote.PrependReactor("patch", "managedclusters", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patchBody = action.(k8stesting.PatchAction).GetPatch()
		return false, nil, nil
	})
	_, err := patchManagedCluster(t.Context(), remote, managedCluster, registration)
	require.NoError(t, err)
	var patchObject map[string]any
	require.NoError(t, json.Unmarshal(patchBody, &patchObject))
	metadata, found, err := unstructured.NestedMap(patchObject, "metadata")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "17", metadata["resourceVersion"])
	require.Equal(t, map[string]any{"hubAcceptsClient": false}, patchObject["spec"])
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

func TestMaaSManagedClusterPatchContextReservesTimeForStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, elapsed := range []time.Duration{0, 3 * time.Second} {
			parent, cancelParent := context.WithTimeout(context.Background(), 4*time.Second)
			if elapsed > 0 {
				time.Sleep(elapsed)
			}
			parentDeadline, ok := parent.Deadline()
			require.True(t, ok)
			remaining := time.Until(parentDeadline)
			patchCtx, cancelPatch := maasManagedClusterPatchContext(parent)
			patchDeadline, ok := patchCtx.Deadline()
			require.True(t, ok)
			require.Less(t, patchDeadline, parentDeadline)
			require.Equal(t, remaining/2, parentDeadline.Sub(patchDeadline),
				"a timed-out ACM patch must leave half of its remaining budget for the Fulfillment status update")
			cancelPatch()
			cancelParent()
		}
	})
}

func TestManagedClusterAvailabilityReportsMalformedConditions(t *testing.T) {
	object := &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"conditions": "not-a-list"},
	}}
	status, reason, message := managedClusterAvailability(object)
	require.Equal(t, "Unknown", status)
	require.Equal(t, "ManagedClusterConditionsMalformed", reason)
	require.Equal(t, "ACM ManagedCluster conditions are malformed.", message)
}

func TestSetFailureConditionsUsesCapabilityMessage(t *testing.T) {
	status := &privatev1.WorkloadClusterStatus{}
	setFailureConditions(status, "MaaSHubUnreachable", "connection failed", true, "MaaS capabilities could not be checked.", time.Now())

	require.Len(t, status.GetConditions(), 3)
	require.Equal(t, "connection failed", findWorkloadClusterCondition(t, status, "Available").GetMessage())
	require.Equal(t, "MaaS capabilities could not be checked.", findWorkloadClusterCondition(t, status, "CapabilityMissing").GetMessage())
}

func TestHasFailureConditionsRequiresAvailableAndUnreachable(t *testing.T) {
	status := &privatev1.WorkloadClusterStatus{}
	setFailureConditions(status, "MaaSHubUnreachable", "connection failed", true, "capabilities unknown", time.Now())
	require.True(t, hasOutageConditions(status, "MaaSHubUnreachable"))

	status.SetConditions(status.GetConditions()[1:])
	require.False(t, hasOutageConditions(status, "MaaSHubUnreachable"))
}

func TestValidateMaaSKubeconfigCredentials(t *testing.T) {
	tests := []struct {
		name   string
		modify func(*rest.Config)
		want   string
	}{
		{name: "exec plugin", modify: func(config *rest.Config) {
			config.ExecProvider = &clientcmdapi.ExecConfig{Command: "credential-helper"}
		}, want: "exec credential plugin"},
		{name: "auth provider", modify: func(config *rest.Config) {
			config.AuthProvider = &clientcmdapi.AuthProviderConfig{Name: "credential-helper"}
		}, want: "auth provider"},
		{name: "bearer token file", modify: func(config *rest.Config) { config.BearerTokenFile = "/var/run/token" }, want: "bearer token file"},
		{name: "certificate file", modify: func(config *rest.Config) {
			config.TLSClientConfig.CertFile = "/var/run/client.crt"
		}, want: "client certificate file"},
		{name: "key file", modify: func(config *rest.Config) {
			config.TLSClientConfig.KeyFile = "/var/run/client.key"
		}, want: "client key file"},
		{name: "CA file", modify: func(config *rest.Config) {
			config.TLSClientConfig.CAFile = "/var/run/ca.crt"
		}, want: "CA file"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := &rest.Config{}
			test.modify(config)
			require.ErrorContains(t, validateWorkloadClusterKubeconfigCredentials(config), test.want)
		})
	}

	require.NoError(t, validateWorkloadClusterKubeconfigCredentials(&rest.Config{
		BearerToken: "embedded-token",
		TLSClientConfig: rest.TLSClientConfig{
			CAData: []byte("embedded-ca"), CertData: []byte("embedded-cert"), KeyData: []byte("embedded-key"),
		},
	}))
}

func TestRejectMaaSKubeconfigFileReferences(t *testing.T) {
	for _, test := range []struct {
		name   string
		config *clientcmdapi.Config
		want   string
	}{
		{
			name: "CA file",
			config: &clientcmdapi.Config{Clusters: map[string]*clientcmdapi.Cluster{
				"hub": {CertificateAuthority: "/missing/ca.pem"},
			}},
			want: "CA file",
		},
		{
			name: "client certificate file",
			config: &clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{
				"hub": {ClientCertificate: "/missing/client.pem"},
			}},
			want: "client certificate file",
		},
		{
			name: "client key file",
			config: &clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{
				"hub": {ClientKey: "/missing/client.key"},
			}},
			want: "client key file",
		},
		{
			name: "bearer token file",
			config: &clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{
				"hub": {TokenFile: "/missing/token"},
			}},
			want: "bearer token file",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := rejectWorkloadClusterKubeconfigFileReferences(test.config)
			require.ErrorContains(t, err, test.want)
			require.NotContains(t, err.Error(), "/missing/")
		})
	}
}

func TestRemoteClientFingerprintTracksKubeconfigData(t *testing.T) {
	writeKubeconfig := func(token string) []byte {
		kubeconfig, err := clientcmd.Write(clientcmdapi.Config{
			Clusters:       map[string]*clientcmdapi.Cluster{"hub": {Server: "https://127.0.0.1:6443"}},
			AuthInfos:      map[string]*clientcmdapi.AuthInfo{"hub": {Token: token}},
			Contexts:       map[string]*clientcmdapi.Context{"hub": {Cluster: "hub", AuthInfo: "hub"}},
			CurrentContext: "hub",
		})
		require.NoError(t, err)
		return kubeconfig
	}

	firstKubeconfig := writeKubeconfig("first-token")
	secret := privatev1.Secret_builder{
		Metadata: privatev1.Metadata_builder{Version: 7}.Build(),
		Data:     map[string][]byte{"kubeconfig": firstKubeconfig},
	}.Build()
	secrets := &maasTestSecretsClient{secret: secret}

	version, firstDigest, config, remote, err := workloadClusterClient(t.Context(), secrets, "secret-id")
	require.NoError(t, err)
	require.NotNil(t, remote)
	require.Equal(t, "https://127.0.0.1:6443", config.Host)
	require.EqualValues(t, 7, version)
	require.Equal(t, sha256.Sum256(firstKubeconfig), firstDigest)

	secondKubeconfig := writeKubeconfig("second-token")
	secret.Data["kubeconfig"] = secondKubeconfig
	version, secondDigest, _, _, err := workloadClusterClient(t.Context(), secrets, "secret-id")
	require.NoError(t, err)
	require.EqualValues(t, 7, version, "the referenced HUB-backed Secret can keep its metadata version")
	require.NotEqual(t, firstDigest, secondDigest, "changed kubeconfig bytes must replace the watch")
}

func TestRemoteClientRejectsFileReferencesBeforeClientGoLoadsThem(t *testing.T) {
	kubeconfig, err := clientcmd.Write(clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{
			"hub": {Server: "https://127.0.0.1:6443", CertificateAuthority: "/missing/ca.pem"},
		},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"hub": {}},
		Contexts:       map[string]*clientcmdapi.Context{"hub": {Cluster: "hub", AuthInfo: "hub"}},
		CurrentContext: "hub",
	})
	require.NoError(t, err)
	secrets := &maasTestSecretsClient{secret: privatev1.Secret_builder{
		Metadata: privatev1.Metadata_builder{Version: 1}.Build(), Data: map[string][]byte{"kubeconfig": kubeconfig},
	}.Build()}

	_, _, _, _, err = workloadClusterClient(t.Context(), secrets, "secret-id")
	require.ErrorContains(t, err, "CA file")
	require.NotContains(t, err.Error(), "no such file")
	require.NotContains(t, err.Error(), "/missing/ca.pem")
}

func TestCredentialRotationRetriesStatusWithoutBlockingNewWatcher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		var writes atomic.Int32
		kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(hub).WithObjects(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					if writes.Add(1) == 1 {
						return errors.New("temporary status failure")
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			managedClusterGVR: "ManagedClusterList", maasPolicyGVR: "PolicyList",
		})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		entered := make(chan struct{})
		signalEntered := sync.OnceFunc(func() { close(entered) })
		gatedRemote := &gatedMaaSManagedClusterWatchClient{
			Interface: remote, release: release, signalEntered: signalEntered,
		}
		remote.PrependWatchReactor("managedclusters", func(k8stesting.Action) (bool, watch.Interface, error) {
			stream := watch.NewRaceFreeFake()
			stream.Action(watch.Bookmark, &unstructured.Unstructured{Object: map[string]any{
				"metadata": map[string]any{"annotations": map[string]any{metav1.InitialEventsAnnotationKey: "true"}},
			}})
			return true, stream, nil
		})
		old, stopOld := context.WithCancel(t.Context())
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace,
			WorkloadClustersClient: &maasTestWorkloadClustersClient{}, watchContext: t.Context(),
			watchers: map[string]maasHubWatcher{hub.Name: {cancel: stopOld, secretVersion: 1}}}
		defer r.stopWatcher(hub.Name)
		require.NoError(t, r.ensureInformer(hub, 2, [sha256.Size]byte{}, gatedRemote))
		synctest.Wait()
		require.ErrorIs(t, old.Err(), context.Canceled)
		require.EqualValues(t, 2, r.watchers[hub.Name].secretVersion)
		require.Equal(t, int32(1), writes.Load())
		select {
		case <-entered:
		default:
			t.Fatal("replacement watch did not start before the status retry")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, maasHubWatchUnavailableReason, projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available").Reason)
		unblock()
		synctest.Wait()
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

type gatedMaaSManagedClusterWatchClient struct {
	dynamic.Interface
	release       <-chan struct{}
	signalEntered func()
}

type maasPolicyRoutingDynamicClient struct {
	dynamic.Interface
	policy dynamic.Interface
}

func (c *maasPolicyRoutingDynamicClient) Resource(resource schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	if resource == maasPolicyGVR {
		return c.policy.Resource(resource)
	}
	return c.Interface.Resource(resource)
}

func maaSActionsForResource(actions []k8stesting.Action, resource schema.GroupVersionResource) []k8stesting.Action {
	var matching []k8stesting.Action
	for _, action := range actions {
		if action.GetResource() == resource {
			matching = append(matching, action)
		}
	}
	return matching
}

func (c *gatedMaaSManagedClusterWatchClient) Resource(resource schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	base := c.Interface.Resource(resource)
	if resource != managedClusterGVR {
		return base
	}
	return &gatedMaaSManagedClusterResource{NamespaceableResourceInterface: base, client: c}
}

type gatedMaaSManagedClusterResource struct {
	dynamic.NamespaceableResourceInterface
	client *gatedMaaSManagedClusterWatchClient
}

func (r *gatedMaaSManagedClusterResource) Watch(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
	r.client.signalEntered()
	select {
	case <-r.client.release:
		return r.NamespaceableResourceInterface.Watch(ctx, options)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestMaaSSearchRouteLookupFailureRetainsEndpointOnlyForCurrentCredentials(t *testing.T) {
	watcher := maasHubWatcher{searchEnabled: true, searchEndpoint: "https://search.example/searchapi/graphql"}
	require.Equal(t, watcher.searchEndpoint, maasSearchEndpointForRouteLookupFailure(watcher, true))
	require.Empty(t, maasSearchEndpointForRouteLookupFailure(watcher, false))
	watcher.searchEnabled = false
	require.Empty(t, maasSearchEndpointForRouteLookupFailure(watcher, true))
}

func TestCredentialRotationStopsSearchWorkerBeforeReplacingCoreWatcher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		coreCtx, cancelCore := context.WithCancel(context.Background())
		defer cancelCore()
		searchCtx, cancelSearch := context.WithCancel(coreCtx)
		workerCanceled := make(chan struct{})
		releaseWorker := make(chan struct{})
		released := false
		release := func() {
			if !released {
				close(releaseWorker)
				released = true
			}
		}
		defer release()
		searchDone := make(chan struct{})
		go func() {
			<-searchCtx.Done()
			close(workerCanceled)
			<-releaseWorker
			close(searchDone)
		}()
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
		defer searchQueue.ShutDown()
		digest := sha256.Sum256([]byte("old credentials"))
		r := &MaaSWorkloadClusterReconciler{watchers: map[string]maasHubWatcher{
			"hub": {
				hubUID: "hub-uid", cancel: cancelCore, searchCancel: cancelSearch,
				secretVersion: 4, kubeconfigDigest: digest, searchEnabled: true,
				searchEndpoint: "https://search.example/graphql",
				searchTrustID:  sha256.Sum256([]byte("search CA")), searchDone: searchDone,
				queue: queue, searchQueue: searchQueue,
			},
		}}

		r.stopSearchWorkerOnCredentialRotation("hub", "hub-uid", 4, digest)
		require.NoError(t, searchCtx.Err(), "unchanged credentials preserve Search work")
		require.False(t, searchQueue.ShuttingDown())

		rotatedDigest := sha256.Sum256([]byte("new credentials"))
		rotationDone := make(chan struct{})
		go func() {
			r.stopSearchWorkerOnCredentialRotation("hub", "hub-uid", 5, rotatedDigest)
			close(rotationDone)
		}()
		synctest.Wait()
		select {
		case <-workerCanceled:
		default:
			t.Fatal("credential rotation did not cancel the Search worker")
		}
		select {
		case <-rotationDone:
			t.Fatal("credential rotation returned before the Search worker exited")
		default:
		}
		release()
		synctest.Wait()
		select {
		case <-rotationDone:
		default:
			t.Fatal("credential rotation did not finish after the Search worker exited")
		}

		require.ErrorIs(t, searchCtx.Err(), context.Canceled)
		require.True(t, searchQueue.ShuttingDown(), "queued old-credential Search requests are discarded")
		require.False(t, queue.ShuttingDown(), "the healthy core ManagedCluster watcher remains active")
		current := r.watchers["hub"]
		require.False(t, current.searchEnabled)
		require.Nil(t, current.searchQueue)
		require.Nil(t, current.searchCancel)
		require.Equal(t, "https://search.example/graphql", current.searchEndpoint,
			"the stopped worker must retain its last inventory source for replacement comparison")
	})
}

func TestEnsureInformerReplacesWatcherWhenKubeconfigOrSearchEndpointChanges(t *testing.T) {
	watchContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub).Build()
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList", maasPolicyGVR: "PolicyList",
	})
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{},
		},
		namespace:    hub.Namespace,
		watchContext: watchContext,
		watchers:     make(map[string]maasHubWatcher),
	}
	firstDigest := sha256.Sum256([]byte("first kubeconfig"))
	secondDigest := sha256.Sum256([]byte("rotated kubeconfig"))
	search := &maaSGPUSearchStub{}

	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 4, firstDigest, remote, search, "https://search-a.example/graphql"))
	firstWatcher := reconciler.watchers[hub.Name]
	require.True(t, maasWatcherCredentialsUnchanged(firstWatcher, hub.UID, 4, firstDigest),
		"a Search endpoint change alone must not be reported as a credential rotation")
	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 4, firstDigest, remote, search, "https://search-a.example/graphql"))
	require.Same(t, firstWatcher.queue, reconciler.watchers[hub.Name].queue,
		"same credentials and Search endpoint should reuse the watcher")

	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 4, firstDigest, remote, search, "https://search-b.example/graphql"))
	secondWatcher := reconciler.watchers[hub.Name]
	require.NotSame(t, firstWatcher.queue, secondWatcher.queue,
		"changed Search endpoint must replace the watcher")
	require.True(t, firstWatcher.queue.ShuttingDown(), "replaced watcher queue must stop")
	require.Equal(t, "https://search-b.example/graphql", secondWatcher.searchEndpoint)

	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 4, secondDigest, remote, search, "https://search-b.example/graphql"))
	thirdWatcher := reconciler.watchers[hub.Name]
	require.NotSame(t, secondWatcher.queue, thirdWatcher.queue,
		"changed kubeconfig bytes must replace the watcher even if Secret version is unchanged")
	require.True(t, secondWatcher.queue.ShuttingDown(), "replaced watcher queue must stop")
	replacement := hub.DeepCopy()
	replacement.UID = "replacement"
	require.NoError(t, reconciler.ensureInformerWithSearch(replacement, 4, secondDigest, remote, search, "https://search-b.example/graphql"))
	require.NotSame(t, thirdWatcher.queue, reconciler.watchers[hub.Name].queue)
	require.True(t, thirdWatcher.queue.ShuttingDown(), "a recreated Hub needs its own watcher")

	reconciler.stopWatcher(hub.Name)
}

func TestMaaSReadyPolicyInformerQueuesInitialAndUpdatedPolicy(t *testing.T) {
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		maasPolicyGVR: "PolicyList",
	})
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[bool]())
	t.Cleanup(queue.ShutDown)
	watchRegistered := make(chan struct{})
	var watchRegisteredOnce sync.Once
	remote.PrependWatchReactor("policies", func(k8stesting.Action) (bool, watch.Interface, error) {
		policyWatch, err := remote.Tracker().Watch(maasPolicyGVR, maasReadyPolicyNamespace)
		if err == nil {
			watchRegisteredOnce.Do(func() { close(watchRegistered) })
		}
		return true, policyWatch, err
	})
	informer, err := newMaaSReadyPolicyInformer(remote, queue)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	runMaaSReadyPolicyInformer(ctx, informer, queue)
	require.Eventually(t, informer.HasSynced, maasTestWatchdog(t), time.Millisecond,
		"the ready Policy informer should complete its initial list")
	require.Eventually(t, func() bool { return queue.Len() > 0 }, maasTestWatchdog(t), time.Millisecond,
		"an empty initial Policy snapshot should still enqueue provisioning refresh")
	initial, shutdown := queue.Get()
	require.False(t, shutdown)
	queue.Forget(initial)
	queue.Done(initial)
	select {
	case <-watchRegistered:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("the ready Policy watch was not registered")
	}

	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1", "kind": "Policy",
		"metadata": map[string]any{
			"name": maasReadyPolicyName, "namespace": maasReadyPolicyNamespace, "resourceVersion": "1",
		},
	}}
	_, err = remote.Resource(maasPolicyGVR).Namespace(maasReadyPolicyNamespace).Create(ctx, policy, metav1.CreateOptions{})
	require.NoError(t, err)
	assertMaaSPolicyRefreshQueued(t, queue)

	updatedPolicy := policy.DeepCopy()
	updatedPolicy.SetResourceVersion("2")
	_, err = remote.Resource(maasPolicyGVR).Namespace(maasReadyPolicyNamespace).Update(ctx, updatedPolicy, metav1.UpdateOptions{})
	require.NoError(t, err)
	assertMaaSPolicyRefreshQueued(t, queue)
}

func TestMaaSPolicyWatchBoundsStalledHandshake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parentCtx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		watcher := boundedMaaSWatch(func(ctx context.Context, _ metav1.ListOptions) (watch.Interface, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, 10*time.Millisecond)

		_, err := watcher(parentCtx, metav1.ListOptions{})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, parentCtx.Err(), "the independent test deadline must remain available")
	})
}

func TestMaaSPolicyRefreshReadsCurrentPolicyAndUpdatesSpoke(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	registration := workloadClusters.registrations[key.registrationID]
	registration.GetStatus().GetMaasSpokeStatus().GetManagedCluster().SetProvisioning("Compliant")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	status := privateWorkloadClusterStatus(projected.Status)
	projected.Generation = 8
	projected.Status.ObservedGeneration = 7
	setCondition(status, labelsReconciledCondition, workloadClusterStatusTrue, "LabelsApplied", "previous generation")
	setCondition(status, "Available", workloadClusterStatusFalse, maasHubWatchUnavailableReason, "watch unavailable")
	setCondition(status, "Unreachable", workloadClusterStatusTrue, maasHubWatchUnavailableReason, "watch unavailable")
	projected.Status = kubernetesWorkloadClusterStatus(status)
	projected.Status.ObservedGeneration = 7
	require.NoError(t, client.Status().Update(t.Context(), projected))
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1", "kind": "Policy",
		"metadata": map[string]any{"name": maasReadyPolicyName, "namespace": maasReadyPolicyNamespace},
		"status": map[string]any{"status": []any{
			map[string]any{"clustername": "site-a", "compliant": "NonCompliant"},
		}},
	}}
	remote := maasSearchRemote(managedCluster, policy)
	hub := getWorkloadClusterForTest(t, client, "hub")
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	require.NoError(t, reconciler.refreshMaaSProvisioning(t.Context(), hub, remote))
	projected = getWorkloadClusterForTest(t, client, key.registrationID)
	require.Equal(t, "NonCompliant", projected.Status.MaaSSpokeStatus.ManagedCluster.Provisioning)
	require.Equal(t, int64(7), projected.Status.ObservedGeneration,
		"Policy-only writes must not advance the label feedback generation")
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, client, "osac", key.registrationID, labelsReconciledCondition).Status,
		"Policy-only writes must preserve the previous label condition without claiming it belongs to generation 8")
	require.Equal(t, metav1.ConditionFalse, projectedMaaSTestCondition(t, client, "osac", key.registrationID, "Available").Status,
		"a Policy-only update must preserve a watch outage")
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, client, "osac", key.registrationID, "Unreachable").Status)

	require.NoError(t, reconciler.reconcileManagedCluster(t.Context(), hub, remote, managedCluster, false))
	require.Equal(t, "NonCompliant", getWorkloadClusterForTest(t, client, key.registrationID).
		Status.MaaSSpokeStatus.ManagedCluster.Provisioning,
		"an ordinary observation must preserve the projected Policy value while Fulfillment feedback catches up")
}

func TestSpokePolicyRefreshUsesProjectionObservedForStatusWrite(t *testing.T) {
	registration, _ := testProjectedMaaSSpokeRegistration(t, "spoke-id", "registered-spoke", "identity")
	projected := testProjectedSpokeForRegistration(t, registration, "identity")
	projected.Generation = 2
	projected.Status.ObservedGeneration = 1
	projected.Status.MaaSSpokeStatus.ManagedCluster.State = "READY"
	oldProjection := projected.DeepCopy()
	oldProjection.Generation = 1
	require.False(t, spokeNeedsMaaSPolicyRefresh(oldProjection, nil),
		"the old generation should have no other reason to refresh Policy")
	require.True(t, spokeNeedsMaaSPolicyRefresh(projected, nil),
		"only the generation mismatch should request a Policy refresh")
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	baseClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(projected).
		WithObjects(projected, testObservationHub()).Build()
	reads := 0
	projectionReader := interceptor.NewClient(baseClient, interceptor.Funcs{
		Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, obj clnt.Object, opts ...clnt.GetOption) error {
			if key.Name == registration.GetId() && reads == 0 {
				reads++
				oldProjection.DeepCopyInto(obj.(*v1alpha1.WorkloadCluster))
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	workloadClusters := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{
		registration.GetId(): registration,
	}}
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: baseClient, projectionReader: projectionReader, WorkloadClustersClient: workloadClusters, namespace: "osac",
	}
	managedCluster := testIdentityManagedCluster("identity", nil)
	managedCluster.SetName("registered-spoke")
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)

	needsPolicyRefresh, matched, observationEstablished, err := reconciler.reconcileManagedClusterWithProvisioning(
		t.Context(), testObservationHub(), remote, managedCluster, false, nil, nil,
	)

	require.NoError(t, err)
	require.True(t, matched)
	require.True(t, observationEstablished)
	require.True(t, needsPolicyRefresh,
		"the newer projected generation used for the status write still needs its Policy snapshot")
	stored := getWorkloadClusterForTest(t, baseClient, registration.GetId())
	require.Equal(t, int64(2), stored.Status.ObservedGeneration)
}

func TestEnqueueRegisteredSpokeSkipsSuspendedWatcher(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke-id", "identity")
	registration.GetSpec().GetMaasSpokeConfig().SetMaasHub(
		privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
	)
	reconciler := &MaaSWorkloadClusterReconciler{watchers: map[string]maasHubWatcher{
		"hub-id": {searchEndpoint: "https://search.example/graphql"},
	}}

	require.NotPanics(t, func() { reconciler.enqueueRegisteredSpoke(registration) },
		"a suspended watcher has no queue; the next recovery snapshot will include this spoke")
}

func TestSpokeNeedsMaaSPolicyRefreshForNewAndRecoveredObservation(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke", "pinned-identity")
	projected := testProjectedSpokeForRegistration(t, registration, "pinned-identity")

	// A pinned identity can be present before the first successful observation.
	require.True(t, spokeNeedsMaaSPolicyRefresh(projected, nil))

	projected.Status.MaaSSpokeStatus.ManagedCluster.State = "READY"
	require.False(t, spokeNeedsMaaSPolicyRefresh(projected, nil))
	projected.Generation = 2
	projected.Status.ObservedGeneration = 1
	require.True(t, spokeNeedsMaaSPolicyRefresh(projected, nil),
		"a newly projected spec generation needs a fresh Policy observation")
	projected.Status.ObservedGeneration = projected.Generation

	projected.Status.Conditions = append(projected.Status.Conditions,
		v1alpha1.WorkloadClusterCondition{Type: availableCondition, Reason: managedClusterNotFoundReason})
	require.True(t, spokeNeedsMaaSPolicyRefresh(projected, nil),
		"a recovered ManagedCluster needs a fresh Policy observation even when its identity was already pinned")
}

func TestSpokeNeedsMaaSPolicyRefreshWhenPinnedIdentityReturns(t *testing.T) {
	registration := testMaaSSpokeRegistration("spoke", "pinned-identity")
	projected := testProjectedSpokeForRegistration(t, registration, "pinned-identity")
	projected.Status.MaaSSpokeStatus.ManagedCluster.State = "NOT_ACCEPTED"
	managedCluster := testIdentityManagedCluster("pinned-identity", nil)
	managedCluster.SetName("site-a")

	require.True(t, spokeNeedsMaaSPolicyRefresh(projected, managedCluster),
		"an accepted ManagedCluster returning with its pinned identity needs the current Policy value")

	replacement := testIdentityManagedCluster("replacement-identity", nil)
	replacement.SetName("site-a")
	require.False(t, spokeNeedsMaaSPolicyRefresh(projected, replacement),
		"a replacement identity must not inherit the pinned spoke's Policy state")
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False"},
	}, "status", "conditions"))
	require.False(t, spokeNeedsMaaSPolicyRefresh(projected, managedCluster),
		"a still-unaccepted ManagedCluster does not trigger the recovered-identity refresh")
}

func TestMaaSPolicyRefreshSkipsUnmanagedProjection(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	projected.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
	require.NoError(t, client.Update(t.Context(), projected))
	before := getWorkloadClusterForTest(t, client, key.registrationID).Status.DeepCopy()
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1", "kind": "Policy",
		"metadata": map[string]any{"name": maasReadyPolicyName, "namespace": maasReadyPolicyNamespace},
		"status": map[string]any{"status": []any{
			map[string]any{"clustername": "site-a", "compliant": "NonCompliant"},
		}},
	}}
	hub := getWorkloadClusterForTest(t, client, "hub")
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	require.NoError(t, reconciler.refreshMaaSProvisioning(t.Context(), hub, maasSearchRemote(managedCluster, policy)),
		"an unmanaged projection should not keep the Policy queue retrying")
	after := getWorkloadClusterForTest(t, client, key.registrationID)
	require.Equal(t, before, &after.Status, "an unmanaged projection must not receive Policy status updates")
}

func TestMaaSPolicyNotFoundDoesNotOverwriteNewerObservation(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, _ := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	registration := workloadClusters.registrations[key.registrationID]
	hub := getWorkloadClusterForTest(t, client, "hub")
	remote := maasSearchRemote()
	remote.PrependReactor("get", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		// A core observation completes after the Policy worker's initial projection
		// read, but before its delayed ManagedCluster NotFound is returned.
		latest := getWorkloadClusterForTest(t, client, key.registrationID)
		latest.Status.MaaSSpokeStatus.ManagedCluster.State = "READY"
		latest.Status.MaaSSpokeStatus.ManagedCluster.Provisioning = "Compliant"
		latest.Status.MaaSSpokeStatus.ManagedCluster.GPUs = &v1alpha1.MaaSGPUInventory{Total: 2}
		latest.Status.Conditions = append(latest.Status.Conditions, v1alpha1.WorkloadClusterCondition{
			Type: availableCondition, Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
		})
		require.NoError(t, client.Status().Update(t.Context(), latest))
		return true, nil, apierrors.NewNotFound(managedClusterGVR.GroupResource(), key.cluster)
	})
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	err := reconciler.updateSpokeProvisioning(t.Context(), hub, remote, registration, key.identity, "NonCompliant")
	require.Error(t, err)
	require.True(t, apierrors.IsConflict(err), "the stale Policy absence must conflict with the newer projection")

	latest := getWorkloadClusterForTest(t, client, key.registrationID)
	require.Equal(t, "READY", latest.Status.MaaSSpokeStatus.ManagedCluster.State)
	require.Equal(t, "Compliant", latest.Status.MaaSSpokeStatus.ManagedCluster.Provisioning)
	require.Equal(t, int32(2), latest.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total)
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, client, "osac", key.registrationID, availableCondition).Status)
}

func TestPolicyRefreshQueuedAfterObservationDespiteLabelPatchFailure(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	remote := maasSearchRemote(managedCluster)
	remote.PrependReactor("patch", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), key.cluster, errors.New("patch denied"))
	})
	hub := getWorkloadClusterForTest(t, client, "hub")
	policyQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[bool]())
	defer policyQueue.ShutDown()
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	err := reconciler.processMaaSSpokeQueueKey(t.Context(), hub, remote, key.cluster, nil, nil, policyQueue)
	require.ErrorContains(t, err, "patch denied")
	require.Equal(t, 1, policyQueue.Len(),
		"an identified observation should enqueue Policy refresh even when the label patch needs retry")
}

func TestPolicyRefreshQueuedAfterPinnedUnacceptedObservation(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminDenied"},
	}, "status", "conditions"))
	remote := maasSearchRemote(managedCluster)
	hub := getWorkloadClusterForTest(t, client, "hub")
	policyQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[bool]())
	defer policyQueue.ShutDown()
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	require.NoError(t, reconciler.processMaaSSpokeQueueKey(t.Context(), hub, remote, key.cluster, nil, nil, policyQueue))
	require.Equal(t, 1, policyQueue.Len(),
		"a successfully recorded unaccepted observation for a pinned identity needs the current Policy value")
}

func TestMaaSGPUSearchStatusWritePreservesObservedGeneration(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	projected.Generation = 8
	projected.Status.ObservedGeneration = 7
	projected.Status.Conditions = []v1alpha1.WorkloadClusterCondition{{
		Type: labelsReconciledCondition, Status: metav1.ConditionTrue, Reason: "LabelsApplied",
	}}
	require.NoError(t, client.Status().Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}
	inventory := privatev1.MaasGPUInventory_builder{Total: 4}.Build()

	require.NoError(t, reconciler.publishMaaSGPUInventory(t.Context(), maasSearchRemote(managedCluster), key, inventory,
		getWorkloadClusterForTest(t, client, key.registrationID)))
	updated := getWorkloadClusterForTest(t, client, key.registrationID)
	require.Equal(t, int64(7), updated.Status.ObservedGeneration)
	require.Equal(t, int32(4), updated.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total)
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, client, "osac", key.registrationID, labelsReconciledCondition).Status)
}

func TestMaaSGPUSearchFailureRetainsFreshAndClearsExpiredInventory(t *testing.T) {
	for _, test := range []struct {
		name     string
		age      time.Duration
		wantGPUs bool
	}{
		{name: "fresh inventory is retained", age: time.Minute, wantGPUs: true},
		{name: "expired inventory is cleared", age: maasGPUInventoryMaxAge + time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			updated := runMaaSGPUSearchFailure(t, test.age)
			if test.wantGPUs {
				require.Equal(t, int32(2), updated.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total,
					"a failed refresh retains a still-fresh successful inventory")
			} else {
				require.Nil(t, updated.Status.MaaSSpokeStatus.ManagedCluster.GPUs,
					"a failed refresh clears inventory older than the freshness window")
			}
		})
	}
}

func runMaaSGPUSearchFailure(t *testing.T, inventoryAge time.Duration) *v1alpha1.WorkloadCluster {
	t.Helper()
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	observedAt := metav1.NewTime(time.Now().Add(-inventoryAge))
	projected.Status.MaaSSpokeStatus.ManagedCluster.GPUs = &v1alpha1.MaaSGPUInventory{Total: 2, ObservedAt: &observedAt}
	require.NoError(t, client.Status().Update(t.Context(), projected))
	remote := maasSearchRemote(managedCluster,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	hub := getWorkloadClusterForTest(t, client, "hub")
	search := &maaSGPUSearchStub{err: errors.New("Search unavailable")}
	observedQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: searchQueue,
		done:                       make(chan maasGPUSearchKey, 1), after: make(chan time.Duration, 1), recordOnlyAfter: true,
	}
	workerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		searchQueue.ShutDown()
		select {
		case <-workerDone:
		case <-time.After(maasTestWatchdog(t)):
			t.Error("Search worker did not stop during test cleanup")
		}
	})
	go func() {
		defer close(workerDone)
		(&MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}).runMaaSGPUSearchQueue(
			watchCtx, "hub", hub.UID, remote, "https://search.example/searchapi/graphql", search, observedQueue,
		)
	}()
	searchQueue.Add(key)
	select {
	case <-observedQueue.after:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search failure did not complete and schedule its next refresh")
	}
	return getWorkloadClusterForTest(t, client, key.registrationID)
}

func TestMaaSGPURefreshDelayTracksInventoryExpiry(t *testing.T) {
	now := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	observedAt := metav1.NewTime(now.Add(-4 * time.Minute))
	projected := &v1alpha1.WorkloadCluster{Status: v1alpha1.WorkloadClusterStatus{
		MaaSSpokeStatus: &v1alpha1.MaaSSpokeStatus{ManagedCluster: &v1alpha1.MaaSManagedClusterStatus{
			GPUs: &v1alpha1.MaaSGPUInventory{ObservedAt: &observedAt},
		}},
	}}

	require.Equal(t, time.Minute, maaSGPURefreshDelay(projected, now))
	observedAt = metav1.NewTime(now.Add(-4*time.Minute - 30*time.Second))
	require.Equal(t, 30*time.Second, maaSGPURefreshDelay(projected, now))
	observedAt = metav1.NewTime(now.Add(-6 * time.Minute))
	require.Equal(t, time.Minute, maaSGPURefreshDelay(projected, now),
		"an already expired inventory is cleared now and resumes the normal refresh cadence")
}

func TestMaaSGPUInventoryExpiresOnlyForCurrentManagedCluster(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	observedAt := metav1.NewTime(time.Now().Add(-6 * time.Minute))
	projected.Status.MaaSSpokeStatus.ManagedCluster.GPUs = &v1alpha1.MaaSGPUInventory{Total: 2, ObservedAt: &observedAt}
	require.NoError(t, client.Status().Update(t.Context(), projected))
	remote := maasSearchRemote(managedCluster)
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}
	projected = getWorkloadClusterForTest(t, client, key.registrationID)

	require.NoError(t, reconciler.expireMaaSGPUInventory(t.Context(), remote, key, projected, time.Now()))
	updated := getWorkloadClusterForTest(t, client, key.registrationID)
	require.Nil(t, updated.Status.MaaSSpokeStatus.ManagedCluster.GPUs)

	projected = getWorkloadClusterForTest(t, client, key.registrationID)
	projected.Status.MaaSSpokeStatus.ManagedCluster.GPUs = &v1alpha1.MaaSGPUInventory{Total: 4, ObservedAt: &observedAt}
	require.NoError(t, client.Status().Update(t.Context(), projected))
	changed := managedCluster.DeepCopy()
	require.NoError(t, unstructured.SetNestedSlice(changed.Object, []any{
		map[string]any{"name": managedClusterIdentityClaim, "value": "different-identity"},
	}, "status", "clusterClaims"))
	remote = maasSearchRemote(changed)
	projected = getWorkloadClusterForTest(t, client, key.registrationID)
	require.NoError(t, reconciler.expireMaaSGPUInventory(t.Context(), remote, key, projected, time.Now()))
	updated = getWorkloadClusterForTest(t, client, key.registrationID)
	require.Equal(t, int32(4), updated.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total,
		"an expired answer is preserved when the key no longer owns the ManagedCluster identity")
}

func TestMaaSGPUSearchOwnershipReadFailurePreservesInventory(t *testing.T) {
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	observedAt := metav1.NewTime(time.Now())
	projected.Status.MaaSSpokeStatus.ManagedCluster.GPUs = &v1alpha1.MaaSGPUInventory{Total: 2, ObservedAt: &observedAt}
	require.NoError(t, client.Status().Update(t.Context(), projected))
	remote := maasSearchRemote(managedCluster,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	hub := getWorkloadClusterForTest(t, client, "hub")
	search := &maaSGPUSearchStub{}
	observedQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: searchQueue, done: make(chan maasGPUSearchKey, 1),
		after: make(chan time.Duration, 1), recordOnlyAfter: true,
	}
	workerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		searchQueue.ShutDown()
		select {
		case <-workerDone:
		case <-time.After(maasTestWatchdog(t)):
			t.Error("Search worker did not stop during test cleanup")
		}
	})
	go func() {
		defer close(workerDone)
		(&MaaSWorkloadClusterReconciler{
			Client: client, WorkloadClustersClient: &failFirstWorkloadClusterGet{WorkloadClustersClient: workloadClusters}, namespace: "osac",
		}).runMaaSGPUSearchQueue(
			watchCtx, "hub", hub.UID, remote, "https://search.example/searchapi/graphql", search, observedQueue,
		)
	}()
	searchQueue.Add(key)
	select {
	case <-observedQueue.after:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search worker did not schedule its next refresh")
	}
	select {
	case <-observedQueue.done:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search worker did not finish the ownership read failure")
	}
	require.Empty(t, search.clusters, "Search must not run when the ownership check failed")
	require.Equal(t, int32(2), getWorkloadClusterForTest(t, client, key.registrationID).Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total,
		"an ownership read failure does not establish that the Search source failed")
}

type failFirstWorkloadClusterGet struct {
	privatev1.WorkloadClustersClient
	calls atomic.Int32
}

func (c *failFirstWorkloadClusterGet) Get(
	ctx context.Context, request *privatev1.WorkloadClustersGetRequest, options ...grpc.CallOption,
) (*privatev1.WorkloadClustersGetResponse, error) {
	if c.calls.Add(1) == 1 {
		return nil, grpcstatus.Error(codes.Unavailable, "temporary registration read failure")
	}
	return c.WorkloadClustersClient.Get(ctx, request, options...)
}

func TestMaaSGPUSearchDoesNotPublishForObservedDeacceptance(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	projected.Status.MaaSSpokeStatus.ManagedCluster.State = "NOT_ACCEPTED"
	require.NoError(t, client.Status().Update(t.Context(), projected))
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}
	inventory := privatev1.MaasGPUInventory_builder{Total: 4}.Build()

	require.NoError(t, reconciler.publishMaaSGPUInventory(t.Context(), maasSearchRemote(managedCluster), key, inventory,
		getWorkloadClusterForTest(t, client, key.registrationID)))
	require.Nil(t, getWorkloadClusterForTest(t, client, key.registrationID).Status.MaaSSpokeStatus.ManagedCluster.GPUs,
		"an in-flight result must not repopulate inventory after deacceptance was observed")
}

func TestMaaSGPUSearchDoesNotPublishInventoryAfterLiveIdentityChanges(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity-a"}
	client, workloadClusters, _ := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	replacement := testIdentityManagedCluster("identity-b", nil)
	replacement.SetName(key.cluster)
	remote := maasSearchRemote(replacement)
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}
	inventory := privatev1.MaasGPUInventory_builder{Total: 4}.Build()

	require.NoError(t, reconciler.publishMaaSGPUInventory(t.Context(), remote, key, inventory,
		getWorkloadClusterForTest(t, client, key.registrationID)))
	require.Nil(t, getWorkloadClusterForTest(t, client, key.registrationID).Status.MaaSSpokeStatus.ManagedCluster.GPUs,
		"Search results for a previous ManagedCluster identity must not be published")
}

func TestMaaSGPUSearchDoesNotPublishInventoryAfterLiveDeacceptance(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, _ := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	managedCluster := testIdentityManagedCluster(key.identity, nil)
	managedCluster.SetName(key.cluster)
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminDenied"},
	}, "status", "conditions"))
	remote := maasSearchRemote(managedCluster)
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}
	inventory := privatev1.MaasGPUInventory_builder{Total: 4}.Build()

	require.NoError(t, reconciler.publishMaaSGPUInventory(t.Context(), remote, key, inventory,
		getWorkloadClusterForTest(t, client, key.registrationID)))
	require.Nil(t, getWorkloadClusterForTest(t, client, key.registrationID).Status.MaaSSpokeStatus.ManagedCluster.GPUs,
		"the final remote read must reject inventory after ACM revokes acceptance")
}

func TestMaaSPolicyRefreshContinuesAfterOneSpokeFails(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "a-spoke", cluster: "site-a", identity: "identity-a"}
	client, workloadClusters, managedClusterA := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	registrationB := testMaaSSpokeRegistration("b-spoke", "identity-b")
	registrationB.GetMetadata().SetName("site-b")
	registrationB.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: "source-hub"}.Build())
	registrationB.GetSpec().SetClusterTypes([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE})
	registrationB.GetSpec().GetMaasSpokeConfig().SetMaasHub(
		privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
	)
	registrationB.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName("site-b")
	workloadClusters.registrations[registrationB.GetId()] = registrationB
	require.NoError(t, client.Create(t.Context(), testProjectedSpokeForRegistration(t, registrationB, "identity-b")))
	managedClusterB := testIdentityManagedCluster("identity-b", nil)
	managedClusterB.SetName("site-b")
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1", "kind": "Policy",
		"metadata": map[string]any{"name": maasReadyPolicyName, "namespace": maasReadyPolicyNamespace},
		"status": map[string]any{"status": []any{
			map[string]any{"clustername": "site-a", "compliant": "NonCompliant"},
			map[string]any{"clustername": "site-b", "compliant": "NonCompliant"},
		}},
	}}
	remote := maasSearchRemote(managedClusterA, managedClusterB, policy)
	hub := getWorkloadClusterForTest(t, client, "hub")
	reconciler := &MaaSWorkloadClusterReconciler{
		Client:                 failProjectedWorkloadClusterGet{Client: client, name: key.registrationID},
		WorkloadClustersClient: workloadClusters, namespace: "osac",
	}

	err := reconciler.refreshMaaSProvisioning(t.Context(), hub, remote)
	require.ErrorContains(t, err, "injected projection read failure")
	require.Empty(t, getWorkloadClusterForTest(t, client, key.registrationID).Status.MaaSSpokeStatus.ManagedCluster.Provisioning)
	require.Equal(t, "NonCompliant", getWorkloadClusterForTest(t, client, registrationB.GetId()).
		Status.MaaSSpokeStatus.ManagedCluster.Provisioning,
		"one failed spoke must not prevent later Policy updates")
}

func TestMaaSPolicyRefreshMarksMissingManagedClusterForReturn(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, _ := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	projected.Status.MaaSSpokeStatus.ManagedCluster.State = "READY"
	projected.Status.MaaSSpokeStatus.ManagedCluster.Provisioning = "Compliant"
	require.NoError(t, client.Status().Update(t.Context(), projected))
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1", "kind": "Policy",
		"metadata": map[string]any{"name": maasReadyPolicyName, "namespace": maasReadyPolicyNamespace},
		"status": map[string]any{"status": []any{
			map[string]any{"clustername": "site-a", "compliant": "NonCompliant"},
		}},
	}}
	hub := getWorkloadClusterForTest(t, client, "hub")
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac",
	}

	remote := maasSearchRemote(policy)
	require.NoError(t, reconciler.refreshMaaSProvisioning(t.Context(), hub, remote),
		"an absent ManagedCluster must not make unrelated Hub Policy work retry")
	missing := getWorkloadClusterForTest(t, client, key.registrationID)
	require.Empty(t, missing.Status.MaaSSpokeStatus.ManagedCluster.Provisioning,
		"the absent ManagedCluster clears stale projected provisioning state")
	require.Equal(t, managedClusterNotFoundReason,
		projectedMaaSTestCondition(t, client, "osac", key.registrationID, availableCondition).Reason,
		"the missing read leaves a condition that requests a Policy refresh when the spoke returns")

	managedCluster := testIdentityManagedCluster(key.identity, nil)
	managedCluster.SetName(key.cluster)
	_, err := remote.Resource(managedClusterGVR).Create(t.Context(), managedCluster, metav1.CreateOptions{})
	require.NoError(t, err)
	policyQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[bool]())
	defer policyQueue.ShutDown()
	require.NoError(t, reconciler.processMaaSSpokeQueueKey(t.Context(), hub, remote, key.cluster, nil, nil, policyQueue))
	require.Equal(t, 1, policyQueue.Len(),
		"the core observation queues Policy refresh when the accepted pinned identity returns")
	require.NoError(t, reconciler.refreshMaaSProvisioning(t.Context(), hub, remote))
	require.Equal(t, "NonCompliant", getWorkloadClusterForTest(t, client, key.registrationID).
		Status.MaaSSpokeStatus.ManagedCluster.Provisioning,
		"the returning spoke receives the latest Policy value")
}

func TestMaaSPolicyRefreshSkipsReplacedManagedClusterIdentity(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity-a"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	registration := workloadClusters.registrations[key.registrationID]
	registration.GetStatus().GetMaasSpokeStatus().GetManagedCluster().SetProvisioning("Compliant")
	projected := getWorkloadClusterForTest(t, client, key.registrationID)
	projected.Status.MaaSSpokeStatus.ManagedCluster.Provisioning = "Compliant"
	require.NoError(t, client.Status().Update(t.Context(), projected))
	require.NoError(t, unstructured.SetNestedSlice(managedCluster.Object, []any{
		map[string]any{"name": managedClusterIdentityClaim, "value": "identity-b"},
	}, "status", "clusterClaims"))
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1", "kind": "Policy",
		"metadata": map[string]any{"name": maasReadyPolicyName, "namespace": maasReadyPolicyNamespace},
		"status": map[string]any{"status": []any{
			map[string]any{"clustername": "site-a", "compliant": "NonCompliant"},
		}},
	}}
	remote := maasSearchRemote(managedCluster, policy)
	hub := getWorkloadClusterForTest(t, client, "hub")
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	require.NoError(t, reconciler.refreshMaaSProvisioning(t.Context(), hub, remote))
	require.Equal(t, "Compliant", getWorkloadClusterForTest(t, client, key.registrationID).
		Status.MaaSSpokeStatus.ManagedCluster.Provisioning,
		"name-keyed Policy data must not be attached to a replacement identity")
}

func TestMaaSPolicyRefreshDoesNotApplySnapshotToNewRegistration(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "a-spoke", cluster: "site-a", identity: "identity-a"}
	client, workloadClusters, managedClusterA := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	registrationB := testMaaSSpokeRegistration("b-spoke", "identity-b")
	registrationB.GetMetadata().SetName("site-b")
	registrationB.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: "source-hub"}.Build())
	registrationB.GetSpec().SetClusterTypes([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE})
	registrationB.GetSpec().GetMaasSpokeConfig().SetMaasHub(
		privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
	)
	registrationB.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName("site-b")
	projectedB := testProjectedSpokeForRegistration(t, registrationB, "identity-b")
	managedClusterB := testIdentityManagedCluster("identity-b", nil)
	managedClusterB.SetName("site-b")
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1", "kind": "Policy",
		"metadata": map[string]any{"name": maasReadyPolicyName, "namespace": maasReadyPolicyNamespace},
		"status": map[string]any{"status": []any{
			map[string]any{"clustername": "site-a", "compliant": "NonCompliant"},
			map[string]any{"clustername": "site-b", "compliant": "NonCompliant"},
		}},
	}}
	remote := maasSearchRemote(managedClusterA, managedClusterB, policy)
	var projectionErr error
	remote.PrependReactor("get", "policies", func(k8stesting.Action) (bool, runtime.Object, error) {
		workloadClusters.mu.Lock()
		workloadClusters.registrations[registrationB.GetId()] = proto.Clone(registrationB).(*privatev1.WorkloadCluster)
		workloadClusters.mu.Unlock()
		projectionErr = client.Create(t.Context(), projectedB)
		return false, nil, nil
	})
	hub := getWorkloadClusterForTest(t, client, "hub")
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	require.NoError(t, reconciler.refreshMaaSProvisioning(t.Context(), hub, remote))
	require.NoError(t, projectionErr)
	require.Empty(t, getWorkloadClusterForTest(t, client, registrationB.GetId()).Status.MaaSSpokeStatus.ManagedCluster.Provisioning,
		"a registration created after the refresh snapshot must wait for the next Policy observation")
}

type failProjectedWorkloadClusterGet struct {
	clnt.Client
	name string
}

func (c failProjectedWorkloadClusterGet) Get(
	ctx context.Context, key clnt.ObjectKey, object clnt.Object, options ...clnt.GetOption,
) error {
	if key.Name == c.name {
		return errors.New("injected projection read failure")
	}
	return c.Client.Get(ctx, key, object, options...)
}

func assertMaaSPolicyRefreshQueued(t *testing.T, queue workqueue.TypedRateLimitingInterface[bool]) {
	t.Helper()
	require.Eventually(t, func() bool { return queue.Len() > 0 }, maasTestWatchdog(t), time.Millisecond,
		"a Policy add or update should enqueue a provisioning refresh")
	key, shutdown := queue.Get()
	require.False(t, shutdown)
	require.True(t, key)
	queue.Forget(key)
	queue.Done(key)
}

func observeMaaSStatusWriteDuring(
	base clnt.Client, objectName string, requestInFlight func() bool, matchesStatus func(clnt.Object) bool, observed *atomic.Bool,
) clnt.Client {
	return observingMaaSStatusClient{
		Client: base, objectName: objectName, requestInFlight: requestInFlight,
		matchesStatus: matchesStatus, observed: observed,
	}
}

type observingMaaSStatusClient struct {
	clnt.Client
	objectName      string
	requestInFlight func() bool
	matchesStatus   func(clnt.Object) bool
	observed        *atomic.Bool
}

func (c observingMaaSStatusClient) Status() clnt.SubResourceWriter {
	return observingMaaSStatusWriter{
		SubResourceWriter: c.Client.Status(), objectName: c.objectName,
		requestInFlight: c.requestInFlight, matchesStatus: c.matchesStatus, observed: c.observed,
	}
}

type observingMaaSStatusWriter struct {
	clnt.SubResourceWriter
	objectName      string
	requestInFlight func() bool
	matchesStatus   func(clnt.Object) bool
	observed        *atomic.Bool
}

func (w observingMaaSStatusWriter) Patch(
	ctx context.Context, obj clnt.Object, patch clnt.Patch, options ...clnt.SubResourcePatchOption,
) error {
	if obj.GetName() == w.objectName && w.matchesStatus(obj) && w.requestInFlight() {
		w.observed.Store(true)
	}
	return w.SubResourceWriter.Patch(ctx, obj, patch, options...)
}

func (w observingMaaSStatusWriter) Update(
	ctx context.Context, obj clnt.Object, options ...clnt.SubResourceUpdateOption,
) error {
	if obj.GetName() == w.objectName && w.matchesStatus(obj) && w.requestInFlight() {
		w.observed.Store(true)
	}
	return w.SubResourceWriter.Update(ctx, obj, options...)
}

func maaSTestWorkloadClusterOffline(obj clnt.Object) bool {
	workloadCluster, ok := obj.(*v1alpha1.WorkloadCluster)
	return ok && workloadCluster.Status.MaaSSpokeStatus != nil &&
		workloadCluster.Status.MaaSSpokeStatus.ManagedCluster != nil &&
		workloadCluster.Status.MaaSSpokeStatus.ManagedCluster.State == "OFFLINE"
}

func TestSafeMaaSErrorForLogPreservesOnlyKnownKubernetesReasons(t *testing.T) {
	known := &apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonForbidden}}
	unknown := &apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReason("https://hub-api.internal:6443")}}

	require.Equal(t, "Forbidden", safeMaaSErrorForLog(known).Error())
	require.Equal(t, "remote request failed", safeMaaSErrorForLog(unknown).Error())
	require.NotContains(t, safeMaaSErrorForLog(unknown).Error(), "hub-api.internal")
}

func TestMaaSGPUSearchWorkerDoesNotBlockSpokeQueueAndRequeuesAfterRefresh(t *testing.T) {
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	spokeQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
	searchKey := maasGPUSearchKey{registrationID: "a-search-registration", cluster: "slow-search", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, searchKey, "hub", "slow-search", "slow-search")
	otherRegistration := testMaaSSpokeRegistration("z-other-registration", "other-identity")
	otherRegistration.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: "source-hub"}.Build())
	otherRegistration.GetSpec().SetClusterTypes([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE})
	otherRegistration.GetSpec().GetMaasSpokeConfig().SetMaasHub(
		privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
	)
	otherRegistration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName("other-cluster")
	otherProjected := testProjectedSpokeForRegistration(t, otherRegistration, "other-identity")
	require.NoError(t, client.Create(t.Context(), otherProjected))
	workloadClusters.mu.Lock()
	workloadClusters.registrations[otherRegistration.GetId()] = otherRegistration
	workloadClusters.mu.Unlock()
	otherManagedCluster := testIdentityManagedCluster("other-identity", nil)
	otherManagedCluster.SetName("other-cluster")
	otherConditions, _, err := unstructured.NestedSlice(otherManagedCluster.Object, "status", "conditions")
	require.NoError(t, err)
	otherConditions = append(otherConditions, map[string]any{"type": "ManagedClusterJoined", "status": "True"})
	require.NoError(t, unstructured.SetNestedSlice(otherManagedCluster.Object, otherConditions, "status", "conditions"))
	remote := maasSearchRemote(managedCluster, otherManagedCluster,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	searchEndpoint := "https://search.example/searchapi/graphql"
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	search := &blockedMaaSGPUSearch{
		entered: entered,
		release: release,
	}
	searchQueue.Add(searchKey)
	coreWorkerDone := make(chan struct{})
	searchWorkerDone := make(chan struct{})
	searchBlockedAtStatusWrite := atomic.Bool{}
	t.Cleanup(func() {
		cancel()
		closeRelease()
		searchQueue.ShutDown()
		spokeQueue.ShutDown()
		for name, done := range map[string]<-chan struct{}{
			"core": coreWorkerDone, "Search": searchWorkerDone,
		} {
			select {
			case <-done:
			case <-time.After(maasTestWatchdog(t)):
				t.Errorf("%s worker did not stop during test cleanup", name)
			}
		}
	})
	go func() {
		defer close(coreWorkerDone)
		hub := &v1alpha1.WorkloadCluster{}
		if err := client.Get(watchCtx, types.NamespacedName{Namespace: "osac", Name: "hub"}, hub); err != nil {
			t.Errorf("get projected Hub: %v", err)
			return
		}
		reconciler := &MaaSWorkloadClusterReconciler{
			Client:                 observeMaaSStatusWriteDuring(client, otherRegistration.GetId(), search.requestInFlight, maaSTestWorkloadClusterOffline, &searchBlockedAtStatusWrite),
			WorkloadClustersClient: workloadClusters, namespace: "osac",
		}
		go func() {
			defer close(searchWorkerDone)
			reconciler.runMaaSGPUSearchQueue(watchCtx, "hub", hub.UID, remote, searchEndpoint, search, searchQueue)
		}()
		reconciler.runManagedClusterQueueWithSearch(
			hub, remote, search, spokeQueue, searchQueue, nil,
		)
	}()
	spokeQueue.Add(maasQueueKey{
		health:   watchCtx,
		recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)},
	})
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		object := &v1alpha1.WorkloadCluster{}
		if !assert.NoError(collect, client.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: "hub"}, object)) {
			return
		}
		for _, condition := range object.Status.Conditions {
			if condition.Type == "Available" && condition.Status == metav1.ConditionTrue {
				return
			}
		}
		collect.Errorf("Hub status is not Available=True yet")
	}, maasTestWatchdog(t), time.Millisecond, "core worker should recover the Hub before reconciling spokes")
	select {
	case <-entered:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search worker did not start")
	}
	var preRefresh *v1alpha1.WorkloadCluster
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		object := &v1alpha1.WorkloadCluster{}
		if !assert.NoError(collect, client.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: searchKey.registrationID}, object)) {
			return
		}
		if object.Status.MaaSSpokeStatus == nil || object.Status.MaaSSpokeStatus.ManagedCluster == nil ||
			object.Status.MaaSSpokeStatus.ManagedCluster.GPUs != nil {
			collect.Errorf("pre-refresh spoke observation is not ready yet")
			return
		}
		for _, condition := range object.Status.Conditions {
			if condition.Type == "ManagedClusterReconciled" && condition.Status == metav1.ConditionTrue {
				preRefresh = object
				return
			}
		}
		collect.Errorf("pre-refresh spoke reconciliation is not complete yet")
	}, maasTestWatchdog(t), time.Millisecond, "core reconciliation should publish the pre-refresh status")
	require.Nil(t, preRefresh.Status.MaaSSpokeStatus.ManagedCluster.GPUs,
		"the inventory must remain absent until the blocked Search refresh completes")

	otherManagedCluster, err = remote.Resource(managedClusterGVR).Get(t.Context(), "other-cluster", metav1.GetOptions{})
	require.NoError(t, err)
	otherConditions, _, err = unstructured.NestedSlice(otherManagedCluster.Object, "status", "conditions")
	require.NoError(t, err)
	for _, raw := range otherConditions {
		condition, ok := raw.(map[string]any)
		if ok && condition["type"] == "ManagedClusterConditionAvailable" {
			condition["status"] = "False"
			condition["message"] = "offline"
		}
	}
	require.NoError(t, unstructured.SetNestedSlice(otherManagedCluster.Object, otherConditions, "status", "conditions"))
	_, err = remote.Resource(managedClusterGVR).Update(t.Context(), otherManagedCluster, metav1.UpdateOptions{})
	require.NoError(t, err)
	spokeQueue.Add(maasQueueKey{spoke: "other-cluster"})
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		object := &v1alpha1.WorkloadCluster{}
		if !assert.NoError(collect, client.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: otherRegistration.GetId()}, object)) {
			return
		}
		if object.Status.MaaSSpokeStatus == nil || object.Status.MaaSSpokeStatus.ManagedCluster == nil ||
			object.Status.MaaSSpokeStatus.ManagedCluster.State != "OFFLINE" {
			collect.Errorf("other spoke has not reached OFFLINE status yet")
		}
	}, maasTestWatchdog(t), time.Millisecond,
		"the real core worker must reconcile another spoke while Search is blocked")
	require.True(t, searchBlockedAtStatusWrite.Load(),
		"the Search request should still be blocked when the other spoke status is written")

	closeRelease()
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		object := &v1alpha1.WorkloadCluster{}
		if !assert.NoError(collect, client.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: searchKey.registrationID}, object)) {
			return
		}
		if object.Status.MaaSSpokeStatus == nil || object.Status.MaaSSpokeStatus.ManagedCluster == nil ||
			object.Status.MaaSSpokeStatus.ManagedCluster.GPUs == nil ||
			object.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total != 1 {
			collect.Errorf("refreshed GPU inventory has not been published yet")
		}
	}, maasTestWatchdog(t), time.Millisecond, "refreshed inventory must trigger a core reconciliation")
	cluster := search.lastQuery()
	require.Equal(t, "slow-search", cluster)
}

func TestMaaSGPUSearchFailureSchedulesNextPeriodicRefresh(t *testing.T) {
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	key := maasGPUSearchKey{registrationID: "spoke-registration", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	remote := maasSearchRemote(managedCluster,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	hub := getWorkloadClusterForTest(t, client, "hub")
	search := &maaSGPUSearchStub{err: errors.New("Search unavailable")}
	observedQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: searchQueue,
		done:                       make(chan maasGPUSearchKey, 1), after: make(chan time.Duration, 1), recordOnlyAfter: true,
	}
	workerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		searchQueue.ShutDown()
		select {
		case <-workerDone:
		case <-time.After(maasTestWatchdog(t)):
			t.Error("Search worker did not stop during test cleanup")
		}
	})
	go func() {
		defer close(workerDone)
		(&MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}).runMaaSGPUSearchQueue(
			watchCtx, "hub", hub.UID, remote, "https://search.example/searchapi/graphql", search, observedQueue,
		)
	}()
	searchQueue.Add(key)
	select {
	case delay := <-observedQueue.after:
		require.Equal(t, maasGPURefreshInterval, delay)
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search failure did not schedule the next periodic refresh")
	}
	require.Equal(t, []string{"site-a"}, search.clusters)
}

func TestMaaSGPUSearchWorkerUsesRegistrationNameWhenManagedClusterNameIsUnset(t *testing.T) {
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	key := maasGPUSearchKey{registrationID: "spoke-id", cluster: "site-a", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "")
	remote := maasSearchRemote(managedCluster,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	queried := make(chan struct{})
	search := &maaSGPUSearchStub{onQuery: func(string) { close(queried) }}
	workerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		searchQueue.ShutDown()
		select {
		case <-workerDone:
		case <-time.After(maasTestWatchdog(t)):
			t.Error("Search worker did not stop during test cleanup")
		}
	})
	go func() {
		defer close(workerDone)
		(&MaaSWorkloadClusterReconciler{
			Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac",
		}).runMaaSGPUSearchQueue(
			watchCtx, "hub", types.UID("hub-uid"), remote, "https://search.example/searchapi/graphql", search, searchQueue,
		)
	}()
	searchQueue.Add(key)
	select {
	case <-queried:
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search worker did not use the live registration name")
	}
	require.Equal(t, []string{"site-a"}, search.clusters)
}

type observingMaaSSearchQueue struct {
	workqueue.TypedRateLimitingInterface[maasGPUSearchKey]
	done            chan maasGPUSearchKey
	after           chan time.Duration
	onAddAfter      func(maasGPUSearchKey, time.Duration)
	recordOnlyAfter bool
	doneOnce        sync.Once
}

func (q *observingMaaSSearchQueue) AddAfter(key maasGPUSearchKey, delay time.Duration) {
	if q.onAddAfter != nil {
		q.onAddAfter(key, delay)
	}
	if q.after != nil {
		q.after <- delay
	}
	if !q.recordOnlyAfter {
		q.TypedRateLimitingInterface.AddAfter(key, delay)
	}
}

func (q *observingMaaSSearchQueue) Done(key maasGPUSearchKey) {
	q.TypedRateLimitingInterface.Done(key)
	q.doneOnce.Do(func() { q.done <- key })
}

func TestMaaSGPUSearchWorkerDropsRetryAfterSpokeProjectionIsRemoved(t *testing.T) {
	watchCtx, cancel := context.WithCancel(t.Context())
	searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
	key := maasGPUSearchKey{registrationID: "search-registration", cluster: "slow-search", identity: "identity"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "slow-search", "slow-search")
	remote := maasSearchRemote(managedCluster,
		maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
	)
	observedQueue := &observingMaaSSearchQueue{
		TypedRateLimitingInterface: searchQueue, done: make(chan maasGPUSearchKey, 1), after: make(chan time.Duration, 1),
		recordOnlyAfter: true,
	}
	search := &maaSGPUSearchStub{err: errors.New("temporary Search failure"), onQuery: func(string) {
		object := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: key.registrationID, Namespace: "osac"}}
		if err := client.Delete(t.Context(), object); err != nil {
			t.Errorf("delete projected spoke: %v", err)
		}
	}}
	workerDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		searchQueue.ShutDown()
		select {
		case <-workerDone:
		case <-time.After(maasTestWatchdog(t)):
			t.Error("Search worker did not stop during test cleanup")
		}
	})
	go func() {
		defer close(workerDone)
		(&MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}).runMaaSGPUSearchQueue(
			watchCtx, "hub", types.UID("hub-uid"), remote, "https://search.example/searchapi/graphql", search, observedQueue,
		)
	}()
	searchQueue.Add(key)
	select {
	case completed := <-observedQueue.done:
		require.Equal(t, key, completed)
	case <-time.After(maasTestWatchdog(t)):
		t.Fatal("Search worker did not finish the stale registration")
	}
	require.Equal(t, 0, searchQueue.NumRequeues(key), "a removed spoke must not have Search retries scheduled")
	require.Equal(t, []string{"slow-search"}, search.clusters)
	assertNoMaaSSearchRetry(t, observedQueue)
}

func TestMaaSGPUSearchRequiresCurrentHubAcceptance(t *testing.T) {
	key := maasGPUSearchKey{registrationID: "registration", cluster: "site-a", identity: "identity-a"}
	client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "site-a", "site-a")
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), managedCluster)
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}

	current, err := reconciler.maasGPUSearchKeyCurrent(t.Context(), "hub", "hub-uid", remote, key)
	require.NoError(t, err)
	require.True(t, current, "an accepted spoke with the pinned identity may refresh Search")

	require.NoError(t, unstructured.SetNestedField(managedCluster.Object, []any{
		map[string]any{"type": "HubAcceptedManagedCluster", "status": "False", "reason": "HubClusterAdminDenied"},
	}, "status", "conditions"))
	updated, err := remote.Resource(managedClusterGVR).Update(t.Context(), managedCluster, metav1.UpdateOptions{})
	require.NoError(t, err)
	current, err = reconciler.maasGPUSearchKeyCurrent(t.Context(), "hub", "hub-uid", remote, key)
	require.NoError(t, err)
	require.False(t, current, "a deaccepted spoke must not run, publish, or retry queued Search work")
	require.NotNil(t, updated)
}

func TestMaaSGPUSearchWorkerSkipsSearchWithoutTheWatchedHub(t *testing.T) {
	for _, test := range []struct {
		name      string
		unmanaged bool
	}{
		{name: "Hub becomes unmanaged", unmanaged: true},
		{name: "Hub is replaced with the same name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			watchCtx, cancel := context.WithCancel(t.Context())
			searchQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasGPUSearchKey]())
			key := maasGPUSearchKey{registrationID: "search-registration", cluster: "slow-search", identity: "identity"}
			client, workloadClusters, managedCluster := maaSSearchWorkerProjection(t, key, "hub", "slow-search", "slow-search")
			hubKey := types.NamespacedName{Namespace: "osac", Name: "hub"}
			hub := &v1alpha1.WorkloadCluster{}
			require.NoError(t, client.Get(t.Context(), hubKey, hub))
			if test.unmanaged {
				hub.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
				require.NoError(t, client.Update(t.Context(), hub))
			} else {
				require.NoError(t, client.Delete(t.Context(), hub))
				replacementHub := hub.DeepCopy()
				replacementHub.ResourceVersion = ""
				replacementHub.UID = "replacement-hub-uid"
				require.NoError(t, client.Create(t.Context(), replacementHub))
			}
			remote := maasSearchRemote(managedCluster,
				maasSearchRoute(maasSearchServiceName, maasSearchServiceName, "search.example"),
			)
			observedQueue := &observingMaaSSearchQueue{
				TypedRateLimitingInterface: searchQueue, done: make(chan maasGPUSearchKey, 1), after: make(chan time.Duration, 1),
			}
			search := &maaSGPUSearchStub{}
			workerDone := make(chan struct{})
			t.Cleanup(func() {
				cancel()
				searchQueue.ShutDown()
				select {
				case <-workerDone:
				case <-time.After(maasTestWatchdog(t)):
					t.Error("Search worker did not stop during test cleanup")
				}
			})
			go func() {
				defer close(workerDone)
				(&MaaSWorkloadClusterReconciler{Client: client, WorkloadClustersClient: workloadClusters, namespace: "osac"}).runMaaSGPUSearchQueue(
					watchCtx, "hub", hub.UID, remote, "https://search.example/searchapi/graphql", search, observedQueue,
				)
			}()
			searchQueue.Add(key)
			select {
			case <-observedQueue.done:
			case <-time.After(maasTestWatchdog(t)):
				t.Fatal("Search worker did not discard the stale Hub's queued request")
			}
			require.Empty(t, search.clusters, "Search must not run through an unmanaged or replaced Hub")
			require.Equal(t, 0, searchQueue.NumRequeues(key))
			assertNoMaaSSearchRetry(t, observedQueue)
		})
	}
}

func assertNoMaaSSearchRetry(t *testing.T, queue *observingMaaSSearchQueue) {
	t.Helper()
	select {
	case delay := <-queue.after:
		t.Fatalf("stale Search work scheduled a retry after %s", delay)
	default:
	}
}

func maaSSearchWorkerProjection(
	t *testing.T, key maasGPUSearchKey, hubID, registrationName, managedClusterName string,
) (clnt.Client, *maasTestWorkloadClustersClient, *unstructured.Unstructured) {
	t.Helper()
	registration := testMaaSSpokeRegistration(key.registrationID, key.identity)
	registration.GetMetadata().SetName(registrationName)
	registration.GetSpec().SetSourceHub(privatev1.HubLocalReference_builder{Id: "source-hub"}.Build())
	registration.GetSpec().SetClusterTypes([]privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE})
	registration.GetSpec().GetMaasSpokeConfig().SetMaasHub(
		privatev1.WorkloadClusterLocalReference_builder{Id: hubID}.Build(),
	)
	if managedClusterName != "" {
		registration.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(managedClusterName)
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	projected := testProjectedSpokeForRegistration(t, registration, key.identity)
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{
		Name: hubID, Namespace: "osac", UID: "hub-uid",
	}, Spec: v1alpha1.WorkloadClusterSpec{
		SourceHub: "source-hub", ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
	}}
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).
		WithObjects(hub, projected).Build()
	workloadClusters := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{
		key.registrationID: registration,
	}}
	managedCluster := testIdentityManagedCluster(key.identity, nil)
	managedCluster.SetName(key.cluster)
	return client, workloadClusters, managedCluster
}

func maasTestWatchdog(t *testing.T) time.Duration {
	t.Helper()
	watchdog := 30 * time.Second
	if deadline, ok := t.Deadline(); ok {
		watchdog = min(watchdog, time.Until(deadline))
	}
	return watchdog
}

func TestEnsureInformerReplacesWatcherWhenSearchSetupRecovers(t *testing.T) {
	watchContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub).Build()
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList", maasPolicyGVR: "PolicyList",
	})
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{},
		},
		namespace: hub.Namespace, watchContext: watchContext, watchers: make(map[string]maasHubWatcher),
	}
	defer reconciler.stopWatcher(hub.Name)
	digest := sha256.Sum256([]byte("hub kubeconfig"))
	endpoint := "https://search.example/graphql"

	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 1, digest, remote, nil, endpoint))
	withoutSearch := reconciler.watchers[hub.Name]
	require.False(t, withoutSearch.searchEnabled)
	require.Empty(t, withoutSearch.searchEndpoint, "a disabled Search client must not retain its Route endpoint")

	search := &maaSGPUSearchStub{}
	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 1, digest, remote, search, endpoint))
	withSearch := reconciler.watchers[hub.Name]
	require.NotSame(t, withoutSearch.queue, withSearch.queue)
	require.NotNil(t, withSearch.searchQueue)
	require.True(t, withoutSearch.queue.ShuttingDown())
	require.True(t, withSearch.searchEnabled)
	sameTrust := &maaSGPUSearchStub{}
	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 1, digest, remote, sameTrust, endpoint))
	require.Same(t, withSearch.queue, reconciler.watchers[hub.Name].queue,
		"a Route lookup retry with unchanged credentials and Search trust must keep the core watch")
	changedTrust := &maaSGPUSearchStub{trustID: [sha256.Size]byte{1}}
	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 1, digest, remote, changedTrust, endpoint))
	withChangedTrust := reconciler.watchers[hub.Name]
	require.NotSame(t, withSearch.queue, withChangedTrust.queue, "a changed CA trust set replaces the Search client")
	require.True(t, withSearch.searchQueue.ShuttingDown())

	// A failed trust reload disables the previous client instead of retaining
	// its stale CA bundle.
	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 1, digest, remote, nil, endpoint))
	withoutSearchAfterFailure := reconciler.watchers[hub.Name]
	require.NotSame(t, withChangedTrust.queue, withoutSearchAfterFailure.queue)
	require.False(t, withoutSearchAfterFailure.searchEnabled)
	require.True(t, withChangedTrust.queue.ShuttingDown())
	reconciler.stopWatcher(hub.Name)
	require.NoError(t, reconciler.ensureInformerWithSearch(hub, 1, digest, remote, &maaSGPUSearchStub{}, endpoint))
	activeSearchQueue := reconciler.watchers[hub.Name].searchQueue
	require.NotNil(t, activeSearchQueue)
	reconciler.stopWatcher(hub.Name)
	require.True(t, activeSearchQueue.ShuttingDown(), "stopping a watcher shuts down its Search queue")
}

func TestWatcherContextCancellationShutsDownItsQueue(t *testing.T) {
	watchContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub).Build()
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList", maasPolicyGVR: "PolicyList",
	})
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{},
		},
		namespace:    hub.Namespace,
		watchContext: watchContext,
		watchers:     make(map[string]maasHubWatcher),
	}
	require.NoError(t, reconciler.ensureInformer(hub, 1, sha256.Sum256([]byte("config")), remote))
	queue := reconciler.watchers[hub.Name].queue
	cancel()

	require.Eventually(t, queue.ShuttingDown, time.Second, time.Millisecond,
		"a canceled watcher must shut down its workqueue so the worker exits")
}

func TestWatchRenewalPausesSpokesUntilReplacementOpens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClientWithIDs(t, hub.Name)
		r := &MaaSWorkloadClusterReconciler{
			Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{},
		}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		watcherCtx, stopWatcher := context.WithCancel(t.Context())
		defer stopWatcher()
		health := maasWatchHealth{queue: queue}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		go r.runManagedClusterQueue(hub, remote, queue)
		stream, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		available := func() string {
			return projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available")
		}
		require.Equal(t, "True", available())
		remote.ClearActions()
		stream.Stop()
		queue.Add(maasQueueKey{spoke: "during-renewal"})
		synctest.Wait()
		require.Empty(t, remote.Actions(), "a closed watch cannot process spoke keys during the renewal interval")
		require.Equal(t, "True", available())

		rejectStreaming := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return nil, apierrors.NewBadRequest("sendInitialEvents unsupported")
		})
		_, err = rejectStreaming(watcherCtx, metav1.ListOptions{SendInitialEvents: ptr.To(true)})
		require.Error(t, err)
		synctest.Wait()
		require.Equal(t, "True", available(), "an ordinary List and Watch can still recover within grace")

		time.Sleep(maasHubProbeTimeout / 2)
		synctest.Wait()
		require.Equal(t, "True", available(), "the hub stays available during the renewal interval")
		replacement, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, "True", available(), "the old renewal deadline cannot report an outage")
		remote.ClearActions()
		queue.Add(maasQueueKey{spoke: "after-renewal"})
		synctest.Wait()
		actions := remote.Actions()
		require.Len(t, actions, 1)
		require.Equal(t, "get", actions[0].GetVerb())

		replacement.Stop()
		stopWatcher()
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, "True", available(), "a stopped watcher cannot publish a pending outage")
	})
}

func TestStreamChurnCannotCancelOverdueOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		var started, canceled atomic.Int32
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).WithStatusSubresource(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					started.Add(1)
					select {
					case <-ctx.Done():
						canceled.Add(1)
						return ctx.Err()
					case <-release:
						return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
					}
				},
			}).Build()
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer unblock()
		health := maasWatchHealth{queue: queue, watcher: ctx}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		go r.runManagedClusterQueue(hub, nil, queue)
		opts := metav1.ListOptions{SendInitialEvents: ptr.To(true)}
		stream, err := open(ctx, opts)
		require.NoError(t, err)
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, int32(1), started.Load())
		for range 3 {
			stream.Stop()
			stream, err = open(ctx, opts)
			require.NoError(t, err)
			synctest.Wait()
		}
		defer stream.Stop()
		require.Zero(t, canceled.Load(), "stream changes must not cancel the pending outage write")
		unblock()
		synctest.Wait()
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestHealthyWatchAfterOutageListsBeforeAnotherSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClient(t, hub.Name)
		registrations := &maasTestWorkloadClustersClient{}
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: registrations}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		go r.runManagedClusterQueue(hub, remote, queue)
		fail := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return nil, errors.New("watch rejected")
		})
		reject := func() v1alpha1.WorkloadClusterCondition {
			_, err := fail(t.Context(), metav1.ListOptions{})
			require.Error(t, err)
			synctest.Wait()
			return projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available")
		}
		first := reject()
		listsAfterFirst := registrations.listCalls.Load()
		time.Sleep(time.Second)
		next := reject()
		require.Equal(t, listsAfterFirst, registrations.listCalls.Load(), "repeat opens must not rescan the same outage")
		require.Equal(t, metav1.ConditionFalse, next.Status)
		require.Equal(t, first.LastTransitionTime, next.LastTransitionTime)
		require.True(t, first.LastObservedTime.Before(next.LastObservedTime.Time))
		require.NoError(t, r.reportHubObservation(t.Context(), hub, false, maasHubWatchUnavailableReason,
			maasHubWatchUnavailableMessage, first.LastObservedTime.Time, false))
		require.Equal(t, next, projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available"))

		listsBefore := registrations.listCalls.Load()
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		stream, err := open(t.Context(), metav1.ListOptions{})
		require.NoError(t, err)
		defer stream.Stop()
		synctest.Wait()
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		require.Equal(t, listsBefore+1, registrations.listCalls.Load(), "only the recovery snapshot should list spokes")
	})
}

func TestHubObservationStoresOnlyGenericStatus(t *testing.T) {
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{
		Name: "hub", Namespace: "osac", UID: "hub-uid",
	}, Status: v1alpha1.WorkloadClusterStatus{ObservedGeneration: 5}}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).Build()
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, namespace: hub.Namespace}

	require.NoError(t, reconciler.reportHubObservation(t.Context(), hub, true, "Reachable",
		"MaaS Hub is reachable.", time.Now(), false))

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(hub), stored))
	require.Equal(t, int64(5), stored.Status.ObservedGeneration)
	require.Nil(t, stored.Status.MaaSSpokeStatus)
	require.Len(t, stored.Status.Conditions, 3)
	require.Equal(t, metav1.ConditionTrue, projectedMaaSTestCondition(t, client, hub.Namespace, hub.Name, "Available").Status)
}

func TestMaaSSpokeStatusUpdatePreservesObservedGeneration(t *testing.T) {
	object := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "osac", Generation: 2},
		Status:     v1alpha1.WorkloadClusterStatus{ObservedGeneration: 1},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(object).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).Build()
	reconciler := &MaaSWorkloadClusterReconciler{Client: client, namespace: object.Namespace}

	require.NoError(t, reconciler.updateWorkloadClusterStatusObject(t.Context(), object, func(status *privatev1.WorkloadClusterStatus) {
		setCondition(status, availableCondition, workloadClusterStatusTrue, "Observed", "MaaS spoke observed")
	}))

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(object), stored))
	require.Equal(t, int64(2), stored.Status.ObservedGeneration)
}

func TestWatchListWaitsForInitialEventsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClient(t, hub.Name)
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		incoming := watch.NewRaceFreeFake()
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) { return incoming, nil })
		stream, err := open(t.Context(), metav1.ListOptions{SendInitialEvents: ptr.To(true)})
		require.NoError(t, err)
		defer stream.Stop()
		go r.runManagedClusterQueue(hub, remote, queue)

		forward := func(typ watch.EventType, obj *unstructured.Unstructured) {
			incoming.Action(typ, obj)
			require.Equal(t, watch.Event{Type: typ, Object: obj}, <-stream.ResultChan())
			synctest.Wait()
		}
		forward(watch.Added, testIdentityManagedCluster("id", nil))
		forward(watch.Bookmark, &unstructured.Unstructured{})
		require.Empty(t, remote.Actions(), "a streaming list is still collecting initial events")
		time.Sleep(maasHubProbeTimeout)
		synctest.Wait()
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		end := &unstructured.Unstructured{}
		end.SetAnnotations(map[string]string{metav1.InitialEventsAnnotationKey: "true"})
		forward(watch.Bookmark, end)
		managedActions := maaSActionsForResource(remote.Actions(), managedClusterGVR)
		require.Len(t, managedActions, 1)
		require.Equal(t, "list", managedActions[0].GetVerb())
		time.Sleep(maasReconciliationTimeout)
		forward(watch.Modified, testIdentityManagedCluster("id", nil))
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestIncompleteWatchListFallsBackToListAndWatch(t *testing.T) {
	clientfeaturestesting.SetFeatureDuringTest(t, clientfeatures.WatchListClient, true)
	for _, cause := range []string{"timeout", "early EOF"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
				defer queue.ShutDown()
				health := maasWatchHealth{queue: queue}
				requests := make(chan string, 3)
				record := func(request string) {
					select {
					case requests <- request:
					case <-ctx.Done():
					}
				}
				initial := watch.NewRaceFreeFake()
				stream := watch.NewRaceFreeFake()
				spoke := testIdentityManagedCluster("id", nil)
				lw := &cache.ListWatch{
					WatchFuncWithContext: health.watch(func(_ context.Context, opts metav1.ListOptions) (watch.Interface, error) {
						if ptr.Deref(opts.SendInitialEvents, false) {
							record("streaming list")
							return initial, nil
						}
						record("watch")
						return stream, nil
					}),
					ListWithContextFunc: func(context.Context, metav1.ListOptions) (runtime.Object, error) {
						record("list")
						list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*spoke}}
						list.SetResourceVersion("1")
						return list, nil
					},
				}
				store := cache.NewStore(cache.MetaNamespaceKeyFunc)
				reflector := cache.NewReflector(lw, &unstructured.Unstructured{}, store, 0)
				go reflector.RunWithContext(ctx)
				synctest.Wait()
				require.Len(t, requests, 1)
				require.Equal(t, "streaming list", <-requests)
				if cause == "early EOF" {
					initial.Add(spoke)
					initial.Stop()
				} else {
					time.Sleep(maasReconciliationTimeout)
				}
				synctest.Wait()
				require.Len(t, requests, 2)
				require.Equal(t, "list", <-requests)
				require.Equal(t, "watch", <-requests)
				require.Len(t, store.List(), 1)
				stream.Delete(spoke)
				synctest.Wait()
				require.Empty(t, store.List())
			})
		})
	}
}

func TestEstablishedManagedClusterWatchHasLocalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		incoming := watch.NewRaceFreeFake()
		open := health.watch(func(ctx context.Context, _ metav1.ListOptions) (watch.Interface, error) {
			// A silent HTTP stream ends only when the client's context expires.
			context.AfterFunc(ctx, incoming.Stop)
			return incoming, nil
		})
		stream, err := open(t.Context(), metav1.ListOptions{TimeoutSeconds: ptr.To(int64(60)), SendInitialEvents: ptr.To(true)})
		require.NoError(t, err)
		defer stream.Stop()
		bookmark := &unstructured.Unstructured{}
		bookmark.SetAnnotations(map[string]string{metav1.InitialEventsAnnotationKey: "true"})
		incoming.Action(watch.Bookmark, bookmark)
		require.Equal(t, watch.Bookmark, (<-stream.ResultChan()).Type)
		time.Sleep(time.Minute)
		require.False(t, incoming.IsStopped(), "allow the server to renew first")
		time.Sleep(maasHubProbeTimeout)
		_, openStream := <-stream.ResultChan()
		require.False(t, openStream, "the reflector must be able to renew the stalled watch")
	})
}

func TestFailedWatchOutageWriteIsRetriedBeforeRecoveryList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		var writes atomic.Int32
		var published []metav1.ConditionStatus
		kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(hub).WithObjects(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					if writes.Add(1) == 1 {
						return errors.New("temporary outage status failure")
					}
					if err := c.SubResource(sub).Patch(ctx, obj, patch, opts...); err != nil {
						return err
					}
					for _, condition := range obj.(*v1alpha1.WorkloadCluster).Status.Conditions {
						if condition.Type == "Available" {
							published = append(published, condition.Status)
						}
					}
					return nil
				},
			}).Build()
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		health := maasWatchHealth{queue: queue}
		go r.runManagedClusterQueue(hub, remote, queue)
		health.unavailable(t.Context(), 0)
		synctest.Wait()
		require.EqualValues(t, 1, writes.Load())
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		stream, err := open(t.Context(), metav1.ListOptions{})
		require.NoError(t, err)
		defer stream.Stop()
		synctest.Wait()
		require.Empty(t, remote.Actions())
		_, found := projectedMaaSTestConditionIfExists(t, kube, hub.Namespace, hub.Name, "Available")
		require.False(t, found, "the retry has not run yet")
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, maaSActionsForResource(remote.Actions(), managedClusterGVR), 1)
		require.Equal(t, []metav1.ConditionStatus{metav1.ConditionFalse, metav1.ConditionTrue}, published)
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestWatchRecoveryMustFinishWithinRenewalGrace(t *testing.T) {
	for _, operation := range []string{"list", "readiness patch"} {
		t.Run(operation, func(t *testing.T) { testStalledWatchRecovery(t, operation) })
	}
}

func testStalledWatchRecovery(t *testing.T, operation string) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		var stall atomic.Bool
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		wait := func(ctx context.Context, action string) error {
			if action == operation && stall.Load() {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
				}
			}
			return nil
		}
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(hub).WithObjects(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					for _, cond := range obj.(*v1alpha1.WorkloadCluster).Status.Conditions {
						if cond.Type == "Available" && cond.Status == metav1.ConditionTrue {
							if err := wait(ctx, "readiness patch"); err != nil {
								return err
							}
						}
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		remote, err := dynamic.NewForConfigAndClient(&rest.Config{Host: "https://maas.test"},
			restfake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
				if err := wait(req.Context(), "list"); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"ManagedClusterList","items":[]}`))}, nil
			}))
		require.NoError(t, err)
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		watcherCtx, stop := context.WithCancel(t.Context())
		defer stop()
		health := maasWatchHealth{queue: queue}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		go r.runManagedClusterQueue(hub, remote, queue)
		stream, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		available := func() string { return projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available") }
		require.Equal(t, "True", available())
		stream.Stop()
		stall.Store(true)
		time.Sleep(maasHubProbeTimeout / 2)
		replacement, err := open(watcherCtx, metav1.ListOptions{})
		require.NoError(t, err)
		defer replacement.Stop()
		synctest.Wait()
		require.Equal(t, "True", available())
		time.Sleep(maasHubProbeTimeout / 2)
		synctest.Wait()
		require.Equal(t, "False", available(), "opening a watch cannot extend the original recovery deadline")
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, "False", available())
		unblock()
		synctest.Wait()
		require.Equal(t, "True", available())
	})
}

func TestInactiveHubSkipsQueuedOutageAndProbeSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := testObservationHub()
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		managed := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).WithStatusSubresource(hub).Build()
		live := hub.DeepCopy()
		live.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
		registrations := &maasTestWorkloadClustersClient{}
		r := &MaaSWorkloadClusterReconciler{
			Client: managed, namespace: hub.Namespace, WorkloadClustersClient: registrations,
			projectionReader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(live).Build(),
		}
		require.NoError(t, r.reportProbeOutage(t.Context(), hub, "MaaSHubUnreachable", "hub unavailable"))
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		go r.runManagedClusterQueue(hub, nil, queue)
		queue.Add(maasQueueKey{health: t.Context(), observedAt: time.Now()})
		synctest.Wait()
		require.Zero(t, registrations.listCalls.Load(), "the opted-out Hub's spokes must not be swept")
		current := &v1alpha1.WorkloadCluster{}
		require.NoError(t, managed.Get(t.Context(), clnt.ObjectKeyFromObject(hub), current))
		require.Empty(t, current.Status.Conditions)
	})
}

func TestClosedStreamCorrectsSubmittedReadyWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := testObservationHub()
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		var writes []metav1.ConditionStatus
		kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).WithStatusSubresource(hub).
			WithInterceptorFuncs(interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
					for _, condition := range obj.(*v1alpha1.WorkloadCluster).Status.Conditions {
						if condition.Type != "Available" {
							continue
						}
						if condition.Status == metav1.ConditionTrue {
							close(entered)
							<-release
							// The API server already accepted the request.
							ctx = context.WithoutCancel(ctx)
						}
						writes = append(writes, condition.Status)
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer unblock()
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
		go r.runManagedClusterQueue(hub, remote, queue)
		health := maasWatchHealth{queue: queue, watcher: ctx}
		open := health.watch(func(context.Context, metav1.ListOptions) (watch.Interface, error) {
			return watch.NewRaceFreeFake(), nil
		})
		now := time.Now()
		stream, err := open(ctx, metav1.ListOptions{})
		require.NoError(t, err)
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("ready patch did not reach the API server")
		}
		stream.Stop()
		unblock()
		synctest.Wait()
		require.Equal(t, []metav1.ConditionStatus{metav1.ConditionTrue, metav1.ConditionFalse}, writes)
		require.Equal(t, now, time.Now(), "the correction must not wait for the renewal deadline")
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
	})
}

func TestCanceledWatchCannotOverwriteANewerHubStatus(t *testing.T) {
	hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	entered, release := make(chan struct{}), make(chan struct{})
	releasePatch := sync.OnceFunc(func() { close(release) })
	old, stop := context.WithCancel(t.Context())
	result := make(chan error, 1)
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).
		WithStatusSubresource(hub).WithInterceptorFuncs(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c clnt.Client, sub string, obj clnt.Object, patch clnt.Patch, opts ...clnt.SubResourcePatchOption) error {
			if ctx == old {
				close(entered)
				<-release
				// The API server has already received this canceled worker's request.
				ctx = context.WithoutCancel(ctx)
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	r := &MaaSWorkloadClusterReconciler{Client: client, namespace: hub.Namespace}
	observed := time.Now()
	laterObservation := observed.Add(time.Hour)
	require.NoError(t, r.reportHubObservation(t.Context(), hub, false, maasHubWatchUnavailableReason, "watch unavailable", observed, false))
	beforeLaterFailure := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(hub), beforeLaterFailure))
	done := make(chan struct{})
	t.Cleanup(func() { stop(); releasePatch(); <-done })
	go func() {
		defer close(done)
		result <- r.reportHubObservation(old, hub, true, "Reachable", "ready", time.Now(), false)
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatalf("ready patch did not reach the API server: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ready patch")
	}
	stop()
	require.NoError(t, r.reportHubObservation(t.Context(), hub, false, maasHubWatchUnavailableReason, "watch unavailable", laterObservation, false))
	afterLaterFailure := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), clnt.ObjectKeyFromObject(hub), afterLaterFailure))
	require.NotEqual(t, beforeLaterFailure.ResourceVersion, afterLaterFailure.ResourceVersion,
		"the newer failure observation must update the Hub before the stale readiness patch is released")
	releasePatch()
	require.True(t, apierrors.IsConflict(<-result))
	require.Equal(t, maasHubWatchUnavailableReason, projectedMaaSTestCondition(t, client, hub.Namespace, hub.Name, "Available").Reason)
}

func TestWatchRecoveryDoesNotPublishReadinessForStaleGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		initialStatus := &privatev1.WorkloadClusterStatus{}
		setCondition(initialStatus, "Available", workloadClusterStatusFalse, maasHubWatchUnavailableReason, "watch is unavailable")
		hub := &v1alpha1.WorkloadCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"},
			Status:     kubernetesWorkloadClusterStatus(initialStatus),
		}
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub).Build()
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			managedClusterGVR: "ManagedClusterList",
		})
		listStarted := make(chan struct{})
		finishList := make(chan struct{})
		releaseList := sync.OnceFunc(func() { close(finishList) })
		remote.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			close(listStarted)
			<-finishList
			return true, &unstructured.UnstructuredList{}, nil
		})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		watchCtx, stop := context.WithCancel(t.Context())
		cleanup := func() {
			stop()
			releaseList()
			queue.ShutDown()
		}
		t.Cleanup(cleanup)
		reconciler := &MaaSWorkloadClusterReconciler{
			Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}},
			namespace: "osac",
		}
		queue.Add(maasQueueKey{health: watchCtx, recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		workerDone := make(chan struct{})
		go func() {
			defer close(workerDone)
			reconciler.runManagedClusterQueue(hub, remote, queue)
		}()

		<-listStarted
		cleanup()
		<-workerDone

		available := projectedMaaSTestCondition(t, kubeClient, "osac", hub.Name, "Available")
		require.Equal(t, workloadClusterStatusFalse, string(available.Status))
		require.Equal(t, maasHubWatchUnavailableReason, available.Reason,
			"the stale generation must not overwrite the watch failure with readiness")
	})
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

	watching, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r.watchers = map[string]maasHubWatcher{hub.Name: {cancel: cancel}}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{
		Name: hub.Name, Namespace: hub.Namespace,
	}})
	require.NoError(t, err)

	require.ErrorIs(t, watching.Err(), context.Canceled)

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
			MaasHubConfig: &v1alpha1.MaasHubConfig{},
		},
	}
	registration := privatev1.WorkloadCluster_builder{
		Id:       hub.Name,
		Metadata: privatev1.Metadata_builder{Name: "hub", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:     privatev1.HubLocalReference_builder{Id: "different-source-hub-id"}.Build(),
			Secret:        privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
			ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		}.Build(),
	}.Build()
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hub).Build()
	workloadClustersClient := &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{registration.GetId(): registration},
	}
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient, WorkloadClustersClient: workloadClustersClient, namespace: "osac",
	}

	request := ctrl.Request{NamespacedName: clnt.ObjectKeyFromObject(hub)}
	watching, cancel := context.WithCancel(t.Context())
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
	t.Cleanup(queue.ShutDown)
	t.Cleanup(cancel)
	reconciler.watchers = map[string]maasHubWatcher{hub.Name: {cancel: cancel, queue: queue}}
	workloadClustersClient.getErr = grpcstatus.Error(codes.Unavailable, "temporarily unavailable")
	_, err := reconciler.Reconcile(t.Context(), request)
	require.Error(t, err)
	require.NoError(t, watching.Err())
	require.False(t, queue.ShuttingDown())

	workloadClustersClient.getErr = nil
	_, err = reconciler.Reconcile(t.Context(), request)
	require.NoError(t, err)
	require.ErrorIs(t, watching.Err(), context.Canceled)
	require.True(t, queue.ShuttingDown())

	stored := &v1alpha1.WorkloadCluster{}
	require.NoError(t, kubeClient.Get(context.Background(), types.NamespacedName{Name: hub.Name, Namespace: hub.Namespace}, stored))
	require.Empty(t, stored.Finalizers)
	require.Empty(t, reconciler.watchers)

	registration.GetSpec().GetSourceHub().SetId(hub.Spec.SourceHub)
	_, err = reconciler.Reconcile(t.Context(), request)
	require.NoError(t, err)
	require.NoError(t, kubeClient.Get(t.Context(), request.NamespacedName, stored))
	require.Contains(t, stored.Finalizers, maasHubObserverFinalizer)
}

type maaSTestWatchInterruption struct {
	stalled     atomic.Bool
	closeStream chan struct{}
	timedOut    chan struct{}
}

func (s *maaSTestWatchInterruption) blockHandshake(ctx context.Context) bool {
	if !s.stalled.Load() {
		return false
	}
	<-ctx.Done()
	select {
	case s.timedOut <- struct{}{}:
	default:
	}
	return true
}

func (s *maaSTestWatchInterruption) waitForClose(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-s.closeStream:
	}
}

func (s *maaSTestWatchInterruption) checkRecovery(t *testing.T, client clnt.Client, hubID, spokeID string) {
	t.Helper()
	// The established stream closes normally, but the next HTTP request never
	// receives headers. List still works throughout the outage.
	s.stalled.Store(true)
	s.closeStream <- struct{}{}
	require.Eventually(t, func() bool {
		hub, hubFound := projectedMaaSTestConditionIfExists(t, client, "osac", hubID, "Available")
		spoke, spokeFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "Available")
		return hubFound && spokeFound && hub.Reason == maasHubWatchUnavailableReason && spoke.Reason == maasHubWatchUnavailableReason
	}, maasHubProbeTimeout+5*time.Second, 10*time.Millisecond)
	select {
	case <-s.timedOut:
	case <-time.After(maasHubProbeTimeout + 5*time.Second):
		t.Fatal("stalled watch handshake was not canceled")
	}
	s.stalled.Store(false)
	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "Available") == "True"
	}, 20*time.Second, 10*time.Millisecond)
}

func TestHubOutageMarksSpokesUnavailableAndRecoveryRestartsWatcher(t *testing.T) {
	t.Setenv("AI_GRID_CATALOG_APP_NAMESPACE", "openshift-gitops")
	var apiAvailable atomic.Bool
	allowWatch := make(chan struct{})
	var ordinaryRejected atomic.Bool
	var watchRequests atomic.Uint64
	var healthyWatchRequests atomic.Uint64
	interruption := maaSTestWatchInterruption{closeStream: make(chan struct{}, 1), timedOut: make(chan struct{}, 1)}
	var managedClusterMu sync.Mutex
	managedCluster := map[string]any{
		"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedCluster",
		"metadata": map[string]any{"name": "spoke-cluster", "resourceVersion": "1", "labels": map[string]any{
			"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "ingress",
			"ai-grid/stale": "remove-me", "location": "old",
		}},
		"status": map[string]any{
			"clusterClaims": []any{map[string]any{"name": managedClusterIdentityClaim, "value": "spoke-cluster-identity"}},
			"conditions": []any{map[string]any{
				"type": "HubAcceptedManagedCluster", "status": "True", "reason": "HubClusterAdminAccepted",
			}, map[string]any{
				"type": "ManagedClusterConditionAvailable", "status": "True", "reason": "Joined",
				"message": "ManagedCluster is available.",
			}},
		},
	}
	apiServer := newMaaSTestOutageAPIServer(t, &apiAvailable, allowWatch, &ordinaryRejected, &watchRequests, &healthyWatchRequests, &interruption, &managedClusterMu, managedCluster)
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
			MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
			ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		}.Build(),
	}.Build()
	managedClusterName := "spoke-cluster"
	spokeRegistration := privatev1.WorkloadCluster_builder{
		Id:       "spoke-id",
		Metadata: privatev1.Metadata_builder{Name: "spoke", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    hubRegistration.GetSpec().GetSourceHub(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: hubRegistration.GetId()}.Build(),
				ManagedCluster: privatev1.MaasManagedClusterConfig_builder{
					Name: &managedClusterName,
					Labels: map[string]string{
						"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
					},
				}.Build(),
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
			MaasHubConfig: &v1alpha1.MaasHubConfig{},
		},
	}
	spoke := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: spokeRegistration.GetId(), Namespace: "osac", Labels: map[string]string{workloadClusterIDLabel: spokeRegistration.GetId()}},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub: "source-hub-id", ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSSpoke},
			MaasSpokeConfig: &v1alpha1.MaasSpokeConfig{
				MaasHub: hubRegistration.GetId(),
				ManagedCluster: &v1alpha1.MaasManagedClusterConfig{
					Name: managedClusterName,
					Labels: map[string]string{
						"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
					},
				},
			},
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(hub, spoke).Build()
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
	watchRequestsBeforeReconcile := watchRequests.Load()
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, &watchRequests, watchRequestsBeforeReconcile)
	require.Contains(t, r.watchers, hub.Name)
	assertMaaSWatchFailureAndRecovery(t, client, hubRegistration.GetId(), spokeRegistration.GetId(), allowWatch, &healthyWatchRequests)
	managedClusterMu.Lock()
	labels, found, err := unstructured.NestedStringMap(managedCluster, "metadata", "labels")
	managedClusterMu.Unlock()
	require.NoError(t, err)
	require.True(t, found, "ManagedCluster response should include labels")
	require.Equal(t, map[string]string{
		"owner": "acm", "ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
	}, labels)

	interruption.checkRecovery(t, client, hub.Name, spoke.Name)

	secrets.err = fmt.Errorf("temporary Fulfillment Secret lookup failure")
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	require.NotContains(t, r.watchers, hub.Name, "credential lookup failure must invalidate the informer")
	secrets.err = nil
	healthyWatchesBeforeRecovery := healthyWatchRequests.Load()
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, &healthyWatchRequests, healthyWatchesBeforeRecovery)
	require.Contains(t, r.watchers, hub.Name)

	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, hub.Namespace, hub.Name, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, spoke.Namespace, spoke.Name, "Available") == "True"
	}, 5*time.Second, 10*time.Millisecond, "wait for recovery before the next outage")

	apiAvailable.Store(false)
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	require.NotContains(t, r.watchers, hub.Name)
	require.Equal(t, "False", projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Available"))
	require.Equal(t, "True", projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Unreachable"))
	require.Equal(t, "False", projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Available"))
	require.Equal(t, "True", projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Unreachable"))

	apiAvailable.Store(true)
	healthyWatchesBeforeRecovery = healthyWatchRequests.Load()
	_, err = r.Reconcile(context.Background(), request)
	require.NoError(t, err)
	waitForMaaSWatch(t, &healthyWatchRequests, healthyWatchesBeforeRecovery)
	require.Contains(t, r.watchers, hub.Name)
	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", hubRegistration.GetId(), "Unreachable") == "False" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeRegistration.GetId(), "Unreachable") == "False"
	}, 5*time.Second, 10*time.Millisecond, "informer should restore the spoke observation after hub recovery")

}

func assertMaaSWatchFailureAndRecovery(
	t *testing.T, client clnt.Client, hubID, spokeID string, allowWatch chan struct{},
	healthyWatchRequests *atomic.Uint64,
) {
	t.Helper()
	require.Eventually(t, func() bool {
		condition, found := projectedMaaSTestConditionIfExists(t, client, "osac", hubID, "Available")
		return found && string(condition.Status) == "False" && condition.Reason == maasHubWatchUnavailableReason
	}, 5*time.Second, 10*time.Millisecond, "a rejected watch should make the MaaS Hub unavailable")
	require.Equal(t, "True", projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Unreachable"))
	require.Eventually(t, func() bool {
		available, availableFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "Available")
		unreachable, unreachableFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "Unreachable")
		labels, labelsFound := projectedMaaSTestConditionIfExists(t, client, "osac", spokeID, "LabelsReconciled")
		return availableFound && unreachableFound && labelsFound && string(available.Status) == "False" &&
			available.Reason == maasHubWatchUnavailableReason && string(unreachable.Status) == "True" &&
			unreachable.Reason == maasHubWatchUnavailableReason &&
			string(labels.Status) == string(metav1.ConditionUnknown) && labels.Reason == maasHubWatchUnavailableReason
	}, 5*time.Second, 10*time.Millisecond, "spokes should be unavailable while the MaaS Hub watch is rejected")

	healthyWatchesBeforeRecovery := healthyWatchRequests.Load()
	close(allowWatch)
	waitForMaaSWatch(t, healthyWatchRequests, healthyWatchesBeforeRecovery)
	require.Eventually(t, func() bool {
		return projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", hubID, "Unreachable") == "False" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "Available") == "True" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "Unreachable") == "False" &&
			projectedMaaSTestConditionStatus(t, client, "osac", spokeID, "LabelsReconciled") == "True"
	}, 5*time.Second, 10*time.Millisecond, "watch recovery should reconcile the current snapshot and restore statuses")
}

type maasTestSecretsClient struct {
	privatev1.SecretsClient
	secret *privatev1.Secret
	err    error
}

func (c *maasTestSecretsClient) Get(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	if c.err != nil {
		return nil, c.err
	}
	return privatev1.SecretsGetResponse_builder{Object: proto.Clone(c.secret).(*privatev1.Secret)}.Build(), nil
}

type maasTestWorkloadClustersClient struct {
	privatev1.WorkloadClustersClient
	mu            sync.Mutex
	registrations map[string]*privatev1.WorkloadCluster
	listErr       error
	createRequest *privatev1.WorkloadClustersCreateRequest
	updateErr     error
	deleteErr     error
	deleteCalls   int
	listCalls     atomic.Int32
	getErr        error
	getCalls      int
	updateCalls   int
	signalCalls   int
}

func (c *maasTestWorkloadClustersClient) Create(_ context.Context, request *privatev1.WorkloadClustersCreateRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersCreateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.createRequest = proto.Clone(request).(*privatev1.WorkloadClustersCreateRequest)
	object := proto.Clone(request.GetObject()).(*privatev1.WorkloadCluster)
	object.SetId("discovered-id")
	c.registrations[object.GetId()] = proto.Clone(object).(*privatev1.WorkloadCluster)
	return privatev1.WorkloadClustersCreateResponse_builder{Object: object}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Get(_ context.Context, request *privatev1.WorkloadClustersGetRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersGetResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	if c.getErr != nil {
		return nil, c.getErr
	}
	registration := c.registrations[request.GetId()]
	if registration == nil {
		return nil, grpcstatus.Error(codes.NotFound, fmt.Sprintf("WorkloadCluster %q not found", request.GetId()))
	}
	return privatev1.WorkloadClustersGetResponse_builder{Object: proto.Clone(registration).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) List(_ context.Context, request *privatev1.WorkloadClustersListRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersListResponse, error) {
	c.listCalls.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listErr != nil {
		return nil, c.listErr
	}
	env, err := cel.NewEnv(cel.Types(&privatev1.WorkloadCluster{}),
		cel.Variable("this", cel.ObjectType("osac.private.v1.WorkloadCluster")))
	if err != nil {
		return nil, err
	}
	expression := request.GetFilter()
	if expression == "" {
		expression = "true"
	}
	ast, issues := env.Compile(expression)
	if issues.Err() != nil {
		return nil, issues.Err()
	}
	filter, err := env.Program(ast)
	if err != nil {
		return nil, err
	}
	items := make([]*privatev1.WorkloadCluster, 0, len(c.registrations))
	for _, registration := range c.registrations {
		match, _, err := filter.Eval(map[string]any{"this": registration})
		if err != nil {
			return nil, err
		}
		if match.Value() == true {
			items = append(items, proto.Clone(registration).(*privatev1.WorkloadCluster))
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].GetId() < items[j].GetId() })
	total := len(items)
	start := int(request.GetOffset())
	if start > total {
		start = total
	}
	end := total
	if limit := int(request.GetLimit()); limit > 0 && start+limit < end {
		end = start + limit
	}
	items = items[start:end]
	return privatev1.WorkloadClustersListResponse_builder{
		Items: items, Size: int32(len(items)), Total: int32(total),
	}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Update(_ context.Context, request *privatev1.WorkloadClustersUpdateRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersUpdateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updateCalls++
	if c.updateErr != nil {
		return nil, c.updateErr
	}
	updated := proto.Clone(request.GetObject()).(*privatev1.WorkloadCluster)
	if paths := request.GetUpdateMask().GetPaths(); len(paths) == 1 && paths[0] == "status.catalog_applications" {
		// Like the server, a masked catalog report changes only that field.
		current, found := c.registrations[updated.GetId()]
		if !found {
			return nil, grpcstatus.Error(codes.NotFound, "WorkloadCluster not found")
		}
		catalog := updated.GetStatus().GetCatalogApplications()
		updated = proto.Clone(current).(*privatev1.WorkloadCluster)
		if !updated.HasStatus() {
			updated.SetStatus(&privatev1.WorkloadClusterStatus{})
		}
		updated.GetStatus().SetCatalogApplications(catalog)
	}
	c.registrations[updated.GetId()] = updated
	return privatev1.WorkloadClustersUpdateResponse_builder{Object: proto.Clone(updated).(*privatev1.WorkloadCluster)}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Signal(context.Context, *privatev1.WorkloadClustersSignalRequest, ...grpc.CallOption) (*privatev1.WorkloadClustersSignalResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signalCalls++
	return privatev1.WorkloadClustersSignalResponse_builder{}.Build(), nil
}

func (c *maasTestWorkloadClustersClient) Delete(_ context.Context, request *privatev1.WorkloadClustersDeleteRequest, _ ...grpc.CallOption) (*privatev1.WorkloadClustersDeleteResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteCalls++
	if c.deleteErr != nil {
		return nil, c.deleteErr
	}
	delete(c.registrations, request.GetId())
	return privatev1.WorkloadClustersDeleteResponse_builder{}.Build(), nil
}

type shiftingRegistrationList struct {
	*maasTestWorkloadClustersClient
}

func (c shiftingRegistrationList) List(ctx context.Context, req *privatev1.WorkloadClustersListRequest, opts ...grpc.CallOption) (*privatev1.WorkloadClustersListResponse, error) {
	page, err := c.maasTestWorkloadClustersClient.List(ctx, req, opts...)
	if err == nil && c.listCalls.Load() == 1 {
		// The next List sees a different set of rows before the page boundary.
		delete(c.registrations, page.GetItems()[0].GetId())
	}
	return page, err
}

func TestRecoveryListRetainsLastSpokeWhenEarlierPageShrinks(t *testing.T) {
	registrations := make(map[string]*privatev1.WorkloadCluster)
	for i := 0; i <= maasHubRegistrationsPageSize; i++ {
		id := fmt.Sprintf("site-%03d", i)
		reg := testMaaSSpokeRegistration(id, "")
		reg.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build())
		registrations[id] = reg
	}
	client := shiftingRegistrationList{&maasTestWorkloadClustersClient{registrations: registrations}}
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}
	matches, err := r.listRegistrations(t.Context(), "hub", "")
	require.NoError(t, err)
	require.Len(t, matches, maasHubRegistrationsPageSize+1)
	require.Equal(t, fmt.Sprintf("site-%03d", maasHubRegistrationsPageSize), matches[len(matches)-1].GetId())
}

type interruptedRegistrationList struct {
	*maasTestWorkloadClustersClient
	filters []string
}

func (c *interruptedRegistrationList) List(ctx context.Context, req *privatev1.WorkloadClustersListRequest, opts ...grpc.CallOption) (*privatev1.WorkloadClustersListResponse, error) {
	c.filters = append(c.filters, req.GetFilter())
	if len(c.filters) == 2 {
		return nil, context.DeadlineExceeded
	}
	req.SetLimit(1)
	return c.maasTestWorkloadClustersClient.List(ctx, req, opts...)
}

func TestRecoveryPaginatesACMSnapshotAndRestartsExpiredContinue(t *testing.T) {
	var cursors []string
	remote, err := dynamic.NewForConfigAndClient(&rest.Config{Host: "https://maas.test"},
		restfake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
			query := req.URL.Query()
			require.Equal(t, fmt.Sprint(maasHubRegistrationsPageSize), query.Get("limit"))
			cursors = append(cursors, query.Get("continue"))
			name, next := "discarded", "first-token"
			switch len(cursors) {
			case 2:
				return nil, context.DeadlineExceeded
			case 3:
				return &http.Response{StatusCode: http.StatusGone, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Expired","code":410}`))}, nil
			case 4:
				name, next = "first", "next-token"
			case 5:
				name, next = "last", ""
			}
			list := fmt.Sprintf(`{"apiVersion":"v1","kind":"ManagedClusterList","metadata":{"continue":%q},"items":[{"metadata":{"name":%q}}]}`, next, name)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(list))}, nil
		}))
	require.NoError(t, err)
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: &maasTestWorkloadClustersClient{}}
	recovery := &maasWatchRecovery{}
	require.ErrorIs(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery), context.DeadlineExceeded)
	require.True(t, apierrors.IsResourceExpired(r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery)))
	require.NoError(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery))
	require.Equal(t, []string{"", "first-token", "first-token", "", "next-token"}, cursors)
	require.Equal(t, map[string]struct{}{"first": {}, "last": {}}, recovery.names)
}

func TestRecoveryResumesInterruptedRegistrationPage(t *testing.T) {
	client := &interruptedRegistrationList{maasTestWorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}}
	for _, name := range []string{"site-a", "site-b"} {
		reg := testMaaSSpokeRegistration(name, "")
		reg.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build())
		reg.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(name)
		client.registrations[name] = reg
	}
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: client}
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
	recovery := &maasWatchRecovery{}
	require.ErrorIs(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery), context.DeadlineExceeded)
	require.False(t, recovery.listed)
	require.NoError(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery))
	require.True(t, recovery.listed)
	require.Equal(t, map[string]struct{}{"site-a": {}, "site-b": {}}, recovery.names)
	require.Len(t, remote.Actions(), 1)
	require.Len(t, client.filters, 3)
	require.Contains(t, client.filters[1], `this.id > "site-a"`)
	require.Equal(t, client.filters[1], client.filters[2])
}

func TestSpokeRegistrationFilterUsesEffectiveName(t *testing.T) {
	manual := testMaaSSpokeRegistration("manual", "")
	manual.SetMetadata(privatev1.Metadata_builder{Name: "site-a"}.Build())
	manual.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build())
	override := proto.Clone(manual).(*privatev1.WorkloadCluster)
	override.SetId("override")
	override.GetMetadata().SetName("registration-name")
	name := "site-b"
	override.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(name)
	r := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{"manual": manual, "override": override},
	}}
	for name, expected := range map[string][]string{"site-a": {"manual"}, "site-b": {"override"}, "registration-name": {}} {
		matches, err := r.listRegistrations(t.Context(), "hub", name)
		require.NoError(t, err)
		var ids []string
		for _, match := range matches {
			ids = append(ids, match.GetId())
		}
		require.ElementsMatch(t, expected, ids, name)
	}
}

func TestMaaSHubRegistrationMatchRequiresHubConfigMarker(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Id:       "hub-id",
		Metadata: privatev1.Metadata_builder{Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:     privatev1.HubLocalReference_builder{Id: "source-hub-id"}.Build(),
			Secret:        privatev1.SecretLocalReference_builder{Id: "secret-id"}.Build(),
			ClusterTypes:  []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
			MaasHubConfig: privatev1.MaasHubConfig_builder{}.Build(),
		}.Build(),
	}.Build()
	projected := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "hub-id"},
		Spec: v1alpha1.WorkloadClusterSpec{
			SourceHub: "source-hub-id", Secret: "secret-id",
			ClusterTypes:  []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSHub},
			MaasHubConfig: &v1alpha1.MaasHubConfig{},
		},
	}
	require.True(t, workloadClusterMatchesRegistration(projected, registration))

	projected.Spec.MaasHubConfig = nil
	require.False(t, workloadClusterMatchesRegistration(projected, registration))
}

func TestRegisteredSpokeWaitsForHubSnapshotWithoutPolling(t *testing.T) {
	spoke := privatev1.WorkloadCluster_builder{
		Id: "spoke", Metadata: privatev1.Metadata_builder{Name: "site-a", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE},
			MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub"}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
	cr := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: spoke.GetId(), Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{ClusterTypes: []v1alpha1.WorkloadClusterType{v1alpha1.WorkloadClusterTypeMaaSSpoke},
			MaasSpokeConfig: &v1alpha1.MaasSpokeConfig{MaasHub: "hub"}}}
	require.True(t, workloadClusterMatchesRegistration(cr, spoke))
	r := &MaaSWorkloadClusterReconciler{namespace: cr.Namespace, WorkloadClustersClient: &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{spoke.GetId(): spoke},
	}}
	result, err := r.reconcileRegistration(t.Context(), cr)
	require.NoError(t, err)
	require.Zero(t, result)
	recovery := &maasWatchRecovery{}
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"})
	require.NoError(t, r.collectSpokeSnapshot(t.Context(), "hub", remote, recovery))
	require.Equal(t, map[string]struct{}{"site-a": {}}, recovery.names)
}

func TestSpokeRegisteredAfterWatchOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := testObservationHub()
		spoke, kube := testProjectedMaaSSpokeRegistration(t, "new-spoke", "site-a", "")
		service := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		r := &MaaSWorkloadClusterReconciler{
			Client: kube, namespace: hub.Namespace, WorkloadClustersClient: service,
			watchers: map[string]maasHubWatcher{hub.Name: {queue: queue}},
		}
		remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
		go r.runManagedClusterQueue(hub, remote, queue)
		queue.Add(maasQueueKey{health: t.Context(), observedAt: time.Now()})
		synctest.Wait()
		service.registrations[spoke.GetId()] = spoke
		r.enqueueRegisteredSpoke(spoke)
		synctest.Wait()
		unreachable := projectedMaaSTestCondition(t, kube, hub.Namespace, spoke.GetId(), "Unreachable")
		require.Equal(t, metav1.ConditionTrue, unreachable.Status)
		require.Equal(t, maasHubWatchUnavailableReason, unreachable.Reason)
		require.Empty(t, remote.Actions())
	})
}

func TestReconcileSnapshotKeepsMissingSpokesAndMarksThemUnavailable(t *testing.T) {
	manualName := "missing-manual-cluster"
	manual := privatev1.WorkloadCluster_builder{
		Id: "manual-id", Metadata: privatev1.Metadata_builder{Name: manualName, Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
		}.Build()}.Build(),
	}.Build()
	auto := privatev1.WorkloadCluster_builder{
		Id: "auto-id", Metadata: privatev1.Metadata_builder{Name: "auto-registration", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub:        privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
			ManagedCluster: privatev1.MaasManagedClusterConfig_builder{Name: ptr.To("missing-auto-cluster")}.Build(),
			AutoDiscovered: true,
		}.Build()}.Build(),
	}.Build()
	client := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{
		manual.GetId(): manual, auto.GetId(): auto,
	}}
	kubeClient := projectedSpokeTestClientForRegistrations(t, manual, auto)
	hub := testObservationHub()
	remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		managedClusterGVR: "ManagedClusterList",
	})
	policyRemote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		maasPolicyGVR: "PolicyList",
	})
	routedRemote := &maasPolicyRoutingDynamicClient{Interface: remote, policy: policyRemote}
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, WorkloadClustersClient: client, namespace: "osac"}

	synctest.Test(t, func(t *testing.T) {
		failFirstList := true
		remote.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			if failFirstList {
				failFirstList = false
				return true, nil, apierrors.NewServiceUnavailable("list temporarily unavailable")
			}
			return false, nil, nil
		})
		confirm := make(chan struct{})
		release := sync.OnceFunc(func() { close(confirm) })
		defer release()
		remote.PrependReactor("get", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			<-confirm
			return false, nil, nil
		})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		go reconciler.runManagedClusterQueue(hub, routedRemote, queue)
		watchCtx, cancelWatch := context.WithCancel(t.Context())
		defer cancelWatch()
		queue.Add(maasQueueKey{health: watchCtx, recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		synctest.Wait()
		require.Empty(t, projectedMaaSTestConditionStatus(t, kubeClient, hub.Namespace, hub.Name, "Available"),
			"a failed list must not publish readiness")
		time.Sleep(time.Second) // Let the queue retry the failed list.
		synctest.Wait()
		hubStatus := projectedMaaSTestConditionStatus(t, kubeClient, hub.Namespace, hub.Name, "Available")
		_, prematurelyMissing := projectedMaaSTestConditionIfExists(t, kubeClient, hub.Namespace, auto.GetId(), "Available")
		release()
		require.Equal(t, "True", hubStatus, "a slow spoke Get must not block hub readiness")
		require.False(t, prematurelyMissing, "the snapshot alone cannot confirm absence")
		synctest.Wait()
		require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, hub.Namespace, manual.GetId(), "Available").Reason)
		observed := projectedMaaSTestCondition(t, kubeClient, hub.Namespace, auto.GetId(), "Available")
		require.Equal(t, "ManagedClusterNotFound", observed.Reason)

		time.Sleep(time.Second)
		cancelWatch()
		queue.Add(maasQueueKey{health: t.Context(), recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		synctest.Wait()
		refreshed := projectedMaaSTestCondition(t, kubeClient, hub.Namespace, auto.GetId(), "Available")
		require.True(t, observed.LastTransitionTime.Equal(&refreshed.LastTransitionTime))
		require.True(t, observed.LastObservedTime.Before(refreshed.LastObservedTime.Time))
	})
	require.Contains(t, client.registrations, manual.GetId())
	require.Contains(t, client.registrations, auto.GetId())
	require.Zero(t, client.deleteCalls)
}

func TestSpokeGetFailureAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		reg := testMaaSSpokeRegistration("spoke", "identity")
		mc := testIdentityManagedCluster("identity", nil)
		reg.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: hub.Name}.Build())
		managedClusterName := mc.GetName()
		reg.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(managedClusterName)
		kube := projectedSpokeTestClient(t, reg.GetId())
		cr := &v1alpha1.WorkloadCluster{}
		require.NoError(t, kube.Get(t.Context(), clnt.ObjectKey{Namespace: hub.Namespace, Name: reg.GetId()}, cr))
		cr.Spec.MaasSpokeConfig.MaasHub = hub.Name
		cr.Spec.MaasSpokeConfig.ManagedCluster.Name = mc.GetName()
		require.NoError(t, kube.Update(t.Context(), cr))
		require.NoError(t, kube.Create(t.Context(), hub))
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace,
			WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{reg.GetId(): reg}}}
		remote := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{managedClusterGVR: "ManagedClusterList"}, mc)
		var getStatus atomic.Int32
		getStatus.Store(http.StatusForbidden)
		remote.PrependReactor("get", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			switch getStatus.Load() {
			case http.StatusServiceUnavailable:
				return true, nil, apierrors.NewServiceUnavailable("unavailable")
			case http.StatusForbidden:
				return true, nil, apierrors.NewForbidden(managedClusterGVR.GroupResource(), mc.GetName(), errors.New("access denied"))
			}
			return false, nil, nil
		})
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[maasQueueKey]())
		defer queue.ShutDown()
		go r.runManagedClusterQueue(hub, remote, queue)
		queue.Add(maasQueueKey{health: t.Context(), recovery: &maasWatchRecovery{deadline: time.Now().Add(maasHubProbeTimeout)}})
		synctest.Wait()
		for typ, want := range map[string]metav1.ConditionStatus{
			"Available": metav1.ConditionFalse, "Unreachable": metav1.ConditionTrue, "LabelsReconciled": metav1.ConditionUnknown,
		} {
			cond := projectedMaaSTestCondition(t, kube, hub.Namespace, reg.GetId(), typ)
			require.Equal(t, want, cond.Status)
			require.Equal(t, "Unreachable", cond.Reason)
		}
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		getStatus.Store(http.StatusServiceUnavailable)
		time.Sleep(time.Second)
		synctest.Wait()
		for typ, want := range map[string]metav1.ConditionStatus{
			"Available": metav1.ConditionUnknown, "LabelsReconciled": metav1.ConditionUnknown, "Unreachable": metav1.ConditionTrue,
		} {
			c := projectedMaaSTestCondition(t, kube, hub.Namespace, reg.GetId(), typ)
			require.Equal(t, want, c.Status)
			require.Equal(t, managedClusterReadFailed, c.Reason)
		}
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, hub.Name, "Available"))
		getStatus.Store(http.StatusOK)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, "False", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, reg.GetId(), "Unreachable"))
		require.Equal(t, "ManagedClusterAvailable", projectedMaaSTestCondition(t, kube, hub.Namespace, reg.GetId(), "Available").Reason)
		require.Equal(t, "True", projectedMaaSTestConditionStatus(t, kube, hub.Namespace, reg.GetId(), "LabelsReconciled"))
	})
}

func TestFreshFailedHubProbesAdvanceObservationTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "osac"}}
		kube := projectedSpokeTestClient(t, hub.Name)
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: hub.Namespace}
		probe := func() {
			require.NoError(t, r.reportHubObservation(t.Context(), hub, false, "MaaSHubUnreachable", maasHubUnavailableMessage, time.Now(), false))
		}
		condition := func() v1alpha1.WorkloadClusterCondition {
			return projectedMaaSTestCondition(t, kube, hub.Namespace, hub.Name, "Available")
		}
		probe()
		before := condition()
		time.Sleep(maasHubHealthCheckInterval)
		probe()
		after := condition()
		require.Equal(t, before.LastTransitionTime, after.LastTransitionTime)
		require.True(t, before.LastObservedTime.Before(after.LastObservedTime.Time))
		observedAt := time.Now()
		publish := func() {
			require.NoError(t, r.reportHubObservation(t.Context(), hub, false, maasHubWatchUnavailableReason, maasHubWatchUnavailableMessage, observedAt, false))
		}
		publish()
		before = condition()
		time.Sleep(time.Second)
		publish()
		require.Equal(t, before, condition(), "a retry must reuse the original observation")
		observedAt = time.Now()
		publish()
		after = condition()
		require.Equal(t, before.LastTransitionTime, after.LastTransitionTime)
		require.Equal(t, observedAt.Unix(), after.LastObservedTime.Unix())
	})
}

func TestSpokeSnapshotIncludesObservedAndRegisteredNames(t *testing.T) {
	hubID := "hub-id"
	spoke := testMaaSSpokeRegistration("spoke-id", "")
	spoke.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: hubID}.Build())
	registeredName := "registered"
	spoke.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(registeredName)
	other := proto.Clone(spoke).(*privatev1.WorkloadCluster)
	other.GetSpec().GetMaasSpokeConfig().SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: "other-hub"}.Build())
	otherName := "other-spoke"
	other.GetSpec().GetMaasSpokeConfig().GetManagedCluster().SetName(otherName)
	reconciler := &MaaSWorkloadClusterReconciler{WorkloadClustersClient: &maasTestWorkloadClustersClient{
		registrations: map[string]*privatev1.WorkloadCluster{"spoke-id": spoke, "other-id": other},
	}}
	registered := testIdentityManagedCluster("id-a", nil)
	registered.SetName("registered")
	newCluster := testIdentityManagedCluster("id-b", nil)
	newCluster.SetName("new-on-acm")
	remote := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), registered, newCluster)
	recovery := &maasWatchRecovery{}
	require.NoError(t, reconciler.collectSpokeSnapshot(t.Context(), hubID, remote, recovery))
	require.Equal(t, map[string]struct{}{"registered": {}, "new-on-acm": {}}, recovery.names)
}

func TestMarkSpokesUnreachableResumesPastAlreadyMarkedPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const previouslyMarked = maasHubRegistrationsPageSize
		registrations := make(map[string]*privatev1.WorkloadCluster, previouslyMarked+1)
		projectedSpokes := make([]clnt.Object, 0, previouslyMarked+1)
		for index := int32(0); index < previouslyMarked; index++ {
			id := fmt.Sprintf("spoke-%03d", index)
			registrations[id] = privatev1.WorkloadCluster_builder{
				Id:       id,
				Metadata: privatev1.Metadata_builder{Name: id, Tenant: sharedTenant}.Build(),
				Status:   unreachableTestStatus(),
				Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
					MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
				}.Build()}.Build(),
			}.Build()
			projected := testProjectedSpokeForRegistration(t, registrations[id], "")
			projected.Status = kubernetesWorkloadClusterStatus(unreachableTestStatus())
			projectedSpokes = append(projectedSpokes, projected)
		}
		lastID := fmt.Sprintf("spoke-%03d", previouslyMarked)
		registrations[lastID] = privatev1.WorkloadCluster_builder{
			Id:       lastID,
			Metadata: privatev1.Metadata_builder{Name: lastID, Tenant: sharedTenant}.Build(),
			Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
				MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
			}.Build()}.Build(),
		}.Build()
		projectedSpokes = append(projectedSpokes, testProjectedSpokeForRegistration(t, registrations[lastID], ""))

		scheme := runtime.NewScheme()
		require.NoError(t, v1alpha1.AddToScheme(scheme))
		firstErr := errors.New("temporary projected read failure")
		failOnce := true
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&v1alpha1.WorkloadCluster{}).
			WithObjects(projectedSpokes...).WithObjects(testObservationHub()).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, obj clnt.Object, opts ...clnt.GetOption) error {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(200 * time.Millisecond):
				}
				if key.Name == "spoke-001" && failOnce {
					failOnce = false
					<-ctx.Done()
					return errors.Join(firstErr, ctx.Err())
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
		reconciler := &MaaSWorkloadClusterReconciler{
			Client: kubeClient, WorkloadClustersClient: &maasTestWorkloadClustersClient{registrations: registrations},
			namespace: "osac",
		}

		attempt := func() error {
			ctx, cancel := context.WithTimeout(t.Context(), maasReconciliationTimeout)
			defer cancel()
			return reconciler.markSpokesUnreachable(ctx, testObservationHub(), "MaaSHubUnreachable", "hub is down")
		}
		firstObservation := time.Now()
		require.ErrorIs(t, attempt(), context.DeadlineExceeded)
		require.ErrorIs(t, attempt(), firstErr, "finish the last page and retry the earlier failure")
		require.Equal(t, workloadClusterStatusFalse, projectedMaaSTestConditionStatus(t, kubeClient, "osac", lastID, "Available"))
		require.ErrorIs(t, attempt(), context.DeadlineExceeded)
		require.NoError(t, attempt())
		require.Empty(t, reconciler.probeSweeps)

		alreadyFailed := projectedMaaSTestCondition(t, kubeClient, "osac", "spoke-000", "Available")
		require.Equal(t, firstObservation.Unix(), alreadyFailed.LastObservedTime.Unix(),
			"retrying an outage sweep must not rewrite spokes already marked unreachable")
		require.Equal(t, workloadClusterStatusFalse, projectedMaaSTestConditionStatus(t, kubeClient, "osac", lastID, "Available"))
		require.Equal(t, "MaaSHubUnreachable", projectedMaaSTestCondition(t, kubeClient, "osac", lastID, "Available").Reason)
	})
}

func TestMarkSpokesUnreachableSkipsUnmanagedProjectedSpokes(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Id:       "spoke-id",
		Metadata: privatev1.Metadata_builder{Name: "spoke", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
		}.Build()}.Build(),
	}.Build()
	projected := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "spoke-id", Namespace: "osac",
			Annotations: map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged},
		},
		Status: v1alpha1.WorkloadClusterStatus{Conditions: []v1alpha1.WorkloadClusterCondition{{
			Type: "Available", Status: metav1.ConditionTrue, Reason: "ManagedClusterAvailable",
		}}},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(projected, testObservationHub()).Build()
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient,
		WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{registration.GetId(): registration},
		},
		namespace: "osac",
	}

	require.NoError(t, reconciler.markSpokesUnreachable(context.Background(), testObservationHub(), "MaaSHubUnreachable", "hub is down"))
	require.Equal(t, workloadClusterStatusTrue, projectedMaaSTestConditionStatus(t, kubeClient, "osac", "spoke-id", "Available"))
}

func TestMarkSpokesUnreachableUsesProjectedStatusWhenFulfillmentStatusLags(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Id:       "spoke-id",
		Metadata: privatev1.Metadata_builder{Name: "spoke", Tenant: sharedTenant}.Build(),
		Status:   unreachableTestStatus(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
		}.Build()}.Build(),
	}.Build()
	projected := testProjectedSpokeForRegistration(t, registration, "")
	projected.Status = kubernetesWorkloadClusterStatus(privatev1.WorkloadClusterStatus_builder{
		Conditions: []*privatev1.WorkloadClusterCondition{{
			Type: "Available", Status: workloadClusterStatusTrue, Reason: "ManagedClusterAvailable",
		}},
	}.Build())
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(projected, testObservationHub()).Build()
	unprojected := proto.CloneOf(registration)
	unprojected.SetId("pending-projection")
	reconciler := &MaaSWorkloadClusterReconciler{
		Client: kubeClient,
		WorkloadClustersClient: &maasTestWorkloadClustersClient{
			registrations: map[string]*privatev1.WorkloadCluster{registration.GetId(): registration, unprojected.GetId(): unprojected},
		},
		namespace: "osac",
	}

	require.NoError(t, reconciler.markSpokesUnreachable(context.Background(), testObservationHub(), "MaaSHubUnreachable", "hub is down"))
	require.Equal(t, workloadClusterStatusFalse, projectedMaaSTestConditionStatus(t, kubeClient, "osac", "spoke-id", "Available"))
	require.Equal(t, "MaaSHubUnreachable", projectedMaaSTestCondition(t, kubeClient, "osac", "spoke-id", "Available").Reason)
	require.Equal(t, string(metav1.ConditionUnknown), projectedMaaSTestConditionStatus(t, kubeClient, "osac", "spoke-id", "LabelsReconciled"))
}

func TestWorkloadClusterObservationTimestamp(t *testing.T) {
	for _, stamp := range []string{"2026-12-10T12:00:00Z", "2026-12-10T12:00:00.123456789Z"} {
		var condition v1alpha1.WorkloadClusterCondition
		encoded := `{"lastObservedTime":"` + stamp + `"}`
		require.NoError(t, json.Unmarshal([]byte(encoded), &condition))
		data, err := json.Marshal(condition.DeepCopy())
		require.NoError(t, err)
		require.Contains(t, string(data), `"lastObservedTime":"`+stamp+`"`)
	}
}

func TestSpokeOutageRefreshesObservationAfterSpecEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registration, kube := testProjectedMaaSSpokeRegistration(t, "spoke-id", "spoke-id", "cluster-identity-1")
		seedStaleSpokeObservation(t, kube, "spoke-id", "cluster-identity-1")
		r := &MaaSWorkloadClusterReconciler{Client: kube, namespace: "osac"}
		started := time.Now()
		publish := func() v1alpha1.WorkloadClusterCondition {
			require.NoError(t, r.updateSpokeFailure(t.Context(), registration, maasHubWatchUnavailableReason, "watch unavailable", true, started))
			return projectedMaaSTestCondition(t, kube, "osac", "spoke-id", "LabelsReconciled")
		}
		first := publish()
		time.Sleep(100 * time.Millisecond)
		require.Equal(t, first, publish())
		spoke := &v1alpha1.WorkloadCluster{}
		require.NoError(t, kube.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: "spoke-id"}, spoke))
		spoke.Generation++
		require.NoError(t, kube.Update(t.Context(), spoke))
		second := publish()
		require.True(t, first.LastObservedTime.Before(second.LastObservedTime.Time))
		require.Equal(t, first.LastTransitionTime, second.LastTransitionTime)
		require.Equal(t, second, publish())

		// The per-name Get finishes before the old sweep reaches this spoke again.
		time.Sleep(100 * time.Millisecond)
		require.NoError(t, r.updateSpokeFailure(t.Context(), registration, "ManagedClusterNotFound", "missing", false, time.Now()))
		missing := projectedMaaSTestCondition(t, kube, "osac", "spoke-id", "LabelsReconciled")
		require.Equal(t, "ManagedClusterNotFound", missing.Reason)
		reconciled := projectedMaaSTestCondition(t, kube, "osac", "spoke-id", "ManagedClusterReconciled")
		require.Equal(t, metav1.ConditionFalse, reconciled.Status)
		require.Equal(t, "ManagedClusterNotFound", reconciled.Reason)
		missingObject := getWorkloadClusterForTest(t, kube, "spoke-id")
		require.Equal(t, "cluster-identity-1", observedManagedClusterIdentity(missingObject.Status))
		require.Empty(t, missingObject.Status.MaaSSpokeStatus.ManagedCluster.Role)
		require.Nil(t, missingObject.Status.MaaSSpokeStatus.ManagedCluster.GPUs)
		require.NoError(t, kube.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: "spoke-id"}, spoke))
		spoke.Generation++
		require.NoError(t, kube.Update(t.Context(), spoke))
		require.Equal(t, missing, publish())
		spoke = getWorkloadClusterForTest(t, kube, "spoke-id")
		spoke.Status.MaaSSpokeStatus.ManagedCluster.Role = "inference"
		spoke.Status.MaaSSpokeStatus.ManagedCluster.GPUs = &v1alpha1.MaaSGPUInventory{Total: 1}
		require.NoError(t, kube.Status().Update(t.Context(), spoke))
		require.NoError(t, r.updateSpokeFailure(t.Context(), registration, managedClusterReadFailed, "forbidden", false, time.Now()))
		reconciled = projectedMaaSTestCondition(t, kube, "osac", "spoke-id", "ManagedClusterReconciled")
		require.Equal(t, metav1.ConditionUnknown, reconciled.Status)
		require.Equal(t, managedClusterReadFailed, reconciled.Reason)
		failedObject := getWorkloadClusterForTest(t, kube, "spoke-id")
		require.Equal(t, "cluster-identity-1", observedManagedClusterIdentity(failedObject.Status))
		require.Equal(t, "inference", failedObject.Status.MaaSSpokeStatus.ManagedCluster.Role)
		require.Equal(t, int32(1), failedObject.Status.MaaSSpokeStatus.ManagedCluster.GPUs.Total)
	})
}

func unreachableTestStatus() *privatev1.WorkloadClusterStatus {
	return privatev1.WorkloadClusterStatus_builder{Conditions: []*privatev1.WorkloadClusterCondition{
		{Type: "Available", Status: workloadClusterStatusFalse, Reason: "MaaSHubUnreachable"},
		{Type: "Unreachable", Status: workloadClusterStatusTrue, Reason: "MaaSHubUnreachable"},
		{Type: "LabelsReconciled", Status: string(metav1.ConditionUnknown), Reason: "MaaSHubUnreachable"},
	}}.Build()
}

func TestDeletedManagedClusterKeepsRegistrationsAndMarksThemUnavailable(t *testing.T) {
	registration := privatev1.WorkloadCluster_builder{
		Id: "manual-id", Metadata: privatev1.Metadata_builder{Name: "manual-cluster", Tenant: sharedTenant}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			MaasHub: privatev1.WorkloadClusterLocalReference_builder{Id: "hub-id"}.Build(),
		}.Build()}.Build(),
	}.Build()
	auto := proto.Clone(registration).(*privatev1.WorkloadCluster)
	auto.SetId("auto-id")
	auto.GetMetadata().SetName("auto-managed-cluster")
	manualClusterName := "manual-cluster"
	auto.GetSpec().GetMaasSpokeConfig().SetManagedCluster(privatev1.MaasManagedClusterConfig_builder{
		Name: &manualClusterName,
	}.Build())
	auto.GetSpec().GetMaasSpokeConfig().SetAutoDiscovered(true)
	client := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{
		registration.GetId(): registration, auto.GetId(): auto,
	}}
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).
		WithObjects(testProjectedSpokeForRegistration(t, registration, ""), testProjectedSpokeForRegistration(t, auto, "")).Build()
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, WorkloadClustersClient: client, namespace: "osac"}
	hub := testObservationHub()
	hub.Annotations = map[string]string{osacManagementStateAnnotation: ManagementStateUnmanaged}
	require.NoError(t, kubeClient.Create(t.Context(), hub))
	report := func() error {
		_, err := reconciler.reportSpokeReadFailure(t.Context(), hub, "manual-cluster", time.Now(), "ManagedClusterNotFound", "ACM ManagedCluster was not found")
		return err
	}
	require.NoError(t, report())
	_, found := projectedMaaSTestConditionIfExists(t, kubeClient, hub.Namespace, registration.GetId(), "Available")
	require.False(t, found, "an opted-out Hub does not report failed reads from its worker")
	delete(hub.Annotations, osacManagementStateAnnotation)
	require.NoError(t, kubeClient.Update(t.Context(), hub))
	require.NoError(t, report())
	require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, "osac", registration.GetId(), "Available").Reason)
	require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, "osac", auto.GetId(), "Available").Reason)
	require.Contains(t, client.registrations, registration.GetId())
	require.Contains(t, client.registrations, auto.GetId())
	require.Zero(t, client.deleteCalls)
}

func TestMaaSStatusUpdatesProjectedCRWithoutWritingFulfillment(t *testing.T) {
	registration, kubeClient := testProjectedMaaSSpokeRegistration(t, "spoke-id", "spoke-id", "")
	fulfillmentClient := &maasTestWorkloadClustersClient{registrations: map[string]*privatev1.WorkloadCluster{}}
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, WorkloadClustersClient: fulfillmentClient, namespace: "osac"}

	require.NoError(t, reconciler.updateSpokeFailure(context.Background(), registration, "ManagedClusterNotFound", "missing", false, time.Now()))
	require.Equal(t, "ManagedClusterNotFound", projectedMaaSTestCondition(t, kubeClient, "osac", "spoke-id", "Available").Reason)
	fulfillmentClient.mu.Lock()
	defer fulfillmentClient.mu.Unlock()
	require.Zero(t, fulfillmentClient.updateCalls)
	require.Zero(t, fulfillmentClient.signalCalls)
}

func TestNotFoundForRetargetedManagedClusterDoesNotClearObservation(t *testing.T) {
	registration, kubeClient := testProjectedMaaSSpokeRegistration(t, "spoke-id", "site-a", "identity-a")
	seedStaleSpokeObservation(t, kubeClient, registration.GetId(), "identity-a")
	projected := getWorkloadClusterForTest(t, kubeClient, registration.GetId())
	projected.Spec.MaasSpokeConfig.ManagedCluster.Name = "site-b"
	require.NoError(t, kubeClient.Update(t.Context(), projected))
	before := getWorkloadClusterForTest(t, kubeClient, registration.GetId()).Status.DeepCopy()
	reconciler := &MaaSWorkloadClusterReconciler{Client: kubeClient, namespace: "osac"}

	require.NoError(t, reconciler.updateSpokeFailure(
		t.Context(), registration, managedClusterNotFoundReason, "missing", false, time.Now(),
	))

	after := getWorkloadClusterForTest(t, kubeClient, registration.GetId()).Status
	require.Equal(t, before, &after, "a NotFound for site-a must not clear the observation after projection retargets to site-b")
}

func projectedSpokeTestClient(t *testing.T, id string) clnt.Client {
	return projectedSpokeTestClientWithIdentity(t, id, "")
}

func projectedSpokeTestClientWithIDs(t *testing.T, ids ...string) clnt.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	objects := make([]clnt.Object, 0, len(ids))
	for _, id := range ids {
		objects = append(objects, &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "osac"}})
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(objects...).Build()
}

func testObservationHub() *v1alpha1.WorkloadCluster {
	return &v1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "hub-id", Namespace: "osac", UID: "hub-uid"}}
}

func projectedSpokeTestClientWithIdentity(t *testing.T, id, identity string) clnt.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(testProjectedSpoke(id, identity), testObservationHub()).Build()
}

func projectedSpokeTestClientForRegistration(
	t *testing.T, registration *privatev1.WorkloadCluster, identity string,
) clnt.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	projected := testProjectedSpokeForRegistration(t, registration, identity)
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).
		WithObjects(projected, testObservationHub()).Build()
}

func projectedSpokeTestClientForRegistrations(
	t *testing.T, registrations ...*privatev1.WorkloadCluster,
) clnt.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	objects := make([]clnt.Object, 0, len(registrations)+1)
	objects = append(objects, testObservationHub())
	for _, registration := range registrations {
		objects = append(objects, testProjectedSpokeForRegistration(t, registration, ""))
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.WorkloadCluster{}).WithObjects(objects...).Build()
}

func seedStaleSpokeObservation(t *testing.T, client clnt.Client, id, identity string) {
	t.Helper()
	object := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: id}, object))
	managedCluster := object.Status.MaaSSpokeStatus.ManagedCluster
	managedCluster.AIGridMember = true
	managedCluster.Role = "inference"
	managedCluster.State = "READY"
	managedCluster.GPUs = &v1alpha1.MaaSGPUInventory{Total: 1}
	object.Status.Conditions = append(object.Status.Conditions, v1alpha1.WorkloadClusterCondition{
		Type: "ManagedClusterReconciled", Status: metav1.ConditionTrue, Reason: "ConfigurationApplied",
	})
	setObservedManagedClusterIdentity(&object.Status, identity)
	require.NoError(t, client.Status().Update(t.Context(), object))
}

func getWorkloadClusterForTest(t *testing.T, client clnt.Client, id string) *v1alpha1.WorkloadCluster {
	t.Helper()
	object := &v1alpha1.WorkloadCluster{}
	require.NoError(t, client.Get(t.Context(), types.NamespacedName{Namespace: "osac", Name: id}, object))
	return object
}

func testProjectedSpoke(id, identity string) *v1alpha1.WorkloadCluster {
	result := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "osac"},
		Spec: v1alpha1.WorkloadClusterSpec{MaasSpokeConfig: &v1alpha1.MaasSpokeConfig{
			ManagedCluster: &v1alpha1.MaasManagedClusterConfig{Name: id, Labels: map[string]string{
				"ai-grid/enabled": "true", "ai-grid/role": "inference", "location": "west",
			}},
		}},
	}
	setObservedManagedClusterIdentity(&result.Status, identity)
	return result
}

func testProjectedSpokeForRegistration(
	t *testing.T, registration *privatev1.WorkloadCluster, identity string,
) *v1alpha1.WorkloadCluster {
	t.Helper()
	spec := registration.GetSpec()
	projected := &v1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Name: registration.GetId(), Namespace: "osac"},
		Spec:       v1alpha1.WorkloadClusterSpec{SourceHub: spec.GetSourceHub().GetId(), Secret: spec.GetSecret().GetId()},
	}
	for _, clusterType := range spec.GetClusterTypes() {
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			projected.Spec.ClusterTypes = append(projected.Spec.ClusterTypes, v1alpha1.WorkloadClusterTypeMaaSHub)
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			projected.Spec.ClusterTypes = append(projected.Spec.ClusterTypes, v1alpha1.WorkloadClusterTypeMaaSSpoke)
		case privatev1.ClusterType_CLUSTER_TYPE_VMAAS:
			projected.Spec.ClusterTypes = append(projected.Spec.ClusterTypes, v1alpha1.WorkloadClusterTypeVMaaS)
		case privatev1.ClusterType_CLUSTER_TYPE_CLAAS:
			projected.Spec.ClusterTypes = append(projected.Spec.ClusterTypes, v1alpha1.WorkloadClusterTypeCLaaS)
		}
	}
	if spec.GetMaasHubConfig() != nil {
		projected.Spec.MaasHubConfig = &v1alpha1.MaasHubConfig{}
	}
	if config := spec.GetMaasSpokeConfig(); config != nil {
		projected.Spec.MaasSpokeConfig = &v1alpha1.MaasSpokeConfig{
			MaasHub: config.GetMaasHub().GetId(), AutoDiscovered: config.GetAutoDiscovered(),
		}
		if managed := config.GetManagedCluster(); managed != nil {
			name := managed.GetName()
			if name == "" {
				name = registration.GetMetadata().GetName()
				if name == "" {
					name = registration.GetId()
				}
			}
			projected.Spec.MaasSpokeConfig.ManagedCluster = &v1alpha1.MaasManagedClusterConfig{
				Name: name, Labels: managed.GetLabels(), Annotations: managed.GetAnnotations(),
			}
			if managed.HasHubAcceptsClient() {
				projected.Spec.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(managed.GetHubAcceptsClient())
			}
		}
	}
	setObservedManagedClusterIdentity(&projected.Status, identity)
	require.True(t, workloadClusterMatchesRegistration(projected, registration), "test projection must match its Fulfillment registration")
	return projected
}

func projectedMaaSTestCondition(t *testing.T, client clnt.Client, namespace, id, conditionType string) v1alpha1.WorkloadClusterCondition {
	t.Helper()
	condition, found := projectedMaaSTestConditionIfExists(t, client, namespace, id, conditionType)
	require.True(t, found, "condition %q not found", conditionType)
	return condition
}

func projectedMaaSTestConditionIfExists(
	t *testing.T, client clnt.Client, namespace, id, conditionType string,
) (v1alpha1.WorkloadClusterCondition, bool) {
	t.Helper()
	object := &v1alpha1.WorkloadCluster{}
	if err := client.Get(t.Context(), types.NamespacedName{Name: id, Namespace: namespace}, object); err != nil {
		return v1alpha1.WorkloadClusterCondition{}, false
	}
	for _, condition := range object.Status.Conditions {
		if condition.Type == conditionType {
			return condition, true
		}
	}
	return v1alpha1.WorkloadClusterCondition{}, false
}

func projectedMaaSTestConditionStatus(t *testing.T, client clnt.Client, namespace, id, conditionType string) string {
	t.Helper()
	condition, _ := projectedMaaSTestConditionIfExists(t, client, namespace, id, conditionType)
	return string(condition.Status)
}

func waitForMaaSWatch(t *testing.T, watchRequests *atomic.Uint64, previous uint64) {
	t.Helper()
	require.Eventually(t, func() bool { return watchRequests.Load() > previous }, 5*time.Second, 10*time.Millisecond,
		"timed out waiting for the MaaS ManagedCluster informer to start watching")
}

func newMaaSTestOutageAPIServer(
	t *testing.T,
	apiAvailable *atomic.Bool,
	allowWatch chan struct{},
	ordinaryRejected *atomic.Bool,
	watchRequests, healthyWatchRequests *atomic.Uint64,
	interruption *maaSTestWatchInterruption,
	managedClusterMu *sync.Mutex,
	managedCluster map[string]any,
) *httptest.Server {
	writeJSON := func(w http.ResponseWriter, object any) bool {
		if err := json.NewEncoder(w).Encode(object); err != nil {
			t.Errorf("write test API response: %v", err)
			return false
		}
		return true
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		managedClustersPath := "/apis/cluster.open-cluster-management.io/v1/managedclusters"
		managedClusterPath := managedClustersPath + "/spoke-cluster"
		applicationsPath := "/apis/argoproj.io/v1alpha1/namespaces/openshift-gitops/applications"
		if r.URL.Path != managedClustersPath && r.URL.Path != managedClusterPath && r.URL.Path != applicationsPath {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("watch") == "true" {
			watchRequests.Add(1)
			if !apiAvailable.Load() {
				http.Error(w, "MaaS API unavailable", http.StatusServiceUnavailable)
				return
			}
			if interruption.blockHandshake(r.Context()) {
				return
			}
			select {
			case <-allowWatch:
			default:
				if r.URL.Query().Get("sendInitialEvents") == "true" || !ordinaryRejected.Swap(true) {
					http.Error(w, "MaaS watch forbidden", http.StatusForbidden)
					return
				}
				select {
				case <-allowWatch:
				case <-r.Context().Done():
					return
				}
			}
			healthyWatchRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			managedClusterMu.Lock()
			writeSucceeded := writeJSON(w, map[string]any{"type": "ADDED", "object": managedCluster})
			managedClusterMu.Unlock()
			if !writeSucceeded {
				return
			}
			if !writeJSON(w, map[string]any{"type": "BOOKMARK", "object": map[string]any{
				"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedCluster",
				"metadata": map[string]any{
					"resourceVersion": "1",
					"annotations":     map[string]string{"k8s.io/initial-events-end": "true"},
				},
			}}) {
				return
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			interruption.waitForClose(r.Context())
			return
		}
		if !apiAvailable.Load() {
			http.Error(w, "MaaS API unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == applicationsPath {
			w.Header().Set("Content-Type", "application/json")
			writeJSON(w, map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "ApplicationList",
				"metadata": map[string]string{"resourceVersion": "1"}, "items": []any{},
			})
			return
		}
		if r.Method == http.MethodPatch && r.URL.Path == managedClusterPath {
			body, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				http.Error(w, readErr.Error(), http.StatusBadRequest)
				return
			}
			var patch struct {
				Metadata struct {
					ResourceVersion string             `json:"resourceVersion"`
					Labels          map[string]*string `json:"labels"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(body, &patch); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			managedClusterMu.Lock()
			metadata := managedCluster["metadata"].(map[string]any)
			if patch.Metadata.ResourceVersion == "" || patch.Metadata.ResourceVersion != metadata["resourceVersion"] {
				managedClusterMu.Unlock()
				http.Error(w, "ManagedCluster resourceVersion precondition failed", http.StatusConflict)
				return
			}
			labels, _ := metadata["labels"].(map[string]any)
			if labels == nil {
				labels = make(map[string]any)
			}
			for key, value := range patch.Metadata.Labels {
				if value == nil {
					delete(labels, key)
				} else {
					labels[key] = *value
				}
			}
			metadata["labels"] = labels
			managedClusterMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			managedClusterMu.Lock()
			writeJSON(w, managedCluster)
			managedClusterMu.Unlock()
			return
		}
		if r.URL.Path == managedClusterPath {
			w.Header().Set("Content-Type", "application/json")
			managedClusterMu.Lock()
			writeJSON(w, managedCluster)
			managedClusterMu.Unlock()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		managedClusterMu.Lock()
		writeJSON(w, map[string]any{
			"apiVersion": "cluster.open-cluster-management.io/v1", "kind": "ManagedClusterList",
			"metadata": map[string]string{"resourceVersion": "1"}, "items": []any{managedCluster},
		})
		managedClusterMu.Unlock()
	}))

}
