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
	"encoding/json"
	"fmt"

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

	// insertTenantAdminBinding binds usernames to the built-in tenant-admin role in tenant.
	insertTenantAdminBinding := func(id, tenant string, usernames ...string) {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		users := make([]map[string]string, len(usernames))
		for i, username := range usernames {
			users[i] = map[string]string{"name": username}
		}
		usersJSON, err := json.Marshal(users)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx,
			`insert into role_bindings (id, name, tenant, data)
			values ($1, $1, $2, jsonb_build_object('spec', jsonb_build_object(
			'role', jsonb_build_object('id', $3::text), 'users', $4::jsonb)))`,
			id, tenant, auth.TenantAdminRoleID, usersJSON)
		Expect(err).ToNot(HaveOccurred())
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

	outbox := func() []map[string]any {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		rows, err := tx.Query(ctx,
			`select tenant, project::text, data from quota_outbox order by created_at, id`)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()
		var result []map[string]any
		for rows.Next() {
			var tenant, project, data string
			Expect(rows.Scan(&tenant, &project, &data)).To(Succeed())
			result = append(result, map[string]any{
				"tenant": tenant, "project": project, "data": data,
			})
		}
		Expect(rows.Err()).To(Succeed())
		return result
	}

	It("warns the project a new default tightens below its own limit", func() {
		seedTightenedProject()
		// The default arrives where none existed, and its ten is tighter than the
		// project's own twenty, so the usage of sixteen crosses the eighty percent:
		setDefault(10)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 0)).To(Succeed())

		rows := outbox()
		Expect(rows).To(HaveLen(1))
		Expect(rows[0]["tenant"]).To(Equal(testTenant))
		Expect(rows[0]["project"]).To(Equal("team"))
		Expect(rows[0]["data"]).To(MatchJSON(
			`{"dimension":"` + dimension + `","percent":80,"usage":16,"limit":10}`))
	})

	It("writes no warning when the new default is looser than the project's own limit", func() {
		seedTightenedProject()
		// The default's twenty-five leaves the project's own twenty binding it, exactly as
		// before the change:
		setDefault(25)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 0)).To(Succeed())
		Expect(outbox()).To(BeEmpty())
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
		Expect(outbox()).To(BeEmpty())
	})

	It("warns when a lowered default tightens a scope it already bound", func() {
		seedTightenedProject()
		// The default of ten binds the project, below its own twenty, and the change lowers
		// it to five:
		setDefault(5)
		enforcer, err := newQuotaEnforcer(logger, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(enforcer.warnTenantAfterDefaultChange(ctx, testTenant, dimension, 10)).To(Succeed())

		rows := outbox()
		Expect(rows).To(HaveLen(1))
		Expect(rows[0]["data"]).To(MatchJSON(
			`{"dimension":"` + dimension + `","percent":80,"usage":16,"limit":5}`))
	})

	It("notifies the tenant admins, and only them, when a threshold is crossed", func() {
		seedTightenedProject()
		insertTenantAdminBinding("admin-binding-a", testTenant, "alice")
		insertTenantAdminBinding("admin-binding-b", testTenant, "bob")
		crossThreshold()

		rows := notificationOutbox()
		Expect(rows).To(HaveLen(1))
		payload := rows[0]
		Expect(payload["kind"]).To(Equal("quota"))
		Expect(payload["type_name"]).To(Equal("quota_warning"))
		Expect(payload["severity"]).To(Equal("warning"))
		Expect(payload["recipients"]).To(Equal([]any{"alice", "bob"}))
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
		crossThreshold()

		rows := notificationOutbox()
		Expect(rows).To(HaveLen(1))
		Expect(rows[0]["type_name"]).To(Equal("quota_warning"))
		Expect(rows[0]).ToNot(HaveKey("recipients"))
	})

	Describe("tenantAdminRecipients", func() {
		It("returns the usernames bound to the tenant-admin role in the tenant", func() {
			insertTenantAdminBinding("helper-binding-a", testTenant, "alice", "bob")
			insertTenantAdminBinding("helper-binding-b", testTenant, "bob")

			// A different role, a deleted binding, and another tenant's admins don't count:
			tx, err := database.TxFromContext(ctx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`insert into role_bindings (id, name, tenant, data)
				values ('helper-reader-binding', 'helper-reader-binding', $1,
				jsonb_build_object('spec', jsonb_build_object(
				'role', jsonb_build_object('id', $2::text),
				'users', jsonb_build_array(jsonb_build_object('name', 'carol')))))`,
				testTenant, "019dd9f6-36ce-78fc-96d8-b87cf58bf14c")
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx,
				`insert into role_bindings (id, name, tenant, deletion_timestamp, data)
				values ('helper-deleted-binding', 'helper-deleted-binding', $1, now(),
				jsonb_build_object('spec', jsonb_build_object(
				'role', jsonb_build_object('id', $2::text),
				'users', jsonb_build_array(jsonb_build_object('name', 'dave')))))`,
				testTenant, auth.TenantAdminRoleID)
			Expect(err).ToNot(HaveOccurred())
			insertTenantAdminBinding("helper-binding-other", "other-tenant", "erin")

			recipients, err := tenantAdminRecipients(ctx, testTenant)
			Expect(err).ToNot(HaveOccurred())
			Expect(recipients).To(Equal([]string{"alice", "bob"}))
		})
	})
})
