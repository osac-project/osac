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
	"encoding/json"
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

// BulkUpdateRequest represents a request to replace one field of the data document of every object
// matching a CEL filter, using a single SQL update.
type BulkUpdateRequest[O Object] struct {
	request[O]
	filter    string
	fieldPath string
	value     any
}

// SetFilter sets the CEL expression that selects which objects to update.
func (r *BulkUpdateRequest[O]) SetFilter(value string) *BulkUpdateRequest[O] {
	r.filter = value
	return r
}

// SetFieldPath sets the dotted path of the field of the data document that will be replaced, for
// example `spec.state`. The segments must be the proto field names the data document uses.
func (r *BulkUpdateRequest[O]) SetFieldPath(value string) *BulkUpdateRequest[O] {
	r.fieldPath = value
	return r
}

// SetValue sets the replacement value of the field. It is encoded to JSON the same way the data
// document stores it.
func (r *BulkUpdateRequest[O]) SetValue(value any) *BulkUpdateRequest[O] {
	r.value = value
	return r
}

// Do executes the bulk update operation and returns the response.
func (r *BulkUpdateRequest[O]) Do(ctx context.Context) (response *BulkUpdateResponse, err error) {
	r.tx, err = database.TxFromContext(ctx)
	if err != nil {
		return
	}
	defer r.tx.ReportError(&err)
	response, err = r.do(ctx)
	return
}

func (r *BulkUpdateRequest[O]) do(ctx context.Context) (response *BulkUpdateResponse, err error) {
	// Check parameters:
	if r.filter == "" {
		err = errors.New("filter is mandatory")
		return
	}
	if r.fieldPath == "" {
		err = errors.New("field path is mandatory")
		return
	}
	fieldPath := strings.Split(r.fieldPath, ".")
	for _, segment := range fieldPath {
		if segment == "" {
			err = fmt.Errorf("field path '%s' has an empty segment", r.fieldPath)
			return
		}
	}
	if r.value == nil {
		err = fmt.Errorf("value of field '%s' is mandatory", r.fieldPath)
		return
	}
	value, err := json.Marshal(r.value)
	if err != nil {
		err = fmt.Errorf("failed to encode the value of field '%s': %w", r.fieldPath, err)
		return
	}

	// Check visibility. A caller that can see no tenant updates nothing:
	ok, err := r.addVisibilityFilter(auth.ContextForMutationTarget(ctx))
	if err != nil {
		return
	}
	if !ok {
		response = &BulkUpdateResponse{}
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

	// Build the SQL statement. Like the single-object update it doesn't check any version: bulk
	// mode has no single version to compare, and it advances the version of every updated row.
	r.sql.params = append(r.sql.params, fieldPath)
	pathIndex := len(r.sql.params)
	r.sql.params = append(r.sql.params, string(value))
	valueIndex := len(r.sql.params)
	var buffer strings.Builder
	fmt.Fprintf(&buffer, `update %s set`, r.dao.table)
	fmt.Fprintf(&buffer, ` data = jsonb_set(data, $%d, $%d::jsonb)`, pathIndex, valueIndex)
	fmt.Fprintf(&buffer, `, version = version + 1`)
	if r.sql.filter.Len() > 0 {
		fmt.Fprintf(&buffer, ` where %s`, r.sql.filter.String())
	}

	// Run the SQL statement:
	sql := buffer.String()
	if err = r.setLocalVariables(ctx); err != nil {
		return
	}
	var count int64
	err = func() (err error) {
		tag, err := r.exec(ctx, updateOpType, sql, r.sql.params...)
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
			"bulk update of table '%s' touched %d rows, which exceeds the maximum count",
			r.dao.table, count,
		)
		return
	}

	// Create and return the response:
	response = &BulkUpdateResponse{
		count: int32(count), // #nosec G115 -- guarded above
	}
	return
}

// translateError translates raw PostgreSQL errors into domain-specific error types. The immutable
// fields trigger of a table may reject the write when the requested field is protected; its detail
// is a JSON array of the dotted data paths the caller tried to change.
func (r *BulkUpdateRequest[O]) translateError(ctx context.Context, err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case errImmutableCode:
		if pgErr.Detail == "" {
			r.dao.logger.WarnContext(
				ctx,
				"Empty detail in immutable data field trigger error",
				slog.Any("error", err),
			)
			return &ErrImmutable{}
		}
		var fields []string
		if jsonErr := json.Unmarshal([]byte(pgErr.Detail), &fields); jsonErr != nil {
			r.dao.logger.WarnContext(
				ctx,
				"Failed to parse the field names from the immutable data field trigger detail",
				slog.Any("error", err),
			)
			return &ErrImmutable{}
		}
		if len(fields) == 0 {
			r.dao.logger.WarnContext(
				ctx,
				"Empty field list in the immutable data field trigger detail",
				slog.Any("error", err),
			)
			return &ErrImmutable{}
		}
		return &ErrImmutable{Fields: fields}
	case pgerrcode.DeadlockDetected:
		return &ErrDeadlock{}
	default:
		return err
	}
}

// BulkUpdateResponse represents the result of a bulk update operation.
type BulkUpdateResponse struct {
	count int32
}

// GetCount returns the number of objects that the update changed.
func (r *BulkUpdateResponse) GetCount() int32 {
	return r.count
}

// BulkUpdate creates and returns a new bulk update request.
func (d *GenericDAO[O]) BulkUpdate() *BulkUpdateRequest[O] {
	return &BulkUpdateRequest[O]{
		dao: d,
	}
}
