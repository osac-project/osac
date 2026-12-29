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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Seed cloud provider IdP manager", func() {
	It("seeds a shared role with only global IdP and role-binding permissions", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		var name, tenant string
		var permissions []byte
		Expect(conn.QueryRow(ctx, `select name, tenant, data #> '{spec,permissions}'
			from roles where id = '019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03'`).
			Scan(&name, &tenant, &permissions)).To(Succeed())
		Expect(name).To(Equal("cloud-provider-idp-manager"))
		Expect(tenant).To(Equal("shared"))
		Expect(string(permissions)).To(MatchJSON(`[
			{"service":"osac.public.identityproviders","methods":["create","delete","get","list","update"]},
			{"service":"osac.public.roles","methods":["create","delete","get","list","update"]},
			{"service":"osac.public.rolebindings","methods":["create","delete","get","list","update"]},
			{"service":"osac.public.users","methods":["get","list"]}
		]`))
	})
})
