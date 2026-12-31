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
	"encoding/json"
	"slices"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// GrantScope requires both ordinary binding management and current project
// management. Tenant-wide administrators can still revoke stale grants.
type GrantScope struct {
	All      bool
	Tenants  []string
	Projects map[string][]string
}

func (scope GrantScope) Covers(tenant, id string) bool {
	return scope.All || slices.Contains(scope.Tenants, tenant) || slices.Contains(scope.Projects[tenant], id)
}

func AccountUseScope(ctx context.Context) (GrantScope, error) {
	var scope GrantScope
	actor, ok := auth.SubjectFromContextOK(ctx)
	if !ok || actor.BindingAdmin == nil {
		return scope, nil
	}
	if actor.BindingAdmin.Platform != nil {
		scope.All = true
		return scope, nil
	}
	var scoped []string
	for tenant := range actor.BindingAdmin.Tenants {
		if auth.IsTenantAdmin(ctx, tenant) {
			scope.Tenants = append(scope.Tenants, tenant)
		} else {
			scoped = append(scoped, tenant)
		}
	}
	if len(scoped) == 0 {
		return scope, nil
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return scope, err
	}
	rows, err := tx.Query(ctx, `
		select distinct p.tenant, p.id
		from users u
		join project_memberships m on m.tenant = u.tenant
			and m.data #> '{spec,users}' @> jsonb_build_array(jsonb_build_object('id', u.id))
		join projects p on p.tenant = m.tenant and p.name = m.project
		where u.data #>> '{status,keycloak_user_id}' = $1 and u.tenant = any($2)
			and u.data #>> '{spec,enabled}' = 'true' and u.deletion_timestamp = 'epoch'
			and m.data #>> '{spec,role}' = 'PROJECT_MEMBERSHIP_ROLE_MANAGER'
			and m.deletion_timestamp = 'epoch' and p.deletion_timestamp = 'epoch'
			and not (p.name <@ 'system'::ltree)`, actor.BindingAdmin.Subject, scoped)
	if err != nil {
		return scope, err
	}
	defer rows.Close()
	scope.Projects = make(map[string][]string)
	for rows.Next() {
		var tenant, id string
		if err := rows.Scan(&tenant, &id); err != nil {
			return scope, err
		}
		scope.Projects[tenant] = append(scope.Projects[tenant], id)
	}
	return scope, rows.Err()
}

func (scope GrantScope) projectJSON() ([]byte, error) {
	return json.Marshal(scope.Projects)
}
