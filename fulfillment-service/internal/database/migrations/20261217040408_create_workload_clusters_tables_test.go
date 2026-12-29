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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create WorkloadCluster tables and protect Hub and Secret references", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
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

		_, err = conn.Exec(ctx, `update workload_clusters set data = '{"status":{"conditions":[{"type":"Available","status":"True"}]}}' where id = 'wc-1'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(conn.QueryRow(ctx, `select count(*) from changes where "table" = 'workload_clusters' and op = 'UPDATE'`).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(1))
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
			  ('wc-2', 'registration-two', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"hub-1"},"managed_cluster_name":"distinct-cluster"}}}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, `
			insert into workload_clusters (id, name, tenant, data)
			values ('wc-3', 'registration-three', 'shared', '{"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_SPOKE"],"maas_spoke_config":{"maas_hub":{"id":"hub-1"},"managed_cluster_name":"registration-one"}}}')`)
		expectPgCode(err, "23505")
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

	const insertRegistration = `insert into workload_clusters (id, tenant, data)
		values ('wc', 'shared', '{"spec":{"source_hub":{"id":"source-hub"}}}')`
	const deleteHub = `update hubs set deletion_timestamp = now() where id = 'source-hub'`
	const changeHubNamespace = `update hubs set data = data || '{"spec":{"namespace":"new-osac"}}' where id = 'source-hub'`

	It("keeps the Hub and its projection namespace until the controller releases its finalizer", func(ctx context.Context) {
		insertHub(ctx, "source-hub")
		Expect(insertWorkloadCluster(ctx, "wc", "source-hub")).To(Succeed())
		_, err := conn.Exec(ctx, changeHubNamespace)
		expectPgCode(err, "Z0003")
		_, err = conn.Exec(ctx, `update hubs set data = data || '{"status":{}}' where id = 'source-hub'`)
		Expect(err).NotTo(HaveOccurred())

		_, err = conn.Exec(ctx, `update workload_clusters set deletion_timestamp = now(),
			finalizers = '{fulfillment-controller,other}' where id = 'wc'`)
		Expect(err).NotTo(HaveOccurred())
		for _, statement := range []string{changeHubNamespace, deleteHub, `delete from hubs where id = 'source-hub'`} {
			_, err = conn.Exec(ctx, statement)
			expectPgCode(err, "Z0003")
		}

		_, err = conn.Exec(ctx, `update workload_clusters set finalizers = '{other}' where id = 'wc'`)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, changeHubNamespace)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, deleteHub)
		Expect(err).NotTo(HaveOccurred())
	})

	checkConcurrentStatements := func(ctx context.Context, firstSQL, secondSQL, expectedCode string) {
		first, err := db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(first.Close)
		second, err := db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(second.Close)
		firstPID, secondPID := first.PgConn().PID(), second.PgConn().PID()

		tx, err := first.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func(ctx context.Context) error {
			err := tx.Rollback(ctx)
			if errors.Is(err, pgx.ErrTxClosed) {
				return nil
			}
			return err
		})
		_, err = tx.Exec(ctx, firstSQL)
		Expect(err).ToNot(HaveOccurred())

		workerCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		done := make(chan struct{})
		var secondErr error
		go func() {
			defer close(done)
			_, secondErr = second.Exec(workerCtx, secondSQL)
		}()
		DeferCleanup(func() {
			cancel()
			<-done
		})
		Eventually(ctx, func(ctx context.Context) (bool, error) {
			var blocked bool
			err := conn.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2::int))`,
				int64(firstPID), int64(secondPID)).Scan(&blocked)
			return blocked, err
		}, 5*time.Second).Should(BeTrue(), "the first transaction must block the second statement")
		Expect(tx.Commit(ctx)).To(Succeed())
		Eventually(done, 5*time.Second).Should(BeClosed())
		expectPgCode(secondErr, expectedCode)
	}

	It("serializes a source Hub deletion that starts before WorkloadCluster creation", func(ctx context.Context) {
		insertHub(ctx, "source-hub")
		checkConcurrentStatements(ctx, deleteHub, insertRegistration, "Z0002")
	})

	It("serializes WorkloadCluster creation that starts before source Hub deletion", func(ctx context.Context) {
		insertHub(ctx, "source-hub")
		checkConcurrentStatements(ctx, insertRegistration, deleteHub, "Z0003")
	})

	It("serializes a Hub namespace edit against an uncommitted WorkloadCluster registration", func(ctx context.Context) {
		insertHub(ctx, "source-hub")
		checkConcurrentStatements(ctx, insertRegistration, changeHubNamespace, "Z0003")
	})

	const insertWithSecret = `insert into workload_clusters (id, tenant, data)
        values ('wc', 'shared', '{"spec":{"secret":{"id":"credential"}}}')`
	const deleteSecret = `update secrets set deletion_timestamp = now() where id = 'credential'`
	insertSecret := func(ctx context.Context) {
		_, err := conn.Exec(ctx, `insert into secrets (id, tenant, data) values ('credential','shared','{}')`)
		Expect(err).NotTo(HaveOccurred())
	}

	It("rejects missing Secrets and protects them until the registration is inactive", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertWithSecret)
		expectPgCode(err, "Z0002")
		insertSecret(ctx)
		_, err = conn.Exec(ctx, insertWithSecret)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, `delete from secrets where id = 'credential'`)
		expectPgCode(err, "Z0003")
		_, err = conn.Exec(ctx, `update workload_clusters set deletion_timestamp = now() where id = 'wc'`)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, deleteSecret)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(ctx, `update workload_clusters set deletion_timestamp = 'epoch' where id = 'wc'`)
		expectPgCode(err, "Z0002")
	})

	It("serializes Secret deletion that starts before registration", func(ctx context.Context) {
		insertSecret(ctx)
		checkConcurrentStatements(ctx, deleteSecret, insertWithSecret, "Z0002")
	})

	It("serializes registration that starts before Secret deletion", func(ctx context.Context) {
		insertSecret(ctx)
		checkConcurrentStatements(ctx, insertWithSecret, deleteSecret, "Z0003")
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
