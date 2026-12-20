/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package role

import (
	"testing"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
)

func TestRole(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Create role command")
}

var _ = Describe("Role permission flags", func() {
	It("keeps each repeated flag together and splits its method list", func() {
		cmd := Cmd()
		Expect(cmd.ParseFlags([]string{
			"--permission", "osac.public.computeinstances=get, list",
			"--permission=osac.public.projects=*",
		})).To(Succeed())
		values, err := cmd.Flags().GetStringArray("permission")
		Expect(err).ToNot(HaveOccurred())
		rules, err := parsePermissions(values)
		Expect(err).ToNot(HaveOccurred())
		Expect(rules).To(HaveLen(2))
		Expect(rules[0].GetService()).To(Equal("osac.public.computeinstances"))
		Expect(rules[0].GetMethods()).To(Equal([]string{"get", "list"}))
		Expect(rules[1].GetService()).To(Equal("osac.public.projects"))
		Expect(rules[1].GetMethods()).To(Equal([]string{"*"}))
	})

	DescribeTable("rejects incomplete permission rules",
		func(value string) {
			_, err := parsePermissions([]string{value})
			Expect(err).To(MatchError(ContainSubstring("invalid --permission value")))
		},
		Entry("missing separator", "osac.public.projects"),
		Entry("missing service", "=get"),
		Entry("missing methods", "osac.public.projects="),
		Entry("empty method in list", "osac.public.projects=get,,list"),
	)
})
