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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = DescribeMigration("Seed account permissions", func() {
	It("creates grantable system Roles and extends automation without changing human Role permissions", func(ctx context.Context) {
		var before []byte
		Expect(conn.QueryRow(ctx, `select data from roles where name = 'tenant-admin' and tenant = 'shared'`).Scan(&before)).To(Succeed())
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		var after []byte
		Expect(conn.QueryRow(ctx, `select data from roles where name = 'tenant-admin' and tenant = 'shared'`).Scan(&after)).To(Succeed())
		Expect(after).To(MatchJSON(before))

		permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
		Expect(err).NotTo(HaveOccurred())
		permissions := func(name, tenant string) []string {
			GinkgoHelper()
			var data []byte
			Expect(conn.QueryRow(ctx, `select data from roles where name = $1 and tenant = $2 and deletion_timestamp = 'epoch'`,
				name, tenant).Scan(&data)).To(Succeed())
			role := &privatev1.Role{}
			Expect(protojson.Unmarshal(data, role)).To(Succeed())
			methods, err := authz.ExpandPermissionRules(permissionCatalog, role.GetSpec().GetPermissions())
			Expect(err).NotTo(HaveOccurred(), name)
			return methods
		}
		for _, name := range []string{"platform-service", "kubernetes-emergency"} {
			Expect(permissions(name, "system")).To(ContainElements(
				"osac.private.v1.Capabilities/Get", "osac.public.v1.Clusters/Create", "grpc.reflection.v1.ServerReflection/ServerReflectionInfo"))
		}
		Expect(permissions("grpc-reflection", "system")).To(ConsistOf("grpc.reflection.v1.ServerReflection/ServerReflectionInfo"))
		Expect(permissions("aap-secret-reader", "system")).To(ConsistOf("osac.private.v1.Secrets/Get"))
		Expect(permissions("project-viewer", "system")).To(ConsistOf("osac.public.v1.Projects/Get"))
		Expect(permissions("project-manager", "system")).To(ConsistOf(
			"osac.public.v1.Projects/Get", "osac.public.v1.Projects/Update", "osac.public.v1.Projects/Delete",
			"osac.public.v1.ProjectMemberships/Create", "osac.public.v1.ProjectMemberships/Get",
			"osac.public.v1.ProjectMemberships/Update", "osac.public.v1.ProjectMemberships/Delete"))
		Expect(permissions("osac-csi-driver", "system")).To(ConsistOf(
			"osac.private.v1.Volumes/Create", "osac.private.v1.Volumes/Get",
			"osac.private.v1.Volumes/List", "osac.private.v1.Volumes/Delete"))
		automation := permissions("tenant-automation", "shared")
		Expect(automation).To(ContainElements(
			"osac.public.v1.Notifications/Get", "osac.public.v1.Notifications/List",
			"osac.public.v1.Notifications/Update", "osac.public.v1.Notifications/Delete", "osac.public.v1.QuotaUsage/Get"))
		Expect(automation).NotTo(ContainElement("osac.public.v1.Notifications/Create"))
		Expect(permissions("managed-tenant-admin", "system")).To(ContainElement("osac.public.v1.RoleBindings/Create"))
		Expect(permissions("managed-tenant-idp-manager", "system")).NotTo(ContainElement("osac.public.v1.RoleBindings/Create"))
	})
})
