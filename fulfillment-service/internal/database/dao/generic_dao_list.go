/*
Copyright (c) 2025 Red Hat Inc.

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
	"strings"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// ListRequest represents a request to list objects with pagination and filtering.
type ListRequest[O Object] struct {
	request[O]
	filter              string
	limit               int32
	offset              int32
	limitSet            bool
	orderByIDDescending bool
}

// SetFilter sets the CEL expression that defines which objects should be returned.
func (r *ListRequest[O]) SetFilter(value string) *ListRequest[O] {
	r.filter = value
	return r
}

// SetLimit sets the maximum number of items to return. A negative value will cause Do to
// return an error. Zero means return only the count, skipping the item query.
func (r *ListRequest[O]) SetLimit(value int32) *ListRequest[O] {
	r.limit = value
	r.limitSet = true
	return r
}

// SetOffset sets the starting point for pagination.
func (r *ListRequest[O]) SetOffset(value int32) *ListRequest[O] {
	r.offset = value
	return r
}

// SetOrderByIDDescending returns the page in descending ID order when enabled.
func (r *ListRequest[O]) SetOrderByIDDescending(value bool) *ListRequest[O] {
	r.orderByIDDescending = value
	return r
}

// Do executes the list operation and returns the response.
func (r *ListRequest[O]) Do(ctx context.Context) (response *ListResponse[O], err error) {
	r.tx, err = database.TxFromContext(ctx)
	if err != nil {
		return
	}
	defer r.tx.ReportError(&err)
	response, err = r.do(ctx)
	return
}

func (r *ListRequest[O]) do(ctx context.Context) (response *ListResponse[O], err error) {
	// Reject negative limits early:
	if r.limit < 0 {
		err = &ErrValidation{
			Reason: fmt.Sprintf("limit must be a non-negative integer, but it is %d", r.limit),
		}
		return
	}

	// Check visibility:
	ok, err := r.addVisibilityFilter(ctx)
	if err != nil {
		return
	}
	if !ok {
		response = &ListResponse[O]{}
		return
	}

	// Calculate the requested filter:
	if r.filter != "" {
		var filter string
		var filterArgs []any
		filter, filterArgs, err = r.dao.filterTranslator.Translate(ctx, r.filter, len(r.sql.params))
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
	}

	var from strings.Builder
	source := r.dao.table
	if source == "audit_records" && !r.visibility.IsTotal() {
		source = tenantAuditRecords
	}
	fmt.Fprintf(&from, ` from %s`, source)
	if r.sql.filter.Len() > 0 {
		from.WriteString(` where `)
		from.WriteString(r.sql.filter.String())
	}
	countSQL := `select count(*)` + from.String()
	var total int32

	// Return only the count for explicit zero limit:
	if r.limitSet && r.limit == 0 {
		err = func() (err error) {
			start := time.Now()
			defer func() { r.recordOpDuration(countOpType, start, err) }()
			return r.queryRow(ctx, countOpType, countSQL, r.sql.params...).Scan(&total)
		}()
		if err != nil {
			return
		}
		response = &ListResponse[O]{total: total}
		return
	}

	// Count and page must use the same statement snapshot, even for an empty page.
	var buffer strings.Builder
	buffer.WriteString(`
		select
			id,
			name,
			creation_timestamp,
			deletion_timestamp,
			finalizers,
			creator,
			tenant,
			project,
			description,
			labels,
			annotations,
			version,
			data
		`)
	buffer.WriteString(from.String())
	orderDirection := "asc"
	if r.orderByIDDescending {
		orderDirection = "desc"
	}
	fmt.Fprintf(&buffer, ` order by id %s`, orderDirection)

	// Add the offset:
	offset := max(r.offset, 0)
	r.sql.params = append(r.sql.params, offset)
	fmt.Fprintf(&buffer, ` offset $%d`, len(r.sql.params))

	// Add the limit (negative already rejected, explicit zero already handled):
	limit := r.limit
	if limit == 0 {
		limit = r.dao.defaultLimit
	} else if limit > r.dao.maxLimit {
		limit = r.dao.maxLimit
	}
	r.sql.params = append(r.sql.params, limit)
	fmt.Fprintf(&buffer, ` limit $%d`, len(r.sql.params))

	// The count anchor keeps the total when the requested page is empty.
	sql := fmt.Sprintf(`select counts.total, page.* from (%s) as counts(total)
		left join (%s) as page on true order by page.id %s`, countSQL, buffer.String(), orderDirection)
	var items []O
	err = func() (err error) {
		start := time.Now()
		rows, err := r.query(ctx, listOpType, sql, r.sql.params...)
		defer func() {
			r.recordOpDuration(listOpType, start, err)
		}()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			// The count anchor still returns one row when the page is empty. The LEFT JOIN fills
			// page.* with NULL, so page.id (column 1, after counts.total) marks this synthetic row.
			// Keep total and skip object decoding.
			if rows.RawValues()[1] == nil {
				err = rows.Scan(&total, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
				if err != nil {
					return err
				}
				continue
			}
			var stored storedObject
			err = rows.Scan(
				&total,
				&stored.id,
				&stored.name,
				&stored.creationTs,
				&stored.deletionTs,
				&stored.finalizers,
				&stored.creator,
				&stored.tenant,
				&stored.project,
				&stored.description,
				&stored.labelsData,
				&stored.annotationsData,
				&stored.version,
				&stored.data,
			)
			if err != nil {
				return err
			}
			item, err := r.objectFromRow(stored)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	}()
	if err != nil {
		return
	}

	// Create and return the response:
	response = &ListResponse[O]{
		size:  int32(len(items)), // #nosec G115 -- bounded by MaxLimit
		total: total,
		items: items,
	}
	return
}

// Present a tenant-safe relation to BOTH the count and page queries, including
// CEL expressions. A delegated event is never an ordinary row for the caller's
// home tenant, even when that tenant is also the target. Only a verified target
// gets the completion. Project a small allowlist rather than redacting the actor
// after filtering or exposing identifying metadata from the stored record.
const tenantAuditRecords = `(
	select id, name, creation_timestamp, deletion_timestamp, finalizers, creator,
	       tenant, project, description, labels, annotations, version, data
	from audit_records
	where not (coalesce(data->'actor', '{}'::jsonb) ?| array['on_behalf', 'onBehalf'])
	union all
	select id, id, creation_timestamp, deletion_timestamp, '{}'::text[], '',
	       data #>> '{actor,on_behalf,target_tenant}', ''::ltree, null::text,
	       '{}'::jsonb, '{}'::jsonb, version,
	       jsonb_build_object(
	           'request_id', data->'request_id',
	           'event_timestamp', data->'event_timestamp',
	           'source', data->'source',
	           'action', data->'action',
	           'outcome', data->'outcome',
	           'actor', jsonb_build_object('category', 'Cloud Provider Admin'))
	from audit_records
	where data #>> '{actor,on_behalf,target_tenant}' <> ''
	  and data->>'outcome' <> 'PENDING'
) as audit_records`

// ListResponse represents the result of a list operation.
type ListResponse[O Object] struct {
	size  int32
	total int32
	items []O
}

// GetSize returns the actual number of items returned.
func (r *ListResponse[O]) GetSize() int32 {
	return r.size
}

// GetTotal returns the total number of items available.
func (r *ListResponse[O]) GetTotal() int32 {
	return r.total
}

// GetItems returns the list of items.
func (r *ListResponse[O]) GetItems() []O {
	return r.items
}

// List creates and returns a new list request.
func (d *GenericDAO[O]) List() *ListRequest[O] {
	return &ListRequest[O]{
		dao: d,
	}
}

// DrainPages lists every row the given page-listing function matches, draining page by
// page until the listing's total is read. The listing function receives the page size and
// the offset, and returns one page together with the total number of rows the listing
// matches. It refuses the drift a listing can show while rows move under it: a page that
// holds more items than its total counts, a total that changes between pages, and an
// empty page that still leaves rows of the total unread.
func DrainPages[T any](
	ctx context.Context,
	list func(ctx context.Context, limit, offset int32) (page []T, total int32, err error),
) ([]T, error) {
	const pageSize = 100
	var items []T
	var total int32
	for offset := int32(0); ; {
		page, pageTotal, listErr := list(ctx, pageSize, offset)
		if listErr != nil {
			return nil, listErr
		}
		if pageTotal < 0 || int64(len(page)) > int64(pageTotal) {
			return nil, errors.New("the listing returned an invalid page")
		}
		if total == 0 {
			total = pageTotal
		} else if total != pageTotal {
			return nil, errors.New("the listing total changed while it was being read")
		}
		items = append(items, page...)
		if int64(len(items)) >= int64(total) {
			return items, nil
		}
		if len(page) == 0 {
			return nil, errors.New("the listing returned an incomplete page")
		}
		size := int32(len(page)) // #nosec G115 -- bounded by the requested page size
		offset += size
	}
}
