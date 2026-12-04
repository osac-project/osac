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
			Expect(data).To(MatchJSON(oldOSAC))
			Expect(version).To(Equal(3))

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

		Expect(tool.Migrate(ctx, 167)).To(Succeed())
		assertMigrated()
		migration, err := os.ReadFile("167_migrate_csp_managed_storage_backends.up.sql")
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, string(migration))
		Expect(err).NotTo(HaveOccurred())
		assertMigrated()
	})
})
