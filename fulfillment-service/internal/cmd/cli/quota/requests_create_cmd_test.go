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

var _ = Describe("quota requests create", func() {
	It("should register under requests", func() {
		parent := requestsCmd()
		var names []string
		for _, sub := range parent.Commands() {
			names = append(names, sub.Name())
		}
		Expect(names).To(ContainElement("create"))
	})

	It("should read the tenant effective limit from the usage report", func() {
		report := publicv1.QuotaUsageReport_builder{
			Dimensions: []*publicv1.QuotaUsageDimension{
				publicv1.QuotaUsageDimension_builder{
					Dimension: "compute.vcpus",
					Limit:     6,
				}.Build(),
			},
		}.Build()
		limit := effectiveTenantLimit(report, "compute.vcpus")
		Expect(limit).NotTo(BeNil())
		Expect(*limit).To(Equal(int64(6)))
	})
})
