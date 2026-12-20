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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Notification subscriptions server", func() {
	const webhookURL = "https://8.8.8.8/osac-hooks/unit"

	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretsServer(&mockPrivateSecretsServer{}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if secrets server is not set", func() {
			server, err := NewNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("secrets server is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Filter validation", func() {
		var (
			server           *NotificationSubscriptionsServer
			createWithFilter func(name, filter string) error
		)

		BeforeEach(func() {
			ctx = auth.ContextWithSubject(ctx, &auth.Subject{
				User:    "test-user",
				Tenants: collections.NewSet(testTenant),
			})

			var err error
			server, err = NewNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretsServer(&mockPrivateSecretsServer{
					createFunc: func(_ context.Context, req *privatev1.SecretsCreateRequest) (
						*privatev1.SecretsCreateResponse, error) {
						obj := req.GetObject()
						obj.SetId("sec-filter")
						if obj.GetMetadata() == nil {
							obj.SetMetadata(&privatev1.Metadata{})
						}
						if obj.GetMetadata().GetName() == "" {
							obj.GetMetadata().SetName("whsec-filter")
						}
						return privatev1.SecretsCreateResponse_builder{Object: obj}.Build(), nil
					},
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			createWithFilter = func(name, filter string) error {
				_, createErr := server.Create(ctx, publicv1.NotificationSubscriptionsCreateRequest_builder{
					Object: publicv1.NotificationSubscription_builder{
						Metadata: publicv1.Metadata_builder{Name: name}.Build(),
						Spec: publicv1.NotificationSubscriptionSpec_builder{
							Channel: publicv1.NotificationSubscriptionChannel_builder{
								Type:   publicv1.NotificationSubscriptionChannelType_NOTIFICATION_SUBSCRIPTION_CHANNEL_TYPE_WEBHOOK,
								Target: webhookURL,
							}.Build(),
							Filter: filter,
						}.Build(),
					}.Build(),
				}.Build())
				return createErr
			}
		})

		DescribeTable("accepts Notification this filters",
			func(name, filter string) {
				err := createWithFilter(name, filter)
				Expect(err).ToNot(HaveOccurred())
			},
			Entry("kind and severity", "whsub-f-kind",
				`this.spec.kind == NOTIFICATION_KIND_EVENT && this.spec.severity == NOTIFICATION_SEVERITY_WARNING`),
			Entry("title", "whsub-f-title", `this.spec.title == "warning"`),
			Entry("type equality", "whsub-f-type", `this.spec.type == "osac.notification.event.quota"`),
			Entry("type prefix", "whsub-f-prefix", `this.spec.type.startsWith("osac.notification.quota.")`),
			Entry("details map", "whsub-f-details", `this.spec.details["dimension"] == "storage.slow.gib"`),
		)

		DescribeTable("rejects invalid filters",
			func(name, filter string) {
				err := createWithFilter(name, filter)
				Expect(err).To(HaveOccurred())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			},
			Entry("empty", "whsub-f-empty", ""),
			Entry("syntax error", "whsub-f-syntax", "this.spec.kind =="),
			Entry("non-bool", "whsub-f-nonbool", "this.spec.kind"),
			Entry("legacy event map", "whsub-f-legacy", `event.kind == "event"`),
			Entry("oversized", "whsub-f-oversized", strings.Repeat("a", subscriptionMaxFilterLength+1)),
			Entry("comprehension", "whsub-f-comprehension", `[1, 2, 3].all(x, true)`),
		)
	})
})
