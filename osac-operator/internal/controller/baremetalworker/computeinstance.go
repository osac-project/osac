// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// computeInstance implements workerInstance for a Fulfillment ComputeInstance.
type computeInstance struct{ *privatev1.ComputeInstance }

func (c computeInstance) IsDeleting() bool {
	return c.GetMetadata().GetDeletionTimestamp() != nil || c.GetStatus().GetState() == privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_DELETING
}

// computeWorkerAdapter implements workerInstanceAdapter for ComputeInstances.
type computeWorkerAdapter struct {
	fulfillment       FulfillmentClient
	networkingEnabled bool
}

func (a computeWorkerAdapter) NewObserver(context.Context, *v1alpha1.ClusterOrder) (workerInstanceObserver, error) {
	return &computeWorkerObserver{networkingEnabled: a.networkingEnabled}, nil
}

func (a computeWorkerAdapter) Create(ctx context.Context, params workerCreateParams) (workerInstance, error) {
	req, err := a.buildCreateRequest(params)
	if err != nil {
		return nil, err
	}
	instance, err := a.fulfillment.CreateComputeInstance(ctx, req)
	if err != nil || instance == nil {
		return nil, err
	}
	return computeInstance{instance}, nil
}

func (a computeWorkerAdapter) Get(ctx context.Context, id string) (workerInstance, error) {
	instance, err := a.fulfillment.GetComputeInstance(ctx, id)
	if err != nil || instance == nil {
		return nil, err
	}
	return computeInstance{instance}, nil
}

func (a computeWorkerAdapter) List(ctx context.Context, filter string) ([]workerInstance, error) {
	instances, err := a.fulfillment.ListComputeInstances(ctx, filter)
	if err != nil {
		return nil, err
	}
	result := make([]workerInstance, 0, len(instances))
	for _, instance := range instances {
		result = append(result, computeInstance{instance})
	}
	return result, nil
}

func (a computeWorkerAdapter) Delete(ctx context.Context, id string) error {
	return a.fulfillment.DeleteComputeInstance(ctx, id)
}

// validateComputeWorkerCreate checks the worker boot inputs and returns the
// VM instance-type reference resolved on the owning Cluster's node set.
func validateComputeWorkerCreate(params workerCreateParams) (*privatev1.InstanceTypeReference, error) {
	kind, instanceType, err := NodeRequestInstance(params.NodeRequest)
	if err != nil {
		return nil, err
	}
	if kind != v1alpha1.WorkerKindComputeInstance {
		return nil, fmt.Errorf("node request %q must select a VM instance type", params.NodeRequest.NodeSet)
	}
	if params.Image.GetId() == "" && params.Image.GetName() == "" {
		return nil, fmt.Errorf("node request %q requires the ClusterVersion disk image", params.NodeRequest.NodeSet)
	}
	if params.Ignition == "" {
		return nil, fmt.Errorf("node request %q requires discovery Ignition", params.NodeRequest.NodeSet)
	}
	ref := params.Cluster.GetSpec().GetNodeSets()[params.NodeRequest.NodeSet].GetVirtualMachine().GetInstanceType()
	if ref.GetId() == "" || ref.GetName() != instanceType {
		return nil, fmt.Errorf("node request %q has no matching resolved VM instance type", params.NodeRequest.NodeSet)
	}
	return ref, nil
}

// buildCreateRequest builds a ComputeInstance request for the VM provisioning
// template with the ClusterVersion disk image and discovery Ignition. It uses
// the owning Cluster's tenant and project and records the Cluster and node set
// in status.
func (a computeWorkerAdapter) buildCreateRequest(params workerCreateParams) (*privatev1.ComputeInstance, error) {
	instanceType, err := validateComputeWorkerCreate(params)
	if err != nil {
		return nil, err
	}
	co, cluster, nr := params.Order, params.Cluster, params.NodeRequest
	var attachments []*privatev1.ComputeNetworkAttachment
	if na := co.Spec.NetworkAttachment; a.networkingEnabled && na != nil && na.SubnetRef != "" {
		groups := make([]*privatev1.SecurityGroupLocalReference, 0, len(na.SecurityGroupRefs))
		// Use the IDs resolved on the owning Cluster when a request contains names.
		for _, group := range na.SecurityGroupRefs {
			groups = append(groups, privatev1.SecurityGroupLocalReference_builder{
				Id: canonicalClusterNetworkRef(group, findClusterSecurityGroup(cluster, group)),
			}.Build())
		}
		attachments = []*privatev1.ComputeNetworkAttachment{privatev1.ComputeNetworkAttachment_builder{
			Subnet: privatev1.SubnetLocalReference_builder{
				Id: canonicalClusterNetworkRef(na.SubnetRef, cluster.GetSpec().GetNetworkAttachment().GetSubnet()),
			}.Build(),
			SecurityGroups: groups,
		}.Build()}
	}
	// TODO(OSAC-8425): Read the boot-disk size and storage tier from the cluster offering.
	bootDisk := privatev1.ComputeInstanceDisk_builder{
		SizeGib:     proto.Int32(120),
		StorageTier: privatev1.StorageTierReference_builder{Name: "local"}.Build(),
	}.Build()
	spec := privatev1.ComputeInstanceSpec_builder{
		Template: privatev1.ComputeInstanceTemplateReference_builder{
			Id: "osac.templates.ocp_virt_vm", Tenant: sharedTenant, Shared: true,
		}.Build(),
		InstanceType:             proto.Clone(instanceType).(*privatev1.InstanceTypeReference),
		DiskImage:                params.Image,
		BootDisk:                 bootDisk,
		UserDataSource:           privatev1.UserDataSource_builder{Inline: &params.Ignition}.Build(),
		RunStrategy:              privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
		AutoExternalIpAttachment: proto.Bool(false),
		NetworkAttachments:       attachments,
	}
	// Copy the registered SSH-key Secret reference, preserving its project selector.
	if key := cluster.GetSpec().GetSshKey(); key.GetId() != "" {
		spec.SshKey = proto.Clone(key).(*privatev1.SecretReference)
	}
	return privatev1.ComputeInstance_builder{
		Metadata: privatev1.Metadata_builder{
			Name: params.Name, Tenant: cluster.GetMetadata().GetTenant(), Project: cluster.GetMetadata().GetProject(),
			Labels:      map[string]string{clusterOrderLabel: co.Name},
			Annotations: map[string]string{ownerReferenceAnnotation: "ClusterOrder/" + co.Name},
		}.Build(),
		Spec: spec.Build(),
		// Link the instance to its owning Fulfillment Cluster and node set.
		Status: privatev1.ComputeInstanceStatus_builder{
			Cluster: privatev1.ClusterLocalReference_builder{Id: cluster.GetId()}.Build(), NodeSet: &nr.NodeSet,
		}.Build(),
	}.Build(), nil
}
