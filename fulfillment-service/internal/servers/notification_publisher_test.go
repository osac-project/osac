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
	"encoding/json"
	"log/slog"
	"time"

	"github.com/IBM/sarama"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakeNotificationSender struct {
	messages []*sarama.ProducerMessage
	err      error
	// errForTopic, when set, fails only messages for that topic.
	errForTopic string
}

func (f *fakeNotificationSender) SendMessage(msg *sarama.ProducerMessage) (int32, int64, error) {
	f.messages = append(f.messages, msg)
	if f.err != nil && (f.errForTopic == "" || msg.Topic == f.errForTopic) {
		return 0, 0, f.err
	}
	return 0, 1, nil
}

var _ = Describe("NotificationPublisher", func() {
	It("publishes a CloudEvent matching the notification ingest contract", func() {
		sender := &fakeNotificationSender{}
		publisher, err := NewNotificationPublisher().
			SetLogger(slog.Default()).
			SetProducer(sender).
			Build()
		Expect(err).ToNot(HaveOccurred())

		err = publisher.Publish(context.Background(), NotificationEvent{
			ID:                 "evt-1",
			Tenant:             "acme",
			TypeName:           "quota_warning",
			Severity:           notificationSeverityWarning,
			Time:               time.Date(2026, 11, 7, 18, 5, 0, 0, time.UTC),
			MatchSubscriptions: true,
			Title:              "Quota warning",
			Description:        "Crossed threshold",
			Recipients:         []NotificationRecipient{{Type: "user", ID: "alice"}},
			Details:            map[string]string{"dimension": "storage.slow.gib"},
			Resource: &NotificationResource{
				BareMetalInstance: &NotificationLocalRef{ID: "bmi-1"},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(sender.messages).To(HaveLen(1))
		Expect(sender.messages[0].Topic).To(Equal("osac.notifications.acme"))

		value, err := sender.messages[0].Value.Encode()
		Expect(err).ToNot(HaveOccurred())
		var body notificationCloudEvent
		Expect(json.Unmarshal(value, &body)).To(Succeed())
		Expect(body.SpecVersion).To(Equal("1.0"))
		Expect(body.Source).To(Equal("osac-fulfillment"))
		Expect(body.Type).To(Equal("osac.notification.event.quota_warning"))
		Expect(body.Kind).To(Equal("event"))
		Expect(body.Severity).To(Equal(notificationSeverityWarning))
		Expect(body.OsacTenant).To(Equal("acme"))
		Expect(body.MatchSubscriptions).To(BeTrue())
		Expect(body.Data.Title).To(Equal("Quota warning"))
		Expect(body.Data.Recipients).To(Equal([]NotificationRecipient{{Type: "user", ID: "alice"}}))
		Expect(body.Data.Resource.BareMetalInstance).To(Equal(&NotificationLocalRef{ID: "bmi-1"}))
	})

	It("publishes a kind-aware CloudEvent", func() {
		sender := &fakeNotificationSender{}
		publisher, err := NewNotificationPublisher().
			SetLogger(slog.Default()).
			SetProducer(sender).
			Build()
		Expect(err).ToNot(HaveOccurred())

		err = publisher.Publish(context.Background(), NotificationEvent{
			ID:                 "evt-quota-1",
			Tenant:             "acme",
			Kind:               notificationKindQuota,
			TypeName:           "warning",
			Severity:           notificationSeverityWarning,
			Time:               time.Date(2026, 11, 7, 18, 5, 0, 0, time.UTC),
			MatchSubscriptions: true,
			Title:              "Quota warning",
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(sender.messages).To(HaveLen(1))

		value, err := sender.messages[0].Value.Encode()
		Expect(err).ToNot(HaveOccurred())
		var body notificationCloudEvent
		Expect(json.Unmarshal(value, &body)).To(Succeed())
		Expect(body.Type).To(Equal("osac.notification.quota.warning"))
		Expect(body.Kind).To(Equal("quota"))
	})

	It("rejects an unsupported kind", func() {
		sender := &fakeNotificationSender{}
		publisher, err := NewNotificationPublisher().
			SetLogger(slog.Default()).
			SetProducer(sender).
			Build()
		Expect(err).ToNot(HaveOccurred())

		err = publisher.Publish(context.Background(), NotificationEvent{
			ID:       "evt-1",
			Tenant:   "acme",
			Kind:     "telemetry",
			TypeName: "usage",
			Title:    "Usage report",
		})
		Expect(err).To(MatchError(ContainSubstring("unsupported notification kind")))
		Expect(sender.messages).To(BeEmpty())
	})

	It("publishes an announcement CloudEvent carrying the master envelope", func() {
		sender := &fakeNotificationSender{}
		publisher, err := NewNotificationPublisher().
			SetLogger(slog.Default()).
			SetProducer(sender).
			Build()
		Expect(err).ToNot(HaveOccurred())

		err = publisher.Publish(context.Background(), NotificationEvent{
			ID:                 "evt-announcement-1",
			Tenant:             "acme",
			Kind:               notificationKindAnnouncement,
			TypeName:           "maintenance",
			Severity:           notificationSeverityInfo,
			Time:               time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
			MatchSubscriptions: false,
			Title:              "Maintenance",
			Description:        "Sunday window",
			Announcement: &notificationOutboxAnnouncement{
				MasterID: "master-1",
				Scope:    "tenant",
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(sender.messages).To(HaveLen(1))
		Expect(sender.messages[0].Topic).To(Equal("osac.notifications.acme"))

		value, err := sender.messages[0].Value.Encode()
		Expect(err).ToNot(HaveOccurred())
		var body notificationCloudEvent
		Expect(json.Unmarshal(value, &body)).To(Succeed())
		Expect(body.Type).To(Equal("osac.notification.announcement.maintenance"))
		Expect(body.Kind).To(Equal("announcement"))
		Expect(body.OsacTenant).To(Equal("acme"))
		Expect(body.MatchSubscriptions).To(BeFalse())
		Expect(body.Data.Title).To(Equal("Maintenance"))
		Expect(body.Data.Description).To(Equal("Sunday window"))
		Expect(body.Data.Recipients).To(BeEmpty())
		Expect(body.Data.Announcement).To(Equal(&notificationOutboxAnnouncement{
			MasterID: "master-1",
			Scope:    "tenant",
		}))
	})
})
