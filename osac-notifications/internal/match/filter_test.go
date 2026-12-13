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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
)

var _ = Describe("EvalFilter", func() {
	It("matches kind and severity on Notification this", func() {
		ok, err := EvalFilter(context.Background(),
			`this.spec.kind == NOTIFICATION_KIND_EVENT && this.spec.severity in [NOTIFICATION_SEVERITY_WARNING, NOTIFICATION_SEVERITY_CRITICAL]`,
			&cevent.Accepted{
				Kind: "event", Severity: "warning", Type: "osac.notification.event.quota",
				Tenant: "acme", Data: cevent.Data{Title: "Quota"},
			})
		Expect(err).ToNot(HaveOccurred())
		Expect(ok).To(BeTrue())
	})

	It("rejects non-matching filters", func() {
		ok, err := EvalFilter(context.Background(),
			`this.spec.severity == NOTIFICATION_SEVERITY_CRITICAL`,
			&cevent.Accepted{
				Kind: "event", Severity: "info", Type: "osac.notification.event.x",
				Tenant: "acme", Data: cevent.Data{Title: "t"},
			})
		Expect(err).ToNot(HaveOccurred())
		Expect(ok).To(BeFalse())
	})

	It("matches CloudEvent details via this.spec.details", func() {
		ok, err := EvalFilter(context.Background(),
			`this.spec.details["dimension"] == "storage.slow.gib"`,
			&cevent.Accepted{
				Kind: "event", Severity: "warning", Type: "osac.notification.event.quota_warning",
				Tenant: "acme",
				Data: cevent.Data{
					Title:   "Quota",
					Details: map[string]any{"dimension": "storage.slow.gib"},
				},
			})
		Expect(err).ToNot(HaveOccurred())
		Expect(ok).To(BeTrue())
	})

	It("maps producer kinds to EVENT and filters via type prefix", func() {
		ok, err := EvalFilter(context.Background(),
			`this.spec.kind == NOTIFICATION_KIND_EVENT && this.spec.type.startsWith("osac.notification.quota.")`,
			&cevent.Accepted{
				Kind: "quota", Severity: "warning", Type: "osac.notification.quota.threshold",
				Tenant: "acme", Data: cevent.Data{Title: "Quota"},
			})
		Expect(err).ToNot(HaveOccurred())
		Expect(ok).To(BeTrue())
	})

	It("returns error for invalid CEL", func() {
		_, err := EvalFilter(context.Background(), `this.spec.kind ===`, &cevent.Accepted{
			Kind: "event", Severity: "info",
		})
		Expect(err).To(HaveOccurred())
	})
})
