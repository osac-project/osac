/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is
distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or
implied. See the License for the specific language governing permissions and limitations under the
License.
*/

package servers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

var _ = Describe("Quota warnings", func() {
	const dimension = "storage.slow.gib"

	// seedTightenedProject seeds the world a new default can tighten: the project team with
	// its own limit of twenty of the dimension, a threshold of eighty percent, and a volume of
	// sixteen above that threshold. No default covers the dimension, so the project's own
	// limit is the one that binds it.
	seedTightenedProject := func() {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx,
			`insert into projects (id, tenant, project, name, creator, data)
			values (uuidv7(), $1, ''::ltree, 'team'::ltree, 'system', '{}')`, testTenant)
		Expect(err).ToNot(HaveOccurred())
		insertQuotaLimit(testTenant, "team", dimension, 20)
		insertRow("quota_thresholds", "threshold-team", testTenant, "team",
			`{"spec":{"dimension":"`+dimension+`","percent":80}}`)
		insertRow("volumes", "vol-team", testTenant, "team",
			`{"spec":{"storage_tier":"slow","size_gib":16}}`)
	}

	// setDefault writes the default limit of the dimension, the way a provider seeds one.
	setDefault := func(value int64) {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx,
			`insert into quota_default_limits (id, name, creator, data)
			values ($1, $2, 'system', jsonb_build_object('spec', jsonb_build_object(
			'dimension', $3::text, 'value', $4::text)))`,
			"default-"+dimension, quotaNameFromDimension(dimension), dimension,
			fmt.Sprint(value))
		Expect(err).ToNot(HaveOccurred())
	}

	// insertUser seeds one live human user. The name is the sanitized
	// metadata.name; the username is the login the inbox recipient id must carry.
	insertUser := func(id, name, username, tenant string) {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx,
			`insert into users (id, name, tenant, data)
			values ($1, $2, $3, jsonb_build_object('spec',
			jsonb_build_object('username', $4::text)))`,
			id, name, tenant, username)
		Expect(err).ToNot(HaveOccurred())
	}

	// insertRoleBinding binds user references to a role in tenant. The references
	// carry the canonical id and sanitized name, the way the API stores them.
	insertRoleBinding := func(id, tenant, roleID string, refs []map[string]string) {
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

	// seedTenantAdmin seeds one live user and a tenant-admin binding referencing
	// it by id. The name is the sanitized metadata.name, which may differ from
	// the login username.
	seedTenantAdmin := func(bindingID, userID, name, login string) {
		insertUser(userID, name, login, testTenant)
		insertRoleBinding(bindingID, testTenant, auth.TenantAdminRoleID,
			[]map[string]string{{"id": userID, "name": name}})
	}

	// notificationOutbox returns the enqueued notification payloads of the test tenant.
	notificationOutbox := func() []map[string]any {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		rows, err := tx.Query(ctx,
			`select data from notification_outbox where tenant = $1 order by created_at, id`, testTenant)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()
		var result []map[string]any
		for rows.Next() {
			var data []byte
			Expect(rows.Scan(&data)).To(Succeed())
			payload := map[string]any{}
			Expect(json.Unmarshal(data, &payload)).To(Succeed())
			result = append(result, payload)
		}
		Expect(rows.Err()).To(Succeed())
		return result
	}

	// crossThreshold runs the warning of a default that tightens the seeded project.
	crossThreshold := func() {
		setDefault(10)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 0)).To(Succeed())
	}

	// quotaWarningDetails returns the details of the single quota warning
	// waiting in the notification outbox.
	quotaWarningDetails := func() map[string]any {
		rows := notificationOutbox()
		Expect(rows).To(HaveLen(1))
		Expect(rows[0]["kind"]).To(Equal("quota"))
		Expect(rows[0]["type_name"]).To(Equal("warning"))
		details, ok := rows[0]["details"].(map[string]any)
		Expect(ok).To(BeTrue())
		return details
	}

	It("warns the project a new default tightens below its own limit", func() {
		seedTightenedProject()
		// The default arrives where none existed, and its ten is tighter than the
		// project's own twenty, so the usage of sixteen crosses the eighty percent:
		setDefault(10)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 0)).To(Succeed())

		details := quotaWarningDetails()
		Expect(details["project"]).To(Equal("team"))
		Expect(details["dimension"]).To(Equal(dimension))
		Expect(details["percent"]).To(Equal("80"))
		Expect(details["usage"]).To(Equal("16"))
		Expect(details["limit"]).To(Equal("10"))
	})

	It("writes no warning when the new default is looser than the project's own limit", func() {
		seedTightenedProject()
		// The default's twenty-five leaves the project's own twenty binding it, exactly as
		// before the change:
		setDefault(25)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 0)).To(Succeed())
		Expect(notificationOutbox()).To(BeEmpty())
	})

	It("writes no warning for a tenant whose override keeps its limit", func() {
		// The tenant's own override replaces the default, so a smaller default moves
		// nothing the tenant is held to. The tenant-scoped threshold and the usage above it
		// would warn if the default applied:
		insertQuotaLimit(testTenant, "", dimension, 30)
		insertRow("quota_thresholds", "threshold-tenant", testTenant, "",
			`{"spec":{"dimension":"`+dimension+`","percent":80}}`)
		insertRow("volumes", "vol-tenant", testTenant, "",
			`{"spec":{"storage_tier":"slow","size_gib":16}}`)
		setDefault(10)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 0)).To(Succeed())
		Expect(notificationOutbox()).To(BeEmpty())
	})

	It("warns when a lowered default tightens a scope it already bound", func() {
		seedTightenedProject()
		// The default of ten binds the project, below its own twenty, and the change lowers
		// it to five:
		setDefault(5)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 10)).To(Succeed())

		details := quotaWarningDetails()
		Expect(details["dimension"]).To(Equal(dimension))
		Expect(details["percent"]).To(Equal("80"))
		Expect(details["usage"]).To(Equal("16"))
		Expect(details["limit"]).To(Equal("5"))
	})

	It("notifies the tenant admins, and only them, when a threshold is crossed", func() {
		seedTightenedProject()
		// The first admin's sanitized name differs from their login, so the
		// recipients must be logins, not binding names.
		seedTenantAdmin("admin-binding-a", "admin-user-a", "tenant1-admin", "tenant1_admin")
		seedTenantAdmin("admin-binding-b", "admin-user-b", "bob", "bob")
		crossThreshold()

		rows := notificationOutbox()
		Expect(rows).To(HaveLen(1))
		payload := rows[0]
		Expect(payload["kind"]).To(Equal("quota"))
		Expect(payload["type_name"]).To(Equal("warning"))
		Expect(payload["severity"]).To(Equal("warning"))
		Expect(payload["recipients"]).To(Equal([]any{"bob", "tenant1_admin"}))
		Expect(payload["match_subscriptions"]).To(BeTrue())
		Expect(payload["title"]).To(ContainSubstring(dimension))
		details, ok := payload["details"].(map[string]any)
		Expect(ok).To(BeTrue())
		Expect(details["dimension"]).To(Equal(dimension))
		Expect(details["percent"]).To(Equal("80"))
		Expect(details["usage"]).To(Equal("16"))
		Expect(details["limit"]).To(Equal("10"))
	})

	It("still records the event when the tenant has no admins", func() {
		seedTightenedProject()
		// The recipient-less warning is a normal state, not an error, so it is
		// logged at Info and the enforcement path still succeeds:
		var logOutput bytes.Buffer
		captured := slog.New(slog.NewTextHandler(&logOutput, &slog.HandlerOptions{Level: slog.LevelInfo}))
		setDefault(10)
		enforcer, err := newQuotaEnforcer(captured, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 0)).To(Succeed())

		rows := notificationOutbox()
		Expect(rows).To(HaveLen(1))
		Expect(rows[0]["type_name"]).To(Equal("warning"))
		Expect(rows[0]).ToNot(HaveKey("recipients"))
		Expect(logOutput.String()).To(ContainSubstring("INFO"))
		Expect(logOutput.String()).To(ContainSubstring(testTenant))
		Expect(logOutput.String()).To(ContainSubstring("team"))
		Expect(logOutput.String()).To(ContainSubstring(dimension))
	})

	Describe("TenantAdminUsernames", func() {
		It("returns the login usernames bound to the tenant-admin role in the tenant", func() {
			seedTenantAdmin("helper-binding-a", "helper-admin-user-a", "tenant1-admin", "tenant1_admin")
			seedTenantAdmin("helper-binding-b", "helper-admin-user-b", "bob", "bob")

			// A different role, a deleted binding, a deleted user, and another
			// tenant's admins don't count:
			insertUser("helper-reader-user", "carol", "carol", testTenant)
			insertRoleBinding("helper-reader-binding", testTenant,
				"019dd9f6-36ce-78fc-96d8-b87cf58bf14c",
				[]map[string]string{{"id": "helper-reader-user", "name": "carol"}})
			seedTenantAdmin("helper-deleted-binding", "helper-deleted-user", "dave", "dave")
			seedTenantAdmin("helper-gone-binding", "helper-gone-user", "erin", "erin")
			createTenant("other-tenant")
			insertUser("helper-other-user", "frank", "frank", "other-tenant")
			insertRoleBinding("helper-binding-other", "other-tenant", auth.TenantAdminRoleID,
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

			recipients, err := auth.TenantAdminUsernames(ctx, testTenant)
			Expect(err).ToNot(HaveOccurred())
			Expect(recipients).To(Equal([]string{"bob", "tenant1_admin"}))
		})
	})
})
