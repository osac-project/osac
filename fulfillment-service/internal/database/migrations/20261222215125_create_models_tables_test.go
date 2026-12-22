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

var _ = DescribeMigration("Create models tables", func() {
	It("stores active models and archived model records", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('models-tenant', 'models-tenant', 'models-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values ('models-project', 'models-tenant', 'models-project', 'models-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `insert into models (id, name, tenant, project, creator, data)
			values ('model-1', 'model-one', 'models-tenant', 'models-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var name string
		Expect(conn.QueryRow(ctx, `select name from models where id = 'model-1'`).Scan(&name)).To(Succeed())
		Expect(name).To(Equal("model-one"))

		_, err = conn.Exec(ctx, `insert into archived_models
			(id, name, creation_timestamp, deletion_timestamp, tenant, data)
			values ('archived-model-1', 'model-one', now(), now(), 'models-tenant', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var archivedCount int
		Expect(conn.QueryRow(ctx, `select count(*) from archived_models where id = 'archived-model-1'`).Scan(&archivedCount)).
			To(Succeed())
		Expect(archivedCount).To(Equal(1))
	})

	It("enforces unique names for active models and allows reuse after deletion", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('models-tenant', 'models-tenant', 'models-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values ('models-project', 'models-tenant', 'models-project', 'models-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into models (id, name, tenant, project, creator, data)
			values ('model-1', 'reusable-name', 'models-tenant', 'models-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `insert into models (id, name, tenant, project, creator, data)
			values ('model-2', 'reusable-name', 'models-tenant', 'models-project', 'system', '{}')`)
		Expect(err).To(HaveOccurred())

		_, err = conn.Exec(ctx, `update models set deletion_timestamp = now() where id = 'model-1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into models (id, name, tenant, project, creator, data)
			values ('model-3', 'reusable-name', 'models-tenant', 'models-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("publishes model writes to the changes table", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('trigger-test', 'trigger-test', 'trigger-test', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var before, after int
		Expect(conn.QueryRow(ctx, `select count(*) from changes`).Scan(&before)).To(Succeed())
		_, err = conn.Exec(ctx, `insert into models (id, name, tenant, creator, data)
			values ('model-trigger-test', 'model-trigger-test', 'trigger-test', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		Expect(conn.QueryRow(ctx, `select count(*) from changes`).Scan(&after)).To(Succeed())
		Expect(after).To(Equal(before+1), "one change event is emitted for a model insert")
	})

	It("tracks active models and removes soft-deleted rows", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('active-test-tenant', 'active-test-tenant', 'active-test-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values ('active-test-project', 'active-test-tenant', 'active-test-project', 'active-test-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into models (id, name, tenant, project, creator, data)
			values ('active-model', 'active-model', 'active-test-tenant', 'active-test-project', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var activeModels int
		Expect(conn.QueryRow(ctx, `select count(*) from active_models where id = 'active-model'`).Scan(&activeModels)).
			To(Succeed())
		Expect(activeModels).To(Equal(1))

		_, err = conn.Exec(ctx, `update models set deletion_timestamp = now() where id = 'active-model'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(conn.QueryRow(ctx, `select count(*) from active_models where id = 'active-model'`).Scan(&activeModels)).
			To(Succeed())
		Expect(activeModels).To(Equal(0))
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})
})
