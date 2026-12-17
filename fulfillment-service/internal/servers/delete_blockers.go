/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"

	"github.com/gobuffalo/flect"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/packages"
)

func blockingKind(table string) string {
	name := dao.KindNameFor(table)
	fullName := protoreflect.FullName(packages.PrivateV1).Append(protoreflect.Name(flect.Pascalize(name)))
	if kind, err := protoregistry.GlobalTypes.FindMessageByName(fullName); err == nil {
		return string(kind.Descriptor().Name())
	}
	return name
}

// inUseErrorMessage renders an ErrInUse for API callers. When the rejected foreign key comes from a known table it
// names the blocking kind and the next step; otherwise it keeps the generic message. It contains the substring
// "still referenced by" in both cases, which the project reconciler uses to keep the finalizer and retry.
func inUseErrorMessage(err *dao.ErrInUse) string {
	// A tenant that still has projects renders its own message in the DAO; naming the table
	// there would turn it into a generic project reference and lose the tenant identity.
	if err.Constraint == "projects_tenant_fk" {
		return err.Error()
	}
	if err.Table != "" {
		return fmt.Sprintf(
			"object cannot be deleted because it is still referenced by %s resources; delete them first",
			blockingKind(err.Table),
		)
	}
	return err.Error()
}

type tenantDependency struct {
	kind, name, id string
	count          int
}

func firstManualTenantDependency(ctx context.Context, tenant string) (*tenantDependency, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct rel.relname::text from pg_constraint fk
		join pg_class rel on rel.oid = fk.conrelid
		join pg_attribute tenant on tenant.attrelid = rel.oid and tenant.attname = 'tenant'
		join pg_attribute project on project.attrelid = rel.oid and project.attname = 'project'
		where fk.contype = 'f' and fk.confdeltype in ('a', 'r')
		and ((fk.confrelid = 'public.projects'::regclass and fk.conkey = array[tenant.attnum, project.attnum])
		  or (fk.confrelid = 'public.tenants'::regclass and fk.conkey = array[tenant.attnum]))
		and rel.relnamespace = 'public'::regnamespace
		and exists (select 1 from pg_trigger changes where changes.tgrelid = rel.oid and changes.tgname = 'enqueue_change')
		order by 1`)
	if err != nil {
		return nil, err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, table := range tables {
		query := `select count(*) over (), id, case when name::text = '' then id else
			coalesce(nullif(project::text, ''), '<root>') || '/' || name::text end from ` +
			pgx.Identifier{"public", table}.Sanitize() + ` where tenant = $1`
		args := []any{tenant}
		switch table {
		case "tenants", "projects", "project_memberships", "role_bindings", "users", "secrets", "quota_limits", "quota_thresholds", "quota_limit_requests":
			continue
		case "external_ip_attachments", "nat_gateways", "external_ips", "security_groups", "subnets", "virtual_networks":
			query += ` and labels ->> $2::text is distinct from 'true'`
			args = append(args, defaultLabel)
		}
		var ref tenantDependency
		err = tx.QueryRow(ctx, query+` order by id limit 1`, args...).Scan(&ref.count, &ref.id, &ref.name)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ref.kind = blockingKind(table)
		return &ref, nil
	}
	return nil, nil
}
