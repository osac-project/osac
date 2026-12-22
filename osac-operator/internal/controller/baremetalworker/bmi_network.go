// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package baremetalworker

import (
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// bareMetalRegistrationReadyAt returns the BMI timestamp used for the Agent
// registration deadline. This timestamp can precede binding readiness.
func bareMetalRegistrationReadyAt(bmi *privatev1.BareMetalInstance, providerNetworking bool) time.Time {
	if bmi == nil || bmiDeleting(bmi) {
		return time.Time{}
	}
	transition := bmi.GetStatus().GetNetworkHandoffCompleteAt()
	if !providerNetworking {
		provisioned := workerCondition(bmi,
			privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)
		if provisioned == nil || provisioned.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_TRUE {
			return time.Time{}
		}
		transition = provisioned.GetLastTransitionTime()
	}
	if transition == nil || !transition.IsValid() {
		return time.Time{}
	}
	return transition.AsTime()
}

func workerCondition(
	bmi *privatev1.BareMetalInstance, conditionType privatev1.BareMetalInstanceConditionType,
) *privatev1.BareMetalInstanceCondition {
	for _, condition := range bmi.GetStatus().GetConditions() {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	return nil
}

func workerConditionTrue(bmi *privatev1.BareMetalInstance, conditionType privatev1.BareMetalInstanceConditionType) bool {
	condition := workerCondition(bmi, conditionType)
	return condition != nil && condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_TRUE
}

// bareMetalInstanceBindingStatus checks instance-level prerequisites for Agent
// binding. The supplied attachments must belong to bmi.
func bareMetalInstanceBindingStatus(
	bmi *privatev1.BareMetalInstance, attachments []*v1alpha1.NetworkAttachment,
	subnetRef string, providerNetworking bool,
) workerBindingStatus {
	if bareMetalRegistrationReadyAt(bmi, providerNetworking).IsZero() || !workerConditionTrue(bmi,
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY) {
		return workerBindingStatus{}
	}
	if !providerNetworking {
		return workerBindingStatus{prerequisitesReady: true}
	}
	var status workerBindingStatus
	discovered := bmi.GetStatus().GetIpDiscoveryCompleteAt()
	if discovered == nil || !discovered.IsValid() || subnetRef == "" {
		return status
	}
	specAttachment := privateWorkerNetworkAttachment(bmi, subnetRef)
	if specAttachment == nil || specAttachment.GetInterface() == "" {
		return status
	}
	// The order may reference the subnet by name while the BMI, its lease
	// statuses and the NetworkAttachment all carry the canonical id.
	subnetRef = privateSubnetRef(specAttachment)
	if subnetRef == "" {
		return status
	}
	interfaceName := specAttachment.GetInterface()
	privateLease := privateWorkerLease(bmi, subnetRef)
	if privateLease == nil || privateLease.GetInterface() != interfaceName || privateLease.GetIpAddress() == "" {
		return status
	}
	attachment := bareMetalWorkerNetworkAttachment(attachments, interfaceName, subnetRef)
	if !selectedWorkerNetworkAttachmentReady(attachment, interfaceName, subnetRef) {
		return status
	}
	if !strings.EqualFold(privateLease.GetMacAddress(), attachment.Spec.Interface.MACAddress) {
		return status
	}
	status.lease = &workerNetworkLease{
		macAddress: attachment.Spec.Interface.MACAddress,
		ipAddress:  privateLease.GetIpAddress(),
	}
	status.prerequisitesReady = true
	return status
}

func bareMetalWorkerNetworkAttachment(
	attachments []*v1alpha1.NetworkAttachment, interfaceName, subnetRef string,
) *v1alpha1.NetworkAttachment {
	for _, attachment := range attachments {
		if attachment.Spec.Interface.Name == interfaceName && attachment.Spec.Subnet == subnetRef {
			return attachment
		}
	}
	return nil
}

func privateWorkerNetworkAttachment(bmi *privatev1.BareMetalInstance, subnetRef string) *privatev1.BareMetalNetworkAttachment {
	attachments := bmi.GetSpec().GetNetworkAttachments()
	for _, attachment := range attachments {
		subnet := attachment.GetSubnet()
		if subnet != nil && (subnet.GetId() == subnetRef || subnet.GetName() == subnetRef) {
			return attachment
		}
	}
	if len(attachments) == 1 {
		// A worker BMI carries one fabric attachment; the order may name its
		// subnet while the BMI stores only the canonical id.
		return attachments[0]
	}
	return nil
}

func privateSubnetRef(attachment *privatev1.BareMetalNetworkAttachment) string {
	subnet := attachment.GetSubnet()
	if subnet == nil {
		return ""
	}
	if id := subnet.GetId(); id != "" {
		return id
	}
	return subnet.GetName()
}

func privateWorkerLease(bmi *privatev1.BareMetalInstance, subnetRef string) *privatev1.BareMetalNetworkAttachmentStatus {
	for _, attachment := range bmi.GetStatus().GetNetworkAttachmentStatuses() {
		if attachment.GetSubnetRef() == subnetRef {
			return attachment
		}
	}
	return nil
}

func selectedWorkerNetworkAttachmentReady(
	attachment *v1alpha1.NetworkAttachment, interfaceName, subnetRef string,
) bool {
	if attachment == nil || attachment.Spec.Interface.Type != v1alpha1.NetworkInterfacePhysical ||
		!attachment.DeletionTimestamp.IsZero() ||
		attachment.Spec.Interface.Name != interfaceName || attachment.Spec.Subnet != subnetRef ||
		attachment.Spec.Interface.MACAddress == "" {
		return false
	}
	condition := meta.FindStatusCondition(attachment.Status.Conditions, v1alpha1.NetworkConditionReady)
	return condition != nil && condition.Status == metav1.ConditionTrue &&
		(attachment.Generation == 0 || condition.ObservedGeneration == attachment.Generation)
}
