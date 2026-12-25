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

var _ = DescribeMigration("Drop installation settings provisioning enabled", func() {
	BeforeEach(func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into installation_settings (provisioning_enabled, enabled_services, release)
			values (true, '{vmaas,bmaas}', '0.2.0')`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("drops the column and keeps the stored services and release", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		var exists bool
		Expect(conn.QueryRow(ctx, `
			select exists (
				select 1 from information_schema.columns
				where table_name = 'installation_settings' and column_name = 'provisioning_enabled'
			)`).Scan(&exists)).To(Succeed())
		Expect(exists).To(BeFalse())

		var services []string
		var release string
		Expect(conn.QueryRow(ctx, `select enabled_services, release from installation_settings`).
			Scan(&services, &release)).To(Succeed())
		Expect(services).To(Equal([]string{"vmaas", "bmaas"}))
		Expect(release).To(Equal("0.2.0"))

		_, err := conn.Exec(ctx, `insert into installation_settings (id) values (2)`)
		Expect(err).To(HaveOccurred())
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})
})
