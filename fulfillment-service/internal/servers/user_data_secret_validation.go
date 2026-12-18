/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"log/slog"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const userDataSecretDataKey = "userdata"

// validateUserDataSecret requires the referenced Secret to be of type
// SECRET_TYPE_USER_DATA. It is the policy for callers that have no disk image
// to pair a guest OS family with.
func validateUserDataSecret(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	ref *privatev1.SecretLocalReference,
) (*privatev1.SecretLocalReference, error) {
	return validateUserDataSecretOfType(ctx, logger, secretsDao, secretStore, ref,
		privatev1.SecretType_SECRET_TYPE_USER_DATA, referenceScope{}, false)
}

// userDataSecretTypeForImage returns the required user-data Secret type for an
// instance's disk image: SECRET_TYPE_WINDOWS_USER_DATA for Windows images and
// SECRET_TYPE_USER_DATA otherwise.
func userDataSecretTypeForImage(diskImage *privatev1.DiskImage) privatev1.SecretType {
	if diskImage != nil &&
		diskImage.GetSpec().GetGuestOsFamily() == privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS {
		return privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA
	}
	return privatev1.SecretType_SECRET_TYPE_USER_DATA
}

// validateUserDataSecretOfType resolves a user_data_source.secret reference and
// requires its type to match the type expected by the caller. An inherited editable
// default with the opposite Linux/Windows user-data type returns no reference and no
// error. The Secret must exist, be in scope, and not be shared. Retained references
// must carry a non-empty "userdata" entry within the size limit.
func validateUserDataSecretOfType(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	secretStore vault.SecretStore,
	ref *privatev1.SecretLocalReference,
	expected privatev1.SecretType,
	scope referenceScope,
	inheritedEditableDefault bool,
) (*privatev1.SecretLocalReference, error) {
	if ref == nil {
		return nil, nil
	}
	if ref.GetId() == "" && ref.GetName() == "" {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "user_data_source.secret must specify id or name")
	}

	resolved, err := references.NewScopedDAOLookupFunc(secretsDao)(
		ctx, scope.tenant, scope.project, ref.GetId(), ref.GetName(),
	)
	if err != nil {
		var deniedErr *dao.ErrDenied
		if errors.As(err, &deniedErr) {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s", deniedErr.Reason)
		}
		var notFound interface{ IsNotFound() bool }
		if errors.As(err, &notFound) && notFound.IsNotFound() {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
				"there is no secret with identifier or name '%s'", refKey(ref))
		}
		logger.ErrorContext(ctx, "Failed to resolve user_data_source.secret reference", "error", err)
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to resolve user_data_source.secret reference")
	}
	if resolved.Tenant == auth.SharedTenant {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"shared secrets cannot be used as user_data_source.secret references")
	}

	secretResponse, err := secretsDao.Get().SetId(resolved.ID).Do(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "Failed to load user_data_source.secret reference", "error", err)
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to resolve user_data_source.secret reference")
	}
	secret := secretResponse.GetObject()
	actual := secret.GetType()
	if inheritedEditableDefault &&
		((actual == privatev1.SecretType_SECRET_TYPE_USER_DATA && expected == privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA) ||
			(actual == privatev1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA && expected == privatev1.SecretType_SECRET_TYPE_USER_DATA)) {
		return nil, nil
	}
	if err := validateSecretType(secret, refKey(ref), "user_data_source.secret", expected); err != nil {
		return nil, err
	}
	data := secret.GetData()
	// Vault-backed Secrets may keep their value outside the database and must be fetched before validation.
	if len(data) == 0 && secret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_VAULT {
		if secretStore == nil {
			logger.ErrorContext(ctx, "Failed to load user_data_source.secret value: secret store isn't configured")
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to resolve user_data_source.secret reference")
		}
		metadata := secret.GetMetadata()
		data, err = secretStore.Fetch(ctx, metadata.GetTenant(), metadata.GetProject(), metadata.GetName())
		if err != nil {
			logger.ErrorContext(ctx, "Failed to load user_data_source.secret value from store", "error", err)
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to resolve user_data_source.secret reference")
		}
	}
	value, ok := data[userDataSecretDataKey]
	if !ok || len(value) == 0 {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"secret '%s' referenced by user_data_source.secret must contain a non-empty '%s' entry",
			refKey(ref), userDataSecretDataKey)
	}
	if err := validateBareMetalUserData(value); err != nil {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"secret '%s' referenced by user_data_source.secret has a '%s' entry whose %s",
			refKey(ref), userDataSecretDataKey, err)
	}

	result := &privatev1.SecretLocalReference{}
	result.SetId(resolved.ID)
	result.SetName(resolved.Name)
	return result, nil
}
