/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = DescribeMigration("Seed tenant workload roles", func() {
	DescribeTable("seeds shared roles with only their public workload permissions",
		func(ctx SpecContext, hasNameConflict bool) {
			if hasNameConflict {
				_, err := conn.Exec(ctx, `
					insert into tenants (id, name, tenant, data)
					values ('acme', 'acme', 'acme', '{}');
					insert into roles (id, name, tenant, data)
					values ('acme-cluster-viewer', 'cluster-viewer', 'acme',
					  '{"spec":{"title":"Acme cluster viewer","permissions":[{"service":"osac.public.clusters","methods":["get"]}]}}');
				`)
				Expect(err).NotTo(HaveOccurred())
			}
			_, err := conn.Exec(ctx, `create temporary table roles_before as table roles`)
			Expect(err).NotTo(HaveOccurred())

			Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

			var changed int
			Expect(conn.QueryRow(ctx, `
				select count(*) from roles_before as previous
				left join roles as current on current.id = previous.id
				where to_jsonb(current) is distinct from to_jsonb(previous)
			`).Scan(&changed)).To(Succeed())
			Expect(changed).To(BeZero(), "preexisting roles must be preserved")

			expected := map[string][]string{}
			for name, service := range map[string]string{
				"cluster":             "Clusters",
				"compute-instance":    "ComputeInstances",
				"bare-metal-instance": "BareMetalInstances",
				"volume":              "Volumes",
			} {
				prefix := "osac.public.v1." + service + "/"
				expected[name+"-viewer"] = []string{prefix + "Get", prefix + "List"}
				expected[name+"-editor"] = []string{
					prefix + "Create", prefix + "Delete", prefix + "Get", prefix + "List", prefix + "Update",
				}
			}
			if hasNameConflict {
				delete(expected, "cluster-viewer")
			}

			permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
			Expect(err).NotTo(HaveOccurred())
			rows, err := conn.Query(ctx, `
				select name, tenant, data from roles
				where id not in (select id from roles_before)
			`)
			Expect(err).NotTo(HaveOccurred())
			defer rows.Close()
			actual := map[string][]string{}
			for rows.Next() {
				var name, tenant string
				var data []byte
				Expect(rows.Scan(&name, &tenant, &data)).To(Succeed())
				Expect(tenant).To(Equal("shared"), "role %q", name)
				role := &privatev1.Role{}
				Expect(protojson.Unmarshal(data, role)).To(Succeed(), "role %q", name)
				Expect(role.GetStatus().GetState()).To(Equal(privatev1.RoleState_ROLE_STATE_READY), "role %q", name)
				Expect(role.GetSpec().GetTitle()).NotTo(BeEmpty(), "role %q", name)
				Expect(role.GetSpec().GetDescription()).NotTo(BeEmpty(), "role %q", name)
				rules := role.GetSpec().GetPermissions()
				Expect(rules).To(HaveLen(1), "role %q", name)
				methods, err := authz.ExpandPermissionRules(permissionCatalog, rules)
				Expect(err).NotTo(HaveOccurred(), "role %q", name)
				actual[name] = methods
			}
			Expect(rows.Err()).NotTo(HaveOccurred())
			Expect(actual).To(Equal(expected))
		},
		Entry("when all names are available", false),
		Entry("when a tenant already owns the cluster-viewer name", true),
	)
})
