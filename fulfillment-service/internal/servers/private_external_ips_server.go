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
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var validExternalIPTransitions = map[privatev1.ExternalIPState][]privatev1.ExternalIPState{
	privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING:   {privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED, privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING},
	privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED: {privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED, privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING},
	privatev1.ExternalIPState_EXTERNAL_IP_STATE_FAILED:    {privatev1.ExternalIPState_EXTERNAL_IP_STATE_ALLOCATED, privatev1.ExternalIPState_EXTERNAL_IP_STATE_DELETING},
}

type PrivateExternalIPsServerBuilder struct {
	logger             *slog.Logger
	attributionLogic   auth.AttributionLogic
	tenancyLogic       auth.TenancyLogic
	metricsRegisterer  prometheus.Registerer
	filterDesc         protoreflect.MessageDescriptor
	networkingSettings *NetworkingSettings
}

var _ privatev1.ExternalIPsServer = (*PrivateExternalIPsServer)(nil)

type PrivateExternalIPsServer struct {
	privatev1.UnimplementedExternalIPsServer

	logger            *slog.Logger
	tenancyLogic      auth.TenancyLogic
	generic           *GenericServer[*privatev1.ExternalIP]
	externalIPPoolDao *dao.GenericDAO[*privatev1.ExternalIPPool]
	lifecycle         *externalIPLifecycle
	settings          NetworkingSettings
}

func NewPrivateExternalIPsServer() *PrivateExternalIPsServerBuilder {
	return &PrivateExternalIPsServerBuilder{}
}

func (b *PrivateExternalIPsServerBuilder) SetLogger(value *slog.Logger) *PrivateExternalIPsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateExternalIPsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateExternalIPsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateExternalIPsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateExternalIPsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateExternalIPsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateExternalIPsServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateExternalIPsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateExternalIPsServerBuilder {
	b.filterDesc = value
	return b
}

// SetNetworkingSettings sets the networking installation settings. This is optional; the default is
// DefaultNetworkingSettings.
func (b *PrivateExternalIPsServerBuilder) SetNetworkingSettings(value NetworkingSettings) *PrivateExternalIPsServerBuilder {
	b.networkingSettings = &value
	return b
}

func (b *PrivateExternalIPsServerBuilder) Build() (result *PrivateExternalIPsServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.attributionLogic == nil {
		err = errors.New("attribution logic is mandatory")
		return
	}

	externalIPPoolDaoBuilder := dao.NewGenericDAO[*privatev1.ExternalIPPool]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		AddLocalVariable("actor", eventActorFromContext)
	externalIPPoolDao, err := externalIPPoolDaoBuilder.Build()
	if err != nil {
		return
	}

	externalIPAttachmentDao, err := dao.NewGenericDAO[*privatev1.ExternalIPAttachment]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	natGatewayDao, err := dao.NewGenericDAO[*privatev1.NATGateway]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	computeInstanceDao, err := dao.NewGenericDAO[*privatev1.ComputeInstance]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	clusterDao, err := dao.NewGenericDAO[*privatev1.Cluster]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	bareMetalInstanceDao, err := dao.NewGenericDAO[*privatev1.BareMetalInstance]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	virtualNetworkDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	generic, err := NewGenericServer[*privatev1.ExternalIP]().
		SetLogger(b.logger).
		SetService(privatev1.ExternalIPs_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		Build()
	if err != nil {
		return
	}

	result = &PrivateExternalIPsServer{
		logger:            b.logger,
		tenancyLogic:      b.tenancyLogic,
		generic:           generic,
		externalIPPoolDao: externalIPPoolDao,
		settings:          resolveNetworkingSettings(b.networkingSettings),
	}
	result.lifecycle = newExternalIPLifecycle(
		b.logger,
		generic.dao,
		externalIPAttachmentDao,
		natGatewayDao,
		externalIPPoolDao,
		computeInstanceDao,
		clusterDao,
		bareMetalInstanceDao,
		virtualNetworkDao,
	)
	return
}

func (s *PrivateExternalIPsServer) List(ctx context.Context,
	request *privatev1.ExternalIPsListRequest) (response *privatev1.ExternalIPsListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateExternalIPsServer) Get(ctx context.Context,
	request *privatev1.ExternalIPsGetRequest) (response *privatev1.ExternalIPsGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

// automaticExternalIPPrefix is the reserved name prefix of automatic ExternalIPs.
const automaticExternalIPPrefix = "auto-eip-"

func (s *PrivateExternalIPsServer) Create(ctx context.Context,
	request *privatev1.ExternalIPsCreateRequest) (response *privatev1.ExternalIPsCreateResponse, err error) {
	externalIP := request.GetObject()
	if err = rejectOutputStatusOnCreate(externalIP != nil && externalIP.HasStatus()); err != nil {
		return
	}
	if !s.settings.ProvisioningEnabled {
		err = grpcstatus.Error(grpccodes.FailedPrecondition, "provider networking is disabled")
		return
	}
	err = s.validateExternalIP(ctx, externalIP)
	if err != nil {
		return
	}
	var poolID string
	err = s.generic.CreateWithCandidatePreparation(ctx, request, &response,
		func(ctx context.Context, _, candidate *privatev1.ExternalIP) error {
			if err := lockTenantForCreate(ctx, candidate.GetMetadata().GetTenant()); err != nil {
				return err
			}
			if err := validateReservedCreate(ctx, candidate.GetMetadata(), automaticExternalIPPrefix); err != nil {
				return err
			}
			poolKey := refKey(candidate.GetSpec().GetPool())
			pool, err := s.validatePoolReference(ctx, poolKey)
			if err != nil {
				return err
			}
			if err = validateTenantOrShared(candidate.GetMetadata().GetTenant(), pool, "ExternalIPPool", poolKey,
				auth.SharedTenant); err != nil {
				return err
			}
			poolID = pool.GetId()
			candidate.SetStatus(privatev1.ExternalIPStatus_builder{
				State: privatev1.ExternalIPState_EXTERNAL_IP_STATE_PENDING,
			}.Build())
			return nil
		})
	if err != nil || isDryRun(ctx) {
		return
	}
	err = s.updatePoolCapacity(ctx, poolID, 1)
	return
}

// Update writes status only. The state follows the allowed transitions, and fields that the fulfillment service owns
// (pool, attached, attribution) can't be written.
func (s *PrivateExternalIPsServer) Update(ctx context.Context,
	request *privatev1.ExternalIPsUpdateRequest) (response *privatev1.ExternalIPsUpdateResponse, err error) {
	id := request.GetObject().GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}
	mask := request.GetUpdateMask()
	if err = validatePrivateLifecycleUpdateMask(mask,
		[]string{"status.state", "status.message", "status.address", "status.hub", "status.state_transition_time"},
		[]string{"status.pool", "status.attached", "status.attribution", "status.attachment_transition_time"}); err != nil {
		return
	}
	err = s.generic.UpdateWithCandidatePreparation(ctx, request, &response,
		func(_ context.Context, current, candidate *privatev1.ExternalIP) error {
			if err := validateNetworkingStatusOnlyUpdate("ExternalIP", current, candidate); err != nil {
				return err
			}
			newState := candidate.GetStatus().GetState()
			existingState := current.GetStatus().GetState()
			if newState != existingState {
				return validateExternalIPStateTransition(existingState, newState)
			}
			return nil
		})
	return
}

func (s *PrivateExternalIPsServer) Delete(ctx context.Context,
	request *privatev1.ExternalIPsDeleteRequest) (response *privatev1.ExternalIPsDeleteResponse, err error) {
	id := request.GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}

	getResponse, err := s.lifecycle.externalIPDao.Get().SetId(id).SetLock(true).Do(ctx)
	if err != nil {
		err = translateLifecycleError(err)
		return
	}
	existingExternalIP := getResponse.GetObject()
	if deleteAlreadyAccepted(existingExternalIP.GetMetadata()) {
		response = &privatev1.ExternalIPsDeleteResponse{Object: existingExternalIP}
		return
	}
	if isAutomatic(existingExternalIP.GetMetadata()) && !auth.IsControllerServiceAccount(ctx) {
		err = grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"cannot delete automatic ExternalIP '%s': it is deleted with its workload", id)
		return
	}
	if err = validateNotDefault(ctx, existingExternalIP.GetMetadata().GetLabels(), "external IP"); err != nil {
		return
	}
	deletedExternalIP, lifecycleErr := s.lifecycle.deleteExternalIP(ctx, id)
	err = translateLifecycleError(lifecycleErr)
	if err == nil {
		response = &privatev1.ExternalIPsDeleteResponse{Object: deletedExternalIP}
	}
	return
}

func (s *PrivateExternalIPsServer) Signal(ctx context.Context,
	request *privatev1.ExternalIPsSignalRequest) (response *privatev1.ExternalIPsSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}

func (s *PrivateExternalIPsServer) validateExternalIP(ctx context.Context,
	externalIP *privatev1.ExternalIP) error {
	if externalIP == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "external IP is mandatory")
	}
	spec := externalIP.GetSpec()
	if spec == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "external IP spec is mandatory")
	}
	if spec.GetPool() == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.pool' is required")
	}
	return nil
}

func (s *PrivateExternalIPsServer) validatePoolReference(ctx context.Context, poolID string) (*privatev1.ExternalIPPool, error) {
	getResponse, err := s.externalIPPoolDao.Get().
		SetId(poolID).
		SetLock(true).
		Do(ctx)
	if err != nil {
		var notFoundErr *dao.ErrNotFound
		if errors.As(err, &notFoundErr) {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
				"pool '%s' does not exist", poolID)
		}
		s.logger.ErrorContext(ctx, "Failed to query ExternalIPPool",
			slog.String("pool_id", poolID),
			slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to validate pool")
	}

	pool := getResponse.GetObject()
	if pool.GetMetadata().HasDeletionTimestamp() {
		return nil, grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"pool '%s' is being deleted", poolID)
	}

	if pool.GetStatus().GetState() != privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY {
		return nil, grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"pool '%s' is not in READY state (current state: %s)",
			poolID, pool.GetStatus().GetState().String())
	}

	if pool.GetStatus().GetAvailable() <= 0 {
		return nil, grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"pool '%s' has no available capacity", poolID)
	}

	return pool, nil
}

func (s *PrivateExternalIPsServer) updatePoolCapacity(ctx context.Context, poolID string, delta int64) error {
	// The pool was validated as the allocation target and is locked; the capacity write is server-side
	// bookkeeping of a validated reference, not a user-directed write of the shared pool.
	ctx = auth.ContextForValidatedReference(ctx)
	poolResponse, err := s.externalIPPoolDao.Get().
		SetId(poolID).
		SetLock(true).
		Do(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to get pool for capacity update",
			slog.String("pool_id", poolID),
			slog.Any("error", err))
		return grpcstatus.Errorf(grpccodes.Internal, "failed to update pool capacity")
	}

	pool := poolResponse.GetObject()
	newAllocated := pool.GetStatus().GetAllocated() + delta
	newAvailable := pool.GetStatus().GetAvailable() - delta
	if newAvailable < 0 {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"pool '%s' has no available capacity", poolID)
	}
	if newAllocated < 0 {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"pool '%s' capacity inconsistency: allocated would become %d (available: %d)",
			poolID, newAllocated, newAvailable)
	}
	pool.GetStatus().SetAllocated(newAllocated)
	pool.GetStatus().SetAvailable(newAvailable)

	_, err = s.externalIPPoolDao.Update().
		SetObject(pool).
		Do(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to update pool capacity",
			slog.String("pool_id", poolID),
			slog.Any("error", err))
		var conflictErr *dao.ErrConflict
		if errors.As(err, &conflictErr) {
			return grpcstatus.Errorf(grpccodes.Aborted, "%s", conflictErr.Error())
		}
		return grpcstatus.Errorf(grpccodes.Internal, "failed to update pool capacity")
	}

	return nil
}

func validateExternalIPStateTransition(from, to privatev1.ExternalIPState) error {
	allowed, exists := validExternalIPTransitions[from]
	if !exists || !slices.Contains(allowed, to) {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"invalid state transition from %s to %s", from.String(), to.String())
	}

	return nil
}
