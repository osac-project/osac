/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// SubscriptionGitFinalizer keeps a deleted Subscription in PostgreSQL until
// its Git projection is removed and MaaS can revoke the associated API keys.
const SubscriptionGitFinalizer = "maas.osac.io/subscription-git"

type PrivateSubscriptionsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
	modelsServer      subscriptionModelsServer
	namespace         string
}

var _ privatev1.SubscriptionsServer = (*PrivateSubscriptionsServer)(nil)

type PrivateSubscriptionsServer struct {
	privatev1.UnimplementedSubscriptionsServer
	generic      *GenericServer[*privatev1.Subscription]
	modelsServer subscriptionModelsServer
	publicMapper *GenericMapper[*privatev1.Subscription, *publicv1.Subscription]
	namespace    string
}

func NewPrivateSubscriptionsServer() *PrivateSubscriptionsServerBuilder {
	return &PrivateSubscriptionsServerBuilder{}
}

func (b *PrivateSubscriptionsServerBuilder) SetLogger(value *slog.Logger) *PrivateSubscriptionsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateSubscriptionsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateSubscriptionsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateSubscriptionsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateSubscriptionsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateSubscriptionsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateSubscriptionsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *PrivateSubscriptionsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateSubscriptionsServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateSubscriptionsServerBuilder) SetModelsServer(value subscriptionModelsServer) *PrivateSubscriptionsServerBuilder {
	b.modelsServer = value
	return b
}

func (b *PrivateSubscriptionsServerBuilder) SetNamespace(value string) *PrivateSubscriptionsServerBuilder {
	b.namespace = value
	return b
}

func (b *PrivateSubscriptionsServerBuilder) Build() (*PrivateSubscriptionsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	filterDesc := b.filterDesc
	if filterDesc == nil {
		filterDesc = (*publicv1.Subscription)(nil).ProtoReflect().Descriptor()
	}
	generic, err := NewGenericServer[*privatev1.Subscription]().
		SetLogger(b.logger).
		SetService(privatev1.Subscriptions_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(filterDesc).
		SetAllowedTenants(auth.SharedTenant).
		Build()
	if err != nil {
		return nil, err
	}
	publicMapper, err := NewGenericMapper[*privatev1.Subscription, *publicv1.Subscription]().
		SetLogger(b.logger).
		SetStrict(false).
		Build()
	if err != nil {
		return nil, err
	}
	namespace := b.namespace
	if namespace == "" {
		namespace = envOrDefault("AI_GRID_SUBSCRIPTION_NAMESPACE", defaultSubscriptionNamespace)
	}
	return &PrivateSubscriptionsServer{
		generic: generic, modelsServer: b.modelsServer, publicMapper: publicMapper, namespace: namespace,
	}, nil
}

func (s *PrivateSubscriptionsServer) List(ctx context.Context, request *privatev1.SubscriptionsListRequest) (*privatev1.SubscriptionsListResponse, error) {
	var response *privatev1.SubscriptionsListResponse
	err := s.generic.List(ctx, request, &response)
	return response, err
}

func (s *PrivateSubscriptionsServer) Get(ctx context.Context, request *privatev1.SubscriptionsGetRequest) (*privatev1.SubscriptionsGetResponse, error) {
	if err := validateSubscriptionID(request.GetId()); err != nil {
		return nil, err
	}
	var response *privatev1.SubscriptionsGetResponse
	if err := s.generic.Get(ctx, request, &response); err != nil {
		return nil, err
	}
	if statusValue := response.GetObject().GetStatus(); statusValue != nil {
		response.SetAuthPolicies(statusValue.GetAuthPolicies())
		response.SetModelRegistrations(statusValue.GetModelRegistrations())
	}
	return response, nil
}

func (s *PrivateSubscriptionsServer) Create(ctx context.Context, request *privatev1.SubscriptionsCreateRequest) (*privatev1.SubscriptionsCreateResponse, error) {
	if !ModelsGitProjectionEnabled() {
		return nil, status.Error(codes.FailedPrecondition, "AI Grid subscription catalog is not configured; set AI_GRID_GIT_URL")
	}
	var response *privatev1.SubscriptionsCreateResponse
	err := s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, _, candidate *privatev1.Subscription) error {
		if candidate.GetId() == "" || candidate.GetId() != candidate.GetMetadata().GetName() {
			return status.Error(codes.InvalidArgument, "id must match metadata.name")
		}
		if err := s.validateDesiredSubscription(ctx, nil, candidate); err != nil {
			return err
		}
		metadata := candidate.GetMetadata()
		if !slices.Contains(metadata.GetFinalizers(), SubscriptionGitFinalizer) {
			metadata.SetFinalizers(append(metadata.GetFinalizers(), SubscriptionGitFinalizer))
		}
		candidate.SetStatus(&privatev1.SubscriptionStatus{Phase: "Pending"})
		return nil
	})
	return response, err
}

func (s *PrivateSubscriptionsServer) Update(ctx context.Context, request *privatev1.SubscriptionsUpdateRequest) (*privatev1.SubscriptionsUpdateResponse, error) {
	var response *privatev1.SubscriptionsUpdateResponse
	err := s.generic.UpdateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, current, candidate *privatev1.Subscription) error {
		return s.validateDesiredSubscription(ctx, current, candidate)
	})
	return response, err
}

// validateDesiredSubscription validates only desired-spec writes. The generic
// update callback sees the stored object and merged candidate under the row
// lock, so status and finalizer updates remain available for older rows.
func (s *PrivateSubscriptionsServer) validateDesiredSubscription(ctx context.Context, current, candidate *privatev1.Subscription) error {
	if current != nil && proto.Equal(current.GetSpec(), candidate.GetSpec()) {
		return nil
	}
	publicCandidate := &publicv1.Subscription{}
	if err := s.publicMapper.Copy(ctx, candidate, publicCandidate); err != nil {
		return status.Errorf(codes.Internal, "map Subscription for desired-spec validation: %v", err)
	}
	if err := validateSubscriptionSpec(publicCandidate.GetSpec()); err != nil {
		return err
	}
	if _, err := qualifiedSubscriptionGroups(publicCandidate.GetSpec()); err != nil {
		return err
	}
	if current != nil {
		oldOrganization := current.GetSpec().GetOrganization().GetId()
		newOrganization := candidate.GetSpec().GetOrganization().GetId()
		if oldOrganization != "" && oldOrganization != newOrganization {
			return status.Error(codes.InvalidArgument, "spec.organization.id is immutable")
		}
	}
	return s.lockSubscriptionModelReferences(ctx, publicCandidate)
}

func (s *PrivateSubscriptionsServer) lockSubscriptionModelReferences(ctx context.Context, subscription *publicv1.Subscription) error {
	modelIDs := make([]string, 0, len(subscription.GetSpec().GetModelRefs()))
	for _, ref := range subscription.GetSpec().GetModelRefs() {
		if ref.GetNamespace() != "" && ref.GetNamespace() != s.namespace {
			continue
		}
		modelIDs = append(modelIDs, ref.GetName())
	}
	slices.Sort(modelIDs)
	modelIDs = slices.Compact(modelIDs)
	if len(modelIDs) == 0 {
		return nil
	}
	if s.modelsServer == nil {
		return status.Error(codes.FailedPrecondition, "Model reference validation is not configured")
	}
	for _, id := range modelIDs {
		model, err := s.modelsServer.getModelForSubscriptionReference(ctx, id)
		if status.Code(err) == codes.NotFound {
			return status.Errorf(codes.FailedPrecondition, "spec.model_refs: Model %q does not exist", id)
		}
		if err != nil {
			return err
		}
		if model == nil {
			return status.Errorf(codes.Internal, "Model lookup for %q returned no object", id)
		}
		if model.GetMetadata().GetDeletionTimestamp() != nil {
			return status.Errorf(codes.FailedPrecondition, "spec.model_refs: Model %q is being deleted", id)
		}
	}
	return nil
}

func (s *PrivateSubscriptionsServer) Delete(ctx context.Context, request *privatev1.SubscriptionsDeleteRequest) (*privatev1.SubscriptionsDeleteResponse, error) {
	if err := validateSubscriptionID(request.GetId()); err != nil {
		return nil, err
	}
	if request.GetResourceVersion() != 0 {
		// Keep the row lock through deletion so an update cannot land between this check and Delete.
		current, err := s.generic.dao.Get().SetId(request.GetId()).SetLock(true).Do(ctx)
		if err != nil {
			return nil, ConvertDAOErrorToGRPC(err, "get", request.GetId())
		}
		if request.GetResourceVersion() != current.GetObject().GetMetadata().GetVersion() {
			return nil, status.Errorf(codes.Aborted, "Subscription %q has changed; fetch the latest version and retry", request.GetId())
		}
	}
	var response *privatev1.SubscriptionsDeleteResponse
	err := s.generic.Delete(ctx, request, &response)
	return response, err
}

func (s *PrivateSubscriptionsServer) Signal(ctx context.Context, request *privatev1.SubscriptionsSignalRequest) (*privatev1.SubscriptionsSignalResponse, error) {
	if request.GetObservedStatus() != nil {
		if request.GetId() == "" {
			return nil, status.Error(codes.InvalidArgument, "identifier is mandatory")
		}
		object := privatev1.Subscription_builder{
			Id: request.GetId(),
			Metadata: privatev1.Metadata_builder{
				Version: request.GetResourceVersion(),
			}.Build(),
			Status: request.GetObservedStatus(),
		}.Build()
		var updateResponse *privatev1.SubscriptionsUpdateResponse
		if err := s.generic.Update(ctx, privatev1.SubscriptionsUpdateRequest_builder{
			Object:     object,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status"}},
			Lock:       true,
		}.Build(), &updateResponse); err != nil {
			return nil, err
		}
	}
	var response *privatev1.SubscriptionsSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}
