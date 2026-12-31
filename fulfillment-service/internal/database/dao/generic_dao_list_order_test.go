/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package dao

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	testsv1 "github.com/osac-project/osac/proto/gen/osac/tests/v1"
)

var _ = Describe("List order", func() {
	var (
		ctx     context.Context
		tx      database.Tx
		tenancy *auth.MockTenancyLogic
		generic *GenericDAO[*testsv1.Object]
	)

	BeforeEach(func() {
		var err error

		// Create a context:
		ctx = context.Background()

		// Prepare the database:
		db, err := server.NewInstance().Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err := db.Pool(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(pool.Close)

		// Create the transaction manager:
		tm, err := database.NewTxManager().
			SetLogger(logger).
			SetPool(pool).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Start a transaction and add it to the context:
		tx, err = tm.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			err := tx.End(ctx)
			Expect(err).ToNot(HaveOccurred())
		})
		ctx = database.TxIntoContext(ctx, tx)

		// Create a tenancy logic without restrictions:
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
		tenancy = auth.NewMockTenancyLogic(ctrl)
		tenancy.EXPECT().DetermineVisibility(gomock.Any()).
			Return(auth.TotalVisibility(), nil).
			AnyTimes()

		// Create the object DAO:
		generic, err = NewGenericDAO[*testsv1.Object]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Create the tenant the objects live in:
		tenantsDao, err := NewGenericDAO[*privatev1.Tenant]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = tenantsDao.Create().
			SetObject(privatev1.Tenant_builder{
				Id:       "my-tenant",
				Metadata: privatev1.Metadata_builder{Tenant: "my-tenant", Name: "my-tenant"}.Build(),
			}.Build()).
			Do(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	// seedObjects stores three objects with the given identifiers and stamps
	// their creation times in the given order.
	seedObjects := func(ids []string) []string {
		stored := make([]string, 0, len(ids))
		for _, id := range ids {
			response, err := generic.Create().
				SetObject(testsv1.Object_builder{
					Id: id,
					Metadata: testsv1.Metadata_builder{
						Tenant: "my-tenant",
						Name:   "object-" + id,
					}.Build(),
				}.Build()).
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			stored = append(stored, response.GetObject().GetId())
		}
		base := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
		for i, id := range stored {
			tag, err := tx.Exec(ctx,
				`update objects set creation_timestamp = $1 where id = $2`,
				base.Add(time.Duration(i)*time.Minute), id)
			Expect(err).ToNot(HaveOccurred())
			Expect(tag.RowsAffected()).To(Equal(int64(1)))
		}
		return stored
	}

	listIDs := func(order string) []string {
		request := generic.List().SetLimit(1000)
		if order != "" {
			request = request.SetOrder(order)
		}
		response, err := request.Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		ids := make([]string, 0, len(response.GetItems()))
		for _, item := range response.GetItems() {
			ids = append(ids, item.GetId())
		}
		return ids
	}

	expectIDs := func(order string, expected []string) {
		Expect(listIDs(order)).To(Equal(expected))
	}

	It("orders by id ascending when no order is set", func() {
		ids := seedObjects([]string{"zebra", "apple", "banana"})
		sorted := append([]string(nil), ids...)
		sort.Slice(sorted, func(i, j int) bool { return strings.Compare(sorted[i], sorted[j]) < 0 })
		expectIDs("", sorted)
	})

	DescribeTable("honors the requested order",
		func(order string, expected []string) {
			seedObjects([]string{"zebra", "apple", "banana"})
			expectIDs(order, expected)
		},
		Entry("identifier ascending", "id asc", []string{"apple", "banana", "zebra"}),
		Entry("identifier descending", "id desc", []string{"zebra", "banana", "apple"}),
		Entry("identifier without a direction defaults to ascending", "id", []string{"apple", "banana", "zebra"}),
		Entry("case-insensitive field and direction", "ID DESC", []string{"zebra", "banana", "apple"}),
	)

	It("orders by creation timestamp in both directions", func() {
		ids := seedObjects([]string{"zebra", "apple", "banana"})
		expectIDs("metadata.creation_timestamp asc", ids)
		expectIDs("metadata.creation_timestamp desc", []string{ids[2], ids[1], ids[0]})
	})

	DescribeTable("rejects invalid orders",
		func(order, expectedReason string) {
			seedObjects([]string{"zebra", "apple"})
			_, err := generic.List().SetOrder(order).Do(ctx)
			var validationErr *ErrValidation
			Expect(errors.As(err, &validationErr)).To(BeTrue())
			Expect(err).To(MatchError(ContainSubstring(expectedReason)))
		},
		Entry("unsupported field", "metadata.name", `unsupported order field "metadata.name"`),
		Entry("unsupported direction", "id sideways", `unsupported order direction "sideways"`),
		Entry("too many fields", "id asc extra", `invalid order "id asc extra"`),
	)

	Context("Extended columns", func() {
		It("orders by a registered extended column and keeps the default columns", func() {
			// The epoch sentinel coalesces NULL timestamps, so NULL placement
			// is explicit and direction-symmetric — the same convention the
			// deliveries server registers for next_attempt_timestamp.
			columns := map[string]OrderColumn{
				"status.status_timestamp": {
					Inner: "coalesce((data->'status'->>'status_timestamp')::timestamptz, 'epoch')",
					Outer: "coalesce((page.data->'status'->>'status_timestamp')::timestamptz, 'epoch')",
				},
			}
			ids := seedObjects([]string{"zebra", "apple", "banana", "cherry"})

			// Stamp the first three objects with times that invert their id
			// order; the last one keeps its NULL timestamp, which the sentinel
			// places first ascending and last descending.
			base := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
			for i, id := range ids[:3] {
				tag, err := tx.Exec(ctx, `
					update objects set data = jsonb_set(data, '{status}',
						jsonb_build_object('status_timestamp', $1::text)) where id = $2`,
					base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339Nano), id)
				Expect(err).ToNot(HaveOccurred())
				Expect(tag.RowsAffected()).To(Equal(int64(1)))
			}

			listByTimestamp := func(direction string) []string {
				response, err := generic.List().
					SetLimit(1000).
					SetOrderColumns(columns).
					SetOrder("status.status_timestamp " + direction).
					Do(ctx)
				Expect(err).ToNot(HaveOccurred())
				ids := make([]string, 0, len(response.GetItems()))
				for _, item := range response.GetItems() {
					ids = append(ids, item.GetId())
				}
				return ids
			}

			ascIDs := listByTimestamp("asc")
			// The epoch sentinel of "cherry"'s NULL timestamp sorts first,
			// then the stamped times, which invert the id order:
			Expect(ascIDs).To(Equal([]string{
				ids[3], ids[0], ids[1], ids[2],
			}))

			descIDs := listByTimestamp("desc")
			// Descending is the exact mirror, so NULL placement is
			// direction-symmetric:
			Expect(descIDs).To(Equal([]string{
				ids[2], ids[1], ids[0], ids[3],
			}))

			// The default columns still work alongside the extended one:
			byID, err := generic.List().
				SetLimit(1000).
				SetOrderColumns(columns).
				SetOrder("id desc").
				Do(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(byID.GetItems()[0].GetId()).To(Equal(ids[0]))
		})

		It("rejects a field outside the registered columns", func() {
			request := generic.List().SetOrderColumns(map[string]OrderColumn{
				"status.status_timestamp": {
					Inner: "coalesce((data->'status'->>'status_timestamp')::timestamptz, 'epoch')",
					Outer: "coalesce((page.data->'status'->>'status_timestamp')::timestamptz, 'epoch')",
				},
			})
			_, err := request.SetOrder("status.status_bool").Do(ctx)
			Expect(err).To(MatchError(ContainSubstring("unsupported order field")))
		})
	})
})
