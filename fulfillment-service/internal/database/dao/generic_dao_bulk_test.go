/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package dao

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// The bulk requests run their own SQL statements, and neither statement is reachable through any
// other request type, so their error translation needs specs of its own. Each spec injects a raw
// PostgreSQL error — or a command tag with an impossible row count — through a mocked transaction,
// and asserts the translated error, both its type and its message.
var _ = Describe("Generic DAO bulk operations", func() {
	var (
		ctx     context.Context
		tx      *database.MockTx
		generic *GenericDAO[*privatev1.Notification]
	)

	BeforeEach(func() {
		// Create the mock controller:
		ctrl := gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		// Create a tenancy logic without restrictions:
		tenancy := auth.NewMockTenancyLogic(ctrl)
		tenancy.EXPECT().DetermineVisibility(gomock.Any()).
			Return(auth.TotalVisibility(), nil).
			AnyTimes()

		// Create the mocked transaction and add it to the context:
		tx = database.NewMockTx(ctrl)
		ctx = database.TxIntoContext(context.Background(), tx)

		// Create the DAO:
		var err error
		generic, err = NewGenericDAO[*privatev1.Notification]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Every request reports the result error to the transaction:
		tx.EXPECT().ReportError(gomock.Any()).AnyTimes()
	})

	// bulkUpdate marks every unread notification as read.
	bulkUpdate := func() error {
		_, err := generic.BulkUpdate().
			SetFilter(`this.spec.state == 1`).
			SetFieldPath("spec.state").
			SetValue(2).
			Do(ctx)
		return err
	}

	// bulkDelete deletes every unread notification.
	bulkDelete := func() error {
		_, err := generic.BulkDelete().
			SetFilter(`this.spec.state == 1`).
			Do(ctx)
		return err
	}

	// tooMany is one more than the maximum count a bulk response can report.
	const tooMany = math.MaxInt32 + 1

	Describe("BulkUpdate", func() {
		It("Rejects a write the immutable data trigger refuses, with the fields it names", func() {
			// The second gomock.Any covers the variadic arguments of Exec as a whole.
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.CommandTag{}, &pgconn.PgError{
					Code:   errImmutableCode,
					Detail: `["metadata.name", "spec.kind"]`,
				})
			err := bulkUpdate()
			errImmutable, ok := errors.AsType[*ErrImmutable](err)
			Expect(ok).To(BeTrue())
			Expect(errImmutable.Fields).To(ConsistOf("metadata.name", "spec.kind"))
			Expect(errImmutable.Error()).To(Equal(
				"fields 'metadata.name' and 'spec.kind' are immutable",
			))
		})

		DescribeTable("Rejects a write the immutable data trigger refuses without a usable detail",
			func(detail string) {
				tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
					Return(pgconn.CommandTag{}, &pgconn.PgError{
						Code:   errImmutableCode,
						Detail: detail,
					})
				err := bulkUpdate()
				errImmutable, ok := errors.AsType[*ErrImmutable](err)
				Expect(ok).To(BeTrue())
				Expect(errImmutable.Fields).To(BeEmpty())
				Expect(errImmutable.Error()).To(Equal("some fields are immutable"))
			},
			Entry("detail is empty", ""),
			Entry("detail is not JSON", "metadata.name"),
			Entry("detail is an empty array", "[]"),
		)

		It("Rejects a write that deadlocks, asking the caller to retry", func() {
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.CommandTag{}, &pgconn.PgError{
					Code: pgerrcode.DeadlockDetected,
				})
			err := bulkUpdate()
			errDeadlock, ok := errors.AsType[*ErrDeadlock](err)
			Expect(ok).To(BeTrue())
			Expect(errDeadlock.Error()).To(Equal("concurrent modification detected, please retry"))
		})

		It("Rejects an update that touches too many rows to count", func() {
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", tooMany)), nil)
			err := bulkUpdate()
			Expect(err).To(MatchError(fmt.Sprintf(
				"bulk update of table 'notifications' touched %d rows, which exceeds the maximum count",
				tooMany,
			)))
		})

		It("Returns errors that are not from PostgreSQL unchanged", func() {
			failure := errors.New("connection reset by peer")
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.CommandTag{}, failure)
			err := bulkUpdate()
			Expect(err).To(MatchError(failure))
		})
	})

	Describe("BulkDelete", func() {
		It("Rejects a delete the in-use trigger refuses, with the trigger's reason", func() {
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.CommandTag{}, &pgconn.PgError{
					Code:    errInUseCode,
					Message: "notification 'my-notification' is still referenced",
				})
			err := bulkDelete()
			errInUse, ok := errors.AsType[*ErrInUse](err)
			Expect(ok).To(BeTrue())
			Expect(errInUse.Reason).To(Equal("notification 'my-notification' is still referenced"))
			Expect(errInUse.Error()).To(Equal("notification 'my-notification' is still referenced"))
		})

		It("Rejects a delete that breaks a foreign key, without the constraint detail", func() {
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.CommandTag{}, &pgconn.PgError{
					Code:           pgerrcode.ForeignKeyViolation,
					ConstraintName: "some_table_some_fk",
					TableName:      "some_table",
				})
			err := bulkDelete()
			errInUse, ok := errors.AsType[*ErrInUse](err)
			Expect(ok).To(BeTrue())
			Expect(errInUse.Error()).To(Equal(
				"object cannot be deleted because it is still referenced by other objects",
			))
		})

		It("Rejects a delete that deadlocks, asking the caller to retry", func() {
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.CommandTag{}, &pgconn.PgError{
					Code: pgerrcode.DeadlockDetected,
				})
			err := bulkDelete()
			errDeadlock, ok := errors.AsType[*ErrDeadlock](err)
			Expect(ok).To(BeTrue())
			Expect(errDeadlock.Error()).To(Equal("concurrent modification detected, please retry"))
		})

		It("Rejects a delete that touches too many rows to count", func() {
			tx.EXPECT().Exec(ctx, gomock.Any(), gomock.Any()).
				Return(pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", tooMany)), nil)
			err := bulkDelete()
			Expect(err).To(MatchError(fmt.Sprintf(
				"bulk delete of table 'notifications' touched %d rows, which exceeds the maximum count",
				tooMany,
			)))
		})
	})
})
