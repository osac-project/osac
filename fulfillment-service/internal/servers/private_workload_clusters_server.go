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
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/util/validation"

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
	logger     *slog.Logger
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
	result := &PrivateWorkloadClustersServer{logger: b.logger}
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
	object := request.GetObject()
	if object == nil || object.GetSpec() == nil {
		return nil, status.Error(codes.InvalidArgument, "WorkloadCluster object and spec are required")
	}
	if metadata := object.GetMetadata(); metadata != nil && metadata.GetTenant() != "" && metadata.GetTenant() != auth.SharedTenant {
		return nil, status.Errorf(codes.InvalidArgument, "WorkloadClusters are registered in the %q tenant", auth.SharedTenant)
	}
	if object.GetMetadata() == nil {
		object.SetMetadata(privatev1.Metadata_builder{}.Build())
	}
	if err := validateMaaSWorkloadCluster(object); err != nil {
		return nil, err
	}
	if err := validateManagedClusterLabels(object.GetSpec().GetMaasSpokeConfig()); err != nil {
		return nil, err
	}
	if err := s.resolveSpecReferences(ctx, object); err != nil {
		return nil, err
	}
	object.GetMetadata().SetTenant(auth.SharedTenant)
	object.SetStatus(initialWorkloadClusterStatus(object.GetSpec().GetMaasSpokeConfig() != nil))
	var response *privatev1.WorkloadClustersCreateResponse
	err := s.generic.Create(ctx, request, &response)
	return response, err
}

func (s *PrivateWorkloadClustersServer) Update(ctx context.Context, request *privatev1.WorkloadClustersUpdateRequest) (*privatev1.WorkloadClustersUpdateResponse, error) {
	var response *privatev1.WorkloadClustersUpdateResponse
	err := s.generic.UpdateWithValidation(ctx, request, &response, func(ctx context.Context, candidate, current *privatev1.WorkloadCluster) error {
		candidateSpoke, currentSpoke := candidate.GetSpec().GetMaasSpokeConfig(), current.GetSpec().GetMaasSpokeConfig()
		if err := validateMaaSWorkloadCluster(candidate); err != nil {
			return err
		}
		if err := validateManagedClusterLabels(candidateSpoke); err != nil {
			return err
		}
		if !sameWorkloadClusterReference(candidate.GetSpec().GetSourceHub(), current.GetSpec().GetSourceHub()) ||
			!sameWorkloadClusterReference(candidate.GetSpec().GetSecret(), current.GetSpec().GetSecret()) ||
			!slices.Equal(candidate.GetSpec().GetClusterTypes(), current.GetSpec().GetClusterTypes()) ||
			!proto.Equal(candidate.GetSpec().GetMaasHubConfig(), current.GetSpec().GetMaasHubConfig()) ||
			!sameWorkloadClusterReference(candidateSpoke.GetMaasHub(), currentSpoke.GetMaasHub()) ||
			candidateSpoke.GetManagedClusterName() != currentSpoke.GetManagedClusterName() ||
			candidateSpoke.GetAutoDiscovered() != currentSpoke.GetAutoDiscovered() {
			return status.Error(codes.InvalidArgument, "WorkloadCluster source hub, credential Secret, types, MaaS Hub config, ManagedCluster reference, and discovery mode are immutable")
		}
		candidate.GetSpec().SetSourceHub(current.GetSpec().GetSourceHub())
		candidate.GetSpec().SetSecret(current.GetSpec().GetSecret())
		if candidateSpoke != nil {
			candidateSpoke.SetMaasHub(currentSpoke.GetMaasHub())
		}
		return nil
	})
	return response, err
}

func validateManagedClusterLabels(spoke *privatev1.MaasSpokeConfig) error {
	if spoke == nil {
		return nil
	}
	for key, value := range spoke.GetManagedClusterLabels() {
		if key == "ai-grid/role" {
			return status.Error(codes.InvalidArgument, `spec.maas_spoke_config.managed_cluster_labels must not set "ai-grid/role"; use spec.maas_spoke_config.role`)
		}
		if key != "location" && !strings.HasPrefix(key, "ai-grid/") {
			return status.Errorf(codes.InvalidArgument, "ManagedCluster label %q is not managed by MaaS WorkloadClusters; only ai-grid/* and location labels are supported", key)
		}
		if problems := validation.IsQualifiedName(key); len(problems) > 0 {
			return status.Errorf(codes.InvalidArgument, "invalid ManagedCluster label key %q: %s", key, strings.Join(problems, ", "))
		}
		if problems := validation.IsValidLabelValue(value); len(problems) > 0 {
			return status.Errorf(codes.InvalidArgument, "invalid value for ManagedCluster label %q: %s", key, strings.Join(problems, ", "))
		}
	}
	return nil
}

func validateMaaSWorkloadCluster(object *privatev1.WorkloadCluster) error {
	spec := object.GetSpec()
	hasHubType := slices.Contains(spec.GetClusterTypes(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB)
	hasSpokeType := slices.Contains(spec.GetClusterTypes(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE)
	if hasHubType && hasSpokeType {
		return status.Error(codes.InvalidArgument, "a WorkloadCluster cannot be both a MaaS Hub and a MaaS spoke")
	}
	if hasHubType != (spec.GetMaasHubConfig() != nil) {
		return status.Error(codes.InvalidArgument, "maas_hub_config is required exactly for the MaaS Hub type")
	}
	if hasSpokeType != (spec.GetMaasSpokeConfig() != nil) {
		return status.Error(codes.InvalidArgument, "maas_spoke_config is required exactly for the MaaS spoke type")
	}
	if hasHubType != (spec.GetSecret() != nil) {
		return status.Error(codes.InvalidArgument, "a Secret reference is required exactly for the MaaS Hub type")
	}
	if hasSpokeType {
		hub := spec.GetMaasSpokeConfig().GetMaasHub()
		if hub == nil || (hub.GetId() == "" && hub.GetName() == "") {
			return status.Error(codes.InvalidArgument, "a MaaS spoke must reference its MaaS Hub WorkloadCluster")
		}
	}
	return nil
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
	return nil, status.Error(codes.Unimplemented, "WorkloadCluster deletion is not implemented")
}

func (s *PrivateWorkloadClustersServer) Signal(ctx context.Context, request *privatev1.WorkloadClustersSignalRequest) (*privatev1.WorkloadClustersSignalResponse, error) {
	var response *privatev1.WorkloadClustersSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}

func (s *PrivateWorkloadClustersServer) resolveSpecReferences(ctx context.Context, object *privatev1.WorkloadCluster) error {
	spec := object.GetSpec()
	sourceHub := spec.GetSourceHub()
	resolvedHub, err := resolveResourceInScope(ctx, s.hubsDAO, referenceScope{tenant: auth.SharedTenant},
		sourceHub.GetId(), sourceHub.GetName(), "Hub", " in spec.source_hub", codes.InvalidArgument)
	if err != nil {
		return err
	}
	spec.SetSourceHub(privatev1.HubLocalReference_builder{Id: resolvedHub.GetId(), Name: resolvedHub.GetMetadata().GetName()}.Build())

	if slices.Contains(spec.GetClusterTypes(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB) {
		secret := spec.GetSecret()
		resolvedSecret, err := resolveSecretReferenceOfType(ctx, s.logger, s.secretsDAO, secret, "spec.secret", privatev1.SecretType_SECRET_TYPE_KUBECONFIG)
		if err != nil {
			return err
		}
		if resolvedSecret.Tenant != auth.SharedTenant {
			return status.Error(codes.InvalidArgument, "MaaS Hub credentials must reference a Secret in the shared tenant")
		}
		spec.SetSecret(privatev1.SecretLocalReference_builder{Id: resolvedSecret.ID, Name: resolvedSecret.Name}.Build())
	}
	if isWorkloadClusterType(spec, privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE) {
		return s.resolveMaaSHubReference(ctx, object)
	}
	return nil
}

func (s *PrivateWorkloadClustersServer) resolveMaaSHubReference(ctx context.Context, object *privatev1.WorkloadCluster) error {
	spoke := object.GetSpec().GetMaasSpokeConfig()
	if spoke == nil || spoke.GetMaasHub() == nil {
		return status.Error(codes.InvalidArgument, "spec.maas_spoke_config.maas_hub is required for a MaaS spoke")
	}
	reference := spoke.GetMaasHub()
	hub, err := resolveResourceInScope(ctx, s.generic.dao, referenceScope{tenant: auth.SharedTenant},
		reference.GetId(), reference.GetName(), "WorkloadCluster", " in spec.maas_spoke_config.maas_hub", codes.InvalidArgument)
	if err != nil {
		return err
	}
	if hub.GetId() == object.GetId() || !isWorkloadClusterType(hub.GetSpec(), privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB) {
		return status.Error(codes.InvalidArgument, "spec.maas_spoke_config.maas_hub must reference a MaaS Hub WorkloadCluster")
	}
	if hub.GetSpec().GetSourceHub().GetId() != object.GetSpec().GetSourceHub().GetId() {
		return status.Error(codes.InvalidArgument, "MaaS Hub and spoke must use the same spec.source_hub")
	}
	spoke.SetMaasHub(privatev1.WorkloadClusterLocalReference_builder{Id: hub.GetId(), Name: hub.GetMetadata().GetName()}.Build())
	return nil
}

func initialWorkloadClusterStatus(hasMaaSSpoke bool) *privatev1.WorkloadClusterStatus {
	transition := func() *timestamppb.Timestamp { return timestamppb.New(time.Now().UTC()) }
	conditions := []*privatev1.WorkloadClusterCondition{
		{Type: "Available", Status: "Unknown", Reason: "ObservationPending", Message: "No observation has completed.", LastTransitionTime: transition()},
		{Type: "Unreachable", Status: "Unknown", Reason: "ObservationPending", Message: "No observation has completed.", LastTransitionTime: transition()},
		{Type: "CapabilityMissing", Status: "Unknown", Reason: "NotEvaluated", Message: "Capability checks are not implemented.", LastTransitionTime: transition()},
	}
	if hasMaaSSpoke {
		conditions = append(conditions, &privatev1.WorkloadClusterCondition{
			Type: "LabelsReconciled", Status: "Unknown", Reason: "ObservationPending",
			Message: "ManagedCluster label reconciliation has not completed.", LastTransitionTime: transition(),
		})
	}
	return privatev1.WorkloadClusterStatus_builder{Conditions: conditions}.Build()
}

func isWorkloadClusterType(object *privatev1.WorkloadClusterSpec, wanted privatev1.ClusterType) bool {
	return object != nil && slices.Contains(object.GetClusterTypes(), wanted)
}
