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
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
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
	if err := modelcatalog.ValidateModelBooleanEnv(); err != nil {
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
			SetWorkloadClustersServer(b.workloadClustersServer).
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
	privateRequest := privatev1.ModelsListRequest_builder{
		Offset: proto.Int32(request.GetOffset()),
		Filter: proto.String(request.GetFilter()),
		Order:  proto.String(request.GetOrder()),
	}.Build()
	if request.HasLimit() {
		privateRequest.SetLimit(request.GetLimit())
	}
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
		setPublicModelPlacementLabelSelector(items[i])
		if !statusFresh {
			markModelCatalogStatusUnavailable(items[i])
		}
	}
	return publicv1.ModelsListResponse_builder{
		Size: privateResponse.GetSize(), Total: privateResponse.GetTotal(), Items: items,
	}.Build(), nil
}

// ListPlacementClusters returns the names of the eligible placement clusters. PlacementClusters.List returns the same
// clusters as full objects.
func (s *ModelsServer) ListPlacementClusters(ctx context.Context,
	_ *publicv1.ModelsListPlacementClustersRequest) (*publicv1.ModelsListPlacementClustersResponse, error) {
	response, err := s.delegate.ListPlacementClusters(withPublicAPIView(ctx), &privatev1.ModelsListPlacementClustersRequest{})
	if err != nil {
		return nil, err
	}
	return publicv1.ModelsListPlacementClustersResponse_builder{Clusters: response.GetClusters()}.Build(), nil
}

// ListLocations preserves the deprecated Models RPC for clients that still use its older response field.
func (s *ModelsServer) ListLocations(ctx context.Context,
	_ *publicv1.ModelsListLocationsRequest) (*publicv1.ModelsListLocationsResponse, error) {
	//nolint:staticcheck // The public deprecated RPC delegates to its private counterpart.
	response, err := s.delegate.ListLocations(withPublicAPIView(ctx), &privatev1.ModelsListLocationsRequest{})
	if err != nil {
		return nil, err
	}
	return publicv1.ModelsListLocationsResponse_builder{Locations: response.GetLocations()}.Build(), nil
}

func parseModelListOrder(order string) (descending bool, err error) {
	fields := strings.Fields(order)
	if len(fields) == 0 {
		return false, nil
	}
	key := fields[0]
	if len(fields) == 1 && strings.HasPrefix(key, "-") {
		key, descending = strings.TrimPrefix(key, "-"), true
	} else if len(fields) == 2 {
		switch strings.ToLower(fields[1]) {
		case "asc":
		case "desc":
			descending = true
		default:
			key = ""
		}
	} else if len(fields) > 2 {
		key = ""
	}
	if key != "id" && key != "metadata.name" {
		return false, status.Errorf(codes.InvalidArgument, "order %q is not supported; use id or metadata.name, optionally followed by asc or desc", order)
	}
	return descending, nil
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
	setPublicModelPlacementLabelSelector(object)
	if !s.catalogStatusIsFresh(ctx) {
		markModelCatalogStatusUnavailable(object)
	}
	return publicv1.ModelsGetResponse_builder{Object: object}.Build(), nil
}

func (s *ModelsServer) catalogStatusIsFresh(ctx context.Context) bool {
	return modelcatalog.CatalogStatusIsFresh(ctx, s.workloadClustersServer)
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
	conditions := modelcatalog.ModelConditions(publicv1.ModelConditionType_MODEL_CONDITION_TYPE_PROGRESSING,
		"StatusUnavailable", "Catalog Application observations are unavailable or stale; deployment status is not current.")
	modelcatalog.PreserveModelConditionTransitions(statusValue.GetConditions(), conditions, time.Now())
	statusValue.SetConditions(conditions)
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
		modelcatalog.DefaultModelResourceLimits(object)
	}
	if err := validateOSACModel(object); err != nil {
		return nil, err
	}
	// The delegate resolves the placement cluster references against the eligible placement clusters.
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
	setPublicModelPlacementLabelSelector(publicObject)
	return publicv1.ModelsCreateResponse_builder{Object: publicObject}.Build(), nil
}

func (s *ModelsServer) Update(ctx context.Context, request *publicv1.ModelsUpdateRequest) (*publicv1.ModelsUpdateResponse, error) {
	if request.GetObject() == nil || request.GetObject().GetMetadata() == nil {
		return nil, status.Error(codes.InvalidArgument, "object and object.metadata are required")
	}
	paths, err := modelcatalog.NormalizeModelUpdateMask(request.GetUpdateMask())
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
	if err := modelcatalog.ApplyModelUpdate(merged, request.GetObject(), paths); err != nil {
		return nil, err
	}
	modelcatalog.DefaultModelResourceLimits(merged)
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
	setPublicModelPlacementLabelSelector(publicObject)
	return publicv1.ModelsUpdateResponse_builder{Object: publicObject}.Build(), nil
}

func (s *ModelsServer) Delete(ctx context.Context, request *publicv1.ModelsDeleteRequest) (*publicv1.ModelsDeleteResponse, error) {
	privateResponse, err := s.delegate.Delete(withPublicAPIView(ctx), privatev1.ModelsDeleteRequest_builder{
		Id: request.GetId(), ResourceVersion: request.GetResourceVersion(),
	}.Build())
	if err != nil {
		return nil, err
	}
	publicObject := &publicv1.Model{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), publicObject); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Model response: %v", err)
	}
	setPublicModelPlacementLabelSelector(publicObject)
	return publicv1.ModelsDeleteResponse_builder{Object: publicObject}.Build(), nil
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
	if err := normalizeAndValidateModelPlacement(spec); err != nil {
		return err
	}
	if !defaultOSACModelRollout(spec.GetRollout()) {
		return status.Error(codes.InvalidArgument, "spec.rollout supports only strategy MODEL_ROLLOUT_STRATEGY_ALL")
	}
	return nil
}

// normalizeAndValidateModelPlacement converts the supported selector into cluster references and checks that every
// reference has an id or a name.
func normalizeAndValidateModelPlacement(spec *publicv1.ModelSpec) error {
	placement := spec.GetPlacement()
	if placement == nil {
		return status.Error(codes.InvalidArgument, "spec.placement must name at least one cluster")
	}
	if selector := placement.GetLabelSelector(); selector != nil {
		names, err := publicModelPlacementNames(selector)
		if err != nil {
			return err
		}
		references := placement.GetClusters()
		if len(references) == 0 {
			for _, name := range names {
				references = append(references, publicv1.PlacementClusterReference_builder{Name: name}.Build())
			}
			placement.SetClusters(references)
		} else if !placementReferencesMatchNames(references, names) {
			return status.Error(codes.InvalidArgument, "spec.placement clusters and label_selector must identify the same clusters")
		}
		placement.SetLabelSelector(nil)
	}
	references := placement.GetClusters()
	if len(references) == 0 {
		return status.Error(codes.InvalidArgument, "spec.placement must name at least one cluster")
	}
	for _, reference := range references {
		if reference.GetId() == "" && reference.GetName() == "" {
			return status.Error(codes.InvalidArgument, "spec.placement clusters must have an id or a name")
		}
	}
	return nil
}

func publicModelPlacementNames(selector *publicv1.ModelLabelSelector) ([]string, error) {
	expressions := make([]modelPlacementSelectorRequirement, 0, len(selector.GetMatchExpressions()))
	for _, expression := range selector.GetMatchExpressions() {
		expressions = append(expressions, modelPlacementSelectorRequirement{
			key: expression.GetKey(), operator: expression.GetOperator(), values: expression.GetValues(),
		})
	}
	return modelPlacementSelectorNames(selector.GetMatchLabels(), expressions)
}

type modelPlacementSelectorRequirement struct {
	key      string
	operator string
	values   []string
}

func modelPlacementSelectorNames(matchLabels map[string]string, expressions []modelPlacementSelectorRequirement) ([]string, error) {
	var names []string
	switch {
	case len(matchLabels) == 1 && matchLabels["name"] != "" && len(expressions) == 0:
		names = []string{matchLabels["name"]}
	case len(matchLabels) == 0 && len(expressions) == 1 && expressions[0].key == "name" &&
		expressions[0].operator == "In" && len(expressions[0].values) > 0:
		names = slices.Clone(expressions[0].values)
	default:
		return nil, status.Error(codes.InvalidArgument,
			"spec.placement.label_selector must contain one name match label or one name In requirement")
	}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" {
			return nil, status.Error(codes.InvalidArgument, "spec.placement.label_selector cluster names must not be empty")
		}
		if _, ok := seen[name]; ok {
			return nil, status.Errorf(codes.InvalidArgument, "spec.placement cluster %q appears more than once", name)
		}
		seen[name] = struct{}{}
	}
	return names, nil
}

func placementReferencesMatchNames(references []*publicv1.PlacementClusterReference, names []string) bool {
	if len(references) != len(names) {
		return false
	}
	referenceNames := make([]string, 0, len(references))
	for _, reference := range references {
		if reference.GetName() == "" {
			return false
		}
		referenceNames = append(referenceNames, reference.GetName())
	}
	return placementNamesMatch(referenceNames, names)
}

func placementNamesMatch(referenceNames, names []string) bool {
	if len(referenceNames) != len(names) {
		return false
	}
	nameSet := make(map[string]struct{}, len(names))
	for _, name := range names {
		nameSet[name] = struct{}{}
	}
	for _, name := range referenceNames {
		if _, ok := nameSet[name]; !ok {
			return false
		}
		delete(nameSet, name)
	}
	return len(nameSet) == 0
}

func setPublicModelPlacementLabelSelector(model *publicv1.Model) {
	placement := model.GetSpec().GetPlacement()
	if placement == nil || len(placement.GetClusters()) == 0 {
		return
	}
	names := make([]string, 0, len(placement.GetClusters()))
	for _, cluster := range placement.GetClusters() {
		if cluster.GetName() == "" {
			return
		}
		names = append(names, cluster.GetName())
	}
	placement.SetLabelSelector(publicv1.ModelLabelSelector_builder{
		MatchExpressions: []*publicv1.ModelLabelSelectorRequirement{
			publicv1.ModelLabelSelectorRequirement_builder{Key: "name", Operator: "In", Values: names}.Build(),
		},
	}.Build())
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
			quantity, err := modelcatalog.ParseModelResourceQuantity(value)
			if err != nil || quantity.Sign() < 0 {
				return status.Errorf(codes.InvalidArgument, "spec.main.%s[%q] must be a non-negative Kubernetes quantity", field, name)
			}
			if modelcatalog.ModelResourceRequiresMatchingLimit(name) {
				if !modelcatalog.ModelResourceQuantityIsIntegral(quantity) {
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
		if modelcatalog.ModelResourceRequiresMatchingLimit(name) && (!hasLimit || request.Cmp(limit) != 0) {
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
	return rollout.GetStrategy() == publicv1.ModelRolloutStrategy_MODEL_ROLLOUT_STRATEGY_UNSPECIFIED ||
		rollout.GetStrategy() == publicv1.ModelRolloutStrategy_MODEL_ROLLOUT_STRATEGY_ALL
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
		normalized, err := modelcatalog.NormalizeModelUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{path}})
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
