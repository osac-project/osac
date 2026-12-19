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

// The currency rule is shared by every caller that normalizes or validates a provider-supplied currency, so it is
// pinned once here: three ASCII letters become an uppercase code, and every other shape becomes empty rather than a
// guess or a default.
var _ = Describe("Currency codes", func() {
	DescribeTable("CurrencyCode",
		func(code, expected string) {
			Expect(billing.CurrencyCode(code)).To(Equal(expected))
		},
		Entry("uppercase code", "USD", "USD"),
		Entry("lowercase code", "usd", "USD"),
		Entry("mixed case code", "eUr", "EUR"),
		Entry("empty", "", ""),
		Entry("two letters", "US", ""),
		Entry("four letters", "USDX", ""),
		Entry("a digit", "US1", ""),
		Entry("a space", " US", ""),
		Entry("the documented currency name", "United States Dollar", ""),
	)
})
