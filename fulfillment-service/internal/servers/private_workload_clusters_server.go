/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateWorkloadClustersServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
}

type PrivateWorkloadClustersServer struct {
	privatev1.UnimplementedWorkloadClustersServer
	generic    *GenericServer[*privatev1.WorkloadCluster]
	hubsDAO    *dao.GenericDAO[*privatev1.Hub]
	secretsDAO *dao.GenericDAO[*privatev1.Secret]
}

var _ privatev1.WorkloadClustersServer = (*PrivateWorkloadClustersServer)(nil)

func NewPrivateWorkloadClustersServer() *PrivateWorkloadClustersServerBuilder {
	return &PrivateWorkloadClustersServerBuilder{}
}

func (b *PrivateWorkloadClustersServerBuilder) SetLogger(value *slog.Logger) *PrivateWorkloadClustersServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateWorkloadClustersServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateWorkloadClustersServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateWorkloadClustersServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateWorkloadClustersServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateWorkloadClustersServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateWorkloadClustersServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *PrivateWorkloadClustersServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateWorkloadClustersServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateWorkloadClustersServerBuilder) Build() (*PrivateWorkloadClustersServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	result := &PrivateWorkloadClustersServer{}
	var err error
	result.generic, err = NewGenericServer[*privatev1.WorkloadCluster]().
		SetLogger(b.logger).
		SetService(privatev1.WorkloadClusters_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		SetAllowedTenants(auth.SharedTenant).
		Build()
	if err != nil {
		return nil, err
	}
	result.hubsDAO, err = dao.NewGenericDAO[*privatev1.Hub]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	result.secretsDAO, err = dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(b.logger).SetTenancyLogic(b.tenancyLogic).SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *PrivateWorkloadClustersServer) List(ctx context.Context, request *privatev1.WorkloadClustersListRequest) (*privatev1.WorkloadClustersListResponse, error) {
	var response *privatev1.WorkloadClustersListResponse
	err := s.generic.List(ctx, request, &response)
	return response, err
}

func (s *PrivateWorkloadClustersServer) Get(ctx context.Context, request *privatev1.WorkloadClustersGetRequest) (*privatev1.WorkloadClustersGetResponse, error) {
	var response *privatev1.WorkloadClustersGetResponse
	err := s.generic.Get(ctx, request, &response)
	return response, err
}

func (s *PrivateWorkloadClustersServer) Create(ctx context.Context, request *privatev1.WorkloadClustersCreateRequest) (*privatev1.WorkloadClustersCreateResponse, error) {
	// WorkloadClusters are cloud-provider registrations in the shared tenant.
	// The generic server enforces that tenant; this supplies it when omitted.
	if metadata := request.GetObject().GetMetadata(); metadata != nil && metadata.GetTenant() == "" {
		metadata.SetTenant(auth.SharedTenant)
	}
	var response *privatev1.WorkloadClustersCreateResponse
	err := s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, _, candidate *privatev1.WorkloadCluster) error {
		defaultMaaSManualAcceptanceName(candidate)
		if err := validateMaaSWorkloadCluster(candidate); err != nil {
			return err
		}
		if err := s.resolveSpecReferences(ctx, candidate); err != nil {
			return err
		}
		initialStatus := initialWorkloadClusterStatus()
		if err := initializeMaaSSpokeStatus(ctx, candidate, initialStatus); err != nil {
			return err
		}
		candidate.SetStatus(initialStatus)
		return nil
	})
	return response, err
}

func (s *PrivateWorkloadClustersServer) Update(ctx context.Context, request *privatev1.WorkloadClustersUpdateRequest) (*privatev1.WorkloadClustersUpdateResponse, error) {
	var response *privatev1.WorkloadClustersUpdateResponse
	err := s.generic.UpdateWithValidation(ctx, request, &response, func(ctx context.Context, candidate, current *privatev1.WorkloadCluster) error {
		defaultMaaSManualAcceptanceName(candidate)
		if err := validateMaaSWorkloadCluster(candidate); err != nil {
			return err
		}
		if candidate.GetMetadata().GetName() != current.GetMetadata().GetName() ||
			candidate.GetMetadata().GetProject() != current.GetMetadata().GetProject() ||
			!sameWorkloadClusterReference(candidate.GetSpec().GetSourceHub(), current.GetSpec().GetSourceHub()) ||
			!sameWorkloadClusterReference(candidate.GetSpec().GetSecret(), current.GetSpec().GetSecret()) ||
			!sameWorkloadClusterTypes(candidate.GetSpec().GetClusterTypes(), current.GetSpec().GetClusterTypes()) ||
			!sameMaaSWorkloadClusterIdentity(candidate, current) {
			return status.Error(codes.InvalidArgument, "WorkloadCluster name, project, source hub, credential Secret, types, MaaS Hub reference, ManagedCluster name, and discovery mode are immutable")
		}
		identity := workloadClusterManagedClusterIdentity(current.GetStatus())
		supplied := workloadClusterManagedClusterIdentity(candidate.GetStatus())
		mask := request.GetUpdateMask()
		updatesStatus := mask == nil || (len(mask.GetPaths()) > 0 && updateIncludesField(mask, "status"))
		if !isMaaSObserver(ctx) {
			if len(mask.GetPaths()) > 0 && updateIncludesField(mask, "status") {
				return status.Error(codes.PermissionDenied, "only the MaaS observer can update WorkloadCluster status")
			}
			if identity == "" && supplied != "" {
				return status.Error(codes.PermissionDenied, "only the MaaS observer can bind a ManagedCluster identity")
			}
			// A full-object registration edit can carry an older observation.
			candidate.SetStatus(current.GetStatus())
		} else if current.GetSpec().HasMaasSpokeConfig() && updatesStatus {
			// MaaS observations describe the ManagedCluster and desired config at this registration version.
			metadata := request.GetObject().GetMetadata()
			if metadata == nil || metadata.GetVersion() != current.GetMetadata().GetVersion() {
				return status.Error(codes.Aborted, "spoke registration changed before status feedback; fetch it again")
			}
		}
		if identity != "" {
			if supplied != "" && supplied != identity {
				return status.Error(codes.InvalidArgument, "a bound ManagedCluster identity cannot change")
			}
			if !candidate.HasStatus() {
				candidate.SetStatus(current.GetStatus())
			} else {
				setWorkloadClusterManagedClusterIdentity(candidate.GetStatus(), identity)
			}
		}
		candidate.GetSpec().SetClusterTypes(current.GetSpec().GetClusterTypes())
		candidate.GetSpec().SetSourceHub(current.GetSpec().GetSourceHub())
		candidate.GetSpec().SetSecret(current.GetSpec().GetSecret())
		prepareMaaSSpokeUpdate(candidate, current)
		return nil
	})
	return response, err
}

func sameWorkloadClusterTypes(a, b []privatev1.ClusterType) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func sameWorkloadClusterReference(candidate, current interface {
	proto.Message
	GetId() string
	GetName() string
}) bool {
	currentValid, candidateValid := current.ProtoReflect().IsValid(), candidate.ProtoReflect().IsValid()
	if !currentValid || !candidateValid {
		return currentValid == candidateValid
	}
	if candidate.GetId() != "" && current.GetId() != "" && candidate.GetId() != current.GetId() {
		return false
	}
	if candidate.GetName() != "" && current.GetName() != "" && candidate.GetName() != current.GetName() {
		return false
	}
	return candidate.GetId() != "" && current.GetId() != "" ||
		candidate.GetName() != "" && current.GetName() != ""
}

func (s *PrivateWorkloadClustersServer) Delete(ctx context.Context, request *privatev1.WorkloadClustersDeleteRequest) (*privatev1.WorkloadClustersDeleteResponse, error) {
	return nil, status.Error(codes.PermissionDenied, "WorkloadCluster deletion is not permitted")
}

func (s *PrivateWorkloadClustersServer) Signal(ctx context.Context, request *privatev1.WorkloadClustersSignalRequest) (*privatev1.WorkloadClustersSignalResponse, error) {
	if request.GetObservedCatalog() != nil {
		if !isMaaSObserver(ctx) {
			return nil, status.Error(codes.PermissionDenied, "only the MaaS observer can update catalog Application observations")
		}
		if request.GetId() == "" {
			return nil, status.Error(codes.InvalidArgument, "identifier is mandatory")
		}
		object := privatev1.WorkloadCluster_builder{
			Id:       request.GetId(),
			Metadata: privatev1.Metadata_builder{Version: request.GetResourceVersion()}.Build(),
			Status: privatev1.WorkloadClusterStatus_builder{
				CatalogApplications: request.GetObservedCatalog(),
			}.Build(),
		}.Build()
		var updateResponse *privatev1.WorkloadClustersUpdateResponse
		if err := s.generic.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
			Object:     object,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.catalog_applications"}},
			Lock:       true,
		}.Build(), &updateResponse); err != nil {
			return nil, err
		}
	}
	var response *privatev1.WorkloadClustersSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}

func (s *PrivateWorkloadClustersServer) resolveSpecReferences(ctx context.Context, object *privatev1.WorkloadCluster) error {
	spec := object.GetSpec()
	sourceHub := spec.GetSourceHub()
	resolvedHub, err := resolveAndCanonicalizeReference(ctx, s.hubsDAO, object.GetMetadata(), sourceHub,
		"Hub in spec.source_hub", codes.InvalidArgument)
	if err != nil {
		return err
	}
	spec.SetSourceHub(privatev1.HubLocalReference_builder{Id: resolvedHub.GetId(), Name: resolvedHub.GetMetadata().GetName()}.Build())

	return s.resolveMaaSSpecReferences(ctx, object)
}

func initialWorkloadClusterStatus() *privatev1.WorkloadClusterStatus {
	transition := func() *timestamppb.Timestamp { return timestamppb.New(time.Now().UTC()) }
	conditions := []*privatev1.WorkloadClusterCondition{
		{Type: "Available", Status: "Unknown", Reason: "ObservationPending", Message: "No observation has completed.", LastTransitionTime: transition()},
		{Type: "Unreachable", Status: "Unknown", Reason: "ObservationPending", Message: "No observation has completed.", LastTransitionTime: transition()},
		{Type: "CapabilityMissing", Status: "Unknown", Reason: "NotEvaluated", Message: "Capability checks are not implemented.", LastTransitionTime: transition()},
	}
	return privatev1.WorkloadClusterStatus_builder{Conditions: conditions}.Build()
}
