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
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	"github.com/osac-project/osac/fulfillment-service/internal/subscriptions"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// SubscriptionGitFinalizer keeps a deleted Subscription in PostgreSQL until
// its Git projection is removed and MaaS can revoke the associated API keys.
const SubscriptionGitFinalizer = subscriptions.GitFinalizer

type PrivateSubscriptionsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
}

var _ privatev1.SubscriptionsServer = (*PrivateSubscriptionsServer)(nil)

type PrivateSubscriptionsServer struct {
	privatev1.UnimplementedSubscriptionsServer
	generic *GenericServer[*privatev1.Subscription]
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
	return &PrivateSubscriptionsServer{generic: generic}, nil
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
	return response, nil
}

func (s *PrivateSubscriptionsServer) Create(ctx context.Context, request *privatev1.SubscriptionsCreateRequest) (*privatev1.SubscriptionsCreateResponse, error) {
	if !modelcatalog.ModelsGitProjectionEnabled() {
		return nil, status.Error(codes.FailedPrecondition, "AI Grid subscription catalog is not configured; set AI_GRID_GIT_URL")
	}
	// The system assigns the ID from metadata.name when the caller omits it.
	if object := request.GetObject(); object != nil && object.GetId() == "" {
		object.SetId(object.GetMetadata().GetName())
	}
	var response *privatev1.SubscriptionsCreateResponse
	err := s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(_ context.Context, _, candidate *privatev1.Subscription) error {
		if candidate.GetId() == "" || candidate.GetId() != candidate.GetMetadata().GetName() {
			return status.Error(codes.InvalidArgument, "id must match metadata.name")
		}
		metadata := candidate.GetMetadata()
		if !slices.Contains(metadata.GetFinalizers(), SubscriptionGitFinalizer) {
			metadata.SetFinalizers(append(metadata.GetFinalizers(), SubscriptionGitFinalizer))
		}
		candidate.SetStatus(&privatev1.SubscriptionStatus{Phase: subscriptions.PhasePending})
		return nil
	})
	return response, err
}

func (s *PrivateSubscriptionsServer) Update(ctx context.Context, request *privatev1.SubscriptionsUpdateRequest) (*privatev1.SubscriptionsUpdateResponse, error) {
	var response *privatev1.SubscriptionsUpdateResponse
	err := s.generic.Update(ctx, request, &response)
	return response, err
}

func (s *PrivateSubscriptionsServer) Delete(ctx context.Context, request *privatev1.SubscriptionsDeleteRequest) (*privatev1.SubscriptionsDeleteResponse, error) {
	if err := validateSubscriptionID(request.GetId()); err != nil {
		return nil, err
	}
	if request.GetResourceVersion() != 0 {
		// Keep the row lock through deletion so an update cannot land between
		// this check and the delete.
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
