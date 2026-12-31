/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package dao

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// BulkDeleteRequest represents a request to delete every object matching a CEL filter, archiving
// each removed row the way the single-object delete does.
type BulkDeleteRequest[O Object] struct {
	request[O]
	filter string
}

// SetFilter sets the CEL expression that selects which objects to delete.
func (r *BulkDeleteRequest[O]) SetFilter(value string) *BulkDeleteRequest[O] {
	r.filter = value
	return r
}

// Do executes the bulk delete operation and returns the response.
func (r *BulkDeleteRequest[O]) Do(ctx context.Context) (response *BulkDeleteResponse, err error) {
	r.tx, err = database.TxFromContext(ctx)
	if err != nil {
		return
	}
	defer r.tx.ReportError(&err)
	response, err = r.do(ctx)
	return
}

func (r *BulkDeleteRequest[O]) do(ctx context.Context) (response *BulkDeleteResponse, err error) {
	// Check parameters:
	if r.filter == "" {
		err = errors.New("filter is mandatory")
		return
	}

	// Check visibility. A caller that can see no tenant deletes nothing:
	ok, err := r.addVisibilityFilter(auth.ContextForMutationTarget(ctx))
	if err != nil {
		return
	}
	if !ok {
		response = &BulkDeleteResponse{}
		return
	}

	// Calculate the requested filter:
	filter, filterArgs, err := r.dao.filterTranslator.Translate(ctx, r.filter, len(r.sql.params))
	if err != nil {
		err = &ErrInvalidFilter{Reason: err.Error()}
		return
	}
	r.sql.params = append(r.sql.params, filterArgs...)
	if r.sql.filter.Len() > 0 {
		r.sql.filter.WriteString(` and `)
	}
	r.sql.filter.WriteString(`(`)
	r.sql.filter.WriteString(filter)
	r.sql.filter.WriteString(`)`)
	// A row that carries finalizers is not removable — the single-object delete leaves it in
	// place, deleting — so the bulk delete skips it instead of stranding it outside the archive.
	r.sql.filter.WriteString(` and finalizers = '{}'`)

	// Build the SQL statement. Like the single-object delete it doesn't check any version: bulk
	// mode has no single version to compare. One statement does per matching row what
	// DeleteRequest does: `deleted` removes the row, and the insert stores it in the archive
	// table exactly the way archive() writes it — same columns, and the deletion-timestamp
	// transform of the single-object soft delete. The change triggers still record every removed
	// row, and the number of archived rows is the number of removed rows.
	var buffer strings.Builder
	fmt.Fprintf(
		&buffer,
		`
		with deleted as (
			delete from %s
			where %s
			returning
				id,
				name,
				creation_timestamp,
				deletion_timestamp,
				creator,
				tenant,
				project,
				description,
				labels,
				annotations,
				version,
				data
		)
		insert into archived_%s (
			id,
			name,
			creation_timestamp,
			deletion_timestamp,
			creator,
			tenant,
			project,
			description,
			labels,
			annotations,
			version,
			data
		)
		select
			id,
			name,
			creation_timestamp,
			case
				when deletion_timestamp = 'epoch' then now()
				else deletion_timestamp
			end,
			creator,
			tenant,
			project,
			description,
			labels,
			annotations,
			version,
			data
		from deleted
		`,
		r.dao.table,
		r.sql.filter.String(),
		r.dao.table,
	)

	// Run the SQL statement:
	sql := buffer.String()
	if err = r.setLocalVariables(ctx); err != nil {
		return
	}
	var count int64
	err = func() (err error) {
		tag, err := r.exec(ctx, deleteOpType, sql, r.sql.params...)
		if err != nil {
			return err
		}
		count = tag.RowsAffected()
		return nil
	}()
	if err != nil {
		err = r.translateError(ctx, err)
		return
	}
	if count > math.MaxInt32 {
		err = fmt.Errorf(
			"bulk delete of table '%s' touched %d rows, which exceeds the maximum count",
			r.dao.table, count,
		)
		return
	}

	// Create and return the response:
	response = &BulkDeleteResponse{
		count: int32(count), // #nosec G115 -- guarded above
	}
	return
}

// translateError translates raw PostgreSQL errors into domain-specific error types. The archive
// insert can hit the same in-use triggers and foreign keys as the single-object delete's archive
// step, and the delete can hit a deadlock.
func (r *BulkDeleteRequest[O]) translateError(ctx context.Context, err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case errInUseCode:
		return &ErrInUse{
			Reason: pgErr.Message,
		}
	case pgerrcode.ForeignKeyViolation:
		r.dao.logger.WarnContext(
			ctx,
			"Object cannot be deleted because it is still referenced by other objects",
			slog.String("table", pgErr.TableName),
			slog.String("constraint", pgErr.ConstraintName),
			slog.Any("error", err),
		)
		return &ErrInUse{
			Reason: "object cannot be deleted because it is still referenced by other objects",
		}
	case pgerrcode.DeadlockDetected:
		return &ErrDeadlock{}
	default:
		return err
	}
}

// BulkDeleteResponse represents the result of a bulk delete operation.
type BulkDeleteResponse struct {
	count int32
}

// GetCount returns the number of objects that the delete removed.
func (r *BulkDeleteResponse) GetCount() int32 {
	return r.count
}

// BulkDelete creates and returns a new bulk delete request.
func (d *GenericDAO[O]) BulkDelete() *BulkDeleteRequest[O] {
	return &BulkDeleteRequest[O]{
		dao: d,
	}
}
