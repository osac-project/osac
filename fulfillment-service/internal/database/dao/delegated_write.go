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
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
)

func delegatedScope(ctx context.Context) (delegatedProjectScope, bool) {
	scope, ok := ctx.Value(delegatedProjectScopeKey{}).(delegatedProjectScope)
	return scope, ok
}

// WithWorkloadScope binds the generic DAO to the same resource and action
// that RBAC authorized. No table or operation comes from request metadata.
func WithWorkloadScope(ctx context.Context, tenant string, projects []string, method string) (context.Context, error) {
	w, ok := serviceaccounts.WorkloadFor(method)
	if !ok || tenant == "" || tenant == auth.SystemTenant || tenant == auth.SharedTenant || len(projects) == 0 {
		return nil, &ErrDenied{Reason: "invalid delegated scope"}
	}
	scope := delegatedProjectScope{table: TableNameFor(w.Kind), tenant: tenant, projectIDs: slices.Clone(projects)}
	switch w.Verb {
	case "Create":
		scope.write = createOpType
	case "Update":
		scope.write = updateOpType
	case "Delete":
		scope.write = deleteOpType
	}
	return context.WithValue(ctx, delegatedProjectScopeKey{}, scope), nil
}

// ScopeMutation restricts dependency resolution to the owner project before
// any reference lookup. Check the stored owner for Update/Delete, never the
// caller's claim. The DAO rechecks the live grant in the mutation itself.
func ScopeMutation(ctx context.Context, id, project string) (context.Context, error) {
	scope, ok := delegatedScope(ctx)
	if !ok || scope.write == "" {
		return nil, &ErrDenied{Reason: "missing delegated scope"}
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	query := "select id, name from projects where " + liveProjectFilter + " and "
	value := project
	if scope.write == createOpType {
		query += "name=$3"
	} else {
		value = id
		query += "name=(select project from " + pgx.Identifier{scope.table}.Sanitize() + " where tenant=$1 and id=$3)"
	}
	var projectID string
	err = tx.QueryRow(ctx, query, scope.tenant, scope.projectIDs, value).Scan(&projectID, &scope.project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &ErrNotFound{IDs: []string{value}}
	}
	if err != nil {
		return nil, err
	}
	if project != "" && scope.project != project {
		return nil, &ErrDenied{Reason: "conflicting project"}
	}
	scope.projectIDs = []string{projectID}
	scope.targetID = id
	return context.WithValue(ctx, delegatedProjectScopeKey{}, scope), nil
}

// DeletionStatus permits only the server-side lifecycle transition on the
// locked delete target. It never converts a read or another object to Update.
func DeletionStatus(ctx context.Context, id string) context.Context {
	if scope, ok := delegatedScope(ctx); ok && scope.write == deleteOpType && id != "" && id == scope.targetID {
		scope.write = updateOpType
		return context.WithValue(ctx, delegatedProjectScopeKey{}, scope)
	}
	return ctx
}

// DelegatedOwner is available only after the live write grant was narrowed.
func DelegatedOwner(ctx context.Context) (tenant, project string, ok bool) {
	scope, ok := delegatedScope(ctx)
	return scope.tenant, scope.project, ok && scope.write != "" && scope.project != ""
}

// IsDelegatedVMUpdate identifies the scoped server-side mutation, never an
// unverified client selector.
func IsDelegatedVMUpdate(ctx context.Context) bool {
	scope, ok := delegatedScope(ctx)
	return ok && scope.write == updateOpType && scope.table == "compute_instances"
}

func (r *request[O]) checkDelegatedWrite(ctx context.Context, op opType) error {
	scope, ok := delegatedScope(ctx)
	if !ok {
		return nil
	}
	if scope.table == r.dao.table && scope.write == op {
		return nil
	}
	return &ErrDenied{Reason: "write outside delegated operation"}
}

const liveDelegatedProjects = "select name from projects where " + liveProjectFilter
const liveProjectFilter = `tenant = $1
	and id = any($2) and name <> '' and not (name <@ 'system'::ltree) and deletion_timestamp = 'epoch'`

// Hold the exact project through the insert, after the normal tenant/quota lock.
func (s delegatedProjectScope) lockCreateProject(ctx context.Context, tx database.Tx, tenant, project string) error {
	if tenant != s.tenant || project == "" {
		return &ErrDenied{Reason: "project outside delegated scope"}
	}
	var name string
	err := tx.QueryRow(ctx, liveDelegatedProjects+" and name = $3 for share", tenant, s.projectIDs, project).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return &ErrDenied{Reason: "project outside delegated scope"}
	}
	return err
}

func (r *request[O]) addDelegatedVisibility(scope delegatedProjectScope) bool {
	if scope.tenant == "" || len(scope.projectIDs) == 0 {
		return false
	}
	if r.dao.table == scope.table {
		r.sql.filter.WriteString("(tenant = $1 and project in (" + liveDelegatedProjects + "))")
		if scope.targetID != "" {
			r.sql.filter.WriteString(" and id=$3")
			r.sql.params = append(r.sql.params, scope.tenant, scope.projectIDs, scope.targetID)
			return true
		}
	} else {
		// Only a create or update can resolve workload dependencies. Neither
		// an ordinary read nor a delete grants general access to other tables.
		if scope.write == deleteOpType && (r.dao.table == "external_ip_attachments" || r.dao.table == "fabric_domains") {
			// The normal delete guard must see manual attachments to this workload.
			r.sql.filter.WriteString("(tenant=$1 and project in (" + liveDelegatedProjects + "))")
			r.sql.params = append(r.sql.params, scope.tenant, scope.projectIDs)
			return true
		}
		subnetLock := scope.write == deleteOpType && r.dao.table == "subnets"
		if scope.write != createOpType && scope.write != updateOpType && !subnetLock {
			return false
		}
		switch r.dao.table {
		case "tenants":
			// Workload creation checks the target tenant's default networking readiness.
			r.sql.filter.WriteString("(name=$1 and deletion_timestamp='epoch')")
			r.sql.params = append(r.sql.params, scope.tenant)
			return true
		case "storage_backends":
			// The volume tier resolver reads the provider of the shared tier's backend.
			if scope.table != "volumes" || scope.write != createOpType {
				return false
			}
			r.sql.filter.WriteString("(tenant='shared' and project='')")
			return true
		case "network_classes":
			// The canonical networking hub is deployment configuration.
			r.sql.filter.WriteString("(tenant in ('system','shared') and project='')")
			return true
		case "nat_gateways":
			// Cluster creation verifies egress for its resolved VirtualNetwork.
			if scope.table != "clusters" || scope.write != createOpType {
				return false
			}
			fallthrough
		case "virtual_networks", "subnets", "security_groups":
			r.sql.filter.WriteString("(tenant=$1 and (project in (" + liveDelegatedProjects + ") or (project='' and labels->>'osac.openshift.io/default'='true')))")
		case "disk_images", "instance_types", "storage_tiers", "compute_instance_templates", "compute_instance_catalog_items",
			"bare_metal_instance_templates", "bare_metal_instance_catalog_items", "bare_metal_instance_types",
			"cluster_templates", "cluster_catalog_items", "cluster_versions", "add_on_operators":
			r.sql.filter.WriteString("((tenant = $1 and (project = '' or project in (" + liveDelegatedProjects + "))) or (tenant = 'shared' and project = ''))")
		case "secrets", "volumes":
			r.sql.filter.WriteString("(tenant = $1 and project in (" + liveDelegatedProjects + "))")
		default:
			return false
		}
	}
	r.sql.params = append(r.sql.params, scope.tenant, scope.projectIDs)
	return true
}
