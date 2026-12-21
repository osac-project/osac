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

	"github.com/jackc/pgx/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

type delegatedProjectScopeKey struct{}

type delegatedProjectScope struct {
	table      string
	tenant     string
	projectIDs []string
}

// WithVMProjectScope confines VM DAO reads to the specified immutable project IDs.
func WithVMProjectScope(ctx context.Context, tenant string, projectIDs []string) context.Context {
	return withDelegatedProjectScope(ctx, "compute_instances", tenant, projectIDs)
}

// Keep table selection inside the DAO. Only resources with exact project scoping can opt in.
func withDelegatedProjectScope(ctx context.Context, table, tenant string, projectIDs []string) context.Context {
	return context.WithValue(ctx, delegatedProjectScopeKey{}, delegatedProjectScope{
		table: table, tenant: tenant, projectIDs: slices.Clone(projectIDs),
	})
}

type AccountProjects struct {
	AccountID  string
	Designated bool
	ProjectIDs []string
}

// AccountUseProjects returns distinct referenced accounts, including those whose
// last project disappeared. A missing project cannot disambiguate two accounts.
func (GrantStore) AccountUseProjects(ctx context.Context, tenant, issuer, subject string) ([]AccountProjects, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		select b.data #>> '{spec,account_use,service_account,id}',
			coalesce(m.account_id = b.data #>> '{spec,account_use,service_account,id}', false),
			coalesce(array_agg(distinct p.id) filter (where p.id is not null), '{}')
		from role_bindings b
		join tenants t on t.name = b.tenant and t.deletion_timestamp = 'epoch'
		left join tenant_support_accounts m on m.tenant = b.tenant
		left join lateral jsonb_array_elements(b.data #> '{spec,account_use,projects}') ids(ref) on true
		left join projects p on p.id = ids.ref->>'id' and p.tenant = b.tenant
			and p.name <> '' and not (p.name <@ 'system'::ltree) and p.deletion_timestamp = 'epoch'
		where b.tenant = $1 and b.deletion_timestamp = 'epoch' and b.data->'spec' ? 'account_use'
			and b.data #>> '{spec,account_use,issuer}' = $2 and b.data #>> '{spec,account_use,subject}' = $3
		group by 1, 2`, tenant, issuer, subject)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[AccountProjects])
}

// HasImpersonate checks a live, subject-pinned system User assignment. Method
// wildcards and assignments made in the selected tenant never grant capabilities.
func (GrantStore) HasImpersonate(ctx context.Context, username, subject string) (bool, error) {
	bindings, err := database.LoadUserRoleBindings(ctx, []string{auth.SystemTenant}, username, subject)
	if err != nil {
		return false, err
	}
	var ids []string
	for _, role := range bindings[auth.SystemTenant] {
		ids = append(ids, role.ID)
	}
	if len(ids) == 0 {
		return false, nil
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return false, err
	}
	var allowed bool
	err = tx.QueryRow(ctx, "select exists(select from role_capabilities where role_id=any($1) and capability='impersonate')", ids).Scan(&allowed)
	return allowed, err
}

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
