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
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("notification outbox CloudEvent mapping", func() {
	It("maps a kind-aware outbox row to a notification event", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000002")
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:               notificationKindQuota,
			TypeName:           "warning",
			Severity:           notificationSeverityWarning,
			Title:              "Quota warning",
			Description:        "Crossed threshold",
			Recipients:         []string{"alice", "bob"},
			MatchSubscriptions: true,
			Details: map[string]string{
				"dimension": "storage.slow.gib",
			},
			Resource: &NotificationResource{
				ComputeInstance: &NotificationLocalRef{ID: "ci-1"},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		event, legacyRecipients, err := notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(event.ID).To(Equal(id.String()))
		Expect(event.Tenant).To(Equal("acme"))
		Expect(event.Kind).To(Equal(notificationKindQuota))
		Expect(event.TypeName).To(Equal("warning"))
		Expect(event.Severity).To(Equal(notificationSeverityWarning))
		Expect(event.MatchSubscriptions).To(BeTrue())
		Expect(event.Recipients).To(Equal([]NotificationRecipient{
			{Type: "user", ID: "alice"},
			{Type: "user", ID: "bob"},
		}))
		Expect(legacyRecipients).To(BeEmpty())
		Expect(event.Details["dimension"]).To(Equal("storage.slow.gib"))
		Expect(event.Resource.ComputeInstance.ID).To(Equal("ci-1"))
	})

	It("defaults legacy rows without a kind to event", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000003")
		data, err := json.Marshal(notificationOutboxPayload{
			TypeName: "resource_ready",
			Severity: notificationSeverityInfo,
			Title:    "Compute instance vm-1 is ready",
		})
		Expect(err).ToNot(HaveOccurred())

		event, _, err := notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(event.Kind).To(Equal(notificationKindEvent))
	})

	It("returns the legacy single-recipient value for the drain to resolve", func() {
		// Rows the previous writer wrote carry the raw creator — often a user
		// id, not a login — under the "recipient" key. The drain resolves it
		// to a login username before publishing.
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000005")
		data := []byte(`{
			"type_name": "resource_ready",
			"severity": "info",
			"title": "Compute instance vm-1 is ready",
			"recipient": "user-019a7f3e-6b2d-7c1a-9e0f-1a2b3c4d5e6f"
		}`)

		event, legacyRecipients, err := notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(event.Recipients).To(BeEmpty())
		Expect(legacyRecipients).To(Equal([]string{"user-019a7f3e-6b2d-7c1a-9e0f-1a2b3c4d5e6f"}))
	})

	It("rejects a row carrying both the legacy and the current recipient keys", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000006")
		data := []byte(`{
			"type_name": "resource_ready",
			"severity": "info",
			"title": "Compute instance vm-1 is ready",
			"recipient": "alice",
			"recipients": ["bob"]
		}`)

		_, _, err := notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).To(MatchError(ContainSubstring("both recipient and recipients")))
	})

	It("rejects a row with an unsupported kind", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000004")
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:     "telemetry",
			TypeName: "usage",
			Title:    "Usage report",
		})
		Expect(err).ToNot(HaveOccurred())

		_, _, err = notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).To(MatchError(ContainSubstring("unsupported notification kind")))
	})

	It("maps an announcement row to an announcement event", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000007")
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:     notificationKindAnnouncement,
			TypeName: "maintenance",
			Severity: notificationSeverityWarning,
			Title:    "Maintenance",
			Announcement: &notificationOutboxAnnouncement{
				MasterID: "master-1",
				Scope:    "tenant",
			},
		})
		Expect(err).ToNot(HaveOccurred())

		event, legacyRecipients, err := notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(event.Kind).To(Equal(notificationKindAnnouncement))
		Expect(event.MatchSubscriptions).To(BeFalse())
		Expect(event.Recipients).To(BeEmpty())
		Expect(event.Announcement).To(Equal(&notificationOutboxAnnouncement{
			MasterID: "master-1",
			Scope:    "tenant",
		}))
		Expect(legacyRecipients).To(BeEmpty())
	})

	It("rejects an announcement row without the envelope", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000008")
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:     notificationKindAnnouncement,
			TypeName: "maintenance",
			Title:    "Maintenance",
		})
		Expect(err).ToNot(HaveOccurred())

		_, _, err = notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).To(MatchError(ContainSubstring("carries no announcement envelope")))
	})

	It("rejects an announcement row that requests subscription matching", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000009")
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:               notificationKindAnnouncement,
			TypeName:           "maintenance",
			Title:              "Maintenance",
			MatchSubscriptions: true,
			Announcement: &notificationOutboxAnnouncement{
				MasterID: "master-1",
				Scope:    "platform",
			},
		})
		Expect(err).ToNot(HaveOccurred())

		_, _, err = notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).To(MatchError(ContainSubstring("subscription matching for an announcement")))
	})

	It("rejects a non-announcement row carrying the announcement envelope", func() {
		id := uuid.MustParse("019a0000-0000-7000-8000-000000000010")
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:     notificationKindQuota,
			TypeName: "warning",
			Title:    "Quota warning",
			Announcement: &notificationOutboxAnnouncement{
				MasterID: "master-1",
				Scope:    "tenant",
			},
		})
		Expect(err).ToNot(HaveOccurred())

		_, _, err = notificationEventFromOutbox(notificationOutboxRow{
			id:        id,
			tenant:    "acme",
			data:      data,
			createdAt: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC),
		})
		Expect(err).To(MatchError(ContainSubstring("announcement envelope for kind")))
	})
})

var _ = Describe("notification outbox enqueue", func() {
	It("rejects an unsupported kind before inserting a row", func() {
		err := enqueueNotificationOutbox(ctx, testTenant, notificationOutboxPayload{
			Kind:     "telemetry",
			TypeName: "usage",
			Title:    "Usage report",
		})
		Expect(err).To(MatchError(ContainSubstring("unsupported notification kind")))

		var count int
		Expect(suiteTx.QueryRow(ctx,
			`select count(*) from notification_outbox where tenant = $1`, testTenant,
		).Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})

	It("accepts the announcement kind and stores its envelope", func() {
		err := enqueueNotificationOutbox(ctx, testTenant, notificationOutboxPayload{
			Kind:     notificationKindAnnouncement,
			TypeName: "maintenance",
			Severity: notificationSeverityInfo,
			Title:    "Maintenance",
			Announcement: &notificationOutboxAnnouncement{
				MasterID: "master-1",
				Scope:    "platform",
			},
		})
		Expect(err).ToNot(HaveOccurred())

		var data []byte
		Expect(suiteTx.QueryRow(ctx,
			`select data from notification_outbox where tenant = $1`, testTenant,
		).Scan(&data)).To(Succeed())
		var payload notificationOutboxPayload
		Expect(json.Unmarshal(data, &payload)).To(Succeed())
		Expect(payload.Kind).To(Equal(notificationKindAnnouncement))
		Expect(payload.Announcement).To(Equal(&notificationOutboxAnnouncement{
			MasterID: "master-1",
			Scope:    "platform",
		}))
	})
})

var _ = Describe("NotificationOutboxPublisher drain", func() {
	var (
		drainCtx  context.Context
		pool      *pgxpool.Pool
		sender    *fakeNotificationSender
		publisher *NotificationOutboxPublisher
		tenant    string
	)

	BeforeEach(func() {
		var err error
		drainCtx = context.Background()

		db, err := server.NewInstance().Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(db.Close)

		pool, err = db.Pool(drainCtx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(pool.Close)

		tenant = "notif-outbox-" + uuid.NewString()[:8]
		_, err = pool.Exec(drainCtx, `
			insert into tenants (id, name, tenant, creator, data)
			values ($1, $1, $1, 'system', '{}')
		`, tenant)
		Expect(err).ToNot(HaveOccurred())

		sender = &fakeNotificationSender{}
		notifPub, err := NewNotificationPublisher().
			SetLogger(slog.Default()).
			SetProducer(sender).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publisher, err = NewNotificationOutboxPublisher().
			SetLogger(slog.Default()).
			SetDatabasePool(pool).
			SetNotificationPublisher(notifPub).
			SetInterval(time.Hour).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	insertLifecycleRow := func() uuid.UUID {
		data, err := json.Marshal(notificationOutboxPayload{
			TypeName:           lifecycleTypeName(lifecycleLabelReady),
			Severity:           notificationSeverityInfo,
			Title:              "Compute instance vm-1 is ready",
			Recipients:         []string{"alice"},
			MatchSubscriptions: true,
			Details: map[string]string{
				"lifecycle": lifecycleLabelReady,
				"name":      "vm-1",
			},
			Resource: &NotificationResource{
				ComputeInstance: &NotificationLocalRef{ID: "ci-1"},
			},
		})
		Expect(err).ToNot(HaveOccurred())

		var id uuid.UUID
		err = pool.QueryRow(drainCtx, `
			insert into notification_outbox (tenant, data)
			values ($1, $2)
			returning id
		`, tenant, data).Scan(&id)
		Expect(err).ToNot(HaveOccurred())
		return id
	}

	countOutbox := func() int {
		var count int
		err := pool.QueryRow(drainCtx, `select count(*) from notification_outbox where tenant = $1`, tenant).
			Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		return count
	}

	It("deletes the row after a successful publish", func() {
		id := insertLifecycleRow()

		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(countOutbox()).To(BeZero())
		Expect(sender.messages).To(HaveLen(1))
		Expect(string(mustEncode(sender.messages[0].Key))).To(Equal(id.String()))
	})

	It("publishes the kind stored in the outbox payload", func() {
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:               notificationKindQuota,
			TypeName:           "warning",
			Severity:           notificationSeverityWarning,
			Title:              "Quota warning",
			MatchSubscriptions: true,
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = pool.Exec(drainCtx, `
			insert into notification_outbox (tenant, data) values ($1, $2)
		`, tenant, data)
		Expect(err).ToNot(HaveOccurred())

		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(sender.messages).To(HaveLen(1))
		var body notificationCloudEvent
		Expect(json.Unmarshal(mustEncode(sender.messages[0].Value), &body)).To(Succeed())
		Expect(body.Kind).To(Equal("quota"))
		Expect(body.Type).To(Equal("osac.notification.quota.warning"))
	})

	It("publishes an announcement row with its envelope and no subscription matching", func() {
		data, err := json.Marshal(notificationOutboxPayload{
			Kind:     notificationKindAnnouncement,
			TypeName: "maintenance",
			Severity: notificationSeverityInfo,
			Title:    "Maintenance",
			Announcement: &notificationOutboxAnnouncement{
				MasterID: "master-1",
				Scope:    "platform",
			},
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = pool.Exec(drainCtx, `
			insert into notification_outbox (tenant, data) values ($1, $2)
		`, tenant, data)
		Expect(err).ToNot(HaveOccurred())

		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(sender.messages).To(HaveLen(1))
		var body notificationCloudEvent
		Expect(json.Unmarshal(mustEncode(sender.messages[0].Value), &body)).To(Succeed())
		Expect(body.Kind).To(Equal("announcement"))
		Expect(body.Type).To(Equal("osac.notification.announcement.maintenance"))
		Expect(body.MatchSubscriptions).To(BeFalse())
		Expect(body.Data.Recipients).To(BeEmpty())
		Expect(body.Data.Announcement).To(Equal(&notificationOutboxAnnouncement{
			MasterID: "master-1",
			Scope:    "platform",
		}))
	})

	It("publishes legacy rows without a kind as event", func() {
		data, err := json.Marshal(notificationOutboxPayload{
			TypeName: "resource_ready",
			Severity: notificationSeverityInfo,
			Title:    "Compute instance vm-1 is ready",
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = pool.Exec(drainCtx, `
			insert into notification_outbox (tenant, data) values ($1, $2)
		`, tenant, data)
		Expect(err).ToNot(HaveOccurred())

		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(sender.messages).To(HaveLen(1))
		var body notificationCloudEvent
		Expect(json.Unmarshal(mustEncode(sender.messages[0].Value), &body)).To(Succeed())
		Expect(body.Kind).To(Equal("event"))
		Expect(body.Type).To(Equal("osac.notification.event.resource_ready"))
	})

	It("publishes a legacy single-recipient row to its recipient", func() {
		// Rows the previous writer wrote carry one recipient under the
		// "recipient" key; the drain still delivers it.
		_, err := pool.Exec(drainCtx, `
			insert into notification_outbox (tenant, data)
			values ($1, '{"type_name":"resource_ready","severity":"info","title":"Compute instance vm-1 is ready","recipient":"alice","match_subscriptions":true}')
		`, tenant)
		Expect(err).ToNot(HaveOccurred())

		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(sender.messages).To(HaveLen(1))
		var body notificationCloudEvent
		Expect(json.Unmarshal(mustEncode(sender.messages[0].Value), &body)).To(Succeed())
		Expect(body.Data.Recipients).To(Equal([]NotificationRecipient{{Type: "user", ID: "alice"}}))
	})

	It("retains the row when Kafka publish fails so a later drain can retry", func() {
		id := insertLifecycleRow()
		sender.err = errors.New("broker unavailable")

		err := publisher.Drain(drainCtx)
		Expect(err).To(HaveOccurred())
		Expect(countOutbox()).To(Equal(1))
		Expect(sender.messages).To(HaveLen(1))

		var remaining uuid.UUID
		Expect(pool.QueryRow(drainCtx, `
			select id from notification_outbox where tenant = $1
		`, tenant).Scan(&remaining)).To(Succeed())
		Expect(remaining).To(Equal(id))

		sender.err = nil
		sender.messages = nil
		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(countOutbox()).To(BeZero())
		Expect(sender.messages).To(HaveLen(1))
	})

	It("drops an invalid row and still publishes a later valid row in the same drain", func() {
		_, err := pool.Exec(drainCtx, `
			insert into notification_outbox (tenant, data)
			values ($1, '{"title":"missing type"}')
		`, tenant)
		Expect(err).ToNot(HaveOccurred())
		validID := insertLifecycleRow()

		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(countOutbox()).To(BeZero())
		Expect(sender.messages).To(HaveLen(1))
		Expect(string(mustEncode(sender.messages[0].Key))).To(Equal(validID.String()))
	})

	It("drops an unsupported-kind row and still publishes a later valid row", func() {
		badData, err := json.Marshal(notificationOutboxPayload{
			Kind:     "telemetry",
			TypeName: "usage",
			Title:    "Usage report",
		})
		Expect(err).ToNot(HaveOccurred())
		_, err = pool.Exec(drainCtx, `
			insert into notification_outbox (tenant, data) values ($1, $2)
		`, tenant, badData)
		Expect(err).ToNot(HaveOccurred())
		validID := insertLifecycleRow()

		Expect(publisher.Drain(drainCtx)).To(Succeed())
		Expect(countOutbox()).To(BeZero())
		Expect(sender.messages).To(HaveLen(1))
		Expect(string(mustEncode(sender.messages[0].Key))).To(Equal(validID.String()))
	})

	It("keeps a failed publish for retry without rolling back later successes in the same drain", func() {
		tenantA := "notif-outbox-a-" + uuid.NewString()[:8]
		tenantB := "notif-outbox-b-" + uuid.NewString()[:8]
		for _, name := range []string{tenantA, tenantB} {
			_, err := pool.Exec(drainCtx, `
				insert into tenants (id, name, tenant, creator, data)
				values ($1, $1, $1, 'system', '{}')
			`, name)
			Expect(err).ToNot(HaveOccurred())
		}

		insertForTenant := func(name string) uuid.UUID {
			data, err := json.Marshal(notificationOutboxPayload{
				TypeName:           lifecycleTypeName(lifecycleLabelReady),
				Severity:           notificationSeverityInfo,
				Title:              "Compute instance vm-1 is ready",
				Recipients:         []string{"alice"},
				MatchSubscriptions: true,
			})
			Expect(err).ToNot(HaveOccurred())
			var id uuid.UUID
			err = pool.QueryRow(drainCtx, `
				insert into notification_outbox (tenant, data)
				values ($1, $2)
				returning id
			`, name, data).Scan(&id)
			Expect(err).ToNot(HaveOccurred())
			return id
		}
		idA := insertForTenant(tenantA)
		idB := insertForTenant(tenantB)

		sender.err = errors.New("topic rejected")
		sender.errForTopic = DefaultNotificationTopicPrefix + tenantA

		err := publisher.Drain(drainCtx)
		Expect(err).To(HaveOccurred())

		var remainingA, remainingB int
		Expect(pool.QueryRow(drainCtx,
			`select count(*) from notification_outbox where tenant = $1`, tenantA,
		).Scan(&remainingA)).To(Succeed())
		Expect(pool.QueryRow(drainCtx,
			`select count(*) from notification_outbox where tenant = $1`, tenantB,
		).Scan(&remainingB)).To(Succeed())
		Expect(remainingA).To(Equal(1))
		Expect(remainingB).To(BeZero())

		Expect(sender.messages).To(HaveLen(2))
		Expect(string(mustEncode(sender.messages[0].Key))).To(Equal(idA.String()))
		Expect(string(mustEncode(sender.messages[1].Key))).To(Equal(idB.String()))
	})
})

func mustEncode(encoder interface{ Encode() ([]byte, error) }) []byte {
	value, err := encoder.Encode()
	Expect(err).ToNot(HaveOccurred())
	return value
}
