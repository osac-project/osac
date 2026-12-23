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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create issued project DNS tokens table", func() {
	It("Leaves existing projects untouched and starts with an empty registry", func(ctx context.Context) {
		// Seed a tenant and a legacy project with the constraints in effect
		// before the migration. The tenant insert also creates its default
		// project, so the legacy row is identified by the captured ID:
		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('dns-token-tenant', 'dns-token-tenant', 'dns-token-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		var projectID string
		err = conn.QueryRow(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values (uuidv7(), 'dns-token-tenant', ''::ltree, 'legacy'::ltree, 'system',
			'{"spec":{"title":"Legacy"}}') returning id`).Scan(&projectID)
		Expect(err).ToNot(HaveOccurred())

		// Read the seeded project before the migration:
		var beforeName, beforeData string
		var beforeVersion int
		row := conn.QueryRow(
			ctx,
			`select name::text, data::text, version from projects where id = $1`,
			projectID,
		)
		err = row.Scan(&beforeName, &beforeData, &beforeVersion)
		Expect(err).ToNot(HaveOccurred())
		Expect(beforeName).To(Equal("legacy"))
		Expect(beforeData).To(ContainSubstring("Legacy"))

		// Run the migration:
		err = tool.Migrate(ctx, migrationVersion)
		Expect(err).ToNot(HaveOccurred())

		// The seeded project is still readable and completely unchanged,
		// with no token allocated:
		var afterName, afterData string
		var afterVersion int
		row = conn.QueryRow(
			ctx,
			`select name::text, data::text, version from projects where id = $1`,
			projectID,
		)
		err = row.Scan(&afterName, &afterData, &afterVersion)
		Expect(err).ToNot(HaveOccurred())
		Expect(afterName).To(Equal(beforeName))
		Expect(afterData).To(Equal(beforeData))
		Expect(afterVersion).To(Equal(beforeVersion))
		Expect(afterData).ToNot(ContainSubstring("dns_token"))

		// Neither the seeded project nor the tenant's default project was
		// assigned a token:
		var tokenCount int
		err = conn.QueryRow(ctx,
			`select count(*) from projects where tenant = 'dns-token-tenant'
			and data::text like '%dns_token%'`).Scan(&tokenCount)
		Expect(err).ToNot(HaveOccurred())
		Expect(tokenCount).To(BeZero())

		// The registry starts empty:
		var count int
		err = conn.QueryRow(ctx, `select count(*) from issued_project_dns_tokens`).Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		Expect(count).To(BeZero())

		// The schema is still consistent:
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})

	It("Accepts a valid token and reserves it permanently", func(ctx context.Context) {
		err := tool.Migrate(ctx, migrationVersion)
		Expect(err).ToNot(HaveOccurred())

		// A valid token can be inserted:
		_, err = conn.Exec(ctx, `insert into issued_project_dns_tokens (token) values ('abcde')`)
		Expect(err).ToNot(HaveOccurred())

		// The same token cannot be inserted again:
		_, err = conn.Exec(ctx, `insert into issued_project_dns_tokens (token) values ('abcde')`)
		Expect(err).To(HaveOccurred())

		// Committed tokens survive unrelated project changes: deleting the
		// seeded project — including the tenant's default project — leaves
		// the reservation in place, because there is no dependency between
		// the registry and project rows.
		_, err = conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('dns-token-tenant', 'dns-token-tenant', 'dns-token-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		var projectID string
		err = conn.QueryRow(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values (uuidv7(), 'dns-token-tenant', ''::ltree, 'legacy'::ltree, 'system', '{}')
			returning id`).Scan(&projectID)
		Expect(err).ToNot(HaveOccurred())
		deleted, err := conn.Exec(ctx, `delete from projects where id = $1`, projectID)
		Expect(err).ToNot(HaveOccurred())
		Expect(deleted.RowsAffected()).To(Equal(int64(1)))
		var count int
		err = conn.QueryRow(
			ctx,
			`select count(*) from issued_project_dns_tokens where token = 'abcde'`,
		).Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		Expect(count).To(Equal(1))
	})

	It("Rejects tokens that are not five lowercase base32 characters", func(ctx context.Context) {
		err := tool.Migrate(ctx, migrationVersion)
		Expect(err).ToNot(HaveOccurred())

		for _, token := range []string{
			"ABCDE",  // uppercase
			"abcd",   // too short
			"abcdef", // too long
			"abcd1",  // digit outside the base32 alphabet
			"abcd-",  // punctuation
			"",       // empty
		} {
			_, err = conn.Exec(ctx, `insert into issued_project_dns_tokens (token) values ($1)`, token)
			Expect(err).To(HaveOccurred(), token)
		}

		// None of the rejected values were stored:
		var count int
		err = conn.QueryRow(ctx, `select count(*) from issued_project_dns_tokens`).Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		Expect(count).To(BeZero())
	})
})
