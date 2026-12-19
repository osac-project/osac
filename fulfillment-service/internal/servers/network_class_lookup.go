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
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// secondaryInterfacesCacheDefaultTTL bounds how long the networking capability is served from memory. The value
// still follows the NetworkClass without a restart.
const secondaryInterfacesCacheDefaultTTL = 5 * time.Second

// secondaryInterfacesCacheFillBudget caps how long one detached NetworkClass read may run. newTTLCache clamps it to
// at most half the TTL.
const secondaryInterfacesCacheFillBudget = 2 * time.Second

var errMultipleActiveNetworkClasses = errors.New("multiple active NetworkClasses are configured")

// findSingletonNetworkClass returns the sole active NetworkClass. A deployment
// has one active NetworkClass; callers must not recover by selecting a default
// or by choosing an arbitrary item when the invariant is violated.
func findSingletonNetworkClass(
	ctx context.Context,
	networkClassDAO *dao.GenericDAO[*privatev1.NetworkClass],
) (*privatev1.NetworkClass, error) {
	response, err := networkClassDAO.List().
		SetFilter("!has(this.metadata.deletion_timestamp)").
		SetLimit(2).
		Do(ctx)
	if err != nil {
		return nil, err
	}
	if response.GetTotal() > 1 || len(response.GetItems()) > 1 {
		return nil, errMultipleActiveNetworkClasses
	}
	if len(response.GetItems()) == 0 {
		return nil, nil
	}
	return response.GetItems()[0], nil
}

// secondaryInterfacesAvailable reports whether the deployment offers VirtualNetworks with interface role
// secondary: provider networking is enabled and the singleton NetworkClass is READY with a secondary Kubernetes
// Manager. A lookup error is returned, so the caller reports the capability as unavailable without caching the
// failure.
func secondaryInterfacesAvailable(
	ctx context.Context,
	networkClassDAO *dao.GenericDAO[*privatev1.NetworkClass],
	provisioningEnabled bool,
) (bool, error) {
	if !provisioningEnabled {
		return false, nil
	}
	networkClass, err := findSingletonNetworkClass(ctx, networkClassDAO)
	if err != nil {
		return false, err
	}
	if networkClass == nil {
		return false, nil
	}
	return networkClass.GetStatus().GetState() == privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY &&
		networkClass.GetSecondaryK8SManager() != "", nil
}

// secondaryInterfacesKey is the fixed key of the single networking capability entry: every Capabilities call reads
// the same deployment NetworkClass. The cache keeps the anonymous, unauthenticated call from reading the record on
// every request, and its time to live keeps the value following the NetworkClass without a restart.
type secondaryInterfacesKey struct{}

// newSecondaryInterfacesCache builds the single-entry networking capability cache for the given TTL.
func newSecondaryInterfacesCache(ttl time.Duration) *ttlCache[secondaryInterfacesKey, bool] {
	return newTTLCache[secondaryInterfacesKey, bool](ttl, secondaryInterfacesCacheFillBudget, 1,
		func(secondaryInterfacesKey) string { return "secondary-interfaces" })
}

// networkingCapability answers the networking capability of both Capabilities servers. It owns the NetworkClass DAO
// and the cache, so the two servers share one implementation of the read and the failure policy.
type networkingCapability struct {
	logger              *slog.Logger
	cache               *ttlCache[secondaryInterfacesKey, bool]
	networkClasses      *dao.GenericDAO[*privatev1.NetworkClass]
	provisioningEnabled bool
}

// newNetworkingCapability builds the capability for one server. A nil override uses the default time to live.
func newNetworkingCapability(
	logger *slog.Logger,
	override *time.Duration,
	provisioningEnabled bool,
) (*networkingCapability, error) {
	if logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	networkClasses, err := newGuardDAO[*privatev1.NetworkClass](logger)
	if err != nil {
		return nil, err
	}
	ttl := secondaryInterfacesCacheDefaultTTL
	if override != nil {
		ttl = *override
	}
	return &networkingCapability{
		logger:              logger,
		cache:               newSecondaryInterfacesCache(ttl),
		networkClasses:      networkClasses,
		provisioningEnabled: provisioningEnabled,
	}, nil
}

// secondaryInterfaces reports whether the deployment offers secondary interfaces. A read error is reported as
// unavailable and logged; the Capabilities call does not fail for it. Returning no error caches the unavailable
// result for the time to live, so a persistent failure doesn't turn the anonymous call into a per-request read and
// log line.
func (n *networkingCapability) secondaryInterfaces(ctx context.Context) bool {
	value, err := n.cache.get(ctx, secondaryInterfacesKey{}, func(loadCtx context.Context) (bool, error) {
		available, err := secondaryInterfacesAvailable(loadCtx, n.networkClasses, n.provisioningEnabled)
		if err != nil {
			n.logger.ErrorContext(loadCtx, "Failed to read the NetworkClass for the networking capabilities",
				slog.Any("error", err))
			return false, nil
		}
		return available, nil
	})
	if err != nil {
		return false
	}
	return value
}
