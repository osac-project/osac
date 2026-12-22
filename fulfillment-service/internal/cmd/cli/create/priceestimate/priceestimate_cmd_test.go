/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package priceestimate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const validRequest = "tenant_id: tenant-a\nconfiguration:\n  project: demo\n"

func currentEstimate() *publicv1.PriceEstimate {
	return publicv1.PriceEstimate_builder{
		CurrencyCode: "USD",
		Components: []*publicv1.PriceEstimateComponent{
			publicv1.PriceEstimateComponent_builder{
				Service: "compute_instance", Description: "small", RateAmount: "0.000123", RateUnit: "second",
				HourlyAmount: "0.4428", MonthlyAmount: "323.244",
			}.Build(),
		},
		HourlyAmount: "0.4428", MonthlyAmount: "323.244",
		Status: publicv1.PriceEstimateStatus_PRICE_ESTIMATE_STATUS_CURRENT,
	}.Build()
}

func renderedEstimate(format string) string {
	buffer := &bytes.Buffer{}
	console, err := terminal.NewConsole().SetLogger(logger).SetStdout(buffer).SetColorEnabled(false).Build()
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	ExpectWithOffset(1, render(ctx, console, format, currentEstimate())).To(Succeed())
	return buffer.String()
}

var _ = Describe("estimate output", func() {
	DescribeTable("matches golden output", func(format, golden string) {
		actual := renderedEstimate(format)
		path := filepath.Join("testdata", golden)
		if os.Getenv("UPDATE_GOLDEN") != "" {
			Expect(os.WriteFile(path, []byte(actual), 0o644)).To(Succeed())
		}
		want, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(actual).To(Equal(string(want)))
	},
		Entry("human table", "table", "current.table.golden"),
		Entry("JSON", "json", "current.json.golden"),
		Entry("YAML", "yaml", "current.yaml.golden"),
	)

	It("rejects unsupported output formats", func() {
		buffer := &bytes.Buffer{}
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(buffer).Build()
		Expect(err).NotTo(HaveOccurred())
		Expect(render(ctx, console, "xml", currentEstimate())).To(MatchError(ContainSubstring("unknown output format")))
	})
})

var _ = Describe("estimate command", func() {
	It("accepts a request file and output format flags", func() {
		command := Cmd()
		Expect(command.Flags().Lookup("filename")).NotTo(BeNil())
		Expect(command.Flags().Lookup("output")).NotTo(BeNil())
	})

	It("reads a valid request from stdin", func() {
		command := Cmd()
		command.SetIn(strings.NewReader(validRequest))
		request, err := readRequest(command, "-")
		Expect(err).NotTo(HaveOccurred())
		Expect(request.GetTenantId()).To(Equal("tenant-a"))
		Expect(request.HasConfiguration()).To(BeTrue())
		Expect(request.GetConfiguration().GetProject()).To(Equal("demo"))
	})

	DescribeTable("preserves additional disk list presence", func(disks string, present bool) {
		command := Cmd()
		command.SetIn(strings.NewReader("tenant_id: tenant-a\nconfiguration:\n  compute_instance:\n    catalog_item:\n      name: offer\n" + disks))
		request, err := readRequest(command, "-")
		Expect(err).NotTo(HaveOccurred())
		selection := request.GetConfiguration().GetComputeInstance()
		Expect(selection.HasAdditionalDisks()).To(Equal(present))
		if present {
			Expect(selection.GetAdditionalDisks().GetItems()).To(BeEmpty())
		}
	},
		Entry("omitted uses the catalog default", "", false),
		Entry("explicit empty list opts out of the default", "    additional_disks:\n      items: []\n", true),
	)

	It("reads a valid request from a file", func() {
		path := filepath.Join(GinkgoT().TempDir(), "estimate.yaml")
		Expect(os.WriteFile(path, []byte(validRequest), 0o600)).To(Succeed())
		request, err := readRequest(Cmd(), path)
		Expect(err).NotTo(HaveOccurred())
		Expect(request.GetConfiguration().GetProject()).To(Equal("demo"))
	})

	It("rejects a missing request file", func() {
		path := filepath.Join(GinkgoT().TempDir(), "missing.yaml")
		_, err := readRequest(Cmd(), path)
		Expect(err).To(MatchError(ContainSubstring("failed to open")))
	})

	DescribeTable("rejects invalid requests from stdin", func(input, message string) {
		command := Cmd()
		command.SetIn(strings.NewReader(input))
		_, err := readRequest(command, "-")
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("malformed YAML", "configuration: [", "failed to parse"),
		Entry("unknown field", "configuration:\n  project: demo\nunknown: value\n", "failed to decode"),
		Entry("wrong field type", "tenant_id: 42\nconfiguration:\n  project: demo\n", "failed to decode"),
		Entry("missing configuration", "tenant_id: tenant-a\n", "configuration is required"),
	)
})
