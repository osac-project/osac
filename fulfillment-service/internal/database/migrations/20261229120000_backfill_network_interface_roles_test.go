/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Backfill network interface roles", func() {
	It("stores the defaults of older records without publishing changes", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into virtual_networks (id, name, tenant, data) values
				('vn-old', 'vn-old', 'system', '{"spec":{"ipv4_cidr":"10.0.0.0/16"}}'),
				('vn-secondary', 'vn-secondary', 'system',
					'{"spec":{"interface_role":"VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY"}}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `
			insert into subnets (id, name, tenant, data) values
				('subnet-old', 'subnet-old', 'system',
					'{"spec":{"ipv4_cidr":"10.0.1.0/24","virtual_network":{"id":"vn-old"}}}'),
				('subnet-static', 'subnet-static', 'system',
					'{"spec":{"ipv4_address_assignment":"SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC",
						"virtual_network":{"id":"vn-secondary"}}}')`)
		Expect(err).ToNot(HaveOccurred())
		countChanges := func() (count int) {
			GinkgoHelper()
			Expect(conn.QueryRow(ctx, `select count(*) from changes`).Scan(&count)).To(Succeed())
			return
		}
		before := countChanges()

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		const (
			virtualNetworkData = `select data::text from virtual_networks where id = $1`
			subnetData         = `select data::text from subnets where id = $1`
		)
		data := func(query, id string) (result string) {
			GinkgoHelper()
			Expect(conn.QueryRow(ctx, query, id).Scan(&result)).To(Succeed())
			return
		}
		Expect(data(virtualNetworkData, "vn-old")).To(MatchJSON(
			`{"spec":{"ipv4_cidr":"10.0.0.0/16","interface_role":"VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY"}}`))
		Expect(data(virtualNetworkData, "vn-secondary")).To(MatchJSON(
			`{"spec":{"interface_role":"VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY"}}`))
		Expect(data(subnetData, "subnet-old")).To(MatchJSON(
			`{"spec":{"ipv4_cidr":"10.0.1.0/24","virtual_network":{"id":"vn-old"},
				"ipv4_address_assignment":"SUBNET_IPV4_ADDRESS_ASSIGNMENT_DHCP"}}`))
		Expect(data(subnetData, "subnet-static")).To(MatchJSON(
			`{"spec":{"ipv4_address_assignment":"SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC",
				"virtual_network":{"id":"vn-secondary"}}}`))
		Expect(countChanges()).To(Equal(before))

		By("publishing later changes again")
		_, err = conn.Exec(ctx, `update virtual_networks set data = data where id = 'vn-old'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update subnets set data = data where id = 'subnet-old'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(countChanges()).To(Equal(before + 2))
	})
})
