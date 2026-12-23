// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/aap"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// clusterAPIIDAnnotation identifies the owning Fulfillment Cluster for
// private BareMetalInstance worker validation.
const clusterAPIIDAnnotation = "osac.openshift.io/cluster-api-id"

// bareMetalInstance implements workerInstance for a Fulfillment BareMetalInstance.
type bareMetalInstance struct{ *privatev1.BareMetalInstance }

func (b bareMetalInstance) IsDeleting() bool       { return bmiDeleting(b.BareMetalInstance) }
func (b bareMetalInstance) MACAddresses() []string { return nicMACs(b.BareMetalInstance) }

// bareMetalWorkerAdapter implements workerInstanceAdapter for BareMetalInstances.
type bareMetalWorkerAdapter struct {
	fulfillment             FulfillmentClient
	networkingEnabled       bool
	reader                  client.Reader
	networkingNamespace     string
	workerNetworkConfigGate bool
}

func (a bareMetalWorkerAdapter) Create(ctx context.Context, params workerCreateParams) (workerInstance, error) {
	req, err := a.buildBMICreateRequest(params)
	if err != nil {
		return nil, err
	}
	instance, err := a.fulfillment.CreateBareMetalInstance(ctx, req)
	if err != nil || instance == nil {
		return nil, err
	}
	return bareMetalInstance{instance}, nil
}

func (a bareMetalWorkerAdapter) Get(ctx context.Context, id string) (workerInstance, error) {
	instance, err := a.fulfillment.GetBareMetalInstance(ctx, id)
	if err != nil || instance == nil {
		return nil, err
	}
	return bareMetalInstance{instance}, nil
}

func (a bareMetalWorkerAdapter) List(ctx context.Context, filter string) ([]workerInstance, error) {
	instances, err := a.fulfillment.ListBareMetalInstances(ctx, filter)
	if err != nil {
		return nil, err
	}
	result := make([]workerInstance, 0, len(instances))
	for _, instance := range instances {
		result = append(result, bareMetalInstance{instance})
	}
	return result, nil
}

func (a bareMetalWorkerAdapter) Delete(ctx context.Context, id string) error {
	return a.fulfillment.DeleteBareMetalInstance(ctx, id)
}

func (a bareMetalWorkerAdapter) buildBMICreateRequest(params workerCreateParams) (*privatev1.BareMetalInstance, error) {
	co, cluster, nodeSet := params.Order, params.Cluster, params.NodeRequest
	if cluster == nil || cluster.GetMetadata().GetTenant() == "" {
		return nil, fmt.Errorf("stored Cluster has no owner tenant")
	}
	labels := map[string]string{clusterOrderLabel: co.Name}
	annotations := map[string]string{
		ownerReferenceAnnotation: fmt.Sprintf("ClusterOrder/%s", co.Name),
		clusterAPIIDAnnotation:   cluster.GetId(),
	}

	var netAttachments []*privatev1.BareMetalNetworkAttachment
	if na := co.Spec.NetworkAttachment; a.networkingEnabled && na != nil && na.SubnetRef != "" {
		fabricInterface := nodeRequestFabricInterface(&nodeSet)
		if fabricInterface == "" {
			return nil, fmt.Errorf("node request %q has no stored fabric interface for network attachment", nodeSet.NodeSet)
		}
		subnetRef := canonicalClusterNetworkRef(na.SubnetRef,
			cluster.GetSpec().GetNetworkAttachment().GetSubnet())
		sgRefs := make([]*privatev1.SecurityGroupLocalReference, 0, len(na.SecurityGroupRefs))
		// Use the IDs resolved on the owning Cluster when a request contains names.
		for _, sg := range na.SecurityGroupRefs {
			sgRefs = append(sgRefs, privatev1.SecurityGroupLocalReference_builder{
				Id: canonicalClusterNetworkRef(sg, findClusterSecurityGroup(cluster, sg)),
			}.Build())
		}
		primary := true
		netAttachments = []*privatev1.BareMetalNetworkAttachment{
			privatev1.BareMetalNetworkAttachment_builder{
				Subnet:         privatev1.SubnetLocalReference_builder{Id: subnetRef}.Build(),
				SecurityGroups: sgRefs,
				Interface:      &fabricInterface,
				Primary:        &primary,
			}.Build(),
		}
	}

	var instanceType *privatev1.BareMetalInstanceTypeReference
	if nodeSet.BareMetal.InstanceType != "" {
		instanceType = privatev1.BareMetalInstanceTypeReference_builder{
			Name: nodeSet.BareMetal.InstanceType, Tenant: sharedTenant,
		}.Build()
	}

	specBuilder := privatev1.BareMetalInstanceSpec_builder{
		Template: privatev1.BareMetalInstanceTemplateReference_builder{
			Id: aap.BareMetalHostProvisioningTemplateID, Tenant: sharedTenant, Shared: true,
		}.Build(),
		DiskImage:          params.Image,
		UserDataSource:     privatev1.UserDataSource_builder{Inline: &params.Ignition}.Build(),
		InstanceType:       instanceType,
		NetworkAttachments: netAttachments,
	}
	// The child BMI carries the Cluster's canonical Secret reference, never
	// key bytes. Cloning preserves a non-default project selector.
	if clusterKey := cluster.GetSpec().GetSshKey(); clusterKey.GetId() != "" {
		specBuilder.SshKey = proto.Clone(clusterKey).(*privatev1.SecretReference)
	}

	return privatev1.BareMetalInstance_builder{
		Metadata: privatev1.Metadata_builder{
			Tenant:      cluster.GetMetadata().GetTenant(),
			Project:     cluster.GetMetadata().GetProject(),
			Name:        params.Name,
			Labels:      labels,
			Annotations: annotations,
		}.Build(),
		Spec: specBuilder.Build(),
		Status: privatev1.BareMetalInstanceStatus_builder{
			Cluster: privatev1.ClusterLocalReference_builder{
				Id: cluster.GetId(),
			}.Build(),
			NodeSet: &nodeSet.NodeSet,
		}.Build(),
	}.Build(), nil
}

func (r *Reconciler) resolveNodeSetInstanceType(
	ctx context.Context, co *v1alpha1.ClusterOrder, instanceTypeName string,
) (*privatev1.BareMetalInstanceType, ctrl.Result, error) {
	it, err := r.fulfillment.GetBareMetalInstanceType(ctx, instanceTypeName)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			ctrllog.FromContext(ctx).Info("BareMetalInstanceType not found, requeuing", "instanceType", instanceTypeName)
			return nil, ctrl.Result{RequeueAfter: infraEnvRequeueInterval}, nil
		}
		return nil, ctrl.Result{}, fmt.Errorf("getting BareMetalInstanceType %s: %w", instanceTypeName, err)
	}
	if it == nil {
		ctrllog.FromContext(ctx).Info("BareMetalInstanceType is empty, requeuing", "instanceType", instanceTypeName)
		return nil, ctrl.Result{RequeueAfter: infraEnvRequeueInterval}, nil
	}
	return it, ctrl.Result{}, nil
}

func bmiDeleting(bmi *privatev1.BareMetalInstance) bool {
	return bmi.GetMetadata().GetDeletionTimestamp() != nil || bmi.GetStatus().GetState() == privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING
}
