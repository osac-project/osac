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
	"errors"

	"github.com/jackc/pgx/v5/pgconn"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create subscriptions tables", func() {
	It("stores subscriptions", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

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
	})

	It("keeps names reserved until the subscription is archived", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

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
		Expect(err).To(MatchError(ContainSubstring("subscriptions_unique_name")))

		_, err = conn.Exec(ctx, `update subscriptions set deletion_timestamp = now() where id = 'subscription-1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('subscription-3', 'reusable-name', 'subscriptions-tenant', 'subscriptions-project', 'system', '{}')`)
		Expect(err).To(MatchError(ContainSubstring("subscriptions_unique_name")))

		_, err = conn.Exec(ctx, `delete from subscriptions where id = 'subscription-1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('subscription-3', 'reusable-name', 'subscriptions-tenant', 'subscriptions-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("publishes subscription writes to the changes table", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('trigger-test', 'trigger-test', 'trigger-test', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var before, after int
		Expect(conn.QueryRow(ctx, `select count(*) from changes`).Scan(&before)).To(Succeed())
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, creator, data)
			values ('subscription-trigger-test', 'subscription-trigger-test', 'trigger-test', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		Expect(conn.QueryRow(ctx, `select count(*) from changes`).Scan(&after)).To(Succeed())
		Expect(after).To(Equal(before+1), "one change event is emitted for a subscription insert")
	})

	It("tracks active subscriptions and removes soft-deleted rows", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('active-test-tenant', 'active-test-tenant', 'active-test-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values ('active-test-project', 'active-test-tenant', 'active-test-project', 'active-test-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('active-subscription', 'active-subscription', 'active-test-tenant', 'active-test-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var activeSubscriptions int
		Expect(conn.QueryRow(ctx, `select count(*) from active_subscriptions where id = 'active-subscription'`).
			Scan(&activeSubscriptions)).To(Succeed())
		Expect(activeSubscriptions).To(Equal(1))

		_, err = conn.Exec(ctx, `update subscriptions set deletion_timestamp = now() where id = 'active-subscription'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(conn.QueryRow(ctx, `select count(*) from active_subscriptions where id = 'active-subscription'`).
			Scan(&activeSubscriptions)).To(Succeed())
		Expect(activeSubscriptions).To(Equal(0))
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})

	Describe("Model references", func() {
		BeforeEach(func(ctx context.Context) {
			Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
			_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
				values ('refs-tenant', 'refs-tenant', 'refs-tenant', 'system', '{}')`)
			Expect(err).ToNot(HaveOccurred())
			_, err = conn.Exec(ctx, `insert into models (id, name, tenant, creator, data)
				values ('granite-3b', 'granite-3b', 'refs-tenant', 'system', '{}')`)
			Expect(err).ToNot(HaveOccurred())
		})

		insertSubscription := func(ctx context.Context, id, refs string) error {
			_, err := conn.Exec(ctx, `insert into subscriptions (id, name, tenant, creator, data)
				values ($1, $1, 'refs-tenant', 'system', jsonb_build_object('spec', jsonb_build_object('model_refs', $2::jsonb)))`,
				id, refs)
			return err
		}

		countReferences := func(ctx context.Context, subscriptionID string) int {
			var count int
			Expect(conn.QueryRow(ctx, `select count(*) from subscription_models where subscription_id = $1`, subscriptionID).
				Scan(&count)).To(Succeed())
			return count
		}

		It("tracks only references to models in the subscription namespace", func(ctx context.Context) {
			Expect(insertSubscription(ctx, "refs-sub", `[{"name": "granite-3b"}, {"name": "external", "namespace": "other"}]`)).
				To(Succeed())
			Expect(countReferences(ctx, "refs-sub")).To(Equal(1))
		})

		It("rejects a reference to a model that does not exist", func(ctx context.Context) {
			err := insertSubscription(ctx, "refs-sub", `[{"name": "missing"}]`)
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue())
			Expect(pgErr.Code).To(Equal("Z0002"))
			Expect(pgErr.Message).To(Equal("model 'missing' does not exist or is being deleted"))
		})

		It("rejects deleting a referenced model until the subscription is deleted", func(ctx context.Context) {
			Expect(insertSubscription(ctx, "refs-sub", `[{"name": "granite-3b"}]`)).To(Succeed())

			_, err := conn.Exec(ctx, `update models set deletion_timestamp = now() where id = 'granite-3b'`)
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue())
			Expect(pgErr.Code).To(Equal("Z0003"))
			Expect(pgErr.Message).To(Equal("cannot delete model 'granite-3b': it is referenced by subscription 'refs-sub'"))

			_, err = conn.Exec(ctx, `update subscriptions set deletion_timestamp = now() where id = 'refs-sub'`)
			Expect(err).ToNot(HaveOccurred())
			Expect(countReferences(ctx, "refs-sub")).To(BeZero())
			_, err = conn.Exec(ctx, `update models set deletion_timestamp = now() where id = 'granite-3b'`)
			Expect(err).ToNot(HaveOccurred())
		})

		It("replaces the references when the model references change", func(ctx context.Context) {
			Expect(insertSubscription(ctx, "refs-sub", `[{"name": "granite-3b"}]`)).To(Succeed())
			_, err := conn.Exec(ctx, `update subscriptions
				set data = jsonb_build_object('spec', jsonb_build_object('model_refs', '[]'::jsonb))
				where id = 'refs-sub'`)
			Expect(err).ToNot(HaveOccurred())
			Expect(countReferences(ctx, "refs-sub")).To(BeZero())
		})
	})
})
