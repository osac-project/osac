/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Drop quota outbox", func() {
	It("removes the quota_outbox table and keeps notification_outbox", func(ctx context.Context) {
		// The table still exists before the migration runs:
		var exists bool
		Expect(conn.QueryRow(ctx, `
			select exists (
				select 1 from pg_catalog.pg_class c
				join pg_catalog.pg_namespace n on n.oid = c.relnamespace
				where n.nspname = 'public' and c.relkind = 'r' and c.relname = 'quota_outbox'
			)`).Scan(&exists)).To(Succeed())
		Expect(exists).To(BeTrue())

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		// The migration drops the table:
		exists = false
		Expect(conn.QueryRow(ctx, `
			select exists (
				select 1 from pg_catalog.pg_class c
				join pg_catalog.pg_namespace n on n.oid = c.relnamespace
				where n.nspname = 'public' and c.relkind = 'r' and c.relname = 'quota_outbox'
			)`).Scan(&exists)).To(Succeed())
		Expect(exists).To(BeFalse())

		// The notification outbox, which quota warnings now use, stays and
		// keeps taking rows for its tenant:
		_, err := conn.Exec(ctx, `
			insert into tenants (id, name, tenant, creator, data)
			values ('drop-quota-outbox-tenant', 'drop-quota-outbox-tenant',
				'drop-quota-outbox-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `
			insert into notification_outbox (tenant, data)
			values ('drop-quota-outbox-tenant', '{}')`)
		Expect(err).ToNot(HaveOccurred())
	})
})
