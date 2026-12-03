/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// The seeded role IDs extended by the migration: tenant-user and tenant-idp-manager.
var extendedRoleIDs = []string{
	"019dd9f6-36cf-77bc-8041-c6a6a415c185", // tenant-user
	"019dd9f6-d573-beaa-41c5-96965e594cc6", // tenant-idp-manager
}

var _ = DescribeMigration("Preserve project role permissions", func() {
	It("grants project-manager methods to tenant users and IdP managers", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 166)).To(Succeed())

		for _, roleID := range extendedRoleIDs {
			rows, err := conn.Query(ctx, `
				select rule->>'service', rule->'methods'::text
				from roles, jsonb_array_elements(data #> '{spec,permissions}') as permissions(rule)
				where id = $1
					and rule->>'service' in ('osac.public.projects', 'osac.public.projectmemberships')
			`, roleID)
			Expect(err).ToNot(HaveOccurred())
			defer rows.Close()
			methods := map[string]string{}
			for rows.Next() {
				var service, ruleMethods string
				Expect(rows.Scan(&service, &ruleMethods)).To(Succeed())
				methods[service] = ruleMethods
			}
			Expect(rows.Err()).ToNot(HaveOccurred())
			Expect(methods).To(HaveLen(2), "role %s", roleID)
			Expect(methods["osac.public.projects"]).To(
				MatchJSON(`["get", "list", "update", "delete"]`), "role %s", roleID)
			Expect(methods["osac.public.projectmemberships"]).To(
				MatchJSON(`["create", "get", "list", "update", "delete"]`), "role %s", roleID)
		}
	})

	It("leaves every other role and every unrelated rule unchanged", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `create temporary table roles_before as table roles`)
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, 166)).To(Succeed())

		// No role other than the extended roles changes at all:
		var changed int
		Expect(conn.QueryRow(ctx, `
			select count(*) from roles_before previous
			join roles current on current.id = previous.id
			where previous.id not in ($1, $2)
				and current.data is distinct from previous.data
		`, extendedRoleIDs[0], extendedRoleIDs[1]).Scan(&changed)).To(Succeed())
		Expect(changed).To(BeZero())

		// The extended roles keep their rule count and order, and every rule that
		// the migration does not rewrite:
		Expect(conn.QueryRow(ctx, `
			select count(*) from roles_before previous
			join roles current on current.id = previous.id
			where previous.id in ($1, $2)
				and (
					select jsonb_agg(rule->>'service' order by position)
					from jsonb_array_elements(current.data #> '{spec,permissions}')
						with ordinality as permissions(rule, position)
				) is distinct from (
					select jsonb_agg(rule->>'service' order by position)
					from jsonb_array_elements(previous.data #> '{spec,permissions}')
						with ordinality as permissions(rule, position)
				)
		`, extendedRoleIDs[0], extendedRoleIDs[1]).Scan(&changed)).To(Succeed())
		Expect(changed).To(BeZero())

		Expect(conn.QueryRow(ctx, `
			select count(*) from roles_before previous
			join roles current on current.id = previous.id
			where previous.id in ($1, $2)
				and (
					select jsonb_agg(rule order by position)
					from jsonb_array_elements(current.data #> '{spec,permissions}')
						with ordinality as permissions(rule, position)
					where rule->>'service' not in ('osac.public.projects', 'osac.public.projectmemberships')
				) is distinct from (
					select jsonb_agg(rule order by position)
					from jsonb_array_elements(previous.data #> '{spec,permissions}')
						with ordinality as permissions(rule, position)
					where rule->>'service' not in ('osac.public.projects', 'osac.public.projectmemberships')
				)
		`, extendedRoleIDs[0], extendedRoleIDs[1]).Scan(&changed)).To(Succeed())
		Expect(changed).To(BeZero())
	})

	It("stores rules accepted by the running catalog", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 166)).To(Succeed())
		permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
		Expect(err).ToNot(HaveOccurred())

		rows, err := conn.Query(ctx, `select data from roles where id = any($1)`, extendedRoleIDs)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()
		for rows.Next() {
			var data []byte
			Expect(rows.Scan(&data)).To(Succeed())
			role := &privatev1.Role{}
			Expect(protojson.Unmarshal(data, role)).To(Succeed())
			for _, rule := range role.GetSpec().GetPermissions() {
				Expect(permissionCatalog.ValidateRule(rule.GetService(), rule.GetMethods())).
					To(Succeed(), "service %q", rule.GetService())
			}
		}
		Expect(rows.Err()).ToNot(HaveOccurred())
	})
})
