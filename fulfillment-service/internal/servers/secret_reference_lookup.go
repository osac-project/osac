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
	"sort"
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

func withDatabaseTransactionIfMissing[T any](
	ctx context.Context,
	fn func(context.Context) (T, error),
) (T, error) {
	if _, err := database.TxFromContext(ctx); err == nil {
		return fn(ctx)
	}
	if _, err := database.TxManagerFromContext(ctx); err != nil {
		// Keep lightweight callers that provide a tenancy mock usable without a
		// database manager. Database-backed functions still return their normal
		// missing-transaction error from fn.
		return fn(ctx)
	}
	return database.WithNewTx(ctx, fn)
}

type secretReferenceLookupRequest struct {
	tenant  string
	project string
	id      string
	name    string
}

type secretReferenceLookupResult struct {
	resolved *references.ResolvedRef
	err      error
}

type secretReferenceBatchLookupFunc func(
	context.Context,
	[]secretReferenceLookupRequest,
) (map[secretReferenceLookupRequest]secretReferenceLookupResult, error)

func newSecretReferenceLookup(
	_ *slog.Logger,
	tenancy auth.TenancyLogic,
) (references.ReferenceLookupFunc, error) {
	if tenancy == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}

	lookup := func(ctx context.Context, tenant, project, id, name string) (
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
		defer func() {
			// Expected lookup misses can be handled by public projection without
			// rolling back the surrounding resource operation.
			if errors.Is(err, errSecretReferenceMetadataNotFound) ||
				errors.Is(err, errSecretReferenceMetadataAmbiguous) ||
				errors.Is(err, errSecretReferenceOutsideVisibility) {
				return
			}
			tx.ReportError(&err)
		}()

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

		protected := isProtectedSecretScope(resolved.Tenant, resolved.Project)
		if !protected && !visibility.IsProjectVisible(resolved.Tenant, resolved.Project) {
			return nil, errSecretReferenceOutsideVisibility
		}
		return resolved, nil
	}
	return func(ctx context.Context, tenant, project, id, name string) (
		*references.ResolvedRef, error,
	) {
		return withDatabaseTransactionIfMissing(ctx, func(txCtx context.Context) (*references.ResolvedRef, error) {
			return lookup(txCtx, tenant, project, id, name)
		})
	}, nil
}

func newSecretReferenceBatchLookup(tenancy auth.TenancyLogic) (secretReferenceBatchLookupFunc, error) {
	if tenancy == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}

	lookup := func(
		ctx context.Context,
		requests []secretReferenceLookupRequest,
	) (results map[secretReferenceLookupRequest]secretReferenceLookupResult, err error) {
		results = make(map[secretReferenceLookupRequest]secretReferenceLookupResult, len(requests))
		idsByTenant := make(map[string]map[string]struct{}, len(requests))
		for _, request := range requests {
			if request.id == "" {
				continue
			}
			if idsByTenant[request.tenant] == nil {
				idsByTenant[request.tenant] = make(map[string]struct{})
			}
			idsByTenant[request.tenant][request.id] = struct{}{}
		}
		if len(idsByTenant) == 0 {
			return results, nil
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

		tenantNames := make([]string, 0, len(idsByTenant))
		for tenant := range idsByTenant {
			tenantNames = append(tenantNames, tenant)
		}
		sort.Strings(tenantNames)
		resolvedByTenantAndID := make(map[string]map[string][]*references.ResolvedRef, len(idsByTenant))
		for _, tenant := range tenantNames {
			ids := make([]string, 0, len(idsByTenant[tenant]))
			for id := range idsByTenant[tenant] {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			query, args := secretReferenceMetadataBatchQuery(tenant, ids)
			rows, queryErr := tx.Query(ctx, query, args...)
			if queryErr != nil {
				err = fmt.Errorf("query Secret reference metadata: %w", queryErr)
				return nil, err
			}
			resolvedByID := make(map[string][]*references.ResolvedRef, len(ids))
			for rows.Next() {
				resolved := &references.ResolvedRef{}
				if err = rows.Scan(&resolved.ID, &resolved.Name, &resolved.Tenant, &resolved.Project); err != nil {
					rows.Close()
					return nil, fmt.Errorf("scan Secret reference metadata: %w", err)
				}
				resolvedByID[resolved.ID] = append(resolvedByID[resolved.ID], resolved)
			}
			if err = rows.Err(); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read Secret reference metadata: %w", err)
			}
			rows.Close()
			resolvedByTenantAndID[tenant] = resolvedByID
		}

		for _, request := range requests {
			var matches []*references.ResolvedRef
			for _, resolved := range resolvedByTenantAndID[request.tenant][request.id] {
				if request.tenant != "" && resolved.Tenant != request.tenant {
					continue
				}
				if request.name != "" && resolved.Name != request.name {
					continue
				}
				matches = append(matches, resolved)
			}
			result := secretReferenceLookupResult{}
			switch len(matches) {
			case 0:
				result.err = errSecretReferenceMetadataNotFound
			case 1:
				result.resolved = matches[0]
				protected := isProtectedSecretScope(result.resolved.Tenant, result.resolved.Project)
				if !protected && !visibility.IsProjectVisible(result.resolved.Tenant, result.resolved.Project) {
					result.resolved = nil
					result.err = errSecretReferenceOutsideVisibility
				}
			default:
				result.err = errSecretReferenceMetadataAmbiguous
			}
			results[request] = result
		}
		return results, nil
	}
	return func(
		ctx context.Context,
		requests []secretReferenceLookupRequest,
	) (map[secretReferenceLookupRequest]secretReferenceLookupResult, error) {
		return withDatabaseTransactionIfMissing(ctx, func(txCtx context.Context) (
			map[secretReferenceLookupRequest]secretReferenceLookupResult, error,
		) {
			return lookup(txCtx, requests)
		})
	}, nil
}

func secretReferenceMetadataBatchQuery(tenant string, ids []string) (string, []any) {
	args := make([]any, 0, len(ids)+1)
	placeholders := make([]string, len(ids))
	parameterIndex := 1
	if tenant != "" {
		args = append(args, tenant)
		parameterIndex++
	}
	for index, id := range ids {
		args = append(args, id)
		placeholders[index] = fmt.Sprintf("$%d", parameterIndex+index)
	}
	where := "id in (" + strings.Join(placeholders, ", ") + ")"
	if tenant != "" {
		where = "tenant = $1 and " + where
	}
	return "select id, name, tenant, project::text from secrets where " + where + " order by id", args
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
