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
	generic          *GenericServer[*privatev1.Model]
	workloadClusters modelcatalog.WorkloadClustersLister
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
		generic:          generic,
		workloadClusters: b.workloadClusters,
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
	pageRequest := privatev1.ModelsListRequest_builder{
		Offset: proto.Int32(request.GetOffset()),
		Filter: proto.String(request.GetFilter()),
	}.Build()
	if request.HasLimit() {
		pageRequest.SetLimit(request.GetLimit())
	}
	var response *privatev1.ModelsListResponse
	if err := s.generic.ListOrderedByID(ctx, pageRequest, &response, descending); err != nil {
		return nil, err
	}
	return response, nil
}

// ListPlacementClusters returns the eligible model placement cluster names for older clients that have not moved to
// the PlacementClusters service.
func (s *PrivateModelsServer) ListPlacementClusters(ctx context.Context,
	_ *privatev1.ModelsListPlacementClustersRequest) (*privatev1.ModelsListPlacementClustersResponse, error) {
	names, err := s.listPlacementClusterNames(ctx)
	if err != nil {
		return nil, err
	}
	return privatev1.ModelsListPlacementClustersResponse_builder{Clusters: names}.Build(), nil
}

// ListLocations preserves the older RPC name while returning the cluster names documented by its response.
func (s *PrivateModelsServer) ListLocations(ctx context.Context,
	_ *privatev1.ModelsListLocationsRequest) (*privatev1.ModelsListLocationsResponse, error) {
	names, err := s.listPlacementClusterNames(ctx)
	if err != nil {
		return nil, err
	}
	return privatev1.ModelsListLocationsResponse_builder{Locations: names}.Build(), nil
}

func (s *PrivateModelsServer) listPlacementClusterNames(ctx context.Context) ([]string, error) {
	clusters, err := modelcatalog.ListEligibleModelClusters(ctx, s.workloadClusters)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(clusters))
	for _, cluster := range clusters {
		names = append(names, cluster.Name)
	}
	return names, nil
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
	if err := normalizePrivateModelPlacement(spec); err != nil {
		return err
	}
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

func normalizePrivateModelPlacement(spec *privatev1.ModelSpec) error {
	placement := spec.GetPlacement()
	if placement == nil || placement.GetLabelSelector() == nil {
		return nil
	}
	selector := placement.GetLabelSelector()
	expressions := make([]modelPlacementSelectorRequirement, 0, len(selector.GetMatchExpressions()))
	for _, expression := range selector.GetMatchExpressions() {
		expressions = append(expressions, modelPlacementSelectorRequirement{
			key: expression.GetKey(), operator: expression.GetOperator(), values: expression.GetValues(),
		})
	}
	names, err := modelPlacementSelectorNames(selector.GetMatchLabels(), expressions)
	if err != nil {
		return err
	}
	references := placement.GetClusters()
	if len(references) == 0 {
		for _, name := range names {
			references = append(references, privatev1.PlacementClusterReference_builder{Name: name}.Build())
		}
		placement.SetClusters(references)
	} else {
		referenceNames := make([]string, 0, len(references))
		for _, reference := range references {
			referenceNames = append(referenceNames, reference.GetName())
		}
		if !placementNamesMatch(referenceNames, names) {
			return status.Error(codes.InvalidArgument, "spec.placement clusters and label_selector must identify the same clusters")
		}
	}
	placement.SetLabelSelector(nil)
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
	if request.GetResourceVersion() != 0 {
		// Keep the row lock through deletion so an update cannot land between
		// this version check and the delete.
		current, err := s.generic.dao.Get().SetId(request.GetId()).SetLock(true).Do(ctx)
		if err != nil {
			return nil, ConvertDAOErrorToGRPC(err, "get", request.GetId())
		}
		if request.GetResourceVersion() != current.GetObject().GetMetadata().GetVersion() {
			return nil, status.Errorf(codes.Aborted, "Model %q has changed; fetch the latest version and retry", request.GetId())
		}
	}
	// The database rejects the deletion of a model that a Subscription
	// references.
	object, err := s.generic.deleteObject(ctx, request)
	if err != nil {
		return nil, err
	}
	return privatev1.ModelsDeleteResponse_builder{Object: object}.Build(), nil
}

func (s *PrivateModelsServer) Signal(ctx context.Context, request *privatev1.ModelsSignalRequest) (*privatev1.ModelsSignalResponse, error) {
	var response *privatev1.ModelsSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}

func invalidModelIdentityError() error {
	return status.Error(codes.InvalidArgument, "id must match metadata.name")
}
