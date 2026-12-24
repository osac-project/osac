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
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = DescribeMigration("Seed notifications service role", func() {
	It("seeds the platform role bound to the notifications ingest client", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		var name, tenant string
		var data []byte
		Expect(conn.QueryRow(ctx, `select name, tenant, data
			from roles where id = '9e0a1b2c-3d4e-4f5a-6b7c-8d9e0f1a2b3e'`).
			Scan(&name, &tenant, &data)).To(Succeed())
		Expect(name).To(Equal("osac-notifications"))
		Expect(tenant).To(Equal("system"))

		role := &privatev1.Role{}
		Expect(protojson.Unmarshal(data, role)).To(Succeed())
		Expect(role.GetStatus().GetState()).To(Equal(privatev1.RoleState_ROLE_STATE_READY))

		// Expanding against the live proto catalog proves the seeded rules
		// name real services and methods, so the evaluator binding grants
		// exactly the ingest, subscription and delivery access above.
		permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
		Expect(err).NotTo(HaveOccurred())
		methods, err := authz.ExpandPermissionRules(permissionCatalog, role.GetSpec().GetPermissions())
		Expect(err).NotTo(HaveOccurred())
		Expect(methods).To(ConsistOf(
			"osac.private.v1.Notifications/Create",
			"osac.private.v1.NotificationSubscriptions/Get",
			"osac.private.v1.NotificationSubscriptions/List",
			"osac.private.v1.NotificationSubscriptionDeliveries/Get",
			"osac.private.v1.NotificationSubscriptionDeliveries/List",
			"osac.private.v1.NotificationSubscriptionDeliveries/Update",
		))
	})
})
