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

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// clusterHasVirtualMachineWorkers identifies clusters with virtual-machine workers.
func clusterHasVirtualMachineWorkers(cluster *privatev1.Cluster) bool {
	for _, nodeSet := range cluster.GetSpec().GetNodeSets() {
		if nodeSet.HasVirtualMachine() {
			return true
		}
	}
	return false
}

// prepareUpdatedNodeSetHardware allows scaling while preserving an existing
// node set's worker kind, instance type, and private fabric settings.
// New node sets must select an available instance type.
func (s *PrivateClustersServer) prepareUpdatedNodeSetHardware(ctx context.Context, name string,
	existing, nodeSet *privatev1.ClusterNodeSet, sizeOnlyNodeSets bool) error {
	if existing == nil {
		if sizeOnlyNodeSets {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"node_sets.%s worker configuration is required when adding a node set with a size-only update", name)
		}
		return s.validateNodeSetInstanceTypeAvailable(ctx, name, nodeSet)
	}
	if !sizeOnlyNodeSets {
		if existing.WhichWorker() != nodeSet.WhichWorker() {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "cannot change worker kind for node set '%s': worker kind is immutable", name)
		}
		var existingKey, updatedKey string
		if existing.HasBareMetal() {
			existingKey = refKey(existing.GetBareMetal().GetInstanceType())
			updatedKey = refKey(nodeSet.GetBareMetal().GetInstanceType())
		} else {
			existingKey = refKey(existing.GetVirtualMachine().GetInstanceType())
			updatedKey = refKey(nodeSet.GetVirtualMachine().GetInstanceType())
		}
		if existingKey != updatedKey {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"cannot change instance_type for node set '%s' from '%s' to '%s': instance_type is immutable", name, existingKey, updatedKey)
		}
	}
	if existing.HasBareMetal() {
		nodeSet.SetBareMetal(cloneMessage(existing.GetBareMetal()))
	} else {
		nodeSet.SetVirtualMachine(cloneMessage(existing.GetVirtualMachine()))
	}
	return nil
}

// validateNodeSetInstanceTypeAvailable rejects missing or deleting instance types
// and holds a shared lock on the resolved type until the request transaction ends.
func (s *PrivateClustersServer) validateNodeSetInstanceTypeAvailable(ctx context.Context, name string, nodeSet *privatev1.ClusterNodeSet) error {
	if nodeSet.HasBareMetal() {
		ref := nodeSet.GetBareMetal().GetInstanceType()
		kind := "node_sets." + name + ".bare_metal.instance_type"
		resolved, err := getShareLockedReferenceResource(ctx, s.bareMetalInstanceTypesDao, ref.GetId())
		if err != nil {
			return resourceLookupError(err, kind, ref.GetId(), "", grpccodes.InvalidArgument)
		}
		return validateResourceNotDeleted(kind, refKey(ref), "", resolved.GetMetadata())
	}
	if nodeSet.HasVirtualMachine() {
		ref := nodeSet.GetVirtualMachine().GetInstanceType()
		kind := "node_sets." + name + ".virtual_machine.instance_type"
		resolved, err := getShareLockedReferenceResource(ctx, s.instanceTypesDao, ref.GetId())
		if err != nil {
			return resourceLookupError(err, kind, ref.GetId(), "", grpccodes.InvalidArgument)
		}
		return validateResourceNotDeleted(kind, refKey(ref), "", resolved.GetMetadata())
	}
	return nil
}
