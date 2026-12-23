/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("DNS claims upgrade", func() {
	const (
		poolID       = "pool-claims-upgrade"
		externalIPID = "eip-claims-upgrade"
	)

	seedPopulatedExternalIP := func(ctx context.Context) {
		_, err := conn.Exec(ctx,
			`insert into external_ip_pools (id, name, tenant, data) values ($1, $1, 'system', $2::jsonb)`,
			poolID,
			`{"spec":{"cidrs":["192.0.2.0/24"]},"status":{"state":"EXTERNAL_IP_POOL_STATE_READY"}}`,
		)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx,
			`insert into external_ips (id, name, tenant, data) values ($1, $1, 'system', $2::jsonb)`,
			externalIPID,
			`{"spec":{"pool":{"id":"`+poolID+`"}},`+
				`"status":{"state":"EXTERNAL_IP_STATE_ALLOCATED","address":"192.0.2.10",`+
				`"attached":false,"pool":"`+poolID+`"}}`,
		)
		Expect(err).ToNot(HaveOccurred())
	}

	snapshotExternalIP := func(ctx context.Context) (id, tenant string, version int, data string) {
		err := conn.QueryRow(ctx,
			`select id, tenant, version, data::text from external_ips where id = $1`,
			externalIPID,
		).Scan(&id, &tenant, &version, &data)
		Expect(err).ToNot(HaveOccurred())
		return
	}

	It("preserves a populated ExternalIP across the upgrade", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, previousVersion)).To(Succeed())
		seedPopulatedExternalIP(ctx)

		beforeID, beforeTenant, beforeVersion, beforeData := snapshotExternalIP(ctx)
		Expect(beforeID).To(Equal(externalIPID))
		Expect(beforeTenant).To(Equal("system"))
		Expect(beforeData).To(ContainSubstring("192.0.2.10"))

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		afterID, afterTenant, afterVersion, afterData := snapshotExternalIP(ctx)
		Expect(afterID).To(Equal(beforeID))
		Expect(afterTenant).To(Equal(beforeTenant))
		Expect(afterVersion).To(Equal(beforeVersion))
		Expect(afterData).To(Equal(beforeData))

		var claims int
		Expect(conn.QueryRow(ctx, `select count(*) from external_ip_dns_claims`).Scan(&claims)).To(Succeed())
		Expect(claims).To(BeZero())
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})

	It("creates the external IP DNS claims table and its indexes", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		for _, column := range []string{"id", "claim_key", "allocation_id", "tenant", "creation_timestamp"} {
			var nullable string
			Expect(conn.QueryRow(ctx, `select is_nullable from information_schema.columns
				where table_name = 'external_ip_dns_claims' and column_name = $1`, column).
				Scan(&nullable)).To(Succeed())
			Expect(nullable).To(Equal("NO"), "column %s must be NOT NULL", column)
		}

		var indexDef string
		Expect(conn.QueryRow(ctx,
			`select indexdef from pg_indexes where schemaname = current_schema()
				and indexname = 'external_ip_dns_claims_by_normalized_key'`,
		).Scan(&indexDef)).To(Succeed())
		Expect(indexDef).To(ContainSubstring("CREATE UNIQUE INDEX"))
		Expect(indexDef).To(ContainSubstring(`lower((rtrim(claim_key, '.'::text) COLLATE "C"))`),
			"the C collation must govern lower()'s case folding, not just the result")

		var count int
		Expect(conn.QueryRow(ctx,
			`select count(*) from pg_indexes where schemaname = current_schema()
				and indexname = 'external_ip_dns_claims_by_allocation'`,
		).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(1))

		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})

	insertClaim := func(ctx context.Context, id, key, allocationID, tenant string) error {
		_, err := conn.Exec(ctx,
			`insert into external_ip_dns_claims (id, claim_key, allocation_id, tenant)
				values ($1, $2, $3, $4)`,
			id, key, allocationID, tenant,
		)
		return err
	}

	DescribeTable("rejects DNS claim uniqueness collisions on the normalized key",
		func(ctx context.Context, winnerKey, variantKey string) {
			Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

			Expect(insertClaim(ctx, "claim-winner", winnerKey,
				"eip-winner", "tenant-winner")).To(Succeed())

			err := insertClaim(ctx, "claim-variant", variantKey,
				"eip-variant", "tenant-variant")
			Expect(err).To(HaveOccurred())
			var pgErr *pgconn.PgError
			Expect(errors.As(err, &pgErr)).To(BeTrue())
			Expect(pgErr.Code).To(Equal("23505"))
			Expect(pgErr.ConstraintName).To(Equal("external_ip_dns_claims_by_normalized_key"))
		},
		Entry("exact duplicate across a different allocation and tenant",
			"payments.k4m7s.access.example.com",
			"payments.k4m7s.access.example.com"),
		Entry("mixed case",
			"payments.k4m7s.access.example.com",
			"Payments.K4M7S.Access.Example.Com"),
		Entry("uppercase ASCII I",
			"billing-i.k4m7s.access.example.com",
			"BILLING-I.K4M7S.ACCESS.EXAMPLE.COM"),
		Entry("trailing root dot",
			"payments.k4m7s.access.example.com",
			"payments.k4m7s.access.example.com."),
		Entry("combined case and trailing root dot",
			"payments.k4m7s.access.example.com",
			"PAYMENTS.K4M7S.ACCESS.EXAMPLE.COM."),
	)

	It("allows distinct DNS claim keys to coexist", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		Expect(insertClaim(ctx, "claim-first", "payments.k4m7s.access.example.com",
			"eip-first", "tenant-first")).To(Succeed())
		Expect(insertClaim(ctx, "claim-second", "invoices.r2w6n.access.example.com",
			"eip-second", "tenant-second")).To(Succeed())

		var count int
		Expect(conn.QueryRow(ctx, `select count(*) from external_ip_dns_claims`).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(2))
	})

	It("frees a DNS claim key once its live claim row is removed", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())

		Expect(insertClaim(ctx, "claim-live", "payments.k4m7s.access.example.com",
			"eip-live", "tenant-live")).To(Succeed())
		_, err := conn.Exec(ctx, `delete from external_ip_dns_claims where id = $1`, "claim-live")
		Expect(err).ToNot(HaveOccurred())

		Expect(insertClaim(ctx, "claim-next", "Payments.K4M7S.Access.Example.Com.",
			"eip-next", "tenant-next")).To(Succeed())

		var count int
		Expect(conn.QueryRow(ctx, `select count(*) from external_ip_dns_claims`).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(1))
	})
})
