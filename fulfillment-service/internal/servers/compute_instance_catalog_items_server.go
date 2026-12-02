/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type ComputeInstanceCatalogItemsServerBuilder struct {
	logger            *slog.Logger
	provider          *billing.Provider
	pricingResolver   catalogPricingResolver
	pricer            *pricing.CatalogPricer
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
}

var _ publicv1.ComputeInstanceCatalogItemsServer = (*ComputeInstanceCatalogItemsServer)(nil)

type ComputeInstanceCatalogItemsServer struct {
	publicv1.UnimplementedComputeInstanceCatalogItemsServer

	logger          *slog.Logger
	pricingResolver catalogPricingResolver
	pricer          *pricing.CatalogPricer
	pricingMetrics  *catalogPricingMetrics
	delegate        *PrivateComputeInstanceCatalogItemsServer
	inMapper        *GenericMapper[*publicv1.ComputeInstanceCatalogItem, *privatev1.ComputeInstanceCatalogItem]
	outMapper       *GenericMapper[*privatev1.ComputeInstanceCatalogItem, *publicv1.ComputeInstanceCatalogItem]
}

func NewComputeInstanceCatalogItemsServer() *ComputeInstanceCatalogItemsServerBuilder {
	return &ComputeInstanceCatalogItemsServerBuilder{}
}

func (b *ComputeInstanceCatalogItemsServerBuilder) SetLogger(value *slog.Logger) *ComputeInstanceCatalogItemsServerBuilder {
	b.logger = value
	return b
}

// SetProvider sets the billing provider used for optional catalog pricing.
func (b *ComputeInstanceCatalogItemsServerBuilder) SetProvider(value *billing.Provider) *ComputeInstanceCatalogItemsServerBuilder {
	b.provider = value
	return b
}

// SetPricingResolver replaces the optional resolver used to enrich catalog reads.
func (b *ComputeInstanceCatalogItemsServerBuilder) SetPricingResolver(value catalogPricingResolver) *ComputeInstanceCatalogItemsServerBuilder {
	b.pricingResolver = value
	return b
}

// SetCatalogPricer sets the pricer that owns the pricing cache and the budgets of catalog reads. Nil keeps the default.
func (b *ComputeInstanceCatalogItemsServerBuilder) SetCatalogPricer(value *pricing.CatalogPricer) *ComputeInstanceCatalogItemsServerBuilder {
	b.pricer = value
	return b
}

func (b *ComputeInstanceCatalogItemsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *ComputeInstanceCatalogItemsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *ComputeInstanceCatalogItemsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *ComputeInstanceCatalogItemsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *ComputeInstanceCatalogItemsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *ComputeInstanceCatalogItemsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *ComputeInstanceCatalogItemsServerBuilder) Build() (result *ComputeInstanceCatalogItemsServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	pricer, pricingResolver, pricingMetrics, err := newCatalogPricingSupport(b.logger, b.provider, b.pricer,
		b.pricingResolver, b.metricsRegisterer)
	if err != nil {
		return
	}

	inMapper, err := NewGenericMapper[*publicv1.ComputeInstanceCatalogItem, *privatev1.ComputeInstanceCatalogItem]().
		SetLogger(b.logger).
		SetStrict(true).
		AddIgnoredFields("pricing").
		Build()
	if err != nil {
		return
	}
	outMapper, err := newPublicMapper[*privatev1.ComputeInstanceCatalogItem, *publicv1.ComputeInstanceCatalogItem](
		b.logger, b.tenancyLogic, "pricing")
	if err != nil {
		return
	}

	delegate, err := NewPrivateComputeInstanceCatalogItemsServer().
		SetLogger(b.logger).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc((*publicv1.ComputeInstanceCatalogItem)(nil).ProtoReflect().Descriptor()).
		Build()
	if err != nil {
		return
	}

	result = &ComputeInstanceCatalogItemsServer{
		logger:          b.logger,
		pricingResolver: pricingResolver,
		pricer:          pricer,
		pricingMetrics:  pricingMetrics,
		delegate:        delegate,
		inMapper:        inMapper,
		outMapper:       outMapper,
	}
	return
}

func (s *ComputeInstanceCatalogItemsServer) List(ctx context.Context,
	request *publicv1.ComputeInstanceCatalogItemsListRequest) (response *publicv1.ComputeInstanceCatalogItemsListResponse, err error) {
	ctx = withPublicAPIView(ctx)
	privateRequest := &privatev1.ComputeInstanceCatalogItemsListRequest{}
	privateRequest.SetOffset(request.GetOffset())
	if request.HasLimit() {
		privateRequest.SetLimit(request.GetLimit())
	}
	privateRequest.SetFilter(request.GetFilter())
	privateRequest.SetOrder(request.GetOrder())

	privateResponse, err := s.delegate.List(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	privateItems := privateResponse.GetItems()
	if ctx, err = s.outMapper.prepareSecretReferenceLookups(ctx, privateItems...); err != nil {
		s.logger.ErrorContext(ctx, "Failed to resolve Secret reference metadata for public projection", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process compute instance catalog items")
	}
	publicItems := make([]*publicv1.ComputeInstanceCatalogItem, len(privateItems))
	inputs := make([]catalogPricingInput, len(privateItems))
	for i, privateItem := range privateItems {
		publicItem := &publicv1.ComputeInstanceCatalogItem{}
		err = s.outMapper.Copy(ctx, privateItem, publicItem)
		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to map private compute instance catalog item to public", slog.Any("error", err))
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process compute instance catalog items")
		}
		inputs[i] = computeInstanceCatalogPricingInput(privateItem)
		publicItems[i] = publicItem
	}
	pricings := priceCatalogItems(ctx, s.pricingResolver, s.pricer, s.pricingMetrics, inputs)
	for i, publicItem := range publicItems {
		if pricings[i] != nil {
			publicItem.SetPricing(pricings[i])
		}
	}

	response = &publicv1.ComputeInstanceCatalogItemsListResponse{}
	response.SetSize(privateResponse.GetSize())
	response.SetTotal(privateResponse.GetTotal())
	response.SetItems(publicItems)
	return
}

func (s *ComputeInstanceCatalogItemsServer) Get(ctx context.Context,
	request *publicv1.ComputeInstanceCatalogItemsGetRequest) (response *publicv1.ComputeInstanceCatalogItemsGetResponse, err error) {
	privateRequest := &privatev1.ComputeInstanceCatalogItemsGetRequest{}
	privateRequest.SetId(request.GetId())

	privateResponse, err := s.delegate.Get(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	publicCatalogItem := &publicv1.ComputeInstanceCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), publicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private compute instance catalog item to public", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process compute instance catalog item")
	}
	pricings := priceCatalogItems(ctx, s.pricingResolver, s.pricer, s.pricingMetrics,
		[]catalogPricingInput{computeInstanceCatalogPricingInput(privateResponse.GetObject())})
	if pricings[0] != nil {
		publicCatalogItem.SetPricing(pricings[0])
	}

	response = &publicv1.ComputeInstanceCatalogItemsGetResponse{}
	response.SetObject(publicCatalogItem)
	return
}

func (s *ComputeInstanceCatalogItemsServer) Create(ctx context.Context,
	request *publicv1.ComputeInstanceCatalogItemsCreateRequest) (response *publicv1.ComputeInstanceCatalogItemsCreateResponse, err error) {
	ctx = withPublicAPIView(ctx)
	publicCatalogItem := request.GetObject()
	if publicCatalogItem == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
		return
	}
	privateCatalogItem := &privatev1.ComputeInstanceCatalogItem{}
	err = s.inMapper.Copy(ctx, publicCatalogItem, privateCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map public compute instance catalog item to private", slog.Any("error", err))
		err = publicInputMappingError(err, "failed to process compute instance catalog item")
		return
	}

	privateRequest := &privatev1.ComputeInstanceCatalogItemsCreateRequest{}
	privateRequest.SetObject(privateCatalogItem)
	privateResponse, err := s.delegate.Create(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	createdPublicCatalogItem := &publicv1.ComputeInstanceCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), createdPublicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private compute instance catalog item to public", slog.Any("error", err))
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process compute instance catalog item")
		return
	}

	response = &publicv1.ComputeInstanceCatalogItemsCreateResponse{}
	response.SetObject(createdPublicCatalogItem)
	response.SetWarnings(privateResponse.GetWarnings())
	return
}

func (s *ComputeInstanceCatalogItemsServer) Update(ctx context.Context,
	request *publicv1.ComputeInstanceCatalogItemsUpdateRequest) (response *publicv1.ComputeInstanceCatalogItemsUpdateResponse, err error) {
	ctx = withPublicAPIView(ctx)
	if err := validatePublicObjectMetadata(request.GetObject()); err != nil {
		return nil, err
	}

	publicCatalogItem := request.GetObject()
	if publicCatalogItem == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
		return
	}
	id := publicCatalogItem.GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}
	if request.GetLock() && publicCatalogItem.GetMetadata() == nil {
		return nil, grpcstatus.Errorf(grpccodes.Aborted, "object with identifier '%s' has no requested version", id)
	}

	privateCatalogItem := &privatev1.ComputeInstanceCatalogItem{}
	err = s.inMapper.Copy(ctx, publicCatalogItem, privateCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map public compute instance catalog item to private", slog.Any("error", err))
		return nil, publicInputMappingError(err, "failed to process compute instance catalog item")
	}

	if request.GetUpdateMask() == nil && privateCatalogItem.GetMetadata() == nil {
		// A nil-mask update without metadata would clear the stored name, labels and annotations, so copy
		// them from the locked row.
		current, err := getLockedReferenceResource(ctx, s.delegate.generic.dao, id)
		if err != nil {
			return nil, resourceLookupError(err, "catalog item", id, "", grpccodes.NotFound)
		}
		privateCatalogItem.SetMetadata(cloneMessage(current.GetMetadata()))
	}

	privateRequest := &privatev1.ComputeInstanceCatalogItemsUpdateRequest{}
	privateRequest.SetObject(privateCatalogItem)
	privateRequest.SetUpdateMask(request.GetUpdateMask())
	privateRequest.SetLock(request.GetLock())
	privateResponse, err := s.delegate.Update(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	updatedPublicCatalogItem := &publicv1.ComputeInstanceCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), updatedPublicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private compute instance catalog item to public", slog.Any("error", err))
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process compute instance catalog item")
		return
	}

	response = &publicv1.ComputeInstanceCatalogItemsUpdateResponse{}
	response.SetObject(updatedPublicCatalogItem)
	response.SetWarnings(privateResponse.GetWarnings())
	return
}

func (s *ComputeInstanceCatalogItemsServer) Delete(ctx context.Context,
	request *publicv1.ComputeInstanceCatalogItemsDeleteRequest) (response *publicv1.ComputeInstanceCatalogItemsDeleteResponse, err error) {
	privateRequest := &privatev1.ComputeInstanceCatalogItemsDeleteRequest{}
	privateRequest.SetId(request.GetId())

	privateResponse, err := s.delegate.Delete(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	publicCatalogItem := &publicv1.ComputeInstanceCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), publicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private compute instance catalog item to public", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process compute instance catalog item")
	}

	// Create the public response:
	response = &publicv1.ComputeInstanceCatalogItemsDeleteResponse{}
	response.SetObject(publicCatalogItem)
	return
}
