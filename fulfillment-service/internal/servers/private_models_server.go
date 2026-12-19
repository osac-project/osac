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
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateModelsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
	workloadClusters  modelcatalog.WorkloadClustersLister
}

var _ privatev1.ModelsServer = (*PrivateModelsServer)(nil)

type PrivateModelsServer struct {
	privatev1.UnimplementedModelsServer
	generic               *GenericServer[*privatev1.Model]
	subscriptionsServer   privatev1.SubscriptionsServer
	subscriptionNamespace string
	workloadClusters      modelcatalog.WorkloadClustersLister
}

// The descending Models list reads a mirrored ascending window, so it applies the default and maximum page sizes of
// the generic DAO itself, and retries when the collection changes between its count and page queries.
const (
	privateModelsListDefaultLimit int32 = 100
	privateModelsListMaxLimit     int32 = 1000
	privateModelsListAttempts           = 3
)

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

// SetWorkloadClustersServer sets the server used to list the eligible placement clusters that the
// `spec.placement.clusters` references are resolved against.
func (b *PrivateModelsServerBuilder) SetWorkloadClustersServer(
	value modelcatalog.WorkloadClustersLister) *PrivateModelsServerBuilder {
	b.workloadClusters = value
	return b
}

func (b *PrivateModelsServerBuilder) Build() (*PrivateModelsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	if b.workloadClusters == nil {
		return nil, errors.New("WorkloadClusters server is mandatory")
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
		workloadClusters:      b.workloadClusters,
	}, nil
}

func (s *PrivateModelsServer) List(ctx context.Context, request *privatev1.ModelsListRequest) (*privatev1.ModelsListResponse, error) {
	if request.GetOffset() < 0 {
		return nil, status.Error(codes.InvalidArgument, "offset must be non-negative")
	}
	if request.HasLimit() && request.GetLimit() < 0 {
		return nil, status.Error(codes.InvalidArgument, "limit must be non-negative")
	}
	descending, err := parseModelListOrder(request.GetOrder())
	if err != nil {
		return nil, err
	}
	// The database returns models sorted by id, and the id of a model is always its name, so ascending order is
	// handled entirely by the database.
	if !descending {
		pageRequest := privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(request.GetOffset()),
			Filter: proto.String(request.GetFilter()),
		}.Build()
		if request.HasLimit() {
			pageRequest.SetLimit(request.GetLimit())
		}
		var response *privatev1.ModelsListResponse
		if err := s.generic.List(ctx, pageRequest, &response); err != nil {
			return nil, err
		}
		return response, nil
	}

	// For descending order count the matching models, then read the mirrored ascending window and reverse it. The
	// window uses the same default and maximum limits that the DAO applies to ascending pages.
	limit := privateModelsListDefaultLimit
	if request.HasLimit() {
		limit = min(request.GetLimit(), privateModelsListMaxLimit)
	}
	for range privateModelsListAttempts {
		countRequest := privatev1.ModelsListRequest_builder{
			Limit:  proto.Int32(0),
			Filter: proto.String(request.GetFilter()),
		}.Build()
		var count *privatev1.ModelsListResponse
		if err := s.generic.List(ctx, countRequest, &count); err != nil {
			return nil, err
		}
		total := count.GetTotal()
		end := max(total-request.GetOffset(), 0)
		start := max(end-limit, 0)
		if end == start {
			return privatev1.ModelsListResponse_builder{Total: total}.Build(), nil
		}
		pageRequest := privatev1.ModelsListRequest_builder{
			Offset: proto.Int32(start),
			Limit:  proto.Int32(end - start),
			Filter: proto.String(request.GetFilter()),
		}.Build()
		var page *privatev1.ModelsListResponse
		if err := s.generic.List(ctx, pageRequest, &page); err != nil {
			return nil, err
		}
		// The page query reports its own total. If it differs from the count, models were created or deleted
		// between the two queries and the mirrored window may be shifted, so read both again.
		if page.GetTotal() != total {
			continue
		}
		items := page.GetItems()
		slices.Reverse(items)
		return privatev1.ModelsListResponse_builder{
			Size: page.GetSize(), Total: total, Items: items,
		}.Build(), nil
	}
	return nil, status.Error(codes.Aborted, "Model collection changed while it was being read; retry the request")
}

func (s *PrivateModelsServer) Get(ctx context.Context, request *privatev1.ModelsGetRequest) (*privatev1.ModelsGetResponse, error) {
	var response *privatev1.ModelsGetResponse
	err := s.generic.Get(ctx, request, &response)
	return response, err
}

func (s *PrivateModelsServer) Create(ctx context.Context, request *privatev1.ModelsCreateRequest) (*privatev1.ModelsCreateResponse, error) {
	if !modelcatalog.ModelsGitProjectionEnabled() {
		return nil, status.Error(codes.FailedPrecondition, "AI Grid model catalog is not configured; set AI_GRID_GIT_URL")
	}
	var response *privatev1.ModelsCreateResponse
	err := s.generic.CreateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, _, candidate *privatev1.Model) error {
		if candidate.GetId() == "" || candidate.GetId() != candidate.GetMetadata().GetName() {
			return invalidModelIdentityError()
		}
		if err := s.resolvePlacement(ctx, candidate.GetSpec(), nil); err != nil {
			return err
		}
		if main := candidate.GetSpec().GetMain(); main != nil {
			main.SetLimits(modelcatalog.DefaultMatchingModelResourceLimits(main.GetRequests(), main.GetLimits()))
		}
		if err := validatePrivateModelResources(candidate); err != nil {
			return err
		}
		metadata := candidate.GetMetadata()
		if !slices.Contains(metadata.GetFinalizers(), modelcatalog.ModelGitFinalizer) {
			metadata.SetFinalizers(append(metadata.GetFinalizers(), modelcatalog.ModelGitFinalizer))
		}
		candidate.SetStatus(privatev1.ModelStatus_builder{
			Conditions: modelcatalog.PrivateModelConditions(privatev1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING, "", ""),
		}.Build())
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
		func(ctx context.Context, current, candidate *privatev1.Model) error {
			if err := prepareModelUpdateCandidate(request, current, candidate); err != nil {
				return err
			}
			if !privateModelUpdateTouchesSpec(request) {
				return nil
			}
			// Clusters already in the placement stay valid even if they are no longer eligible; only added
			// clusters must be eligible now.
			if err := s.resolvePlacement(ctx, candidate.GetSpec(), current.GetSpec().GetPlacement().GetClusters()); err != nil {
				return err
			}
			return validatePrivateModelResources(candidate)
		})
	return response, err
}

// prepareModelUpdateCandidate applies the Models replica, scaling and
// matching-limit rules to the merged candidate.
func prepareModelUpdateCandidate(request *privatev1.ModelsUpdateRequest, current, candidate *privatev1.Model) error {
	if !request.HasUpdateMask() {
		if main := candidate.GetSpec().GetMain(); main != nil {
			main.SetLimits(modelcatalog.DefaultMatchingModelResourceLimits(main.GetRequests(), main.GetLimits()))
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
	if slices.Contains(paths, "spec.main") || slices.Contains(paths, "spec.main.limits") {
		if main := candidate.GetSpec().GetMain(); main != nil {
			main.SetLimits(modelcatalog.DefaultMatchingModelResourceLimits(main.GetRequests(), main.GetLimits()))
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
		candidateMain.SetLimits(modelcatalog.UpdateMatchingModelResourceLimits(
			currentMain.GetRequests(), currentMain.GetLimits(),
			candidateMain.GetRequests(), candidateMain.GetLimits(),
		))
		candidateMain.SetLimits(modelcatalog.DefaultMatchingModelResourceLimits(candidateMain.GetRequests(), candidateMain.GetLimits()))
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

// resolvePlacement resolves the cluster references of the placement of the spec, populating the missing `id` or
// `name` of each one, and sorts them by name. A reference that matches one of the existing references keeps it;
// any other reference must name a placement cluster that is currently eligible.
func (s *PrivateModelsServer) resolvePlacement(ctx context.Context, spec *privatev1.ModelSpec,
	existing []*privatev1.PlacementClusterReference) error {
	references := spec.GetPlacement().GetClusters()
	var eligible []modelcatalog.PlacementCluster
	loaded := false
	resolved := make([]*privatev1.PlacementClusterReference, 0, len(references))
	for _, reference := range references {
		if reference.GetId() == "" && reference.GetName() == "" {
			return status.Error(codes.InvalidArgument, "spec.placement clusters must have an id or a name")
		}
		match := func(id, name string) bool {
			return (reference.GetId() == "" || reference.GetId() == id) &&
				(reference.GetName() == "" || reference.GetName() == name)
		}
		var result *privatev1.PlacementClusterReference
		for _, old := range existing {
			if old.GetId() != "" && old.GetName() != "" && match(old.GetId(), old.GetName()) {
				result = privatev1.PlacementClusterReference_builder{Id: old.GetId(), Name: old.GetName()}.Build()
				break
			}
		}
		if result == nil {
			if !loaded {
				clusters, err := modelcatalog.ListEligibleModelClusters(ctx, s.workloadClusters)
				if err != nil {
					return err
				}
				eligible, loaded = clusters, true
			}
			for _, cluster := range eligible {
				if !match(cluster.ID, cluster.Name) {
					continue
				}
				if result != nil {
					// Several placement clusters can share a name.
					return status.Errorf(codes.InvalidArgument,
						"spec.placement cluster %q matches more than one placement cluster; specify its id",
						reference.GetName())
				}
				result = privatev1.PlacementClusterReference_builder{Id: cluster.ID, Name: cluster.Name}.Build()
			}
		}
		if result == nil {
			return status.Errorf(codes.InvalidArgument,
				"spec.placement cluster %s is not currently an eligible AI Grid inference placement",
				describePlacementClusterReference(reference))
		}
		if slices.ContainsFunc(resolved, func(other *privatev1.PlacementClusterReference) bool {
			return other.GetId() == result.GetId() || other.GetName() == result.GetName()
		}) {
			return status.Errorf(codes.InvalidArgument, "spec.placement cluster %q appears more than once", result.GetName())
		}
		resolved = append(resolved, result)
	}
	if len(resolved) == 0 {
		return nil
	}
	slices.SortFunc(resolved, func(a, b *privatev1.PlacementClusterReference) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	spec.GetPlacement().SetClusters(resolved)
	return nil
}

func describePlacementClusterReference(reference *privatev1.PlacementClusterReference) string {
	switch {
	case reference.GetName() != "" && reference.GetId() != "":
		return fmt.Sprintf("%q (id %q)", reference.GetName(), reference.GetId())
	case reference.GetName() != "":
		return fmt.Sprintf("%q", reference.GetName())
	default:
		return fmt.Sprintf("with id %q", reference.GetId())
	}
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
	object, err := s.generic.deleteObject(ctx, request)
	if err != nil {
		return nil, err
	}
	return privatev1.ModelsDeleteResponse_builder{Object: object}.Build(), nil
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
