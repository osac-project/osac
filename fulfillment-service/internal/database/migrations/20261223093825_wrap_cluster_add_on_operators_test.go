/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package migrations

import (
	"context"
	"os"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Wrap Cluster add-on operators", func() {
	const (
		migrationFile = "20261223093825_wrap_cluster_add_on_operators.up.sql"
		references    = `[{"id":"z-id","name":"z-operator","tenant":"shared"},{"id":"a-id","name":"a-operator"}]`
		legacySpec    = `{"add_on_operators":` + references + `}`
		wrappedSpec   = `{"add_on_operators":{"items":` + references + `}}`
		description   = "Fixture cluster"
		actor         = `{"service_account":{"name":"fixture-controller","project":"infra","tenant":"system"}}`
	)

	resourceData := func(spec string) string {
		return `{"spec":` + spec + `,"status":{"add_on_operators":[{"name":"existing-operator"}]}}`
	}

	seedCluster := func(ctx context.Context, id, data string) {
		GinkgoHelper()
		Expect(pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select set_config('osac.actor', $1, true)`, actor)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `insert into clusters (id, name, tenant, description, data)
				values ($1, $1, 'system', $2, $3::jsonb)`, id, description, data)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(ctx, `insert into archived_clusters (id, name, tenant, description, creation_timestamp, deletion_timestamp, data)
				values ($1, $1, 'system', $2, now(), now(), $3::jsonb)`, id, description, data)
			return err
		})).To(Succeed())
	}

	expectResourceData := func(ctx context.Context, id, want string) {
		GinkgoHelper()
		for _, query := range []string{
			`select data::text, description from clusters where id = $1`,
			`select data::text, description from archived_clusters where id = $1`,
			`select (data->'data')::text, data->>'description' from changes where "table" = 'clusters' and op = 'INSERT' and data->>'id' = $1`,
		} {
			var data, gotDescription string
			Expect(conn.QueryRow(ctx, query, id).Scan(&data, &gotDescription)).To(Succeed())
			Expect(data).To(MatchJSON(want), "row %q from %s", id, query)
			Expect(gotDescription).To(Equal(description))
		}
		var gotActor string
		Expect(conn.QueryRow(ctx, `select actor::text from changes
			where "table" = 'clusters' and op = 'INSERT' and data->>'id' = $1`, id).Scan(&gotActor)).To(Succeed())
		Expect(gotActor).To(MatchJSON(actor))
	}

	countChanges := func(ctx context.Context) int {
		GinkgoHelper()
		var count int
		Expect(conn.QueryRow(ctx, `select count(*) from changes`).Scan(&count)).To(Succeed())
		return count
	}

	It("wraps only legacy arrays in clusters, archives, and pending cluster events", func(ctx context.Context) {
		fixtures := []struct{ id, before, after string }{
			{id: "populated", before: legacySpec, after: wrappedSpec},
			{id: "empty", before: `{"add_on_operators":[]}`, after: `{"add_on_operators":{"items":[]}}`},
			{id: "omitted", before: `{}`, after: `{}`},
			{id: "null", before: `{"add_on_operators":null}`, after: `{"add_on_operators":null}`},
			{id: "wrapped", before: wrappedSpec, after: wrappedSpec},
			{id: "wrapped-empty", before: `{"add_on_operators":{}}`, after: `{"add_on_operators":{}}`},
			{id: "scalar", before: `{"add_on_operators":"opaque"}`, after: `{"add_on_operators":"opaque"}`},
		}
		for _, fixture := range fixtures {
			seedCluster(ctx, fixture.id, resourceData(fixture.before))
		}

		// A queued delete can outlive its cluster row.
		const queued = `{"id":"queued-only","tenant":"system","version":7,"data":`
		const unrelated = `{"id":"unrelated","data":`
		_, err := conn.Exec(ctx, `insert into changes ("table", op, data)
			values ('clusters', 'DELETE', $1::jsonb), ('compute_instances', 'UPDATE', $2::jsonb)`,
			queued+resourceData(legacySpec)+`}`, unrelated+resourceData(legacySpec)+`}`)
		Expect(err).ToNot(HaveOccurred())
		before := countChanges(ctx)

		expectFixtures := func() {
			GinkgoHelper()
			for _, fixture := range fixtures {
				expectResourceData(ctx, fixture.id, resourceData(fixture.after))
			}
			var data string
			Expect(conn.QueryRow(ctx, `select data::text from changes
				where "table" = 'clusters' and op = 'DELETE' and data->>'id' = 'queued-only'`).Scan(&data)).To(Succeed())
			Expect(data).To(MatchJSON(queued + resourceData(wrappedSpec) + `}`))
			Expect(conn.QueryRow(ctx, `select data::text from changes
				where "table" = 'compute_instances' and op = 'UPDATE' and data->>'id' = 'unrelated'`).Scan(&data)).To(Succeed())
			Expect(data).To(MatchJSON(unrelated + resourceData(legacySpec) + `}`))
			Expect(countChanges(ctx)).To(Equal(before))
		}

		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		expectFixtures()

		sql, err := os.ReadFile(migrationFile)
		Expect(err).ToNot(HaveOccurred())
		Expect(pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, string(sql))
			return err
		})).To(Succeed())
		expectFixtures()

		_, err = conn.Exec(ctx, `update clusters set data = data where id = 'populated'`)
		Expect(err).ToNot(HaveOccurred())
		var updateData string
		Expect(conn.QueryRow(ctx, `select (data->'data')::text from changes
			where "table" = 'clusters' and op = 'UPDATE' and data->>'id' = 'populated'`).Scan(&updateData)).To(Succeed())
		Expect(updateData).To(MatchJSON(resourceData(wrappedSpec)))
		Expect(countChanges(ctx)).To(Equal(before + 1))
	})

	It("rolls back the conversion and restores change capture if an event update fails", func(ctx context.Context) {
		seedCluster(ctx, "rollback-cluster", resourceData(legacySpec))
		before := countChanges(ctx)
		_, err := conn.Exec(ctx, `create function reject_cluster_event_backfill() returns trigger language plpgsql as $$
			begin
				if (select jsonb_typeof(data #> '{spec,add_on_operators}') from clusters
						where id = 'rollback-cluster') is distinct from 'object'
					or (select jsonb_typeof(data #> '{spec,add_on_operators}') from archived_clusters
						where id = 'rollback-cluster') is distinct from 'object' then
					raise exception 'fixture reached the event before converting both cluster rows';
				end if;
				raise exception 'fixture rejects cluster event backfill';
			end;
			$$;
			create trigger reject_cluster_event_backfill before update on changes
			for each row when (old."table" = 'clusters' and old.data->>'id' = 'rollback-cluster')
			execute function reject_cluster_event_backfill()`)
		Expect(err).ToNot(HaveOccurred())

		Expect(tool.Migrate(ctx, migrationVersion)).To(MatchError(ContainSubstring("fixture rejects cluster event backfill")))
		expectResourceData(ctx, "rollback-cluster", resourceData(legacySpec))
		Expect(countChanges(ctx)).To(Equal(before))

		var version int64
		const appliedVersion = `select max(version_id) from osac_migrations.goose_db_version where is_applied`
		Expect(conn.QueryRow(ctx, appliedVersion).Scan(&version)).To(Succeed())
		Expect(version).To(Equal(previousVersion))

		_, err = conn.Exec(ctx, `update clusters set data = data where id = 'rollback-cluster'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(countChanges(ctx)).To(Equal(before + 1))

		_, err = conn.Exec(ctx, `drop trigger reject_cluster_event_backfill on changes;
			drop function reject_cluster_event_backfill()`)
		Expect(err).ToNot(HaveOccurred())
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		Expect(conn.QueryRow(ctx, appliedVersion).Scan(&version)).To(Succeed())
		Expect(version).To(Equal(migrationVersion))
		expectResourceData(ctx, "rollback-cluster", resourceData(wrappedSpec))
		Expect(countChanges(ctx)).To(Equal(before + 1))
	})
})
