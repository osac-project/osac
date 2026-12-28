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
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateDiskImagesServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
}

var _ privatev1.DiskImagesServer = (*PrivateDiskImagesServer)(nil)

const diskImageMinimumBootVolumeSizePath = "spec.minimum_boot_volume_size_gib"

type PrivateDiskImagesServer struct {
	privatev1.UnimplementedDiskImagesServer

	logger     *slog.Logger
	generic    *GenericServer[*privatev1.DiskImage]
	secretsDao *dao.GenericDAO[*privatev1.Secret]
}

func NewPrivateDiskImagesServer() *PrivateDiskImagesServerBuilder {
	return &PrivateDiskImagesServerBuilder{}
}

func (b *PrivateDiskImagesServerBuilder) SetLogger(value *slog.Logger) *PrivateDiskImagesServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateDiskImagesServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateDiskImagesServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateDiskImagesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateDiskImagesServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateDiskImagesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateDiskImagesServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateDiskImagesServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateDiskImagesServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateDiskImagesServerBuilder) Build() (result *PrivateDiskImagesServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}

	generic, err := NewGenericServer[*privatev1.DiskImage]().
		SetLogger(b.logger).
		SetService(privatev1.DiskImages_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		AddAllowedTenants(auth.SharedTenant).
		Build()
	if err != nil {
		return
	}

	secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	result = &PrivateDiskImagesServer{
		logger:     b.logger,
		generic:    generic,
		secretsDao: secretsDao,
	}
	return
}

func (s *PrivateDiskImagesServer) List(ctx context.Context,
	request *privatev1.DiskImagesListRequest) (response *privatev1.DiskImagesListResponse, err error) {
	if err = rejectDiskImagePullSecretFilter(request.GetFilter()); err != nil {
		return
	}
	err = s.generic.List(ctx, request, &response)
	if err != nil {
		return
	}
	redactDiskImagePullSecrets(ctx, s.logger, s.secretsDao, response.GetItems())
	return
}

func (s *PrivateDiskImagesServer) Get(ctx context.Context,
	request *privatev1.DiskImagesGetRequest) (response *privatev1.DiskImagesGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	if err != nil {
		return
	}
	redactDiskImagePullSecret(ctx, s.logger, s.secretsDao, response.GetObject())
	return
}

func (s *PrivateDiskImagesServer) Create(ctx context.Context,
	request *privatev1.DiskImagesCreateRequest) (*privatev1.DiskImagesCreateResponse, error) {
	if request.GetObject() == nil {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object is mandatory")
	}

	spec := request.GetObject().GetSpec()
	if spec == nil {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object spec is mandatory")
	}

	if spec.GetSourceType() == privatev1.SourceType_SOURCE_TYPE_UNSPECIFIED {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source_type' is required")
	}

	if spec.GetLifecycle() == privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_UNSPECIFIED {
		spec.SetLifecycle(privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)
	}
	if spec.GetLifecycle() != privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.lifecycle' must be AVAILABLE on create")
	}

	if spec.GetGuestOsFamily() == privatev1.GuestOSFamily_GUEST_OS_FAMILY_UNSPECIFIED {
		spec.SetGuestOsFamily(privatev1.GuestOSFamily_GUEST_OS_FAMILY_LINUX)
	}

	if spec.GetSourceType() == privatev1.SourceType_SOURCE_TYPE_HTTP_URL {
		if err := validateDiskImageHTTPURL(spec.GetSourceRef()); err != nil {
			return nil, err
		}
	}

	var response *privatev1.DiskImagesCreateResponse
	err := s.generic.CreateWithCandidatePreparation(ctx, request, &response, s.prepareDiskImagePullSecret)
	if err != nil {
		return nil, err
	}
	redactDiskImagePullSecret(ctx, s.logger, s.secretsDao, response.GetObject())
	return response, nil
}

func validateDiskImageHTTPURL(ref string) error {
	if strings.ContainsRune(ref, ' ') {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source_ref' must not contain unescaped spaces")
	}
	sourceURL, err := url.Parse(ref)
	if err != nil {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source_ref' is not a valid URL")
	}
	if sourceURL.Scheme != "http" && sourceURL.Scheme != "https" {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source_ref' must use an HTTP or HTTPS scheme")
	}
	if sourceURL.Hostname() == "" {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source_ref' must include a hostname")
	}
	if _, err := url.QueryUnescape(sourceURL.RawQuery); err != nil {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source_ref' contains an invalid escape sequence in the query")
	}
	if port := sourceURL.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source_ref' must use a port between 1 and 65535")
		}
	}
	return nil
}

func (s *PrivateDiskImagesServer) Update(ctx context.Context,
	request *privatev1.DiskImagesUpdateRequest) (response *privatev1.DiskImagesUpdateResponse, err error) {
	id := request.GetObject().GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}

	getRequest := &privatev1.DiskImagesGetRequest{}
	getRequest.SetId(id)
	var getResponse *privatev1.DiskImagesGetResponse
	// Use the DAO-backed get (without redaction) so merge/clear logic sees the
	// stored pull_secret even when the caller cannot discover it.
	err = s.generic.Get(ctx, getRequest, &getResponse)
	if err != nil {
		return
	}
	existing := getResponse.GetObject()

	merged := cloneDiskImage(existing)
	mask := request.GetUpdateMask()
	err = applyDiskImageUpdate(merged, request.GetObject(), mask)
	if err != nil {
		return
	}

	err = validateDiskImageImmutability(merged, existing, request)
	if err != nil {
		return
	}

	if len(merged.GetSpec().GetArchitecture()) == 0 {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.architecture' must contain at least one architecture")
		return
	}

	lifecycleChanged := handleDiskImageLifecycleTransition(existing, merged)

	if lifecycleChanged && len(mask.GetPaths()) > 0 {
		mask.Paths = append(mask.Paths, "spec.deprecation")
	}

	// SetObject(merged) instead of SetSpec(merged.GetSpec()): GenericServer's no-mask
	// path does tmpObject = requestObject, so the request needs complete metadata from
	// the DB clone — SetSpec would leave metadata empty, triggering check_immutable_columns.
	// Restore the client's original version so optimistic locking still works.
	clientVersion := request.GetObject().GetMetadata().GetVersion()
	request.SetObject(merged)
	request.GetObject().GetMetadata().SetVersion(clientVersion)

	err = s.generic.UpdateWithCandidatePreparation(ctx, request, &response, s.prepareDiskImageUpdate)
	if err != nil {
		return
	}
	redactDiskImagePullSecret(ctx, s.logger, s.secretsDao, response.GetObject())
	return
}

func (s *PrivateDiskImagesServer) prepareDiskImagePullSecret(
	ctx context.Context, _, candidate *privatev1.DiskImage,
) error {
	return resolveAndCanonicalizeDiskImagePullSecret(ctx, s.secretsDao, candidate)
}

func (s *PrivateDiskImagesServer) prepareDiskImageUpdate(
	ctx context.Context, current, candidate *privatev1.DiskImage,
) error {
	// An unchanged reference was validated when it was set. Re-resolving it
	// applies caller visibility to a value the caller did not supply.
	if !proto.Equal(current.GetSpec().GetPullSecret(), candidate.GetSpec().GetPullSecret()) {
		if err := resolveAndCanonicalizeDiskImagePullSecret(ctx, s.secretsDao, candidate); err != nil {
			return err
		}
	}
	return s.validateArchitectureUpdate(ctx, current, candidate)
}

// validateArchitectureUpdate runs on the final candidate while GenericServer holds the image
// lock. BMI and catalog admission take the same lock, so no dependent can be admitted between
// the compatibility check and the image update's commit.
func (s *PrivateDiskImagesServer) validateArchitectureUpdate(ctx context.Context, current, candidate *privatev1.DiskImage) (err error) {
	var removed []string
	for _, architecture := range current.GetSpec().GetArchitecture() {
		if !slices.Contains(candidate.GetSpec().GetArchitecture(), architecture) {
			removed = append(removed, strings.ToLower(strings.TrimPrefix(architecture.String(), "ARCHITECTURE_")))
		}
	}
	if len(removed) == 0 {
		return nil
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	defer tx.ReportError(&err)
	inUse, err := dao.BareMetalReferencesDiskImageArch(ctx, current.GetId(), removed)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to check disk image architecture dependencies", slog.Any("error", err))
		return grpcstatus.Error(grpccodes.Internal, "failed to check disk image architecture dependencies")
	}
	if inUse {
		return grpcstatus.Error(grpccodes.FailedPrecondition,
			"DISK_IMAGE_ARCHITECTURE_IN_USE: cannot remove an architecture required by an existing bare metal instance or catalog item; retain it or replace the dependent resources")
	}
	return nil
}

func (s *PrivateDiskImagesServer) Delete(ctx context.Context,
	request *privatev1.DiskImagesDeleteRequest) (response *privatev1.DiskImagesDeleteResponse, err error) {
	err = s.generic.Delete(ctx, request, &response)
	if err != nil {
		return
	}
	return
}

func (s *PrivateDiskImagesServer) Signal(ctx context.Context,
	request *privatev1.DiskImagesSignalRequest) (response *privatev1.DiskImagesSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}

func cloneDiskImage(di *privatev1.DiskImage) *privatev1.DiskImage {
	return proto.Clone(di).(*privatev1.DiskImage)
}

func applyDiskImageUpdate(base, update *privatev1.DiskImage, mask *fieldmaskpb.FieldMask) error {
	if mask == nil || len(mask.GetPaths()) == 0 {
		proto.Merge(base, update)
		// proto.Merge appends repeated fields instead of replacing them.
		// Replace the architecture repeated field from the update to avoid duplication.
		if update.GetSpec() != nil && len(update.GetSpec().GetArchitecture()) > 0 {
			base.GetSpec().SetArchitecture(update.GetSpec().GetArchitecture())
		}
		// proto.Merge merges SecretReference field-by-field, which can keep a
		// stored id when the update only supplies a name. Replace the whole
		// reference whenever the update sets pull_secret.
		if update.GetSpec() != nil && update.GetSpec().GetPullSecret() != nil {
			replaceDiskImagePullSecret(base, update.GetSpec().GetPullSecret())
		}
		return nil
	}
	for _, path := range mask.GetPaths() {
		switch path {
		case "metadata.labels":
			base.GetMetadata().SetLabels(maps.Clone(update.GetMetadata().GetLabels()))
		case "metadata.annotations":
			base.GetMetadata().SetAnnotations(maps.Clone(update.GetMetadata().GetAnnotations()))
		default:
			if applyMaskedDiskImageSpecUpdate(base, update, path) {
				continue
			}
			if strings.HasPrefix(path, "spec.pull_secret.") {
				return grpcstatus.Errorf(grpccodes.InvalidArgument,
					"update_mask path %q is not supported; use 'spec.pull_secret'", path)
			}
		}
	}
	return nil
}

// applyMaskedDiskImageSpecUpdate applies update-mask paths owned by DiskImageSpec.
// It returns true when it recognizes the path.
func applyMaskedDiskImageSpecUpdate(base, update *privatev1.DiskImage, path string) bool {
	switch path {
	case "spec":
		// Parent "spec" replaces the whole Spec. A redacted Get omits pull_secret;
		// re-applying that Spec must not wipe a reference the caller did not clear.
		preservedPullSecret := base.GetSpec().GetPullSecret()
		base.SetSpec(proto.Clone(update.GetSpec()).(*privatev1.DiskImageSpec))
		if update.GetSpec() == nil || update.GetSpec().GetPullSecret() == nil {
			if preservedPullSecret != nil {
				if base.GetSpec() == nil {
					base.SetSpec(&privatev1.DiskImageSpec{})
				}
				base.GetSpec().SetPullSecret(proto.Clone(preservedPullSecret).(*privatev1.SecretReference))
			}
		}
	case "spec.lifecycle":
		base.GetSpec().SetLifecycle(update.GetSpec().GetLifecycle())
	case "spec.architecture":
		base.GetSpec().SetArchitecture(update.GetSpec().GetArchitecture())
	case "spec.sha256_digest":
		if spec := base.GetSpec(); spec != nil {
			if update.GetSpec().HasSha256Digest() {
				spec.SetSha256Digest(update.GetSpec().GetSha256Digest())
			} else {
				spec.ClearSha256Digest()
			}
		}
	case "spec.uefi_secure_boot_compatible":
		base.GetSpec().SetUefiSecureBootCompatible(update.GetSpec().GetUefiSecureBootCompatible())
	case diskImageMinimumBootVolumeSizePath:
		if update.GetSpec().HasMinimumBootVolumeSizeGib() {
			base.GetSpec().SetMinimumBootVolumeSizeGib(update.GetSpec().GetMinimumBootVolumeSizeGib())
		} else if base.GetSpec() != nil {
			base.GetSpec().ClearMinimumBootVolumeSizeGib()
		}
	case "spec.deprecation":
		base.GetSpec().SetDeprecation(update.GetSpec().GetDeprecation())
	case "spec.deprecation.deprecation_timestamp":
		deprecation := ensureDiskImageDeprecation(base)
		deprecation.SetDeprecationTimestamp(update.GetSpec().GetDeprecation().GetDeprecationTimestamp())
	case "spec.deprecation.obsolescence_timestamp":
		deprecation := ensureDiskImageDeprecation(base)
		deprecation.SetObsolescenceTimestamp(update.GetSpec().GetDeprecation().GetObsolescenceTimestamp())
	case "spec.pull_secret":
		replaceDiskImagePullSecret(base, update.GetSpec().GetPullSecret())
	default:
		return false
	}
	return true
}

func ensureDiskImageDeprecation(image *privatev1.DiskImage) *privatev1.DiskImageDeprecation {
	deprecation := image.GetSpec().GetDeprecation()
	if deprecation == nil {
		deprecation = &privatev1.DiskImageDeprecation{}
		image.GetSpec().SetDeprecation(deprecation)
	}
	return deprecation
}

func replaceDiskImagePullSecret(base *privatev1.DiskImage, ref *privatev1.SecretReference) {
	if isEmptySecretReference(ref) {
		base.GetSpec().ClearPullSecret()
		return
	}
	base.GetSpec().SetPullSecret(proto.Clone(ref).(*privatev1.SecretReference))
}

func validateDiskImageImmutability(merged, existing *privatev1.DiskImage, request *privatev1.DiskImagesUpdateRequest) error {
	minimumSpec, existingSpec := merged.GetSpec(), existing.GetSpec()
	explicitClear := false
	// Check the minimum supplied under any spelling accepted by the mask compiler.
	for _, path := range request.GetUpdateMask().GetPaths() {
		switch normalizeFieldMaskPath(path) {
		case "spec":
			minimumSpec = request.GetObject().GetSpec()
		case diskImageMinimumBootVolumeSizePath:
			minimumSpec = request.GetObject().GetSpec()
			explicitClear = !minimumSpec.HasMinimumBootVolumeSizeGib()
		}
	}
	if explicitClear ||
		minimumSpec.HasMinimumBootVolumeSizeGib() != existingSpec.HasMinimumBootVolumeSizeGib() ||
		minimumSpec.GetMinimumBootVolumeSizeGib() != existingSpec.GetMinimumBootVolumeSizeGib() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field '%s' is immutable and cannot be changed", diskImageMinimumBootVolumeSizePath)
	}
	if merged.GetSpec().GetSourceType() != existing.GetSpec().GetSourceType() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.source_type' is immutable and cannot be changed")
	}
	if merged.GetSpec().GetSourceRef() != existing.GetSpec().GetSourceRef() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.source_ref' is immutable and cannot be changed from '%s' to '%s'",
			existing.GetSpec().GetSourceRef(), merged.GetSpec().GetSourceRef())
	}
	if merged.GetSpec().HasSha256Digest() != existing.GetSpec().HasSha256Digest() ||
		merged.GetSpec().GetSha256Digest() != existing.GetSpec().GetSha256Digest() {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.sha256_digest' is immutable")
	}
	if merged.GetSpec().GetGuestOsFamily() != existing.GetSpec().GetGuestOsFamily() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.guest_os_family' is immutable and cannot be changed")
	}
	if merged.GetMetadata().GetName() != existing.GetMetadata().GetName() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'name' is immutable and cannot be changed from '%s' to '%s'",
			existing.GetMetadata().GetName(), merged.GetMetadata().GetName())
	}
	return nil
}

// handleDiskImageLifecycleTransition handles lifecycle transitions with timestamp auto-population.
// Unlike InstanceType, transitioning to AVAILABLE clears the deprecation field entirely.
func handleDiskImageLifecycleTransition(existing, merged *privatev1.DiskImage) bool {
	oldLifecycle := existing.GetSpec().GetLifecycle()
	newLifecycle := merged.GetSpec().GetLifecycle()

	if newLifecycle == privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_UNSPECIFIED {
		merged.GetSpec().SetLifecycle(oldLifecycle)
		return false
	}

	if oldLifecycle == newLifecycle {
		return false
	}

	switch newLifecycle {
	case privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED:
		dep := merged.GetSpec().GetDeprecation()
		if dep == nil {
			dep = &privatev1.DiskImageDeprecation{}
			merged.GetSpec().SetDeprecation(dep)
		}
		dep.SetDeprecationTimestamp(timestamppb.Now())
	case privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE:
		dep := merged.GetSpec().GetDeprecation()
		if dep == nil {
			dep = &privatev1.DiskImageDeprecation{}
			merged.GetSpec().SetDeprecation(dep)
		}
		dep.SetObsolescenceTimestamp(timestamppb.Now())
	case privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE:
		merged.GetSpec().ClearDeprecation()
	}

	return true
}
