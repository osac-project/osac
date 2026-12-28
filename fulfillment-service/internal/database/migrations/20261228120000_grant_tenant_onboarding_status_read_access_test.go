/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Grant tenant onboarding status read access", func() {
	It("adds direct Tenant Get to tenant-admin and tenant-user", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		rows, err := conn.Query(ctx, `
			select r.name, array(
				select method
				from jsonb_array_elements_text(rule->'methods') as method
				order by method
			)
			from roles r,
				jsonb_array_elements(r.data #> '{spec,permissions}') as rule
			where r.name in ('tenant-admin', 'tenant-user')
				and r.tenant = 'shared'
				and rule->>'service' = 'osac.public.tenants'
			order by r.name
		`)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()

		var got [][]string
		for rows.Next() {
			var name string
			var methods []string
			Expect(rows.Scan(&name, &methods)).To(Succeed())
			Expect(name).To(BeElementOf("tenant-admin", "tenant-user"))
			got = append(got, methods)
		}
		Expect(rows.Err()).ToNot(HaveOccurred())
		Expect(got).To(HaveLen(2))
		Expect(got[0]).To(Equal([]string{"get", "list"}))
		Expect(got[1]).To(Equal([]string{"get", "list"}))
	})

	It("keeps one Tenants rule and does not grant Get to other tenant roles", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		rows, err := conn.Query(ctx, `
			select r.name, count(*) as tenant_rules,
				bool_or(rule->'methods' ? 'get') as has_get
			from roles r,
				jsonb_array_elements(r.data #> '{spec,permissions}') as rule
			where r.name in ('tenant-admin', 'tenant-user', 'tenant-reader',
				'tenant-idp-manager', 'tenant-automation')
				and r.tenant = 'shared'
				and rule->>'service' = 'osac.public.tenants'
			group by r.name
			order by r.name
		`)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()

		results := map[string]struct {
			rules  int
			hasGet bool
		}{}
		for rows.Next() {
			var name string
			var rules int
			var hasGet bool
			Expect(rows.Scan(&name, &rules, &hasGet)).To(Succeed())
			results[name] = struct {
				rules  int
				hasGet bool
			}{rules: rules, hasGet: hasGet}
		}
		Expect(rows.Err()).ToNot(HaveOccurred())
		Expect(results).To(HaveLen(5))
		Expect(results["tenant-admin"].rules).To(Equal(1))
		Expect(results["tenant-admin"].hasGet).To(BeTrue())
		Expect(results["tenant-user"].rules).To(Equal(1))
		Expect(results["tenant-user"].hasGet).To(BeTrue())
		for _, name := range []string{"tenant-reader", "tenant-idp-manager", "tenant-automation"} {
			Expect(results[name].rules).To(Equal(1))
			Expect(results[name].hasGet).To(BeFalse())
		}
	})

	It("preserves an existing Get method and unrelated rules", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			update roles
			set data = jsonb_set(
				data,
				'{spec,permissions}',
				(
					select jsonb_agg(
						case
							when rule->>'service' = 'osac.public.tenants'
								then jsonb_set(rule, '{methods}', '["get", "list"]'::jsonb)
							else rule
						end
						order by ord
					)
					from jsonb_array_elements(data #> '{spec,permissions}')
						with ordinality as rules(rule, ord)
				) || '[{"service":"osac.public.customthings","methods":["list"]}]'::jsonb
			)
			where name = 'tenant-admin' and tenant = 'shared'
		`)
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		var tenantMethods []string
		Expect(conn.QueryRow(ctx, `
			select array(
				select method
				from roles r,
					jsonb_array_elements(r.data #> '{spec,permissions}') as rule,
					jsonb_array_elements_text(rule->'methods') as method
				where r.name = 'tenant-admin'
					and r.tenant = 'shared'
					and rule->>'service' = 'osac.public.tenants'
				order by method
			)
		`).Scan(&tenantMethods)).To(Succeed())
		Expect(tenantMethods).To(Equal([]string{"get", "list"}))

		var customRules int
		Expect(conn.QueryRow(ctx, `
			select count(*)
			from roles r,
				jsonb_array_elements(r.data #> '{spec,permissions}') as rule
			where r.name = 'tenant-admin'
				and r.tenant = 'shared'
				and rule->>'service' = 'osac.public.customthings'
				and rule->'methods' @> '["list"]'
		`).Scan(&customRules)).To(Succeed())
		Expect(customRules).To(Equal(1))
	})
})
