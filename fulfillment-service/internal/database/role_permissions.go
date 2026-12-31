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

// LoadUserRoleBindings resolves live user and role references in the verified
// organization tenants. The Keycloak subject pins grants to the broker identity
// even if the username is subsequently reused.
func LoadUserRoleBindings(ctx context.Context, tenants []string, username, subject string,
) (result map[string][]authz.RoleKey, err error) {
	tx, err := TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.ReportError(&err)

	rows, err := tx.Query(ctx, `
		select distinct b.tenant, coalesce(r.id, ''), coalesce(r.tenant, '')
		from users u
		join active_users au on au.id = u.id
		join role_bindings b on b.tenant = u.tenant
			and b.data->'spec'->'users' @> jsonb_build_array(jsonb_build_object('id', u.id))
		join active_role_bindings ab on ab.id = b.id
		left join roles r on r.id = b.data #>> '{spec,role,id}'
			and u.data #>> '{status,keycloak_user_id}' = $3
			and u.data #>> '{spec,enabled}' = 'true'
			and r.tenant in (b.tenant, 'shared') and r.deletion_timestamp = 'epoch'
			and exists (select from active_roles ar where ar.id = r.id)
		where u.tenant = any($1)
			and (u.data #>> '{status,keycloak_user_id}' = $3 or u.data #>> '{spec,username}' = $2)
			and u.deletion_timestamp = 'epoch'
			and b.deletion_timestamp = 'epoch'
	`, tenants, username, subject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result = make(map[string][]authz.RoleKey)
	for rows.Next() {
		var tenant string
		var key authz.RoleKey
		if err = rows.Scan(&tenant, &key.ID, &key.Tenant); err != nil {
			return nil, err
		}
		// A binding with an unresolved reference still suppresses the fallback.
		keys := result[tenant]
		if key.ID != "" {
			keys = append(keys, key)
		}
		result[tenant] = keys
	}
	return result, rows.Err()
}

// LoadRoleMemberUsernames returns the login usernames of the users bound to
// the Role in one tenant. It is the reverse of LoadUserRoleBindings and
// applies the same predicates: live and enabled users, live bindings, and a
// role reference that resolves to a live Role of the binding's tenant or of
// the shared tenant. A disabled user is not a member, matching the
// authorization decision that grants a Role's permissions only to enabled
// users. The usernames are distinct and ordered; a Role without members
// yields an empty list.
func LoadRoleMemberUsernames(ctx context.Context, tenant, roleID string) (result []string, err error) {
	tx, err := TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.ReportError(&err)

	rows, err := tx.Query(ctx, `
		select distinct u.data #>> '{spec,username}'
		from role_bindings b
		join active_role_bindings ab on ab.id = b.id
		join roles r on r.id = b.data #>> '{spec,role,id}'
			and r.tenant in (b.tenant, 'shared')
			and r.deletion_timestamp = 'epoch'
			and exists (select from active_roles ar where ar.id = r.id)
		cross join lateral jsonb_array_elements(b.data -> 'spec' -> 'users') as user_ref
		join users u on u.id = user_ref ->> 'id'
			and u.tenant = b.tenant
		join active_users au on au.id = u.id
		where b.tenant = $1
			and r.id = $2
			and u.data #>> '{spec,enabled}' = 'true'
			and u.deletion_timestamp = 'epoch'
			and b.deletion_timestamp = 'epoch'
			and coalesce(u.data #>> '{spec,username}', '') <> ''
		order by 1`, tenant, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result = []string{}
	for rows.Next() {
		var username string
		if err = rows.Scan(&username); err != nil {
			return nil, err
		}
		result = append(result, username)
	}
	return result, rows.Err()
}
