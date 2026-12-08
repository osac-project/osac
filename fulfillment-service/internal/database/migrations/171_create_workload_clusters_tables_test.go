/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create WorkloadCluster tables and protect source Hub references", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 171)).To(Succeed())
	})

	insertHub := func(ctx context.Context, id string) {
		_, err := conn.Exec(ctx, `insert into hubs (id, name, tenant, data) values ($1, $1, 'shared', '{}')`, id)
		Expect(err).ToNot(HaveOccurred())
	}

	insertWorkloadCluster := func(ctx context.Context, id, hubID string) error {
		_, err := conn.Exec(ctx, `
			insert into workload_clusters (id, tenant, data)
			values ($1, 'shared', jsonb_build_object('spec', jsonb_build_object(
				'source_hub', jsonb_build_object('id', $2::text))))`, id, hubID)
		return err
	}

	expectPgCode := func(err error, code string) {
		Expect(err).To(HaveOccurred())
		var pgErr *pgconn.PgError
		Expect(errors.As(err, &pgErr)).To(BeTrue())
		Expect(pgErr.Code).To(Equal(code))
	}

	It("persists active registrations and materializes their ids", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into workload_clusters (id, name, tenant, data)
			values ('wc-1', 'ai-grid-hub', 'shared', '{}')`)
		Expect(err).ToNot(HaveOccurred())

		var count int
		err = conn.QueryRow(ctx, `select count(*) from active_workload_clusters where id = 'wc-1'`).Scan(&count)
		Expect(err).ToNot(HaveOccurred())
		Expect(count).To(Equal(1))

		Expect(conn.QueryRow(ctx, `select count(*) from changes where "table" = 'workload_clusters'`).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(1))

		_, err = conn.Exec(ctx, `update workload_clusters set data = '{"spec":{"name":"ai-grid-hub"}}' where id = 'wc-1'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(conn.QueryRow(ctx, `select count(*) from changes where "table" = 'workload_clusters'`).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(2))
	})

	It("enforces active registration name uniqueness within the shared tenant", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into workload_clusters (id, name, tenant, data)
			values ('wc-1', 'ai-grid-hub', 'shared', '{}'), ('wc-2', 'ai-grid-hub', 'shared', '{}')`)
		Expect(err).To(HaveOccurred())
	})

	It("indexes spoke registrations by their MaaS Hub reference", func(ctx context.Context) {
		var indexExists bool
		err := conn.QueryRow(ctx, `
			select exists (
				select 1 from pg_indexes
				where schemaname = current_schema()
				  and tablename = 'workload_clusters'
				  and indexname = 'workload_clusters_by_maas_hub_and_managed_cluster'
			)`).Scan(&indexExists)
		Expect(err).NotTo(HaveOccurred())
		Expect(indexExists).To(BeTrue())
	})

	It("enforces unique effective ManagedCluster names per MaaS Hub", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `
			insert into workload_clusters (id, name, tenant, data)
			values
			  ('wc-1', 'registration-one', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"hub-1"}}}}'),
			  ('wc-2', 'registration-two', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"hub-1"},"managed_cluster_name":"registration-one"}}}')`)
		Expect(err).To(HaveOccurred(), "explicit names must conflict with another spoke's metadata.name fallback")
	})

	It("rejects missing or deleted source Hubs", func(ctx context.Context) {
		expectPgCode(insertWorkloadCluster(ctx, "missing-hub-wc", "missing-hub"), "Z0002")

		insertHub(ctx, "deleted-hub")
		_, err := conn.Exec(ctx, `update hubs set deletion_timestamp = now() where id = 'deleted-hub'`)
		Expect(err).ToNot(HaveOccurred())
		expectPgCode(insertWorkloadCluster(ctx, "deleted-hub-wc", "deleted-hub"), "Z0002")
	})

	It("rejects Hub deletion while active WorkloadClusters reference it", func(ctx context.Context) {
		insertHub(ctx, "referenced-hub")
		Expect(insertWorkloadCluster(ctx, "referencing-wc", "referenced-hub")).To(Succeed())

		_, err := conn.Exec(ctx, `update hubs set deletion_timestamp = now() where id = 'referenced-hub'`)
		expectPgCode(err, "Z0003")

		_, err = conn.Exec(ctx, `update workload_clusters set deletion_timestamp = now() where id = 'referencing-wc'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update hubs set deletion_timestamp = now() where id = 'referenced-hub'`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("validates a changed source Hub reference", func(ctx context.Context) {
		insertHub(ctx, "original-hub")
		insertHub(ctx, "replacement-hub")
		Expect(insertWorkloadCluster(ctx, "reassigned-wc", "original-hub")).To(Succeed())

		_, err := conn.Exec(ctx, `update workload_clusters
			set data = jsonb_set(data, '{spec,source_hub,id}', to_jsonb('missing-hub'::text))
			where id = 'reassigned-wc'`)
		expectPgCode(err, "Z0002")

		_, err = conn.Exec(ctx, `update workload_clusters
			set data = jsonb_set(data, '{spec,source_hub,id}', to_jsonb('replacement-hub'::text))
			where id = 'reassigned-wc'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `update hubs set deletion_timestamp = now() where id = 'original-hub'`)
		Expect(err).ToNot(HaveOccurred(), "reassigning the WorkloadCluster must release its former Hub")
	})

	It("allows deleting a Hub with no active WorkloadCluster references", func(ctx context.Context) {
		insertHub(ctx, "unused-hub")
		_, err := conn.Exec(ctx, `update hubs set deletion_timestamp = now() where id = 'unused-hub'`)
		Expect(err).ToNot(HaveOccurred())
	})

	It("serializes a source Hub deletion that starts before WorkloadCluster creation", func(ctx context.Context) {
		insertHub(ctx, "delete-first-hub")
		deleteConn, err := db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(deleteConn.Close)
		createConn, err := db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(createConn.Close)

		deleteTx, err := deleteConn.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func(ctx context.Context) { _ = deleteTx.Rollback(ctx) })
		_, err = deleteTx.Exec(ctx, `update hubs set deletion_timestamp = now() where id = 'delete-first-hub'`)
		Expect(err).ToNot(HaveOccurred())

		createResult := make(chan error, 1)
		go func() {
			createCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, createErr := createConn.Exec(createCtx, `
				insert into workload_clusters (id, tenant, data)
				values ('delete-first-wc', 'shared', '{"spec":{"source_hub":{"id":"delete-first-hub"}}}')`)
			createResult <- createErr
		}()

		Consistently(createResult, 200*time.Millisecond).ShouldNot(Receive())
		Expect(deleteTx.Commit(ctx)).To(Succeed())
		Eventually(createResult, 5*time.Second).Should(Receive(MatchError(func(err error) bool {
			var pgErr *pgconn.PgError
			return errors.As(err, &pgErr) && pgErr.Code == "Z0002"
		}, "a missing-or-deleted source Hub database error")))
	})

	It("serializes WorkloadCluster creation that starts before source Hub deletion", func(ctx context.Context) {
		insertHub(ctx, "create-first-hub")
		createConn, err := db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(createConn.Close)
		deleteConn, err := db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(deleteConn.Close)

		createTx, err := createConn.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func(ctx context.Context) { _ = createTx.Rollback(ctx) })
		_, err = createTx.Exec(ctx, `
			insert into workload_clusters (id, tenant, data)
			values ('create-first-wc', 'shared', '{"spec":{"source_hub":{"id":"create-first-hub"}}}')`)
		Expect(err).ToNot(HaveOccurred())

		deleteResult := make(chan error, 1)
		go func() {
			deleteCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, deleteErr := deleteConn.Exec(deleteCtx, `update hubs set deletion_timestamp = now() where id = 'create-first-hub'`)
			deleteResult <- deleteErr
		}()

		Consistently(deleteResult, 200*time.Millisecond).ShouldNot(Receive())
		Expect(createTx.Commit(ctx)).To(Succeed())
		Eventually(deleteResult, 5*time.Second).Should(Receive(MatchError(func(err error) bool {
			var pgErr *pgconn.PgError
			return errors.As(err, &pgErr) && pgErr.Code == "Z0003"
		}, "an in-use source Hub database error")))
	})

	It("indexes active WorkloadClusters by source Hub", func(ctx context.Context) {
		var exists bool
		err := conn.QueryRow(ctx, `
			select exists (
				select 1 from pg_indexes
				where schemaname = current_schema()
				  and indexname = 'workload_clusters_by_source_hub'
			)`).Scan(&exists)
		Expect(err).ToNot(HaveOccurred())
		Expect(exists).To(BeTrue())
	})

	It("passes the database schema check", func(ctx context.Context) {
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})
})
