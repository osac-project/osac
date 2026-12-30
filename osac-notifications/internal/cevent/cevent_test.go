/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cevent_test

import (
	"encoding/json"
	"maps"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
)

func validBody(overrides map[string]any) []byte {
	base := map[string]any{
		"specversion":     "1.0",
		"id":              "fulfillment-ci-1",
		"source":          "osac-fulfillment",
		"type":            "osac.notification.event.resource_created",
		"time":            "2026-11-07T18:05:00Z",
		"datacontenttype": "application/json",
		"osactenant":      "acme",
		"kind":            "event",
		"severity":        "info",
		"data": map[string]any{
			"title": "Compute instance ready",
			"recipients": []map[string]any{
				{"type": "user", "id": "user-123"},
				{"type": "group", "id": "g1"},
				{"type": "user", "id": "user-123"},
				{"type": "USER", "id": "user-456"},
			},
		},
	}
	maps.Copy(base, overrides)
	body, err := json.Marshal(base)
	Expect(err).ToNot(HaveOccurred())
	return body
}

var _ = Describe("CloudEvent validation", func() {
	It("accepts a valid fulfillment event", func() {
		accepted, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(nil), grant.DefaultMap)
		Expect(err).ToNot(HaveOccurred())
		Expect(accepted.Tenant).To(Equal("acme"))
		Expect(accepted.Kind).To(Equal("event"))
		Expect(cevent.UserRecipientIDs(accepted.Data.Recipients)).To(Equal([]string{"user-123", "user-456"}))
	})

	It("rejects announcement kind", func() {
		_, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"kind": "announcement",
			"type": "osac.notification.announcement.maintenance",
		}), grant.DefaultMap)
		Expect(err).To(MatchError(ContainSubstring("announcement")))
	})

	It("rejects oversized id and source", func() {
		_, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"id": strings.Repeat("a", cevent.MaxIDLen+1),
		}), grant.DefaultMap)
		Expect(err).To(MatchError(ContainSubstring("id exceeds")))

		_, err = cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"source": strings.Repeat("s", cevent.MaxSourceLen+1),
		}), grant.DefaultMap)
		Expect(err).To(MatchError(ContainSubstring("source exceeds")))
	})

	It("rejects osactenant / topic mismatch", func() {
		_, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"osactenant": "other",
		}), grant.DefaultMap)
		Expect(err).To(MatchError(ContainSubstring("does not match")))
	})

	It("rejects disallowed source/kind", func() {
		_, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"source": "osac-metering",
			"kind":   "meter",
			"type":   "osac.notification.meter.usage",
		}), grant.DefaultMap)
		Expect(err).To(HaveOccurred())
	})

	It("rejects DLQ topics", func() {
		Expect(cevent.TopicMatches(cevent.DefaultTopicPrefix, "osac.notifications.dlq.acme")).To(BeFalse())
		Expect(cevent.TopicMatches(cevent.DefaultTopicPrefix, "osac.notifications.acme")).To(BeTrue())
	})

	It("validates the topic prefix shape", func() {
		Expect(cevent.ValidateTopicPrefix("")).To(MatchError("topic prefix is mandatory"))
		Expect(cevent.ValidateTopicPrefix("osac.notifications")).To(MatchError(ContainSubstring("must end with a dot")))
		Expect(cevent.ValidateTopicPrefix("osac.notifications.")).To(Succeed())
	})

	It("matches topics under a custom prefix without package state", func() {
		const customPrefix = "custom.notifications."
		Expect(cevent.TopicMatches(customPrefix, "custom.notifications.acme")).To(BeTrue())
		Expect(cevent.TopicMatches(customPrefix, "custom.notifications.dlq.acme")).To(BeFalse())
		Expect(cevent.TopicMatches(customPrefix, "osac.notifications.acme")).To(BeFalse())
		tenant, err := cevent.TenantFromTopic(customPrefix, "custom.notifications.acme")
		Expect(err).ToNot(HaveOccurred())
		Expect(tenant).To(Equal("acme"))
	})

	It("parses osacmatchsubscriptions", func() {
		accepted, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"osacmatchsubscriptions": "false",
		}), grant.DefaultMap)
		Expect(err).ToNot(HaveOccurred())
		Expect(accepted.MatchSubs).To(BeFalse())

		accepted, err = cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"osacmatchsubscriptions": "tru",
		}), grant.DefaultMap)
		Expect(err).ToNot(HaveOccurred())
		Expect(accepted.MatchSubs).To(BeFalse())
	})

	It("rejects events with no USER recipients", func() {
		_, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", validBody(map[string]any{
			"data": map[string]any{
				"title": "Ready",
				"recipients": []map[string]any{
					{"type": "group", "id": "g1"},
				},
			},
		}), grant.DefaultMap)
		Expect(err).To(MatchError(ContainSubstring("at least one recipient")))
	})

	It("preserves valid string data_base64 through Parse", func() {
		// {"title":"Ready","recipients":[{"type":"user","id":"u1"}]}
		const encoded = "eyJ0aXRsZSI6IlJlYWR5IiwicmVjaXBpZW50cyI6W3sidHlwZSI6InVzZXIiLCJpZCI6InUxIn1dfQ=="
		body := []byte(`{
			"specversion":"1.0",
			"id":"evt-1",
			"source":"osac-fulfillment",
			"type":"osac.notification.event.resource_created",
			"time":"2026-11-07T18:05:00Z",
			"osactenant":"acme",
			"kind":"event",
			"severity":"info",
			"data_base64":"` + encoded + `"
		}`)
		event, err := cevent.Parse(body)
		Expect(err).ToNot(HaveOccurred())
		Expect(event.ID()).To(Equal("evt-1"))
	})

	It("rejects payloads containing NUL bytes", func() {
		body := validBody(nil)
		body = append(body[:len(body)/2], append([]byte{0}, body[len(body)/2:]...)...)
		_, err := cevent.Validate(cevent.DefaultTopicPrefix, "osac.notifications.acme", body, grant.DefaultMap)
		Expect(err).To(MatchError(ContainSubstring("NUL byte")))
	})
})
