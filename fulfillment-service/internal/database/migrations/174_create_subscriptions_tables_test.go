/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License. You may obtain a copy of the License at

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

var _ = DescribeMigration("Create subscriptions tables", func() {
	It("stores subscriptions and archived subscription records", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 166)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('subscriptions-tenant', 'subscriptions-tenant', 'subscriptions-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values ('subscriptions-project', 'subscriptions-tenant', 'subscriptions-project', 'subscriptions-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('subscription-1', 'subscription-one', 'subscriptions-tenant', 'subscriptions-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var name string
		Expect(conn.QueryRow(ctx, `select name from subscriptions where id = 'subscription-1'`).Scan(&name)).To(Succeed())
		Expect(name).To(Equal("subscription-one"))

		_, err = conn.Exec(ctx, `insert into archived_subscriptions
			(id, name, creation_timestamp, deletion_timestamp, tenant, data)
			values ('archived-subscription-1', 'subscription-one', now(), now(), 'subscriptions-tenant', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var archivedCount int
		Expect(conn.QueryRow(ctx, `select count(*) from archived_subscriptions where id = 'archived-subscription-1'`).
			Scan(&archivedCount)).To(Succeed())
		Expect(archivedCount).To(Equal(1))
	})

	It("enforces unique names for active subscriptions and allows reuse after deletion", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 166)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('subscriptions-tenant', 'subscriptions-tenant', 'subscriptions-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values ('subscriptions-project', 'subscriptions-tenant', 'subscriptions-project', 'subscriptions-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('subscription-1', 'reusable-name', 'subscriptions-tenant', 'subscriptions-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('subscription-2', 'reusable-name', 'subscriptions-tenant', 'subscriptions-project', 'system', '{}')`)
		Expect(err).To(HaveOccurred())

		_, err = conn.Exec(ctx, `update subscriptions set deletion_timestamp = now() where id = 'subscription-1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('subscription-3', 'reusable-name', 'subscriptions-tenant', 'subscriptions-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
	})
})
