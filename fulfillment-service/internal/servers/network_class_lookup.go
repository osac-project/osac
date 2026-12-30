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

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// networkingCapabilitiesCacheTTL bounds how long the Capabilities servers keep reporting a value after the NetworkClass
// changes.
const networkingCapabilitiesCacheTTL = 5 * time.Second

// networkingCapabilitiesCacheFillBudget caps how long one read of the NetworkClass for the Capabilities servers may run.
const networkingCapabilitiesCacheFillBudget = 2 * time.Second

// networkingCapabilitiesReadTimeout caps the database read inside a fill. It is shorter than the fill budget because the
// cache discards the result of a fill that ends after its budget: a read that times out must still leave time to store
// the false it is reported as.
const networkingCapabilitiesReadTimeout = networkingCapabilitiesCacheFillBudget / 2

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

// networkingCapabilitiesKey is the fixed key of the single cached value: every caller sees the same NetworkClass.
type networkingCapabilitiesKey struct{}

// networkingCapabilities computes the networking part of the public and private Capabilities responses.
type networkingCapabilities struct {
	logger              *slog.Logger
	provisioningEnabled bool
	networkClassDAO     *dao.GenericDAO[*privatev1.NetworkClass]
	// cache keeps anonymous Capabilities calls from reading the database on every request.
	cache *ttlCache[networkingCapabilitiesKey, bool]
}

func newNetworkingCapabilities(logger *slog.Logger, provisioningEnabled bool) (*networkingCapabilities, error) {
	networkClassDAO, err := newGuardDAO[*privatev1.NetworkClass](logger)
	if err != nil {
		return nil, err
	}
	return &networkingCapabilities{
		logger:              logger,
		provisioningEnabled: provisioningEnabled,
		networkClassDAO:     networkClassDAO,
		cache: newTTLCache[networkingCapabilitiesKey, bool](networkingCapabilitiesCacheTTL,
			networkingCapabilitiesCacheFillBudget, 1,
			func(networkingCapabilitiesKey) string { return "networking-capabilities" }),
	}, nil
}

// secondaryInterfaces reports whether VirtualNetworks for the secondary interfaces of virtual machines can be created:
// provider networking is enabled and the NetworkClass is READY with a secondary Kubernetes Manager. A failed lookup is
// logged and reported as false, because the rest of the Capabilities response doesn't depend on it. That false is cached
// too, so anonymous calls can't turn a persistent failure into one query and one log line per request.
func (n *networkingCapabilities) secondaryInterfaces(ctx context.Context) bool {
	if !n.provisioningEnabled {
		return false
	}
	result, err := n.cache.get(ctx, networkingCapabilitiesKey{}, func(ctx context.Context) (bool, error) {
		// The read can outlive the request that started it, so it can't use the transaction of that request.
		readCtx, cancel := context.WithTimeout(ctx, networkingCapabilitiesReadTimeout)
		defer cancel()
		networkClass, err := database.WithNewTx(readCtx, func(ctx context.Context) (*privatev1.NetworkClass, error) {
			return findSingletonNetworkClass(ctx, n.networkClassDAO)
		})
		if err != nil {
			n.logFailure(ctx, err)
			return false, nil
		}
		return networkClass.GetStatus().GetState() == privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY &&
			networkClass.GetSecondaryK8SManager() != "", nil
	})
	if err != nil {
		n.logFailure(ctx, err)
		return false
	}
	return result
}

func (n *networkingCapabilities) logFailure(ctx context.Context, err error) {
	n.logger.ErrorContext(ctx, "Failed to look up the NetworkClass, reporting no secondary interfaces",
		slog.Any("error", err))
}
