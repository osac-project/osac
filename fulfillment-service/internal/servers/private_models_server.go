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
	"math"
	"slices"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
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
	generic               *GenericServer[*privatev1.Model]
	subscriptionsServer   privatev1.SubscriptionsServer
	subscriptionNamespace string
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
	return &PrivateModelsServer{
		generic:               generic,
		subscriptionNamespace: envOrDefault("AI_GRID_SUBSCRIPTION_NAMESPACE", defaultSubscriptionNamespace),
	}, nil
}

func (s *PrivateModelsServer) List(ctx context.Context, request *privatev1.ModelsListRequest) (*privatev1.ModelsListResponse, error) {
	if request.GetOffset() < 0 {
		return nil, status.Error(codes.InvalidArgument, "offset must be non-negative")
	}
	if request.HasLimit() && request.GetLimit() < 0 {
		return nil, status.Error(codes.InvalidArgument, "limit must be non-negative")
	}
	order := strings.TrimSpace(request.GetOrder())
	if order != "" && order != "id" && order != "-id" && order != "metadata.name" && order != "-metadata.name" {
		return nil, status.Errorf(codes.InvalidArgument, "order %q is not supported; allowed values: id, -id, metadata.name, -metadata.name", order)
	}
	const pageSize int32 = 100
	var items []*privatev1.Model
	var total int32
	for offset := int32(0); ; offset += pageSize {
		pageRequest := privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(offset), Limit: proto.Int32(pageSize), Filter: proto.String(request.GetFilter()),
		}.Build()
		var page *privatev1.ModelsListResponse
		if err := s.generic.List(ctx, pageRequest, &page); err != nil {
			return nil, err
		}
		if offset == 0 {
			total = page.GetTotal()
		}
		items = append(items, page.GetItems()...)
		if len(page.GetItems()) < int(pageSize) || int64(len(items)) >= int64(total) {
			break
		}
		if offset > math.MaxInt32-pageSize {
			return nil, status.Error(codes.ResourceExhausted, "model collection is too large to paginate")
		}
	}
	slices.SortFunc(items, func(a, b *privatev1.Model) int {
		if a.GetId() < b.GetId() {
			return -1
		}
		if a.GetId() > b.GetId() {
			return 1
		}
		return 0
	})
	if strings.HasPrefix(order, "-") {
		slices.Reverse(items)
	}
	start := min(int(request.GetOffset()), len(items))
	end := len(items)
	if request.HasLimit() {
		end = min(start+int(request.GetLimit()), len(items))
	}
	size, ok := int32FromInt64(int64(end - start))
	if !ok {
		return nil, status.Error(codes.ResourceExhausted, "model page is too large for an int32 response")
	}
	return privatev1.ModelsListResponse_builder{
		Size: size, Total: total, Items: items[start:end],
	}.Build(), nil
}

func (s *PrivateModelsServer) Get(ctx context.Context, request *privatev1.ModelsGetRequest) (*privatev1.ModelsGetResponse, error) {
	var response *privatev1.ModelsGetResponse
	err := s.generic.Get(ctx, request, &response)
	return response, err
}

func (s *PrivateModelsServer) Create(ctx context.Context, request *privatev1.ModelsCreateRequest) (*privatev1.ModelsCreateResponse, error) {
	if !ModelsGitProjectionEnabled() {
		return nil, status.Error(codes.FailedPrecondition, "AI Grid model catalog is not configured; set AI_GRID_GIT_URL")
	}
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
	if request.HasUpdateMask() && len(request.GetUpdateMask().GetPaths()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "update_mask must contain at least one path")
	}
	var response *privatev1.ModelsUpdateResponse
	err := s.generic.Update(ctx, request, &response)
	return response, err
}

func (s *PrivateModelsServer) Delete(ctx context.Context, request *privatev1.ModelsDeleteRequest) (*privatev1.ModelsDeleteResponse, error) {
	if s.subscriptionsServer != nil || request.GetResourceVersion() != 0 {
		// Hold the model row lock while checking subscriptions and marking the
		// model for deletion. Subscription create/update takes a shared lock on
		// this same row while validating references.
		model, err := s.getModelWithRowLock(ctx, request.GetId(), true)
		if err != nil {
			return nil, err
		}
		if request.GetResourceVersion() != 0 && model.GetMetadata().GetVersion() != request.GetResourceVersion() {
			return nil, status.Error(codes.Aborted, "model has changed; fetch the latest version and retry")
		}
		if s.subscriptionsServer != nil {
			if err := s.ensureModelNotSubscribed(ctx, request.GetId()); err != nil {
				return nil, err
			}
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

func (s *PrivateModelsServer) ensureModelNotSubscribed(ctx context.Context, modelID string) (err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		s.generic.logger.ErrorContext(ctx, "Failed to get transaction for Model reference check", "error", err)
		return status.Error(codes.Internal, "failed to check Model references")
	}
	defer tx.ReportError(&err)

	var subscriptionID string
	err = tx.QueryRow(ctx, `
		select coalesce((
			select s.id from subscriptions s
			where s.tenant = $3 and exists (
				select 1 from jsonb_array_elements(coalesce(s.data #> '{spec,model_refs}', '[]'::jsonb)) as refs(ref)
				where ref->>'name' = $1 and coalesce(ref->>'namespace', '') in ('', $2)
			)
			limit 1
		), '')
	`, modelID, s.subscriptionNamespace, auth.SharedTenant).Scan(&subscriptionID)
	if err != nil {
		s.generic.logger.ErrorContext(ctx, "Failed to check Subscription references for Model", "model", modelID, "error", err)
		return status.Error(codes.Internal, "failed to check Model references")
	}
	if subscriptionID != "" {
		return status.Errorf(codes.FailedPrecondition, "Model %q is referenced by Subscription %q", modelID, subscriptionID)
	}
	return nil
}

func (s *PrivateModelsServer) Signal(ctx context.Context, request *privatev1.ModelsSignalRequest) (*privatev1.ModelsSignalResponse, error) {
	var response *privatev1.ModelsSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}

func invalidModelIdentityError() error {
	return status.Error(codes.InvalidArgument, "id must match metadata.name")
}
