/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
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
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// SpendStatusServerBuilder contains the data and logic needed to create a new public spend status server.
type SpendStatusServerBuilder struct {
	logger            *slog.Logger
	tenancyLogic      auth.TenancyLogic
	provider          *billing.Provider
	metricsRegisterer prometheus.Registerer
}

var _ publicv1.SpendStatusesServer = (*SpendStatusServer)(nil)

// SpendStatusServer is the public face of the spend status. It adds the boundary the private read doesn't have: a
// caller reads only a tenant they can see, and an invisible tenant is reported as missing. This is the one billing
// read with a public surface; every other billing service stays private and admin-only.
type SpendStatusServer struct {
	publicv1.UnimplementedSpendStatusesServer

	logger       *slog.Logger
	tenancyLogic auth.TenancyLogic
	delegate     privatev1.SpendStatusesServer
	outMapper    *GenericMapper[*privatev1.SpendStatus, *publicv1.SpendStatus]
}

// NewSpendStatusServer starts building the public spend status server.
func NewSpendStatusServer() *SpendStatusServerBuilder {
	return &SpendStatusServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *SpendStatusServerBuilder) SetLogger(value *slog.Logger) *SpendStatusServerBuilder {
	b.logger = value
	return b
}

// SetTenancyLogic sets the tenancy logic used to decide which tenants the caller can see. This is mandatory.
func (b *SpendStatusServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *SpendStatusServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetProvider sets the billing provider. This is mandatory.
func (b *SpendStatusServerBuilder) SetProvider(value *billing.Provider) *SpendStatusServerBuilder {
	b.provider = value
	return b
}

// SetMetricsRegisterer sets the Prometheus registerer. It is optional: the delegate records nothing without one.
func (b *SpendStatusServerBuilder) SetMetricsRegisterer(
	value prometheus.Registerer) *SpendStatusServerBuilder {
	b.metricsRegisterer = value
	return b
}

// Build validates that the logger, tenancy logic and provider were all set, builds the private delegate that makes
// the provider read, and returns the configured server.
func (b *SpendStatusServerBuilder) Build() (result *SpendStatusServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}
	if b.provider == nil {
		err = errors.New("provider is mandatory")
		return
	}
	outMapper, err := NewGenericMapper[*privatev1.SpendStatus, *publicv1.SpendStatus]().
		SetLogger(b.logger).
		SetStrict(false).
		Build()
	if err != nil {
		return
	}
	delegate, err := NewPrivateSpendStatusServer().
		SetLogger(b.logger).
		SetProvider(b.provider).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}
	result = &SpendStatusServer{
		logger:       b.logger,
		tenancyLogic: b.tenancyLogic,
		delegate:     delegate,
		outMapper:    outMapper,
	}
	return
}

// Get returns the spend status of one tenant the caller can see. A caller without total visibility who cannot see
// the tenant gets NotFound, the same answer a Get of another tenant's object gives, so the public read discloses
// neither the tenant's existence nor its billing state.
func (s *SpendStatusServer) Get(ctx context.Context,
	request *publicv1.SpendStatusesGetRequest) (response *publicv1.SpendStatusesGetResponse, err error) {
	tenant := request.GetTenant()
	if tenant == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "tenant is mandatory")
		return
	}
	visibility, err := s.tenancyLogic.DetermineVisibility(ctx)
	if err != nil {
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to determine the visible tenants")
		return
	}
	if !visibility.IsTotal() && !visibility.IsTenantVisible(tenant) {
		err = grpcstatus.Errorf(grpccodes.NotFound, "tenant '%s' doesn't exist", tenant)
		return
	}
	privateRequest := &privatev1.SpendStatusesGetRequest{}
	privateRequest.SetTenant(tenant)
	privateRequest.SetScope(privatev1.SpendStatusScope(request.GetScope()))
	privateResponse, err := s.delegate.Get(ctx, privateRequest)
	if err != nil {
		return nil, err
	}
	publicStatus := &publicv1.SpendStatus{}
	if err = s.outMapper.Copy(ctx, privateResponse.GetStatus(), publicStatus); err != nil {
		s.logger.ErrorContext(ctx, "Failed to map private spend status to public", slog.Any("error", err))
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process the spend status")
	}
	response = &publicv1.SpendStatusesGetResponse{}
	response.SetStatus(publicStatus)
	return
}
