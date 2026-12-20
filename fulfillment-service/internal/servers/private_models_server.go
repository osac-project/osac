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
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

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
	generic *GenericServer[*privatev1.Model]
}

const privateModelsListPageSize = 1000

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
		generic: generic,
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
	var items []*privatev1.Model
	var total int32
	cursor := ""
	firstPage := true
	for {
		pageRequest := privatev1.ModelsListRequest_builder{
			Limit:  proto.Int32(privateModelsListPageSize),
			Filter: proto.String(modelListCursorFilter(request.GetFilter(), cursor)),
		}.Build()
		var page *privatev1.ModelsListResponse
		if err := s.generic.List(ctx, pageRequest, &page); err != nil {
			return nil, err
		}
		if firstPage {
			total = page.GetTotal()
			firstPage = false
		} else {
			countRequest := privatev1.ModelsListRequest_builder{
				Limit: proto.Int32(0), Filter: proto.String(request.GetFilter()),
			}.Build()
			var count *privatev1.ModelsListResponse
			if err := s.generic.List(ctx, countRequest, &count); err != nil {
				return nil, err
			}
			if count.GetTotal() != total {
				return nil, status.Error(codes.Aborted, "Model collection changed while it was being read; retry the request")
			}
		}
		items = append(items, page.GetItems()...)
		if int64(len(items)) > int64(total) {
			// Rows were deleted and inserted between pages, so the unchanged
			// count no longer describes the accumulated result.
			return nil, status.Error(codes.Aborted, "Model collection changed while it was being read; retry the request")
		}
		if int64(len(items)) == int64(total) {
			break
		}
		if page.GetSize() == 0 || len(page.GetItems()) == 0 {
			return nil, status.Error(codes.Aborted, "Model collection changed while it was being read; retry the request")
		}
		cursor = page.GetItems()[len(page.GetItems())-1].GetId()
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

func modelListCursorFilter(filter, cursor string) string {
	if cursor == "" {
		return filter
	}
	afterCursor := "this.id > " + strconv.Quote(cursor)
	if strings.TrimSpace(filter) == "" {
		return afterCursor
	}
	return "(" + filter + ") && (" + afterCursor + ")"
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
		if main := candidate.GetSpec().GetMain(); main != nil {
			main.SetLimits(defaultMatchingModelResourceLimits(main.GetRequests(), main.GetLimits()))
		}
		if err := validatePrivateModelResources(candidate); err != nil {
			return err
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
	if request.HasUpdateMask() {
		paths, err := normalizePrivateModelUpdateMask(request.GetUpdateMask())
		if err != nil {
			return nil, err
		}
		request.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: paths})
	}
	var response *privatev1.ModelsUpdateResponse
	err := s.generic.UpdateWithCandidatePreparation(ctx, request, &response,
		func(_ context.Context, current, candidate *privatev1.Model) error {
			if err := prepareModelUpdateCandidate(request, current, candidate); err != nil {
				return err
			}
			if privateModelUpdateTouchesSpec(request) {
				return validatePrivateModelResources(candidate)
			}
			return nil
		})
	return response, err
}

// prepareModelUpdateCandidate applies the Models replica, scaling and
// matching-limit rules to the merged candidate.
func prepareModelUpdateCandidate(request *privatev1.ModelsUpdateRequest, current, candidate *privatev1.Model) error {
	if !request.HasUpdateMask() {
		if main := candidate.GetSpec().GetMain(); main != nil {
			main.SetLimits(defaultMatchingModelResourceLimits(main.GetRequests(), main.GetLimits()))
		}
		return nil
	}
	paths := request.GetUpdateMask().GetPaths()
	if slices.Contains(paths, "spec.replicas") && candidate.GetSpec().HasReplicas() {
		candidate.GetSpec().SetScaling(nil)
	}
	if slices.Contains(paths, "spec.scaling") && candidate.GetSpec().GetScaling() != nil {
		candidate.GetSpec().ClearReplicas()
	}
	if slices.Contains(paths, "spec.main") {
		if main := candidate.GetSpec().GetMain(); main != nil {
			main.SetLimits(defaultMatchingModelResourceLimits(main.GetRequests(), main.GetLimits()))
		}
	}
	if slices.Contains(paths, "spec.main.requests") &&
		!slices.Contains(paths, "spec.main") && !slices.Contains(paths, "spec.main.limits") {
		currentMain := current.GetSpec().GetMain()
		candidateMain := candidate.GetSpec().GetMain()
		if candidateMain == nil {
			candidateMain = &privatev1.ModelContainer{}
			candidate.GetSpec().SetMain(candidateMain)
		}
		candidateMain.SetLimits(updateMatchingModelResourceLimits(
			currentMain.GetRequests(), currentMain.GetLimits(),
			candidateMain.GetRequests(), candidateMain.GetLimits(),
		))
		candidateMain.SetLimits(defaultMatchingModelResourceLimits(candidateMain.GetRequests(), candidateMain.GetLimits()))
	}
	return nil
}

// privateModelUpdateTouchesSpec reports whether an update can change desired
// state. Controller writes to status or finalizers leave spec untouched and
// must not be rejected because of the stored resources.
func privateModelUpdateTouchesSpec(request *privatev1.ModelsUpdateRequest) bool {
	if !request.HasUpdateMask() {
		return true
	}
	for _, path := range request.GetUpdateMask().GetPaths() {
		if path == "spec" || strings.HasPrefix(path, "spec.") {
			return true
		}
	}
	return false
}

// validatePrivateModelResources applies the public request and limit rules to
// the candidate a private caller is about to store.
func validatePrivateModelResources(model *privatev1.Model) error {
	if err := validatePrivateModelReplicaStrategy(model.GetSpec()); err != nil {
		return err
	}
	main := model.GetSpec().GetMain()
	if main == nil {
		return nil
	}
	return validateModelResourceQuantities(main.GetRequests(), main.GetLimits())
}

func validatePrivateModelReplicaStrategy(spec *privatev1.ModelSpec) error {
	if spec.HasReplicas() && spec.GetScaling() != nil {
		return status.Error(codes.InvalidArgument, "spec.replicas and spec.scaling are mutually exclusive")
	}
	if !spec.HasReplicas() && spec.GetScaling() == nil {
		return status.Error(codes.InvalidArgument, "spec.replicas or spec.scaling is required")
	}
	if spec.HasReplicas() && (spec.GetReplicas() < 0 || spec.GetReplicas() > 99) {
		return status.Error(codes.InvalidArgument, "spec.replicas must be between 0 and 99")
	}
	scaling := spec.GetScaling()
	if scaling == nil {
		return nil
	}
	minReplicas := scaling.GetMinReplicas()
	if minReplicas <= 0 {
		minReplicas = 1
	}
	if scaling.GetMaxReplicas() < 1 {
		return status.Error(codes.InvalidArgument, "spec.scaling.max_replicas is required and must be at least 1")
	}
	if minReplicas > scaling.GetMaxReplicas() {
		return status.Error(codes.InvalidArgument, "spec.scaling.min_replicas cannot exceed max_replicas")
	}
	if !scaling.GetKeda() || len(scaling.GetTriggers()) == 0 {
		return status.Error(codes.InvalidArgument, "spec.scaling requires KEDA and at least one trigger")
	}
	return nil
}

func (s *PrivateModelsServer) Delete(ctx context.Context, request *privatev1.ModelsDeleteRequest) (*privatev1.ModelsDeleteResponse, error) {
	if request.GetResourceVersion() != 0 {
		// Hold the model row lock while comparing versions and marking the
		// model for deletion.
		model, err := s.getModelWithRowLock(ctx, request.GetId(), true)
		if err != nil {
			return nil, err
		}
		if model.GetMetadata().GetVersion() != request.GetResourceVersion() {
			return nil, status.Error(codes.Aborted, "model has changed; fetch the latest version and retry")
		}
	}
	var response *privatev1.ModelsDeleteResponse
	err := s.generic.Delete(ctx, request, &response)
	return response, err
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

func (s *PrivateModelsServer) Signal(ctx context.Context, request *privatev1.ModelsSignalRequest) (*privatev1.ModelsSignalResponse, error) {
	var response *privatev1.ModelsSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}

func invalidModelIdentityError() error {
	return status.Error(codes.InvalidArgument, "id must match metadata.name")
}
