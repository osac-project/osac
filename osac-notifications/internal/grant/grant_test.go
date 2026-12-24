/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package grant_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
)

var _ = Describe("Grant map", func() {
	DescribeTable("DefaultMap grants",
		func(source, kind string) {
			Expect(grant.DefaultMap.Allows(source, kind)).To(BeTrue())
			Expect(grant.DefaultMap.Check(source, kind)).To(Succeed())
		},
		Entry("fulfillment may publish event", "osac-fulfillment", cevent.KindEvent),
		Entry("fulfillment may publish quota", "osac-fulfillment", cevent.KindQuota),
		Entry("billing may publish billing", "osac-billing", cevent.KindBilling),
	)

	DescribeTable("DefaultMap refuses",
		func(source, kind string) {
			Expect(grant.DefaultMap.Allows(source, kind)).To(BeFalse())
			Expect(grant.DefaultMap.Check(source, kind)).To(MatchError(
				ContainSubstring("is not allowed to publish kind")))
		},
		Entry("fulfillment may not publish billing", "osac-fulfillment", cevent.KindBilling),
		Entry("fulfillment may not publish announcement", "osac-fulfillment", cevent.KindAnnouncement),
		Entry("billing may not publish quota", "osac-billing", cevent.KindQuota),
		Entry("metering has no grant", "osac-metering", cevent.KindEvent),
		Entry("unknown sources have no grant", "osac-nobody", cevent.KindEvent),
	)
})
