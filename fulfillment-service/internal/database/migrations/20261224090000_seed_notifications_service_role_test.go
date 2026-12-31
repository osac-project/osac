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
	loadRole := func(ctx context.Context, id string) (name, tenant string, data []byte) {
		GinkgoHelper()
		Expect(conn.QueryRow(ctx, `select name, tenant, data from roles where id = $1`, id).
			Scan(&name, &tenant, &data)).To(Succeed())
		return name, tenant, data
	}

	expand := func(ctx context.Context, role *privatev1.Role) []string {
		GinkgoHelper()
		permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
		Expect(err).NotTo(HaveOccurred())
		methods, err := authz.ExpandPermissionRules(permissionCatalog, role.GetSpec().GetPermissions())
		Expect(err).NotTo(HaveOccurred())
		return methods
	}

	It("seeds the platform role bound to the notifications ingest client", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		name, tenant, data := loadRole(ctx, "9e0a1b2c-3d4e-4f5a-6b7c-8d9e0f1a2b3e")
		Expect(name).To(Equal("osac-notifications"))
		Expect(tenant).To(Equal("system"))

		role := &privatev1.Role{}
		Expect(protojson.Unmarshal(data, role)).To(Succeed())
		Expect(role.GetStatus().GetState()).To(Equal(privatev1.RoleState_ROLE_STATE_READY))

		// Expanding against the live proto catalog proves the seeded rules
		// name real services and methods, so the evaluator binding grants
		// exactly the ingest, subscription, delivery and user access the
		// runtime calls: inbox fan-out, subscription matching, delivery
		// creation, the worker's delivery status writes, and announcement
		// recipient resolution, which reads the tenant's users through
		// Users/List. The subscription status write lives only in the
		// dedicated role below, and the delivery read is absent because
		// the runtime never calls it.
		Expect(expand(ctx, role)).To(ConsistOf(
			"osac.private.v1.Notifications/Create",
			"osac.private.v1.NotificationSubscriptions/Get",
			"osac.private.v1.NotificationSubscriptions/List",
			"osac.private.v1.NotificationSubscriptionDeliveries/Create",
			"osac.private.v1.NotificationSubscriptionDeliveries/List",
			"osac.private.v1.NotificationSubscriptionDeliveries/Update",
			"osac.private.v1.Users/List",
		))
	})

	It("seeds the dedicated signing-secret reader role and nothing wider", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		name, tenant, data := loadRole(ctx, "5a5b5c5d-6e6f-4a5b-8c5d-9e5f0a5b5c5d")
		Expect(name).To(Equal("osac-notifications-secret-reader"))
		Expect(tenant).To(Equal("system"))

		role := &privatev1.Role{}
		Expect(protojson.Unmarshal(data, role)).To(Succeed())
		Expect(role.GetStatus().GetState()).To(Equal(privatev1.RoleState_ROLE_STATE_READY))

		// The only Secrets access the notifications client gets. It is
		// assigned on Secrets/Get alone, and the ingest role above must
		// never grow Secret permissions of its own.
		Expect(expand(ctx, role)).To(ConsistOf("osac.private.v1.Secrets/Get"))
	})

	It("seeds the dedicated subscription status-writer role and nothing wider", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		name, tenant, data := loadRole(ctx, "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d")
		Expect(name).To(Equal("osac-notifications-subscription-status-writer"))
		Expect(tenant).To(Equal("system"))

		role := &privatev1.Role{}
		Expect(protojson.Unmarshal(data, role)).To(Succeed())
		Expect(role.GetStatus().GetState()).To(Equal(privatev1.RoleState_ROLE_STATE_READY))

		// The only subscription write the notifications client gets. It is
		// assigned on NotificationSubscriptions/Update alone, the ingest
		// role above stays read-only on subscriptions, and the server
		// denies every update path except the two status fields.
		Expect(expand(ctx, role)).To(ConsistOf("osac.private.v1.NotificationSubscriptions/Update"))
	})
})
