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
	"log/slog"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const diskImagePullSecretField = "spec.pull_secret"

const diskImagePullSecretSetField = "status.pull_secret_set"

// CEL path roots used by List filters.
const (
	diskImagePullSecretFilterPrefix    = "this.spec.pull_secret"
	diskImagePullSecretSetFilterPrefix = "this.status.pull_secret_set"
)

// isEmptySecretReference reports whether a SecretReference is unset or fully
// empty (no id, name, project, tenant, or shared). Only a fully empty
// reference clears an optional pull_secret; scope-only selectors without
// id/name are invalid and must not clear.
func isEmptySecretReference(ref *privatev1.SecretReference) bool {
	if ref == nil {
		return true
	}
	return ref.GetId() == "" &&
		ref.GetName() == "" &&
		ref.GetProject() == "" &&
		ref.GetTenant() == "" &&
		!ref.GetShared()
}

// resolveAndCanonicalizeDiskImagePullSecret resolves an optional pull-secret
// reference on a DiskImage, requires SECRET_TYPE_PULL_SECRET, and stores the
// canonical SecretReference. A nil or fully empty reference clears the field.
func resolveAndCanonicalizeDiskImagePullSecret(
	ctx context.Context,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	image *privatev1.DiskImage,
) error {
	if image == nil || image.GetSpec() == nil {
		return nil
	}
	ref := image.GetSpec().GetPullSecret()
	if isEmptySecretReference(ref) {
		image.GetSpec().ClearPullSecret()
		return nil
	}
	if ref.GetId() == "" && ref.GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"%s must specify id or name", diskImagePullSecretField)
	}

	secret, err := resolveAndCanonicalizeReference(
		ctx,
		secretsDao,
		image.GetMetadata(),
		ref,
		"pull secret",
		grpccodes.InvalidArgument,
	)
	if err != nil {
		return err
	}
	return validateResolvedSecretLifecycleAndType(
		secret,
		refKey(ref),
		diskImagePullSecretField,
		privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
	)
}

// rejectDiskImagePullSecretFilter rejects List filters that reference
// spec.pull_secret or status.pull_secret_set. Filtering on the reference
// would disclose a hidden id via membership. The presence bit is computed
// on the response and is not stored, so a SQL filter on it would not match.
func rejectDiskImagePullSecretFilter(filter string) error {
	if filter == "" {
		return nil
	}
	fields, err := filterReferencedFields(filter)
	if err != nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid filter: %v", err)
	}
	for field := range fields {
		switch {
		case fieldMatchesPrefix(field, diskImagePullSecretFilterPrefix):
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"filter on %q is not allowed", diskImagePullSecretField)
		case field == diskImagePullSecretSetFilterPrefix:
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"filter on %q is not allowed", diskImagePullSecretSetField)
		}
	}
	return nil
}

// setDiskImagePullSecretSet records whether a pull secret is stored. The bit
// stays when the reference itself is omitted.
func setDiskImagePullSecretSet(image *privatev1.DiskImage, set bool) {
	status := image.GetStatus()
	if status == nil {
		status = &privatev1.DiskImageStatus{}
		image.SetStatus(status)
	}
	status.SetPullSecretSet(set)
}

// redactDiskImagePullSecret hides pull_secret from callers who cannot discover
// the referenced Secret. status.pull_secret_set stays true so the response
// still says a secret is stored, without its id or name.
func redactDiskImagePullSecret(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	image *privatev1.DiskImage,
) {
	if image == nil || image.GetSpec() == nil {
		return
	}
	ref := image.GetSpec().GetPullSecret()
	if isEmptySecretReference(ref) || ref.GetId() == "" {
		image.GetSpec().ClearPullSecret()
		setDiskImagePullSecretSet(image, false)
		return
	}
	setDiskImagePullSecretSet(image, true)
	_, err := secretsDao.Get().SetId(ref.GetId()).Do(ctx)
	if err == nil {
		return
	}
	var deniedErr *dao.ErrDenied
	var nf interface{ IsNotFound() bool }
	if errors.As(err, &deniedErr) || (errors.As(err, &nf) && nf.IsNotFound()) {
		image.GetSpec().ClearPullSecret()
		return
	}
	if logger != nil {
		logger.ErrorContext(ctx, "Failed to check pull_secret discoverability",
			slog.String("disk_image_id", image.GetId()),
			slog.String("secret_id", ref.GetId()),
			slog.Any("error", err),
		)
	}
	// Fail closed: never leak a Secret id when discoverability cannot be confirmed.
	image.GetSpec().ClearPullSecret()
}

func redactDiskImagePullSecrets(
	ctx context.Context,
	logger *slog.Logger,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	images []*privatev1.DiskImage,
) {
	for _, image := range images {
		redactDiskImagePullSecret(ctx, logger, secretsDao, image)
	}
}
