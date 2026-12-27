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

var _ = DescribeMigration("Drop network classes", func() {
	BeforeEach(func(ctx context.Context) {
		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('nc-tenant', 'nc-tenant', 'nc-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, project, name, creator, data)
			values (uuidv7(), 'nc-tenant', ''::ltree, 'docs'::ltree, 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into network_classes (id, tenant, name, data)
			values ('nc-1', 'shared', 'default', '{}')`)
		Expect(err).ToNot(HaveOccurred())
	})

	// Archived rows carry a real deletion time; live rows keep the 'epoch' marker.
	deletionTimestamp := func(table string) string {
		if table == "archived_documents" {
			return "2026-01-01T00:00:00Z"
		}
		return "epoch"
	}

	insertDocument := func(ctx context.Context, table, id, name, owner string) {
		_, err := conn.Exec(ctx, `insert into `+table+`
			(id, name, tenant, project, creation_timestamp, deletion_timestamp, data)
			values ($1, $2, 'nc-tenant', ''::ltree, now(), $3::timestamptz, $4::jsonb)`,
			id, name, deletionTimestamp(table), `{"spec": {"owner": `+owner+`}}`)
		Expect(err).ToNot(HaveOccurred())
	}

	countDocuments := func(ctx context.Context, table, id string) int {
		var count int
		Expect(conn.QueryRow(ctx, `select count(*) from `+table+` where id = $1`, id).Scan(&count)).To(Succeed())
		return count
	}

	It("removes the NetworkClass tables", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		for _, table := range []string{"network_classes", "archived_network_classes", "active_network_classes"} {
			var exists bool
			Expect(conn.QueryRow(ctx, "select to_regclass($1) is not null", table).Scan(&exists)).To(Succeed())
			Expect(exists).To(BeFalse(), table)
		}
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})

	It("deletes documents owned by a NetworkClass and keeps the others", func(ctx context.Context) {
		for _, table := range []string{"documents", "archived_documents"} {
			insertDocument(ctx, table, table+"-nc", "nc-guide", `{"network_class": {"id": "nc-1"}}`)
			insertDocument(ctx, table, table+"-vn", "vn-guide", `{"virtual_network": {"id": "vn-1"}}`)
		}

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		for _, table := range []string{"documents", "archived_documents"} {
			Expect(countDocuments(ctx, table, table+"-nc")).To(BeZero(), table)
			Expect(countDocuments(ctx, table, table+"-vn")).To(Equal(1), table)
		}
		Expect(countDocuments(ctx, "active_documents", "documents-vn")).To(Equal(1))
	})
})
