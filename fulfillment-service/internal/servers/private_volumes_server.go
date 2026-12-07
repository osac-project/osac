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
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/computeinstance"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"github.com/osac-project/osac/proto/storagebackend"
)

// TierResolution holds the result of resolving a StorageTier name to a
// provider and protocol. Provider is the StorageBackend's provider (e.g. "vast"),
// matching the vendor routing keys ("vast", "netapp", "pure", ...) that
// osac-csi-driver's Helm-templated --vendor-controllers/--vendor-sockets maps use.
type TierResolution struct {
	Provider string
	Protocol privatev1.StorageProtocol
}

const (
	lvmsProvider        = "lvms"
	nodeTopologySegment = "osac.io/node"
)

// TierResolverFunc resolves a StorageTier name to a provider and protocol.
type TierResolverFunc func(ctx context.Context, tierName string) (*TierResolution, error)

type PrivateVolumesServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	tierResolver      TierResolverFunc
	filterDesc        protoreflect.MessageDescriptor
	diskImagesDao     *dao.GenericDAO[*privatev1.DiskImage]
}

var _ privatev1.VolumesServer = (*PrivateVolumesServer)(nil)

type PrivateVolumesServer struct {
	privatev1.UnimplementedVolumesServer

	logger           *slog.Logger
	generic          *GenericServer[*privatev1.Volume]
	computeInstances *GenericServer[*privatev1.ComputeInstance]
	tierResolver     TierResolverFunc
	diskImagesDao    *dao.GenericDAO[*privatev1.DiskImage]
}

func NewPrivateVolumesServer() *PrivateVolumesServerBuilder {
	return &PrivateVolumesServerBuilder{}
}

func (b *PrivateVolumesServerBuilder) SetLogger(value *slog.Logger) *PrivateVolumesServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateVolumesServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateVolumesServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateVolumesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateVolumesServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateVolumesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateVolumesServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *PrivateVolumesServerBuilder) SetTierResolver(value TierResolverFunc) *PrivateVolumesServerBuilder {
	b.tierResolver = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. When unset the DAO defaults to the private Volume descriptor. The public volumes
// server sets this to the public Volume descriptor so that callers can only filter on fields that
// are visible through the public API.
func (b *PrivateVolumesServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateVolumesServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateVolumesServerBuilder) Build() (result *PrivateVolumesServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	// tierResolver is required only for the mutating Create path; the read-only public volumes
	// server builds this delegate without one. Its absence is enforced in Create instead of here.

	diskImagesDao := b.diskImagesDao
	if diskImagesDao == nil {
		diskImagesDao, err = dao.NewGenericDAO[*privatev1.DiskImage]().
			SetLogger(b.logger).
			SetTenancyLogic(b.tenancyLogic).
			SetMetricsRegisterer(b.metricsRegisterer).
			Build()
		if err != nil {
			return
		}
	}

	generic, err := NewGenericServer[*privatev1.Volume]().
		SetLogger(b.logger).
		SetService(privatev1.Volumes_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		Build()
	if err != nil {
		return
	}

	computeInstances, err := NewGenericServer[*privatev1.ComputeInstance]().
		SetLogger(b.logger).
		SetService(privatev1.ComputeInstances_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	result = &PrivateVolumesServer{
		logger:           b.logger,
		generic:          generic,
		computeInstances: computeInstances,
		tierResolver:     b.tierResolver,
		diskImagesDao:    diskImagesDao,
	}
	return
}

func (s *PrivateVolumesServer) List(ctx context.Context,
	request *privatev1.VolumesListRequest) (response *privatev1.VolumesListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateVolumesServer) Get(ctx context.Context,
	request *privatev1.VolumesGetRequest) (response *privatev1.VolumesGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

func (s *PrivateVolumesServer) Create(ctx context.Context,
	request *privatev1.VolumesCreateRequest) (response *privatev1.VolumesCreateResponse, err error) {
	vol := request.GetObject()

	if s.tierResolver == nil {
		err = grpcstatus.Errorf(grpccodes.Internal, "tier resolver is not configured for this server")
		return
	}

	err = s.validateVolumeCreate(vol)
	if err != nil {
		return
	}

	resolved, err := s.tierResolver(ctx, vol.GetSpec().GetStorageTier())
	if err != nil {
		return
	}
	if resolved.Provider == lvmsProvider {
		topology := vol.GetSpec().GetTopology()
		if topology == nil || topology.GetSegments()[nodeTopologySegment] == "" {
			err = grpcstatus.Errorf(grpccodes.FailedPrecondition,
				`node-local volume requires topology.segments["%s"]`, nodeTopologySegment)
			return
		}
	}

	if vol.GetStatus() == nil {
		vol.SetStatus(&privatev1.VolumeStatus{})
	}
	// CSI callers may invoke Create with a status object, but vendor_context is
	// populated only by the operator feedback path after vendor provisioning.
	vol.GetStatus().SetVendorContext(nil)
	vol.GetStatus().SetState(privatev1.VolumeState_VOLUME_STATE_PENDING)
	vol.GetStatus().SetProvider(resolved.Provider)
	vol.GetStatus().SetProtocol(resolved.Protocol)

	vol.SetId("")

	err = s.generic.CreateWithCandidatePreparation(ctx, request, &response,
		func(ctx context.Context, _ *privatev1.Volume, candidate *privatev1.Volume) error {
			// Resolve the disk image reference to its canonical form before
			// storing, through the same shared resolution the ComputeInstance
			// flow uses: a name-only reference selects the image by name
			// within the volume's tenant, an identifier selects it directly.
			// The stored reference always carries the resolved identifier,
			// whatever form the writer sent.
			if ref := candidate.GetSpec().GetDiskImage(); ref != nil {
				diskImage, err := resolveDiskImageReference(ctx, s.diskImagesDao,
					referenceScope{
						tenant:  candidate.GetMetadata().GetTenant(),
						project: candidate.GetMetadata().GetProject(),
					}, ref, "")
				if err != nil {
					return err
				}
				candidate.GetSpec().SetDiskImage(canonicalDiskImageReference(diskImage))
			}
			inventory, err := computeinstance.IsComputeInstanceVolumeInventory(ctx,
				func(ctx context.Context, id string) (*privatev1.ComputeInstance, error) {
					var parent *privatev1.ComputeInstancesGetResponse
					tx, err := database.TxFromContext(ctx)
					if err != nil {
						return nil, err
					}
					err = tx.Savepoint(ctx, func(ctx context.Context) error {
						return s.computeInstances.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build(), &parent)
					})
					if err != nil {
						failureStatus, ok := grpcstatus.FromError(err)
						if !ok {
							failureStatus = grpcstatus.FromContextError(err)
						}
						failure, detailErr := failureStatus.WithDetails(&errdetails.ErrorInfo{
							Reason: computeinstance.VolumeCreateNotPersistedReason,
							Domain: computeinstance.VolumeCreateErrorDomain,
						})
						if detailErr == nil {
							err = failure.Err()
						}
					}
					return parent.GetObject(), err
				}, candidate)
			if err != nil {
				return err
			}
			// OSAC-8258: CSP-managed tiers can register verified VM disks as inventory.
			if !inventory && resolved.Provider == storagebackend.ProviderCSPManaged {
				return grpcstatus.Errorf(grpccodes.FailedPrecondition,
					"storage tier %q is CSP-managed. To create a standalone volume, choose an OSAC-managed tier",
					candidate.GetSpec().GetStorageTier())
			}
			if inventory {
				// For 0.4 only: ticket - OSAC-7670
				// AVAILABLE means inventory registration, not disk readiness or vendor provisioning.
				candidate.SetStatus(privatev1.VolumeStatus_builder{
					State:               privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
					StateTransitionTime: timestamppb.New(time.Now().Truncate(time.Second)),
					Provider:            resolved.Provider, Protocol: resolved.Protocol,
				}.Build())
			}
			return nil
		})
	return
}

func (s *PrivateVolumesServer) validateVolumeCreate(vol *privatev1.Volume) error {
	if vol == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "volume is mandatory")
	}
	if vol.GetMetadata() == nil || vol.GetMetadata().GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'metadata.name' is required")
	}
	spec := vol.GetSpec()
	if spec == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'spec' is required")
	}
	if spec.GetStorageTier() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'spec.storage_tier' is required")
	}
	if spec.GetSizeGib() <= 0 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'spec.size_gib' must be greater than zero")
	}
	if spec.GetAccessMode() == privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_UNSPECIFIED {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'spec.access_mode' is required")
	}
	return nil
}

func (s *PrivateVolumesServer) Update(ctx context.Context,
	request *privatev1.VolumesUpdateRequest) (response *privatev1.VolumesUpdateResponse, err error) {
	// Get the object identifier:
	id := request.GetObject().GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}

	// Fetch the existing object:
	getRequest := &privatev1.VolumesGetRequest{}
	getRequest.SetId(id)
	var getResponse *privatev1.VolumesGetResponse
	err = s.generic.Get(ctx, getRequest, &getResponse)
	if err != nil {
		return
	}

	existing := getResponse.GetObject()

	// Merge the update into a clone of the existing object:
	merged := cloneVolume(existing)
	merged, err = s.applyVolumeUpdate(merged, request.GetObject(), request.GetUpdateMask())
	if err != nil {
		return
	}

	// Validate immutable fields:
	err = validateVolumeImmutability(merged, existing)
	if err != nil {
		return
	}

	// Set the merged spec back into the request for the generic update:
	request.GetObject().SetSpec(merged.GetSpec())

	err = s.generic.Update(ctx, request, &response)
	return
}

// cloneVolume creates a deep copy of a Volume.
func cloneVolume(v *privatev1.Volume) *privatev1.Volume {
	return proto.Clone(v).(*privatev1.Volume)
}

// applyVolumeUpdate applies the update fields onto the merged object, respecting the field mask.
// If no mask is provided, all fields from the update are applied.
// Field mask paths use the spec/status prefix (e.g., "spec.storage_tier", "status.state") per API conventions.
// Mask application uses the generic path compiler shared with the generic update layer, so
// exact paths and nested sub-field paths are handled uniformly: the requested values reach
// validateVolumeImmutability, which rejects changed immutable fields and accepts repeats of
// stored values.
func (s *PrivateVolumesServer) applyVolumeUpdate(
	merged, update *privatev1.Volume,
	mask *fieldmaskpb.FieldMask,
) (*privatev1.Volume, error) {
	if mask == nil || len(mask.GetPaths()) == 0 {
		proto.Merge(merged, update)
		return merged, nil
	}
	fieldPaths, err := s.generic.compilePaths(mask.GetPaths())
	if err != nil {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid update mask: %s", err)
	}
	for _, fieldPath := range fieldPaths {
		if value, ok := fieldPath.Get(update); ok {
			fieldPath.Set(merged, value)
		} else {
			fieldPath.Clear(merged)
		}
	}
	// Detach message and map values aliased from the request during the apply,
	// mirroring the generic update layer's post-apply clone.
	return cloneVolume(merged), nil
}

// validateVolumeImmutability checks that immutable volume fields have not been changed.
// storage_tier, size_gib, access_mode, topology, owner, disk_image, disk_key, supplied_hub, provider, and protocol
// are immutable after creation because they are provisioned directly into the vendor CSI call and
// cannot be modified post-creation.
func validateVolumeImmutability(merged, existing *privatev1.Volume) error {
	if merged.GetSpec().GetStorageTier() != existing.GetSpec().GetStorageTier() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.storage_tier' is immutable and cannot be changed after creation")
	}
	if merged.GetSpec().GetSizeGib() != existing.GetSpec().GetSizeGib() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.size_gib' is immutable and cannot be changed after creation")
	}
	if merged.GetSpec().GetAccessMode() != existing.GetSpec().GetAccessMode() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.access_mode' is immutable and cannot be changed after creation")
	}
	if !proto.Equal(merged.GetSpec().GetTopology(), existing.GetSpec().GetTopology()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.topology' is immutable and cannot be changed after creation")
	}
	if !volumeOwnersEqual(merged.GetSpec(), existing.GetSpec()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.owner' is immutable and cannot be changed after creation")
	}
	if !proto.Equal(merged.GetSpec().GetDiskImage(), existing.GetSpec().GetDiskImage()) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.disk_image' is immutable and cannot be changed after creation")
	}
	if merged.GetSpec().GetDiskKey() != existing.GetSpec().GetDiskKey() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.disk_key' is immutable and cannot be changed after creation")
	}
	if merged.GetSpec().GetSuppliedHub() != existing.GetSpec().GetSuppliedHub() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.supplied_hub' is immutable and cannot be changed after creation")
	}
	if existing.GetStatus().GetProvider() != "" &&
		merged.GetStatus().GetProvider() != existing.GetStatus().GetProvider() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'status.provider' is immutable and cannot be changed after creation")
	}
	if existing.GetStatus().GetProtocol() != privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED &&
		merged.GetStatus().GetProtocol() != existing.GetStatus().GetProtocol() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'status.protocol' is immutable and cannot be changed after creation")
	}
	return nil
}

// volumeOwnersEqual compares the owner oneof arms of two volume specs. An
// unset arm compares equal only to an unset arm, so adopting an owner,
// changing the owner and clearing a set owner are all rejected by the
// immutability check.
func volumeOwnersEqual(merged, existing *privatev1.VolumeSpec) bool {
	if merged.HasComputeInstance() != existing.HasComputeInstance() ||
		merged.HasCluster() != existing.HasCluster() {
		return false
	}
	return proto.Equal(merged.GetComputeInstance(), existing.GetComputeInstance()) &&
		proto.Equal(merged.GetCluster(), existing.GetCluster())
}

func (s *PrivateVolumesServer) Delete(ctx context.Context,
	request *privatev1.VolumesDeleteRequest) (response *privatev1.VolumesDeleteResponse, err error) {
	err = s.generic.Delete(ctx, request, &response)
	return
}

func (s *PrivateVolumesServer) Signal(ctx context.Context,
	request *privatev1.VolumesSignalRequest) (response *privatev1.VolumesSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}
