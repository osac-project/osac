package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Reserve ClusterOrder names", func() {
	It("creates a permanent name key and an inactive reservation by default", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		var active bool
		Expect(conn.QueryRow(ctx, `
			insert into cluster_order_name_reservations (name, cluster_id)
			values ('order-bcdfg', 'cluster-1') returning active`).Scan(&active)).To(Succeed())
		Expect(active).To(BeFalse())

		var primaryKeyColumn, clusterIndexColumn string
		Expect(conn.QueryRow(ctx, `
			select pg_get_indexdef(indexrelid, 1, true)
			from pg_index where indrelid = 'cluster_order_name_reservations'::regclass
				and indisprimary and indnkeyatts = 1`).Scan(&primaryKeyColumn)).To(Succeed())
		Expect(primaryKeyColumn).To(Equal("name"))
		Expect(conn.QueryRow(ctx, `
			select pg_get_indexdef(indexrelid, 1, true)
			from pg_index where indrelid = 'cluster_order_name_reservations'::regclass
				and indexrelid = 'cluster_order_name_reservations_by_cluster'::regclass
				and indnkeyatts = 1`).Scan(&clusterIndexColumn)).To(Succeed())
		Expect(clusterIndexColumn).To(Equal("cluster_id"))
	})
})
