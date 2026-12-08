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

	"github.com/jackc/pgerrcode"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Scope RoleBinding names to the tenant", func() {
	It("preserves existing bindings and allows reuse of a name in another tenant", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into tenants (id, name, tenant, creator, data) values
				('tenant-a', 'tenant-a', 'tenant-a', 'system', '{}'),
				('tenant-b', 'tenant-b', 'tenant-b', 'system', '{}');
			insert into role_bindings (id, name, tenant, data)
			values ('existing-binding', 'company-reader', 'tenant-a', '{}');
			insert into roles (id, name, tenant, data)
			values ('existing-role', 'company-role', 'tenant-a', '{}');
		`)
		Expect(err).NotTo(HaveOccurred())

		Expect(tool.Migrate(ctx, 169)).To(Succeed())

		var tenant, name string
		Expect(conn.QueryRow(ctx, `select tenant, name from role_bindings where id = 'existing-binding'`).
			Scan(&tenant, &name)).To(Succeed())
		Expect(tenant).To(Equal("tenant-a"))
		Expect(name).To(Equal("company-reader"))

		const insertBinding = `insert into role_bindings (id, name, tenant, data)
			values ($1, 'company-reader', $2, '{}')`
		_, err = conn.Exec(ctx, insertBinding, "second-binding", "tenant-b")
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, insertBinding, "duplicate-binding", "tenant-a")
		Expect(err).To(And(
			HaveField("Code", pgerrcode.UniqueViolation),
			HaveField("ConstraintName", "idx_role_bindings_tenant_unique_name"),
		))

		_, err = conn.Exec(ctx, `insert into roles (id, name, tenant, data)
			values ('duplicate-role', 'company-role', 'tenant-b', '{}')`)
		Expect(err).To(And(
			HaveField("Code", pgerrcode.UniqueViolation),
			HaveField("ConstraintName", "idx_roles_unique_name"),
		))
	})
})
