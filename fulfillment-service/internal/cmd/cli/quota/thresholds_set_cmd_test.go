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
)

var _ = Describe("quota thresholds set", func() {
	It("should register under thresholds", func() {
		parent := thresholdsCmd()
		var names []string
		for _, sub := range parent.Commands() {
			names = append(names, sub.Name())
		}
		Expect(names).To(ContainElement("set"))
	})

	It("should require dimension and percent flags", func() {
		cmd := thresholdsSetCmd()
		Expect(cmd.Flag("dimension")).NotTo(BeNil())
		Expect(cmd.Flag("percent")).NotTo(BeNil())
	})

	It("should validate percent bounds", func() {
		_, err := parseQuotaPercent("0")
		Expect(err).To(MatchError(ContainSubstring("between 1 and 100")))
		percent, err := parseQuotaPercent("80")
		Expect(err).NotTo(HaveOccurred())
		Expect(percent).To(Equal(int32(80)))
	})
})
