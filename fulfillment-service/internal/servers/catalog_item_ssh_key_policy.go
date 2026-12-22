/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// validateCatalogItemSSHKeyPolicy checks a locked SSH key or editable default in the Catalog
// Item's tenant and reference project, then stores its canonical reference.
func validateCatalogItemSSHKeyPolicy(
	ctx context.Context,
	scope referenceScope,
	policy *privatev1.FullSecretReferenceFieldPolicy,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
) error {
	return validateCatalogItemSSHKeyPolicyInternal(ctx, nil, scope, policy, nil, secretsDao)
}

func validateCatalogItemSSHKeyPolicyWithAuthorization(
	ctx context.Context,
	tenancyLogic auth.TenancyLogic,
	scope referenceScope,
	policy *privatev1.FullSecretReferenceFieldPolicy,
	currentPolicy *privatev1.FullSecretReferenceFieldPolicy,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
) error {
	return validateCatalogItemSSHKeyPolicyInternal(ctx, tenancyLogic, scope, policy, currentPolicy, secretsDao)
}

func validateCatalogItemSSHKeyPolicyInternal(
	ctx context.Context,
	tenancyLogic auth.TenancyLogic,
	scope referenceScope,
	policy *privatev1.FullSecretReferenceFieldPolicy,
	currentPolicy *privatev1.FullSecretReferenceFieldPolicy,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
) error {
	if policy == nil {
		return nil
	}
	state, err := decodeFullSecretReferencePolicy(policy)
	if err != nil {
		return catalogItemPolicyError("fields.ssh_key", err.Error())
	}
	if err := validateSharedCatalogItemLocalReferencePolicy(scope, "fields.ssh_key", state.hasLocked, state.hasDefault); err != nil {
		return err
	}
	resolve := func(ref *privatev1.SecretReference) (*privatev1.SecretReference, error) {
		if ref == nil {
			return nil, nil
		}
		protectedReference := auth.IsInReservedSystemProjectScope(scope.tenant, ref.GetProject())
		unchangedProtectedReference := protectedReference &&
			proto.Equal(configuredCatalogItemSSHKey(currentPolicy), ref)
		if isPublicAPIView(ctx) && protectedReference && !unchangedProtectedReference {
			return nil, grpcstatus.Error(grpccodes.NotFound, sshKeyReferenceNotFoundMessage)
		}
		var authorize func() error
		if tenancyLogic != nil {
			authorize = func() error {
				if unchangedProtectedReference {
					return nil
				}
				return authorizeProtectedSSHKeyReference(ctx, tenancyLogic, scope.tenant, ref.GetProject())
			}
		}
		resolved, resolveErr := resolveSSHKeySecretMetadata(
			ctx, scope.tenant, ref, "fields.ssh_key",
			authorize,
			func(lookupCtx context.Context) (*privatev1.Secret, error) {
				return resolveLockedResourceInScope(
					lookupCtx,
					secretsDao,
					referenceScope{tenant: scope.tenant, project: ref.GetProject()},
					ref.GetId(),
					ref.GetName(),
					"secret",
					" in fields.ssh_key",
					grpccodes.NotFound,
				)
			},
		)
		if resolveErr != nil {
			return nil, resolveErr
		}
		return canonicalSSHKeySecretReference(resolved), nil
	}
	if state.hasLocked {
		canonical, resolveErr := resolve(state.lockedValue)
		if resolveErr != nil {
			return resolveErr
		}
		policy.SetLocked(canonical)
	}
	if state.hasDefault {
		canonical, resolveErr := resolve(state.defaultValue)
		if resolveErr != nil {
			return resolveErr
		}
		policy.GetEditable().SetDefaultValue(canonical)
	}
	return nil
}

func configuredCatalogItemSSHKey(policy *privatev1.FullSecretReferenceFieldPolicy) *privatev1.SecretReference {
	if locked := policy.GetLocked(); locked != nil {
		return locked
	}
	return policy.GetEditable().GetDefaultValue()
}

// authorizeProtectedCatalogItemSSHKeyPolicyChange prevents tenant-scoped
// callers from removing or replacing a previously configured protected key.
// New protected references are authorized by validateCatalogItemSSHKeyPolicyWithAuthorization.
func authorizeProtectedCatalogItemSSHKeyPolicyChange(
	ctx context.Context,
	tenancyLogic auth.TenancyLogic,
	ownerTenant string,
	current *privatev1.FullSecretReferenceFieldPolicy,
	candidate *privatev1.FullSecretReferenceFieldPolicy,
) error {
	currentReference := configuredCatalogItemSSHKey(current)
	if currentReference == nil || !auth.IsInReservedSystemProjectScope(ownerTenant, currentReference.GetProject()) ||
		proto.Equal(currentReference, configuredCatalogItemSSHKey(candidate)) {
		return nil
	}
	if isPublicAPIView(ctx) {
		return grpcstatus.Error(grpccodes.PermissionDenied,
			"protected SSH-key references can only be changed through the private API")
	}
	return authorizeProtectedSSHKeyReference(ctx, tenancyLogic, ownerTenant, currentReference.GetProject())
}
