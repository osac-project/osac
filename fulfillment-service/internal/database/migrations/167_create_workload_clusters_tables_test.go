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

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create WorkloadCluster tables", func() {
	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 167)).To(Succeed())
	})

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

	It("passes the database schema check", func(ctx context.Context) {
		Expect(tool.CheckSchema(ctx)).To(Succeed())
	})
})
