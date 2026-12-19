/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Grant spend status permissions", func() {
	// spendStatusRoles returns the names of the built-in Roles that carry any spend status rule.
	spendStatusRoles := func(ctx context.Context) []string {
		var names []string
		Expect(conn.QueryRow(ctx, `select array(select distinct name from roles
			where data #> '{spec,permissions}' @>
				'[{"service":"osac.public.spendstatuses","methods":["get"]}]'
			order by name)`).Scan(&names)).To(Succeed())
		return names
	}

	It("grants the spend status read to the tenant-admin Roles only", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 180)).To(Succeed())

		var methods []string
		Expect(conn.QueryRow(ctx, `select array(select method
			from roles r, jsonb_array_elements(r.data #> '{spec,permissions}') rule,
				jsonb_array_elements_text(rule->'methods') method
			where r.name = 'tenant-admin' and r.tenant = 'shared'
			  and rule->>'service' = 'osac.public.spendstatuses'
			order by method)`).Scan(&methods)).To(Succeed())
		Expect(methods).To(Equal([]string{"get"}))

		// Managed tenant-admin service accounts read the spend status through the permission limit
		// that bounds their Role.
		Expect(conn.QueryRow(ctx, `select array(select method
			from roles r, jsonb_array_elements(r.data #> '{spec,permissions}') rule,
				jsonb_array_elements_text(rule->'methods') method
			where r.name = 'managed-tenant-admin' and r.tenant = 'system'
			  and rule->>'service' = 'osac.public.spendstatuses'
			order by method)`).Scan(&methods)).To(Succeed())
		Expect(methods).To(Equal([]string{"get"}))

		// Spend status is financial data: neither the reader and user roles nor the automation and IdP manager
		// roles may read it, and the platform administrator reaches it through the wildcard rule instead.
		Expect(spendStatusRoles(ctx)).To(ConsistOf("managed-tenant-admin", "tenant-admin"))
	})

	It("keeps an existing spend status rule", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `update roles
			set data = jsonb_set(data, '{spec,permissions}', data #> '{spec,permissions}' ||
				'[{"service":"osac.public.spendstatuses","methods":["get","list"]}]')
			where name = 'tenant-admin' and tenant = 'shared'`)
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, 180)).To(Succeed())

		var methods []string
		Expect(conn.QueryRow(ctx, `select array(select method
			from roles r, jsonb_array_elements(r.data #> '{spec,permissions}') rule,
				jsonb_array_elements_text(rule->'methods') method
			where r.name = 'tenant-admin' and r.tenant = 'shared'
			  and rule->>'service' = 'osac.public.spendstatuses'
			order by method)`).Scan(&methods)).To(Succeed())
		Expect(methods).To(Equal([]string{"get", "list"}))
		Expect(spendStatusRoles(ctx)).To(ConsistOf("managed-tenant-admin", "tenant-admin"))
	})
})
