/*
Copyright (c) 2025 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package dao

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	testsv1 "github.com/osac-project/osac/proto/gen/osac/tests/v1"
)

var _ = Describe("Filter translator", func() {
	Describe("Case-insensitive matching", func() {
		It("matches a row whose title contains the pattern in a different case",
			func(ctx context.Context) {
				db, err := server.NewInstance().Build()
				Expect(err).NotTo(HaveOccurred())
				DeferCleanup(db.Close)
				pool, err := db.Pool(ctx)
				Expect(err).NotTo(HaveOccurred())
				DeferCleanup(pool.Close)

				_, err = pool.Exec(ctx, `
					insert into tenants (id, name, tenant, data)
					values ('ilike-tenant', 'ilike-tenant', 'ilike-tenant', '{}')
				`)
				Expect(err).NotTo(HaveOccurred())
				_, err = pool.Exec(ctx, `
					insert into notifications (id, name, tenant, data) values
					('ilike-match', 'ilike-match', 'ilike-tenant', '{"spec":{
						"kind":"NOTIFICATION_KIND_ANNOUNCEMENT",
						"severity":"NOTIFICATION_SEVERITY_INFO",
						"type":"osac.notification.announcement.maintenance",
						"title":"Quota usage at 90%"}}'),
					('ilike-other', 'ilike-other', 'ilike-tenant', '{"spec":{
						"kind":"NOTIFICATION_KIND_ANNOUNCEMENT",
						"severity":"NOTIFICATION_SEVERITY_INFO",
						"type":"osac.notification.announcement.maintenance",
						"title":"Storage is healthy"}}')
				`)
				Expect(err).NotTo(HaveOccurred())

				ctrl := gomock.NewController(GinkgoT())
				DeferCleanup(ctrl.Finish)
				tenancy := auth.NewMockTenancyLogic(ctrl)
				tenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(auth.TotalVisibility(), nil).
					AnyTimes()
				notifications, err := NewGenericDAO[*privatev1.Notification]().
					SetLogger(logger).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).NotTo(HaveOccurred())

				txManager, err := database.NewTxManager().
					SetLogger(logger).
					SetPool(pool).
					Build()
				Expect(err).NotTo(HaveOccurred())
				var response *ListResponse[*privatev1.Notification]
				Expect(txManager.Run(ctx, func(txContext context.Context) error {
					var listErr error
					response, listErr = notifications.List().
						SetFilter(`this.spec.title.contains("QUOTA")`).
						Do(txContext)
					return listErr
				})).To(Succeed())

				Expect(response.GetTotal()).To(Equal(int32(1)))
				Expect(response.GetItems()).To(HaveLen(1))
				Expect(response.GetItems()[0].GetSpec().GetTitle()).To(Equal("Quota usage at 90%"))
			})
	})

	Describe("Shared query contract", func() {
		var translator *FilterTranslator

		BeforeEach(func() {
			var err error
			translator, err = NewFilterTranslator().SetLogger(logger).
				SetDescriptor((*testsv1.Object)(nil).ProtoReflect().Descriptor()).Build()
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("Rejects statically non-Boolean filters",
			func(ctx context.Context, filter string) {
				actual, args, err := translator.Translate(ctx, filter, 0)
				Expect(err).To(BeAssignableToTypeOf(&ErrValidation{}))
				Expect(err.Error()).To(ContainSubstring("filter must return a Boolean"))
				Expect(actual).To(BeEmpty())
				Expect(args).To(BeEmpty())
			},
			Entry("string that PostgreSQL could parse as true", `"true"`),
			Entry("string field", `this.id`),
			Entry("arithmetic", `this.my_int32 + 1`),
			Entry("array length", `this.my_string_list.size()`),
			Entry("timestamp", `now`),
			Entry("map entry", `this.metadata.labels['team']`),
			Entry("message", `this.status`),
			Entry("null", `null`),
		)
	})

	Describe("Construction", func() {
		It("Fails without a descriptor", func() {
			_, err := NewFilterTranslator().
				SetLogger(logger).
				Build()
			Expect(err).To(HaveOccurred())
		})

		It("Succeeds with a descriptor", func() {
			_, err := NewFilterTranslator().
				SetLogger(logger).
				SetDescriptor((*testsv1.Object)(nil).ProtoReflect().Descriptor()).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("Reserved metadata filtering", func() {
		var publicTranslator, privateTranslator *FilterTranslator

		BeforeEach(func() {
			var err error
			publicTranslator, err = NewFilterTranslator().
				SetLogger(logger).
				SetDescriptor((*publicv1.Cluster)(nil).ProtoReflect().Descriptor()).
				Build()
			Expect(err).ToNot(HaveOccurred())

			privateTranslator, err = NewFilterTranslator().
				SetLogger(logger).
				SetDescriptor((*privatev1.Cluster)(nil).ProtoReflect().Descriptor()).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		DescribeTable("Rejects explicit references to reserved metadata keys",
			func(ctx context.Context, filter string) {
				_, _, err := publicTranslator.Translate(ctx, filter, 0)
				Expect(err).To(MatchError(ContainSubstring("reserved metadata key")))
			},
			Entry("reserved label index", `this.metadata.labels['admin.osac.openshift.io/managed'] == 'system'`),
			Entry("reserved annotation index", `this.metadata.annotations['admin.osac.openshift.io/managed'] == 'system'`),
			Entry("reserved label membership", `'admin.osac.openshift.io/managed' in this.metadata.labels`),
			Entry("reserved subdomain membership", `'controller.admin.osac.openshift.io/managed' in this.metadata.annotations`),
			Entry("mixed nested predicate", `this.id == 'known' || this.metadata.labels['admin.osac.openshift.io/managed'] == 'system'`),
		)

		It("Keeps private metadata filtering and ordinary public keys available", func(ctx context.Context) {
			filter := `this.metadata.labels['admin.osac.openshift.io/managed'] == 'system'`
			translated, _, err := privateTranslator.Translate(ctx, filter, 0)
			Expect(err).ToNot(HaveOccurred())
			Expect(translated).To(Equal(`labels @> '{"admin.osac.openshift.io/managed":"system"}'`))

			for _, key := range []string{
				`adminXosac.openshift.io/managed`,
				`admin.osac.openshift.io`,
				`osac.openshift.io/tenant`,
				`osac.openshift.io/owner-reference`,
			} {
				translated, _, err = publicTranslator.Translate(ctx, "this.metadata.labels['"+key+"'] == 'value'", 0)
				Expect(err).ToNot(HaveOccurred(), "key %q should remain filterable", key)
				Expect(translated).To(ContainSubstring(`labels @>`))
			}
		})

	})

	Describe("Object translation", func() {
		var translator *FilterTranslator

		BeforeEach(func() {
			var err error

			translator, err = NewFilterTranslator().
				SetLogger(logger).
				SetDescriptor((*testsv1.Object)(nil).ProtoReflect().Descriptor()).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects a filter referencing a field absent from the configured descriptor", func(ctx context.Context) {
			restricted, err := NewFilterTranslator().
				SetLogger(logger).
				SetDescriptor((*testsv1.Status)(nil).ProtoReflect().Descriptor()).
				Build()
			Expect(err).ToNot(HaveOccurred())
			_, _, err = restricted.Translate(ctx, "this.my_bool", 0)
			Expect(err).To(HaveOccurred())
		})

		DescribeTable(
			"Object translation",
			func(ctx context.Context, filter, expected string) {
				actual, _, err := translator.Translate(ctx, filter, 0)
				Expect(err).ToNot(HaveOccurred())
				Expect(actual).To(Equal(expected))
			},
			Entry(
				"Escape string with single quotes",
				`this.id == 'my \'value\''`,
				`id = e'my \'value\''`,
			),
			Entry(
				"Field equals value",
				"this.id == 'my value'",
				"id = 'my value'",
			),
			Entry(
				"Field not equals value",
				"this.id != 'my value'",
				"id != 'my value'",
			),
			Entry(
				"Integer greater than literal",
				"this.my_int32 > 42",
				"cast(data->>'my_int32' as integer) > 42",
			),
			Entry(
				"String in list",
				"this.my_string in ['a', 'b', 'c']",
				"coalesce(data->>'my_string', '') in ('a', 'b', 'c')",
			),
			Entry(
				"Calculated value in list",
				"(this.my_int32 + 1) in [123, 456]",
				"cast(data->>'my_int32' as integer) + 1 in (123, 456)",
			),
			Entry(
				"String contains",
				`this.my_string.contains("my value")`,
				`coalesce(data->>'my_string', '') ilike '%my value%'`,
			),
			Entry(
				"Nested string",
				`this.spec.spec_string == 'my_value'`,
				`coalesce(data->'spec'->>'spec_string', '') = 'my_value'`,
			),
			Entry(
				"Absent string field equals the empty string",
				`this.spec.spec_string == ''`,
				`coalesce(data->'spec'->>'spec_string', '') = ''`,
			),
			Entry(
				"Name equals value",
				`this.metadata.name == 'my_name'`,
				`name = 'my_name'`,
			),
			Entry(
				"Name not equals value",
				`this.metadata.name != 'my_name'`,
				`name != 'my_name'`,
			),
			Entry(
				"Creation timestamp is null",
				`this.metadata.creation_timestamp == null`,
				`creation_timestamp is null`,
			),
			Entry(
				"Creation timestamp is not null",
				`this.metadata.creation_timestamp != null`,
				`creation_timestamp is not null`,
			),
			Entry(
				"Deletion timestamp is null",
				`this.metadata.deletion_timestamp == null`,
				`nullif(deletion_timestamp, '1970-01-01 00:00:00Z') is null`,
			),
			Entry(
				"Deletion timestamp is not null",
				`this.metadata.deletion_timestamp != null`,
				`nullif(deletion_timestamp, '1970-01-01 00:00:00Z') is not null`,
			),
			Entry(
				"Timestamp in the past",
				`this.my_timestamp < now`,
				`cast(data->>'my_timestamp' as timestamp with time zone) < now()`,
			),
			Entry(
				"Timestamp in the future",
				`this.my_timestamp > now`,
				`cast(data->>'my_timestamp' as timestamp with time zone) > now()`,
			),
			Entry(
				"Reverse null and timestamp before null check",
				`null == this.my_timestamp`,
				`cast(data->>'my_timestamp' as timestamp with time zone) is null`,
			),
			Entry(
				"Reverse null and timestamp before not null check",
				`null != this.my_timestamp`,
				`cast(data->>'my_timestamp' as timestamp with time zone) is not null`,
			),
			Entry(
				"Check presence of identifier",
				`has(this.id)`,
				`true`,
			),
			Entry(
				"Check presence of name",
				`has(this.metadata.name)`,
				`true`,
			),
			Entry(
				"Check presence of creation timestamp",
				`has(this.metadata.creation_timestamp)`,
				`true`,
			),
			Entry(
				"Check presence of deletion timestamp",
				`has(this.metadata.deletion_timestamp)`,
				`deletion_timestamp != '1970-01-01 00:00:00Z'`,
			),
			Entry(
				"Boolean true check",
				`this.my_bool`,
				`coalesce(cast(data->>'my_bool' as bool), false)`,
			),
			Entry(
				"Boolean false check",
				`!this.my_bool`,
				`not coalesce(cast(data->>'my_bool' as bool), false)`,
			),
			Entry(
				"Boolean equality true",
				`this.my_bool == true`,
				`coalesce(cast(data->>'my_bool' as bool), false) = true`,
			),
			Entry(
				"Boolean equality false",
				`this.my_bool == false`,
				`coalesce(cast(data->>'my_bool' as bool), false) = false`,
			),
			Entry(
				"Check presence of boolean field",
				`has(this.my_bool)`,
				`data ? 'my_bool'`,
			),
			Entry(
				"Check presence of int32 field",
				`has(this.my_int32)`,
				`data ? 'my_int32'`,
			),
			Entry(
				"Check presence of int64 field",
				`has(this.my_int64)`,
				`data ? 'my_int64'`,
			),
			Entry(
				"Check presence of string field",
				`has(this.my_string)`,
				`data ? 'my_string'`,
			),
			Entry(
				"Check presence of float field",
				`has(this.my_float)`,
				`data ? 'my_float'`,
			),
			Entry(
				"Check presence of double field",
				`has(this.my_double)`,
				`data ? 'my_double'`,
			),
			Entry(
				"Check presence of timestamp field",
				`has(this.my_timestamp)`,
				`data ? 'my_timestamp'`,
			),
			Entry(
				"Check presence of message field",
				`has(this.spec)`,
				`data ? 'spec'`,
			),
			Entry(
				"Check presence of nested boolean field",
				`has(this.spec.spec_bool)`,
				`coalesce(data->'spec' ? 'spec_bool', false)`,
			),
			Entry(
				"Check presence of deeply nested field",
				`has(this.spec.spec_msg.my_string)`,
				`coalesce(data->'spec'->'spec_msg' ? 'my_string', false)`,
			),
			Entry(
				"String starts with",
				`this.my_string.startsWith("my")`,
				`coalesce(data->>'my_string', '') ilike 'my%'`,
			),
			Entry(
				"String ends with",
				`this.my_string.endsWith("my")`,
				`coalesce(data->>'my_string', '') ilike '%my'`,
			),
			Entry(
				"Escape percent in ilike pattern",
				`this.my_string.startsWith("my%")`,
				`coalesce(data->>'my_string', '') ilike 'my\%%'`,
			),
			Entry(
				"Escape underscore in ilike pattern",
				`this.my_string.startsWith("my_")`,
				`coalesce(data->>'my_string', '') ilike 'my\_%'`,
			),
			Entry(
				"Check if object is deleted",
				`!has(this.metadata.deletion_timestamp)`,
				`not deletion_timestamp != '1970-01-01 00:00:00Z'`,
			),
			Entry(
				"Filter by creator",
				`this.metadata.creator == 'my_user'`,
				`creator = 'my_user'`,
			),
			Entry(
				"Filter by tenant",
				`this.metadata.tenant == 'my_tenant'`,
				`tenant = 'my_tenant'`,
			),
			Entry(
				"Filter by project",
				`this.metadata.project == 'my_project'`,
				`project = 'my_project'`,
			),
			Entry(
				"Translates 'in' with empty list into false",
				"this.id in []",
				"false",
			),
			Entry(
				"Translates list in empty list into false",
				"[] in []",
				"false",
			),
			Entry(
				"Label equals value",
				`this.metadata.labels['mylabel'] == 'myvalue'`,
				`labels @> '{"mylabel":"myvalue"}'`,
			),
			Entry(
				"Label not equals value",
				`this.metadata.labels['mylabel'] != 'myvalue'`,
				`not (labels @> '{"mylabel":"myvalue"}')`,
			),
			Entry(
				"Filter by label key",
				`'mylabel' in this.metadata.labels`,
				`labels ? 'mylabel'`,
			),
			Entry(
				"String in repeated string field",
				`'myvalue' in this.my_string_list`,
				`data->'my_string_list' @> jsonb_build_array('myvalue')`,
			),
			Entry(
				"Integer in repeated int32 field",
				`42 in this.my_int32_list`,
				`data->'my_int32_list' @> jsonb_build_array(42)`,
			),
			Entry(
				"Integer in repeated int64 field",
				`99 in this.my_int64_list`,
				`data->'my_int64_list' @> jsonb_build_array(99)`,
			),
			Entry(
				"Boolean in repeated bool field",
				`true in this.my_bool_list`,
				`data->'my_bool_list' @> jsonb_build_array(true)`,
			),
			Entry(
				"Field reference in repeated string field",
				`this.my_string in this.my_string_list`,
				`data->'my_string_list' @> jsonb_build_array(coalesce(data->>'my_string', ''))`,
			),
			Entry(
				"Size of repeated string field",
				`this.my_string_list.size() == 0`,
				`coalesce(jsonb_array_length(data->'my_string_list'), 0) = 0`,
			),
			Entry(
				"Double-quoted string with single quote from %q",
				`this.id == "it's"`,
				`id = e'it\'s'`,
			),
			Entry(
				"Double-quoted string with escaped double quote from %q",
				`this.id == "say \"hello\""`,
				`id = 'say "hello"'`,
			),
			Entry(
				"Double-quoted string with backslash from %q",
				`this.id == "path\\to\\thing"`,
				`id = e'path\\to\\thing'`,
			),
			Entry(
				"LIKE backslash and wildcards retain both escape layers",
				`this.my_string.startsWith("path\\%_tail")`,
				`coalesce(data->>'my_string', '') ilike e'path\\\\\\%\\_tail%'`,
			),
			Entry(
				"LIKE wildcards stay literal when a quote requires SQL escapes",
				`this.my_string.contains("it's%_tail")`,
				`coalesce(data->>'my_string', '') ilike e'%it\'s\\%\\_tail%'`,
			),
			Entry(
				"LIKE non-ASCII characters are escaped",
				`this.my_string.contains("café")`,
				`coalesce(data->>'my_string', '') ilike e'%caf\u00e9%'`,
			),
			Entry(
				"Double-quoted string with CEL injection attempt from %q",
				`this.id == "'] || true || this.id in ['"`,
				`id = e'\'] || true || this.id in [\''`,
			),
			Entry(
				"Check presence of tenant",
				`has(this.metadata.tenant)`,
				`tenant != ''`,
			),
			Entry(
				"Check presence of creator",
				`has(this.metadata.creator)`,
				`creator != ''`,
			),
			Entry(
				"Enum field equals integer literal",
				`this.spec.spec_enum == 1`,
				`data->'spec'->>'spec_enum' = 'MY_ENUM_VALUE_A'`,
			),
			Entry(
				"Enum field not equals integer literal",
				`this.spec.spec_enum != 2`,
				`data->'spec'->>'spec_enum' != 'MY_ENUM_VALUE_B'`,
			),
			Entry(
				"Enum field equals zero (unspecified)",
				`this.spec.spec_enum == 0`,
				`data->'spec'->>'spec_enum' = 'MY_ENUM_UNSPECIFIED'`,
			),
			Entry(
				"Reversed enum comparison",
				`1 == this.spec.spec_enum`,
				`data->'spec'->>'spec_enum' = 'MY_ENUM_VALUE_A'`,
			),
			Entry(
				"Enum field in list",
				`this.spec.spec_enum in [0, 1, 2]`,
				`data->'spec'->>'spec_enum' in ('MY_ENUM_UNSPECIFIED', 'MY_ENUM_VALUE_A', 'MY_ENUM_VALUE_B')`,
			),
			Entry(
				"Enum field in single-element list",
				`this.spec.spec_enum in [1]`,
				`data->'spec'->>'spec_enum' in ('MY_ENUM_VALUE_A')`,
			),
			Entry(
				"Compare project to string",
				`this.metadata.project == 'my_project'`,
				`project = 'my_project'`,
			),
			Entry(
				"Project starts with string",
				`this.metadata.project.startsWith('my_project.')`,
				`cast(project as text) ilike 'my\_project.%'`,
			),
			Entry(
				"Project ends with string",
				`this.metadata.project.endsWith('.my_project')`,
				`cast(project as text) ilike '%.my\_project'`,
			),
			Entry(
				"Project contains string",
				`this.metadata.project.contains('my')`,
				`cast(project as text) ilike '%my%'`,
			),
			Entry(
				"Bracket-index on a map field nested under spec",
				`this.spec.spec_map["key"] == null`,
				`data->'spec'->'spec_map'->>'key' is null`,
			),
			Entry(
				"Key presence in a map field nested under spec",
				`'key' in this.spec.spec_map`,
				`data->'spec'->'spec_map' ? 'key'`,
			),
		)

		DescribeTable(
			"Enum translation errors",
			func(ctx context.Context, filter string) {
				_, _, err := translator.Translate(ctx, filter, 0)
				Expect(err).To(HaveOccurred())
			},
			Entry(
				"Unknown enum value",
				`this.spec.spec_enum == 99`,
			),
			Entry(
				"Non-literal numeric expression equals enum",
				`this.spec.spec_enum == (1 + 1)`,
			),
			Entry(
				"Non-literal numeric expression not-equals enum",
				`this.spec.spec_enum != (1 + 1)`,
			),
			Entry(
				"Unknown enum value in list",
				`this.spec.spec_enum in [1, 99]`,
			),
		)

		// These two cases are currently rejected by CEL's own type checker at Compile() time — the 'in' operator
		// has no overload for a plain string/message operand — so they don't exercise translateInField's
		// default branch directly. They're kept as regression tests of the externally observable contract
		// (translate-time error, never broken SQL for an unsupported 'in' target), which also covers that
		// branch if CEL's checking behavior ever changes.
		DescribeTable(
			"'in' operator: unsupported target kind errors",
			func(ctx context.Context, filter string) {
				_, _, err := translator.Translate(ctx, filter, 0)
				Expect(err).To(HaveOccurred())
			},
			Entry(
				"'in' operator against a plain string field",
				`'x' in this.spec.spec_string`,
			),
			Entry(
				"'in' operator against a nested message field",
				`'x' in this.spec.spec_msg`,
			),
		)

		It("Does not leak the JSON operand path in the unsupported-field-kind error", func(ctx context.Context) {
			_, _, err := translator.Translate(ctx, `this.spec.spec_bytes == this.spec.spec_bytes`, 0)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(Equal(
				"select of JSON field 'spec_bytes' of type 'osac.tests.v1.Spec' of kind 'bytes' isn't supported",
			))
		})
	})

	// Projects need special translation because the type of the 'name' column is 'ltree', and that can't be
	// compared directly to strings using the 'like' operator. Both the public and private Project descriptors
	// must be recognized, since a public-fronted ProjectsServer now configures the translator with the public
	// descriptor while PrivateProjectsServer keeps using the private one.
	Describe("Project translation", func() {
		for _, desc := range []protoreflect.MessageDescriptor{
			(*publicv1.Project)(nil).ProtoReflect().Descriptor(),
			(*privatev1.Project)(nil).ProtoReflect().Descriptor(),
		} {
			Describe(string(desc.FullName()), func() {
				var translator *FilterTranslator

				BeforeEach(func() {
					var err error

					translator, err = NewFilterTranslator().
						SetLogger(logger).
						SetDescriptor(desc).
						Build()
					Expect(err).ToNot(HaveOccurred())
				})

				DescribeTable(
					"Project translation",
					func(ctx context.Context, filter, expected string) {
						actual, _, err := translator.Translate(ctx, filter, 0)
						Expect(err).ToNot(HaveOccurred())
						Expect(actual).To(Equal(expected))
					},
					Entry(
						"Compare name to string",
						`this.metadata.name == 'my_project'`,
						`name = 'my_project'`,
					),
					Entry(
						"Name starts with string",
						`this.metadata.name.startsWith('my_project.')`,
						`cast(name as text) ilike 'my\_project.%'`,
					),
					Entry(
						"Name ends with string",
						`this.metadata.name.endsWith('.my_project')`,
						`cast(name as text) ilike '%.my\_project'`,
					),
					Entry(
						"Name contains string",
						`this.metadata.name.contains('my')`,
						`cast(name as text) ilike '%my%'`,
					),
				)
			})
		}
	})
})
