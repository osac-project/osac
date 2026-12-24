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
	"sort"
	"strconv"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/ext"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const (
	defaultSubscriptionListLimit int32 = 100
	// subscriptionListMaxDatabaseLimit is the default maximum page size of the
	// generic DAO. Larger pages are assembled in memory.
	subscriptionListMaxDatabaseLimit int32 = 1000
	// subscriptionUpdateAttempts bounds the merges of an unlocked Update that
	// keep losing to concurrent writes.
	subscriptionUpdateAttempts = 3
)

var _ publicv1.SubscriptionsServer = (*SubscriptionsServer)(nil)

// SubscriptionsServer is the public API wrapper. PostgreSQL holds desired and
// observed state; the controller projects desired state to the AI Grid GitOps
// catalog.
type SubscriptionsServer struct {
	publicv1.UnimplementedSubscriptionsServer
	logger        *slog.Logger
	delegate      privatev1.SubscriptionsServer
	tenantsServer privatev1.TenantsServer
	modelsServer  privatev1.ModelsServer
	inMapper      *GenericMapper[*publicv1.Subscription, *privatev1.Subscription]
	outMapper     *GenericMapper[*privatev1.Subscription, *publicv1.Subscription]
	namespace     string
}

type SubscriptionsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
	delegate          privatev1.SubscriptionsServer
	tenantsServer     privatev1.TenantsServer
	modelsServer      privatev1.ModelsServer
	namespace         string
}

func NewSubscriptionsServer() *SubscriptionsServerBuilder {
	return &SubscriptionsServerBuilder{}
}

func (b *SubscriptionsServerBuilder) SetLogger(value *slog.Logger) *SubscriptionsServerBuilder {
	b.logger = value
	return b
}

func (b *SubscriptionsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *SubscriptionsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *SubscriptionsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *SubscriptionsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *SubscriptionsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *SubscriptionsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *SubscriptionsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *SubscriptionsServerBuilder {
	b.filterDesc = value
	return b
}

func (b *SubscriptionsServerBuilder) SetDelegate(value privatev1.SubscriptionsServer) *SubscriptionsServerBuilder {
	b.delegate = value
	return b
}

func (b *SubscriptionsServerBuilder) SetTenantsServer(value privatev1.TenantsServer) *SubscriptionsServerBuilder {
	b.tenantsServer = value
	return b
}

func (b *SubscriptionsServerBuilder) SetModelsServer(value privatev1.ModelsServer) *SubscriptionsServerBuilder {
	b.modelsServer = value
	return b
}

// SetNamespace sets the namespace of the projected MaaS objects. The default
// is modelcatalog.DefaultSubscriptionNamespace.
func (b *SubscriptionsServerBuilder) SetNamespace(value string) *SubscriptionsServerBuilder {
	b.namespace = value
	return b
}

func (b *SubscriptionsServerBuilder) Build() (*SubscriptionsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.tenantsServer == nil {
		return nil, errors.New("tenants server is mandatory")
	}
	if b.modelsServer == nil {
		return nil, errors.New("models server is mandatory")
	}
	namespace := b.namespace
	if namespace == "" {
		namespace = modelcatalog.DefaultSubscriptionNamespace
	}
	delegate := b.delegate
	if delegate == nil {
		if b.tenancyLogic == nil {
			return nil, errors.New("tenancy logic is mandatory")
		}
		filterDesc := b.filterDesc
		if filterDesc == nil {
			filterDesc = (*publicv1.Subscription)(nil).ProtoReflect().Descriptor()
		}
		privateServer, err := NewPrivateSubscriptionsServer().
			SetLogger(b.logger).
			SetAttributionLogic(b.attributionLogic).
			SetTenancyLogic(b.tenancyLogic).
			SetMetricsRegisterer(b.metricsRegisterer).
			SetFilterDesc(filterDesc).
			SetModelsServer(b.modelsServer).
			SetTenantsServer(b.tenantsServer).
			SetNamespace(namespace).
			Build()
		if err != nil {
			return nil, err
		}
		delegate = privateServer
	}
	inMapper, err := NewGenericMapper[*publicv1.Subscription, *privatev1.Subscription]().
		SetLogger(b.logger).
		SetStrict(true).
		Build()
	if err != nil {
		return nil, err
	}
	outMapper, err := NewGenericMapper[*privatev1.Subscription, *publicv1.Subscription]().
		SetLogger(b.logger).
		SetStrict(false).
		Build()
	if err != nil {
		return nil, err
	}
	return &SubscriptionsServer{
		logger: b.logger, delegate: delegate, tenantsServer: b.tenantsServer,
		modelsServer: b.modelsServer, inMapper: inMapper, outMapper: outMapper,
		namespace: namespace,
	}, nil
}

func (s *SubscriptionsServer) validateSubscriptionTenant(ctx context.Context, tenantID string) error {
	return validateSubscriptionTenantExists(ctx, s.tenantsServer, tenantID)
}

func (s *SubscriptionsServer) validateSubscriptionModels(ctx context.Context, object *publicv1.Subscription) error {
	return validateSubscriptionModelReferences(ctx, s.modelsServer, s.namespace, object.GetSpec().GetModelRefs())
}

// fillModelRefNamespaces returns the effective namespace of every model
// reference, so that it matches its ModelRegistration. The private server
// stores references to the subscription namespace with an empty namespace.
func (s *SubscriptionsServer) fillModelRefNamespaces(object *publicv1.Subscription) {
	for _, ref := range object.GetSpec().GetModelRefs() {
		if ref.GetNamespace() == "" {
			ref.Namespace = s.namespace
		}
	}
}

func (s *SubscriptionsServer) enrichSubscription(ctx context.Context, object *publicv1.Subscription) error {
	s.fillModelRefNamespaces(object)
	for _, ref := range object.GetSpec().GetModelRefs() {
		ref.ModelId, ref.DisplayName, ref.Description = "", "", ""
		if ref.GetNamespace() != s.namespace {
			continue
		}
		response, err := s.modelsServer.Get(withPublicAPIView(ctx), privatev1.ModelsGetRequest_builder{Id: ref.GetName()}.Build())
		if status.Code(err) == codes.NotFound {
			continue
		}
		if err != nil {
			return err
		}
		model := response.GetObject()
		if model == nil {
			continue
		}
		ref.ModelId = model.GetId()
		annotations := model.GetMetadata().GetAnnotations()
		ref.DisplayName = annotations[modelcatalog.DisplayNameAnnotation]
		ref.Description = annotations[modelcatalog.DescriptionAnnotation]
	}
	return nil
}

func (s *SubscriptionsServer) List(ctx context.Context, request *publicv1.SubscriptionsListRequest) (*publicv1.SubscriptionsListResponse, error) {
	if request.GetOffset() < 0 {
		return nil, status.Error(codes.InvalidArgument, "offset must be non-negative")
	}
	if request.GetLimit() < 0 {
		return nil, status.Error(codes.InvalidArgument, "limit must be non-negative")
	}
	limit := request.GetLimit()
	if !request.HasLimit() {
		limit = defaultSubscriptionListLimit
	}
	// Reject an invalid filter before reading, so that the outcome does not
	// depend on the stored objects.
	filter, err := compileSubscriptionFilter(request.GetFilter())
	if err != nil {
		return nil, err
	}
	if subscriptionListPageInDatabase(request, limit) {
		return s.listSubscriptionsPage(ctx, request.GetOffset(), limit)
	}
	privateItems, err := s.listAllSubscriptions(ctx)
	if err != nil {
		return nil, err
	}
	items, err := s.toPublicSubscriptions(ctx, privateItems)
	if err != nil {
		return nil, err
	}
	if filter != nil {
		now := time.Now().UTC()
		matched := make([]*publicv1.Subscription, 0, len(items))
		for _, item := range items {
			ok, err := filter.Match(ctx, item, now)
			if err != nil {
				return nil, err
			}
			if ok {
				matched = append(matched, item)
			}
		}
		items = matched
	}
	if err := orderSubscriptions(items, request.GetOrder()); err != nil {
		return nil, err
	}
	if len(items) > math.MaxInt32 {
		return nil, status.Error(codes.ResourceExhausted, "subscription collection is too large for an int32 response")
	}
	start := min(int(request.GetOffset()), len(items))
	end := min(start+int(limit), len(items))
	page := items[start:end]
	return publicv1.SubscriptionsListResponse_builder{
		Size:  int32(len(page)),  // #nosec G115 -- bounded by the check above
		Total: int32(len(items)), // #nosec G115 -- bounded by the check above
		Items: page,
	}.Build(), nil
}

// subscriptionListPageInDatabase reports whether the database can return the
// requested page as is. That holds when there is no filter, the order is
// ascending by ID (the ID always equals metadata.name), and the limit is within
// the database maximum. Filters and other orders are evaluated on the enriched
// public objects, so those requests read the whole collection.
func subscriptionListPageInDatabase(request *publicv1.SubscriptionsListRequest, limit int32) bool {
	if strings.TrimSpace(request.GetFilter()) != "" || limit > subscriptionListMaxDatabaseLimit {
		return false
	}
	switch strings.TrimSpace(request.GetOrder()) {
	case "", "id", "metadata.name":
		return true
	default:
		return false
	}
}

// listSubscriptionsPage reads one page from the private server, which pages in
// ID order, and enriches only the objects of that page.
func (s *SubscriptionsServer) listSubscriptionsPage(ctx context.Context, offset, limit int32) (*publicv1.SubscriptionsListResponse, error) {
	privateRequest := privatev1.SubscriptionsListRequest_builder{
		Offset: proto.Int32(offset),
		Limit:  proto.Int32(limit),
	}.Build()
	privateResponse, err := s.delegate.List(withPublicAPIView(ctx), privateRequest)
	if err != nil {
		return nil, err
	}
	// A zero limit asks only for the total, so return no items.
	var privateItems []*privatev1.Subscription
	if limit > 0 {
		privateItems = privateResponse.GetItems()
	}
	items, err := s.toPublicSubscriptions(ctx, privateItems)
	if err != nil {
		return nil, err
	}
	return publicv1.SubscriptionsListResponse_builder{
		Size:  int32(len(items)), // #nosec G115 -- at most one database page
		Total: privateResponse.GetTotal(),
		Items: items,
	}.Build(), nil
}

func (s *SubscriptionsServer) toPublicSubscriptions(ctx context.Context, privateItems []*privatev1.Subscription) ([]*publicv1.Subscription, error) {
	items := make([]*publicv1.Subscription, 0, len(privateItems))
	for _, privateItem := range privateItems {
		item := &publicv1.Subscription{}
		if err := s.outMapper.Copy(ctx, privateItem, item); err != nil {
			return nil, status.Errorf(codes.Internal, "failed to map Subscription response: %v", err)
		}
		if err := s.enrichSubscription(ctx, item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *SubscriptionsServer) listAllSubscriptions(ctx context.Context) ([]*privatev1.Subscription, error) {
	const pageSize int32 = 100
	var items []*privatev1.Subscription
	var lastID string
	for {
		request := privatev1.SubscriptionsListRequest_builder{Limit: proto.Int32(pageSize)}
		if lastID != "" {
			// Each page sees currently committed rows after the last ID read.
			// Changes to earlier IDs do not shift or repeat later pages.
			request.Filter = proto.String("this.id > " + strconv.Quote(lastID))
		}
		response, err := s.delegate.List(withPublicAPIView(ctx), request.Build())
		if err != nil {
			return nil, err
		}
		page := response.GetItems()
		if len(page) == 0 {
			return items, nil
		}
		newLastID := page[len(page)-1].GetId()
		if newLastID <= lastID {
			return nil, status.Error(codes.Internal, "private subscription pages are not ordered by ID")
		}
		items = append(items, page...)
		lastID = newLastID
		if len(page) < int(pageSize) {
			return items, nil
		}
	}
}

func (s *SubscriptionsServer) Get(ctx context.Context, request *publicv1.SubscriptionsGetRequest) (*publicv1.SubscriptionsGetResponse, error) {
	if err := modelcatalog.ValidateSubscriptionID(request.GetId()); err != nil {
		return nil, err
	}
	privateResponse, err := s.delegate.Get(withPublicAPIView(ctx), &privatev1.SubscriptionsGetRequest{Id: request.GetId()})
	if err != nil {
		return nil, err
	}
	object := &publicv1.Subscription{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), object); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Subscription response: %v", err)
	}
	if err := s.enrichSubscription(ctx, object); err != nil {
		return nil, err
	}
	policies, registrations, err := s.responseStatusDetails(object)
	if err != nil {
		return nil, err
	}
	// Existing clients read the policies and registrations from the response
	// rather than from the status.
	return publicv1.SubscriptionsGetResponse_builder{
		Object:             object,
		AuthPolicies:       policies,
		ModelRegistrations: registrations,
	}.Build(), nil
}

func (s *SubscriptionsServer) Create(ctx context.Context, request *publicv1.SubscriptionsCreateRequest) (*publicv1.SubscriptionsCreateResponse, error) {
	object := request.GetObject()
	if object == nil {
		return nil, status.Error(codes.InvalidArgument, "object is required")
	}
	id := modelcatalog.SubscriptionID(object)
	if err := modelcatalog.ValidateSubscriptionID(id); err != nil {
		return nil, err
	}
	if err := validateSubscriptionSchema(object.GetSpec()); err != nil {
		return nil, err
	}
	if object.GetMetadata() == nil || object.GetMetadata().GetName() != id {
		return nil, status.Error(codes.InvalidArgument, "id must match metadata.name")
	}
	if err := modelcatalog.ValidateSubscriptionMetadata(object.GetMetadata()); err != nil {
		return nil, err
	}
	if _, err := modelcatalog.QualifiedSubscriptionGroups(object.GetSpec()); err != nil {
		return nil, err
	}
	if err := s.validateSubscriptionTenant(ctx, object.GetSpec().GetOrganization().GetId()); err != nil {
		return nil, err
	}
	if err := s.validateSubscriptionModels(ctx, object); err != nil {
		return nil, err
	}
	publicObject := modelcatalog.CleanSubscriptionOutputFields(proto.Clone(object).(*publicv1.Subscription))
	// The system assigns the ID from metadata.name when the client omits it.
	publicObject.Id = id
	privateObject := &privatev1.Subscription{}
	if err := s.inMapper.Copy(ctx, publicObject, privateObject); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "failed to map Subscription request: %v", err)
	}
	privateObject.GetMetadata().SetTenant(auth.SharedTenant)
	privateResponse, err := s.delegate.Create(withPublicAPIView(ctx), &privatev1.SubscriptionsCreateRequest{Object: privateObject})
	if err != nil {
		return nil, err
	}
	created := &publicv1.Subscription{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), created); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Subscription response: %v", err)
	}
	if err := s.enrichSubscription(ctx, created); err != nil {
		return nil, err
	}
	policies, _, err := s.responseStatusDetails(created)
	if err != nil {
		return nil, err
	}
	// Existing clients read the managed policy from the response.
	return publicv1.SubscriptionsCreateResponse_builder{
		Object:     created,
		AuthPolicy: policies[0],
	}.Build(), nil
}

func (s *SubscriptionsServer) Update(ctx context.Context, request *publicv1.SubscriptionsUpdateRequest) (*publicv1.SubscriptionsUpdateResponse, error) {
	object := request.GetObject()
	if object == nil || object.GetMetadata() == nil {
		return nil, status.Error(codes.InvalidArgument, "object and object.metadata are required")
	}
	id := modelcatalog.SubscriptionID(object)
	if err := modelcatalog.ValidateSubscriptionID(id); err != nil {
		return nil, err
	}
	if object.GetMetadata().GetName() != id {
		return nil, status.Error(codes.InvalidArgument, "id must match metadata.name")
	}
	paths, err := modelcatalog.SubscriptionUpdatePaths(request.GetUpdateMask(), object)
	if err != nil {
		return nil, err
	}
	// The write always locks on the version it merged with, so a concurrent
	// change to an unselected label or annotation key is never reverted.
	// Callers that did not ask for a lock get the merge retried instead.
	for attempt := 1; ; attempt++ {
		response, err := s.updateOnce(ctx, request, id, paths)
		if request.GetLock() || status.Code(err) != codes.Aborted || attempt == subscriptionUpdateAttempts {
			return response, err
		}
	}
}

// updateOnce merges the request into the current Subscription and writes it
// locked on the version that was read.
func (s *SubscriptionsServer) updateOnce(
	ctx context.Context, request *publicv1.SubscriptionsUpdateRequest, id string, paths modelcatalog.SubscriptionPaths,
) (*publicv1.SubscriptionsUpdateResponse, error) {
	object := request.GetObject()
	privateCurrent, err := s.delegate.Get(withPublicAPIView(ctx), &privatev1.SubscriptionsGetRequest{Id: id})
	if err != nil {
		return nil, err
	}
	current := &publicv1.Subscription{}
	if err := s.outMapper.Copy(ctx, privateCurrent.GetObject(), current); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map current Subscription: %v", err)
	}
	if request.GetLock() && object.GetMetadata().GetVersion() != current.GetMetadata().GetVersion() {
		return nil, status.Errorf(codes.Aborted, "Subscription %q has changed; fetch the latest version and retry", id)
	}
	candidate := modelcatalog.MergeSubscription(current, object, paths)
	candidate.GetMetadata().SetVersion(current.GetMetadata().GetVersion())
	if err := modelcatalog.ValidateSubscriptionMetadata(candidate.GetMetadata()); err != nil {
		return nil, err
	}
	if paths.AnySpec() {
		if err := validateSubscriptionSchema(candidate.GetSpec()); err != nil {
			return nil, err
		}
		if _, err := modelcatalog.QualifiedSubscriptionGroups(candidate.GetSpec()); err != nil {
			return nil, err
		}
		if err := modelcatalog.ValidateSubscriptionOrganizationImmutable(current.GetSpec(), candidate.GetSpec()); err != nil {
			return nil, err
		}
		if err := s.validateSubscriptionTenant(ctx, candidate.GetSpec().GetOrganization().GetId()); err != nil {
			return nil, err
		}
		if err := s.validateSubscriptionModels(ctx, candidate); err != nil {
			return nil, err
		}
	}
	maskPaths := subscriptionDAOUpdateMask(paths)
	if len(maskPaths) == 0 {
		if err := s.enrichSubscription(ctx, current); err != nil {
			return nil, err
		}
		return publicv1.SubscriptionsUpdateResponse_builder{Object: current}.Build(), nil
	}
	privateObject := &privatev1.Subscription{}
	if err := s.inMapper.Copy(ctx, modelcatalog.CleanSubscriptionOutputFields(candidate), privateObject); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "failed to map Subscription request: %v", err)
	}
	privateResponse, err := s.delegate.Update(withPublicAPIView(ctx), &privatev1.SubscriptionsUpdateRequest{
		Object: privateObject, UpdateMask: &fieldmaskpb.FieldMask{Paths: maskPaths}, Lock: true,
	})
	if err != nil {
		return nil, err
	}
	updated := &publicv1.Subscription{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), updated); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map Subscription response: %v", err)
	}
	if err := s.enrichSubscription(ctx, updated); err != nil {
		return nil, err
	}
	return publicv1.SubscriptionsUpdateResponse_builder{Object: updated}.Build(), nil
}

func (s *SubscriptionsServer) Delete(ctx context.Context, request *publicv1.SubscriptionsDeleteRequest) (*publicv1.SubscriptionsDeleteResponse, error) {
	if err := modelcatalog.ValidateSubscriptionID(request.GetId()); err != nil {
		return nil, err
	}
	privateResponse, err := s.delegate.Delete(withPublicAPIView(ctx), &privatev1.SubscriptionsDeleteRequest{
		Id: request.GetId(), ResourceVersion: request.GetResourceVersion(),
	})
	if err != nil {
		return nil, err
	}
	deleted := &publicv1.Subscription{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), deleted); err != nil {
		return nil, status.Errorf(codes.Internal, "failed to map deleted Subscription response: %v", err)
	}
	s.fillModelRefNamespaces(deleted)
	return publicv1.SubscriptionsDeleteResponse_builder{Object: deleted}.Build(), nil
}

// responseStatusDetails returns the AuthPolicies and ModelRegistrations that
// the Get and Create responses carry for existing clients: the observed ones
// or, until the controller observes them, the desired ones. The status of the
// object holds only what the controller observed.
func (s *SubscriptionsServer) responseStatusDetails(
	object *publicv1.Subscription,
) ([]*publicv1.AuthPolicy, []*publicv1.ModelRegistration, error) {
	policies := object.GetStatus().GetAuthPolicies()
	if len(policies) == 0 {
		policy, err := modelcatalog.DesiredSubscriptionAuthPolicy(object, s.namespace)
		if err != nil {
			return nil, nil, status.Errorf(codes.Internal, "build AuthPolicy of stored Subscription %q: %s",
				modelcatalog.SubscriptionID(object), status.Convert(err).Message())
		}
		policies = []*publicv1.AuthPolicy{policy}
	}
	registrations := object.GetStatus().GetModelRegistrations()
	if len(registrations) == 0 {
		registrations = modelcatalog.SubscriptionModelRegistrations(object, s.namespace, nil)
	}
	return policies, registrations, nil
}

// validateSubscriptionSchema applies the proto validation rules of the spec,
// so the public server rejects an invalid spec before it looks up the Tenant
// and models. The private server validates the stored object again.
func validateSubscriptionSchema(spec *publicv1.SubscriptionSpec) error {
	if spec == nil {
		return status.Error(codes.InvalidArgument, "spec is required")
	}
	if err := protovalidate.Validate(spec); err != nil {
		return status.Errorf(codes.InvalidArgument, "validation failed: %s", err)
	}
	return nil
}

// subscriptionDAOUpdateMask translates the selected update paths into the
// update mask of the private server.
func subscriptionDAOUpdateMask(paths modelcatalog.SubscriptionPaths) []string {
	var result []string
	if paths.Labels() {
		result = append(result, "metadata.labels")
	}
	if paths.Annotations() {
		result = append(result, "metadata.annotations")
	}
	if paths.WholeSpec() {
		return append(result, "spec")
	}
	for _, field := range []struct {
		selected bool
		path     string
	}{
		{paths.Owner(), "spec.owner"},
		{paths.ModelRefs(), "spec.model_refs"},
		{paths.Priority(), "spec.priority"},
		{paths.Organization(), "spec.organization"},
		{paths.InferencePriority(), "spec.inference_priority"},
		{paths.Guardrails(), "spec.guardrails"},
	} {
		if field.selected {
			result = append(result, field.path)
		}
	}
	return result
}

type subscriptionFilter struct {
	src string
	prg cel.Program
}

func compileSubscriptionFilter(src string) (*subscriptionFilter, error) {
	if strings.TrimSpace(src) == "" {
		return nil, nil
	}
	message := &publicv1.Subscription{}
	name := string(message.ProtoReflect().Descriptor().FullName())
	env, err := cel.NewEnv(cel.Types(message), cel.Variable("this", cel.ObjectType(name)), cel.Variable("now", cel.TimestampType), ext.Strings())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "create subscription CEL environment: %v", err)
	}
	ast, issues := env.Compile(src)
	if issues.Err() != nil {
		return nil, status.Errorf(codes.InvalidArgument, "filter %s is not a valid CEL expression: %v", src, issues.Err())
	}
	// Public filters must not probe reserved metadata, see FILTER.md.
	if dao.ContainsReservedMetadataReference(ast.NativeRep().Expr()) {
		return nil, status.Errorf(codes.InvalidArgument, "filter %s references reserved metadata", src)
	}
	if out := ast.OutputType(); !out.IsExactType(cel.BoolType) && !out.IsExactType(cel.DynType) {
		return nil, status.Errorf(codes.InvalidArgument, "filter %s must evaluate to a bool, not %s", src, out)
	}
	prg, err := env.Program(ast, cel.CostLimit(1_000_000), cel.InterruptCheckFrequency(100))
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "filter %s is not a valid CEL expression: %v", src, err)
	}
	return &subscriptionFilter{src: src, prg: prg}, nil
}

func (f *subscriptionFilter) Match(ctx context.Context, object *publicv1.Subscription, now time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, status.FromContextError(ctx.Err()).Err()
	}
	value, _, err := f.prg.ContextEval(ctx, map[string]any{"this": object, "now": now})
	if err != nil {
		if ctx.Err() != nil {
			return false, status.FromContextError(ctx.Err()).Err()
		}
		return false, status.Errorf(codes.InvalidArgument, "filter %s failed on %q: %v", f.src, modelcatalog.SubscriptionID(object), err)
	}
	matched, ok := value.Value().(bool)
	if !ok {
		return false, status.Errorf(codes.InvalidArgument, "filter %s must evaluate to a bool", f.src)
	}
	return matched, nil
}

const (
	subscriptionOrderID       = "id"
	subscriptionOrderPriority = "priority"
)

// parseSubscriptionOrder returns the sort key, id or priority, and whether the
// order is descending. metadata.name sorts as id because the two are equal.
func parseSubscriptionOrder(order string) (key string, descending bool, err error) {
	key = strings.TrimSpace(order)
	descending = strings.HasPrefix(key, "-")
	key = strings.TrimPrefix(key, "-")
	switch key {
	case "", "id", "metadata.name":
		return subscriptionOrderID, descending, nil
	case "priority":
		return subscriptionOrderPriority, descending, nil
	default:
		return "", false, status.Errorf(codes.InvalidArgument, "order %q is not supported; allowed values: id, -id, priority, -priority, metadata.name, -metadata.name", order)
	}
}

func orderSubscriptions(items []*publicv1.Subscription, order string) error {
	key, desc, err := parseSubscriptionOrder(order)
	if err != nil {
		return err
	}
	switch key {
	case subscriptionOrderID:
		sort.SliceStable(items, func(i, j int) bool {
			a, b := modelcatalog.SubscriptionID(items[i]), modelcatalog.SubscriptionID(items[j])
			if desc {
				return a > b
			}
			return a < b
		})
	case subscriptionOrderPriority:
		sort.SliceStable(items, func(i, j int) bool {
			a, b := items[i].GetSpec().GetPriority(), items[j].GetSpec().GetPriority()
			if a != b {
				if desc {
					return a > b
				}
				return a < b
			}
			return modelcatalog.SubscriptionID(items[i]) < modelcatalog.SubscriptionID(items[j])
		})
	}
	return nil
}
