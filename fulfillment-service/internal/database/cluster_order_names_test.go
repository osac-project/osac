package database

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
)

var _ = Describe("ClusterOrder name reservations", func() {
	It("persists inventory completion for later transactions", func(ctx SpecContext) {
		db, err := server.NewInstance().Build()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err := db.Pool(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)
		tm, err := NewTxManager().SetLogger(logger).SetPool(pool).Build()
		Expect(err).NotTo(HaveOccurred())
		tx, err := tm.Begin(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = tx.Exec(ctx, `insert into installation_settings (provisioning_enabled) values (true) on conflict do nothing`)
		Expect(err).NotTo(HaveOccurred())
		Expect(ClusterOrderNameInventory(ctx, tx, false)).To(BeFalse())
		Expect(ClusterOrderNameInventory(ctx, tx, true)).To(BeTrue())
		Expect(tx.End(ctx)).To(Succeed())
		tx, err = tm.Begin(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(ClusterOrderNameInventory(ctx, tx, false)).To(BeTrue())
		Expect(tx.End(ctx)).To(Succeed())
	})

	It("keeps committed reservations unavailable to later transactions", func(ctx SpecContext) {
		db, err := server.NewInstance().Build()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err := db.Pool(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)
		tm, err := NewTxManager().SetLogger(logger).SetPool(pool).Build()
		Expect(err).NotTo(HaveOccurred())

		tx, err := tm.Begin(ctx)
		Expect(err).NotTo(HaveOccurred())
		name, err := reserveClusterOrderName(ctx, tx, "cluster-1", func() string { return "order-bcdfg" })
		Expect(tx.End(ctx)).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		Expect(name).To(Equal("order-bcdfg"))

		tx, err = tm.Begin(ctx)
		Expect(err).NotTo(HaveOccurred())
		var storedName string
		var active bool
		Expect(tx.QueryRow(ctx, `select name, active from cluster_order_name_reservations where name = $1`, name).
			Scan(&storedName, &active)).To(Succeed())
		Expect(storedName).To(Equal("order-bcdfg"))
		Expect(active).To(BeFalse())
		Expect(SyncClusterOrderNameActivity(ctx, tx, "cluster-1", name)).To(Succeed())
		Expect(tx.QueryRow(ctx, `select active from cluster_order_name_reservations where name = $1`, name).
			Scan(&active)).To(Succeed())
		Expect(active).To(BeTrue())
		Expect(SyncClusterOrderNameActivity(ctx, tx, "another-cluster", "")).To(Succeed())
		Expect(tx.QueryRow(ctx, `select active from cluster_order_name_reservations where name = $1`, name).
			Scan(&active)).To(Succeed())
		Expect(active).To(BeTrue(), "only the owning Cluster can change activity")
		Expect(SyncClusterOrderNameActivity(ctx, tx, "cluster-1", "")).To(Succeed())
		Expect(tx.QueryRow(ctx, `select active from cluster_order_name_reservations where name = $1`, name).
			Scan(&active)).To(Succeed())
		Expect(active).To(BeFalse())
		candidates := []string{"order-bcdfg", "order-bcdfh"}
		name, err = reserveClusterOrderName(ctx, tx, "cluster-2", func() string {
			candidate := candidates[0]
			candidates = candidates[1:]
			return candidate
		})
		Expect(tx.End(ctx)).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		Expect(name).To(Equal("order-bcdfh"))
	})

	It("reserves pre-existing orders on observation without taking over another Cluster's name", func(ctx SpecContext) {
		db, err := server.NewInstance().Build()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err := db.Pool(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)
		tm, err := NewTxManager().SetLogger(logger).SetPool(pool).Build()
		Expect(err).NotTo(HaveOccurred())

		tx, err := tm.Begin(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(SyncClusterOrderNameActivity(ctx, tx, "original", "order-bcdfg")).To(Succeed())
		Expect(SyncClusterOrderNameActivity(ctx, tx, "original", "order-bcdfg")).To(Succeed())
		Expect(tx.End(ctx)).To(Succeed())

		tx, err = tm.Begin(ctx)
		Expect(err).NotTo(HaveOccurred())
		candidates := []string{"order-bcdfg", "order-bcdfh"}
		name, err := reserveClusterOrderName(ctx, tx, "another", func() string {
			candidate := candidates[0]
			candidates = candidates[1:]
			return candidate
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(name).To(Equal("order-bcdfh"))
		Expect(SyncClusterOrderNameActivity(ctx, tx, "another", "order-bcdfg")).To(Succeed())
		var owner string
		var active bool
		Expect(tx.QueryRow(ctx, `select cluster_id, active from cluster_order_name_reservations where name = $1`, "order-bcdfg").
			Scan(&owner, &active)).To(Succeed())
		Expect(owner).To(Equal("original"))
		Expect(active).To(BeTrue())
		Expect(tx.End(ctx)).To(Succeed())
	})
})

func TestReserveClusterOrderNameSkipsUsedName(t *testing.T) {
	ctx := context.Background()
	tx := NewMockTx(gomock.NewController(t))
	gomock.InOrder(
		tx.EXPECT().Exec(ctx, gomock.Any(), "order-bcdfg", "cluster-1").Return(pgconn.NewCommandTag("INSERT 0 0"), nil),
		tx.EXPECT().Exec(ctx, gomock.Any(), "order-bcdfh", "cluster-1").Return(pgconn.NewCommandTag("INSERT 0 1"), nil),
	)
	candidates := []string{"order-bcdfg", "order-bcdfh"}
	got, err := reserveClusterOrderName(ctx, tx, "cluster-1", func() string {
		name := candidates[0]
		candidates = candidates[1:]
		return name
	})
	if err != nil || got != "order-bcdfh" {
		t.Fatalf("reserve name = %q, %v", got, err)
	}
}

func TestReserveClusterOrderNameStopsAfterCollisions(t *testing.T) {
	ctx := context.Background()
	tx := NewMockTx(gomock.NewController(t))
	tx.EXPECT().Exec(ctx, gomock.Any(), "order-bcdfg", "cluster-1").
		Return(pgconn.NewCommandTag("INSERT 0 0"), nil).
		Times(clusterOrderNameAttempts)
	got, err := reserveClusterOrderName(ctx, tx, "cluster-1", func() string { return "order-bcdfg" })
	if !errors.Is(err, ErrClusterOrderNameUnavailable) || got != "" {
		t.Fatalf("reserve name = %q, %v", got, err)
	}
}
