//
// Copyright (c) 2026 Red Hat, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create notification_outbox table", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
            values ('outbox-tenant', 'outbox-tenant', 'outbox-tenant', 'system', '{}')
            on conflict do nothing`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("stores outbox rows keyed by id", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `insert into notification_outbox (tenant, data)
			values ('outbox-tenant', '{"type_name":"resource_ready"}')`)
		Expect(err).ToNot(HaveOccurred())

		var count int
		Expect(conn.QueryRow(ctx, `select count(*) from notification_outbox where tenant = 'outbox-tenant'`).
			Scan(&count)).To(Succeed())
		Expect(count).To(Equal(1))
	})
})
