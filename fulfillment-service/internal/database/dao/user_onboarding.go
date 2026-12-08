/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package dao

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// HasLiveUser checks for an exact username in the verified tenant, independent of API visibility.
func HasLiveUser(ctx context.Context, tenant, username string) (exists bool, err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return false, err
	}
	defer tx.ReportError(&err)
	err = tx.QueryRow(ctx, `
		select exists (
			select 1 from users
			where tenant = $1 and data -> 'spec' ->> 'username' = $2
			  and deletion_timestamp = 'epoch'
		)
	`, tenant, username).Scan(&exists)
	return
}

// HasLegacyUser recognizes a live root-project User whose exact name matches the login
// username and whose spec predates storing a username. It does not resolve grants.
func HasLegacyUser(ctx context.Context, tenant, username string) (exists bool, err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return false, err
	}
	defer tx.ReportError(&err)
	err = tx.QueryRow(ctx, `
		select exists (
			select 1 from users
			where tenant = $1 and project = ''::ltree and name = $2
			  and coalesce(data -> 'spec' ->> 'username', '') = ''
			  and deletion_timestamp = 'epoch'
		)
	`, tenant, username).Scan(&exists)
	return
}

// LockAndCheckUser serializes creates for the tenant and username until the transaction ends.
// It reports whether any matching User exists and whether at least one is live.
func LockAndCheckUser(ctx context.Context, tenant, username string) (exists, live bool, err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return false, false, err
	}
	defer tx.ReportError(&err)
	_, err = tx.Exec(ctx, `
		select pg_advisory_xact_lock(hashtextextended(jsonb_build_array($1::text, $2::text)::text, 0))
	`, tenant, username)
	if err != nil {
		return false, false, err
	}
	// Read after taking the lock so the query sees any previous creator's commit.
	err = tx.QueryRow(ctx, `
		select count(*) > 0, coalesce(bool_or(deletion_timestamp = 'epoch'), false)
		from users
		where tenant = $1 and data -> 'spec' ->> 'username' = $2
	`, tenant, username).Scan(&exists, &live)
	return
}

// ResolveUserDefaultRole reads the tenant default or its shared fallback and locks the
// selected Role for the transaction. It returns nil if neither default is configured.
func ResolveUserDefaultRole(ctx context.Context, tenant string) (role *privatev1.RoleReference, err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.ReportError(&err)
	var roleID string
	err = tx.QueryRow(ctx, `
		select coalesce(t.data #>> '{spec,default_role,id}', shared.data #>> '{spec,default_role,id}', '')
		from tenants t cross join tenants shared
		where t.id = $1 and t.deletion_timestamp = 'epoch' and shared.id = 'shared'
	`, tenant).Scan(&roleID)
	if err != nil {
		return nil, fmt.Errorf("read tenant default role: %w", err)
	}
	if roleID == "" {
		return nil, nil
	}
	var roleName, roleTenant string
	err = tx.QueryRow(ctx, `
		select name, tenant from roles
		where id = $1 and tenant in ($2, 'shared') and deletion_timestamp = 'epoch'
		for share
	`, roleID, tenant).Scan(&roleName, &roleTenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &ErrNotFound{IDs: []string{roleID}}
	}
	if err != nil {
		return nil, err
	}
	return privatev1.RoleReference_builder{
		Id: roleID, Name: roleName, Tenant: roleTenant, Shared: roleTenant == auth.SharedTenant,
	}.Build(), nil
}
