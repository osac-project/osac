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

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/sshkey"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	sshKeyTenantScopedMessage      = "SSH key reference must be tenant-scoped."
	sshKeyReferenceNotFoundMessage = "SSH key Secret was not found or is not visible in the selected project."
)

// sshKeyAdmissionMode selects whether a consumer accepts a bundle of SSH
// public keys in the referenced Secret or requires exactly one key.
type sshKeyAdmissionMode int

const (
	// sshKeyAdmissionSingle keeps the historical strict single-key contract.
	sshKeyAdmissionSingle sshKeyAdmissionMode = iota
	// sshKeyAdmissionBundle additionally accepts a validated bundle of keys.
	sshKeyAdmissionBundle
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

// canonicalSSHKeySecretReference builds a reference from a resolved Secret's ID, name, and project.
func canonicalSSHKeySecretReference(secret *privatev1.Secret) *privatev1.SecretReference {
	return privatev1.SecretReference_builder{
		Id:      secret.GetId(),
		Name:    secret.GetMetadata().GetName(),
		Project: secret.GetMetadata().GetProject(),
	}.Build()
}

// resolveAndCanonicalizeSSHKeyReference resolves the tenant-scoped SSH-key
// Secret referenced by an instance's spec.ssh_key field and returns its
// canonical reference for storage. A nil reference is a no-op. The admission
// mode selects whether the consumer accepts a bundle of public keys or
// requires a single key. NotFound errors are normalized to the shared
// not-found message so callers cannot distinguish an invisible Secret from a
// missing one.
func resolveAndCanonicalizeSSHKeyReference(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	metadata *privatev1.Metadata,
	reference *privatev1.SecretReference,
	mode sshKeyAdmissionMode,
) (*privatev1.SecretReference, error) {
	if reference == nil {
		return nil, nil
	}
	if metadata == nil {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument,
			"cannot resolve ssh_key reference without instance metadata")
	}
	resolved, err := resolveTenantScopedSSHKey(
		ctx,
		logger,
		secretsDao,
		secretStore,
		metadata.GetTenant(),
		reference,
		"spec.ssh_key",
		mode,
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

// resolveTenantScopedSSHKey resolves and validates an SSH key Secret for a
// resource in the requested admission mode. Callers can use the canonical
// reference for storage and the public key for provisioning.
func resolveTenantScopedSSHKey(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	tenant string,
	reference *privatev1.SecretReference,
	field string,
	mode sshKeyAdmissionMode,
) (*resolvedTenantSSHKey, error) {
	if reference == nil {
		return nil, nil
	}
	if err := validateTenantScopedSSHKeyReference(reference, tenant); err != nil {
		return nil, err
	}

	secret, err := resolveResourceInScope(
		ctx,
		secretsDao,
		referenceScope{tenant: tenant, project: reference.GetProject()},
		reference.GetId(),
		reference.GetName(),
		"secret",
		"",
		grpccodes.NotFound,
	)
	if err != nil {
		return nil, err
	}
	if err := validateResolvedSecretLifecycleAndType(
		secret,
		refKey(reference),
		field,
		privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
	); err != nil {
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
		if mode == sshKeyAdmissionSingle {
			// A valid bundle admitted by registration is still a contract
			// violation for consumers that materialize exactly one key;
			// separate that case from plain malformed material.
			if bundleErr := sshkey.ValidateSSHKeySecretDataBundle(secret.GetType(), data); bundleErr == nil {
				return nil, grpcstatus.Errorf(
					grpccodes.InvalidArgument,
					"secret '%s' referenced by %s requires a single OpenSSH public key",
					refKey(reference),
					field,
				)
			}
			return nil, grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"secret '%s' referenced by %s contains an invalid SSH public key: %s",
				refKey(reference),
				field,
				err,
			)
		}
		// Bundle mode: the strict check fails for multi-entry values by
		// design, so re-validate tolerantly; malformed material still
		// surfaces through the line-numbered bundle errors.
		if bundleErr := sshkey.ValidateSSHKeySecretDataBundle(secret.GetType(), data); bundleErr != nil {
			return nil, grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"secret '%s' referenced by %s contains an invalid SSH public key: %s",
				refKey(reference),
				field,
				bundleErr,
			)
		}
	}

	return &resolvedTenantSSHKey{
		reference: canonicalSSHKeySecretReference(secret),
		publicKey: append([]byte(nil), publicKey...),
	}, nil
}
