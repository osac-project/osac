/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Add-on operator dependency index", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
	})

	It("creates the dependency lookup index", func(ctx context.Context) {
		var indexName string
		err := conn.QueryRow(ctx, `
			select indexname
			from pg_indexes
			where tablename = 'add_on_operators'
			  and indexname = 'add_on_operators_by_dependency'`).Scan(&indexName)
		Expect(err).ToNot(HaveOccurred())
		Expect(indexName).To(Equal("add_on_operators_by_dependency"))
	})
})
