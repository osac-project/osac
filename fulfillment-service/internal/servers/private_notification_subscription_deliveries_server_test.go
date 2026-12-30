/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private notification subscription deliveries server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			subscriptionsDAO, err := dao.NewGenericDAO[*privatev1.NotificationSubscription]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			server, err := NewPrivateNotificationSubscriptionDeliveriesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSubscriptionsDAO(subscriptionsDAO).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if subscriptions DAO is not set", func() {
			server, err := NewPrivateNotificationSubscriptionDeliveriesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("subscriptions DAO is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateNotificationSubscriptionDeliveriesServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateNotificationSubscriptionDeliveriesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var (
			server         *PrivateNotificationSubscriptionDeliveriesServer
			subscriptionID string
		)

		BeforeEach(func() {
			subscriptionsDAO, err := dao.NewGenericDAO[*privatev1.NotificationSubscription]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			server, err = NewPrivateNotificationSubscriptionDeliveriesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSubscriptionsDAO(subscriptionsDAO).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// The private subscriptions server assigns the suite tenant on create. Seed
			// one subscription so every delivery can reference it.
			subscriptionsServer, err := NewPrivateNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretsServer(&mockPrivateSecretsServer{
					createFunc: func(_ context.Context, req *privatev1.SecretsCreateRequest) (
						*privatev1.SecretsCreateResponse, error) {
						obj := req.GetObject()
						if obj.GetId() == "" {
							obj.SetId(uuid.NewString())
						}
						return privatev1.SecretsCreateResponse_builder{Object: obj}.Build(), nil
					},
					deleteFunc: func(_ context.Context, _ *privatev1.SecretsDeleteRequest) (
						*privatev1.SecretsDeleteResponse, error) {
						return &privatev1.SecretsDeleteResponse{}, nil
					},
				}).Build()
			Expect(err).ToNot(HaveOccurred())
			created, err := subscriptionsServer.Create(ctx,
				privatev1.NotificationSubscriptionsCreateRequest_builder{
					Object: privatev1.NotificationSubscription_builder{
						Metadata: privatev1.Metadata_builder{Name: "deliveries-suite-subscription"}.Build(),
						Spec: privatev1.NotificationSubscriptionSpec_builder{
							Channel: privatev1.NotificationSubscriptionChannel_builder{
								Type:   privatev1.NotificationSubscriptionChannelType_NOTIFICATION_SUBSCRIPTION_CHANNEL_TYPE_WEBHOOK,
								Target: "https://8.8.8.8/osac-hooks/suite",
							}.Build(),
							Filter: `this.spec.kind == NOTIFICATION_KIND_EVENT`,
						}.Build(),
					}.Build(),
				}.Build())
			Expect(err).ToNot(HaveOccurred())
			subscriptionID = created.GetObject().GetId()
		})

		deliveryObject := func(name, eventID string) *privatev1.NotificationSubscriptionDelivery {
			return privatev1.NotificationSubscriptionDelivery_builder{
				Metadata: privatev1.Metadata_builder{Name: name, Tenant: testTenant}.Build(),
				Spec: privatev1.NotificationSubscriptionDeliverySpec_builder{
					Subscription: privatev1.NotificationSubscriptionLocalReference_builder{
						Id:   subscriptionID,
						Name: "subscription",
					}.Build(),
					Event: privatev1.NotificationSubscriptionDeliveryEvent_builder{
						Id:     eventID,
						Source: "osac-fulfillment",
					}.Build(),
				}.Build(),
			}.Build()
		}

		It("Lists deliveries in the requested creation-time order", func() {
			createdIDs := make([]string, 0, 3)
			for i := range 3 {
				created, err := server.Create(ctx, privatev1.NotificationSubscriptionDeliveriesCreateRequest_builder{
					Object: deliveryObject(fmt.Sprintf("delivery-%02d", i), fmt.Sprintf("evt-%02d", i)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				createdIDs = append(createdIDs, created.GetObject().GetId())
			}
			base := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
			for i, id := range createdIDs {
				tag, err := suiteTx.Exec(ctx,
					`update notification_subscription_deliveries set creation_timestamp = $1 where id = $2`,
					base.Add(time.Duration(i)*time.Minute), id)
				Expect(err).ToNot(HaveOccurred())
				Expect(tag.RowsAffected()).To(Equal(int64(1)))
			}

			descending, err := server.List(ctx, privatev1.NotificationSubscriptionDeliveriesListRequest_builder{
				Order: new("metadata.creation_timestamp desc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(descending.GetItems()).To(HaveLen(3))
			Expect(descending.GetItems()[0].GetId()).To(Equal(createdIDs[2]))
			Expect(descending.GetItems()[1].GetId()).To(Equal(createdIDs[1]))
			Expect(descending.GetItems()[2].GetId()).To(Equal(createdIDs[0]))

			ascending, err := server.List(ctx, privatev1.NotificationSubscriptionDeliveriesListRequest_builder{
				Order: new("metadata.creation_timestamp asc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(ascending.GetItems()).To(HaveLen(3))
			Expect(ascending.GetItems()[0].GetId()).To(Equal(createdIDs[0]))
			Expect(ascending.GetItems()[2].GetId()).To(Equal(createdIDs[2]))
		})

		It("Places unscheduled deliveries by their epoch sentinel in both directions", func() {
			// Unscheduled deliveries carry no next attempt time, so the
			// registered order expression coalesces the NULL to the epoch
			// sentinel: unscheduled rows sort before every scheduled time
			// ascending and after it descending.
			createdIDs := make([]string, 0, 3)
			for i := range 3 {
				created, err := server.Create(ctx, privatev1.NotificationSubscriptionDeliveriesCreateRequest_builder{
					Object: deliveryObject(
						fmt.Sprintf("delivery-attempt-%02d", i), fmt.Sprintf("evt-attempt-%02d", i)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				createdIDs = append(createdIDs, created.GetObject().GetId())
			}
			base := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
			for i, id := range createdIDs[:2] {
				tag, err := suiteTx.Exec(ctx, `
					update notification_subscription_deliveries
					set data = jsonb_set(data, '{status}',
						jsonb_build_object(
							'state', 'NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_PENDING',
							'next_attempt_time', $1::text))
					where id = $2`,
					base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339Nano), id)
				Expect(err).ToNot(HaveOccurred())
				Expect(tag.RowsAffected()).To(Equal(int64(1)))
			}

			listIDs := func(order string) []string {
				list, err := server.List(ctx, privatev1.NotificationSubscriptionDeliveriesListRequest_builder{
					Order: new(order),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				ids := make([]string, 0, len(list.GetItems()))
				for _, item := range list.GetItems() {
					ids = append(ids, item.GetId())
				}
				return ids
			}

			// Ascending: the unscheduled row first (epoch), then the scheduled
			// times in order:
			ascending := listIDs("status.next_attempt_time asc")
			Expect(ascending).To(Equal([]string{
				createdIDs[2], createdIDs[0], createdIDs[1],
			}))

			// Descending mirrors it exactly, so NULL placement is
			// direction-symmetric:
			descending := listIDs("status.next_attempt_time desc")
			Expect(descending).To(Equal([]string{
				createdIDs[1], createdIDs[0], createdIDs[2],
			}))
		})

		It("Rejects a delivery whose tenant does not match the subscription", func() {
			object := deliveryObject("delivery-mismatch", "evt-mismatch")
			object.GetMetadata().SetTenant("some-other-tenant")
			_, err := server.Create(ctx, privatev1.NotificationSubscriptionDeliveriesCreateRequest_builder{
				Object: object,
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		})

		It("Rejects a delivery referencing a subscription that does not exist", func() {
			object := deliveryObject("delivery-no-subscription", "evt-no-subscription")
			object.GetSpec().GetSubscription().SetId(uuid.NewString())
			_, err := server.Create(ctx, privatev1.NotificationSubscriptionDeliveriesCreateRequest_builder{
				Object: object,
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})

		It("Rejects an invalid List order", func() {
			_, err := server.List(ctx, privatev1.NotificationSubscriptionDeliveriesListRequest_builder{
				Order: new("metadata.creation_timestamp sideways"),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})
	})
})
