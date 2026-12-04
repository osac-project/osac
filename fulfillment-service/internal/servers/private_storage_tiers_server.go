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
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateStorageTiersServerBuilder struct {
	logger             *slog.Logger
	attributionLogic   auth.AttributionLogic
	tenancyLogic       auth.TenancyLogic
	metricsRegisterer  prometheus.Registerer
	storageBackendsDAO *dao.GenericDAO[*privatev1.StorageBackend]
	filterDesc         protoreflect.MessageDescriptor
}

var _ privatev1.StorageTiersServer = (*PrivateStorageTiersServer)(nil)

type PrivateStorageTiersServer struct {
	privatev1.UnimplementedStorageTiersServer

	logger             *slog.Logger
	generic            *GenericServer[*privatev1.StorageTier]
	storageBackendsDAO *dao.GenericDAO[*privatev1.StorageBackend]
}

func NewPrivateStorageTiersServer() *PrivateStorageTiersServerBuilder {
	return &PrivateStorageTiersServerBuilder{}
}

func (b *PrivateStorageTiersServerBuilder) SetLogger(value *slog.Logger) *PrivateStorageTiersServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateStorageTiersServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateStorageTiersServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateStorageTiersServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateStorageTiersServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateStorageTiersServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateStorageTiersServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *PrivateStorageTiersServerBuilder) SetStorageBackendsDAO(value *dao.GenericDAO[*privatev1.StorageBackend]) *PrivateStorageTiersServerBuilder {
	b.storageBackendsDAO = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateStorageTiersServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateStorageTiersServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateStorageTiersServerBuilder) Build() (result *PrivateStorageTiersServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.storageBackendsDAO == nil {
		err = errors.New("storage backends DAO is mandatory")
		return
	}

	generic, err := NewGenericServer[*privatev1.StorageTier]().
		SetLogger(b.logger).
		SetService(privatev1.StorageTiers_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		AddAllowedTenants(auth.SharedTenant).
		Build()
	if err != nil {
		return
	}

	result = &PrivateStorageTiersServer{
		logger:             b.logger,
		generic:            generic,
		storageBackendsDAO: b.storageBackendsDAO,
	}
	return
}

func (s *PrivateStorageTiersServer) List(ctx context.Context,
	request *privatev1.StorageTiersListRequest) (response *privatev1.StorageTiersListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateStorageTiersServer) Get(ctx context.Context,
	request *privatev1.StorageTiersGetRequest) (response *privatev1.StorageTiersGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

func (s *PrivateStorageTiersServer) Create(ctx context.Context,
	request *privatev1.StorageTiersCreateRequest) (response *privatev1.StorageTiersCreateResponse, err error) {
	err = s.validateStorageTierCreate(ctx, request.GetObject())
	if err != nil {
		return
	}

	st := request.GetObject()
	st.SetStatus(privatev1.StorageTierStatus_builder{
		State: privatev1.StorageTierState_STORAGE_TIER_STATE_ACTIVE,
	}.Build())

	// Set id from metadata.name (name-as-primary-key, aligns with InstanceType pattern):
	st.SetId(st.GetMetadata().GetName())

	// StorageTier is platform-scoped; force tenant to "shared" so all authenticated users can see it.
	if st.GetMetadata() == nil {
		st.SetMetadata(&privatev1.Metadata{})
	}
	st.GetMetadata().SetTenant(auth.SharedTenant)

	err = s.generic.Create(ctx, request, &response)
	return
}

func (s *PrivateStorageTiersServer) Update(ctx context.Context,
	request *privatev1.StorageTiersUpdateRequest) (response *privatev1.StorageTiersUpdateResponse, err error) {
	id := request.GetObject().GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}

	requested := request.GetObject()
	// An indexed mask can discard extra associations before candidate validation.
	if err := validateTierBackendLimit(len(requested.GetSpec().GetBackends())); err != nil {
		return nil, err
	}
	err = s.generic.UpdateWithValidation(ctx, request, &response, func(ctx context.Context, candidate, current *privatev1.StorageTier) error {
		name := requested.GetMetadata().GetName()
		if name != "" && name != current.GetMetadata().GetName() {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'metadata.name' is immutable and cannot be changed from '%s' to '%s'",
				current.GetMetadata().GetName(), name)
		}
		if mask := request.GetUpdateMask(); mask != nil {
			hasPaths := len(mask.GetPaths()) > 0
			writesBackends := hasPaths && updateIncludesField(mask, "spec.backends")
			if !writesBackends && len(requested.GetSpec().GetBackends()) > 0 {
				// Supplied references are checked even when the mask preserves the stored association.
				if _, err := s.lookupTierBackend(ctx, requested.GetSpec().GetBackends(), false); err != nil {
					return err
				}
			}
			writesProtocol := hasPaths && updateIncludesField(mask, "spec.protocol")
			if !writesBackends && !writesProtocol {
				return nil
			}
		}
		return s.validateBackends(ctx, candidate.GetSpec())
	})
	return
}

func (s *PrivateStorageTiersServer) Delete(ctx context.Context,
	request *privatev1.StorageTiersDeleteRequest) (response *privatev1.StorageTiersDeleteResponse, err error) {
	object, err := s.generic.deleteObject(ctx, request)
	if err != nil {
		return
	}
	response = &privatev1.StorageTiersDeleteResponse{Object: object}
	return
}

func (s *PrivateStorageTiersServer) Signal(ctx context.Context,
	request *privatev1.StorageTiersSignalRequest) (response *privatev1.StorageTiersSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}

func (s *PrivateStorageTiersServer) validateStorageTierCreate(ctx context.Context,
	st *privatev1.StorageTier) error {

	if st == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "storage tier is mandatory")
	}
	if st.GetMetadata() == nil || st.GetMetadata().GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'metadata.name' is required")
	}
	return s.validateBackends(ctx, st.GetSpec())
}

func (s *PrivateStorageTiersServer) validateBackends(ctx context.Context, spec *privatev1.StorageTierSpec) error {
	// Keep the backend's credential mode stable until the tier association is committed.
	b, err := s.lookupTierBackend(ctx, spec.GetBackends(), true)
	if err != nil {
		return err
	}
	if b.GetProvider() == "vast" {
		endpointOnlyOSACManaged := !b.GetCspManaged() && !b.HasCredentials()
		if spec.GetProtocol() == privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS && !endpointOnlyOSACManaged {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"VAST NFS tiers require an OSAC-managed backend without backend credentials")
		}
		if endpointOnlyOSACManaged && spec.GetProtocol() != privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"an OSAC-managed VAST backend without backend credentials supports only NFS tiers")
		}
	}
	return nil
}

func validateTierBackendLimit(count int) error {
	if count > 1 {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"only one backend association is supported in v0.1, but %d were provided", count)
	}
	return nil
}

func (s *PrivateStorageTiersServer) lookupTierBackend(ctx context.Context, backends []*privatev1.BackendAssociation, lock bool) (*privatev1.StorageBackendSpec, error) {
	if len(backends) == 0 {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.backends' is required and must not be empty")
	}
	if err := validateTierBackendLimit(len(backends)); err != nil {
		return nil, err
	}
	id := backends[0].GetBackendId()
	if id == "" {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'backends[].backend_id' is required")
	}
	backend, err := s.storageBackendsDAO.Get().SetId(id).SetShareLock(lock).Do(ctx)
	if err != nil {
		var notFoundErr *dao.ErrNotFound
		if errors.As(err, &notFoundErr) {
			return nil, grpcstatus.Errorf(grpccodes.NotFound, "storage backend with identifier '%s' not found", id)
		}
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to validate storage backend '%s'", id)
	}
	return backend.GetObject().GetSpec(), nil
}
