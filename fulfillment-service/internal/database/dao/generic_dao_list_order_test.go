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
			actual, err := parseListOrder(value, DefaultOrderColumns)
			Expect(err).ToNot(HaveOccurred())
			Expect(actual).To(Equal(expected))
		},
		Entry("Empty defaults to id ascending", "",
			listOrder{column: OrderColumn{Inner: "id", Outer: "page.id"}, direction: "asc"}),
		Entry("Whitespace defaults to id ascending", "   ",
			listOrder{column: OrderColumn{Inner: "id", Outer: "page.id"}, direction: "asc"}),
		Entry("Id without direction", "id",
			listOrder{column: OrderColumn{Inner: "id", Outer: "page.id"}, direction: "asc"}),
		Entry("Id descending", "id desc",
			listOrder{column: OrderColumn{Inner: "id", Outer: "page.id"}, direction: "desc"}),
		Entry("Creation timestamp ascending", "metadata.creation_timestamp asc",
			listOrder{column: OrderColumn{Inner: "creation_timestamp", Outer: "page.creation_timestamp"}, direction: "asc"}),
		Entry("Creation timestamp descending", "metadata.creation_timestamp desc",
			listOrder{column: OrderColumn{Inner: "creation_timestamp", Outer: "page.creation_timestamp"}, direction: "desc"}),
		Entry("Case insensitive", "Metadata.Creation_Timestamp DESC",
			listOrder{column: OrderColumn{Inner: "creation_timestamp", Outer: "page.creation_timestamp"}, direction: "desc"}),
	)

	DescribeTable("Invalid orders",
		func(value string) {
			_, err := parseListOrder(value, DefaultOrderColumns)
			Expect(err).To(HaveOccurred())
		},
		Entry("Unsupported field", "metadata.name"),
		Entry("Unsupported direction", "id sideways"),
		Entry("Too many fields", "id asc extra"),
	)

	Context("Extended columns",
		func() {
			columns := map[string]OrderColumn{
				"id":                          {Inner: "id", Outer: "page.id"},
				"metadata.creation_timestamp": {Inner: "creation_timestamp", Outer: "page.creation_timestamp"},
				"status.next_attempt_time": {
					Inner: "(data->'status'->>'next_attempt_time')::timestamptz",
					Outer: "(page.data->'status'->>'next_attempt_time')::timestamptz",
				},
			}

			DescribeTable("Valid orders",
				func(value string, expected listOrder) {
					actual, err := parseListOrder(value, columns)
					Expect(err).ToNot(HaveOccurred())
					Expect(actual).To(Equal(expected))
				},
				Entry("Default column still works", "id desc",
					listOrder{column: OrderColumn{Inner: "id", Outer: "page.id"}, direction: "desc"}),
				Entry("Extended column", "status.next_attempt_time",
					listOrder{column: OrderColumn{
						Inner: "(data->'status'->>'next_attempt_time')::timestamptz",
						Outer: "(page.data->'status'->>'next_attempt_time')::timestamptz",
					}, direction: "asc"}),
				Entry("Extended column descending", "status.next_attempt_time desc",
					listOrder{column: OrderColumn{
						Inner: "(data->'status'->>'next_attempt_time')::timestamptz",
						Outer: "(page.data->'status'->>'next_attempt_time')::timestamptz",
					}, direction: "desc"}),
			)

			It("Rejects fields outside the extended columns", func() {
				_, err := parseListOrder("status.last_attempt_time", columns)
				Expect(err).To(HaveOccurred())
			})
		})
})
