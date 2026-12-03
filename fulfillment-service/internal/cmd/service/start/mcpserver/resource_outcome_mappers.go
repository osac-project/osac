/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package mcpserver

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/proto"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func typedResourceOutcome[
	Request any,
	Response resourceGetResponse[Object],
	Object proto.Message,
](
	label string,
	get func(context.Context, *Request) (Response, error),
	buildRequest func(string) *Request,
	outcome func(Object) GetResourceOutcomeOutput,
) func(context.Context, string) (GetResourceOutcomeOutput, error) {
	return func(ctx context.Context, id string) (GetResourceOutcomeOutput, error) {
		response, err := get(ctx, buildRequest(id))
		if err != nil {
			return GetResourceOutcomeOutput{}, fmt.Errorf("failed to get %s %q: %w", label, id, err)
		}
		result := outcome(response.GetObject())
		addOutcomeNextActions(&result)
		return result, nil
	}
}

func computeInstanceOutcome(item *publicv1.ComputeInstance) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(ResourceTypeComputeInstance, item.GetId(), item.GetMetadata().GetVersion())
	status := item.GetStatus()
	internalIPAddress := firstComputeInstanceInterfaceIPAddress(status.GetInterfaces())
	outcome.LifecycleState = "unknown"
	outcome.Timing.StateTransitionTime = formatTimestamp(status.GetStateTransitionTime())
	outcome.Timing.LastRestartedAt = formatTimestamp(status.GetLastRestartedAt())
	appendStringFact(&outcome, "internal_ip_address", internalIPAddress)
	appendStringFact(&outcome, "external_ip_address", status.GetExternalIpAddress())
	if internalIPAddress == "" {
		outcome.Unknowns = append(outcome.Unknowns, "internal_ip_address")
	}
	if status.GetExternalIpAddress() == "" {
		outcome.Unknowns = append(outcome.Unknowns, "external_ip_address")
	}
	if status.GetInstanceType() != nil {
		appendStringFact(&outcome, "instance_type_id", status.GetInstanceType().GetId())
	}
	for index, attachment := range status.GetComputeNetworkAttachmentStatuses() {
		appendStringFact(
			&outcome, fmt.Sprintf("network_attachment.%d.subnet_id", index), attachment.GetSubnetRef(),
		)
		appendStringFact(
			&outcome, fmt.Sprintf("network_attachment.%d.ip_address", index), attachment.GetIpAddress(),
		)
	}
	outcome.Unknowns = append(outcome.Unknowns, "readiness_freshness")
	if outcome.Timing.StateTransitionTime == "" {
		outcome.Unknowns = append(outcome.Unknowns, "state_transition_time")
	}
	return outcome
}

func firstComputeInstanceInterfaceIPAddress(
	interfaces []*publicv1.ComputeInstanceInterfaceStatus,
) string {
	for _, networkInterface := range interfaces {
		if ipAddress := networkInterface.GetIpAddress(); ipAddress != "" {
			return ipAddress
		}
	}
	return ""
}

func virtualNetworkOutcome(item *publicv1.VirtualNetwork) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(ResourceTypeVirtualNetwork, item.GetId(), item.GetMetadata().GetVersion())
	status := item.GetStatus()
	outcome.LifecycleState = normalizeLifecycleState(status.GetState().String())
	appendStringFact(&outcome, "ipv4_cidr", item.GetSpec().GetIpv4Cidr())
	if status.GetState() == 0 {
		outcome.Unknowns = append(outcome.Unknowns, "lifecycle_state")
	}
	return outcome
}

func subnetOutcome(item *publicv1.Subnet) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(ResourceTypeSubnet, item.GetId(), item.GetMetadata().GetVersion())
	status := item.GetStatus()
	outcome.LifecycleState = normalizeLifecycleState(status.GetState().String())
	appendStringFact(&outcome, "ipv4_cidr", item.GetSpec().GetIpv4Cidr())
	if item.GetSpec().GetVirtualNetwork() != nil {
		appendStringFact(&outcome, "virtual_network_id", item.GetSpec().GetVirtualNetwork().GetId())
	}
	if status.GetState() == 0 {
		outcome.Unknowns = append(outcome.Unknowns, "lifecycle_state")
	}
	return outcome
}

func securityGroupOutcome(item *publicv1.SecurityGroup) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(ResourceTypeSecurityGroup, item.GetId(), item.GetMetadata().GetVersion())
	status := item.GetStatus()
	outcome.LifecycleState = normalizeLifecycleState(status.GetState().String())
	if item.GetSpec().GetVirtualNetwork() != nil {
		appendStringFact(&outcome, "virtual_network_id", item.GetSpec().GetVirtualNetwork().GetId())
	}
	appendIntFact(&outcome, "requested_ingress_rule_count", len(item.GetSpec().GetIngress()))
	appendIntFact(&outcome, "requested_egress_rule_count", len(item.GetSpec().GetEgress()))
	if status.GetState() == publicv1.SecurityGroupState_SECURITY_GROUP_STATE_READY &&
		status.GetMessage() == "Updating" {
		outcome.LifecycleState = "updating"
	} else if status.GetState() == publicv1.SecurityGroupState_SECURITY_GROUP_STATE_READY {
		outcome.LifecycleState = "unknown"
		outcome.Unknowns = append(outcome.Unknowns, "readiness_freshness")
	}
	outcome.Unknowns = append(outcome.Unknowns, "enforced_ingress_rule_count", "enforced_egress_rule_count")
	if status.GetState() == 0 {
		outcome.Unknowns = append(outcome.Unknowns, "lifecycle_state")
	}
	return outcome
}

func externalIPOutcome(item *publicv1.ExternalIP) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(ResourceTypeExternalIP, item.GetId(), item.GetMetadata().GetVersion())
	status := item.GetStatus()
	outcome.LifecycleState = normalizeLifecycleState(status.GetState().String())
	poolID := item.GetSpec().GetPool().GetId()
	if poolID == "" {
		poolID = status.GetPool()
	}
	appendStringFact(&outcome, "external_ip_pool_id", poolID)
	appendStringFact(&outcome, "address", status.GetAddress())
	if status == nil {
		outcome.Unknowns = append(outcome.Unknowns, "attached")
	} else {
		appendBoolFact(&outcome, "attached", status.GetAttached())
	}
	if status.GetAddress() == "" {
		outcome.Unknowns = append(outcome.Unknowns, "address")
	}
	if status.GetState() == 0 {
		outcome.Unknowns = append(outcome.Unknowns, "lifecycle_state")
	}
	return outcome
}

func externalIPPoolOutcome(item *publicv1.ExternalIPPool) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(ResourceTypeExternalIPPool, item.GetId(), item.GetMetadata().GetVersion())
	outcome.LifecycleState = "unknown"
	if item.GetStatus() == nil {
		outcome.Unknowns = append(outcome.Unknowns, "available_addresses")
	} else {
		appendIntFact(&outcome, "available_addresses", int(item.GetStatus().GetAvailable()))
	}
	outcome.Unknowns = append(outcome.Unknowns, "lifecycle_state")
	return outcome
}

func externalIPAttachmentOutcome(item *publicv1.ExternalIPAttachment) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(
		ResourceTypeExternalIPAttachment, item.GetId(), item.GetMetadata().GetVersion(),
	)
	status := item.GetStatus()
	outcome.LifecycleState = normalizeLifecycleState(status.GetState().String())
	spec := item.GetSpec()
	appendStringFact(&outcome, "external_ip_id", spec.GetExternalIp().GetId())
	appendStringFact(&outcome, "external_ip_address", status.GetExternalIpAddress())
	appendStringFact(&outcome, "target_compute_instance_id", spec.GetComputeInstance().GetId())
	appendStringFact(&outcome, "target_cluster_id", spec.GetCluster().GetId())
	appendStringFact(&outcome, "target_baremetal_instance_id", spec.GetBaremetalInstance().GetId())
	if status.GetExternalIpAddress() == "" {
		outcome.Unknowns = append(outcome.Unknowns, "external_ip_address")
	}
	if status.GetState() == 0 {
		outcome.Unknowns = append(outcome.Unknowns, "lifecycle_state")
	}
	return outcome
}

func natGatewayOutcome(item *publicv1.NATGateway) GetResourceOutcomeOutput {
	outcome := newResourceOutcome(ResourceTypeNATGateway, item.GetId(), item.GetMetadata().GetVersion())
	status := item.GetStatus()
	outcome.LifecycleState = normalizeLifecycleState(status.GetState().String())
	spec := item.GetSpec()
	appendStringFact(&outcome, "virtual_network_id", spec.GetVirtualNetwork().GetId())
	appendStringFact(&outcome, "external_ip_id", spec.GetExternalIp().GetId())
	if status.GetState() == 0 {
		outcome.Unknowns = append(outcome.Unknowns, "lifecycle_state")
	}
	return outcome
}

func appendStringFact(outcome *GetResourceOutcomeOutput, name, value string) {
	if value == "" {
		return
	}
	outcome.Facts = append(outcome.Facts, ResourceOutcomeFact{Name: name, Value: value})
}

func appendIntFact(outcome *GetResourceOutcomeOutput, name string, value int) {
	appendStringFact(outcome, name, fmt.Sprintf("%d", value))
}

func appendBoolFact(outcome *GetResourceOutcomeOutput, name string, value bool) {
	appendStringFact(outcome, name, fmt.Sprintf("%t", value))
}
