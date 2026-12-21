/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package dao

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("parseListOrder", func() {
	DescribeTable("Valid orders",
		func(value string, expected listOrder) {
			actual, err := parseListOrder(value)
			Expect(err).ToNot(HaveOccurred())
			Expect(actual).To(Equal(expected))
		},
		Entry("Empty defaults to id ascending", "", listOrder{column: "id", direction: "asc"}),
		Entry("Whitespace defaults to id ascending", "   ", listOrder{column: "id", direction: "asc"}),
		Entry("Id without direction", "id", listOrder{column: "id", direction: "asc"}),
		Entry("Id descending", "id desc", listOrder{column: "id", direction: "desc"}),
		Entry("Creation timestamp ascending", "metadata.creation_timestamp asc",
			listOrder{column: "creation_timestamp", direction: "asc"}),
		Entry("Creation timestamp descending", "metadata.creation_timestamp desc",
			listOrder{column: "creation_timestamp", direction: "desc"}),
		Entry("Case insensitive", "Metadata.Creation_Timestamp DESC",
			listOrder{column: "creation_timestamp", direction: "desc"}),
	)

	DescribeTable("Invalid orders",
		func(value string) {
			_, err := parseListOrder(value)
			Expect(err).To(HaveOccurred())
		},
		Entry("Unsupported field", "metadata.name"),
		Entry("Unsupported direction", "id sideways"),
		Entry("Too many fields", "id asc extra"),
	)
})
