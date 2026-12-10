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

var _ = DescribeMigration("Add model and subscription active tables", func() {
	It("tracks active models and subscriptions and removes soft-deleted rows", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 168)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('active-test-tenant', 'active-test-tenant', 'active-test-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values ('active-test-project', 'active-test-tenant', 'active-test-project', 'active-test-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `insert into models (id, name, tenant, project, creator, data)
			values ('active-model', 'active-model', 'active-test-tenant', 'active-test-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, project, creator, data)
			values ('active-subscription', 'active-subscription', 'active-test-tenant', 'active-test-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var activeModels, activeSubscriptions int
		Expect(conn.QueryRow(ctx, `select count(*) from active_models where id = 'active-model'`).Scan(&activeModels)).
			To(Succeed())
		Expect(conn.QueryRow(ctx, `select count(*) from active_subscriptions where id = 'active-subscription'`).
			Scan(&activeSubscriptions)).To(Succeed())
		Expect(activeModels).To(Equal(1))
		Expect(activeSubscriptions).To(Equal(1))

		_, err = conn.Exec(ctx, `update models set deletion_timestamp = now() where id = 'active-model'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update subscriptions set deletion_timestamp = now() where id = 'active-subscription'`)
		Expect(err).ToNot(HaveOccurred())

		Expect(conn.QueryRow(ctx, `select count(*) from active_models where id = 'active-model'`).Scan(&activeModels)).
			To(Succeed())
		Expect(conn.QueryRow(ctx, `select count(*) from active_subscriptions where id = 'active-subscription'`).
			Scan(&activeSubscriptions)).To(Succeed())
		Expect(activeModels).To(Equal(0))
		Expect(activeSubscriptions).To(Equal(0))
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})
})
