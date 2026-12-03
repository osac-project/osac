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

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateModelsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
}

var _ privatev1.ModelsServer = (*PrivateModelsServer)(nil)

type PrivateModelsServer struct {
	privatev1.UnimplementedModelsServer
	generic             *GenericServer[*privatev1.Model]
	subscriptionsServer privatev1.SubscriptionsServer
}

func NewPrivateModelsServer() *PrivateModelsServerBuilder {
	return &PrivateModelsServerBuilder{}
}

func (b *PrivateModelsServerBuilder) SetLogger(value *slog.Logger) *PrivateModelsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateModelsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateModelsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateModelsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateModelsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateModelsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateModelsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *PrivateModelsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateModelsServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateModelsServerBuilder) Build() (*PrivateModelsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}

	generic, err := NewGenericServer[*privatev1.Model]().
		SetLogger(b.logger).
		SetService(privatev1.Models_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		SetAllowedTenants(auth.SharedTenant).
		Build()
	if err != nil {
		return nil, err
	}
	return &PrivateModelsServer{generic: generic}, nil
}

func (s *PrivateModelsServer) List(ctx context.Context, request *privatev1.ModelsListRequest) (*privatev1.ModelsListResponse, error) {
	var response *privatev1.ModelsListResponse
	err := s.generic.List(ctx, request, &response)
	return response, err
}

func (s *PrivateModelsServer) Get(ctx context.Context, request *privatev1.ModelsGetRequest) (*privatev1.ModelsGetResponse, error) {
	var response *privatev1.ModelsGetResponse
	err := s.generic.Get(ctx, request, &response)
	return response, err
}

func (s *PrivateModelsServer) Create(ctx context.Context, request *privatev1.ModelsCreateRequest) (*privatev1.ModelsCreateResponse, error) {
	var response *privatev1.ModelsCreateResponse
	err := s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(_ context.Context, _, candidate *privatev1.Model) error {
		if candidate.GetId() == "" || candidate.GetId() != candidate.GetMetadata().GetName() {
			return invalidModelIdentityError()
		}
		metadata := candidate.GetMetadata()
		if !slices.Contains(metadata.GetFinalizers(), ModelGitFinalizer) {
			metadata.SetFinalizers(append(metadata.GetFinalizers(), ModelGitFinalizer))
		}
		candidate.SetStatus(&privatev1.ModelStatus{Phase: privatev1.ModelPhase_MODEL_PHASE_PENDING})
		return nil
	})
	return response, err
}

func (s *PrivateModelsServer) Update(ctx context.Context, request *privatev1.ModelsUpdateRequest) (*privatev1.ModelsUpdateResponse, error) {
	var response *privatev1.ModelsUpdateResponse
	err := s.generic.Update(ctx, request, &response)
	return response, err
}

func (s *PrivateModelsServer) Delete(ctx context.Context, request *privatev1.ModelsDeleteRequest) (*privatev1.ModelsDeleteResponse, error) {
	if s.subscriptionsServer != nil {
		// Hold the model row lock while checking subscriptions and marking the
		// model for deletion. Subscription create/update takes a shared lock on
		// this same row while validating references.
		if _, err := s.getModelWithRowLock(ctx, request.GetId(), true); err != nil {
			return nil, err
		}
		if err := s.ensureModelNotSubscribed(ctx, request.GetId()); err != nil {
			return nil, err
		}
	}
	var response *privatev1.ModelsDeleteResponse
	err := s.generic.Delete(ctx, request, &response)
	return response, err
}

// getModelForSubscriptionReference reads and share-locks a model row for the
// duration of the caller's transaction. This prevents model deletion from
// passing its subscription check while a new reference is being created.
func (s *PrivateModelsServer) getModelForSubscriptionReference(ctx context.Context, id string) (*privatev1.Model, error) {
	return s.getModelWithRowLock(ctx, id, false)
}

func (s *PrivateModelsServer) getModelWithRowLock(ctx context.Context, id string, exclusive bool) (*privatev1.Model, error) {
	request := s.generic.dao.Get().SetId(id)
	if exclusive {
		request.SetLock(true)
	} else {
		request.SetShareLock(true)
	}
	response, err := request.Do(ctx)
	if err != nil {
		return nil, ConvertDAOErrorToGRPC(err, "get", id)
	}
	return response.GetObject(), nil
}

// SetSubscriptionsServer installs the private Subscription API used to protect
// models that are still referenced by an entitlement. Registration completes
// before the gRPC server begins serving requests.
func (s *PrivateModelsServer) SetSubscriptionsServer(value privatev1.SubscriptionsServer) {
	s.subscriptionsServer = value
}

func (s *PrivateModelsServer) ensureModelNotSubscribed(ctx context.Context, modelID string) error {
	const pageSize int32 = 100
	for offset := int32(0); ; offset += pageSize {
		response, err := s.subscriptionsServer.List(ctx, privatev1.SubscriptionsListRequest_builder{
			Offset: proto.Int32(offset), Limit: proto.Int32(pageSize),
		}.Build())
		if err != nil {
			return err
		}
		for _, subscription := range response.GetItems() {
			for _, ref := range subscription.GetSpec().GetModelRefs() {
				if ref.GetName() == modelID && (ref.GetNamespace() == "" || ref.GetNamespace() == defaultSubscriptionNamespace) {
					return status.Errorf(codes.FailedPrecondition, "Model %q is referenced by Subscription %q", modelID, subscription.GetId())
				}
			}
		}
		if len(response.GetItems()) < int(pageSize) || offset+pageSize >= response.GetTotal() {
			return nil
		}
	}
}

func (s *PrivateModelsServer) Signal(ctx context.Context, request *privatev1.ModelsSignalRequest) (*privatev1.ModelsSignalResponse, error) {
	var response *privatev1.ModelsSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}

func invalidModelIdentityError() error {
	return status.Error(codes.InvalidArgument, "id must match metadata.name")
}
