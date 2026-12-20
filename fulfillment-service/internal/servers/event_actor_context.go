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

	"github.com/jackc/pgx/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// eventUser is the stored identity of the user that requested a change.
type eventUser struct {
	id   string
	name string
}

// eventActorFromContext supplies the transaction-local actor for a generic DAO mutation.
func eventActorFromContext(ctx context.Context) (any, error) {
	// Leave guest requests and in-process calls without an identity unattributed.
	subject, _ := auth.SubjectFromContextOK(ctx)
	method := auth.AuthenticationMethodFromContext(ctx)
	if subject == auth.Guest {
		return nil, nil
	}
	if subject == nil || subject.User == "" {
		if method != "" || auth.TokenFromContext(ctx) != nil ||
			(subject != nil && (subject.ManagedServiceAccount || subject.ServiceAccountName != "")) {
			return nil, errors.New("authenticated request has no actor subject")
		}
		return nil, nil
	}

	// Kubernetes service accounts use the subject name; JWT service-account names come from authentication.
	var accountName string
	switch method {
	case "serviceaccount":
		accountName = subject.User
	case "jwt":
		accountName = subject.ServiceAccountName
		if subject.ManagedServiceAccount && accountName == "" {
			return nil, errors.New("authenticated managed service account has no actor name")
		}
	default:
		return nil, errors.New("cannot classify authenticated event actor")
	}

	// Platform scope can replace the authorization tenant even when the original home is unknown.
	tenant := subject.Tenant
	if subject.PlatformScoped {
		tenant = subject.HomeTenant
	}

	// Managed service accounts carry the resource ID, so the actor stays bound to the account even
	// when a Kubernetes account or a recreated account shares its name and tenant:
	if accountName != "" {
		return privatev1.EventActor_builder{
			ServiceAccount: privatev1.ServiceAccountReference_builder{
				Id:     subject.ServiceAccountID,
				Name:   accountName,
				Tenant: tenant,
			}.Build(),
		}.Build(), nil
	}

	// A login is not a resource reference. Leave the change unattributed if no unique User
	// exists in the caller's home tenant.
	user, err := resolveEventUser(ctx, subject.User, tenant)
	if err != nil || user == nil {
		return nil, err
	}
	return privatev1.EventActor_builder{
		User: privatev1.UserReference_builder{
			Id:     user.id,
			Name:   user.name,
			Tenant: tenant,
		}.Build(),
	}.Build(), nil
}

// resolveEventUser finds a unique live User by login name within the subject's home tenant.
func resolveEventUser(ctx context.Context, username, homeTenant string) (result *eventUser, err error) {
	if homeTenant == "" {
		return
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return
	}

	// Read at most two matches so duplicate logins can't produce arbitrary attribution.
	rows, err := tx.Query(ctx, `
		select id, name
		from users
		where deletion_timestamp = 'epoch'
		  and tenant = $1
		  and data -> 'spec' ->> 'username' = $2
		limit 2
	`, homeTenant, username)
	if err != nil {
		return
	}
	user, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (user eventUser, err error) {
		err = row.Scan(&user.id, &user.name)
		return
	})
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) {
		err = nil
		return
	}
	if err == nil {
		result = &user
	}
	return
}
