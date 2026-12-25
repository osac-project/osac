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
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("quota validation", func() {
	Describe("parseQuotaValue", func() {
		It("accepts zero and large int64 values", func() {
			value, err := parseQuotaValue("0")
			Expect(err).NotTo(HaveOccurred())
			Expect(value).To(Equal(int64(0)))

			value, err = parseQuotaValue("9223372036854775807")
			Expect(err).NotTo(HaveOccurred())
			Expect(value).To(Equal(int64(quotaInt64Max)))
		})

		It("rejects empty, negative, and out-of-range values", func() {
			_, err := parseQuotaValue("")
			Expect(err).To(HaveOccurred())

			_, err = parseQuotaValue("-1")
			Expect(err).To(HaveOccurred())

			_, err = parseQuotaValue("9223372036854775808")
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("projectQuotaCeilings", func() {
		It("tightens ceilings using ancestor project limits", func() {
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
							}.Build(),
						},
					}.Build(),
				},
			}.Build()

			ceilings := projectQuotaCeilings(report, "team.web")
			Expect(ceilings["compute.vcpus"]).To(Equal(int64(40)))
		})
	})

	Describe("validateProjectLimitCeiling", func() {
		It("reports dimension and ceiling on violations", func() {
			err := validateProjectLimitCeiling("compute.vcpus", 50, 40, true)
			Expect(err).To(MatchError(ContainSubstring(`dimension "compute.vcpus"`)))
			Expect(err).To(MatchError(ContainSubstring("ceiling 40")))

			err = validateProjectLimitCeiling("storage.gib", 10, 0, false)
			Expect(err).To(MatchError(ContainSubstring("no ceiling")))
		})
	})

	Describe("nameFromDimension", func() {
		It("matches the server naming scheme", func() {
			Expect(nameFromDimension("compute.vcpus")).To(HavePrefix("compute-vcpus-"))
		})
	})

	Describe("requestNameFromDimension", func() {
		It("extends the limit name with a unique suffix", func() {
			name := requestNameFromDimension("compute.vcpus")
			Expect(name).To(HavePrefix(nameFromDimension("compute.vcpus") + "-"))
			Expect(name).To(MatchRegexp(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`))
		})
	})
})
