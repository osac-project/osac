/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package billing_test

import (
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
)

// The SpendStatus derivations pin the contract between the adapter boundary and the servers: a computed
// percentage is marked by being computed on demand, and the eligibility signal never turns an unanswered
// question into available credit.
var _ = Describe("SpendStatus derivations", func() {
	DescribeTable("DerivePercentage",
		func(status billing.SpendStatus, expected string, ok bool) {
			percentage, computed := status.DerivePercentage()
			if !ok {
				Expect(computed).To(BeFalse())
				return
			}
			Expect(computed).To(BeTrue())
			Expect(percentage).To(Equal(expected))
		},
		Entry("half of the ceiling", billing.SpendStatus{
			Balance:  billing.SpendAmount{Amount: "50", Currency: "USD"},
			Ceiling:  billing.SpendAmount{Amount: "100", Currency: "USD"},
		}, "50", true),
		Entry("rounds a repeating quotient to two decimals", billing.SpendStatus{
			Balance:  billing.SpendAmount{Amount: "30", Currency: "USD"},
			Ceiling:  billing.SpendAmount{Amount: "70", Currency: "USD"},
		}, "42.86", true),
		Entry("decimal amounts as received", billing.SpendStatus{
			Balance:  billing.SpendAmount{Amount: "12.505", Currency: "USD"},
			Ceiling:  billing.SpendAmount{Amount: "25.01", Currency: "USD"},
		}, "50", true),
		Entry("a depleted wallet is zero percent", billing.SpendStatus{
			Balance:  billing.SpendAmount{Amount: "0", Currency: "USD"},
			Ceiling:  billing.SpendAmount{Amount: "100", Currency: "USD"},
		}, "0", true),
		Entry("no ceiling", billing.SpendStatus{
			Balance: billing.SpendAmount{Amount: "50", Currency: "USD"},
		}, "", false),
		Entry("no balance", billing.SpendStatus{
			Ceiling: billing.SpendAmount{Amount: "100", Currency: "USD"},
		}, "", false),
		Entry("a zero ceiling", billing.SpendStatus{
			Balance:  billing.SpendAmount{Amount: "50", Currency: "USD"},
			Ceiling:  billing.SpendAmount{Amount: "0", Currency: "USD"},
		}, "", false),
		Entry("a ceiling in another currency", billing.SpendStatus{
			Balance:  billing.SpendAmount{Amount: "50", Currency: "USD"},
			Ceiling:  billing.SpendAmount{Amount: "100", Currency: "EUR"},
		}, "", false),
		Entry("an unparsable amount", billing.SpendStatus{
			Balance:  billing.SpendAmount{Amount: "fifty", Currency: "USD"},
			Ceiling:  billing.SpendAmount{Amount: "100", Currency: "USD"},
		}, "", false),
	)

	DescribeTable("Eligibility",
		func(state billing.SpendState, expected billing.SpendEligibility) {
			status := billing.SpendStatus{State: state}
			Expect(status.Eligibility()).To(Equal(expected))
		},
		Entry("funded", billing.SpendStateFunded, billing.SpendEligibilityEligible),
		Entry("low", billing.SpendStateLow, billing.SpendEligibilityEligible),
		Entry("depleted", billing.SpendStateDepleted, billing.SpendEligibilityNotEligible),
		Entry("unknown", billing.SpendStateUnknown, billing.SpendEligibilityUnknown),
	)
})
