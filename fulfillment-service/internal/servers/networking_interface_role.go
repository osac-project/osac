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
	"fmt"
	"log/slog"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// hasSecondaryRole reports whether a VirtualNetwork serves only secondary interfaces of ComputeInstances. A record
// without a role is primary.
func hasSecondaryRole(virtualNetwork *privatev1.VirtualNetwork) bool {
	return virtualNetwork.GetSpec().GetInterfaceRole() ==
		privatev1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY
}

// requireSecondaryRoleAvailable checks that the deployment offers VirtualNetworks with interface role secondary: provider
// networking is enabled and the NetworkClass selects a secondary Kubernetes Manager, whatever the NetworkClass state.
func requireSecondaryRoleAvailable(ctx context.Context, guards *networkingGuards, settings NetworkingSettings) error {
	if settings.ProvisioningEnabled {
		networkClass, err := lockNetworkClass(ctx, guards.networkClasses, false)
		if err != nil {
			return err
		}
		if networkClass.GetSecondaryK8SManager() != "" {
			return nil
		}
	}
	return grpcstatus.Error(grpccodes.InvalidArgument,
		"this deployment does not support VirtualNetworks with interface role secondary")
}

// requirePrimaryRoleSubnet rejects a BareMetalInstance or Cluster attachment on a Subnet of a VirtualNetwork with
// interface role secondary, or of one that can't be found. The role is immutable, so the VirtualNetwork needs no lock.
func requirePrimaryRoleSubnet(ctx context.Context, logger *slog.Logger,
	virtualNetworks *dao.GenericDAO[*privatev1.VirtualNetwork], subnet *privatev1.Subnet) error {
	id := refKey(subnet.GetSpec().GetVirtualNetwork())
	response, err := virtualNetworks.List().
		SetFilter(fmt.Sprintf("this.id == %q", id)).
		SetLimit(1).
		Do(ctx)
	if err == nil && len(response.GetItems()) == 0 {
		err = errors.New("no such VirtualNetwork")
	}
	if err != nil {
		logger.ErrorContext(ctx, "Failed to find the VirtualNetwork of the Subnet",
			"subnet", subnet.GetId(), "virtual_network", id, "error", err)
		return grpcstatus.Error(grpccodes.Internal, "failed to find the VirtualNetwork of the Subnet")
	}
	if hasSecondaryRole(response.GetItems()[0]) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"Subnet %s belongs to a VirtualNetwork with interface role secondary; "+
				"only ComputeInstance secondary interfaces can use it", subnet.GetId())
	}
	return nil
}
