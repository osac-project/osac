/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// TenantAdminUsernames returns the login usernames of the users bound to the
// built-in tenant-admin Role in tenant, using the transaction in the context.
// The lookup goes through the role-permissions machinery, so it applies the
// authorization predicates and a disabled tenant-admin is not a recipient.
// The inbox matches recipient_id against the login username, so the binding's
// sanitized reference name must never be used as a recipient. A tenant without
// admins yields an empty list; callers keep recording the event so
// subscriptions can still match it.
func TenantAdminUsernames(ctx context.Context, tenant string) ([]string, error) {
	return database.LoadRoleMemberUsernames(ctx, tenant, TenantAdminRoleID)
}

// ResolveUsername resolves the creator stored on an object to the login
// username the inbox matches, using the transaction in the context.
// Attribution records the user's id when a live User row backs the caller and
// the subject name otherwise (a login without a provisioned User row, a
// service account, or a system user), so an identifier no live User row
// carries already is the username.
func ResolveUsername(ctx context.Context, creator string) (string, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return "", err
	}
	return ResolveUsernameWithTx(ctx, tx, creator)
}

// ResolveUsernameWithTx is ResolveUsername against an explicit transaction, so
// callers that own a pg transaction but do not keep it in the context (the
// notification outbox drain) resolve the same way.
func ResolveUsernameWithTx(ctx context.Context, tx usernameQuerier, creator string) (string, error) {
	var username string
	err := tx.QueryRow(ctx, `
		select coalesce(data -> 'spec' ->> 'username', '')
		from users
		where id = $1
		  and deletion_timestamp = 'epoch'`, creator).Scan(&username)
	if errors.Is(err, pgx.ErrNoRows) {
		return creator, nil
	}
	if err != nil {
		return "", err
	}
	// A User row may exist without a username. The stored creator is the
	// best recipient we have, so pass it through unchanged.
	if username == "" {
		return creator, nil
	}
	return username, nil
}

// usernameQuerier is the part of a transaction ResolveUsernameWithTx needs;
// both the managed transactions in the context and plain pgx.Tx satisfy it.
type usernameQuerier interface {
	QueryRow(ctx context.Context, query string, args ...any) pgx.Row
}
