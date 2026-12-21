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
	"fmt"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private notification subscription deliveries server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateNotificationSubscriptionDeliveriesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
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
		var server *PrivateNotificationSubscriptionDeliveriesServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateNotificationSubscriptionDeliveriesServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		deliveryObject := func(name, eventID string) *privatev1.NotificationSubscriptionDelivery {
			return privatev1.NotificationSubscriptionDelivery_builder{
				Metadata: privatev1.Metadata_builder{Name: name}.Build(),
				Spec: privatev1.NotificationSubscriptionDeliverySpec_builder{
					Subscription: privatev1.NotificationSubscriptionLocalReference_builder{
						Id:   uuid.NewString(),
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

		It("Rejects an invalid List order", func() {
			_, err := server.List(ctx, privatev1.NotificationSubscriptionDeliveriesListRequest_builder{
				Order: new("metadata.creation_timestamp sideways"),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})
	})
})
