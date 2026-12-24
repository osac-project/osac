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

package models

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type subscriptionStaticWorkloadClustersLister struct {
	items []*privatev1.WorkloadCluster
	calls int
}

func (l *subscriptionStaticWorkloadClustersLister) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	l.calls++
	return privatev1.WorkloadClustersListResponse_builder{Total: int32(len(l.items)), Items: l.items}.Build(), nil
}

type subscriptionFailingWorkloadClustersLister struct{ err error }

func (l subscriptionFailingWorkloadClustersLister) List(context.Context, *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	return nil, l.err
}

type notFreshSnapshot struct{ gitops.Snapshot }

func (notFreshSnapshot) Fresh() bool { return false }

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

func newTestSubscriptionsStatusObserver(lister WorkloadClustersLister) *SubscriptionsStatusObserver {
	observer, err := NewSubscriptionsStatusObserver().
		SetLogger(logger).
		Build()
	Expect(err).NotTo(HaveOccurred())
	observer.workloadClusters = lister
	return observer
}

func observerForApplications(apps ...*privatev1.CatalogApplicationObservation) *SubscriptionsStatusObserver {
	hub := subscriptionHubWithObservations("hub-id", privatev1.CatalogApplicationsObservation_builder{
		ObservedAt: timestamppb.Now(), Applications: apps,
	}.Build())
	return newTestSubscriptionsStatusObserver(&subscriptionStaticWorkloadClustersLister{
		items: []*privatev1.WorkloadCluster{hub},
	})
}

func newTestSubscriptionsGitProjector(writer gitops.Writer) *SubscriptionsGitProjector {
	projector, err := NewSubscriptionsGitProjector().
		SetLogger(logger).
		SetWriter(writer).
		SetOrganizationIDForTenant(func(_ context.Context, tenantID string) (string, error) { return tenantID, nil }).
		Build()
	Expect(err).NotTo(HaveOccurred())
	return projector
}

var _ = Describe("Subscription status observer builder", func() {
	It("requires a logger", func() {
		_, err := NewSubscriptionsStatusObserver().Build()
		Expect(err).To(MatchError("logger is mandatory"))
	})
})

var _ = Describe("Subscription status when MaaS Hub status is unavailable", func() {
	It("reports SavedToGit without readiness when catalog observations are missing", func(ctx SpecContext) {
		observer := newTestSubscriptionsStatusObserver(&subscriptionStaticWorkloadClustersLister{
			items: []*privatev1.WorkloadCluster{subscriptionHubWithObservations("hub-id", nil)},
		})
		value, err := observer.Observe(ctx, "hub-id", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(BeEmpty())
		Expect(value.GetModelRefStatuses()).To(BeEmpty())
		Expect(value.GetAuthPolicies()).To(BeEmpty())
		Expect(value.GetModelRegistrations()).To(BeEmpty())
		Expect(value.GetConditions()).To(HaveLen(2))
		ready, mirrored := value.GetConditions()[0], value.GetConditions()[1]
		Expect(ready.GetType()).To(Equal(SubscriptionConditionReady))
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED))
		Expect(ready.GetReason()).To(Equal(ReasonSavedToGit))
		Expect(mirrored.GetType()).To(Equal(SubscriptionConditionMirrored))
		Expect(mirrored.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(mirrored.GetReason()).To(Equal(SubscriptionReasonObservationsUnavailable))
	})

	It("reports SavedToGit without readiness when no hub is registered", func(ctx SpecContext) {
		observer := newTestSubscriptionsStatusObserver(&subscriptionStaticWorkloadClustersLister{})
		value, err := observer.Observe(ctx, "", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(BeEmpty())
		Expect(value.GetModelRefStatuses()).To(BeEmpty())
		Expect(value.GetAuthPolicies()).To(BeEmpty())
		Expect(value.GetModelRegistrations()).To(BeEmpty())
		Expect(value.GetConditions()).To(HaveLen(2))
		ready, mirrored := value.GetConditions()[0], value.GetConditions()[1]
		Expect(ready.GetType()).To(Equal(SubscriptionConditionReady))
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED))
		Expect(ready.GetReason()).To(Equal(ReasonSavedToGit))
		Expect(mirrored.GetType()).To(Equal(SubscriptionConditionMirrored))
		Expect(mirrored.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(mirrored.GetReason()).To(Equal(SubscriptionReasonObservationsUnavailable))
	})

	It("reports SavedToGit without readiness when there is no WorkloadClusters client", func(ctx SpecContext) {
		observer := newTestSubscriptionsStatusObserver(nil)
		value, err := observer.Observe(ctx, "", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(BeEmpty())
		Expect(value.GetModelRefStatuses()).To(BeEmpty())
		Expect(value.GetAuthPolicies()).To(BeEmpty())
		Expect(value.GetModelRegistrations()).To(BeEmpty())
		Expect(value.GetConditions()).To(HaveLen(2))
		ready, mirrored := value.GetConditions()[0], value.GetConditions()[1]
		Expect(ready.GetType()).To(Equal(SubscriptionConditionReady))
		Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED))
		Expect(ready.GetReason()).To(Equal(ReasonSavedToGit))
		Expect(mirrored.GetType()).To(Equal(SubscriptionConditionMirrored))
		Expect(mirrored.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
		Expect(mirrored.GetReason()).To(Equal(SubscriptionReasonObservationsUnavailable))
	})

	DescribeTable(
		"reports HubUnavailable and an error for read failures",
		func(ctx SpecContext, maasHubID string) {
			observer := newTestSubscriptionsStatusObserver(subscriptionFailingWorkloadClustersLister{err: context.DeadlineExceeded})
			value, err := observer.Observe(ctx, maasHubID, testPrivateSubscription())
			Expect(err).To(MatchError(ErrSubscriptionStatusUnavailable))
			Expect(value.GetPhase()).To(BeEmpty())
			Expect(value.GetModelRefStatuses()).To(BeEmpty())
			Expect(value.GetAuthPolicies()).To(BeEmpty())
			Expect(value.GetModelRegistrations()).To(BeEmpty())
			Expect(value.GetConditions()).To(HaveLen(2))
			ready, mirrored := value.GetConditions()[0], value.GetConditions()[1]
			Expect(ready.GetType()).To(Equal(SubscriptionConditionReady))
			Expect(ready.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED))
			Expect(ready.GetReason()).To(Equal(SubscriptionReasonHubUnavailable))
			Expect(mirrored.GetType()).To(Equal(SubscriptionConditionMirrored))
			Expect(mirrored.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_FALSE))
			Expect(mirrored.GetReason()).To(Equal(SubscriptionReasonObservationsUnavailable))
		},
		Entry("when the hub is known", "hub-id"),
		Entry("when the hub cannot be resolved", ""),
	)

	It("keeps a generic user-facing message and no MaaS Hub details", func(ctx SpecContext) {
		observer := newTestSubscriptionsStatusObserver(subscriptionFailingWorkloadClustersLister{err: context.DeadlineExceeded})
		value, _ := observer.Observe(ctx, "hub-id", testPrivateSubscription())
		for _, condition := range value.GetConditions() {
			Expect(condition.GetMessage()).To(Equal(subscriptionStatusUnavailableMessage))
		}
	})

	It("drops earlier readiness and keeps other conditions", func(ctx SpecContext) {
		subscription := testPrivateSubscription()
		subscription.SetStatus(privatev1.SubscriptionStatus_builder{
			Phase: SubscriptionPhaseActive,
			Conditions: []*privatev1.SubscriptionCondition{
				privatev1.SubscriptionCondition_builder{
					Type: SubscriptionConditionReady, Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
				}.Build(),
				privatev1.SubscriptionCondition_builder{Type: SubscriptionConditionSpecPriorityDuplicate}.Build(),
			},
			ModelRefStatuses: []*privatev1.ResourceRefStatus{privatev1.ResourceRefStatus_builder{
				Name: "granite-3b", Ready: true,
			}.Build()},
		}.Build())
		observer := newTestSubscriptionsStatusObserver(subscriptionFailingWorkloadClustersLister{err: context.DeadlineExceeded})
		value, err := observer.Observe(ctx, "hub-id", subscription)
		Expect(err).To(MatchError(ErrSubscriptionStatusUnavailable))
		Expect(value.GetPhase()).To(BeEmpty())
		Expect(value.GetModelRefStatuses()).To(BeEmpty())
		Expect(value.GetConditions()).To(HaveLen(3))
		Expect(value.GetConditions()[2].GetType()).To(Equal(SubscriptionConditionSpecPriorityDuplicate))
	})
})

var _ = Describe("Subscription status observation", func() {
	var healthyApps []*privatev1.CatalogApplicationObservation

	BeforeEach(func() {
		healthyApps = []*privatev1.CatalogApplicationObservation{
			catalogApplication(DefaultCatalogSubscriptionsAppSet, "rev-2",
				healthyCatalogResource(maasSubscriptionKind, "tenant-a-access"),
				healthyCatalogResource(maasAuthPolicyKind, "tenant-a-access-policy"),
			),
			catalogApplication(DefaultCatalogIngressAppSet, "rev-2",
				healthyCatalogResource(maasModelRefKind, "granite-3b"),
			),
		}
	})

	It("collects the Subscription, AuthPolicy and ModelRegistration status with one hub lookup", func(ctx SpecContext) {
		hub := subscriptionHubWithObservations("hub-id", privatev1.CatalogApplicationsObservation_builder{
			ObservedAt: timestamppb.Now(), Applications: healthyApps,
		}.Build())
		lister := &subscriptionStaticWorkloadClustersLister{items: []*privatev1.WorkloadCluster{hub}}
		value, err := newTestSubscriptionsStatusObserver(lister).Observe(ctx, "hub-id", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(Equal(SubscriptionPhaseActive))
		Expect(value.GetAuthPolicies()).To(HaveLen(1))
		Expect(value.GetAuthPolicies()[0].GetId()).To(Equal("tenant-a-access-policy"))
		Expect(value.GetAuthPolicies()[0].GetPhase()).To(Equal(SubscriptionPhaseActive))
		Expect(value.GetModelRegistrations()).To(HaveLen(1))
		registration := value.GetModelRegistrations()[0]
		Expect(registration.GetName()).To(Equal("granite-3b"))
		Expect(registration.GetPhase()).To(Equal(ModelRegistrationReady))
		Expect(registration.GetConditions()).To(HaveLen(1))
		Expect(registration.GetConditions()[0].GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
		Expect(registration.GetConditions()[0].GetReason()).To(Equal(SubscriptionReasonReady))
		Expect(lister.calls).To(Equal(1))
	})

	It("reads model reference readiness from the MaaSModelRef reports", func(ctx SpecContext) {
		value, err := observerForApplications(healthyApps...).Observe(ctx, "hub-id", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(Equal(SubscriptionPhaseActive))
		Expect(value.GetModelRefStatuses()).To(HaveLen(1))
		Expect(value.GetModelRefStatuses()[0].GetName()).To(Equal("granite-3b"))
		Expect(value.GetModelRefStatuses()[0].GetReady()).To(BeTrue())
	})

	It("drops outage conditions after a successful observation", func(ctx SpecContext) {
		subscription := testPrivateSubscription()
		subscription.SetStatus(privatev1.SubscriptionStatus_builder{
			Conditions: []*privatev1.SubscriptionCondition{
				privatev1.SubscriptionCondition_builder{
					Type: SubscriptionConditionReady, Reason: proto.String(SubscriptionReasonHubUnavailable),
				}.Build(),
				privatev1.SubscriptionCondition_builder{
					Type: SubscriptionConditionMirrored, Status: privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
					Reason: proto.String(SubscriptionReasonObservationsUnavailable),
				}.Build(),
				privatev1.SubscriptionCondition_builder{Type: SubscriptionConditionSpecPriorityDuplicate}.Build(),
			},
		}.Build())
		value, err := observerForApplications(healthyApps...).Observe(ctx, "hub-id", subscription)
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(Equal(SubscriptionPhaseActive))
		Expect(value.GetConditions()).To(HaveLen(1))
		Expect(value.GetConditions()[0].GetType()).To(Equal(SubscriptionConditionSpecPriorityDuplicate))
	})

	It("does not keep earlier readiness when no cluster reports the Subscription", func(ctx SpecContext) {
		subscription := testPrivateSubscription()
		subscription.SetStatus(privatev1.SubscriptionStatus_builder{
			Phase: SubscriptionPhaseActive,
			ModelRefStatuses: []*privatev1.ResourceRefStatus{privatev1.ResourceRefStatus_builder{
				Name: "granite-3b", Ready: true,
			}.Build()},
		}.Build())
		value, err := observerForApplications().Observe(ctx, "hub-id", subscription)
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(Equal(SubscriptionPhasePending))
		Expect(value.GetModelRefStatuses()).To(BeEmpty())
		// Nothing was reported, so desired policies and registrations are not
		// stored as observed.
		Expect(value.GetAuthPolicies()).To(BeEmpty())
		Expect(value.GetModelRegistrations()).To(BeEmpty())
	})

	It("does not accept readiness reported for an older catalog revision", func(ctx SpecContext) {
		value, err := observerForApplications(healthyApps...).ObserveAtRevision(ctx, "hub-id", "rev-3", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(Equal(SubscriptionPhasePending))

		value, err = observerForApplications(healthyApps...).ObserveAtRevision(ctx, "hub-id", "rev-2", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetPhase()).To(Equal(SubscriptionPhaseActive))
	})

	It("qualifies policy groups with the projected organization ID", func(ctx SpecContext) {
		observer := observerForApplications(healthyApps...)
		observer.organizationIDForTenant = func(_ context.Context, tenantID string) (string, error) {
			Expect(tenantID).To(Equal("tenant-a"))
			return "org-b", nil
		}
		value, err := observer.Observe(ctx, "hub-id", testPrivateSubscription())
		Expect(err).NotTo(HaveOccurred())
		Expect(value.GetAuthPolicies()).To(HaveLen(1))
		Expect(value.GetAuthPolicies()[0].GetSubjectGroups()).To(ConsistOf("org-b/developers"))
	})

	It("reports owner groups that cannot be qualified instead of dropping them", func(ctx SpecContext) {
		subscription := testPrivateSubscription()
		subscription.GetSpec().GetOwner().SetGroups([]string{"other-tenant/developers"})
		_, err := observerForApplications(healthyApps...).Observe(ctx, "hub-id", subscription)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})
})

var _ = Describe("Subscription Git projector", func() {
	var writer gitops.Writer

	BeforeEach(func() {
		writer = gitops.NewMemoryWriter(map[string][]byte{
			"catalog/models/granite-3b/deployment/deployment.yaml": []byte("kind: Deployment\n"),
		})
	})

	It("requires a logger, a writer and a tenant organization resolver", func() {
		resolver := func(context.Context, string) (string, error) { return "", nil }
		_, err := NewSubscriptionsGitProjector().SetWriter(writer).SetOrganizationIDForTenant(resolver).Build()
		Expect(err).To(MatchError("logger is mandatory"))
		_, err = NewSubscriptionsGitProjector().SetLogger(logger).SetOrganizationIDForTenant(resolver).Build()
		Expect(err).To(MatchError("git writer is mandatory"))
		_, err = NewSubscriptionsGitProjector().SetLogger(logger).SetWriter(writer).Build()
		Expect(err).To(MatchError("tenant organization ID resolver is mandatory"))
	})

	It("projects the Subscription and its AuthPolicy with qualified groups", func(ctx SpecContext) {
		subscription := testPrivateSubscription()
		Expect(newTestSubscriptionsGitProjector(writer).Reconcile(ctx, subscription)).To(Succeed())
		head, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		data, err := head.Read(subscriptionGitPath(subscription.GetId()))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("kind: MaaSSubscription"))
		Expect(string(data)).To(ContainSubstring("kind: MaaSAuthPolicy"))
		Expect(string(data)).To(ContainSubstring("tenant-a/developers"))
		Expect(string(data)).NotTo(ContainSubstring(RetainAPIKeysOnDeleteAnnotation))
	})

	It("does not commit an unchanged Subscription", func(ctx SpecContext) {
		projector := newTestSubscriptionsGitProjector(writer)
		subscription := testPrivateSubscription()
		Expect(projector.Reconcile(ctx, subscription)).To(Succeed())
		first, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(projector.Reconcile(ctx, subscription)).To(Succeed())
		second, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(second.Revision()).To(Equal(first.Revision()))
	})

	It("does not commit when a status write only increments the version", func(ctx SpecContext) {
		projector := newTestSubscriptionsGitProjector(writer)
		subscription := testPrivateSubscription()
		first, err := projector.ReconcileRevision(ctx, subscription)
		Expect(err).NotTo(HaveOccurred())
		// Saving observed status increments metadata.version without changing
		// desired state.
		subscription.GetMetadata().SetVersion(subscription.GetMetadata().GetVersion() + 1)
		second, err := projector.ReconcileRevision(ctx, subscription)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).To(Equal(first))
	})

	It("does not project key retention from a stored annotation", func(ctx SpecContext) {
		subscription := testPrivateSubscription()
		subscription.GetMetadata().SetAnnotations(map[string]string{
			RetainAPIKeysOnDeleteAnnotation: "true",
			"example.com/kept":              "yes",
		})
		Expect(newTestSubscriptionsGitProjector(writer).Reconcile(ctx, subscription)).To(Succeed())
		head, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		data, err := head.Read(subscriptionGitPath(subscription.GetId()))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring(RetainAPIKeysOnDeleteAnnotation))
		Expect(string(data)).To(ContainSubstring("example.com/kept"))
	})

	It("deletes the projection of a deleted Subscription", func(ctx SpecContext) {
		projector := newTestSubscriptionsGitProjector(writer)
		subscription := testPrivateSubscription()
		Expect(projector.Reconcile(ctx, subscription)).To(Succeed())
		subscription.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
		Expect(projector.Reconcile(ctx, subscription)).To(Succeed())
		head, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = head.Read(subscriptionGitPath(subscription.GetId()))
		Expect(err).To(MatchError(gitops.ErrNotFound))
	})

	It("deletes a projection missing from the cached Git head", func(ctx SpecContext) {
		memory := gitops.NewMemoryWriter(nil)
		stale, err := memory.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		subscription := testPrivateSubscription()
		_, err = memory.Commit(ctx, stale.Revision(), gitops.Change{
			Put:     map[string][]byte{subscriptionGitPath(subscription.GetId()): []byte("kind: MaaSSubscription\n")},
			Message: "seed subscription projection",
		})
		Expect(err).NotTo(HaveOccurred())
		projector := newTestSubscriptionsGitProjector(&staleHeadWriter{Writer: memory, stale: stale})
		subscription.GetMetadata().SetDeletionTimestamp(timestamppb.New(time.Now()))
		Expect(projector.Reconcile(ctx, subscription)).To(Succeed())
		head, err := memory.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = head.Read(subscriptionGitPath(subscription.GetId()))
		Expect(err).To(MatchError(gitops.ErrNotFound))
		Expect(projector.Reconcile(ctx, subscription)).To(Succeed())
	})

	It("rejects a Subscription that references a model missing from the catalog", func(ctx SpecContext) {
		subscription := testPrivateSubscription()
		subscription.GetSpec().GetModelRefs()[0].SetName("missing-model")
		err := newTestSubscriptionsGitProjector(writer).Reconcile(ctx, subscription)
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(err).To(MatchError(ContainSubstring(`Model "missing-model" does not exist`)))
	})

	It("restores a manifest that a cached head still shows", func(ctx SpecContext) {
		projector := newTestSubscriptionsGitProjector(writer)
		subscription := testPrivateSubscription()
		_, err := projector.ReconcileRevision(ctx, subscription)
		Expect(err).NotTo(HaveOccurred())
		cached, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())

		// Another writer removes the manifest after the cached snapshot.
		_, err = writer.Commit(ctx, cached.Revision(), gitops.Change{
			Delete: []string{subscriptionGitPath(subscription.GetId())}, Message: "remove subscription out of band",
		})
		Expect(err).NotTo(HaveOccurred())

		projector = newTestSubscriptionsGitProjector(&staleHeadWriter{Writer: writer, stale: notFreshSnapshot{cached}})
		revision, err := projector.ReconcileRevision(ctx, subscription)
		Expect(err).NotTo(HaveOccurred())
		head, err := writer.Head(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(revision).To(Equal(head.Revision()))
		_, err = head.Read(subscriptionGitPath(subscription.GetId()))
		Expect(err).NotTo(HaveOccurred())
	})
})
