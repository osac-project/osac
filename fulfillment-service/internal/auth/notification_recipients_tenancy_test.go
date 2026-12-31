/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

var _ = Describe("Notification recipients tenancy", Ordered, func() {
	var (
		server *database.Container
	)

	// withDb is for the AroundNode decorator. It starts a shared database container on first use, then gives each
	// test a fresh instance, pool, transaction manager, and a transaction in the context.
	withDb := func(ctx context.Context, body func(ctx context.Context)) {
		var err error

		// Start the database server if needed. This is shared by all the tests.
		if server == nil {
			server, err = database.NewContainer().
				SetLogger(logger).
				Build()
			Expect(err).ToNot(HaveOccurred())
			err = server.Start(ctx)
			Expect(err).ToNot(HaveOccurred())
		}

		// Create the database instance, database connection pool and transaction manager:
		db, err := server.NewInstance().
			Build()
		Expect(err).ToNot(HaveOccurred())
		defer func() {
			err := db.Close(ctx)
			Expect(err).ToNot(HaveOccurred())
		}()
		pool, err := db.Pool(ctx)
		Expect(err).ToNot(HaveOccurred())
		defer func() {
			pool.Close()
		}()
		tm, err := database.NewTxManager().
			SetLogger(logger).
			SetPool(pool).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Create a new transaction and add it to the context:
		tx, err := tm.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		defer func() {
			err := tx.End(ctx)
			Expect(err).ToNot(HaveOccurred())
		}()
		ctx = database.TxIntoContext(ctx, tx)
		body(ctx)
	}

	AfterAll(func(ctx context.Context) {
		// Stop the database server:
		if server != nil {
			err := server.Stop(ctx)
			Expect(err).ToNot(HaveOccurred())
		}
	})

	Describe("TenantAdminUsernames", AroundNode(withDb), func() {
		const testTenant = "test-tenant"

		// createTenant inserts a tenant row. The database trigger automatically creates the default project
		// for the tenant.
		createTenant := func(ctx context.Context, name string) {
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(
				ctx,
				`
				insert into tenants (
					id,
					tenant,
					name,
					data
				)
				values (
					$1,
					$2,
					$3,
					'{}'
				)`,
				name, name, name,
			)
			Expect(err).ToNot(HaveOccurred())
		}

		// insertUser seeds one live human user. The name is the sanitized
		// metadata.name; the username is the login the inbox recipient id must
		// carry; enabled mirrors the provisioned spec the authorization path
		// requires.
		insertUser := func(ctx context.Context, id, name, username, tenant string, enabled bool) {
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`insert into users (id, name, tenant, data)
				values ($1, $2, $3, jsonb_build_object('spec',
				jsonb_build_object('username', $4::text, 'enabled', $5::boolean)))`,
				id, name, tenant, username, enabled)
			Expect(err).ToNot(HaveOccurred())
		}

		// insertRoleBinding binds user references to a role in tenant. The references
		// carry the canonical id and sanitized name, the way the API stores them.
		insertRoleBinding := func(ctx context.Context, id, tenant, roleID string, refs []map[string]string) {
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			refsJSON, err := json.Marshal(refs)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`insert into role_bindings (id, name, tenant, data)
				values ($1, $1, $2, jsonb_build_object('spec', jsonb_build_object(
				'role', jsonb_build_object('id', $3::text), 'users', $4::jsonb)))`,
				id, tenant, roleID, refsJSON)
			Expect(err).ToNot(HaveOccurred())
		}

		// seedTenantAdmin seeds one enabled user and a tenant-admin binding
		// referencing it by id. The name is the sanitized metadata.name, which
		// may differ from the login username.
		seedTenantAdmin := func(ctx context.Context, bindingID, userID, name, login string) {
			insertUser(ctx, userID, name, login, testTenant, true)
			insertRoleBinding(ctx, bindingID, testTenant, TenantAdminRoleID,
				[]map[string]string{{"id": userID, "name": name}})
		}

		It("returns the login usernames of the enabled users bound to the tenant-admin role in the tenant", func(ctx context.Context) {
			createTenant(ctx, testTenant)
			// The first admin's sanitized name differs from their login, so the
			// recipients must be logins, not binding names.
			seedTenantAdmin(ctx, "helper-binding-a", "helper-admin-user-a", "tenant1-admin", "tenant1_admin")
			seedTenantAdmin(ctx, "helper-binding-b", "helper-admin-user-b", "bob", "bob")

			// A different role, a disabled admin, a deleted binding, a deleted
			// user, and another tenant's admins don't count:
			insertUser(ctx, "helper-reader-user", "carol", "carol", testTenant, true)
			insertRoleBinding(ctx, "helper-reader-binding", testTenant,
				humanRoleIDs[TenantReaderRole],
				[]map[string]string{{"id": "helper-reader-user", "name": "carol"}})
			insertUser(ctx, "helper-disabled-user", "grace", "grace", testTenant, false)
			insertRoleBinding(ctx, "helper-disabled-binding", testTenant, TenantAdminRoleID,
				[]map[string]string{{"id": "helper-disabled-user", "name": "grace"}})
			seedTenantAdmin(ctx, "helper-deleted-binding", "helper-deleted-user", "dave", "dave")
			seedTenantAdmin(ctx, "helper-gone-binding", "helper-gone-user", "erin", "erin")
			createTenant(ctx, "other-tenant")
			insertUser(ctx, "helper-other-user", "frank", "frank", "other-tenant", true)
			insertRoleBinding(ctx, "helper-binding-other", "other-tenant", TenantAdminRoleID,
				[]map[string]string{{"id": "helper-other-user", "name": "frank"}})
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`update role_bindings set deletion_timestamp = now() where id = $1`,
				"helper-deleted-binding")
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`update users set deletion_timestamp = now() where id = $1`,
				"helper-gone-user")
			Expect(err).ToNot(HaveOccurred())

			recipients, err := TenantAdminUsernames(ctx, testTenant)
			Expect(err).ToNot(HaveOccurred())
			Expect(recipients).To(Equal([]string{"bob", "tenant1_admin"}))
		})
	})
})
