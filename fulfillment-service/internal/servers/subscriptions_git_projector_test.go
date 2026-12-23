/*
Copyright (c) 2026 Red Hat Inc.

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

package servers

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func testPrivateSubscription() *privatev1.Subscription {
	return privatev1.Subscription_builder{
		Id: "tenant-a-access",
		Metadata: privatev1.Metadata_builder{
			Name: "tenant-a-access", Version: 1,
			Finalizers: []string{SubscriptionGitFinalizer},
		}.Build(),
		Spec: privatev1.SubscriptionSpec_builder{
			Organization: privatev1.SubscriptionOrganization_builder{Id: "tenant-a"}.Build(),
			Owner:        privatev1.SubscriptionOwner_builder{Groups: []string{"developers"}, Users: []string{"service-user"}}.Build(),
			ModelRefs: []*privatev1.SubscriptionModelRef{privatev1.SubscriptionModelRef_builder{
				Name: "granite-3b", TokenRateLimits: []*privatev1.TokenRateLimit{privatev1.TokenRateLimit_builder{Limit: 1000, Window: "1m"}.Build()},
			}.Build()},
		}.Build(),
	}.Build()
}

func TestSubscriptionsStatusObserverReportsSavedToGitWhenObservationsMissing(t *testing.T) {
	ctx := context.Background()
	// Lab condition: the registered MaaS Hub exists but never populates
	// status.catalog_applications. Status must surface SavedToGit, not a
	// permanent Pending HubUnavailable.
	observer, err := NewSubscriptionsStatusObserver(staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
		maasHubWorkloadClusterWithObservations("hub-id", nil),
	}}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "hub-id", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe Subscription status: %v", err)
	}
	if statusValue.GetState() != publicv1.SubscriptionState_SUBSCRIPTION_STATE_ACTIVE || len(statusValue.GetConditions()) != 2 || statusValue.GetConditions()[0].GetReason() != "SavedToGit" {
		t.Fatalf("status = %v, want Active/SavedToGit", statusValue)
	}
	if mirrored := statusValue.GetConditions()[1]; mirrored.GetType() != publicv1.SubscriptionConditionType_SUBSCRIPTION_CONDITION_TYPE_MIRRORED || mirrored.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_FALSE || mirrored.GetReason() != "ObservationsUnavailable" {
		t.Fatalf("Mirrored condition = %v, want False/ObservationsUnavailable", mirrored)
	}
}

func TestSubscriptionsStatusObserverReportsHubUnavailableOnRealErrors(t *testing.T) {
	ctx := context.Background()
	// A real read failure (hub listing fails) must still surface
	// Pending/HubUnavailable: SavedToGit is reserved for the soft
	// no-hub/no-observations condition.
	observer, err := NewSubscriptionsStatusObserver(failingWorkloadClustersLister{err: context.DeadlineExceeded}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "hub-id", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe Subscription status: %v", err)
	}
	if statusValue.GetState() != publicv1.SubscriptionState_SUBSCRIPTION_STATE_PENDING || len(statusValue.GetConditions()) != 1 || statusValue.GetConditions()[0].GetReason() != "HubUnavailable" {
		t.Fatalf("status = %v, want Pending/HubUnavailable", statusValue)
	}
}

func TestSubscriptionsStatusObserverReportsHubUnavailableWhenHubCannotBeResolved(t *testing.T) {
	ctx := context.Background()
	// The reconciler passes an empty hub ID whenever it cannot resolve the
	// hub. A failure to list hubs must not be mistaken for "no hub
	// registered" and reported as SavedToGit.
	observer, err := NewSubscriptionsStatusObserver(failingWorkloadClustersLister{err: context.DeadlineExceeded}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe Subscription status: %v", err)
	}
	if statusValue.GetState() != publicv1.SubscriptionState_SUBSCRIPTION_STATE_PENDING || len(statusValue.GetConditions()) != 1 || statusValue.GetConditions()[0].GetReason() != "HubUnavailable" {
		t.Fatalf("status = %v, want Pending/HubUnavailable", statusValue)
	}
}

func TestSubscriptionsStatusObserverReportsSavedToGitWhenNoHubRegistered(t *testing.T) {
	ctx := context.Background()
	observer, err := NewSubscriptionsStatusObserver(staticWorkloadClustersLister{}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe Subscription status: %v", err)
	}
	if statusValue.GetState() != publicv1.SubscriptionState_SUBSCRIPTION_STATE_ACTIVE || len(statusValue.GetConditions()) != 2 || statusValue.GetConditions()[0].GetReason() != "SavedToGit" {
		t.Fatalf("status = %v, want Active/SavedToGit", statusValue)
	}
}

func TestSubscriptionsStatusObserverDropsStaleModelRefStatuses(t *testing.T) {
	ctx := context.Background()
	for name, lister := range map[string]workloadClustersLister{
		"observations missing": staticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
			maasHubWorkloadClusterWithObservations("hub-id", nil),
		}},
		"hub read fails": failingWorkloadClustersLister{err: context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			observer, err := NewSubscriptionsStatusObserver(lister, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
			if err != nil {
				t.Fatalf("create status observer: %v", err)
			}
			subscription := testPrivateSubscription()
			subscription.SetStatus(privatev1.SubscriptionStatus_builder{
				State: privatev1.SubscriptionState_SUBSCRIPTION_STATE_ACTIVE,
				ModelRefStatuses: []*privatev1.ResourceRefStatus{privatev1.ResourceRefStatus_builder{
					Name: "granite-3b", Ready: true,
				}.Build()},
			}.Build())
			statusValue, err := observer.Observe(ctx, "hub-id", subscription)
			if err != nil {
				t.Fatalf("observe Subscription status: %v", err)
			}
			if len(statusValue.GetModelRefStatuses()) != 0 {
				t.Fatalf("ModelRefStatuses = %v, want none when hub status cannot be read", statusValue.GetModelRefStatuses())
			}
		})
	}
}

func TestSubscriptionsGitProjectorReconcilesAndDeletesProjection(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(map[string][]byte{modelDeploymentPath("granite-3b"): []byte("kind: Deployment\n")})
	projector, err := NewSubscriptionsGitProjector(writer, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace,
		func(_ context.Context, tenantID string) (string, error) { return tenantID, nil })
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	observer, err := NewSubscriptionsStatusObserver(nil, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	subscription := testPrivateSubscription()
	if err := projector.Reconcile(ctx, subscription); err != nil {
		t.Fatalf("project Subscription: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "", subscription)
	if err != nil {
		t.Fatalf("observe Subscription status: %v", err)
	}
	if statusValue.GetState() != publicv1.SubscriptionState_SUBSCRIPTION_STATE_ACTIVE || len(statusValue.GetConditions()) != 2 || statusValue.GetConditions()[0].GetReason() != "SavedToGit" {
		t.Fatalf("status = %v, want Active/SavedToGit", statusValue)
	}
	if mirrored := statusValue.GetConditions()[1]; mirrored.GetType() != publicv1.SubscriptionConditionType_SUBSCRIPTION_CONDITION_TYPE_MIRRORED || mirrored.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_FALSE || mirrored.GetReason() != "ObservationsUnavailable" {
		t.Fatalf("Mirrored condition = %v, want False/ObservationsUnavailable", mirrored)
	}
	if len(statusValue.GetAuthPolicies()) != 1 || statusValue.GetAuthPolicies()[0].GetId() != "tenant-a-access-policy" {
		t.Fatalf("AuthPolicy status = %v", statusValue.GetAuthPolicies())
	}
	if len(statusValue.GetModelRegistrations()) != 1 || statusValue.GetModelRegistrations()[0].GetName() != "granite-3b" {
		t.Fatalf("ModelRegistration status = %v", statusValue.GetModelRegistrations())
	}

	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read first Git head: %v", err)
	}
	firstRevision := head.Revision()
	data, err := head.Read(subscriptionGitPath(subscription.GetId()))
	if err != nil {
		t.Fatalf("read projected Subscription: %v", err)
	}
	if !strings.Contains(string(data), "kind: MaaSSubscription") || !strings.Contains(string(data), "kind: MaaSAuthPolicy") || !strings.Contains(string(data), "tenant-a/developers") {
		t.Fatalf("projected YAML is missing expected objects or qualified group: %s", data)
	}
	if strings.Contains(string(data), apiKeyRetainOnDeleteAnnotation) {
		t.Fatalf("projected YAML retains API keys on delete: %s", data)
	}

	if err := projector.Reconcile(ctx, subscription); err != nil {
		t.Fatalf("reconcile unchanged Subscription: %v", err)
	}
	head, err = writer.Head(ctx)
	if err != nil {
		t.Fatalf("read second Git head: %v", err)
	}
	if head.Revision() != firstRevision {
		t.Fatalf("unchanged Subscription created revision %q; want %q", head.Revision(), firstRevision)
	}

	subscription.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
	if err := projector.Reconcile(ctx, subscription); err != nil {
		t.Fatalf("delete Subscription projection: %v", err)
	}
	head, err = writer.Head(ctx)
	if err != nil {
		t.Fatalf("read final Git head: %v", err)
	}
	if _, err := head.Read(subscriptionGitPath(subscription.GetId())); !errors.Is(err, gitops.ErrNotFound) {
		t.Fatalf("Subscription read error = %v, want %v", err, gitops.ErrNotFound)
	}
}

func TestSubscriptionsGitProjectorDeletesProjectionMissingFromCachedHead(t *testing.T) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(nil)
	stale, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read cached head: %v", err)
	}
	subscription := testPrivateSubscription()
	if _, err := writer.Commit(ctx, stale.Revision(), gitops.Change{
		Put:     map[string][]byte{subscriptionGitPath(subscription.GetId()): []byte("kind: MaaSSubscription\n")},
		Message: "seed subscription projection",
	}); err != nil {
		t.Fatalf("seed subscription projection: %v", err)
	}
	projector, err := NewSubscriptionsGitProjector(&staleHeadWriter{Writer: writer, stale: stale},
		slog.New(slog.DiscardHandler), defaultSubscriptionNamespace,
		func(_ context.Context, tenantID string) (string, error) { return tenantID, nil })
	if err != nil {
		t.Fatalf("create projector: %v", err)
	}
	subscription.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
	if err := projector.Reconcile(ctx, subscription); err != nil {
		t.Fatalf("delete projection missing from cached head: %v", err)
	}
	head, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read Git head after deletion: %v", err)
	}
	if _, err := head.Read(subscriptionGitPath(subscription.GetId())); !errors.Is(err, gitops.ErrNotFound) {
		t.Fatalf("subscription read error = %v, want ErrNotFound", err)
	}
	if err := projector.Reconcile(ctx, subscription); err != nil {
		t.Fatalf("repeat deletion after confirmed absence: %v", err)
	}
}

func TestSubscriptionsStatusObserverCollectsCatalogApplications(t *testing.T) {
	apps := []*privatev1.CatalogApplicationObservation{
		privatev1.CatalogApplicationObservation_builder{
			Name: DefaultCatalogSubscriptionsAppSet + "-cluster-a", ApplicationSet: DefaultCatalogSubscriptionsAppSet, Cluster: "cluster-a",
			Resources: []*privatev1.CatalogResourceObservation{
				privatev1.CatalogResourceObservation_builder{Kind: kindMaaSSubscription, Name: "tenant-a-access", SyncStatus: "Synced", HealthStatus: "Healthy"}.Build(),
				privatev1.CatalogResourceObservation_builder{Kind: kindMaaSAuthPolicy, Name: "tenant-a-access-policy", SyncStatus: "Synced", HealthStatus: "Healthy"}.Build(),
			},
		}.Build(),
		privatev1.CatalogApplicationObservation_builder{
			Name: DefaultCatalogIngressAppSet + "-cluster-a", ApplicationSet: DefaultCatalogIngressAppSet, Cluster: "cluster-a",
			Resources: []*privatev1.CatalogResourceObservation{
				privatev1.CatalogResourceObservation_builder{Kind: kindMaaSModelRef, Name: "granite-3b", SyncStatus: "Synced", HealthStatus: "Healthy"}.Build(),
			},
		}.Build(),
	}
	hub := privatev1.WorkloadCluster_builder{
		Id:       "maas-hub-registration",
		Metadata: privatev1.Metadata_builder{Name: "maas-hub-registration"}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			SourceHub:    privatev1.HubLocalReference_builder{Id: "hub-a"}.Build(),
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		}.Build(),
		Status: privatev1.WorkloadClusterStatus_builder{
			CatalogApplications: privatev1.CatalogApplicationsObservation_builder{
				ObservedAt: timestamppb.Now(), Applications: apps,
			}.Build(),
		}.Build(),
	}.Build()
	workloadClusters := &workloadClustersListTestServer{hub: hub}
	observer, err := NewSubscriptionsStatusObserver(workloadClusters, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(context.Background(), "maas-hub-registration", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe subscription status: %v", err)
	}
	if statusValue.GetState() != publicv1.SubscriptionState_SUBSCRIPTION_STATE_ACTIVE {
		t.Fatalf("Subscription state = %q, want Active", statusValue.GetState())
	}
	if len(statusValue.GetAuthPolicies()) != 1 || statusValue.GetAuthPolicies()[0].GetPhase() != publicv1.AuthPolicyPhase_AUTH_POLICY_PHASE_ACTIVE {
		t.Fatalf("AuthPolicy status = %v, want one Active policy", statusValue.GetAuthPolicies())
	}
	if len(statusValue.GetModelRegistrations()) != 1 || statusValue.GetModelRegistrations()[0].GetPhase() != publicv1.ModelRegistrationPhase_MODEL_REGISTRATION_PHASE_READY {
		t.Fatalf("ModelRegistration status = %v, want one Ready registration", statusValue.GetModelRegistrations())
	}
	conditions := statusValue.GetModelRegistrations()[0].GetConditions()
	if len(conditions) != 1 || conditions[0].GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_TRUE || conditions[0].GetReason() != "Ready" {
		t.Fatalf("ModelRegistration conditions = %v, want Ready=True", conditions)
	}
	if len(workloadClusters.filters) != 1 {
		t.Fatalf("Fulfillment WorkloadClusters list calls = %d, want one hub lookup", len(workloadClusters.filters))
	}
}
