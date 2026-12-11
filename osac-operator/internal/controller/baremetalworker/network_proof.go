package baremetalworker

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type workerNetworkProof struct {
	mac            string
	leaseAddress   string
	networkReadyAt time.Time
	provisionReady time.Time
	bmiReady       bool
	bindingReady   bool
}

// freshWorkerNetworkProof bypasses the reconcile snapshot for the final Agent
// approval decision. A lease or attachment can change after observation but
// before bindAgent patches the Agent; approval must use the newest state the
// fulfillment API exposes.
func (r *Reconciler) freshWorkerNetworkProof(
	ctx context.Context, co *v1alpha1.ClusterOrder, worker v1alpha1.WorkerStatus,
) (workerNetworkProof, bool, error) {
	if r.fulfillment == nil || worker.BareMetalInstance.ID == "" {
		return workerNetworkProof{}, false, nil
	}
	bmi, err := r.fulfillment.GetBareMetalInstance(ctx, worker.BareMetalInstance.ID)
	if err != nil {
		return workerNetworkProof{}, false, err
	}
	if bmi == nil {
		return workerNetworkProof{}, false, nil
	}
	o := indexWorkerBMIs([]*privatev1.BareMetalInstance{bmi})
	if err := r.observeWorkerNetworkAttachments(ctx, o); err != nil {
		return workerNetworkProof{}, false, err
	}
	return r.workerNetworkProof(ctx, co, worker, o)
}

func (r *Reconciler) workerNetworkProof(
	ctx context.Context,
	co *v1alpha1.ClusterOrder,
	w v1alpha1.WorkerStatus,
	o *workerObservation,
) (workerNetworkProof, bool, error) {
	var proof workerNetworkProof
	if o == nil {
		return proof, false, nil
	}
	bmi, err := o.getBMI(ctx, r.fulfillment, w.BareMetalInstance.ID)
	if err != nil {
		return proof, false, err
	}
	if bmi == nil || bmiDeleting(bmi) {
		return proof, false, nil
	}
	proof.bmiReady = workerConditionTrue(bmi,
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_READY)
	if !r.NetworkingProvisioningEnabled {
		return workerProvisioningProof(bmi, proof)
	}
	return workerTenantNetworkProof(co, bmi, o, proof)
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

func workerProvisioningProof(bmi *privatev1.BareMetalInstance, proof workerNetworkProof) (workerNetworkProof, bool, error) {
	provisioned := workerCondition(bmi,
		privatev1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_CONFIGURATION_APPLIED)
	if provisioned == nil || provisioned.GetStatus() != privatev1.ConditionStatus_CONDITION_STATUS_TRUE {
		return proof, false, nil
	}
	transition := provisioned.GetLastTransitionTime()
	if transition == nil || !transition.IsValid() || transition.AsTime().IsZero() {
		return proof, false, nil
	}
	proof.provisionReady = transition.AsTime()
	return proof, true, nil
}

func workerTenantNetworkProof(
	co *v1alpha1.ClusterOrder, bmi *privatev1.BareMetalInstance,
	observed *workerObservation, proof workerNetworkProof,
) (workerNetworkProof, bool, error) {
	handoff := bmi.GetStatus().GetNetworkHandoffCompleteAt()
	if handoff == nil || !handoff.IsValid() || handoff.AsTime().IsZero() {
		return proof, false, nil
	}
	proof.networkReadyAt = handoff.AsTime()
	discovered := bmi.GetStatus().GetIpDiscoveryCompleteAt()
	if discovered == nil || !discovered.IsValid() || co.Spec.NetworkAttachment == nil ||
		co.Spec.NetworkAttachment.SubnetRef == "" {
		return proof, true, nil
	}
	specAttachment := privateWorkerNetworkAttachment(bmi, co.Spec.NetworkAttachment.SubnetRef)
	if specAttachment == nil || specAttachment.GetInterface() == "" {
		return proof, true, nil
	}
	// The order may reference the subnet by name while the BMI, its lease
	// statuses and the NetworkAttachment all carry the canonical id.
	subnetRef := privateSubnetRef(specAttachment)
	if subnetRef == "" {
		return proof, true, nil
	}
	interfaceName := specAttachment.GetInterface()
	privateLease := privateWorkerLease(bmi, subnetRef)
	if privateLease == nil || privateLease.GetInterface() != interfaceName || privateLease.GetIpAddress() == "" {
		return proof, true, nil
	}
	attachment := observed.workerNetworkAttachment(bmi.GetId(), interfaceName, subnetRef)
	if !selectedWorkerNetworkAttachmentReady(attachment, interfaceName, subnetRef) {
		return proof, true, nil
	}
	if !strings.EqualFold(privateLease.GetMacAddress(), attachment.Spec.Interface.MACAddress) {
		return proof, true, nil
	}
	proof.mac = attachment.Spec.Interface.MACAddress
	proof.leaseAddress = privateLease.GetIpAddress()
	proof.bindingReady = true
	return proof, true, nil
}

func (o *workerObservation) workerNetworkAttachment(id, interfaceName, subnetRef string) *v1alpha1.NetworkAttachment {
	for _, attachment := range o.networkAttachmentsByID[id] {
		if attachment.Spec.Interface.Name == interfaceName && attachment.Spec.Subnet == subnetRef {
			return attachment
		}
	}
	return o.networkAttachments[id]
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

func workerManagementPublicationReady(co *v1alpha1.ClusterOrder) (time.Time, bool) {
	condition := meta.FindStatusCondition(co.Status.Conditions,
		string(v1alpha1.ClusterOrderConditionManagementPublicationReady))
	if condition == nil || condition.Status != conditionStatusTrue || condition.LastTransitionTime.IsZero() {
		return time.Time{}, false
	}
	return condition.LastTransitionTime.Time, true
}

func workerAPIRecordsPublished(co *v1alpha1.ClusterOrder) bool {
	if co.Status.APIDNSRecordsPublishedTime == nil || co.Status.APIDNSRecordsPublishedTime.IsZero() {
		return false
	}
	for _, job := range co.Status.Jobs {
		if job.Task == "publish_public_dns_api" && job.Manager == v1alpha1.NetworkJobManagerNone &&
			job.State == v1alpha1.NetworkJobStateSucceeded {
			return true
		}
	}
	return false
}

func agentMatchesWorkerLease(agent *unstructured.Unstructured, mac, lease string) bool {
	if mac == "" || lease == "" {
		return false
	}
	leaseAddress, err := netip.ParseAddr(lease)
	if err != nil || !leaseAddress.Is4() {
		return false
	}
	interfaces, found, err := unstructured.NestedSlice(agent.Object, "status", "inventory", "interfaces")
	if err != nil || !found {
		return false
	}
	for _, raw := range interfaces {
		iface, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		interfaceMAC, _ := iface["macAddress"].(string)
		if !strings.EqualFold(interfaceMAC, mac) {
			continue
		}
		addresses, ok := iface["ipV4Addresses"].([]interface{})
		if !ok {
			continue
		}
		for _, rawAddress := range addresses {
			value, ok := rawAddress.(string)
			if !ok {
				continue
			}
			address, err := netip.ParsePrefix(value)
			if err == nil && address.Addr().Is4() && address.Addr() == leaseAddress {
				return true
			}
			addressValue, err := netip.ParseAddr(value)
			if err == nil && addressValue.Is4() && addressValue == leaseAddress {
				return true
			}
		}
	}
	return false
}

func registrationDeadline(
	worker v1alpha1.WorkerStatus,
	evidence workerNetworkProof,
	managementReady time.Time,
	apiRecordsPublished *time.Time,
	providerNetworking bool,
) *metav1.Time {
	latest := managementReady
	networkReady := evidence.networkReadyAt
	if !providerNetworking {
		networkReady = evidence.provisionReady
	}
	if networkReady.IsZero() || managementReady.IsZero() {
		return worker.RegistrationDeadline
	}
	if networkReady.After(latest) {
		latest = networkReady
	}
	if providerNetworking {
		if apiRecordsPublished == nil || apiRecordsPublished.IsZero() {
			return worker.RegistrationDeadline
		}
		if apiRecordsPublished.After(latest) {
			latest = *apiRecordsPublished
		}
	}
	if worker.AttemptStartedAt != nil && worker.AttemptStartedAt.After(latest) {
		latest = worker.AttemptStartedAt.Time
	}
	deadline := metav1.NewTime(latest.Add(agentRegistrationTimeout))
	if worker.RegistrationDeadline != nil && !deadline.After(worker.RegistrationDeadline.Time) {
		return worker.RegistrationDeadline
	}
	return &deadline
}
