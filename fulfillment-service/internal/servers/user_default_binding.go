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

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func prepareUserCreate(ctx context.Context, _ *privatev1.User, candidate *privatev1.User) error {
	if isDryRun(ctx) {
		return nil
	}
	exists, live, err := dao.LockAndCheckUser(ctx, candidate.GetMetadata().GetTenant(), candidate.GetSpec().GetUsername())
	if err != nil {
		return err
	}
	if live {
		return &auth.UsernameAlreadyExistsError{}
	}
	if exists {
		return status.Error(codes.Unavailable, "user deletion is still in progress")
	}
	return nil
}

func prepareUserUpdate(ctx context.Context, current, candidate *privatev1.User, request *privatev1.UsersUpdateRequest) error {
	username := current.GetSpec().GetUsername()
	keycloakID := current.GetStatus().GetKeycloakUserId()
	if request.GetUpdateMask() == nil {
		if username != "" && candidate.GetSpec().GetUsername() == "" {
			if !candidate.HasSpec() {
				candidate.SetSpec(&privatev1.UserSpec{})
			}
			candidate.GetSpec().SetUsername(username)
		}
		if keycloakID != "" && !candidate.HasStatus() {
			candidate.SetStatus(privatev1.UserStatus_builder{KeycloakUserId: keycloakID}.Build())
		}
	}
	if candidate.GetSpec().GetUsername() != username || candidate.GetMetadata().GetTenant() != current.GetMetadata().GetTenant() {
		return status.Error(codes.InvalidArgument, "user identity and tenant cannot change")
	}
	if keycloakID != "" && candidate.GetStatus().GetKeycloakUserId() != keycloakID && !auth.IsControllerServiceAccount(ctx) {
		return status.Error(codes.InvalidArgument, "linked user identity cannot change")
	}
	return nil
}

// DefaultBindingPrefix identifies the canonical RoleBinding created with each User to grant it
// the tenant default Role.
const DefaultBindingPrefix = "onboarding-"

func assignUserDefaultRole(ctx context.Context, bindings *dao.GenericDAO[*privatev1.RoleBinding], user *privatev1.User) error {
	tenant := user.GetMetadata().GetTenant()
	if !auth.DefaultAllowedTenants.Contains(tenant) {
		return nil
	}
	if user.GetSpec().GetUsername() == tenant+"-osac-break-glass" && auth.IsControllerServiceAccount(ctx) {
		return nil
	}
	role, err := dao.ResolveUserDefaultRole(ctx, tenant)
	if _, ok := errors.AsType[*dao.ErrNotFound](err); ok {
		return status.Error(codes.FailedPrecondition, "tenant default Role is unavailable")
	}
	if err != nil || role == nil {
		return err
	}

	_, err = bindings.Create().SetObject(privatev1.RoleBinding_builder{
		Metadata: privatev1.Metadata_builder{
			Name: DefaultBindingPrefix + user.GetId(), Tenant: tenant,
			Creator: auth.SystemTenant, Project: user.GetMetadata().GetProject(),
		}.Build(),
		Spec: privatev1.RoleBindingSpec_builder{
			Role: role,
			Users: []*privatev1.UserReference{privatev1.UserReference_builder{
				Id: user.GetId(), Name: user.GetMetadata().GetName(), Tenant: tenant,
			}.Build()},
		}.Build(),
	}.Build()).Do(ctx)
	return err
}

func deleteUserDefaultBinding(ctx context.Context, bindings *dao.GenericDAO[*privatev1.RoleBinding], user *privatev1.User) error {
	metadata := user.GetMetadata()
	if !auth.DefaultAllowedTenants.Contains(metadata.GetTenant()) {
		return nil
	}
	filter := fmt.Sprintf(
		"this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.name == %q && this.metadata.creator == %q",
		metadata.GetTenant(), metadata.GetProject(), DefaultBindingPrefix+user.GetId(), auth.SystemTenant,
	)
	matches, err := bindings.List().SetFilter(filter).SetLimit(1).Do(ctx)
	if err != nil {
		return err
	}
	if len(matches.GetItems()) == 0 {
		return nil
	}
	id := matches.GetItems()[0].GetId()
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	err = tx.Savepoint(ctx, func(ctx context.Context) error {
		_, err := bindings.Delete().SetId(id).Do(ctx)
		return err
	})
	if _, missing := errors.AsType[*dao.ErrNotFound](err); err != nil && !missing {
		return ConvertDAOErrorToGRPC(err, "delete", id)
	}
	return nil
}
