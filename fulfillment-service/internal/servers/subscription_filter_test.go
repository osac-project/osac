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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("validateSubscriptionFilter", func() {
	DescribeTable("accepts Notification this filters",
		func(filter string) {
			Expect(validateSubscriptionFilter(filter)).To(Succeed())
		},
		Entry("kind and severity",
			`this.spec.kind == NOTIFICATION_KIND_EVENT && this.spec.severity == NOTIFICATION_SEVERITY_WARNING`),
		Entry("title", `this.spec.title == "warning"`),
		Entry("type equality", `this.spec.type == "osac.notification.event.quota"`),
		Entry("type prefix", `this.spec.type.startsWith("osac.notification.quota.")`),
		Entry("details map", `this.spec.details["dimension"] == "storage.slow.gib"`),
	)

	DescribeTable("rejects invalid filters",
		func(filter string) {
			Expect(validateSubscriptionFilter(filter)).ToNot(Succeed())
		},
		Entry("empty", ""),
		Entry("syntax error", "this.spec.kind =="),
		Entry("non-bool", "this.spec.kind"),
		Entry("legacy event map", `event.kind == "event"`),
		Entry("oversized", strings.Repeat("a", subscriptionMaxFilterLength+1)),
		Entry("comprehension", `[1, 2, 3].all(x, true)`),
	)
})
