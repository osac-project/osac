/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package database

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// LoadRolePermissions loads the current permissions of the selected Roles
// by ID. Deleted and missing Roles contribute no rules.
func LoadRolePermissions(
	ctx context.Context, keys []authz.RoleKey,
) (result map[authz.RoleKey][]*privatev1.PermissionRule, err error) {
	tx, err := TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.ReportError(&err)

	ids := make([]string, 0, len(keys))
	tenants := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.ID)
		tenants = append(tenants, key.Tenant)
	}
	rows, err := tx.Query(ctx, `
  select r.id, r.tenant, r.data
  from roles r
  join active_roles active on active.id = r.id
  where (r.id, r.tenant) in (select * from unnest($1::text[], $2::text[]))
    and r.deletion_timestamp = 'epoch'
 `, ids, tenants)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result = make(map[authz.RoleKey][]*privatev1.PermissionRule, len(keys))
	for rows.Next() {
		var key authz.RoleKey
		var data []byte
		if err := rows.Scan(&key.ID, &key.Tenant, &data); err != nil {
			return nil, err
		}
		role := &privatev1.Role{}
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, role); err != nil {
			return nil, fmt.Errorf("decode Role %q: %w", key.ID, err)
		}
		result[key] = role.GetSpec().GetPermissions()
	}
	return result, rows.Err()
}
