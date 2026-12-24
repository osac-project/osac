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
	"fmt"
	"github.com/osac-project/osac/fulfillment-service/internal/subscriptions"
	"strings"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = ginkgo.Describe("Private subscriptions server", func() {
	var (
		privateSubscriptions *PrivateSubscriptionsServer
		privateTenants       *PrivateTenantsServer
		privateModels        *PrivateModelsServer
		publicSubscriptions  *SubscriptionsServer
	)

	ginkgo.BeforeEach(func() {
		ginkgo.GinkgoT().Setenv("AI_GRID_GIT_URL", "https://example.test/catalog.git")
		sharedTenancy := auth.NewMockTenancyLogic(ctrl)
		sharedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).Return(auth.AllTenants, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(auth.SharedTenant, nil).AnyTimes()
		sharedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()

		var err error
		privateTenants, err = NewPrivateTenantsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		privateModels, err = NewPrivateModelsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(sharedTenancy).
			SetWorkloadClustersServer(&eligibleModelsWorkloadClustersServer{}).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		privateSubscriptions, err = NewPrivateSubscriptionsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(sharedTenancy).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		privateModels.SetSubscriptionsServer(privateSubscriptions)

		publicSubscriptions, err = NewSubscriptionsServer().
			SetLogger(logger).
			SetDelegate(privateSubscriptions).
			SetTenantsServer(privateTenants).
			SetModelsServer(privateModels).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
	})

	ginkgo.It("enforces the managed policy name limit on private subscription IDs", func() {
		validID := strings.Repeat("a", 56)
		tooLongID := strings.Repeat("a", 57)

		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription(validID),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetId()).To(gomega.Equal(validID))

		_, err = privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription(tooLongID),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		_, err = privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: validID}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		_, err = privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: tooLongID}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		_, err = privateSubscriptions.Delete(ctx, privatev1.SubscriptionsDeleteRequest_builder{Id: tooLongID}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))
		_, err = privateSubscriptions.Delete(ctx, privatev1.SubscriptionsDeleteRequest_builder{Id: validID}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
	})

	ginkgo.It("lists subscriptions after an ID cursor", func() {
		for _, id := range []string{"tenant-a-001", "tenant-a-002"} {
			_, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
				Object: privateTestSubscription(id),
			}.Build())
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
		}
		response, err := privateSubscriptions.List(ctx, privatev1.SubscriptionsListRequest_builder{
			Filter: proto.String(`this.id > "tenant-a-001"`),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(response.GetTotal()).To(gomega.Equal(int32(1)))
		gomega.Expect(response.GetItems()).To(gomega.HaveLen(1))
		gomega.Expect(response.GetItems()[0].GetId()).To(gomega.Equal("tenant-a-002"))
	})

	ginkgo.It("rejects new subscriptions without Git projection while preserving deletion cleanup", func() {
		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		ginkgo.GinkgoT().Setenv("AI_GRID_GIT_URL", "")
		_, err = privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-b-access"),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))

		_, err = privateSubscriptions.Delete(ctx, privatev1.SubscriptionsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		stored, err := privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(SubscriptionGitFinalizer))
	})

	ginkgo.It("persists Subscription intent, signals it, and retains it until Git cleanup", func() {
		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetMetadata().GetTenant()).To(gomega.Equal(auth.SharedTenant))
		gomega.Expect(created.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(SubscriptionGitFinalizer))
		gomega.Expect(created.GetObject().GetStatus().GetPhase()).To(gomega.Equal(subscriptions.PhasePending))

		_, err = privateSubscriptions.Signal(ctx, privatev1.SubscriptionsSignalRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		_, err = privateSubscriptions.Delete(ctx, privatev1.SubscriptionsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		stored, err := privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(SubscriptionGitFinalizer))
	})

	ginkgo.It("rejects a delete whose resource version is stale", func() {
		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-versioned"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		version := created.GetObject().GetMetadata().GetVersion()

		_, err = privateSubscriptions.Delete(ctx, privatev1.SubscriptionsDeleteRequest_builder{
			Id: created.GetObject().GetId(), ResourceVersion: version + 1,
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.Aborted))
		stored, err := privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeFalse())

		_, err = privateSubscriptions.Delete(ctx, privatev1.SubscriptionsDeleteRequest_builder{
			Id: created.GetObject().GetId(), ResourceVersion: version,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		stored, err = privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
	})

	ginkgo.It("assigns the ID from metadata.name when it is omitted", func() {
		object := privateTestSubscription("tenant-a-named")
		object.SetId("")
		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{Object: object}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetId()).To(gomega.Equal("tenant-a-named"))
	})

	ginkgo.It("rejects a priority outside the supported range", func() {
		object := privateTestSubscription("tenant-a-priority")
		object.GetSpec().SetPriority(1000001)
		_, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{Object: object}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))
	})

	ginkgo.It("persists observed catalog status through Update and rejects stale reports", func() {
		err := createSubscriptionTestModel(ctx, privateModels)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-observed"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		observed := privatev1.SubscriptionStatus_builder{
			Phase: subscriptions.PhaseActive,
			Conditions: []*privatev1.SubscriptionCondition{privatev1.SubscriptionCondition_builder{
				Type: subscriptions.ConditionReady, Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
			}.Build()},
			AuthPolicies: []*privatev1.AuthPolicy{privatev1.AuthPolicy_builder{
				Id: "tenant-a-observed-policy", Phase: subscriptions.PhaseActive,
			}.Build()},
			ModelRegistrations: []*privatev1.ModelRegistration{privatev1.ModelRegistration_builder{
				Name: "granite-3b", Namespace: "models-as-a-service", Phase: subscriptions.RegistrationReady,
			}.Build()},
		}.Build()
		version := created.GetObject().GetMetadata().GetVersion()
		err = writeObservedSubscriptionStatus(privateSubscriptions, created.GetObject().GetId(), version, observed)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		stored, err := privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(proto.Equal(stored.GetObject().GetStatus(), observed)).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(SubscriptionGitFinalizer))
		publicRead, err := publicSubscriptions.Get(ctx, publicv1.SubscriptionsGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(publicRead.GetObject().GetStatus().GetPhase()).To(gomega.Equal(subscriptions.PhaseActive))
		gomega.Expect(publicRead.GetObject().GetStatus().GetAuthPolicies()).To(gomega.HaveLen(1))
		gomega.Expect(publicRead.GetObject().GetStatus().GetAuthPolicies()[0].GetPhase()).To(gomega.Equal(subscriptions.PhaseActive))
		gomega.Expect(publicRead.GetObject().GetStatus().GetModelRegistrations()).To(gomega.HaveLen(1))
		gomega.Expect(publicRead.GetObject().GetStatus().GetModelRegistrations()[0].GetPhase()).To(gomega.Equal(subscriptions.RegistrationReady))

		stale := proto.Clone(observed).(*privatev1.SubscriptionStatus)
		stale.SetPhase(subscriptions.PhasePending)
		err = writeObservedSubscriptionStatus(privateSubscriptions, created.GetObject().GetId(), version, stale)
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.Aborted))
		stored, err = privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(proto.Equal(stored.GetObject().GetStatus(), observed)).To(gomega.BeTrue(), "a stale report must not replace persisted status")
	})

	ginkgo.It("creates and lists Subscriptions through the public API backed by PostgreSQL", func() {
		model, err := privateModels.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id:       "granite-3b",
				Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
					Replicas:  proto.Int32(1),
					Placement: subscriptionTestModelPlacement(),
				}.Build(),
			}.Build(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(model.GetObject()).ToNot(gomega.BeNil())

		created, err := publicSubscriptions.Create(ctx, publicv1.SubscriptionsCreateRequest_builder{
			Object: publicTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetMetadata().GetTenant()).To(gomega.Equal(auth.SharedTenant))
		gomega.Expect(created.GetObject().GetStatus().GetAuthPolicies()[0].GetId()).To(gomega.Equal("tenant-a-access-policy"))

		listed, err := publicSubscriptions.List(ctx, publicv1.SubscriptionsListRequest_builder{}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(listed.GetTotal()).To(gomega.Equal(int32(1)))
		gomega.Expect(listed.GetItems()).To(gomega.HaveLen(1))
		gomega.Expect(listed.GetItems()[0].GetId()).To(gomega.Equal("tenant-a-access"))

		read, err := publicSubscriptions.Get(ctx, publicv1.SubscriptionsGetRequest_builder{Id: "tenant-a-access"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(read.GetObject().GetStatus().GetAuthPolicies()).To(gomega.HaveLen(1))
		gomega.Expect(read.GetObject().GetStatus().GetModelRegistrations()).To(gomega.HaveLen(1))
	})

	ginkgo.It("lists subscriptions in every documented order", func() {
		for id, priority := range map[string]int32{"tenant-a-001": 5, "tenant-a-002": 1, "tenant-a-003": 9} {
			object := privateTestSubscription(id)
			object.GetSpec().SetPriority(priority)
			_, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{Object: object}.Build())
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
		}
		ids := func(order string, limit int32) []string {
			response, err := privateSubscriptions.List(ctx, privatev1.SubscriptionsListRequest_builder{
				Order: proto.String(order), Limit: proto.Int32(limit),
			}.Build())
			gomega.Expect(err).ToNot(gomega.HaveOccurred())
			gomega.Expect(response.GetTotal()).To(gomega.Equal(int32(3)))
			var result []string
			for _, item := range response.GetItems() {
				result = append(result, item.GetId())
			}
			return result
		}
		gomega.Expect(ids("id", 1)).To(gomega.Equal([]string{"tenant-a-001"}))
		gomega.Expect(ids("-id", 1)).To(gomega.Equal([]string{"tenant-a-003"}))
		gomega.Expect(ids("-metadata.name", 2)).To(gomega.Equal([]string{"tenant-a-003", "tenant-a-002"}))
		gomega.Expect(ids("priority", 3)).To(gomega.Equal([]string{"tenant-a-002", "tenant-a-001", "tenant-a-003"}))
		gomega.Expect(ids("-priority", 1)).To(gomega.Equal([]string{"tenant-a-003"}))

		_, err := privateSubscriptions.List(ctx, privatev1.SubscriptionsListRequest_builder{Order: proto.String("spec.owner")}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))
	})

	ginkgo.It("rejects owner groups the projector cannot render but keeps status updates available", func() {
		_, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: func() *privatev1.Subscription {
				object := privateTestSubscription("tenant-a-bad")
				object.GetSpec().GetOwner().SetGroups([]string{"system:not-allowed"})
				return object
			}(),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		update := proto.Clone(created.GetObject()).(*privatev1.Subscription)
		update.GetSpec().GetOwner().SetGroups([]string{"other-tenant/developers"})
		_, err = privateSubscriptions.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
			Object: update, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.owner"}},
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))

		err = writeObservedSubscriptionStatus(privateSubscriptions, created.GetObject().GetId(),
			created.GetObject().GetMetadata().GetVersion(),
			privatev1.SubscriptionStatus_builder{Phase: subscriptions.PhaseActive}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
	})

	ginkgo.It("checks model references on private writes when a Models server is set", func() {
		guarded, err := NewPrivateSubscriptionsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(privateSubscriptions.generic.tenancyLogic).
			SetModelsServer(privateModels).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		_, err = guarded.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))

		gomega.Expect(createSubscriptionTestModel(ctx, privateModels)).To(gomega.Succeed())
		created, err := guarded.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		update := proto.Clone(created.GetObject()).(*privatev1.Subscription)
		update.GetSpec().GetModelRefs()[0].SetName("missing-model")
		_, err = guarded.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
			Object: update, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.model_refs"}},
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))
	})

	ginkgo.It("checks the Tenant and keeps the organization immutable on private writes", func() {
		guarded, err := NewPrivateSubscriptionsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(privateSubscriptions.generic.tenancyLogic).
			SetTenantsServer(privateTenants).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		unknown := privateTestSubscription("tenant-a-unknown")
		unknown.GetSpec().GetOrganization().SetId("no-such-tenant")
		_, err = guarded.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{Object: unknown}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))

		created, err := guarded.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		moved := proto.Clone(created.GetObject()).(*privatev1.Subscription)
		moved.GetSpec().GetOrganization().SetId("other-tenant")
		_, err = guarded.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
			Object: moved, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.organization"}},
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.InvalidArgument))
		gomega.Expect(err.Error()).To(gomega.ContainSubstring("immutable"))
	})

	ginkgo.It("records the calling user as the creator of public creates", func() {
		userAttribution := auth.NewMockAttributionLogic(ctrl)
		userAttribution.EXPECT().DetermineAssignedCreator(gomock.Any()).Return("alice", nil).AnyTimes()
		public, err := NewSubscriptionsServer().
			SetLogger(logger).
			SetAttributionLogic(userAttribution).
			SetTenancyLogic(privateSubscriptions.generic.tenancyLogic).
			SetTenantsServer(privateTenants).
			SetModelsServer(privateModels).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(createSubscriptionTestModel(ctx, privateModels)).To(gomega.Succeed())

		_, err = public.Create(ctx, publicv1.SubscriptionsCreateRequest_builder{
			Object: publicTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		stored, err := privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: "tenant-a-access"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().GetCreator()).To(gomega.Equal("alice"))
	})

	ginkgo.It("rejects a Subscription reference to a Model that is being deleted", func() {
		err := createSubscriptionTestModel(ctx, privateModels)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		_, err = privateModels.Delete(ctx, privatev1.ModelsDeleteRequest_builder{Id: "granite-3b"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		_, err = publicSubscriptions.Create(ctx, publicv1.SubscriptionsCreateRequest_builder{
			Object: publicTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))
	})

	ginkgo.It("finds a Model reference after more than one page of unrelated Subscriptions", func() {
		gomega.Expect(createSubscriptionTestModel(ctx, privateModels)).To(gomega.Succeed())
		_, err := suiteTx.Exec(ctx, `
			insert into subscriptions (id, name, tenant, creator, data)
			select 'sub-' || lpad(n::text, 3, '0'), 'sub-' || lpad(n::text, 3, '0'), $1, 'system',
				jsonb_build_object('spec', jsonb_build_object('model_refs',
					jsonb_build_array(jsonb_build_object('name', 'granite-3b', 'namespace', 'other-namespace'))))
			from generate_series(0, 99) as n
		`, auth.SharedTenant)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		_, err = privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("sub-100"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		_, err = privateModels.Delete(ctx, privatev1.ModelsDeleteRequest_builder{Id: "granite-3b"}.Build())
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))
		gomega.Expect(err.Error()).To(gomega.ContainSubstring("sub-100"))
		stored, err := privateModels.Get(ctx, privatev1.ModelsGetRequest_builder{Id: "granite-3b"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeFalse())
	})

	ginkgo.It("serializes Subscription creation with Model deletion", func() {
		err := createSubscriptionTestModel(ctx, privateModels)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(suiteTx.End(ctx)).To(gomega.Succeed())
		suiteTx = nil

		createCtx, createTx := beginSubscriptionTestTransaction()
		deleteCtx, deleteTx := beginSubscriptionTestTransaction()
		var deleteDone chan error
		ginkgo.DeferCleanup(func() {
			cleanupErrors := []error{endSubscriptionTestTransaction(createCtx, createTx, "create")}
			if deleteDone != nil {
				select {
				case <-deleteDone:
				case <-time.After(10 * time.Second):
					cleanupErrors = append(cleanupErrors, errors.New("timed out waiting for model deletion during cleanup"))
				}
			}
			cleanupErrors = append(cleanupErrors, endSubscriptionTestTransaction(deleteCtx, deleteTx, "delete"))
			gomega.Expect(errors.Join(cleanupErrors...)).To(gomega.Succeed())
		})

		_, err = publicSubscriptions.Create(createCtx, publicv1.SubscriptionsCreateRequest_builder{
			Object: publicTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		deleteDone = make(chan error, 1)
		go func() {
			_, deleteErr := privateModels.Delete(deleteCtx, privatev1.ModelsDeleteRequest_builder{Id: "granite-3b"}.Build())
			deleteDone <- deleteErr
		}()
		expectPostgresRowLockWait()

		gomega.Expect(createTx.End(createCtx)).To(gomega.Succeed())
		createTx = nil
		select {
		case err = <-deleteDone:
			deleteDone = nil
		case <-time.After(10 * time.Second):
			ginkgo.Fail("Model deletion did not resume after Subscription creation committed")
		}
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))
		gomega.Expect(deleteTx.End(deleteCtx)).To(gomega.Succeed())
		deleteTx = nil
	})

	ginkgo.It("rejects Subscription creation when Model deletion commits first", func() {
		err := createSubscriptionTestModel(ctx, privateModels)
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(suiteTx.End(ctx)).To(gomega.Succeed())
		suiteTx = nil

		deleteCtx, deleteTx := beginSubscriptionTestTransaction()
		_, err = privateModels.Delete(deleteCtx, privatev1.ModelsDeleteRequest_builder{Id: "granite-3b"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		createCtx, createTx := beginSubscriptionTestTransaction()
		createDone := make(chan error, 1)
		ginkgo.DeferCleanup(func() {
			cleanupErrors := []error{endSubscriptionTestTransaction(deleteCtx, deleteTx, "delete")}
			if createDone != nil {
				select {
				case <-createDone:
				case <-time.After(10 * time.Second):
					cleanupErrors = append(cleanupErrors, errors.New("timed out waiting for subscription creation during cleanup"))
				}
			}
			cleanupErrors = append(cleanupErrors, endSubscriptionTestTransaction(createCtx, createTx, "create"))
			gomega.Expect(errors.Join(cleanupErrors...)).To(gomega.Succeed())
		})
		go func() {
			_, createErr := publicSubscriptions.Create(createCtx, publicv1.SubscriptionsCreateRequest_builder{
				Object: publicTestSubscription("tenant-a-access"),
			}.Build())
			createDone <- createErr
		}()
		expectPostgresRowLockWait()

		gomega.Expect(deleteTx.End(deleteCtx)).To(gomega.Succeed())
		deleteTx = nil
		select {
		case err = <-createDone:
			createDone = nil
		case <-time.After(10 * time.Second):
			ginkgo.Fail("Subscription creation did not resume after Model deletion committed")
		}
		gomega.Expect(status.Code(err)).To(gomega.Equal(codes.FailedPrecondition))
		gomega.Expect(createTx.End(createCtx)).To(gomega.Succeed())
		createTx = nil
	})

	ginkgo.It("serializes Subscription deletion with a concurrent update", func() {
		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(suiteTx.End(ctx)).To(gomega.Succeed())
		suiteTx = nil

		versionCtx, versionTx := beginSubscriptionTestTransaction()
		ginkgo.DeferCleanup(func() {
			gomega.Expect(endSubscriptionTestTransaction(versionCtx, versionTx, "version")).To(gomega.Succeed())
		})
		current, err := privateSubscriptions.Get(versionCtx, privatev1.SubscriptionsGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		updated := proto.Clone(current.GetObject()).(*privatev1.Subscription)
		updated.SetStatus(&privatev1.SubscriptionStatus{Phase: subscriptions.PhaseActive})
		versionResponse, err := privateSubscriptions.Update(versionCtx, privatev1.SubscriptionsUpdateRequest_builder{
			Object:     updated,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
			Lock:       true,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(versionResponse.GetObject().GetMetadata().GetVersion()).To(gomega.BeNumerically(">", 0))
		gomega.Expect(versionTx.End(versionCtx)).To(gomega.Succeed())
		versionTx = nil

		updateCtx, updateTx := beginSubscriptionTestTransaction()
		deleteCtx, deleteTx := beginSubscriptionTestTransaction()
		var deleteDone chan error
		ginkgo.DeferCleanup(func() {
			cleanupErrors := []error{endSubscriptionTestTransaction(updateCtx, updateTx, "update")}
			if deleteDone != nil {
				select {
				case <-deleteDone:
				case <-time.After(10 * time.Second):
					cleanupErrors = append(cleanupErrors, errors.New("timed out waiting for subscription deletion during cleanup"))
				}
			}
			cleanupErrors = append(cleanupErrors, endSubscriptionTestTransaction(deleteCtx, deleteTx, "delete"))
			gomega.Expect(errors.Join(cleanupErrors...)).To(gomega.Succeed())
		})

		current, err = privateSubscriptions.Get(updateCtx, privatev1.SubscriptionsGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		updated = proto.Clone(current.GetObject()).(*privatev1.Subscription)
		updated.SetStatus(&privatev1.SubscriptionStatus{Phase: subscriptions.PhaseDegraded})
		_, err = privateSubscriptions.Update(updateCtx, privatev1.SubscriptionsUpdateRequest_builder{
			Object:     updated,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
			Lock:       true,
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		deleteDone = make(chan error, 1)
		go func() {
			_, deleteErr := privateSubscriptions.Delete(deleteCtx, privatev1.SubscriptionsDeleteRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			deleteDone <- deleteErr
		}()
		expectPostgresRowLockWait()

		gomega.Expect(updateTx.End(updateCtx)).To(gomega.Succeed())
		updateTx = nil
		select {
		case err = <-deleteDone:
			deleteDone = nil
		case <-time.After(10 * time.Second):
			ginkgo.Fail("Subscription delete did not resume after the concurrent update committed")
		}
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		// The Git finalizer keeps the row until the controller removes the
		// projection, so the delete only marks it. The status written by the
		// concurrent update must survive the delete that waited for it.
		deleted, err := privateSubscriptions.Get(deleteCtx, privatev1.SubscriptionsGetRequest_builder{
			Id: created.GetObject().GetId(),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(deleted.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(deleted.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(SubscriptionGitFinalizer))
		gomega.Expect(deleted.GetObject().GetStatus().GetPhase()).To(
			gomega.Equal(subscriptions.PhaseDegraded))
		gomega.Expect(deleteTx.End(deleteCtx)).To(gomega.Succeed())
		deleteTx = nil
	})
})

func beginSubscriptionTestTransaction() (context.Context, database.Tx) {
	tx, err := tm.Begin(ctx)
	gomega.Expect(err).ToNot(gomega.HaveOccurred())
	return database.TxIntoContext(ctx, tx), tx
}

func endSubscriptionTestTransaction(ctx context.Context, tx database.Tx, name string) error {
	if tx == nil {
		return nil
	}
	if err := tx.End(ctx); err != nil {
		return fmt.Errorf("%s transaction cleanup: %w", name, err)
	}
	return nil
}

func expectPostgresRowLockWait() {
	ginkgo.GinkgoHelper()
	gomega.Eventually(func() (bool, error) {
		var waiting bool
		err := testPool.QueryRow(context.Background(), `
			select exists (
				select 1
				from pg_stat_activity
				where datname = current_database()
				  and pid <> pg_backend_pid()
				  and state = 'active'
				  and wait_event_type = 'Lock'
				  and cardinality(pg_blocking_pids(pid)) > 0
			)
		`).Scan(&waiting)
		return waiting, err
	}, 5*time.Second, 10*time.Millisecond).Should(gomega.BeTrue())
}

// subscriptionTestModelPlacement places a test model on the cluster that
// eligibleModelsWorkloadClustersServer reports.
func subscriptionTestModelPlacement() *privatev1.ModelPlacement {
	return privatev1.ModelPlacement_builder{
		Clusters: []*privatev1.PlacementClusterReference{
			privatev1.PlacementClusterReference_builder{Name: "site-a"}.Build(),
		},
	}.Build()
}

func createSubscriptionTestModel(ctx context.Context, server *PrivateModelsServer) error {
	_, err := server.Create(ctx, privatev1.ModelsCreateRequest_builder{
		Object: privatev1.Model_builder{
			Id:       "granite-3b",
			Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
			Spec: privatev1.ModelSpec_builder{
				Model:     privatev1.ModelSource_builder{Uri: "hf://granite-3b"}.Build(),
				Replicas:  proto.Int32(1),
				Placement: subscriptionTestModelPlacement(),
			}.Build(),
		}.Build(),
	}.Build())
	return err
}

func privateTestSubscription(id string) *privatev1.Subscription {
	return privatev1.Subscription_builder{
		Id:       id,
		Metadata: privatev1.Metadata_builder{Name: id}.Build(),
		Spec: privatev1.SubscriptionSpec_builder{
			Organization: privatev1.SubscriptionOrganization_builder{Id: testTenant}.Build(),
			Owner:        privatev1.SubscriptionOwner_builder{Groups: []string{"developers"}}.Build(),
			ModelRefs: []*privatev1.SubscriptionModelRef{privatev1.SubscriptionModelRef_builder{
				Name: "granite-3b", TokenRateLimits: []*privatev1.TokenRateLimit{privatev1.TokenRateLimit_builder{Limit: 1000, Window: "1m"}.Build()},
			}.Build()},
		}.Build(),
	}.Build()
}

func publicTestSubscription(id string) *publicv1.Subscription {
	return publicv1.Subscription_builder{
		Id:       id,
		Metadata: publicv1.Metadata_builder{Name: id}.Build(),
		Spec: publicv1.SubscriptionSpec_builder{
			Organization: publicv1.SubscriptionOrganization_builder{Id: testTenant}.Build(),
			Owner:        publicv1.SubscriptionOwner_builder{Groups: []string{"developers"}}.Build(),
			ModelRefs: []*publicv1.SubscriptionModelRef{publicv1.SubscriptionModelRef_builder{
				Name: "granite-3b", TokenRateLimits: []*publicv1.TokenRateLimit{publicv1.TokenRateLimit_builder{Limit: 1000, Window: "1m"}.Build()},
			}.Build()},
		}.Build(),
	}.Build()
}

// writeObservedSubscriptionStatus stores status the way the controller does:
// a locked Update of the status alone at the observed version.
func writeObservedSubscriptionStatus(server *PrivateSubscriptionsServer, id string, version int32, observed *privatev1.SubscriptionStatus) error {
	_, err := server.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
		Object: privatev1.Subscription_builder{
			Id:       id,
			Metadata: privatev1.Metadata_builder{Version: version}.Build(),
			Status:   observed,
		}.Build(),
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
		Lock:       true,
	}.Build())
	return err
}
