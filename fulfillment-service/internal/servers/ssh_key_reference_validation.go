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
	"log/slog"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/sshkey"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	sshKeyTenantScopedMessage           = "SSH key reference must be tenant-scoped."
	sshKeyReferenceNotFoundMessage      = "SSH key Secret was not found or is not visible in the selected project."
	sshKeyProtectedProjectAccessMessage = "platform administrator access is required to reference SSH keys in the system project."
)

// validateTenantScopedSSHKeyReference restricts SSH key Secrets to the owning tenant.
func validateTenantScopedSSHKeyReference(reference *privatev1.SecretReference, ownerTenant string) error {
	if reference != nil && reference.GetShared() {
		return grpcstatus.Error(grpccodes.InvalidArgument, sshKeyTenantScopedMessage)
	}
	if reference != nil && reference.GetTenant() != "" && reference.GetTenant() != ownerTenant {
		return grpcstatus.Error(grpccodes.NotFound, sshKeyReferenceNotFoundMessage)
	}
	return nil
}

// authorizeProtectedSSHKeyReference requires a platform-wide writer grant when a
// resource references its owner's reserved system project. Controllers may read
// these Secrets during reconciliation, but cannot write references to them.
func authorizeProtectedSSHKeyReference(
	ctx context.Context,
	tenancyLogic auth.TenancyLogic,
	ownerTenant string,
	project string,
) error {
	if !auth.IsInReservedSystemProjectScope(ownerTenant, project) {
		return nil
	}
	subject, hasSubject := auth.SubjectFromContextOK(ctx)
	if !hasSubject || subject == nil || subject.ManagedServiceAccount ||
		auth.IsControllerServiceAccount(ctx) || auth.IsAAPSecretReader(ctx) {
		return grpcstatus.Error(grpccodes.PermissionDenied, sshKeyProtectedProjectAccessMessage)
	}
	assignable, err := tenancyLogic.DetermineAssignableTenants(ctx)
	if err != nil {
		return grpcstatus.Errorf(grpccodes.Internal, "failed to determine SSH key reference authorization: %v", err)
	}
	if !assignable.Universal() {
		return grpcstatus.Error(grpccodes.PermissionDenied, sshKeyProtectedProjectAccessMessage)
	}
	return nil
}

// authorizeProtectedSSHKeyReferenceChange protects removal or replacement of a
// reference to the owner's reserved system project. A new protected reference is
// checked by the normal resolution path before it is persisted.
func authorizeProtectedSSHKeyReferenceChange(
	ctx context.Context,
	tenancyLogic auth.TenancyLogic,
	ownerTenant string,
	current *privatev1.SecretReference,
	candidate *privatev1.SecretReference,
) error {
	if proto.Equal(current, candidate) || current == nil ||
		!auth.IsInReservedSystemProjectScope(ownerTenant, current.GetProject()) {
		return nil
	}
	if isPublicAPIView(ctx) {
		return grpcstatus.Error(grpccodes.PermissionDenied,
			"protected SSH-key references can only be changed through the private API")
	}
	if candidate != nil && auth.IsInReservedSystemProjectScope(ownerTenant, candidate.GetProject()) {
		return nil
	}
	return authorizeProtectedSSHKeyReference(ctx, tenancyLogic, ownerTenant, current.GetProject())
}

// canonicalSSHKeySecretReference builds a reference from a resolved Secret's ID, name, and project.
func canonicalSSHKeySecretReference(secret *privatev1.Secret) *privatev1.SecretReference {
	return privatev1.SecretReference_builder{
		Id:      secret.GetId(),
		Name:    secret.GetMetadata().GetName(),
		Project: secret.GetMetadata().GetProject(),
	}.Build()
}

// catalogItemSSHKeyReference returns a locked or default key that the selected
// Catalog Item supplies when the caller omits spec.ssh_key. Caller-provided
// values still go through the normal protected-reference authorization path.
func catalogItemSSHKeyReference(
	policy *privatev1.FullSecretReferenceFieldPolicy,
	callerSupplied bool,
) *privatev1.SecretReference {
	if policy == nil || callerSupplied {
		return nil
	}
	if policy.HasLocked() {
		if reference := policy.GetLocked(); reference != nil {
			return cloneMessage(reference)
		}
	}
	if policy.HasEditable() && policy.GetEditable() != nil {
		if reference := policy.GetEditable().GetDefaultValue(); reference != nil {
			return cloneMessage(reference)
		}
	}
	return nil
}

// resolveAndCanonicalizeSSHKeyReference resolves the tenant-scoped SSH-key
// Secret referenced by an instance's spec.ssh_key field and returns its
// canonical reference for storage. A nil reference is a no-op. NotFound
// errors are normalized to the shared not-found message so callers cannot
// distinguish an invisible Secret from a missing one.
func resolveAndCanonicalizeSSHKeyReference(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	tenancyLogic auth.TenancyLogic,
	metadata *privatev1.Metadata,
	reference *privatev1.SecretReference,
) (*privatev1.SecretReference, error) {
	return resolveAndCanonicalizeSSHKeyReferenceWithAuthorization(
		ctx, logger, secretsDao, secretStore, metadata, reference,
		func() error {
			return authorizeProtectedSSHKeyReference(ctx, tenancyLogic, metadata.GetTenant(), reference.GetProject())
		},
	)
}

// resolveAndCanonicalizeTrustedPolicySSHKeyReference accepts the exact key
// supplied by an already-validated Catalog Item or Template policy without
// treating the consuming tenant as its writer. The caller passes a policy
// reference only when the request omitted spec.ssh_key; any other reference
// uses the normal platform-writer check.
func resolveAndCanonicalizeTrustedPolicySSHKeyReference(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	tenancyLogic auth.TenancyLogic,
	metadata *privatev1.Metadata,
	reference *privatev1.SecretReference,
	trustedPolicyReference *privatev1.SecretReference,
) (*privatev1.SecretReference, error) {
	if trustedPolicyReference == nil || reference == nil || metadata == nil ||
		!proto.Equal(reference, trustedPolicyReference) ||
		!auth.IsInReservedSystemProjectScope(metadata.GetTenant(), reference.GetProject()) {
		return resolveAndCanonicalizeSSHKeyReference(
			ctx, logger, secretsDao, secretStore, tenancyLogic, metadata, reference,
		)
	}
	return resolveAndCanonicalizeSSHKeyReferenceWithAuthorization(
		ctx, logger, secretsDao, secretStore, metadata, reference,
		func() error { return nil },
	)
}

func resolveAndCanonicalizeSSHKeyReferenceWithAuthorization(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	metadata *privatev1.Metadata,
	reference *privatev1.SecretReference,
	authorizeProtected func() error,
) (*privatev1.SecretReference, error) {
	if reference == nil {
		return nil, nil
	}
	if metadata == nil {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument,
			"cannot resolve ssh_key reference without instance metadata")
	}
	resolved, err := resolveTenantScopedSSHKeyWithAuthorization(
		ctx,
		logger,
		secretsDao,
		secretStore,
		metadata.GetTenant(),
		reference,
		"spec.ssh_key",
		authorizeProtected,
	)
	if err != nil {
		if grpcstatus.Code(err) == grpccodes.NotFound {
			return nil, grpcstatus.Error(grpccodes.NotFound, sshKeyReferenceNotFoundMessage)
		}
		return nil, err
	}
	return resolved.reference, nil
}

type resolvedTenantSSHKey struct {
	reference *privatev1.SecretReference
	publicKey []byte
}

// resolveTenantScopedSSHKey resolves and validates an SSH key Secret for a resource.
// Callers can use the canonical reference for storage and the public key for provisioning.
func resolveTenantScopedSSHKey(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	tenancyLogic auth.TenancyLogic,
	tenant string,
	reference *privatev1.SecretReference,
	field string,
) (*resolvedTenantSSHKey, error) {
	if reference == nil {
		return nil, nil
	}
	return resolveTenantScopedSSHKeyWithAuthorization(
		ctx, logger, secretsDao, secretStore, tenant, reference, field,
		func() error {
			return authorizeProtectedSSHKeyReference(ctx, tenancyLogic, tenant, reference.GetProject())
		},
	)
}

func resolveTenantScopedSSHKeyInheritedFromCluster(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	tenant string,
	reference *privatev1.SecretReference,
	field string,
	cluster *privatev1.Cluster,
) (*resolvedTenantSSHKey, error) {
	if !auth.IsControllerServiceAccount(ctx) || cluster == nil ||
		cluster.GetMetadata().GetTenant() != tenant ||
		!proto.Equal(reference, cluster.GetSpec().GetSshKey()) {
		return nil, grpcstatus.Error(grpccodes.PermissionDenied,
			"controller SSH key must match the stored Cluster reference in the same tenant")
	}
	if reference == nil {
		return nil, nil
	}
	return resolveTenantScopedSSHKeyWithAuthorization(
		ctx, logger, secretsDao, secretStore, tenant, reference, field, func() error { return nil },
	)
}

func resolveSSHKeySecretMetadata(
	ctx context.Context,
	tenant string,
	reference *privatev1.SecretReference,
	field string,
	authorizeProtected func() error,
	lookup func(context.Context) (*privatev1.Secret, error),
) (*privatev1.Secret, error) {
	if err := validateTenantScopedSSHKeyReference(reference, tenant); err != nil {
		return nil, err
	}
	if err := authorizeProtected(); err != nil {
		return nil, err
	}
	lookupCtx := ctx
	if auth.IsInReservedSystemProjectScope(tenant, reference.GetProject()) {
		lookupCtx = auth.ContextForAuthorizedSystemProjectReference(ctx, tenant, reference.GetProject())
	}
	secret, err := lookup(lookupCtx)
	if err != nil {
		if grpcstatus.Code(err) == grpccodes.NotFound {
			return nil, grpcstatus.Error(grpccodes.NotFound, sshKeyReferenceNotFoundMessage)
		}
		return nil, err
	}
	if err := validateResolvedSecretLifecycleAndType(
		secret, refKey(reference), field, privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
	); err != nil {
		return nil, err
	}
	return secret, nil
}

func resolveTenantScopedSSHKeyWithAuthorization(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	tenant string,
	reference *privatev1.SecretReference,
	field string,
	authorizeProtected func() error,
) (*resolvedTenantSSHKey, error) {
	secret, err := resolveSSHKeySecretMetadata(
		ctx, tenant, reference, field, authorizeProtected, func(lookupCtx context.Context) (*privatev1.Secret, error) {
			return resolveResourceInScope(
				lookupCtx, secretsDao, referenceScope{tenant: tenant, project: reference.GetProject()},
				reference.GetId(), reference.GetName(), "secret", "", grpccodes.NotFound,
			)
		},
	)
	if err != nil {
		return nil, err
	}

	data := secret.GetData()
	if len(data) == 0 && secret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_VAULT {
		if secretStore == nil {
			if logger != nil {
				logger.ErrorContext(ctx, "Failed to load SSH key Secret: secret store isn't configured")
			}
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to resolve ssh key reference")
		}
		metadata := secret.GetMetadata()
		data, err = secretStore.Fetch(ctx, metadata.GetTenant(), metadata.GetProject(), metadata.GetName())
		if err != nil {
			if logger != nil {
				logger.ErrorContext(ctx, "Failed to load SSH key Secret from store", "error", err)
			}
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to resolve ssh key reference")
		}
	}

	publicKey := data["public_key"]
	if len(publicKey) == 0 {
		return nil, grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"secret '%s' referenced by %s must contain a non-empty 'public_key' entry",
			refKey(reference),
			field,
		)
	}
	if err := sshkey.ValidateSSHKeySecretData(secret.GetType(), data); err != nil {
		return nil, grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"secret '%s' referenced by %s contains an invalid SSH public key: %s",
			refKey(reference),
			field,
			err,
		)
	}

	return &resolvedTenantSSHKey{
		reference: canonicalSSHKeySecretReference(secret),
		publicKey: append([]byte(nil), publicKey...),
	}, nil
}
