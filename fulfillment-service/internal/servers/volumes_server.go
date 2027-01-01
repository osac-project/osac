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

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// VolumesServerBuilder configures and constructs a VolumesServer. Use NewVolumesServer to create
// one.
type VolumesServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	tierResolver      TierResolverFunc
}

var _ publicv1.VolumesServer = (*VolumesServer)(nil)

// VolumesServer is the public-facing gRPC server for volumes. It wraps the PrivateVolumesServer
// and maps between public and private protobuf types, filtering out private-only fields (provider,
// protocol, hub, vendor_volume_id, vendor_context). Create, Update, and Delete delegate to the
// private server after applying public-layer validation (block-protocol check, state guards).
type VolumesServer struct {
	publicv1.UnimplementedVolumesServer

	// logger is the structured logger used by this server.
	logger *slog.Logger

	// delegate is the private volumes server that performs the actual operations.
	delegate privatev1.VolumesServer

	// tierResolver resolves a storage tier name to its provider and protocol.
	tierResolver TierResolverFunc

	// inMapper maps public Volume messages to private Volume messages (strict mode).
	inMapper *GenericMapper[*publicv1.Volume, *privatev1.Volume]

	// outMapper maps private Volume messages to public Volume messages (non-strict mode).
	outMapper *GenericMapper[*privatev1.Volume, *publicv1.Volume]
}

// NewVolumesServer creates a new builder for the public volumes server.
func NewVolumesServer() *VolumesServerBuilder {
	return &VolumesServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *VolumesServerBuilder) SetLogger(value *slog.Logger) *VolumesServerBuilder {
	b.logger = value
	return b
}

// SetAttributionLogic sets the attribution logic to use. This is optional.
func (b *VolumesServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *VolumesServerBuilder {
	b.attributionLogic = value
	return b
}

// SetTenancyLogic sets the tenancy logic to use. This is mandatory.
func (b *VolumesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *VolumesServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the Prometheus registerer used to register the metrics for the
// underlying database access objects. This is optional. If not set, no metrics will be recorded.
func (b *VolumesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *VolumesServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetTierResolver sets the tier resolver function used to resolve storage tier names to their
// provider and protocol. This is mandatory for CUD operations.
func (b *VolumesServerBuilder) SetTierResolver(value TierResolverFunc) *VolumesServerBuilder {
	b.tierResolver = value
	return b
}

// Build constructs the VolumesServer from the configured parameters. Returns an error if any
// mandatory parameter is missing.
func (b *VolumesServerBuilder) Build() (result *VolumesServer, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.tierResolver == nil {
		err = errors.New("tier resolver is mandatory")
		return
	}

	// Create the mappers:
	inMapper, err := NewGenericMapper[*publicv1.Volume, *privatev1.Volume]().
		SetLogger(b.logger).
		SetStrict(true).
		// The status is output-only, and the metering trigger guards only its tracked
		// fields: a caller-supplied status.message must never reach the database.
		AddIgnoredFields("osac.public.v1.Volume.status").
		Build()
	if err != nil {
		return
	}
	outMapper, err := NewGenericMapper[*privatev1.Volume, *publicv1.Volume]().
		SetLogger(b.logger).
		SetStrict(false).
		Build()
	if err != nil {
		return
	}

	// Create the private server to delegate to:
	delegate, err := NewPrivateVolumesServer().
		SetLogger(b.logger).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetTierResolver(b.tierResolver).
		SetFilterDesc((*publicv1.Volume)(nil).ProtoReflect().Descriptor()).
		Build()
	if err != nil {
		return
	}

	// Create and populate the object:
	result = &VolumesServer{
		logger:       b.logger,
		delegate:     delegate,
		tierResolver: b.tierResolver,
		inMapper:     inMapper,
		outMapper:    outMapper,
	}
	return
}

// List retrieves volumes visible to the current tenant, mapping results from private to public
// format.
func (s *VolumesServer) List(ctx context.Context,
	request *publicv1.VolumesListRequest) (response *publicv1.VolumesListResponse, err error) {
	privateRequest := &privatev1.VolumesListRequest{}
	privateRequest.SetOffset(request.GetOffset())
	if request.HasLimit() {
		privateRequest.SetLimit(request.GetLimit())
	}
	privateRequest.SetFilter(request.GetFilter())
	privateRequest.SetOrder(request.GetOrder())

	privateResponse, err := s.delegate.List(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	privateItems := privateResponse.GetItems()
	publicItems := make([]*publicv1.Volume, len(privateItems))
	for i, privateItem := range privateItems {
		publicItem := &publicv1.Volume{}
		err = s.outMapper.Copy(ctx, privateItem, publicItem)
		if err != nil {
			s.logger.ErrorContext(
				ctx,
				"Failed to map private volume to public",
				slog.Any("error", err),
			)
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process volumes")
		}
		publicItems[i] = publicItem
	}

	response = &publicv1.VolumesListResponse{}
	response.SetSize(privateResponse.GetSize())
	response.SetTotal(privateResponse.GetTotal())
	response.SetItems(publicItems)
	return
}

// Get retrieves a single volume by ID, mapping the result from private to public format.
func (s *VolumesServer) Get(ctx context.Context,
	request *publicv1.VolumesGetRequest) (response *publicv1.VolumesGetResponse, err error) {
	privateRequest := &privatev1.VolumesGetRequest{}
	privateRequest.SetId(request.GetId())

	privateResponse, err := s.delegate.Get(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	privateVolume := privateResponse.GetObject()
	publicVolume := &publicv1.Volume{}
	err = s.outMapper.Copy(ctx, privateVolume, publicVolume)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map private volume to public",
			slog.Any("error", err),
		)
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process volume")
	}

	response = &publicv1.VolumesGetResponse{}
	response.SetObject(publicVolume)
	return
}

// validateOwnerIsSystemManaged rejects public requests that carry an owner
// arm or whose update mask covers one. The owner is assigned by the system
// when a workload owns the volume, and a stored owner drives hub selection
// for the volume, so a caller-supplied owner must never reach the stored
// object.
func validateOwnerIsSystemManaged(volume *publicv1.Volume,
	updateMask *fieldmaskpb.FieldMask,
) error {
	if volume.GetSpec().HasComputeInstance() || volume.GetSpec().HasCluster() ||
		(len(updateMask.GetPaths()) > 0 &&
			(updateIncludesField(updateMask, "spec.compute_instance") ||
				updateIncludesField(updateMask, "spec.cluster"))) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "owner is system-managed")
	}
	return nil
}

// Create creates a new volume. It validates that the resolved storage tier uses the block
// protocol (NFS tiers are rejected until file-storage support ships), maps the public request
// to private format, delegates to the private server, and maps the response back to public.
func (s *VolumesServer) Create(ctx context.Context,
	request *publicv1.VolumesCreateRequest) (response *publicv1.VolumesCreateResponse, err error) {
	// Validate the request:
	publicVolume := request.GetObject()
	if publicVolume == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
		return
	}

	if err = validateOwnerIsSystemManaged(publicVolume, nil); err != nil {
		return nil, err
	}

	// Block-protocol validation: resolve the tier and reject non-block protocols.
	tierName := publicVolume.GetSpec().GetStorageTier()
	if tierName != "" {
		resolved, resolveErr := s.tierResolver(ctx, tierName)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if resolved.Protocol != privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
				"storage tier '%s' uses protocol %s which is not supported in this release; "+
					"only block-protocol tiers are accepted",
				tierName,
				resolved.Protocol.String())
		}
	}

	// Map the public volume to private format:
	privateVolume := &privatev1.Volume{}
	err = s.inMapper.Copy(ctx, publicVolume, privateVolume)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map public volume to private",
			slog.Any("error", err),
		)
		err = publicInputMappingError(err, "failed to process volume")
		return
	}
	// The status is output-only: only the system writes it. The metering source contract
	// is not enforced on inserts, so a caller-supplied status must never reach the
	// database as a fabricated fact.
	privateVolume.ClearStatus()

	// Delegate to the private server:
	privateRequest := &privatev1.VolumesCreateRequest{}
	privateRequest.SetObject(privateVolume)
	privateResponse, err := s.delegate.Create(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	// Map the private response back to public format:
	createdPrivateVolume := privateResponse.GetObject()
	createdPublicVolume := &publicv1.Volume{}
	err = s.outMapper.Copy(ctx, createdPrivateVolume, createdPublicVolume)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map private volume to public",
			slog.Any("error", err),
		)
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process volume")
		return
	}

	// Create the public response:
	response = &publicv1.VolumesCreateResponse{}
	response.SetObject(createdPublicVolume)
	return
}

// Update modifies an existing volume, mapping between public and private formats and respecting
// field masks. Metadata-only updates are accepted in CREATING, AVAILABLE, and FAILED states;
// updates are rejected in DELETING and DELETED states. Spec field immutability is enforced by
// the private server regardless of state.
func (s *VolumesServer) Update(ctx context.Context,
	request *publicv1.VolumesUpdateRequest) (response *publicv1.VolumesUpdateResponse, err error) {
	ctx = withPublicAPIView(ctx)
	if err := validatePublicObjectMetadata(request.GetObject()); err != nil {
		return nil, err
	}

	// Validate the request:
	publicVolume := request.GetObject()
	if publicVolume == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
		return
	}
	id := publicVolume.GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}
	updateMask := request.GetUpdateMask()

	if err = validateOwnerIsSystemManaged(publicVolume, updateMask); err != nil {
		return nil, err
	}

	// Pre-check lifecycle state: reject volumes in DELETING or DELETED state.
	getRequest := &privatev1.VolumesGetRequest{}
	getRequest.SetId(id)
	getResponse, getErr := s.delegate.Get(ctx, getRequest)
	if getErr != nil {
		return nil, getErr
	}
	existing := getResponse.GetObject()
	state := existing.GetStatus().GetState()
	if state == privatev1.VolumeState_VOLUME_STATE_DELETING ||
		state == privatev1.VolumeState_VOLUME_STATE_DELETED {
		return nil, grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"volume in state '%s' cannot be updated", state.String())
	}

	// Determine how to prepare the private volume based on whether there's a field mask.
	var privateVolume *privatev1.Volume
	if len(updateMask.GetPaths()) > 0 {
		// With mask: map public fields into an empty private object and let the generic
		// server handle the merge with the database object using field mask semantics.
		privateVolume = &privatev1.Volume{}
		privateVolume.SetId(id)
	} else {
		// Without mask: use the existing private object as base for the merge.
		privateVolume = existing
	}
	// The public API has no writable status: clone the stored status before the mapper can
	// touch it, and restore it unconditionally after, so a caller-supplied status never
	// reaches the database.
	var storedStatus *privatev1.VolumeStatus
	if existing.HasStatus() {
		storedStatus = proto.Clone(existing.GetStatus()).(*privatev1.VolumeStatus)
	}
	err = s.inMapper.Copy(ctx, publicVolume, privateVolume)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map public volume to private",
			slog.Any("error", err),
		)
		err = publicInputMappingError(err, "failed to process volume")
		return
	}
	privateVolume.SetStatus(storedStatus)

	// Delegate to the private server:
	privateRequest := &privatev1.VolumesUpdateRequest{}
	privateRequest.SetObject(privateVolume)
	privateRequest.SetUpdateMask(updateMask)
	privateRequest.SetLock(request.GetLock())
	privateResponse, err := s.delegate.Update(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	// Map the private response back to public format:
	updatedPrivateVolume := privateResponse.GetObject()
	updatedPublicVolume := &publicv1.Volume{}
	err = s.outMapper.Copy(ctx, updatedPrivateVolume, updatedPublicVolume)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map private volume to public",
			slog.Any("error", err),
		)
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process volume")
		return
	}

	// Create the public response:
	response = &publicv1.VolumesUpdateResponse{}
	response.SetObject(updatedPublicVolume)
	return
}

// Delete removes a volume by ID. It checks that the volume exists (returns NotFound for
// missing or archived volumes) and that no workload owns it (returns FailedPrecondition)
// before delegating to the private server. A delete that was already accepted is
// idempotent: the guard is skipped and the stored object is returned.
func (s *VolumesServer) Delete(ctx context.Context,
	request *publicv1.VolumesDeleteRequest) (response *publicv1.VolumesDeleteResponse, err error) {
	id := request.GetId()

	// Pre-check: verify the volume exists. The private server's generic Delete returns
	// success for missing volumes; the public API should return NotFound.
	getRequest := &privatev1.VolumesGetRequest{}
	getRequest.SetId(id)
	getResponse, err := s.delegate.Get(ctx, getRequest)
	if err != nil {
		return nil, err
	}
	storedVolume := getResponse.GetObject()

	// A volume that is already being deleted must not hit the guard below: its
	// owner's cleanup (deleting the VM, say) removed it through the private API,
	// which has no guard. A user retrying the public delete while that cleanup
	// finishes should get an idempotent OK, not a rejection.
	if !deleteAlreadyAccepted(storedVolume.GetMetadata()) {
		// A volume a workload owns is removed by that workload's own lifecycle, never
		// directly: deleting the record under a running workload strands its disk
		// references and breaks its storage view (OSAC-9517).
		if err = rejectVolumeDeleteWhileOwned(storedVolume); err != nil {
			return nil, err
		}
	}

	// Delegate to the private server:
	privateRequest := &privatev1.VolumesDeleteRequest{}
	privateRequest.SetId(id)
	privateResponse, err := s.delegate.Delete(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	privateVolume := privateResponse.GetObject()
	publicVolume := &publicv1.Volume{}
	err = s.outMapper.Copy(ctx, privateVolume, publicVolume)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map private volume to public",
			slog.Any("error", err),
		)
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process volume")
	}

	// Create the public response:
	response = &publicv1.VolumesDeleteResponse{}
	response.SetObject(publicVolume)
	return
}

// rejectVolumeDeleteWhileOwned rejects the public delete of a volume that a workload owns
// per spec.owner: the owner is assigned by the system at creation (the CSI driver or disk
// registration) and is immutable, and the owner's lifecycle removes the volume, so a
// direct delete must not strand the workload's disks (OSAC-9517, OSAC-8707).
func rejectVolumeDeleteWhileOwned(volume *privatev1.Volume) error {
	kind, id, ok := volumeWorkloadOwner(volume)
	if !ok {
		return nil
	}
	return grpcstatus.Errorf(grpccodes.FailedPrecondition,
		"cannot delete Volume '%s' (id '%s'): it is owned by %s '%s'; the owner's "+
			"lifecycle removes the volume, so delete the owning %s to remove it",
		volume.GetMetadata().GetName(), volume.GetId(), kind, id, kind)
}

// volumeWorkloadOwner returns the kind and identifier of the workload that owns the volume
// per spec.owner, and false when no workload owns it. The owner is assigned by the system
// at creation (the CSI driver or disk registration) and is immutable afterward.
func volumeWorkloadOwner(volume *privatev1.Volume) (kind string, id string, ok bool) {
	if owner := volume.GetSpec().GetComputeInstance(); owner != nil {
		return "ComputeInstance", owner.GetId(), true
	}
	if owner := volume.GetSpec().GetCluster(); owner != nil {
		return "Cluster", owner.GetId(), true
	}
	return "", "", false
}
