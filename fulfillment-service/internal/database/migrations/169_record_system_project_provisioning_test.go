//
// Copyright (c) 2026 Red Hat, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
// an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
// specific language governing permissions and limitations under the License.
//

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Record system project provisioning", func() {
	It("keeps an existing system project without creation provenance", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, project, data)
			values ('tenant-a', 'tenant-a', 'tenant-a', '', '{}')`)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, `insert into projects (id, tenant, name, project, data)
			values ('legacy-system', 'tenant-a', 'system', '', '{}')`)
		Expect(err).NotTo(HaveOccurred())
		Expect(tool.Migrate(ctx, 168)).To(Succeed())

		var provisioned bool
		Expect(conn.QueryRow(ctx, `select system_provisioned from projects where id = 'legacy-system'`).
			Scan(&provisioned)).To(Succeed())
		Expect(provisioned).To(BeFalse())
	})
})
