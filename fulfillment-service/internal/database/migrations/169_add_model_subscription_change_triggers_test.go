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

var _ = DescribeMigration("Add model and subscription change triggers", func() {
	It("publishes model and subscription writes to the changes table", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 169)).To(Succeed())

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

		before = after
		_, err = conn.Exec(ctx, `insert into subscriptions (id, name, tenant, creator, data)
			values ('subscription-trigger-test', 'subscription-trigger-test', 'trigger-test', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		Expect(conn.QueryRow(ctx, `select count(*) from changes`).Scan(&after)).To(Succeed())
		Expect(after).To(Equal(before+1), "one change event is emitted for a subscription insert")

		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})
})
