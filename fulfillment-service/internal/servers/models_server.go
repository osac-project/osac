/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND,
either express or implied. See the License for the specific language governing
permissions and limitations under the License.
*/

package servers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ publicv1.ModelsServer = (*ModelsServer)(nil)

type ModelsServerBuilder struct {
	logger                 *slog.Logger
	attributionLogic       auth.AttributionLogic
	tenancyLogic           auth.TenancyLogic
	metricsRegisterer      prometheus.Registerer
	workloadClustersServer privatev1.WorkloadClustersServer
	delegate               privatev1.ModelsServer
}

type ModelsServer struct {
	publicv1.UnimplementedModelsServer
	logger                 *slog.Logger
	delegate               privatev1.ModelsServer
	inMapper               *GenericMapper[*publicv1.Model, *privatev1.Model]
	outMapper              *GenericMapper[*privatev1.Model, *publicv1.Model]
	workloadClustersServer privatev1.WorkloadClustersServer
}

func NewModelsServer() *ModelsServerBuilder { return &ModelsServerBuilder{} }

func (b *ModelsServerBuilder) SetLogger(value *slog.Logger) *ModelsServerBuilder {
	b.logger = value
	return b
}

func (b *ModelsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *ModelsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *ModelsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *ModelsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *ModelsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *ModelsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *ModelsServerBuilder) SetWorkloadClustersServer(value privatev1.WorkloadClustersServer) *ModelsServerBuilder {
	b.workloadClustersServer = value
	return b
}

func (b *ModelsServerBuilder) SetDelegate(value privatev1.ModelsServer) *ModelsServerBuilder {
	b.delegate = value
	return b
}

func (b *ModelsServerBuilder) Build() (*ModelsServer, error) {
	if err := validateModelBooleanEnv(); err != nil {
		return nil, err
	}
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.attributionLogic == nil {
		return nil, errors.New("attribution logic is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	if b.workloadClustersServer == nil {
		return nil, errors.New("WorkloadClusters server is mandatory")
	}
	inMapper, err := NewGenericMapper[*publicv1.Model, *privatev1.Model]().
		SetLogger(b.logger).
		SetStrict(true).
		Build()
	if err != nil {
		return nil, err
	}
	outMapper, err := NewGenericMapper[*privatev1.Model, *publicv1.Model]().
		SetLogger(b.logger).
		SetStrict(false).
		Build()
	if err != nil {
		return nil, err
	}
	delegate := b.delegate
	if delegate == nil {
		privateServer, err := NewPrivateModelsServer().
			SetLogger(b.logger).
			SetAttributionLogic(b.attributionLogic).
			SetTenancyLogic(b.tenancyLogic).
			SetMetricsRegisterer(b.metricsRegisterer).
			SetFilterDesc((*publicv1.Model)(nil).ProtoReflect().Descriptor()).
			Build()
		if err != nil {
			return nil, err
		}
		delegate = privateServer
	}
	return &ModelsServer{
		logger: b.logger, delegate: delegate, inMapper: inMapper, outMapper: outMapper,
		workloadClustersServer: b.workloadClustersServer,
	}, nil
}

func (s *ModelsServer) List(ctx context.Context, request *publicv1.ModelsListRequest) (*publicv1.ModelsListResponse, error) {
	order := strings.TrimSpace(request.GetOrder())
	if order != "" && order != "id" && order != "-id" && order != "metadata.name" && order != "-metadata.name" {
		return nil, status.Errorf(codes.InvalidArgument, "order %q is not supported; allowed values: id, -id, metadata.name, -metadata.name", order)
	}
	if request.GetOffset() < 0 {
		return nil, status.Error(codes.InvalidArgument, "offset must be non-negative")
	}
	if request.HasLimit() && request.GetLimit() < 0 {
		return nil, status.Error(codes.InvalidArgument, "limit must be non-negative")
	}
	privateRequest := &privatev1.ModelsListRequest{}
	privateRequest.SetFilter(request.GetFilter())
	privateResponse, err := s.delegate.List(withPublicAPIView(ctx), privateRequest)
	if err != nil {
		return nil, err
	}
	statusFresh := len(privateResponse.GetItems()) == 0 || s.catalogStatusIsFresh(ctx)
	items := make([]*publicv1.Model, len(privateResponse.GetItems()))
	for i, item := range privateResponse.GetItems() {
		items[i] = &publicv1.Model{}
		if err := s.outMapper.Copy(ctx, item, items[i]); err != nil {
			return nil, status.Errorf(codes.Internal, "failed to map Model response: %v", err)
		}
		if !statusFresh {
			markModelCatalogStatusUnavailable(items[i])
		}
	}
	slices.SortFunc(items, func(a, b *publicv1.Model) int {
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
	total := len(items)
	totalCount, ok := int32FromInt64(int64(total))
	if !ok {
		return nil, status.Error(codes.ResourceExhausted, "model collection is too large for an int32 response")
	}
	start := min(int(request.GetOffset()), total)
	end := total
	if request.HasLimit() {
		end = min(start+int(request.GetLimit()), total)
	}
	items = items[start:end]
	size, ok := int32FromInt64(int64(len(items)))
	if !ok {
		return nil, status.Error(codes.ResourceExhausted, "model page is too large for an int32 response")
	}
	return publicv1.ModelsListResponse_builder{
		Size: size, Total: totalCount, Items: items,
	}.Build(), nil
}

func (s *ModelsServer) Get(ctx context.Context, request *publicv1.ModelsGetRequest) (*publicv1.ModelsGetResponse, error) {
	privateResponse, err := s.delegate.Get(withPublicAPIView(ctx), &privatev1.ModelsGetRequest{Id: request.GetId()})
	if err != nil {
		return nil, err
	}
	object := &publicv1.Model{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), object); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Model response: %v", err)
	}
	if !s.catalogStatusIsFresh(ctx) {
		markModelCatalogStatusUnavailable(object)
	}
	return publicv1.ModelsGetResponse_builder{Object: object}.Build(), nil
}

func (s *ModelsServer) catalogStatusIsFresh(ctx context.Context) bool {
	hub, err := registeredMaaSHub(ctx, s.workloadClustersServer)
	if err != nil {
		return false
	}
	_, err = catalogStatusReaderFromMaaSHub(hub)
	return err == nil
}

func markModelCatalogStatusUnavailable(model *publicv1.Model) {
	if model == nil {
		return
	}
	statusValue := model.GetStatus()
	if statusValue == nil {
		statusValue = &publicv1.ModelStatus{}
	} else {
		statusValue = proto.Clone(statusValue).(*publicv1.ModelStatus)
	}
	statusValue.SetConditions(nil)
	statusValue.SetPhase(publicv1.ModelPhase_MODEL_PHASE_PENDING)
	statusValue.SetReason("StatusUnavailable")
	statusValue.SetMessage("Catalog Application observations are unavailable or stale; deployment status is not current.")
	statusValue.SetObservedGeneration(0)
	statusValue.SetClusters(nil)
	statusValue.SetDeployment(publicv1.ModelDeploymentState_MODEL_DEPLOYMENT_STATE_UNSPECIFIED)
	statusValue.SetMaas(publicv1.ModelMaasState_MODEL_MAAS_STATE_UNSPECIFIED)
	statusValue.SetIngress(nil)
	statusValue.SetState(publicv1.ModelState_MODEL_STATE_UNSPECIFIED)
	statusValue.SetMaasMessage("")
	model.SetStatus(statusValue)
}

func (s *ModelsServer) Create(ctx context.Context, request *publicv1.ModelsCreateRequest) (*publicv1.ModelsCreateResponse, error) {
	object := request.GetObject()
	if object != nil {
		object = proto.Clone(object).(*publicv1.Model)
		defaultModelResourceLimits(object)
	}
	if err := validateOSACModel(object); err != nil {
		return nil, err
	}
	clusters, err := modelPlacementClusters(object.GetSpec())
	if err != nil {
		return nil, err
	}
	if err := s.validateEligibleClusters(ctx, clusters); err != nil {
		return nil, err
	}
	privateObject := &privatev1.Model{}
	if err := s.inMapper.Copy(ctx, object, privateObject); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "failed to map Model request: %v", err)
	}
	privateObject.GetMetadata().SetTenant(auth.SharedTenant)
	privateResponse, err := s.delegate.Create(withPublicAPIView(ctx), &privatev1.ModelsCreateRequest{Object: privateObject})
	if err != nil {
		return nil, err
	}
	publicObject := &publicv1.Model{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), publicObject); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Model response: %v", err)
	}
	return publicv1.ModelsCreateResponse_builder{Object: publicObject}.Build(), nil
}

func (s *ModelsServer) Update(ctx context.Context, request *publicv1.ModelsUpdateRequest) (*publicv1.ModelsUpdateResponse, error) {
	if request.GetObject() == nil || request.GetObject().GetMetadata() == nil {
		return nil, status.Error(codes.InvalidArgument, "object and object.metadata are required")
	}
	paths, err := normalizeModelUpdateMask(request.GetUpdateMask())
	if err != nil {
		return nil, err
	}
	currentResponse, err := s.delegate.Get(withPublicAPIView(ctx), &privatev1.ModelsGetRequest{Id: request.GetObject().GetId()})
	if err != nil {
		return nil, err
	}
	current := &publicv1.Model{}
	if err := s.outMapper.Copy(ctx, currentResponse.GetObject(), current); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Model response: %v", err)
	}
	if request.GetLock() && request.GetObject().GetMetadata().GetVersion() != current.GetMetadata().GetVersion() {
		return nil, status.Error(codes.Aborted, "model has changed; fetch the latest version and retry")
	}
	merged := proto.Clone(current).(*publicv1.Model)
	if err := applyModelUpdate(merged, request.GetObject(), paths); err != nil {
		return nil, err
	}
	defaultModelResourceLimits(merged)
	newClusters, err := modelPlacementClusters(merged.GetSpec())
	if err != nil {
		return nil, err
	}
	oldClusters, err := modelPlacementClusters(current.GetSpec())
	if err != nil {
		return nil, err
	}
	var addedClusters []string
	for _, cluster := range newClusters {
		if !slices.Contains(oldClusters, cluster) {
			addedClusters = append(addedClusters, cluster)
		}
	}
	if len(addedClusters) > 0 {
		if err := s.validateEligibleClusters(ctx, addedClusters); err != nil {
			return nil, err
		}
	}
	if err := validateOSACModel(merged); err != nil {
		return nil, err
	}
	privateObject := &privatev1.Model{}
	if err := s.inMapper.Copy(ctx, merged, privateObject); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "failed to map Model request: %v", err)
	}
	privateResponse, err := s.delegate.Update(withPublicAPIView(ctx), &privatev1.ModelsUpdateRequest{
		Object: privateObject, UpdateMask: &fieldmaskpb.FieldMask{Paths: paths}, Lock: request.GetLock(),
	})
	if err != nil {
		return nil, err
	}
	publicObject := &publicv1.Model{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), publicObject); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Model response: %v", err)
	}
	return publicv1.ModelsUpdateResponse_builder{Object: publicObject}.Build(), nil
}

func (s *ModelsServer) Delete(ctx context.Context, request *publicv1.ModelsDeleteRequest) (*publicv1.ModelsDeleteResponse, error) {
	_, err := s.delegate.Delete(withPublicAPIView(ctx), &privatev1.ModelsDeleteRequest{Id: request.GetId(), ResourceVersion: request.GetResourceVersion()})
	if err != nil {
		return nil, err
	}
	return publicv1.ModelsDeleteResponse_builder{}.Build(), nil
}

func (s *ModelsServer) ListPlacementClusters(ctx context.Context, _ *publicv1.ModelsListPlacementClustersRequest) (*publicv1.ModelsListPlacementClustersResponse, error) {
	names, err := s.listEligibleClusterNames(ctx)
	if err != nil {
		return nil, err
	}
	return publicv1.ModelsListPlacementClustersResponse_builder{Clusters: names}.Build(), nil
}

func (s *ModelsServer) ListLocations(ctx context.Context, _ *publicv1.ModelsListLocationsRequest) (*publicv1.ModelsListLocationsResponse, error) {
	names, err := s.listEligibleClusterNames(ctx)
	if err != nil {
		return nil, err
	}
	return publicv1.ModelsListLocationsResponse_builder{Locations: names}.Build(), nil
}

func (s *ModelsServer) listEligibleClusterNames(ctx context.Context) ([]string, error) {
	clusters, err := s.listEligibleClusters(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(clusters))
	for _, cluster := range clusters {
		names = append(names, cluster.name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func (s *ModelsServer) listEligibleClusters(ctx context.Context) ([]modelPlacementCluster, error) {
	return listEligibleModelClusters(ctx, s.workloadClustersServer)
}

func (s *ModelsServer) validateEligibleClusters(ctx context.Context, names []string) error {
	clusters, err := s.listEligibleClusters(ctx)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !slices.ContainsFunc(clusters, func(cluster modelPlacementCluster) bool { return cluster.name == name }) {
			return status.Errorf(codes.InvalidArgument, "cluster %q is not currently an eligible AI Grid inference placement", name)
		}
	}
	return nil
}

func validateOSACModel(model *publicv1.Model) error {
	if model == nil || model.GetMetadata() == nil || model.GetSpec() == nil {
		return status.Error(codes.InvalidArgument, "object, metadata, and spec are required")
	}
	if model.GetId() == "" || model.GetId() != model.GetMetadata().GetName() {
		return status.Error(codes.InvalidArgument, "id must match metadata.name")
	}
	spec := model.GetSpec()
	source := spec.GetModel()
	uri := source.GetUri()
	if strings.TrimSpace(uri) == "" {
		return status.Error(codes.InvalidArgument, "spec.model.uri is required")
	}
	lowerURI := strings.ToLower(uri)
	allowedURI := false
	for _, scheme := range []string{"hf://", "oci://", "s3://", "pvc://", "http://", "https://"} {
		allowedURI = allowedURI || strings.HasPrefix(lowerURI, scheme)
	}
	if !allowedURI {
		return status.Errorf(codes.InvalidArgument, "spec.model.uri %q must use hf://, oci://, s3://, pvc://, http://, or https://", uri)
	}
	if name := modelSourceName(source); name != "" && name != model.GetId() {
		return status.Error(codes.InvalidArgument, "spec.model.name must be empty or match id")
	}
	if err := validateModelReplicaStrategy(spec); err != nil {
		return err
	}
	if err := validateModelResourceRequirements(spec.GetMain()); err != nil {
		return err
	}
	if main := spec.GetMain(); main != nil {
		image := strings.TrimSpace(main.GetImage())
		if image != main.GetImage() || strings.ContainsAny(image, " \t") {
			return status.Error(codes.InvalidArgument, "spec.main.image must not contain whitespace")
		}
	}
	if _, err := modelPlacementClusters(spec); err != nil {
		return err
	}
	if !defaultOSACModelRollout(spec.GetRollout()) {
		return status.Error(codes.InvalidArgument, "spec.rollout supports only strategy All in git mode")
	}
	return nil
}

// modelSourceName reads the deprecated compatibility field through reflection.
// Existing Model records may still return the field, and Update validation must
// continue accepting the value returned for a stored legacy Model.
func modelSourceName(source *publicv1.ModelSource) string {
	if source == nil {
		return ""
	}
	message := source.ProtoReflect()
	field := message.Descriptor().Fields().ByName(protoreflect.Name("name"))
	if field == nil {
		return ""
	}
	return message.Get(field).String()
}

func modelPlacementClusters(spec *publicv1.ModelSpec) ([]string, error) {
	placement := spec.GetPlacement()
	if placement == nil {
		return nil, status.Error(codes.InvalidArgument, "spec.placement must name at least one cluster in git mode")
	}
	if len(placement.GetClusterSets()) > 0 || placement.NumberOfClusters != nil {
		return nil, status.Error(codes.InvalidArgument, "spec.placement supports only the cluster name label in git mode")
	}
	selector := placement.GetLabelSelector()
	if selector == nil || len(selector.GetMatchLabels())+len(selector.GetMatchExpressions()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "spec.placement must name at least one cluster in git mode")
	}
	if len(selector.GetMatchLabels())+len(selector.GetMatchExpressions()) > 1 {
		return nil, status.Error(codes.InvalidArgument, "spec.placement must use one \"name\" requirement in git mode")
	}
	var clusters []string
	for key, value := range selector.GetMatchLabels() {
		if key != "name" {
			return nil, status.Errorf(codes.InvalidArgument, "spec.placement label %q is not supported in git mode; use %q", key, "name")
		}
		clusters = append(clusters, value)
	}
	for _, requirement := range selector.GetMatchExpressions() {
		if requirement.GetKey() != "name" || requirement.GetOperator() != "In" {
			return nil, status.Error(codes.InvalidArgument, "spec.placement supports only \"name\" In [...] in git mode")
		}
		clusters = append(clusters, requirement.GetValues()...)
	}
	for _, cluster := range clusters {
		if cluster == "" {
			return nil, status.Error(codes.InvalidArgument, "spec.placement cluster names must not be empty")
		}
	}
	slices.Sort(clusters)
	clusters = slices.Compact(clusters)
	if len(clusters) == 0 {
		return nil, status.Error(codes.InvalidArgument, "spec.placement must resolve to at least one cluster in git mode")
	}
	return clusters, nil
}

func defaultModelResourceLimits(model *publicv1.Model) {
	if model == nil || model.GetSpec().GetMain() == nil {
		return
	}
	container := model.GetSpec().GetMain()
	container.SetLimits(defaultMatchingModelResourceLimits(container.GetRequests(), container.GetLimits()))
}

func defaultMatchingModelResourceLimits(requests, currentLimits map[string]string) map[string]string {
	limits := cloneStringMap(currentLimits)
	for name, value := range requests {
		if modelResourceRequiresMatchingLimit(name) {
			if _, exists := limits[name]; !exists {
				limits[name] = value
			}
		}
	}
	return limits
}

func updateMatchingModelResourceLimits(
	previousRequests, previousLimits, nextRequests, nextLimits map[string]string,
) map[string]string {
	limits := cloneStringMap(nextLimits)
	for name, previousRequest := range previousRequests {
		previousLimit, hasPreviousLimit := previousLimits[name]
		if !modelResourceRequiresMatchingLimit(name) || !hasPreviousLimit ||
			!modelResourceQuantitiesEqual(previousLimit, previousRequest) {
			continue
		}
		if nextRequest, exists := nextRequests[name]; exists {
			limits[name] = nextRequest
		} else {
			delete(limits, name)
		}
	}
	return limits
}

func modelResourceRequiresMatchingLimit(name string) bool {
	return strings.HasPrefix(name, "hugepages-") ||
		(strings.Contains(name, "/") && !strings.HasPrefix(name, "kubernetes.io/"))
}

// validateModelReplicaStrategy checks that exactly one of fixed replicas and
// KEDA scaling is set, and that the chosen strategy is within bounds.
func validateModelReplicaStrategy(spec *publicv1.ModelSpec) error {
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

func validateModelResourceRequirements(container *publicv1.ModelContainer) error {
	if container == nil {
		return nil
	}
	return validateModelResourceQuantities(container.GetRequests(), container.GetLimits())
}

// validateModelResourceQuantities checks that every quantity parses, that
// extended resources are whole numbers with equal requests and limits, and
// that no request exceeds its limit.
func validateModelResourceQuantities(requestValues, limitValues map[string]string) error {
	requests := make(map[string]resource.Quantity, len(requestValues))
	limits := make(map[string]resource.Quantity, len(limitValues))
	parse := func(values map[string]string, field string, output map[string]resource.Quantity) error {
		for name, value := range values {
			quantity, err := parseModelResourceQuantity(value)
			if err != nil || quantity.Sign() < 0 {
				return status.Errorf(codes.InvalidArgument, "spec.main.%s[%q] must be a non-negative Kubernetes quantity", field, name)
			}
			if modelResourceRequiresMatchingLimit(name) {
				if !modelResourceQuantityIsIntegral(quantity) {
					return status.Errorf(codes.InvalidArgument, "spec.main.%s[%q] must be a whole number", field, name)
				}
			}
			output[name] = quantity
		}
		return nil
	}
	if err := parse(requestValues, "requests", requests); err != nil {
		return err
	}
	if err := parse(limitValues, "limits", limits); err != nil {
		return err
	}
	for name, request := range requests {
		limit, hasLimit := limits[name]
		if modelResourceRequiresMatchingLimit(name) && (!hasLimit || request.Cmp(limit) != 0) {
			return status.Errorf(codes.InvalidArgument, "spec.main.requests[%q] and limits must be equal", name)
		}
		if hasLimit && request.Cmp(limit) > 0 {
			return status.Errorf(codes.InvalidArgument, "spec.main.requests[%q] must not exceed its limit", name)
		}
	}
	return nil
}

func defaultOSACModelRollout(rollout *publicv1.ModelRollout) bool {
	if rollout == nil {
		return true
	}
	if rollout.GetStrategy() != publicv1.ModelRolloutStrategy_MODEL_ROLLOUT_STRATEGY_UNSPECIFIED &&
		rollout.GetStrategy() != publicv1.ModelRolloutStrategy_MODEL_ROLLOUT_STRATEGY_ALL {
		return false
	}
	return rollout.GetMaxConcurrency() == "" && rollout.GetMaxFailures() == "" &&
		rollout.GetProgressDeadline() == "" && rollout.GetMinSuccessTime() == ""
}

func normalizeModelUpdateMask(mask *fieldmaskpb.FieldMask) ([]string, error) {
	if mask == nil || len(mask.GetPaths()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "update_mask must contain at least one supported path")
	}
	paths := make([]string, 0, len(mask.GetPaths()))
	for _, path := range mask.GetPaths() {
		path = strings.TrimPrefix(path, "object.")
		if !supportedModelUpdatePath(path) {
			return nil, status.Errorf(codes.InvalidArgument, "update_mask path %q is not supported", path)
		}
		path = canonicalModelUpdatePath(path)
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func normalizePrivateModelUpdateMask(mask *fieldmaskpb.FieldMask) ([]string, error) {
	paths := make([]string, 0, len(mask.GetPaths()))
	for _, path := range mask.GetPaths() {
		path = strings.TrimPrefix(path, "object.")
		if path == "status" || path == "metadata.finalizers" {
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
			continue
		}
		normalized, err := normalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{path}})
		if err != nil {
			return nil, err
		}
		for _, normalizedPath := range normalized {
			if !slices.Contains(paths, normalizedPath) {
				paths = append(paths, normalizedPath)
			}
		}
	}
	return paths, nil
}

func canonicalModelUpdatePath(path string) string {
	for _, prefix := range []string{
		"metadata.labels.", "metadata.annotations.", "spec.model.", "spec.router.",
		"spec.main.env.", "spec.main.requests.", "spec.main.limits.",
		"spec.scaling.", "spec.placement.", "spec.rollout.",
	} {
		if strings.HasPrefix(path, prefix) {
			return strings.TrimSuffix(prefix, ".")
		}
	}
	return path
}

func supportedModelUpdatePath(path string) bool {
	allowed := map[string]bool{
		"metadata.labels": true, "metadata.annotations": true,
		"spec.model": true, "spec.replicas": true, "spec.base_refs": true,
		"spec.runtime": true, "spec.router": true, "spec.main": true,
		"spec.main.image": true, "spec.main.env": true, "spec.main.requests": true,
		"spec.main.limits": true, "spec.scaling": true, "spec.placement": true,
		"spec.rollout": true,
	}
	if allowed[path] {
		return true
	}
	for _, prefix := range []string{"metadata.labels.", "metadata.annotations.", "spec.model.", "spec.router.", "spec.main.env.", "spec.main.requests.", "spec.main.limits.", "spec.scaling.", "spec.placement.", "spec.rollout."} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func applyModelUpdate(dst, src *publicv1.Model, paths []string) error {
	adjustMatchingLimits := !slices.Contains(paths, "spec.main") && !slices.Contains(paths, "spec.main.limits")
	for _, path := range paths {
		switch path {
		case "metadata.labels":
			dst.GetMetadata().SetLabels(cloneStringMap(src.GetMetadata().GetLabels()))
		case "metadata.annotations":
			dst.GetMetadata().SetAnnotations(cloneStringMap(src.GetMetadata().GetAnnotations()))
		case "spec.replicas":
			if src.GetSpec().HasReplicas() {
				dst.GetSpec().SetReplicas(src.GetSpec().GetReplicas())
				dst.GetSpec().SetScaling(nil)
			} else {
				dst.GetSpec().ClearReplicas()
			}
		case "spec.model":
			dst.GetSpec().SetModel(cloneModelSource(src.GetSpec().GetModel()))
		case "spec.base_refs":
			dst.GetSpec().SetBaseRefs(slices.Clone(src.GetSpec().GetBaseRefs()))
		case "spec.runtime":
			dst.GetSpec().SetRuntime(src.GetSpec().GetRuntime())
		case "spec.router":
			dst.GetSpec().SetRouter(cloneModelRouter(src.GetSpec().GetRouter()))
		case "spec.main":
			dst.GetSpec().SetMain(cloneModelContainer(src.GetSpec().GetMain()))
		case "spec.main.image":
			ensureModelMain(dst).SetImage(src.GetSpec().GetMain().GetImage())
		case "spec.main.env":
			ensureModelMain(dst).SetEnv(slices.Clone(src.GetSpec().GetMain().GetEnv()))
		case "spec.main.requests":
			container := ensureModelMain(dst)
			newRequests := src.GetSpec().GetMain().GetRequests()
			limits := container.GetLimits()
			if adjustMatchingLimits {
				limits = updateMatchingModelResourceLimits(container.GetRequests(), limits, newRequests, limits)
			}
			container.SetRequests(cloneStringMap(newRequests))
			container.SetLimits(limits)
		case "spec.main.limits":
			ensureModelMain(dst).SetLimits(cloneStringMap(src.GetSpec().GetMain().GetLimits()))
		case "spec.scaling":
			if src.GetSpec().GetScaling() == nil {
				dst.GetSpec().SetScaling(nil)
			} else {
				dst.GetSpec().SetScaling(proto.Clone(src.GetSpec().GetScaling()).(*publicv1.ModelScaling))
				dst.GetSpec().ClearReplicas()
			}
		case "spec.placement":
			dst.GetSpec().SetPlacement(cloneModelPlacement(src.GetSpec().GetPlacement()))
		case "spec.rollout":
			dst.GetSpec().SetRollout(cloneModelRollout(src.GetSpec().GetRollout()))
		}
	}
	return nil
}

// parseModelResourceQuantity parses a Kubernetes quantity and normalizes an
// exact zero. The parser keeps the scale of a zero such as "0e-999999999",
// and comparing or dividing such a value computes 10^scale.
func parseModelResourceQuantity(value string) (resource.Quantity, error) {
	quantity, err := resource.ParseQuantity(value)
	if err != nil {
		return quantity, err
	}
	if quantity.IsZero() {
		return *resource.NewQuantity(0, quantity.Format), nil
	}
	return quantity, nil
}

func modelResourceQuantityIsIntegral(quantity resource.Quantity) bool {
	if quantity.Sign() == 0 {
		return true
	}
	decimal := quantity.AsDec()
	scale := int64(decimal.Scale())
	if scale <= 0 {
		return true
	}
	divisor := new(big.Int).Exp(big.NewInt(10), big.NewInt(scale), nil)
	remainder := new(big.Int).Rem(new(big.Int).Set(decimal.UnscaledBig()), divisor)
	return remainder.Sign() == 0
}

func modelResourceQuantitiesEqual(left, right string) bool {
	leftQuantity, leftErr := parseModelResourceQuantity(left)
	rightQuantity, rightErr := parseModelResourceQuantity(right)
	return leftErr == nil && rightErr == nil && leftQuantity.Cmp(rightQuantity) == 0
}

func ensureModelMain(model *publicv1.Model) *publicv1.ModelContainer {
	if model.GetSpec().GetMain() == nil {
		model.GetSpec().SetMain(&publicv1.ModelContainer{})
	}
	return model.GetSpec().GetMain()
}

func cloneModelSource(value *publicv1.ModelSource) *publicv1.ModelSource {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelSource)
}
func cloneModelRouter(value *publicv1.ModelRouter) *publicv1.ModelRouter {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelRouter)
}
func cloneModelContainer(value *publicv1.ModelContainer) *publicv1.ModelContainer {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelContainer)
}
func cloneModelPlacement(value *publicv1.ModelPlacement) *publicv1.ModelPlacement {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelPlacement)
}
func cloneModelRollout(value *publicv1.ModelRollout) *publicv1.ModelRollout {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelRollout)
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// Backend Model messages use Connect JSON. These DTOs mirror the backend's
// lower-camel JSON contract so OSAC preserves all desired and observed fields.
type backendModelsListRequest struct {
	Offset *int32 `json:"offset,omitempty"`
	Limit  *int32 `json:"limit,omitempty"`
	Order  string `json:"order,omitempty"`
}
type backendModelsListResponse struct {
	Total int32          `json:"total"`
	Items []backendModel `json:"items"`
}
type backendModelResponse struct {
	Object backendModel `json:"object"`
}
type backendModelRequest struct {
	Object backendModel `json:"object"`
}
type backendModelsUpdateRequest struct {
	Object     backendModel `json:"object"`
	UpdateMask string       `json:"updateMask"`
	Lock       bool         `json:"lock"`
}
type backendModelsDeleteRequest struct {
	ID              string `json:"id"`
	ResourceVersion int32  `json:"resourceVersion"`
}
type backendModel struct {
	ID       string               `json:"id"`
	Metadata backendModelMetadata `json:"metadata"`
	Spec     backendModelSpec     `json:"spec"`
	Status   backendModelStatus   `json:"status"`
}
type backendModelMetadata struct {
	CreationTimestamp *time.Time        `json:"creationTimestamp,omitempty"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp,omitempty"`
	Creator           string            `json:"creator,omitempty"`
	Tenant            string            `json:"tenant,omitempty"`
	Name              string            `json:"name"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	Version           int32             `json:"version,omitempty"`
}
type backendModelSpec struct {
	Model     backendModelSource    `json:"model"`
	Replicas  *int32                `json:"replicas,omitempty"`
	BaseRefs  []string              `json:"baseRefs,omitempty"`
	Runtime   string                `json:"runtime,omitempty"`
	Router    *backendModelRouter   `json:"router,omitempty"`
	Main      backendModelContainer `json:"main,omitempty"`
	Scaling   *backendModelScaling  `json:"scaling,omitempty"`
	Placement backendModelPlacement `json:"placement"`
	Rollout   *backendModelRollout  `json:"rollout,omitempty"`
}
type backendModelSource struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}
type backendModelContainer struct {
	Image    string            `json:"image,omitempty"`
	Requests map[string]string `json:"requests,omitempty"`
	Limits   map[string]string `json:"limits,omitempty"`
	Env      []backendModelEnv `json:"env,omitempty"`
}
type backendModelEnv struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type backendModelRouter struct {
	ManagedRoute bool                  `json:"managedRoute,omitempty"`
	Scheduler    bool                  `json:"scheduler,omitempty"`
	GatewayRefs  []backendModelGateway `json:"gatewayRefs,omitempty"`
}
type backendModelGateway struct {
	Name        string `json:"name"`
	Namespace   string `json:"namespace,omitempty"`
	SectionName string `json:"sectionName,omitempty"`
}
type backendModelScaling struct {
	MinReplicas int32                        `json:"minReplicas"`
	MaxReplicas int32                        `json:"maxReplicas"`
	Keda        bool                         `json:"keda"`
	Triggers    []backendModelScalingTrigger `json:"triggers,omitempty"`
}
type backendModelScalingTrigger struct {
	Type     string            `json:"type"`
	Metadata map[string]string `json:"metadata,omitempty"`
}
type backendModelPlacement struct {
	ClusterSets      []string                   `json:"clusterSets,omitempty"`
	LabelSelector    *backendModelLabelSelector `json:"labelSelector,omitempty"`
	NumberOfClusters *int32                     `json:"numberOfClusters,omitempty"`
}
type backendModelLabelSelector struct {
	MatchLabels      map[string]string                 `json:"matchLabels,omitempty"`
	MatchExpressions []backendModelSelectorRequirement `json:"matchExpressions,omitempty"`
}
type backendModelSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}
type backendModelRollout struct {
	Strategy         string `json:"strategy,omitempty"`
	MaxConcurrency   string `json:"maxConcurrency,omitempty"`
	MaxFailures      string `json:"maxFailures,omitempty"`
	ProgressDeadline string `json:"progressDeadline,omitempty"`
	MinSuccessTime   string `json:"minSuccessTime,omitempty"`
}
type backendModelStatus struct {
	URL                string                  `json:"url,omitempty"`
	Conditions         []backendCondition      `json:"conditions,omitempty"`
	Phase              string                  `json:"phase,omitempty"`
	Reason             string                  `json:"reason,omitempty"`
	Message            string                  `json:"message,omitempty"`
	Placement          *backendPlacementStatus `json:"placement,omitempty"`
	Rollout            *backendRolloutStatus   `json:"rollout,omitempty"`
	ObservedGeneration int64                   `json:"observedGeneration,omitempty"`
	Clusters           []backendModelCluster   `json:"clusters,omitempty"`
	Deployment         string                  `json:"deployment,omitempty"`
	Maas               string                  `json:"maas,omitempty"`
	Ingress            []backendModelIngress   `json:"ingress,omitempty"`
	State              string                  `json:"state,omitempty"`
	MaasMessage        string                  `json:"maasMessage,omitempty"`
}
type backendCondition struct {
	Type               string     `json:"type,omitempty"`
	Status             string     `json:"status,omitempty"`
	LastTransitionTime *time.Time `json:"lastTransitionTime,omitempty"`
	Reason             string     `json:"reason,omitempty"`
	Message            string     `json:"message,omitempty"`
	ObservedGeneration int64      `json:"observedGeneration,omitempty"`
}
type backendPlacementStatus struct {
	NumberOfSelectedClusters int32              `json:"numberOfSelectedClusters,omitempty"`
	SelectedClusters         []string           `json:"selectedClusters,omitempty"`
	Conditions               []backendCondition `json:"conditions,omitempty"`
	Locations                []string           `json:"locations,omitempty"`
}
type backendRolloutStatus struct {
	RolledOut  bool                `json:"rolledOut,omitempty"`
	Applied    bool                `json:"applied,omitempty"`
	Reason     string              `json:"reason,omitempty"`
	Works      []backendWorkStatus `json:"works,omitempty"`
	Conditions []backendCondition  `json:"conditions,omitempty"`
}
type backendWorkStatus struct {
	Cluster     string `json:"cluster,omitempty"`
	Applied     string `json:"applied,omitempty"`
	Available   string `json:"available,omitempty"`
	Progressing string `json:"progressing,omitempty"`
	Degraded    string `json:"degraded,omitempty"`
}
type backendModelCluster struct {
	Cluster           string `json:"cluster"`
	Phase             string `json:"phase,omitempty"`
	Reason            string `json:"reason,omitempty"`
	Message           string `json:"message,omitempty"`
	Deployment        string `json:"deployment,omitempty"`
	DeploymentMessage string `json:"deploymentMessage,omitempty"`
	Sync              string `json:"sync,omitempty"`
	SyncMessage       string `json:"syncMessage,omitempty"`
	State             string `json:"state,omitempty"`
	ViewURL           string `json:"viewUrl,omitempty"`
	ViewTarget        string `json:"viewTarget,omitempty"`
}
type backendModelIngress struct {
	Cluster string `json:"cluster"`
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

func backendModelFromOSAC(model *publicv1.Model) (backendModel, error) {
	data, err := protojson.Marshal(model)
	if err != nil {
		return backendModel{}, err
	}
	var result backendModel
	if err := json.Unmarshal(data, &result); err != nil {
		return backendModel{}, err
	}
	// Desired-state writes never accept caller-supplied observations.
	result.Status = backendModelStatus{}
	return result, nil
}

func backendModelForUpdate(model *publicv1.Model, current backendModel) (backendModel, error) {
	result, err := backendModelFromOSAC(model)
	if err != nil {
		return backendModel{}, err
	}
	result.Metadata.Version = current.Metadata.Version
	if result.Spec.Model.Name == "" {
		result.Spec.Model.Name = current.Spec.Model.Name
	}
	if result.Spec.Router == nil && current.Spec.Router != nil {
		router := *current.Spec.Router
		router.GatewayRefs = slices.Clone(current.Spec.Router.GatewayRefs)
		result.Spec.Router = &router
	}
	return result, nil
}

func (m backendModel) toOSAC() (*publicv1.Model, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	result := &publicv1.Model{}
	if err := (protojson.UnmarshalOptions{}).Unmarshal(data, result); err != nil {
		return nil, err
	}
	return result, nil
}

func backendModelSelectedClusters(model backendModel) []string {
	var clusters []string
	if model.Status.Placement != nil && len(model.Status.Placement.SelectedClusters) > 0 {
		clusters = slices.Clone(model.Status.Placement.SelectedClusters)
	} else if model.Spec.Placement.LabelSelector != nil {
		if name := model.Spec.Placement.LabelSelector.MatchLabels["name"]; name != "" {
			clusters = append(clusters, name)
		}
		for _, expression := range model.Spec.Placement.LabelSelector.MatchExpressions {
			if expression.Key == "name" && expression.Operator == "In" {
				clusters = append(clusters, expression.Values...)
			}
		}
	}
	slices.Sort(clusters)
	return slices.Compact(clusters)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
