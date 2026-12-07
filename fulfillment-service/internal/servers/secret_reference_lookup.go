/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
)

var (
	errSecretReferenceMetadataNotFound  = errors.New("secret reference metadata was not found")
	errSecretReferenceMetadataAmbiguous = errors.New("secret reference metadata is ambiguous")
	errSecretReferenceOutsideVisibility = errors.New("secret reference is outside caller visibility")
)

func newSecretReferenceLookup(
	_ *slog.Logger,
	tenancy auth.TenancyLogic,
) (references.ReferenceLookupFunc, error) {
	if tenancy == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}

	return func(ctx context.Context, tenant, project, id, name string) (
		resolved *references.ResolvedRef, err error,
	) {
		if id == "" && name == "" {
			return nil, errors.New("secret reference must specify id or name")
		}

		visibility, err := tenancy.DetermineVisibility(ctx)
		if err != nil {
			return nil, fmt.Errorf("determine Secret reference visibility: %w", err)
		}

		tx, err := database.TxFromContext(ctx)
		if err != nil {
			return nil, fmt.Errorf("get transaction for Secret reference metadata: %w", err)
		}
		defer tx.ReportError(&err)

		query, args := secretReferenceMetadataQuery(tenant, project, id, name)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("query Secret reference metadata: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			if resolved != nil {
				return nil, errSecretReferenceMetadataAmbiguous
			}
			resolved = &references.ResolvedRef{}
			if err = rows.Scan(&resolved.ID, &resolved.Name, &resolved.Tenant, &resolved.Project); err != nil {
				return nil, fmt.Errorf("scan Secret reference metadata: %w", err)
			}
		}
		if err = rows.Err(); err != nil {
			return nil, fmt.Errorf("read Secret reference metadata: %w", err)
		}
		if resolved == nil {
			return nil, errSecretReferenceMetadataNotFound
		}

		protected := resolved.Tenant == auth.SystemTenant ||
			auth.IsInReservedSystemProjectScope(resolved.Tenant, resolved.Project)
		if !protected && !visibility.IsProjectVisible(resolved.Tenant, resolved.Project) {
			return nil, errSecretReferenceOutsideVisibility
		}
		return resolved, nil
	}, nil
}

func secretReferenceMetadataQuery(tenant, project, id, name string) (string, []any) {
	conditions := make([]string, 0, 4)
	args := make([]any, 0, 4)
	addCondition := func(condition string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(condition, len(args)))
	}

	if id != "" {
		addCondition("id = $%d", id)
		if name != "" {
			addCondition("name = $%d", name)
		}
		if tenant != "" {
			addCondition("tenant = $%d", tenant)
		}
	} else {
		addCondition("name = $%d", name)
		if tenant != "" {
			addCondition("tenant = $%d", tenant)
		}
		if tenant != "" || project != "" {
			addCondition("project::text = $%d", project)
		}
	}

	return "select id, name, tenant, project::text from secrets where " +
		strings.Join(conditions, " and ") + " order by id limit 2", args
}
