/*
Copyright (c) 2026 Red Hat Inc.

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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// PriceEstimatesServerBuilder builds the public estimate wrapper.
type PriceEstimatesServerBuilder struct {
	logger            *slog.Logger
	provider          *billing.Provider
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
}

// PriceEstimatesServer adds tenant scoping to the private estimate service.
type PriceEstimatesServer struct {
	publicv1.UnimplementedPriceEstimatesServer
	delegate  *PrivatePriceEstimatesServer
	inMapper  *GenericMapper[*publicv1.PriceEstimatesCreateRequest, *privatev1.PriceEstimatesCreateRequest]
	outMapper *GenericMapper[*privatev1.PriceEstimate, *publicv1.PriceEstimate]
}

var _ publicv1.PriceEstimatesServer = (*PriceEstimatesServer)(nil)

// NewPriceEstimatesServer starts building the public estimate wrapper.
func NewPriceEstimatesServer() *PriceEstimatesServerBuilder {
	return &PriceEstimatesServerBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *PriceEstimatesServerBuilder) SetLogger(value *slog.Logger) *PriceEstimatesServerBuilder {
	b.logger = value
	return b
}

// SetProvider sets the billing provider. This is mandatory.
func (b *PriceEstimatesServerBuilder) SetProvider(value *billing.Provider) *PriceEstimatesServerBuilder {
	b.provider = value
	return b
}

// SetTenancyLogic sets the tenancy logic used by the private server. This is mandatory.
func (b *PriceEstimatesServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PriceEstimatesServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the registerer forwarded to the private delegate.
func (b *PriceEstimatesServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PriceEstimatesServerBuilder {
	b.metricsRegisterer = value
	return b
}

// Build constructs the public wrapper and its private delegate.
func (b *PriceEstimatesServerBuilder) Build() (*PriceEstimatesServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.provider == nil {
		return nil, errors.New("provider is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	inMapper, err := NewGenericMapper[*publicv1.PriceEstimatesCreateRequest, *privatev1.PriceEstimatesCreateRequest]().
		SetLogger(b.logger).SetStrict(true).Build()
	if err != nil {
		return nil, err
	}
	outMapper, err := NewGenericMapper[*privatev1.PriceEstimate, *publicv1.PriceEstimate]().
		SetLogger(b.logger).SetStrict(false).Build()
	if err != nil {
		return nil, err
	}
	delegate, err := NewPrivatePriceEstimatesServer().
		SetLogger(b.logger).SetProvider(b.provider).SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).Build()
	if err != nil {
		return nil, err
	}
	return &PriceEstimatesServer{delegate: delegate, inMapper: inMapper, outMapper: outMapper}, nil
}

func (s *PriceEstimatesServer) Create(ctx context.Context,
	request *publicv1.PriceEstimatesCreateRequest) (*publicv1.PriceEstimatesCreateResponse, error) {
	if request == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	tenantID, err := s.authorizedTenant(ctx, request.GetTenantId())
	if err != nil {
		return nil, err
	}
	privateRequest := &privatev1.PriceEstimatesCreateRequest{}
	if err := s.inMapper.Copy(ctx, request, privateRequest); err != nil {
		return nil, status.Error(codes.InvalidArgument, "request is invalid")
	}
	privateRequest.SetTenantId(tenantID)
	privateResponse, err := s.delegate.Create(ctx, privateRequest)
	if err != nil {
		return nil, err
	}
	object := &publicv1.PriceEstimate{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), object); err != nil {
		return nil, status.Error(codes.Internal, "failed to map price estimate")
	}
	return publicv1.PriceEstimatesCreateResponse_builder{Object: object}.Build(), nil
}

// authorizedTenant: universal callers must name tenant_id, finite callers may only repeat their own, others are denied.
func (s *PriceEstimatesServer) authorizedTenant(ctx context.Context, requested string) (string, error) {
	subject := auth.SubjectFromContext(ctx)
	if !subject.Tenants.Finite() {
		if requested == "" {
			return "", status.Error(codes.InvalidArgument, "tenant_id is required for an admin preview")
		}
		if !subject.Tenants.Contains(requested) {
			return "", status.Error(codes.PermissionDenied, "tenant is not authorized")
		}
		return requested, nil
	}
	tenantID := subject.Tenant
	if tenantID == "" {
		visible := subject.Tenants.Inclusions()
		if len(visible) != 1 {
			return "", status.Error(codes.PermissionDenied, "tenant context is ambiguous")
		}
		tenantID = visible[0]
	}
	if !subject.Tenants.Contains(tenantID) || (requested != "" && requested != tenantID) {
		return "", status.Error(codes.PermissionDenied, "tenant is not authorized")
	}
	return tenantID, nil
}
