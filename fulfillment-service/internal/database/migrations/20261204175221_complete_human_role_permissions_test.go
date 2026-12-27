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

var _ = DescribeMigration("Complete human Role permissions", func() {
	It("adds quota defaults without overwriting an existing permission rule", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `update roles
			set data = jsonb_set(data, '{spec,permissions}', data #> '{spec,permissions}' ||
				'[{"service":"osac.public.quotalimits","methods":["get"]}]')
			where name = 'tenant-admin' and tenant = 'shared'`)
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		var limits []string
		Expect(conn.QueryRow(ctx, `select array(select method
			from roles r, jsonb_array_elements(r.data #> '{spec,permissions}') rule,
				jsonb_array_elements_text(rule->'methods') method
			where r.name = 'tenant-admin' and r.tenant = 'shared'
			  and rule->>'service' = 'osac.public.quotalimits')`).Scan(&limits)).To(Succeed())
		Expect(limits).To(Equal([]string{"get"}))

		var usage []string
		Expect(conn.QueryRow(ctx, `select array(select distinct name from roles
			where data #> '{spec,permissions}' @>
				'[{"service":"osac.public.quotausage","methods":["get"]}]'
			order by name)`).Scan(&usage)).To(Succeed())
		Expect(usage).To(ConsistOf("tenant-admin", "tenant-idp-manager", "tenant-reader", "tenant-user"))
	})
})
