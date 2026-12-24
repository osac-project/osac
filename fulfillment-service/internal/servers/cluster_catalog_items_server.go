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
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type ClusterCatalogItemsServerBuilder struct {
	logger            *slog.Logger
	pricing           *CatalogPricing
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
}

var _ publicv1.ClusterCatalogItemsServer = (*ClusterCatalogItemsServer)(nil)

type ClusterCatalogItemsServer struct {
	publicv1.UnimplementedClusterCatalogItemsServer

	logger    *slog.Logger
	pricing   *CatalogPricing
	delegate  *PrivateClusterCatalogItemsServer
	inMapper  *GenericMapper[*publicv1.ClusterCatalogItem, *privatev1.ClusterCatalogItem]
	outMapper *GenericMapper[*privatev1.ClusterCatalogItem, *publicv1.ClusterCatalogItem]
}

func NewClusterCatalogItemsServer() *ClusterCatalogItemsServerBuilder {
	return &ClusterCatalogItemsServerBuilder{}
}

func (b *ClusterCatalogItemsServerBuilder) SetLogger(value *slog.Logger) *ClusterCatalogItemsServerBuilder {
	b.logger = value
	return b
}

// SetCatalogPricing sets the component that prices the catalog reads. This is mandatory.
func (b *ClusterCatalogItemsServerBuilder) SetCatalogPricing(value *CatalogPricing) *ClusterCatalogItemsServerBuilder {
	b.pricing = value
	return b
}

func (b *ClusterCatalogItemsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *ClusterCatalogItemsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *ClusterCatalogItemsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *ClusterCatalogItemsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *ClusterCatalogItemsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *ClusterCatalogItemsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *ClusterCatalogItemsServerBuilder) Build() (result *ClusterCatalogItemsServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.pricing == nil {
		err = errors.New("catalog pricing is mandatory")
		return
	}

	inMapper, err := NewGenericMapper[*publicv1.ClusterCatalogItem, *privatev1.ClusterCatalogItem]().
		SetLogger(b.logger).
		SetStrict(true).
		AddIgnoredFields("pricing").
		Build()
	if err != nil {
		return
	}
	outMapper, err := newPublicMapper[*privatev1.ClusterCatalogItem, *publicv1.ClusterCatalogItem](
		b.logger, b.tenancyLogic, "pricing")
	if err != nil {
		return
	}

	delegate, err := NewPrivateClusterCatalogItemsServer().
		SetLogger(b.logger).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc((*publicv1.ClusterCatalogItem)(nil).ProtoReflect().Descriptor()).
		Build()
	if err != nil {
		return
	}

	result = &ClusterCatalogItemsServer{
		logger:    b.logger,
		pricing:   b.pricing,
		delegate:  delegate,
		inMapper:  inMapper,
		outMapper: outMapper,
	}
	return
}

func (s *ClusterCatalogItemsServer) List(ctx context.Context,
	request *publicv1.ClusterCatalogItemsListRequest) (response *publicv1.ClusterCatalogItemsListResponse, err error) {
	ctx = withPublicAPIView(ctx)
	privateRequest := &privatev1.ClusterCatalogItemsListRequest{}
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
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog items")
	}
	publicItems := make([]*publicv1.ClusterCatalogItem, len(privateItems))
	inputs := make([]catalogPricingInput, len(privateItems))
	for i, privateItem := range privateItems {
		publicItem := &publicv1.ClusterCatalogItem{}
		err = s.outMapper.Copy(ctx, privateItem, publicItem)
		if err != nil {
			s.logger.ErrorContext(ctx, "Failed to map private cluster catalog item to public", slog.Any("error", err))
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog items")
		}
		inputs[i] = s.clusterCatalogPricingInput(privateItem)
		publicItems[i] = publicItem
	}
	response = &publicv1.ClusterCatalogItemsListResponse{}
	response.SetSize(privateResponse.GetSize())
	response.SetTotal(privateResponse.GetTotal())
	response.SetItems(publicItems)
	if err = s.pricing.PriceAfterCommit(ctx, inputs, func(pricings []*publicv1.CatalogItemPricing) {
		for i, publicItem := range publicItems {
			if pricings[i] != nil {
				publicItem.SetPricing(pricings[i])
			}
		}
	}); err != nil {
		s.logger.ErrorContext(ctx, "Failed to defer cluster catalog pricing until commit", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog items")
	}
	return
}

func (s *ClusterCatalogItemsServer) Get(ctx context.Context,
	request *publicv1.ClusterCatalogItemsGetRequest) (response *publicv1.ClusterCatalogItemsGetResponse, err error) {
	privateRequest := &privatev1.ClusterCatalogItemsGetRequest{}
	privateRequest.SetId(request.GetId())

	privateResponse, err := s.delegate.Get(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	publicCatalogItem := &publicv1.ClusterCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), publicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private cluster catalog item to public", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog item")
	}
	response = &publicv1.ClusterCatalogItemsGetResponse{}
	response.SetObject(publicCatalogItem)
	if err = s.pricing.PriceAfterCommit(ctx,
		[]catalogPricingInput{s.clusterCatalogPricingInput(privateResponse.GetObject())},
		func(pricings []*publicv1.CatalogItemPricing) {
			if pricings[0] != nil {
				publicCatalogItem.SetPricing(pricings[0])
			}
		}); err != nil {
		s.logger.ErrorContext(ctx, "Failed to defer cluster catalog pricing until commit", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog item")
	}
	return
}

func (s *ClusterCatalogItemsServer) Create(ctx context.Context,
	request *publicv1.ClusterCatalogItemsCreateRequest) (response *publicv1.ClusterCatalogItemsCreateResponse, err error) {
	ctx = withPublicAPIView(ctx)
	publicCatalogItem := request.GetObject()
	if publicCatalogItem == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
		return
	}
	privateCatalogItem := &privatev1.ClusterCatalogItem{}
	err = s.inMapper.Copy(ctx, publicCatalogItem, privateCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map public cluster catalog item to private", slog.Any("error", err))
		err = publicInputMappingError(err, "failed to process cluster catalog item")
		return
	}

	privateRequest := &privatev1.ClusterCatalogItemsCreateRequest{}
	privateRequest.SetObject(privateCatalogItem)
	privateResponse, err := s.delegate.Create(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	createdPublicCatalogItem := &publicv1.ClusterCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), createdPublicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private cluster catalog item to public", slog.Any("error", err))
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog item")
		return
	}

	response = &publicv1.ClusterCatalogItemsCreateResponse{}
	response.SetObject(createdPublicCatalogItem)
	return
}

func (s *ClusterCatalogItemsServer) Update(ctx context.Context,
	request *publicv1.ClusterCatalogItemsUpdateRequest) (response *publicv1.ClusterCatalogItemsUpdateResponse, err error) {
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

	privateCatalogItem := &privatev1.ClusterCatalogItem{}
	err = s.inMapper.Copy(ctx, publicCatalogItem, privateCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map public cluster catalog item to private", slog.Any("error", err))
		return nil, publicInputMappingError(err, "failed to process cluster catalog item")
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

	privateRequest := &privatev1.ClusterCatalogItemsUpdateRequest{}
	privateRequest.SetObject(privateCatalogItem)
	privateRequest.SetUpdateMask(request.GetUpdateMask())
	privateRequest.SetLock(request.GetLock())
	privateResponse, err := s.delegate.Update(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	updatedPublicCatalogItem := &publicv1.ClusterCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), updatedPublicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private cluster catalog item to public", slog.Any("error", err))
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog item")
		return
	}

	response = &publicv1.ClusterCatalogItemsUpdateResponse{}
	response.SetObject(updatedPublicCatalogItem)
	return
}

func (s *ClusterCatalogItemsServer) Delete(ctx context.Context,
	request *publicv1.ClusterCatalogItemsDeleteRequest) (response *publicv1.ClusterCatalogItemsDeleteResponse, err error) {
	privateRequest := &privatev1.ClusterCatalogItemsDeleteRequest{}
	privateRequest.SetId(request.GetId())

	privateResponse, err := s.delegate.Delete(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	publicCatalogItem := &publicv1.ClusterCatalogItem{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), publicCatalogItem)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private cluster catalog item to public", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process cluster catalog item")
	}

	// Create the public response:
	response = &publicv1.ClusterCatalogItemsDeleteResponse{}
	response.SetObject(publicCatalogItem)
	return
}
