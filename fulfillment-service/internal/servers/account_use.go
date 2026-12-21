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

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	v1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func (s *PrivateRoleBindingsServer) validateAccountUse(ctx context.Context, current, candidate *v1.RoleBinding) error {
	if err := validateUseForm(current, candidate); err != nil {
		return err
	}
	use := candidate.GetSpec().GetAccountUse()
	tenant := candidate.GetMetadata().GetTenant()
	ref := use.GetServiceAccount()
	actor, ok := auth.SubjectFromContextOK(ctx)
	if !ok || actor.BindingAdmin == nil || actor.BindingAdmin.Issuer == "" {
		return status.Error(codes.PermissionDenied, "account use requires binding administration")
	}
	grants := actor.BindingAdmin.Platform
	if grants == nil {
		grants = actor.BindingAdmin.Tenants[tenant]
	}
	if grants == nil {
		return status.Error(codes.PermissionDenied, "outside grant administration scope")
	}
	if actor.BindingAdmin.Issuer != use.GetIssuer() {
		return status.Error(codes.InvalidArgument, "untrusted provider issuer")
	}
	account, err := serviceaccounts.ResolveAuthorization(ctx, serviceaccounts.ClientID(tenant, ref.GetId()), tenant)
	if err != nil {
		return s.verificationError(ctx, err, "could not verify account state")
	}
	if account == nil || account.ID != ref.GetId() || account.Tenant != tenant {
		return status.Error(codes.InvalidArgument, "active provisioned account required in binding tenant")
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	if err := s.requireSupportAccount(ctx, tx, tenant, ref.GetId()); err != nil {
		return err
	}
	ids := make([]string, 0, len(use.GetProjects()))
	for _, project := range use.GetProjects() {
		ids = append(ids, project.GetId())
	}
	var count int
	err = tx.QueryRow(ctx, `select count(*) from projects where tenant=$1 and id=any($2) and deletion_timestamp='epoch'
		and name <> '' and not (name <@ 'system'::ltree)`, tenant, ids).Scan(&count)
	if err != nil {
		return s.verificationError(ctx, err, "could not verify project scope")
	}
	if count == 0 || count != len(ids) {
		return status.Error(codes.InvalidArgument, "scope requires distinct live project IDs in the binding tenant")
	}
	scope, err := dao.AccountUseScope(ctx)
	if err != nil {
		return s.verificationError(ctx, err, "could not verify grant administration scope")
	}
	for _, id := range ids {
		if !scope.Covers(tenant, id) {
			return status.Error(codes.PermissionDenied, "outside grant administration scope")
		}
	}
	keys := make([]authz.RoleKey, 0, len(account.Roles))
	for _, role := range account.Roles {
		keys = append(keys, role.Key)
	}
	permissions, err := database.LoadRolePermissions(ctx, keys)
	if err != nil {
		return s.verificationError(ctx, err, "could not verify account permissions")
	}
	for _, rules := range permissions {
		if err := validateRoleRules(s.permissionCatalog, grants, rules); err != nil {
			return err
		}
	}
	return nil
}

func validateUseForm(current, candidate *v1.RoleBinding) error {
	spec := candidate.GetSpec()
	use := spec.GetAccountUse()
	tenant := candidate.GetMetadata().GetTenant()
	if current != nil {
		prev := current.GetSpec().GetAccountUse()
		if prev == nil || use == nil ||
			prev.GetIssuer() != use.GetIssuer() || prev.GetSubject() != use.GetSubject() || prev.GetServiceAccount().GetId() != use.GetServiceAccount().GetId() {
			return status.Error(codes.InvalidArgument, "replace rather than retarget an account use grant")
		}
	}
	if spec.HasRole() || len(spec.GetServiceAccounts())+len(spec.GetUsers()) != 0 ||
		tenant == auth.SystemTenant || tenant == auth.SharedTenant || candidate.GetMetadata().GetProject() != "" {
		return status.Error(codes.InvalidArgument, "invalid account use binding form or ownership")
	}
	ref := use.GetServiceAccount()
	if ref.GetId() == "" || ref.GetName() != "" || ref.GetProject() != "" || ref.GetTenant() != "" {
		return status.Error(codes.InvalidArgument, "support account reference requires only an ID")
	}
	return nil
}

func (s *PrivateRoleBindingsServer) verificationError(ctx context.Context, err error, message string) error {
	s.logger.ErrorContext(ctx, message, "error", err)
	return status.Error(codes.Unavailable, message)
}

func (s *PrivateRoleBindingsServer) requireSupportAccount(ctx context.Context, tx database.Tx, tenant, id string) error {
	var designated bool
	err := tx.QueryRow(ctx, "select exists(select from tenant_support_accounts where tenant=$1 and account_id=$2)", tenant, id).Scan(&designated)
	if err != nil {
		return s.verificationError(ctx, err, "could not verify support account")
	}
	if !designated {
		return status.Error(codes.InvalidArgument, "account is not the tenant support account")
	}
	return nil
}
