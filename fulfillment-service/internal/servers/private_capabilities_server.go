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
	"slices"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/services"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// PrivateCapabilitiesServerBuilder contains the data and logic needed to create a new private capabilities server.
type PrivateCapabilitiesServerBuilder struct {
	logger                   *slog.Logger
	authnTrustedTokenIssuers []string
	serviceFlags             *services.Flags
	provisioningEnabled      bool
	networkingCacheTTL       *time.Duration
}

var _ privatev1.CapabilitiesServer = (*PrivateCapabilitiesServer)(nil)

// PrivateCapabilitiesServer is the private server for capabilities, like the list of trusted access token issuers.
type PrivateCapabilitiesServer struct {
	privatev1.UnimplementedCapabilitiesServer

	logger                   *slog.Logger
	authnTrustedTokenIssuers []string
	serviceFlags             *services.Flags
	provisioningEnabled      bool
	networking               *networkingCapability
}

// NewPrivateCapabilitiesServer creates a builder that can then be used to configure and create a new private
// capabilities server.
func NewPrivateCapabilitiesServer() *PrivateCapabilitiesServerBuilder {
	return &PrivateCapabilitiesServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *PrivateCapabilitiesServerBuilder) SetLogger(value *slog.Logger) *PrivateCapabilitiesServerBuilder {
	b.logger = value
	return b
}

// SetServiceFlags sets the services advertised by the server.
func (b *PrivateCapabilitiesServerBuilder) SetServiceFlags(value *services.Flags) *PrivateCapabilitiesServerBuilder {
	b.serviceFlags = value
	return b
}

// SetNetworkingProvisioningEnabled sets the value of global.networking.provisioningEnabled that the startup checks
// compared with the value stored at the first start. The operator and the bare metal fulfillment operator read it.
func (b *PrivateCapabilitiesServerBuilder) SetNetworkingProvisioningEnabled(value bool) *PrivateCapabilitiesServerBuilder {
	b.provisioningEnabled = value
	return b
}

// SetNetworkingCacheTTL overrides how long the networking capability is served from memory. Zero disables the cache.
func (b *PrivateCapabilitiesServerBuilder) SetNetworkingCacheTTL(value time.Duration) *PrivateCapabilitiesServerBuilder {
	b.networkingCacheTTL = &value
	return b
}

// AddAuthnTrustedTokenIssuers adds a list of token issuers whose tokens are accepted by the server for
// authentication.
func (b *PrivateCapabilitiesServerBuilder) AddAuthnTrustedTokenIssuers(
	value ...string) *PrivateCapabilitiesServerBuilder {
	b.authnTrustedTokenIssuers = append(b.authnTrustedTokenIssuers, value...)
	return b
}

// Build uses the data stored in the builder to create a new private capabilities server.
func (b *PrivateCapabilitiesServerBuilder) Build() (result *PrivateCapabilitiesServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}

	authnTrustedTokenIssuers := slices.Clone(b.authnTrustedTokenIssuers)
	slices.Sort(authnTrustedTokenIssuers)
	authnTrustedTokenIssuers = slices.Compact(authnTrustedTokenIssuers)

	networking, err := newNetworkingCapability(b.logger, b.networkingCacheTTL, b.provisioningEnabled)
	if err != nil {
		return
	}

	result = &PrivateCapabilitiesServer{
		logger:                   b.logger,
		authnTrustedTokenIssuers: authnTrustedTokenIssuers,
		serviceFlags:             b.serviceFlags,
		provisioningEnabled:      b.provisioningEnabled,
		networking:               networking,
	}
	return
}

// Get is the implementation of the method that returns the capabilities of the server.
func (s *PrivateCapabilitiesServer) Get(ctx context.Context,
	request *privatev1.CapabilitiesGetRequest) (response *privatev1.CapabilitiesGetResponse, err error) {
	response = privatev1.CapabilitiesGetResponse_builder{
		Authn: &privatev1.AuthnCapabilities{
			TrustedTokenIssuers: s.authnTrustedTokenIssuers,
		},
		EnabledServices:               enabledPrivateServiceTiers(s.serviceFlags),
		NetworkingProvisioningEnabled: s.provisioningEnabled,
		Networking: privatev1.NetworkingCapabilities_builder{
			SecondaryInterfaces: s.networking.secondaryInterfaces(ctx),
		}.Build(),
	}.Build()
	return response, nil
}

func enabledPrivateServiceTiers(flags *services.Flags) []privatev1.ServiceTier {
	if flags == nil {
		return nil
	}

	serviceNames := flags.EnabledServices()
	result := make([]privatev1.ServiceTier, 0, len(serviceNames))
	for _, serviceName := range serviceNames {
		switch serviceName {
		case "caas":
			result = append(result, privatev1.ServiceTier_SERVICE_TIER_CAAS)
		case "vmaas":
			result = append(result, privatev1.ServiceTier_SERVICE_TIER_VMAAS)
		case "bmaas":
			result = append(result, privatev1.ServiceTier_SERVICE_TIER_BMAAS)
		case "maas":
			result = append(result, privatev1.ServiceTier_SERVICE_TIER_MAAS)
		}
	}
	return result
}
