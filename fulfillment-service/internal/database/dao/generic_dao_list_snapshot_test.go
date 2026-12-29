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

package dao

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	testsv1 "github.com/osac-project/osac/proto/gen/osac/tests/v1"
)

// Change committed rows after the first List statement has acquired its snapshot.
type listSnapshotTx struct {
	database.Tx
	change func() error
	called bool
}

func (t *listSnapshotTx) runChange() error {
	if t.called {
		return nil
	}
	t.called = true
	return t.change()
}

func (t *listSnapshotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return &listSnapshotRow{Row: t.Tx.QueryRow(ctx, sql, args...), change: t.runChange}
}

func (t *listSnapshotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := t.Tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if err := t.runChange(); err != nil {
		rows.Close()
		return nil, err
	}
	return rows, nil
}

type listSnapshotRow struct {
	pgx.Row
	change func() error
}

func (r *listSnapshotRow) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return err
	}
	return r.change()
}

var _ = Describe("List snapshot", func() {
	DescribeTable("returns count and page from the same snapshot", func(specCtx SpecContext, remove bool) {
		ctx, cancel := context.WithTimeout(specCtx, 20*time.Second)
		defer cancel()
		db, err := server.NewInstance().Build()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err := db.Pool(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)
		tm, err := database.NewTxManager().SetLogger(logger).SetPool(pool).Build()
		Expect(err).NotTo(HaveOccurred())
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		tenancy := auth.NewMockTenancyLogic(ctrl)
		tenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()
		objects, err := NewGenericDAO[*testsv1.Object]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		_, err = pool.Exec(ctx, `insert into tenants (id, name, tenant, data) values ('snapshot-tenant', 'snapshot-tenant', 'snapshot-tenant', '{}')`)
		Expect(err).NotTo(HaveOccurred())
		insert := func() error {
			_, err := pool.Exec(ctx, `insert into objects (id, name, tenant, data) values ('snapshot-object', 'snapshot-object', 'snapshot-tenant', '{}')`)
			return err
		}
		if remove {
			Expect(insert()).To(Succeed())
		}
		change := insert
		if remove {
			change = func() error {
				_, err := pool.Exec(ctx, `delete from objects where id = 'snapshot-object'`)
				return err
			}
		}
		var response *ListResponse[*testsv1.Object]
		var hook *listSnapshotTx
		err = tm.Run(ctx, func(readCtx context.Context) error {
			tx, err := database.TxFromContext(readCtx)
			if err != nil {
				return err
			}
			hook = &listSnapshotTx{Tx: tx, change: change}
			response, err = objects.List().SetLimit(1).Do(database.TxIntoContext(readCtx, hook))
			return err
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(hook.called).To(BeTrue())
		if remove {
			Expect(response.GetTotal()).To(Equal(int32(1)))
			Expect(response.GetItems()).To(HaveLen(1))
			Expect(response.GetItems()[0].GetId()).To(Equal("snapshot-object"))
		} else {
			Expect(response.GetTotal()).To(BeZero())
			Expect(response.GetItems()).To(BeEmpty())
		}
	},
		Entry("concurrent deletion", true),
		Entry("concurrent insertion", false),
	)
})
