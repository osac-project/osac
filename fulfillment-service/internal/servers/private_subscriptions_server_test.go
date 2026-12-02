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
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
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
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		privateSubscriptions, err = NewPrivateSubscriptionsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(sharedTenancy).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		publicSubscriptions, err = NewSubscriptionsServer().
			SetLogger(logger).
			SetDelegate(privateSubscriptions).
			SetTenantsServer(privateTenants).
			SetModelsServer(privateModels).
			Build()
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
	})

	ginkgo.It("persists Subscription intent, signals it, and retains it until Git cleanup", func() {
		created, err := privateSubscriptions.Create(ctx, privatev1.SubscriptionsCreateRequest_builder{
			Object: privateTestSubscription("tenant-a-access"),
		}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(created.GetObject().GetMetadata().GetTenant()).To(gomega.Equal(auth.SharedTenant))
		gomega.Expect(created.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(SubscriptionGitFinalizer))
		gomega.Expect(created.GetObject().GetStatus().GetPhase()).To(gomega.Equal("Pending"))

		_, err = privateSubscriptions.Signal(ctx, privatev1.SubscriptionsSignalRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())

		_, err = privateSubscriptions.Delete(ctx, privatev1.SubscriptionsDeleteRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		stored, err := privateSubscriptions.Get(ctx, privatev1.SubscriptionsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(gomega.BeTrue())
		gomega.Expect(stored.GetObject().GetMetadata().GetFinalizers()).To(gomega.ContainElement(SubscriptionGitFinalizer))
	})

	ginkgo.It("creates and lists Subscriptions through the public API backed by PostgreSQL", func() {
		model, err := privateModels.Create(ctx, privatev1.ModelsCreateRequest_builder{
			Object: privatev1.Model_builder{
				Id:       "granite-3b",
				Metadata: privatev1.Metadata_builder{Name: "granite-3b"}.Build(),
				Spec: privatev1.ModelSpec_builder{
					SourceUri: "hf://granite-3b", ServingProfile: "default",
					Placement: privatev1.ModelPlacement_builder{}.Build(),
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
		gomega.Expect(created.GetAuthPolicy().GetId()).To(gomega.Equal("tenant-a-access-policy"))

		listed, err := publicSubscriptions.List(ctx, publicv1.SubscriptionsListRequest_builder{}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(listed.GetTotal()).To(gomega.Equal(int32(1)))
		gomega.Expect(listed.GetItems()).To(gomega.HaveLen(1))
		gomega.Expect(listed.GetItems()[0].GetId()).To(gomega.Equal("tenant-a-access"))

		read, err := publicSubscriptions.Get(ctx, publicv1.SubscriptionsGetRequest_builder{Id: "tenant-a-access"}.Build())
		gomega.Expect(err).ToNot(gomega.HaveOccurred())
		gomega.Expect(read.GetAuthPolicies()).To(gomega.HaveLen(1))
		gomega.Expect(read.GetModelRegistrations()).To(gomega.HaveLen(1))
	})
})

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
