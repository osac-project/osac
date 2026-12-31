// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// computeWorkerObserver interprets ComputeInstance state.
type computeWorkerObserver struct {
	networkingEnabled bool
}

func (o *computeWorkerObserver) Facts(instance workerInstance) workerFacts {
	ci := instance.(computeInstance).ComputeInstance
	facts := workerFacts{registrationReadyAt: computeRegistrationReadyAt(ci)}
	if mac := computeWorkerInterface(ci, o.networkingEnabled).GetMacAddress(); mac != "" {
		facts.discoveryMACs = []string{mac}
	}
	if computeProvisioningFailed(ci) {
		facts.failure = &workerProvisioningFailure{
			reason: v1alpha1.ReasonProvisioningFailed, message: "ComputeInstance provisioning failed",
		}
	}
	return facts
}

// CheckBinding checks VM readiness and requires the Agent to report the
// selected interface MAC in both networking modes.
func (o *computeWorkerObserver) CheckBinding(
	_ context.Context, instance workerInstance, agent *unstructured.Unstructured,
) (workerBindingStatus, error) {
	ci := instance.(computeInstance).ComputeInstance
	status := computeInstanceBindingStatus(ci, o.networkingEnabled)
	iface := computeWorkerInterface(ci, o.networkingEnabled)
	if status.prerequisitesReady && !macsIntersect(extractAgentMACs(agent), []string{iface.GetMacAddress()}) {
		return workerBindingStatus{}, nil
	}
	return status, nil
}

func computeCondition(ci *privatev1.ComputeInstance, kind privatev1.ComputeInstanceConditionType) *privatev1.ComputeInstanceCondition {
	for _, condition := range ci.GetStatus().GetConditions() {
		if condition.GetType() == kind {
			return condition
		}
	}
	return nil
}

func computeConditionTrue(ci *privatev1.ComputeInstance, kind privatev1.ComputeInstanceConditionType) bool {
	return computeCondition(ci, kind).GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_TRUE
}

// computeRegistrationReadyAt returns the valid Provisioned=True transition time.
func computeRegistrationReadyAt(ci *privatev1.ComputeInstance) time.Time {
	if ci == nil || (computeInstance{ci}).IsDeleting() {
		return time.Time{}
	}
	condition := computeCondition(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED)
	transition := condition.GetLastTransitionTime()
	if condition.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_TRUE || transition == nil || !transition.IsValid() {
		return time.Time{}
	}
	return transition.AsTime()
}

// computeWorkerInterface returns the unique "primary" interface when provider
// networking is enabled, or "default" when disabled. It returns nil when the
// selected name is missing or duplicated.
func computeWorkerInterface(ci *privatev1.ComputeInstance, providerNetworking bool) *privatev1.ComputeInstanceInterfaceStatus {
	name := "default"
	if providerNetworking {
		name = "primary"
	}
	var selected *privatev1.ComputeInstanceInterfaceStatus
	for _, iface := range ci.GetStatus().GetInterfaces() {
		if iface.GetName() != name {
			continue
		}
		if selected != nil {
			return nil
		}
		selected = iface
	}
	return selected
}

// computeInstanceBindingStatus checks instance-level prerequisites for VM Agent
// binding and returns any required network lease.
func computeInstanceBindingStatus(ci *privatev1.ComputeInstance, providerNetworking bool) workerBindingStatus {
	if computeRegistrationReadyAt(ci).IsZero() ||
		!computeConditionTrue(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED) ||
		!computeConditionTrue(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY) {
		return workerBindingStatus{}
	}
	iface := computeWorkerInterface(ci, providerNetworking)
	if iface.GetMacAddress() == "" {
		return workerBindingStatus{}
	}
	if !providerNetworking {
		return workerBindingStatus{prerequisitesReady: true}
	}
	attachments := ci.GetSpec().GetNetworkAttachments()
	statuses := ci.GetStatus().GetComputeNetworkAttachmentStatuses()
	if !computeConditionTrue(ci, privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY) ||
		len(attachments) != 1 || len(statuses) != 1 || iface.GetIpAddress() == "" {
		return workerBindingStatus{}
	}
	subnet := attachments[0].GetSubnet().GetId()
	if subnet == "" || statuses[0].GetSubnetRef() != subnet || statuses[0].GetIpAddress() != iface.GetIpAddress() {
		return workerBindingStatus{}
	}
	return workerBindingStatus{
		prerequisitesReady: true,
		lease: &workerNetworkLease{
			macAddress: iface.GetMacAddress(),
			ipAddress:  iface.GetIpAddress(),
		},
	}
}

func computeProvisioningFailed(ci *privatev1.ComputeInstance) bool {
	if (computeInstance{ci}).IsDeleting() {
		return false
	}
	for _, condition := range ci.GetStatus().GetConditions() {
		if condition.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_FALSE {
			continue
		}
		// VM startup errors can report ProvisioningFailed while the job is running.
		if condition.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED &&
			condition.GetReason() == v1alpha1.ReasonProvisioningFailed &&
			ci.GetStatus().GetLastProvisioningFailure() != nil {
			return true
		}
		if condition.GetType() == privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_NETWORK_READY &&
			condition.GetReason() == v1alpha1.ComputeInstanceReasonNetworkAttachmentFailed {
			return true
		}
	}
	return false
}
