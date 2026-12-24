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

package subscriptions

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	testMaaSSubscriptionKind = "MaaSSubscription"
	testMaaSAuthPolicyKind   = "MaaSAuthPolicy"
	testMaaSModelRefKind     = "MaaSModelRef"
)

type subscriptionStaticWorkloadClustersLister struct {
	items []*privatev1.WorkloadCluster
}

func (l subscriptionStaticWorkloadClustersLister) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return privatev1.WorkloadClustersListResponse_builder{Total: int32(len(l.items)), Items: l.items}.Build(), nil
}

type subscriptionFailingWorkloadClustersLister struct{ err error }

func (l subscriptionFailingWorkloadClustersLister) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return nil, l.err
}

type subscriptionWorkloadClustersListTestServer struct {
	hub     *privatev1.WorkloadCluster
	filters []string
}

type staleHeadWriter struct {
	gitops.Writer
	stale gitops.Snapshot
}

func (w *staleHeadWriter) Head(context.Context) (gitops.Snapshot, error) {
	return w.stale, nil
}

func (s *subscriptionWorkloadClustersListTestServer) List(_ context.Context, request *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	s.filters = append(s.filters, request.GetFilter())
	return privatev1.WorkloadClustersListResponse_builder{Total: 1, Items: []*privatev1.WorkloadCluster{s.hub}}.Build(), nil
}

func subscriptionHubWithObservations(id string, observation *privatev1.CatalogApplicationsObservation) *privatev1.WorkloadCluster {
	status := privatev1.WorkloadClusterStatus_builder{}
	if observation != nil {
		status.CatalogApplications = observation
	}
	return privatev1.WorkloadCluster_builder{
		Id:       id,
		Metadata: privatev1.Metadata_builder{Name: id}.Build(),
		Spec: privatev1.WorkloadClusterSpec_builder{
			ClusterTypes: []privatev1.ClusterType{privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB},
		}.Build(),
		Status: status.Build(),
	}.Build()
}

func testPrivateSubscription() *privatev1.Subscription {
	return privatev1.Subscription_builder{
		Id: "tenant-a-access",
		Metadata: privatev1.Metadata_builder{
			Name: "tenant-a-access", Version: 1,
			Finalizers: []string{GitFinalizer},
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

type subscriptionTestReporter interface {
	Errorf(string, ...any)
	Fatal(...any)
	Fatalf(string, ...any)
}

var _ = Describe("Subscription Git projection and status", func() {
	It("reports SavedToGit when catalog observations are missing", func() {
		testSubscriptionsStatusObserverReportsSavedToGitWhenObservationsMissing(GinkgoT())
	})
	It("reports HubUnavailable for real hub read failures", func() {
		testSubscriptionsStatusObserverReportsHubUnavailableOnRealErrors(GinkgoT())
	})
	It("reports HubUnavailable when the hub cannot be resolved", func() {
		testSubscriptionsStatusObserverReportsHubUnavailableWhenHubCannotBeResolved(GinkgoT())
	})
	It("reports SavedToGit when no hub is registered", func() {
		testSubscriptionsStatusObserverReportsSavedToGitWhenNoHubRegistered(GinkgoT())
	})
	It("drops stale model reference statuses when observations are unavailable", func() {
		testSubscriptionsStatusObserverDropsStaleModelRefStatuses(GinkgoT())
	})
	It("reconciles and deletes the Git projection", func() {
		testSubscriptionsGitProjectorReconcilesAndDeletesProjection(GinkgoT())
	})
	It("deletes a projection missing from the cached Git head", func() {
		testSubscriptionsGitProjectorDeletesProjectionMissingFromCachedHead(GinkgoT())
	})
	It("collects catalog Application status", func() {
		testSubscriptionsStatusObserverCollectsCatalogApplications(GinkgoT())
	})
})

func testSubscriptionsStatusObserverReportsSavedToGitWhenObservationsMissing(t subscriptionTestReporter) {
	ctx := context.Background()
	// Lab condition: the registered MaaS Hub exists but never populates
	// status.catalog_applications. Status must surface SavedToGit, not a
	// permanent Pending HubUnavailable.
	observer, err := NewSubscriptionsStatusObserver(subscriptionStaticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
		subscriptionHubWithObservations("hub-id", nil),
	}}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "hub-id", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe Subscription status: %v", err)
	}
	if statusValue.GetPhase() != PhaseActive || len(statusValue.GetConditions()) != 2 || statusValue.GetConditions()[0].GetReason() != "SavedToGit" {
		t.Fatalf("status = %v, want Active/SavedToGit", statusValue)
	}
	if mirrored := statusValue.GetConditions()[1]; mirrored.GetType() != ConditionMirrored || mirrored.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_FALSE || mirrored.GetReason() != "ObservationsUnavailable" {
		t.Fatalf("Mirrored condition = %v, want False/ObservationsUnavailable", mirrored)
	}
}

func testSubscriptionsStatusObserverReportsHubUnavailableOnRealErrors(t subscriptionTestReporter) {
	ctx := context.Background()
	// A real read failure (hub listing fails) must still surface
	// Pending/HubUnavailable: SavedToGit is reserved for the soft
	// no-hub/no-observations condition.
	observer, err := NewSubscriptionsStatusObserver(subscriptionFailingWorkloadClustersLister{err: context.DeadlineExceeded}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "hub-id", testPrivateSubscription())
	if !errors.Is(err, ErrStatusUnavailable) {
		t.Fatalf("observe Subscription status error = %v, want ErrStatusUnavailable", err)
	}
	if statusValue.GetPhase() != PhasePending || len(statusValue.GetConditions()) != 1 || statusValue.GetConditions()[0].GetReason() != "HubUnavailable" {
		t.Fatalf("status = %v, want Pending/HubUnavailable", statusValue)
	}
}

func testSubscriptionsStatusObserverReportsHubUnavailableWhenHubCannotBeResolved(t subscriptionTestReporter) {
	ctx := context.Background()
	// The reconciler passes an empty hub ID whenever it cannot resolve the
	// hub. A failure to list hubs must not be mistaken for "no hub
	// registered" and reported as SavedToGit.
	observer, err := NewSubscriptionsStatusObserver(subscriptionFailingWorkloadClustersLister{err: context.DeadlineExceeded}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "", testPrivateSubscription())
	if !errors.Is(err, ErrStatusUnavailable) {
		t.Fatalf("observe Subscription status error = %v, want ErrStatusUnavailable", err)
	}
	if statusValue.GetPhase() != PhasePending || len(statusValue.GetConditions()) != 1 || statusValue.GetConditions()[0].GetReason() != "HubUnavailable" {
		t.Fatalf("status = %v, want Pending/HubUnavailable", statusValue)
	}
}

func testSubscriptionsStatusObserverReportsSavedToGitWhenNoHubRegistered(t subscriptionTestReporter) {
	ctx := context.Background()
	observer, err := NewSubscriptionsStatusObserver(subscriptionStaticWorkloadClustersLister{}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(ctx, "", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe Subscription status: %v", err)
	}
	if statusValue.GetPhase() != PhaseActive || len(statusValue.GetConditions()) != 2 || statusValue.GetConditions()[0].GetReason() != "SavedToGit" {
		t.Fatalf("status = %v, want Active/SavedToGit", statusValue)
	}
}

func testSubscriptionsStatusObserverDropsStaleModelRefStatuses(t subscriptionTestReporter) {
	ctx := context.Background()
	for _, lister := range []modelcatalog.WorkloadClustersLister{
		subscriptionStaticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{
			subscriptionHubWithObservations("hub-id", nil),
		}},
		subscriptionFailingWorkloadClustersLister{err: context.DeadlineExceeded},
	} {
		observer, err := NewSubscriptionsStatusObserver(lister, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
		if err != nil {
			t.Fatalf("create status observer: %v", err)
		}
		subscription := testPrivateSubscription()
		subscription.SetStatus(privatev1.SubscriptionStatus_builder{
			Phase: PhaseActive,
			ModelRefStatuses: []*privatev1.ResourceRefStatus{privatev1.ResourceRefStatus_builder{
				Name: "granite-3b", Ready: true,
			}.Build()},
		}.Build())
		statusValue, err := observer.Observe(ctx, "hub-id", subscription)
		if err != nil && !errors.Is(err, ErrStatusUnavailable) {
			t.Fatalf("observe Subscription status: %v", err)
		}
		if len(statusValue.GetModelRefStatuses()) != 0 {
			t.Fatalf("ModelRefStatuses = %v, want none when hub status cannot be read", statusValue.GetModelRefStatuses())
		}
	}
}

func testSubscriptionsGitProjectorReconcilesAndDeletesProjection(t subscriptionTestReporter) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(map[string][]byte{"catalog/models/granite-3b/deployment/deployment.yaml": []byte("kind: Deployment\n")})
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
	if statusValue.GetPhase() != PhaseActive || len(statusValue.GetConditions()) != 2 || statusValue.GetConditions()[0].GetReason() != "SavedToGit" {
		t.Fatalf("status = %v, want Active/SavedToGit", statusValue)
	}
	if mirrored := statusValue.GetConditions()[1]; mirrored.GetType() != ConditionMirrored || mirrored.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_FALSE || mirrored.GetReason() != "ObservationsUnavailable" {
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
	data, err := head.Read(GitPath(subscription.GetId()))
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
	if _, err := head.Read(GitPath(subscription.GetId())); !errors.Is(err, gitops.ErrNotFound) {
		t.Fatalf("Subscription read error = %v, want %v", err, gitops.ErrNotFound)
	}
}

func testSubscriptionsGitProjectorDeletesProjectionMissingFromCachedHead(t subscriptionTestReporter) {
	ctx := context.Background()
	writer := gitops.NewMemoryWriter(nil)
	stale, err := writer.Head(ctx)
	if err != nil {
		t.Fatalf("read cached head: %v", err)
	}
	subscription := testPrivateSubscription()
	if _, err := writer.Commit(ctx, stale.Revision(), gitops.Change{
		Put:     map[string][]byte{GitPath(subscription.GetId()): []byte("kind: MaaSSubscription\n")},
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
	if _, err := head.Read(GitPath(subscription.GetId())); !errors.Is(err, gitops.ErrNotFound) {
		t.Fatalf("subscription read error = %v, want ErrNotFound", err)
	}
	if err := projector.Reconcile(ctx, subscription); err != nil {
		t.Fatalf("repeat deletion after confirmed absence: %v", err)
	}
}

func testSubscriptionsStatusObserverCollectsCatalogApplications(t subscriptionTestReporter) {
	apps := []*privatev1.CatalogApplicationObservation{
		privatev1.CatalogApplicationObservation_builder{
			Name: modelcatalog.DefaultCatalogSubscriptionsAppSet + "-cluster-a", ApplicationSet: modelcatalog.DefaultCatalogSubscriptionsAppSet, Cluster: "cluster-a",
			Resources: []*privatev1.CatalogResourceObservation{
				privatev1.CatalogResourceObservation_builder{
					Kind: testMaaSSubscriptionKind, Name: "tenant-a-access",
					SyncStatus:   privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED,
					HealthStatus: privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY,
				}.Build(),
				privatev1.CatalogResourceObservation_builder{
					Kind: testMaaSAuthPolicyKind, Name: "tenant-a-access-policy",
					SyncStatus:   privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED,
					HealthStatus: privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY,
				}.Build(),
			},
		}.Build(),
		privatev1.CatalogApplicationObservation_builder{
			Name: modelcatalog.DefaultCatalogIngressAppSet + "-cluster-a", ApplicationSet: modelcatalog.DefaultCatalogIngressAppSet, Cluster: "cluster-a",
			Resources: []*privatev1.CatalogResourceObservation{
				privatev1.CatalogResourceObservation_builder{
					Kind: testMaaSModelRefKind, Name: "granite-3b",
					SyncStatus:   privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED,
					HealthStatus: privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY,
				}.Build(),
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
	workloadClusters := &subscriptionWorkloadClustersListTestServer{hub: hub}
	observer, err := NewSubscriptionsStatusObserver(workloadClusters, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	if err != nil {
		t.Fatalf("create status observer: %v", err)
	}
	statusValue, err := observer.Observe(context.Background(), "maas-hub-registration", testPrivateSubscription())
	if err != nil {
		t.Fatalf("observe subscription status: %v", err)
	}
	if statusValue.GetPhase() != PhaseActive {
		t.Fatalf("Subscription state = %q, want Active", statusValue.GetPhase())
	}
	if len(statusValue.GetAuthPolicies()) != 1 || statusValue.GetAuthPolicies()[0].GetPhase() != PhaseActive {
		t.Fatalf("AuthPolicy status = %v, want one Active policy", statusValue.GetAuthPolicies())
	}
	if len(statusValue.GetModelRegistrations()) != 1 || statusValue.GetModelRegistrations()[0].GetPhase() != RegistrationReady {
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

type notFreshSnapshot struct{ gitops.Snapshot }

func (notFreshSnapshot) Fresh() bool { return false }

func healthyCatalogResource(kind, name string) *privatev1.CatalogResourceObservation {
	return privatev1.CatalogResourceObservation_builder{
		Kind: kind, Name: name,
		SyncStatus:   privatev1.CatalogSyncStatus_CATALOG_SYNC_STATUS_SYNCED,
		HealthStatus: privatev1.CatalogHealthStatus_CATALOG_HEALTH_STATUS_HEALTHY,
	}.Build()
}

func catalogApplication(appSet, revision string, resources ...*privatev1.CatalogResourceObservation) *privatev1.CatalogApplicationObservation {
	return privatev1.CatalogApplicationObservation_builder{
		Name: appSet + "-cluster-a", ApplicationSet: appSet, Cluster: "cluster-a",
		DesiredRevision: revision, Resources: resources,
	}.Build()
}

func observerForApplications(apps ...*privatev1.CatalogApplicationObservation) *SubscriptionsStatusObserver {
	hub := subscriptionHubWithObservations("hub-id", privatev1.CatalogApplicationsObservation_builder{
		ObservedAt: timestamppb.Now(), Applications: apps,
	}.Build())
	observer, err := NewSubscriptionsStatusObserver(subscriptionStaticWorkloadClustersLister{
		items: []*privatev1.WorkloadCluster{hub},
	}, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace)
	Expect(err).NotTo(HaveOccurred())
	return observer
}

var _ = Describe("Subscription status observation", func() {
	var healthyApps []*privatev1.CatalogApplicationObservation

	BeforeEach(func() {
		healthyApps = []*privatev1.CatalogApplicationObservation{
			catalogApplication(modelcatalog.DefaultCatalogSubscriptionsAppSet, "rev-2",
				healthyCatalogResource(testMaaSSubscriptionKind, "tenant-a-access"),
				healthyCatalogResource(testMaaSAuthPolicyKind, "tenant-a-access-policy"),
			),
			catalogApplication(modelcatalog.DefaultCatalogIngressAppSet, "rev-2",
				healthyCatalogResource(testMaaSModelRefKind, "granite-3b"),
			),
		}
	})

	It("reads model reference readiness from the MaaSModelRef reports", func() {
		statusValue, err := observerForApplications(healthyApps...).Observe(context.Background(), "hub-id", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(statusValue.GetPhase()).To(Equal(PhaseActive))
		Expect(statusValue.GetModelRefStatuses()).To(HaveLen(1))
		Expect(statusValue.GetModelRefStatuses()[0].GetName()).To(Equal("granite-3b"))
		Expect(statusValue.GetModelRefStatuses()[0].GetReady()).To(BeTrue())
	})

	It("drops outage conditions after a successful observation", func() {
		subscription := testPrivateSubscription()
		subscription.SetStatus(privatev1.SubscriptionStatus_builder{
			Phase: PhasePending,
			Conditions: []*privatev1.SubscriptionCondition{
				privatev1.SubscriptionCondition_builder{
					Type: ConditionReady, Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE, Reason: proto.String("HubUnavailable"),
				}.Build(),
				privatev1.SubscriptionCondition_builder{
					Type: ConditionMirrored, Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE, Reason: proto.String("ObservationsUnavailable"),
				}.Build(),
				privatev1.SubscriptionCondition_builder{Type: ConditionSpecPriorityDuplicate}.Build(),
			},
		}.Build())
		statusValue, err := observerForApplications(healthyApps...).Observe(context.Background(), "hub-id", subscription)
		Expect(err).NotTo(HaveOccurred())
		Expect(statusValue.GetPhase()).To(Equal(PhaseActive))
		Expect(statusValue.GetConditions()).To(HaveLen(1))
		Expect(statusValue.GetConditions()[0].GetType()).To(Equal(ConditionSpecPriorityDuplicate))
	})

	It("does not keep earlier readiness when no cluster reports the Subscription", func() {
		subscription := testPrivateSubscription()
		subscription.SetStatus(privatev1.SubscriptionStatus_builder{
			Phase: PhaseActive,
			ModelRefStatuses: []*privatev1.ResourceRefStatus{privatev1.ResourceRefStatus_builder{
				Name: "granite-3b", Ready: true,
			}.Build()},
		}.Build())
		statusValue, err := observerForApplications().Observe(context.Background(), "hub-id", subscription)
		Expect(err).NotTo(HaveOccurred())
		Expect(statusValue.GetPhase()).To(Equal(PhasePending))
		Expect(statusValue.GetModelRefStatuses()).To(BeEmpty())
	})

	It("does not accept readiness reported for an older catalog revision", func() {
		statusValue, err := observerForApplications(healthyApps...).ObserveAtRevision(
			context.Background(), "hub-id", "rev-3", testPrivateSubscription(),
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(statusValue.GetPhase()).To(Equal(PhasePending))

		statusValue, err = observerForApplications(healthyApps...).ObserveAtRevision(
			context.Background(), "hub-id", "rev-2", testPrivateSubscription(),
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(statusValue.GetPhase()).To(Equal(PhaseActive))
	})

	It("qualifies policy groups with the projected organization ID", func() {
		observer := observerForApplications(healthyApps...)
		observer.SetOrganizationIDForTenant(func(_ context.Context, tenantID string) (string, error) {
			Expect(tenantID).To(Equal("tenant-a"))
			return "org-b", nil
		})
		statusValue, err := observer.Observe(context.Background(), "hub-id", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(statusValue.GetAuthPolicies()).To(HaveLen(1))
		Expect(statusValue.GetAuthPolicies()[0].GetSubjectGroups()).To(ConsistOf("org-b/developers"))
	})

	It("reports owner groups that cannot be qualified instead of dropping them", func() {
		subscription := testPrivateSubscription()
		subscription.GetSpec().GetOwner().SetGroups([]string{"other-tenant/developers"})
		_, err := observerForApplications(healthyApps...).Observe(context.Background(), "hub-id", subscription)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})
})

var _ = Describe("Subscription Git projection freshness", func() {
	It("restores a manifest that a cached head still shows", func() {
		ctx := context.Background()
		writer := gitops.NewMemoryWriter(map[string][]byte{"catalog/models/granite-3b/deployment/deployment.yaml": []byte("kind: Deployment\n")})
		resolver := func(_ context.Context, tenantID string) (string, error) { return tenantID, nil }
		projector, err := NewSubscriptionsGitProjector(writer, slog.New(slog.DiscardHandler), defaultSubscriptionNamespace, resolver)
		Expect(err).NotTo(HaveOccurred())
		subscription := testPrivateSubscription()
		_, err = projector.ReconcileRevision(ctx, subscription)
		Expect(err).NotTo(HaveOccurred())
		cached, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())

		// Another writer removes the manifest after the cached snapshot.
		_, err = writer.Commit(ctx, cached.Revision(), gitops.Change{
			Delete: []string{GitPath(subscription.GetId())}, Message: "remove subscription out of band",
		})
		Expect(err).NotTo(HaveOccurred())

		projector, err = NewSubscriptionsGitProjector(&staleHeadWriter{Writer: writer, stale: notFreshSnapshot{cached}},
			slog.New(slog.DiscardHandler), defaultSubscriptionNamespace, resolver)
		Expect(err).NotTo(HaveOccurred())
		revision, err := projector.ReconcileRevision(ctx, subscription)
		Expect(err).NotTo(HaveOccurred())
		head, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(revision).To(Equal(head.Revision()))
		_, err = head.Read(GitPath(subscription.GetId()))
		Expect(err).NotTo(HaveOccurred())
	})
})
