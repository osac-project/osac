/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package match

import (
	"context"

	cloudevents "github.com/cloudevents/sdk-go/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/fanout"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("deliveryName", func() {
	It("builds a stable DNS-safe label for UUID-length ids", func() {
		subID := "019a1b2c-3d4e-7f80-9abc-def012345678"
		source := "osac-fulfillment"
		eventID := "quota-warn-acme-compute-2026-11-07T18:00:00Z"
		name, err := deliveryName(subID, source, eventID)
		Expect(err).ToNot(HaveOccurred())
		Expect(name).To(MatchRegexp(`^del-[0-9a-f]{32}$`))
		Expect(len(name)).To(BeNumerically("<=", 63))
		again, err := deliveryName(subID, source, eventID)
		Expect(err).ToNot(HaveOccurred())
		Expect(again).To(Equal(name))
		otherSource, err := deliveryName(subID, "other-source", eventID)
		Expect(err).ToNot(HaveOccurred())
		Expect(otherSource).ToNot(Equal(name))
	})

	It("returns non-retryable when ids are missing", func() {
		_, err := deliveryName("", "src", "evt-1")
		Expect(err).To(HaveOccurred())
		Expect(fanout.Permanent(err)).To(BeTrue())
	})
})

type filterCapturingSubs struct {
	got []string
}

func (s *filterCapturingSubs) List(_ context.Context, req *privatev1.NotificationSubscriptionsListRequest,
	_ ...grpc.CallOption) (*privatev1.NotificationSubscriptionsListResponse, error) {
	s.got = append(s.got, req.GetFilter())
	item := privatev1.NotificationSubscription_builder{
		Id:       "sub-1",
		Metadata: privatev1.Metadata_builder{Name: "sub-1"}.Build(),
		Spec: privatev1.NotificationSubscriptionSpec_builder{
			Filter: `true`,
			Channel: privatev1.NotificationSubscriptionChannel_builder{
				Type:   privatev1.NotificationSubscriptionChannelType_NOTIFICATION_SUBSCRIPTION_CHANNEL_TYPE_WEBHOOK,
				Target: "https://8.8.8.8/osac-hooks/test",
			}.Build(),
		}.Build(),
	}.Build()
	return privatev1.NotificationSubscriptionsListResponse_builder{
		Items: []*privatev1.NotificationSubscription{item},
		Size:  1,
		Total: 1,
	}.Build(), nil
}

type recordingDeliveries struct {
	creates int
}

func (d *recordingDeliveries) Create(_ context.Context, req *privatev1.NotificationSubscriptionDeliveriesCreateRequest,
	_ ...grpc.CallOption) (*privatev1.NotificationSubscriptionDeliveriesCreateResponse, error) {
	d.creates++
	return privatev1.NotificationSubscriptionDeliveriesCreateResponse_builder{
		Object: req.GetObject(),
	}.Build(), nil
}

var _ = Describe("Match tenant scoping", func() {
	It("lists only subscriptions scoped to the event's tenant", func() {
		subs := &filterCapturingSubs{}
		deliveries := &recordingDeliveries{}
		matcher := New(nil, subs, deliveries)
		accepted := &cevent.Accepted{
			Tenant:    "acme",
			Source:    "osac-fulfillment",
			ID:        "evt-1",
			Kind:      "event",
			Type:      "osac.notification.event.compute_instance",
			Severity:  "warning",
			Topic:     "osac.notifications.acme",
			MatchSubs: true,
			Event:     cloudevents.NewEvent(),
			Data:      cevent.Data{Title: "test"},
		}
		Expect(matcher.Match(context.Background(), accepted)).To(Succeed())
		Expect(subs.got).To(Equal([]string{`this.metadata.tenant == "acme"`}))
		Expect(deliveries.creates).To(Equal(1))
	})
})
