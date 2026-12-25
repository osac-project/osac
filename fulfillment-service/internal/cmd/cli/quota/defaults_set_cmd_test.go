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

var _ = Describe("quota defaults set", func() {
	It("should register under defaults", func() {
		parent := defaultsCmd()
		var names []string
		for _, sub := range parent.Commands() {
			names = append(names, sub.Name())
		}
		Expect(names).To(ContainElement("set"))
	})

	It("should require dimension and value flags", func() {
		cmd := defaultsSetCmd()
		Expect(cmd.Flag("dimension")).NotTo(BeNil())
		Expect(cmd.Flag("value")).NotTo(BeNil())
	})
})
