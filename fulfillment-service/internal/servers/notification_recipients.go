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

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// tenantAdminRecipients returns the usernames bound to the built-in tenant-admin
// role in the tenant, read from the live role_bindings data. A tenant without
// admins yields an empty list; callers keep recording the event so subscriptions
// can still match it.
func tenantAdminRecipients(ctx context.Context, tenant string) ([]string, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		select distinct user_ref ->> 'name'
		from role_bindings b
		cross join lateral jsonb_array_elements(b.data -> 'spec' -> 'users') as user_ref
		where b.tenant = $1
		  and b.deletion_timestamp = 'epoch'
		  and b.data -> 'spec' -> 'role' ->> 'id' = $2
		  and coalesce(user_ref ->> 'name', '') <> ''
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
