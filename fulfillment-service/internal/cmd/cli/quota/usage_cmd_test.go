/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package quota

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("quota usage", func() {
	It("should register under quota", func() {
		parent := Cmd()
		var names []string
		for _, sub := range parent.Commands() {
			names = append(names, sub.Name())
		}
		Expect(names).To(ContainElement("usage"))
	})

	It("should build tenant usage rows from the report", func() {
		report := publicv1.QuotaUsageReport_builder{
			Dimensions: []*publicv1.QuotaUsageDimension{
				publicv1.QuotaUsageDimension_builder{
					Dimension: "storage.gib",
					Limit:     100,
					Usage:     5,
				}.Build(),
				publicv1.QuotaUsageDimension_builder{
					Dimension: "compute.vcpus",
					Limit:     20,
					Usage:     2,
				}.Build(),
			},
		}.Build()
		rows := quotaUsageRows(report, "")
		Expect(rows).To(HaveLen(2))
		Expect(rows[0].dimension).To(Equal("compute.vcpus"))
		Expect(rows[0].usage).To(Equal(int64(2)))
		Expect(rows[0].limit).To(Equal(int64(20)))
	})

	It("should render a usage table", func() {
		buffer := &bytes.Buffer{}
		console, err := terminal.NewConsole().
			SetLogger(logger).
			SetStdout(buffer).
			Build()
		Expect(err).NotTo(HaveOccurred())
		Expect(renderQuotaUsageTable(console, []quotaUsageRow{
			{dimension: "compute.vcpus", usage: 2, limit: 20},
		})).To(Succeed())
		Expect(buffer.String()).To(ContainSubstring("compute.vcpus"))
	})

	It("should aggregate project subtree usage", func() {
		report := publicv1.QuotaUsageReport_builder{
			Dimensions: []*publicv1.QuotaUsageDimension{
				publicv1.QuotaUsageDimension_builder{
					Dimension: "compute.vcpus",
					Limit:     100,
				}.Build(),
			},
			Projects: []*publicv1.QuotaUsageProject{
				publicv1.QuotaUsageProject_builder{
					Project: "team",
					Dimensions: []*publicv1.QuotaUsageDimension{
						publicv1.QuotaUsageDimension_builder{
							Dimension: "compute.vcpus",
							Limit:     40,
							Usage:     3,
						}.Build(),
					},
				}.Build(),
				publicv1.QuotaUsageProject_builder{
					Project: "team.web",
					Dimensions: []*publicv1.QuotaUsageDimension{
						publicv1.QuotaUsageDimension_builder{
							Dimension: "compute.vcpus",
							Usage:     2,
						}.Build(),
					},
				}.Build(),
			},
		}.Build()
		rows := quotaUsageRows(report, "team")
		Expect(rows).To(HaveLen(1))
		Expect(rows[0].usage).To(Equal(int64(5)))
		Expect(rows[0].limit).To(Equal(int64(40)))
	})
})
