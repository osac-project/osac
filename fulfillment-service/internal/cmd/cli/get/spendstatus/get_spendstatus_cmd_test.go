/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package spendstatus

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/get/statusdisplay"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("render", func() {
	funded := func() *publicv1.SpendStatus {
		return publicv1.SpendStatus_builder{
			Scope:                     publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT,
			Tenant:                    "customer",
			FundingMode:               publicv1.SpendFundingMode_SPEND_FUNDING_MODE_PREPAID_WALLET,
			Balance:                   publicv1.SpendAmount_builder{Amount: "250.00", Currency: "USD"}.Build(),
			Ceiling:                   publicv1.SpendAmount_builder{Amount: "1000.00", Currency: "USD"}.Build(),
			RemainingPercentage:       "25.00",
			RemainingPercentageSource: publicv1.SpendValueSource_SPEND_VALUE_SOURCE_PROVIDER,
			State:                     publicv1.SpendState_SPEND_STATE_FUNDED,
			ProvisioningEligibility:   publicv1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE,
			RetrievedAt:               timestamppb.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
			Staleness:                 durationpb.New(1500 * time.Millisecond),
		}.Build()
	}
	unknown := func() *publicv1.SpendStatus {
		return publicv1.SpendStatus_builder{
			Scope:                   publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT,
			Tenant:                  "customer",
			State:                   publicv1.SpendState_SPEND_STATE_UNKNOWN,
			UnknownReason:           publicv1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NOT_CONFIGURED,
			ProvisioningEligibility: publicv1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN,
		}.Build()
	}
	run := func(format string, status proto.Message) string {
		buffer := &bytes.Buffer{}
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(buffer).Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(render(ctx, console, format, status)).To(Succeed())
		return buffer.String()
	}

	It("renders a readable table without enum prefixes", func() {
		output := run(statusdisplay.FormatTable, funded())
		Expect(output).To(MatchRegexp(
			`(?m)^customer\s+PREPAID_WALLET\s+250\.00 USD\s+25\.00\s+FUNDED\s+ELIGIBLE\s+2026-01-02T03:04:05Z\s+1\.5s$`,
		))
		Expect(output).ToNot(ContainSubstring("SPEND_"))
	})

	It("shows the reason of an unknown state and never a zero or a funded state", func() {
		output := run(statusdisplay.FormatTable, unknown())
		Expect(output).To(MatchRegexp(`(?m)^customer\s+-\s+-\s+-\s+UNKNOWN\(NOT_CONFIGURED\)\s+UNKNOWN\s+-\s+-$`))
		Expect(output).ToNot(ContainSubstring("FUNDED"))
		Expect(output).ToNot(ContainSubstring("0.00"))
	})

	It("marks a percentage that OSAC derived", func() {
		status := funded()
		status.SetRemainingPercentageSource(publicv1.SpendValueSource_SPEND_VALUE_SOURCE_DERIVED)
		Expect(run(statusdisplay.FormatTable, status)).To(ContainSubstring("25.00 (derived)"))
	})

	It("renders the private type with the same columns as the public type", func() {
		private := privatev1.SpendStatus_builder{
			Scope:                     privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT,
			Tenant:                    "customer",
			FundingMode:               privatev1.SpendFundingMode_SPEND_FUNDING_MODE_PREPAID_WALLET,
			Balance:                   privatev1.SpendAmount_builder{Amount: "250.00", Currency: "USD"}.Build(),
			Ceiling:                   privatev1.SpendAmount_builder{Amount: "1000.00", Currency: "USD"}.Build(),
			RemainingPercentage:       "25.00",
			RemainingPercentageSource: privatev1.SpendValueSource_SPEND_VALUE_SOURCE_PROVIDER,
			State:                     privatev1.SpendState_SPEND_STATE_FUNDED,
			ProvisioningEligibility:   privatev1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE,
			RetrievedAt:               timestamppb.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
			Staleness:                 durationpb.New(1500 * time.Millisecond),
		}.Build()
		Expect(run(statusdisplay.FormatTable, private)).To(Equal(run(statusdisplay.FormatTable, funded())))
	})

	It("renders JSON with the API field names", func() {
		var value map[string]any
		Expect(json.Unmarshal([]byte(run(statusdisplay.FormatJson, funded())), &value)).To(Succeed())
		Expect(value).To(HaveKeyWithValue("funding_mode", "SPEND_FUNDING_MODE_PREPAID_WALLET"))
		Expect(value).To(HaveKeyWithValue("remaining_percentage", "25.00"))
		Expect(value).To(HaveKeyWithValue("@type", "type.googleapis.com/osac.public.v1.SpendStatus"))
		Expect(value).NotTo(HaveKey("FundingMode"))
	})

	It("renders a private status with the private type URL", func() {
		output := run(statusdisplay.FormatJson, privatev1.SpendStatus_builder{
			Tenant: "customer",
			State:  privatev1.SpendState_SPEND_STATE_UNKNOWN,
		}.Build())
		Expect(output).To(ContainSubstring("type.googleapis.com/osac.private.v1.SpendStatus"))
	})

	It("renders YAML with the API field names", func() {
		output := run(statusdisplay.FormatYaml, funded())
		Expect(output).To(ContainSubstring("funding_mode: SPEND_FUNDING_MODE_PREPAID_WALLET"))
		Expect(output).To(MatchRegexp(`remaining_percentage: "?25\.00"?`))
	})

	// Golden files live in testdata/. Regenerate with UPDATE_GOLDEN=1 and review the diff.
	DescribeTable("matches the golden output",
		func(format string, status func() *publicv1.SpendStatus, name string) {
			output := run(format, status())
			path := filepath.Join("testdata", name)
			if os.Getenv("UPDATE_GOLDEN") != "" {
				Expect(os.WriteFile(path, []byte(output), 0o644)).To(Succeed())
			}
			expected, err := os.ReadFile(path)
			Expect(err).ToNot(HaveOccurred())
			Expect(output).To(Equal(string(expected)))
		},
		Entry("table, funded", statusdisplay.FormatTable, funded, "funded.table.golden"),
		Entry("table, unknown", statusdisplay.FormatTable, unknown, "unknown.table.golden"),
		Entry("json, funded", statusdisplay.FormatJson, funded, "funded.json.golden"),
		Entry("json, unknown", statusdisplay.FormatJson, unknown, "unknown.json.golden"),
	)
})
