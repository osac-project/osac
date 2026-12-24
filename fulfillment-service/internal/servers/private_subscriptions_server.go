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
	"sort"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	modelcatalog "github.com/osac-project/osac/fulfillment-service/internal/models"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type PrivateSubscriptionsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
	modelsServer      privatev1.ModelsServer
	tenantsServer     privatev1.TenantsServer
	namespace         string
}

var _ privatev1.SubscriptionsServer = (*PrivateSubscriptionsServer)(nil)

type PrivateSubscriptionsServer struct {
	privatev1.UnimplementedSubscriptionsServer
	generic       *GenericServer[*privatev1.Subscription]
	modelsServer  privatev1.ModelsServer
	tenantsServer privatev1.TenantsServer
	namespace     string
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

// SetModelsServer sets the Models server used to check that the models a
// created or changed Subscription references exist. The database enforces the
// references when the Subscription is saved.
func (b *PrivateSubscriptionsServerBuilder) SetModelsServer(value privatev1.ModelsServer) *PrivateSubscriptionsServerBuilder {
	b.modelsServer = value
	return b
}

// SetTenantsServer sets the Tenants server used to check that the Tenant named
// by spec.organization.id exists when a Subscription is created or changed.
func (b *PrivateSubscriptionsServerBuilder) SetTenantsServer(value privatev1.TenantsServer) *PrivateSubscriptionsServerBuilder {
	b.tenantsServer = value
	return b
}

// SetNamespace sets the namespace of the projected MaaS objects. Model
// references to it are stored with an empty namespace. The default is
// modelcatalog.DefaultSubscriptionNamespace.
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
	namespace := b.namespace
	if namespace == "" {
		namespace = modelcatalog.DefaultSubscriptionNamespace
	}
	return &PrivateSubscriptionsServer{
		generic:       generic,
		modelsServer:  b.modelsServer,
		tenantsServer: b.tenantsServer,
		namespace:     namespace,
	}, nil
}

func (s *PrivateSubscriptionsServer) List(ctx context.Context, request *privatev1.SubscriptionsListRequest) (*privatev1.SubscriptionsListResponse, error) {
	key, descending, err := parseSubscriptionOrder(request.GetOrder())
	if err != nil {
		return nil, err
	}
	if key == subscriptionOrderPriority {
		return s.listByPriority(ctx, request, descending)
	}
	// The ID always equals metadata.name, so both orders are the ID order.
	var response *privatev1.SubscriptionsListResponse
	err = s.generic.ListOrderedByID(ctx, request, &response, descending)
	return response, err
}

// listByPriority reads every matching Subscription, because the database pages
// only in ID order, then sorts by priority and ID and returns the page.
func (s *PrivateSubscriptionsServer) listByPriority(
	ctx context.Context, request *privatev1.SubscriptionsListRequest, descending bool,
) (*privatev1.SubscriptionsListResponse, error) {
	if request.GetOffset() < 0 {
		return nil, status.Error(codes.InvalidArgument, "offset must be non-negative")
	}
	if request.GetLimit() < 0 {
		return nil, status.Error(codes.InvalidArgument, "limit must be non-negative")
	}
	limit := defaultSubscriptionListLimit
	if request.HasLimit() {
		limit = min(request.GetLimit(), subscriptionListMaxDatabaseLimit)
	}
	const pageSize int32 = 100
	var items []*privatev1.Subscription
	var lastID string
	for {
		filter := strings.TrimSpace(request.GetFilter())
		if lastID != "" {
			after := "this.id > " + strconv.Quote(lastID)
			if filter == "" {
				filter = after
			} else {
				filter = "(" + filter + ") && " + after
			}
		}
		pageRequest := privatev1.SubscriptionsListRequest_builder{Limit: proto.Int32(pageSize), Filter: proto.String(filter)}.Build()
		var page *privatev1.SubscriptionsListResponse
		if err := s.generic.List(ctx, pageRequest, &page); err != nil {
			return nil, err
		}
		pageItems := page.GetItems()
		items = append(items, pageItems...)
		if len(pageItems) < int(pageSize) {
			break
		}
		lastID = pageItems[len(pageItems)-1].GetId()
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i].GetSpec().GetPriority(), items[j].GetSpec().GetPriority()
		if a != b {
			if descending {
				return a > b
			}
			return a < b
		}
		return items[i].GetId() < items[j].GetId()
	})
	if len(items) > math.MaxInt32 {
		return nil, status.Error(codes.ResourceExhausted, "subscription collection is too large for an int32 response")
	}
	start := min(int(request.GetOffset()), len(items))
	end := min(start+int(limit), len(items))
	pageItems := items[start:end]
	return privatev1.SubscriptionsListResponse_builder{
		Size:  int32(len(pageItems)), // #nosec G115 -- bounded by the check above
		Total: int32(len(items)),     // #nosec G115 -- bounded by the check above
		Items: pageItems,
	}.Build(), nil
}

func (s *PrivateSubscriptionsServer) Get(ctx context.Context, request *privatev1.SubscriptionsGetRequest) (*privatev1.SubscriptionsGetResponse, error) {
	if err := modelcatalog.ValidateSubscriptionID(request.GetId()); err != nil {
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
		if !slices.Contains(metadata.GetFinalizers(), modelcatalog.SubscriptionGitFinalizer) {
			metadata.SetFinalizers(append(metadata.GetFinalizers(), modelcatalog.SubscriptionGitFinalizer))
		}
		s.normalizeModelRefNamespaces(candidate)
		if err := s.validateSpecReferences(ctx, candidate); err != nil {
			return err
		}
		candidate.SetStatus(&privatev1.SubscriptionStatus{Phase: modelcatalog.SubscriptionPhasePending})
		return nil
	})
	return response, err
}

func (s *PrivateSubscriptionsServer) Update(ctx context.Context, request *privatev1.SubscriptionsUpdateRequest) (*privatev1.SubscriptionsUpdateResponse, error) {
	var response *privatev1.SubscriptionsUpdateResponse
	err := s.generic.UpdateWithCandidatePreparation(ctx, request, &response, func(ctx context.Context, current, candidate *privatev1.Subscription) error {
		// Status and finalizer updates leave the spec unchanged and stay
		// available to reconciliation.
		s.normalizeModelRefNamespaces(candidate)
		if proto.Equal(current.GetSpec(), candidate.GetSpec()) {
			return nil
		}
		oldID, newID := current.GetSpec().GetOrganization().GetId(), candidate.GetSpec().GetOrganization().GetId()
		if oldID != "" && oldID != newID {
			return status.Error(codes.InvalidArgument, "spec.organization.id is immutable")
		}
		return s.validateSpecReferences(ctx, candidate)
	})
	return response, err
}

// normalizeModelRefNamespaces stores references to models in the subscription
// namespace with an empty namespace. The database tracks those references, and
// the public server returns the effective namespace.
func (s *PrivateSubscriptionsServer) normalizeModelRefNamespaces(candidate *privatev1.Subscription) {
	for _, ref := range candidate.GetSpec().GetModelRefs() {
		if ref.GetNamespace() == s.namespace {
			ref.SetNamespace("")
		}
	}
}

// validateSpecReferences rejects owner groups that the Git projector cannot
// render, checks that the Tenant exists, and checks that the referenced models
// exist and are not being deleted.
func (s *PrivateSubscriptionsServer) validateSpecReferences(ctx context.Context, candidate *privatev1.Subscription) error {
	spec := candidate.GetSpec()
	if err := modelcatalog.ValidateSubscriptionOwnerGroups(spec.GetOwner().GetGroups(), spec.GetOrganization().GetId()); err != nil {
		return err
	}
	if s.tenantsServer != nil {
		if err := validateSubscriptionTenantExists(ctx, s.tenantsServer, spec.GetOrganization().GetId()); err != nil {
			return err
		}
	}
	if s.modelsServer == nil {
		return nil
	}
	return validateSubscriptionModelReferences(ctx, s.modelsServer, s.namespace, spec.GetModelRefs())
}

// validateSubscriptionTenantExists checks that the OSAC Tenant a Subscription
// is scoped to exists.
func validateSubscriptionTenantExists(ctx context.Context, tenantsServer privatev1.TenantsServer, tenantID string) error {
	if tenantID == "" {
		return status.Error(codes.InvalidArgument, "spec.organization.id is required")
	}
	response, err := tenantsServer.Get(ctx, privatev1.TenantsGetRequest_builder{Id: tenantID}.Build())
	if status.Code(err) == codes.NotFound {
		return status.Errorf(codes.FailedPrecondition, "Tenant %q does not exist", tenantID)
	}
	if err != nil {
		return err
	}
	if response == nil || response.GetObject() == nil {
		return status.Errorf(codes.Internal, "Tenant lookup for %q returned no object", tenantID)
	}
	return nil
}

// validateSubscriptionModelReferences checks that the models referenced in the
// subscription namespace exist and are not being deleted, so the caller gets a
// precise error. The database enforces the same rule when the Subscription is
// saved.
func validateSubscriptionModelReferences[R interface {
	GetName() string
	GetNamespace() string
}](ctx context.Context, modelsServer privatev1.ModelsServer, namespace string, refs []R) error {
	for index, ref := range refs {
		if ref.GetNamespace() != "" && ref.GetNamespace() != namespace {
			continue
		}
		response, err := modelsServer.Get(withPublicAPIView(ctx), privatev1.ModelsGetRequest_builder{Id: ref.GetName()}.Build())
		if status.Code(err) == codes.NotFound {
			return status.Errorf(codes.FailedPrecondition, "spec.model_refs[%d]: Model %q does not exist", index, ref.GetName())
		}
		if err != nil {
			return err
		}
		model := response.GetObject()
		if model == nil {
			return status.Errorf(codes.Internal, "Model lookup for %q returned no object", ref.GetName())
		}
		if model.GetMetadata().GetDeletionTimestamp() != nil {
			return status.Errorf(codes.FailedPrecondition, "spec.model_refs[%d]: Model %q is being deleted", index, ref.GetName())
		}
	}
	return nil
}

func (s *PrivateSubscriptionsServer) Delete(ctx context.Context, request *privatev1.SubscriptionsDeleteRequest) (*privatev1.SubscriptionsDeleteResponse, error) {
	if err := modelcatalog.ValidateSubscriptionID(request.GetId()); err != nil {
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
	var response *privatev1.SubscriptionsSignalResponse
	err := s.generic.Signal(ctx, request, &response)
	return response, err
}
