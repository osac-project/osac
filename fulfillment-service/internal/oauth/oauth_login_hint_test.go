/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package oauth

import (
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("ParseEmailLoginHint",
	func(input, expected string) {
		Expect(ParseEmailLoginHint(input)).To(Equal(expected))
	},
	Entry("returns the full e-mail address", "my-user@example.com", "my-user@example.com"),
	Entry("returns empty for a plain username", "my-user", ""),
	Entry("returns empty for an empty user", "", ""),
	Entry("returns empty for an empty local part", "@example.com", ""),
	Entry("returns empty for an empty domain", "my-user@", ""),
)
