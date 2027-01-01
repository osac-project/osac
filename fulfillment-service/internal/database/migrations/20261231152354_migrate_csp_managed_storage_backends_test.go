/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

const cspMigrationSQL = "20261231152354_migrate_csp_managed_storage_backends.up.sql"

var _ = DescribeMigration("Migrate CSP-managed storage backends", func() {
	It("preserves backend identities, tier references and unrelated backends across repeated runs", func(ctx context.Context) {
		const (
			oldCSPFormat = `{"spec":{"provider":"netapp","csp_managed":true,"endpoint":"array.example.com",
				"credentials":{"username":"fixture","password":%q},"description":"shared storage"},
				"status":{"state":"STORAGE_BACKEND_STATE_READY"}}`
			oldArchived = `{"spec":{"provider":"vast","cspManaged":true,"endpoint":"array.example.com",
				"credentials":{"username":"fixture","password_secret":{"id":"fixture-secret"}}}}`
			oldOSACFormat = `{"spec":{"provider":"pure","csp_managed":false,"endpoint":"array.example.com",
				"credentials":{"username":"fixture","password":%q}}}`
			newOSACFormat = `{"spec":{"provider":"pure","endpoint":"array.example.com",
				"credentials":{"username":"fixture","password":%q}}}`
			newCSP = `{"spec":{"provider":"csp-managed","description":"shared storage"},
				"status":{"state":"STORAGE_BACKEND_STATE_READY"}}`
		)
		password := rand.Text()
		oldCSP := fmt.Sprintf(oldCSPFormat, password)
		oldOSAC := fmt.Sprintf(oldOSACFormat, password)

		_, err := conn.Exec(ctx, `
			insert into storage_backends (id, name, tenant, version, data, labels, annotations, creation_timestamp)
			values ('shared-backend', 'shared-backend', 'shared', 7, $1,
			        '{"fixture.label":"retained"}', '{"fixture.annotation":"retained"}', '2020-01-01 UTC'),
			       ('osac-backend', 'osac-backend', 'shared', 3, $2, '{}', '{}', '2020-01-01 UTC'),
			       ('unflagged', 'unflagged', 'shared', 4, '{"spec":{"provider":"vast"}}', '{}', '{}', '2020-01-01 UTC'),
			       ('text-flag', 'text-flag', 'shared', 5, '{"spec":{"provider":"vast","csp_managed":"true"}}', '{}', '{}', '2020-01-01 UTC')`, oldCSP, oldOSAC)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, `
			insert into archived_storage_backends (id, tenant, creation_timestamp, deletion_timestamp, data)
			values ('archived-backend', 'shared', now(), now(), $1)`, oldArchived)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, `
			insert into storage_tiers (id, name, tenant, data)
			values ('shared-tier', 'shared-tier', 'shared', '{"spec":{"backends":[{"backend_id":"shared-backend"}]}}')`)
		Expect(err).NotTo(HaveOccurred())

		assertMigrated := func() {
			GinkgoHelper()
			var data string
			var version int
			var metadataPreserved bool
			err := conn.QueryRow(ctx, `
				select data::text, version, name = 'shared-backend' and tenant = 'shared'
				  and labels = '{"fixture.label":"retained"}' and annotations = '{"fixture.annotation":"retained"}'
				  and creation_timestamp = '2020-01-01 UTC' and deletion_timestamp = 'epoch'
				from storage_backends where id = 'shared-backend'`).Scan(&data, &version, &metadataPreserved)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(MatchJSON(newCSP))
			Expect(version).To(Equal(8))
			Expect(metadataPreserved).To(BeTrue())

			var untouched int
			err = conn.QueryRow(ctx, `
				select count(*) from storage_backends
				where (id = 'unflagged' and version = 4 and data = '{"spec":{"provider":"vast"}}')
				   or (id = 'text-flag' and version = 5 and data = '{"spec":{"provider":"vast","csp_managed":"true"}}')`).Scan(&untouched)
			Expect(err).NotTo(HaveOccurred())
			Expect(untouched).To(Equal(2))

			err = conn.QueryRow(ctx, `select data::text, version from storage_backends where id = 'osac-backend'`).
				Scan(&data, &version)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(MatchJSON(fmt.Sprintf(newOSACFormat, password)))
			Expect(version).To(Equal(4))

			err = conn.QueryRow(ctx, `select data::text from archived_storage_backends where id = 'archived-backend'`).Scan(&data)
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(MatchJSON(`{"spec":{"provider":"csp-managed"}}`))

			var backendID string
			err = conn.QueryRow(ctx, `select backend_id from storage_tier_backends where storage_tier_id = 'shared-tier'`).Scan(&backendID)
			Expect(err).NotTo(HaveOccurred())
			Expect(backendID).To(Equal("shared-backend"))

			rows, err := conn.Query(ctx, `
				select op, (data->'data')::text from changes
				where "table" = 'storage_backends' and data->>'id' = 'shared-backend'
				order by id`)
			Expect(err).NotTo(HaveOccurred())
			defer rows.Close()
			var operations []string
			for rows.Next() {
				var operation string
				Expect(rows.Scan(&operation, &data)).To(Succeed())
				Expect(data).To(MatchJSON(newCSP))
				operations = append(operations, operation)
			}
			Expect(rows.Err()).NotTo(HaveOccurred())
			Expect(operations).To(Equal([]string{"INSERT", "UPDATE"}))
		}

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		assertMigrated()
		migration, err := os.ReadFile(cspMigrationSQL)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, string(migration))
		Expect(err).NotTo(HaveOccurred())
		assertMigrated()
	})

	It("cleans only retired boolean flags in live, archived, and queued backend data", func(ctx context.Context) {
		fixtures := []struct {
			id     string
			before string
			after  string
		}{
			{"camel-false",
				`{"provider":"pure","cspManaged":false,"endpoint":"array.example.com","credentials":{"password_secret":{"id":"fixture-secret"}},"description":"retain"}`,
				`{"provider":"pure","endpoint":"array.example.com","credentials":{"password_secret":{"id":"fixture-secret"}},"description":"retain"}`},
			{"both-false",
				`{"provider":"vast","csp_managed":false,"cspManaged":false,"endpoint":"array.example.com"}`,
				`{"provider":"vast","endpoint":"array.example.com"}`},
			{"snake-true-wins",
				`{"provider":"netapp","csp_managed":true,"cspManaged":false,"endpoint":"array.example.com","credentials":{"password_secret":{"id":"fixture-secret"}}}`,
				`{"provider":"csp-managed"}`},
			{"camel-true-wins",
				`{"provider":"vast","csp_managed":false,"cspManaged":true,"endpoint":"array.example.com","description":"retain"}`,
				`{"provider":"csp-managed","description":"retain"}`},
			{"keep-camel-string",
				`{"provider":"vast","csp_managed":false,"cspManaged":"true","endpoint":"array.example.com"}`,
				`{"provider":"vast","cspManaged":"true","endpoint":"array.example.com"}`},
			{"keep-snake-null",
				`{"provider":"unrecognized","csp_managed":null,"cspManaged":false,"options":{"cspManaged":false}}`,
				`{"provider":"unrecognized","csp_managed":null,"options":{"cspManaged":false}}`},
			{"non-boolean-flags", `{"provider":"vast","csp_managed":"false","cspManaged":{"legacy":false}}`, ""},
			{"no-flags", `{"provider":"vast"}`, ""},
			{"malformed-spec", `[{"csp_managed":false,"cspManaged":true}]`, ""},
		}
		backendData := func(spec string) string {
			return fmt.Sprintf(`{"spec":%s,"status":{"state":"STORAGE_BACKEND_STATE_READY"}}`, spec)
		}
		events := func(table, id string) string {
			GinkgoHelper()
			var data string
			err := conn.QueryRow(ctx, `
				select coalesce(jsonb_agg(jsonb_build_object('op', op, 'version', data->'version', 'data', data->'data')
				                           order by op, id), '[]')::text
				from changes where "table" = $1 and data->>'id' = $2`, table, id).Scan(&data)
			Expect(err).NotTo(HaveOccurred())
			return data
		}
		event := func(op string, version int, data string) string {
			return fmt.Sprintf(`{"op":%q,"version":%d,"data":%s}`, op, version, data)
		}

		_, err := conn.Exec(ctx, `
			insert into secrets (id, name, tenant, data)
			values ('fixture-secret', 'fixture-secret', 'shared', '{"spec":{"type":"SECRET_TYPE_VALUE"}}')`)
		Expect(err).NotTo(HaveOccurred())
		for _, fixture := range fixtures {
			data := backendData(fixture.before)
			_, err := conn.Exec(ctx, `
				insert into storage_backends (id, name, tenant, version, data)
				values ($1, $1, 'shared', 7, $2)`, fixture.id, data)
			Expect(err).NotTo(HaveOccurred(), fixture.id)
			_, err = conn.Exec(ctx, `
				insert into archived_storage_backends (id, tenant, version, creation_timestamp, deletion_timestamp, data)
				values ($1, 'shared', 11, '2020-01-01 UTC', '2020-01-02 UTC', $2)`, fixture.id, data)
			Expect(err).NotTo(HaveOccurred(), fixture.id)
			Expect(events("storage_backends", fixture.id)).To(MatchJSON("["+event("INSERT", 7, data)+"]"), fixture.id)
		}
		unrelatedData := backendData(fixtures[0].before)
		_, err = conn.Exec(ctx, `
			insert into changes ("table", op, data)
			values ('storage_tiers', 'INSERT', jsonb_build_object('id', $1::text, 'version', 7, 'data', $2::jsonb))`,
			fixtures[0].id, unrelatedData)
		Expect(err).NotTo(HaveOccurred())

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		for _, fixture := range fixtures {
			wantData, wantVersion := backendData(fixture.before), 7
			if fixture.after != "" {
				wantData = backendData(fixture.after)
				wantVersion++
			}
			var live, archived string
			var liveVersion, archiveVersion int
			Expect(conn.QueryRow(ctx, `select data::text, version from storage_backends where id = $1`, fixture.id).
				Scan(&live, &liveVersion)).To(Succeed(), fixture.id)
			Expect(conn.QueryRow(ctx, `select data::text, version from archived_storage_backends where id = $1`, fixture.id).
				Scan(&archived, &archiveVersion)).To(Succeed(), fixture.id)
			Expect(live).To(MatchJSON(wantData), fixture.id)
			Expect(archived).To(MatchJSON(wantData), fixture.id)
			Expect(liveVersion).To(Equal(wantVersion), fixture.id)
			Expect(archiveVersion).To(Equal(11), fixture.id)

			wantEvents := event("INSERT", 7, wantData)
			if fixture.after != "" {
				wantEvents += "," + event("UPDATE", 8, wantData)
			}
			Expect(events("storage_backends", fixture.id)).To(MatchJSON("["+wantEvents+"]"), fixture.id)
		}
		Expect(events("storage_tiers", fixtures[0].id)).To(MatchJSON("[" + event("INSERT", 7, unrelatedData) + "]"))

		// PostgreSQL assigns a new tuple location even to an update that leaves values identical.
		tupleLocations := func() string {
			GinkgoHelper()
			var locations string
			Expect(conn.QueryRow(ctx, `select jsonb_build_array(
				(select jsonb_agg(ctid::text order by id) from storage_backends),
				(select jsonb_agg(ctid::text order by id) from archived_storage_backends),
				(select jsonb_agg(ctid::text order by id) from changes))::text`).Scan(&locations)).To(Succeed())
			return locations
		}
		beforeReplay := tupleLocations()
		migration, err := os.ReadFile(cspMigrationSQL)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, string(migration))
		Expect(err).NotTo(HaveOccurred())
		Expect(tupleLocations()).To(Equal(beforeReplay))
	})
})
