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
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// CapabilitiesServerBuilder contains the data and logic needed to create a new capabilities server.
type CapabilitiesServerBuilder struct {
	logger                   *slog.Logger
	authnTrustedTokenIssuers []string
	serviceFlags             *services.Flags
	provisioningEnabled      bool
	networkingCacheTTL       *time.Duration
}

// Make sure that we implement the interface:
var _ publicv1.CapabilitiesServer = (*CapabilitiesServer)(nil)

// CapabilitiesServer is the server for capabilities, like the list of trusted access token issuers.
type CapabilitiesServer struct {
	publicv1.UnimplementedCapabilitiesServer

	logger                   *slog.Logger
	authnTrustedTokenIssuers []string
	serviceFlags             *services.Flags
	networking               *networkingCapability
}

// NewCapabilitiesServer creates a builder that can the be used to configure and create a new capabilities server.
func NewCapabilitiesServer() *CapabilitiesServerBuilder {
	return &CapabilitiesServerBuilder{}
}

// SetLogger sets the logger to use. This is mandatory.
func (b *CapabilitiesServerBuilder) SetLogger(value *slog.Logger) *CapabilitiesServerBuilder {
	b.logger = value
	return b
}

// SetServiceFlags sets the services advertised by the server.
func (b *CapabilitiesServerBuilder) SetServiceFlags(value *services.Flags) *CapabilitiesServerBuilder {
	b.serviceFlags = value
	return b
}

// SetNetworkingProvisioningEnabled sets the value of global.networking.provisioningEnabled, which the networking
// capabilities reflect.
func (b *CapabilitiesServerBuilder) SetNetworkingProvisioningEnabled(value bool) *CapabilitiesServerBuilder {
	b.provisioningEnabled = value
	return b
}

// SetNetworkingCacheTTL overrides how long the networking capability is served from memory. Zero disables the cache,
// so every call reads the NetworkClass; the tests use that to observe a change immediately.
func (b *CapabilitiesServerBuilder) SetNetworkingCacheTTL(value time.Duration) *CapabilitiesServerBuilder {
	b.networkingCacheTTL = &value
	return b
}

// AddAutnTrustedTokenIssuers adds a list of token issuers whose tokens are accepted by the server for authentication.
func (b *CapabilitiesServerBuilder) AddAutnTrustedTokenIssuers(value ...string) *CapabilitiesServerBuilder {
	b.authnTrustedTokenIssuers = append(b.authnTrustedTokenIssuers, value...)
	return b
}

// Build uses the data stored in the builder to create a new metadata server.
func (b *CapabilitiesServerBuilder) Build() (result *CapabilitiesServer, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}

	// Make sure that the list of issuers doens't have duplicates, and that it is sorted in a predictable way:
	authnTrustedTokenIssuers := slices.Clone(b.authnTrustedTokenIssuers)
	slices.Sort(authnTrustedTokenIssuers)
	authnTrustedTokenIssuers = slices.Compact(authnTrustedTokenIssuers)

	networking, err := newNetworkingCapability(b.logger, b.networkingCacheTTL, b.provisioningEnabled)
	if err != nil {
		return
	}

	// Create and populate the object:
	result = &CapabilitiesServer{
		logger:                   b.logger,
		authnTrustedTokenIssuers: authnTrustedTokenIssuers,
		serviceFlags:             b.serviceFlags,
		networking:               networking,
	}
	return
}

// Get is the implementation of the method that returns the capabilities of the server.
func (s *CapabilitiesServer) Get(ctx context.Context,
	request *publicv1.CapabilitiesGetRequest) (response *publicv1.CapabilitiesGetResponse, err error) {
	response = publicv1.CapabilitiesGetResponse_builder{
		Authn: &publicv1.AuthnCapabilities{
			TrustedTokenIssuers: s.authnTrustedTokenIssuers,
		},
		EnabledServices: enabledPublicServiceTiers(s.serviceFlags),
		Networking: publicv1.NetworkingCapabilities_builder{
			SecondaryInterfaces: s.networking.secondaryInterfaces(ctx),
		}.Build(),
	}.Build()
	return response, nil
}

func enabledPublicServiceTiers(flags *services.Flags) []publicv1.ServiceTier {
	if flags == nil {
		return nil
	}

	serviceNames := flags.EnabledServices()
	result := make([]publicv1.ServiceTier, 0, len(serviceNames))
	for _, serviceName := range serviceNames {
		switch serviceName {
		case "caas":
			result = append(result, publicv1.ServiceTier_SERVICE_TIER_CAAS)
		case "vmaas":
			result = append(result, publicv1.ServiceTier_SERVICE_TIER_VMAAS)
		case "bmaas":
			result = append(result, publicv1.ServiceTier_SERVICE_TIER_BMAAS)
		case "maas":
			result = append(result, publicv1.ServiceTier_SERVICE_TIER_MAAS)
		}
	}
	return result
}
