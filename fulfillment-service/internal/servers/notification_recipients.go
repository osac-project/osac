/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// tenantAdminRecipients returns the login usernames of the users bound to the
// built-in tenant-admin role in the tenant, read from the live role_bindings
// data and resolved through the users table. The inbox matches recipient_id
// against the login username, so the binding's sanitized reference name must
// never be used as a recipient. A tenant without admins yields an empty list;
// callers keep recording the event so subscriptions can still match it.
func tenantAdminRecipients(ctx context.Context, tenant string) ([]string, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		select distinct u.data -> 'spec' ->> 'username'
		from role_bindings b
		cross join lateral jsonb_array_elements(b.data -> 'spec' -> 'users') as user_ref
		join users u
		  on u.id = user_ref ->> 'id'
		 and u.tenant = $1
		 and u.deletion_timestamp = 'epoch'
		where b.tenant = $1
		  and b.deletion_timestamp = 'epoch'
		  and b.data -> 'spec' -> 'role' ->> 'id' = $2
		  and coalesce(u.data -> 'spec' ->> 'username', '') <> ''
		order by 1`, tenant, auth.TenantAdminRoleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	recipients := []string{}
	for rows.Next() {
		var username string
		if err = rows.Scan(&username); err != nil {
			return nil, err
		}
		recipients = append(recipients, username)
	}
	return recipients, rows.Err()
}

// resolveCreatorUsername resolves the creator stored on an object to the login
// username the inbox matches. Attribution records the user's id when a live
// User row backs the caller and the subject name otherwise (a login without a
// provisioned User row, a service account, or a system user), so an identifier
// no live User row carries already is the username.
func resolveCreatorUsername(ctx context.Context, creator string) (string, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return "", err
	}
	var username string
	err = tx.QueryRow(ctx, `
		select data -> 'spec' ->> 'username'
		from users
		where id = $1
		  and deletion_timestamp = 'epoch'`, creator).Scan(&username)
	if errors.Is(err, pgx.ErrNoRows) {
		return creator, nil
	}
	if err != nil {
		return "", err
	}
	return username, nil
}
