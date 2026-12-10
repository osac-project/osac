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

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// eventActorFromContext supplies the transaction-local actor for a generic DAO mutation.
func eventActorFromContext(ctx context.Context) (any, error) {
	// Leave guest requests and in-process calls without an identity unattributed.
	subject, _ := auth.SubjectPresent(ctx)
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

	// Kubernetes service accounts use the subject name; JWT service-account names come from authorization.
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

	// Use the principal's home tenant, independent of the object and visible tenants.
	if accountName != "" {
		return privatev1.EventActor_builder{
			ServiceAccount: privatev1.ServiceAccountReference_builder{
				Name:   accountName,
				Tenant: subject.Tenant,
			}.Build(),
		}.Build(), nil
	}
	return privatev1.EventActor_builder{
		User: privatev1.UserReference_builder{
			Name:   subject.User,
			Tenant: subject.Tenant,
		}.Build(),
	}.Build(), nil
}
