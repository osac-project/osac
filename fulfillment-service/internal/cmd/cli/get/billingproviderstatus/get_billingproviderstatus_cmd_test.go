/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package billingproviderstatus

import (
	"bytes"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("render", func() {
	available := func() *privatev1.BillingProviderStatus {
		return privatev1.BillingProviderStatus_builder{
			State:       privatev1.BillingProviderState_BILLING_PROVIDER_STATE_AVAILABLE,
			ProviderKey: "m360",
			SupportedCapabilities: []privatev1.BillingProviderCapability{
				privatev1.BillingProviderCapability_BILLING_PROVIDER_CAPABILITY_PRICING,
			},
			LastSuccessfulCheck: timestamppb.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
			UsageDeliveryState:  privatev1.BillingUsageDeliveryState_BILLING_USAGE_DELIVERY_STATE_UNKNOWN,
		}.Build()
	}
	notConfigured := func() *privatev1.BillingProviderStatus {
		return privatev1.BillingProviderStatus_builder{
			State:              privatev1.BillingProviderState_BILLING_PROVIDER_STATE_NOT_CONFIGURED,
			UsageDeliveryState: privatev1.BillingUsageDeliveryState_BILLING_USAGE_DELIVERY_STATE_UNKNOWN,
		}.Build()
	}
	run := func(format string, status *privatev1.BillingProviderStatus) string {
		buffer := &bytes.Buffer{}
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(buffer).Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(render(ctx, console, format, status)).To(Succeed())
		return buffer.String()
	}

	It("renders a readable table without enum prefixes", func() {
		output := run("table", available())
		Expect(output).To(MatchRegexp(`(?m)^AVAILABLE\s+m360\s+-\s+PRICING\s+2026-01-02T03:04:05Z\s+UNKNOWN$`))
		Expect(output).ToNot(ContainSubstring("BILLING_"))
	})

	It("shows dashes for what a disabled deployment does not have", func() {
		output := run("table", notConfigured())
		Expect(output).To(MatchRegexp(`(?m)^NOT_CONFIGURED\s+-\s+-\s+-\s+-\s+UNKNOWN$`))
	})

	It("shows a dash for an enumeration value the server left unset", func() {
		output := run("table", &privatev1.BillingProviderStatus{})
		Expect(output).To(MatchRegexp(`(?m)^-\s+-\s+-\s+-\s+-\s+-$`))
		Expect(output).NotTo(ContainSubstring("UNSPECIFIED"))
	})

	It("renders JSON with the API field names and omits an absent last check", func() {
		output := run("json", notConfigured())
		Expect(output).To(MatchJSON(`{
			"@type": "type.googleapis.com/osac.private.v1.BillingProviderStatus",
			"state": "BILLING_PROVIDER_STATE_NOT_CONFIGURED",
			"usage_delivery_state": "BILLING_USAGE_DELIVERY_STATE_UNKNOWN"
		}`))
	})

	It("renders YAML with the API field names", func() {
		output := run("yaml", available())
		Expect(output).To(ContainSubstring("provider_key: m360"))
		Expect(output).To(ContainSubstring("last_successful_check:"))
	})

	// Golden files live in testdata/. Regenerate with UPDATE_GOLDEN=1 and review the diff.
	DescribeTable("matches the golden output",
		func(format string, status func() *privatev1.BillingProviderStatus, name string) {
			output := run(format, status())
			path := filepath.Join("testdata", name)
			if os.Getenv("UPDATE_GOLDEN") != "" {
				Expect(os.WriteFile(path, []byte(output), 0o644)).To(Succeed())
			}
			expected, err := os.ReadFile(path)
			Expect(err).ToNot(HaveOccurred())
			Expect(output).To(Equal(string(expected)))
		},
		Entry("table, available", "table", available, "available.table.golden"),
		Entry("table, not configured", "table", notConfigured, "not_configured.table.golden"),
		Entry("json, available", "json", available, "available.json.golden"),
		Entry("json, not configured", "json", notConfigured, "not_configured.json.golden"),
	)
})
