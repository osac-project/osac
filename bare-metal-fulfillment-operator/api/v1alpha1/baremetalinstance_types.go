/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	opv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// BareMetalInstanceRunStrategy controls the desired power state of a BareMetalInstance.
// +kubebuilder:validation:Enum=Always;Halted;""
type BareMetalInstanceRunStrategy string

const (
	// RunStrategyUnspecified means power state is not managed.
	RunStrategyUnspecified BareMetalInstanceRunStrategy = ""

	// RunStrategyAlways keeps the instance powered on.
	RunStrategyAlways BareMetalInstanceRunStrategy = "Always"

	// RunStrategyHalted keeps the instance powered off.
	RunStrategyHalted BareMetalInstanceRunStrategy = "Halted"
)

// BareMetalInstanceSecureBoot is the Secure Boot mode for the instance.
// Empty preserves legacy behavior (ordinary UEFI).
// +kubebuilder:validation:Enum=Disabled;Preferred;Required;""
type BareMetalInstanceSecureBoot string

const (
	// SecureBootUnspecified preserves legacy CR behavior.
	SecureBootUnspecified BareMetalInstanceSecureBoot = ""

	// SecureBootDisabled requests ordinary UEFI without Secure Boot.
	SecureBootDisabled BareMetalInstanceSecureBoot = "Disabled"

	// SecureBootPreferred requests Secure Boot without a
	// guarantee; a provider that cannot enforce it may still boot the host.
	SecureBootPreferred BareMetalInstanceSecureBoot = "Preferred"

	// SecureBootRequired demands fail-closed Secure Boot
	// enforcement; provisioning fails rather than booting without it.
	SecureBootRequired BareMetalInstanceSecureBoot = "Required"
)

// BareMetalNetworkAttachment defines one NIC: a Subnet reference, optional SecurityGroup
// references, a physical interface binding, and primary gateway designation.
type BareMetalNetworkAttachment struct {
	// SubnetRef is the fulfillment Subnet ID. Must reference a Subnet in READY state.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="subnetRef is immutable"
	SubnetRef string `json:"subnetRef"`

	// SecurityGroupRefs lists fulfillment SecurityGroup IDs applied on this NIC.
	// +kubebuilder:validation:Optional
	SecurityGroupRefs []string `json:"securityGroupRefs,omitempty"`

	// Interface is the physical network port name bound to this attachment.
	// Fulfillment sets this from the selected BareMetalInstanceType's first fabric-role port
	// when it materializes a default network attachment; otherwise an omitted value remains unset.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="interface is immutable"
	Interface string `json:"interface,omitempty"`

	// Primary designates this attachment as the default gateway.
	// With a single attachment, omit primary or set true; false is rejected by the API.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == true",message="primary must be true when specified"
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="primary is immutable"
	Primary bool `json:"primary,omitempty"`
}

// BareMetalInstanceSpec defines the desired state of BareMetalInstance.
// +kubebuilder:validation:XValidation:rule="has(self.networkAttachments) == has(oldSelf.networkAttachments) && (!has(self.networkAttachments) || self.networkAttachments == oldSelf.networkAttachments)",message="networkAttachments are immutable after creation"
// +kubebuilder:validation:XValidation:rule="(has(self.secureBoot) ? self.secureBoot : \"\") == (has(oldSelf.secureBoot) ? oldSelf.secureBoot : \"\")",message="secureBoot is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.templateParameters) ? self.templateParameters : \"\") == (has(oldSelf.templateParameters) ? oldSelf.templateParameters : \"\")",message="templateParameters are immutable after creation"
type BareMetalInstanceSpec struct {
	// ExternalHostID is the host ID from external inventory (used by Host Management Operator as node identifier).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Type=string
	ExternalHostID string `json:"externalHostID"`
	// ExternalHostName is the host name from external inventory.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	ExternalHostName string `json:"externalHostName,omitempty"`
	// HostClass is host management backend class (e.g. openstack).
	HostClass string `json:"hostClass,omitempty"`
	// Selector defines host selection filters. HostSelector is required for label-based host selection.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="field is immutable"
	Selector HostSelectorSpec `json:"selector"`
	// InventoryLabels are labels to be applied to the host in the inventory system.
	// These labels are non-persistent and will be removed when the BareMetalInstance is deleted.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="field is immutable"
	InventoryLabels map[string]string `json:"inventorylabels,omitempty"`
	// InventoryPersistentLabels are labels to be applied to the host in the inventory system.
	// These labels are persistent and will remain on the host after the BareMetalInstance is deleted.
	// Persistent labels override InventoryLabels with the same key.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="field is immutable"
	InventoryPersistentLabels map[string]string `json:"inventorypersistentlabels,omitempty"`
	// TemplateID is the unique identifier of the host template to use.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=^[a-zA-Z_][a-zA-Z0-9._]*$
	TemplateID string `json:"templateID"`
	// TemplateParameters is a JSON-encoded map of the parameter values for the
	// selected host template.
	// The complete value is immutable after creation; change it by recreating
	// the instance.
	// +kubebuilder:validation:Optional
	TemplateParameters string `json:"templateParameters,omitempty"`
	// RunStrategy controls the desired power state of the instance.
	// "Always" keeps the instance powered on; "Halted" powers it off.
	// When empty, the operator will not manage the host's power state.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Always;Halted
	RunStrategy BareMetalInstanceRunStrategy `json:"runStrategy,omitempty"`
	// SecureBoot is the Secure Boot mode for the instance.
	// It is immutable after creation; an empty value and absence are
	// equivalent and preserve legacy CR behavior.
	// +kubebuilder:validation:Optional
	SecureBoot BareMetalInstanceSecureBoot `json:"secureBoot,omitempty"`
	// RestartTrigger is used to trigger a restart of the physical machine.
	// Change it to any value to trigger the restart.
	// The value itself is not important; only the change matters.
	// +kubebuilder:validation:Optional
	RestartTrigger int64 `json:"restartTrigger"`
	// NetworkAttachments for the bare metal instance. At most one tenant attachment is supported.
	// The complete value is immutable after creation; change it by recreating the instance.
	//
	// MaxItems is required for CEL cost budget calculation.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=1
	// +kubebuilder:validation:XValidation:rule="self.size() <= 1",message="at most one network attachment is supported"
	// +listType=map
	// +listMapKey=subnetRef
	NetworkAttachments []BareMetalNetworkAttachment `json:"networkAttachments,omitempty"`
}

// BareMetalInstancePhaseType is a valid value for .status.phase
type BareMetalInstancePhaseType string

const (
	// BareMetalInstancePhaseAllocating means searching for a free host to allocate
	BareMetalInstancePhaseAllocating BareMetalInstancePhaseType = "Allocating"

	// BareMetalInstancePhaseProgressing means the host is being worked on (allocating, provisioning, power changes, etc.)
	BareMetalInstancePhaseProgressing BareMetalInstancePhaseType = "Progressing"

	// BareMetalInstancePhaseReady means the host is ready and stable
	BareMetalInstancePhaseReady BareMetalInstancePhaseType = "Ready"

	// BareMetalInstancePhaseFailed means reconciliation has failed
	BareMetalInstancePhaseFailed BareMetalInstancePhaseType = "Failed"

	// BareMetalInstancePhaseDeleting means the resource is being deleted
	BareMetalInstancePhaseDeleting BareMetalInstancePhaseType = "Deleting"
)

// BareMetalInstanceConditionType is a valid value for .status.conditions.type
type BareMetalInstanceConditionType string

const (
	// HostConditionAllocated means the host has been allocated.
	HostConditionAllocated BareMetalInstanceConditionType = "Allocated"

	// HostConditionAvailable means the host is available for provisioning.
	HostConditionAvailable BareMetalInstanceConditionType = "Available"

	// HostConditionPowerSynced tracks the host power synchronization state.
	// Set condition status to True and reason to PowerOn when power on is successful.
	// Set condition status to True and reason to PowerOff when power off is successful.
	// Set condition status to False and reason to IronicAPIFailure when the operation fails.
	HostConditionPowerSynced BareMetalInstanceConditionType = "PowerSynced"

	// HostConditionProvisionTemplateComplete tracks provision template completion.
	// Set condition status True on success.
	// Set condition status False with reason Progressing or TemplateFailed while not complete.
	HostConditionProvisionTemplateComplete BareMetalInstanceConditionType = "ProvisionTemplateComplete"

	// HostConditionDeprovisionTemplateComplete tracks deprovision template completion.
	// Set condition status True on success.
	// Set condition status False with reason Progressing or TemplateFailed while not complete.
	HostConditionDeprovisionTemplateComplete BareMetalInstanceConditionType = "DeprovisionTemplateComplete"

	// HostConditionNetworkAttachmentsReady indicates all network attachments are provisioned.
	HostConditionNetworkAttachmentsReady BareMetalInstanceConditionType = "NetworkAttachmentsReady"

	// HostConditionIPDiscoveryComplete indicates DHCP lease discovery has completed.
	HostConditionIPDiscoveryComplete BareMetalInstanceConditionType = "IPDiscoveryComplete"

	// HostConditionNetworkHandoffComplete is set True once the fabric port has been
	// moved to the tenant network AND the post-provision reboot has completed, so the
	// OS has re-DHCPed on the tenant network. IP discovery and Ready gate on this.
	HostConditionNetworkHandoffComplete BareMetalInstanceConditionType = "NetworkHandoffComplete"

	// HostConditionNetworkOffboardComplete is set True during deletion once the
	// host has been powered off (while still on the tenant network) and the fabric
	// port has been moved back to the provisioning network. This ensures tenant
	// workloads never run on the provisioning network.
	HostConditionNetworkOffboardComplete BareMetalInstanceConditionType = "NetworkOffboardComplete"
)

// Host condition reason values
const (
	// HostConditionReasonProgressing indicates the template workflow is still running.
	HostConditionReasonProgressing = "Progressing"

	// HostConditionReasonRetrying indicates a failed template attempt will be retried.
	HostConditionReasonRetrying = "Retrying"

	// HostConditionReasonTemplateFailed indicates the template workflow failed.
	HostConditionReasonTemplateFailed = "TemplateFailed"

	// HostConditionReasonPowerOn indicates the host is powered on successfully.
	HostConditionReasonPowerOn = "PowerOn"

	// HostConditionReasonPowerOff indicates the host is powered off successfully.
	HostConditionReasonPowerOff = "PowerOff"

	// HostConditionReasonIronicAPIFailure indicates a power operation failed due to Ironic API error.
	HostConditionReasonIronicAPIFailure = "IronicAPIFailure"

	// HostConditionReasonPowerSyncFailed indicates a restart has failed
	HostConditionReasonPowerSyncFailed = "PowerSyncFailed"

	// HostConditionReasonPowerSyncRequired indicates a restart is still required but
	// has not been triggered yet — the host was busy transitioning when the restart
	// was attempted, so the reconciler backs off and retries. It is a benign
	// in-progress reason (not a failure) and, unlike Progressing, does not mark a
	// restart as already in flight, so the reconciler keeps re-triggering until a real
	// restart is initiated. Set by triggerRestart on management.ErrTransitioning.
	HostConditionReasonPowerSyncRequired = "PowerSyncRequired"

	// HostConditionReasonNoMatchingHosts indicates no hosts match the selector labels
	HostConditionReasonNoMatchingHosts = "NoMatchingHosts"

	// HostConditionReasonInvalidSelector indicates the host selector is missing or empty.
	HostConditionReasonInvalidSelector = "InvalidSelector"

	// HostConditionReasonInvalidInventoryLabels indicates the requested inventory
	// labels exceed the provider's per-host limit.
	HostConditionReasonInvalidInventoryLabels = "InvalidInventoryLabels"

	// HostConditionReasonSelectedPortMACUnavailable indicates inventory did not
	// provide a valid MAC for the selected network interface.
	HostConditionReasonSelectedPortMACUnavailable = "SelectedPortMACUnavailable"

	// HostConditionReasonNetworkAttachmentFailed indicates network attachment
	// provisioning failed.
	HostConditionReasonNetworkAttachmentFailed = "NetworkAttachmentFailed"

	HostConditionReasonPoweringOff          = "PoweringOff"
	HostConditionReasonPoweringOn           = "PoweringOn"
	HostConditionReasonNetworkHandoffFailed = "NetworkHandoffFailed"
	HostConditionReasonLeasePending         = "LeasePending"
	HostConditionReasonIPDiscoveryFailed    = "IPDiscoveryFailed"
	HostConditionReasonPowerOffFailed       = "PowerOffFailed"
	HostConditionReasonNetworkDetaching     = "NetworkDetaching"
	HostConditionReasonProvisioningDisabled = "ProvisioningDisabled"

	// HostConditionReasonSecureBootEnforcementUnsupported indicates a required
	// Secure Boot request was rejected because the provider can request but
	// not enforce Secure Boot.
	HostConditionReasonSecureBootEnforcementUnsupported = "SecureBootEnforcementUnsupported"

	// HostConditionReasonSecureBootUnsupported indicates a Secure Boot policy
	// was rejected because the provider cannot issue Secure Boot requests.
	HostConditionReasonSecureBootUnsupported = "SecureBootUnsupported"
)

// HostSelectorSpec defines host selection constraints.
type HostSelectorSpec struct {
	// HostSelector is a map of arbitrary selector key/value pairs
	// (for example managedBy, topology, rack, zone). Required for label-based host selection.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:XValidation:rule="self.all(key, !key.contains(' '))",message="selector keys must not contain spaces"
	// +kubebuilder:validation:XValidation:rule="self.all(key, self[key] != '')",message="selector values must not be empty"
	// +kubebuilder:validation:XValidation:rule="!self.exists(key, key == 'provisionState')",message="provisionState is a reserved key and cannot be set in hostSelector"
	HostSelector map[string]string `json:"hostSelector"`
}

// BareMetalNICStatus holds the MAC address of a single physical network interface.
type BareMetalNICStatus struct {
	// MAC is the hardware MAC address of this interface, lowercased (e.g. "aa:bb:cc:dd:ee:ff").
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`
	MAC string `json:"mac"`
}

// BareMetalHardware holds physical hardware metadata discovered from the inventory backend.
type BareMetalHardware struct {
	// NICs lists the physical network interfaces reported by the inventory backend.
	// +kubebuilder:validation:Optional
	NICs []BareMetalNICStatus `json:"nics,omitempty"`
}

// BareMetalNetworkAttachmentStatus captures the selected port and runtime
// networking state for a single NIC.
type BareMetalNetworkAttachmentStatus struct {
	// Interface is the physical interface name from the spec's network attachment.
	// +kubebuilder:validation:Optional
	Interface string `json:"interface,omitempty"`

	// SubnetRef is the fulfillment Subnet ID associated with this attachment.
	// +kubebuilder:validation:Optional
	SubnetRef string `json:"subnetRef,omitempty"`

	// MACAddress is the selected physical interface MAC in lowercase,
	// colon-separated form.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`
	MACAddress string `json:"macAddress,omitempty"`

	// IPAddress is the IP discovered after DHCP assignment.
	// +kubebuilder:validation:Optional
	IPAddress string `json:"ipAddress,omitempty"`

	// Primary indicates whether this attachment is the default gateway attachment.
	// +kubebuilder:validation:Optional
	Primary bool `json:"primary,omitempty"`
}

// BareMetalInstanceStatus defines the observed state of BareMetalInstance.
type BareMetalInstanceStatus struct {
	// SecureBootRequested is the persisted provider Secure Boot request.
	// False is distinct from absence; absence means no decision was stored.
	// +kubebuilder:validation:Optional
	SecureBootRequested *bool `json:"secureBootRequested,omitempty"`
	// Phase provides a single-value overview of the state of the BareMetalInstance
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Enum=Allocating;Progressing;Ready;Failed;Deleting
	Phase BareMetalInstancePhaseType `json:"phase,omitempty"`
	// ProvisioningJobs tracks the history of provision and deprovision operations
	// Ordered chronologically, with latest operations at the end
	// Limited to the last N jobs (configurable via OSAC_MAX_JOB_HISTORY, default 10)
	// +kubebuilder:validation:Optional
	ProvisioningJobs []opv1alpha1.JobStatus `json:"provisioningJobs,omitempty"`
	// NetworkingJobs tracks the history of network attachment provisioning/deprovisioning.
	// +kubebuilder:validation:Optional
	NetworkingJobs []opv1alpha1.JobStatus `json:"networkingJobs,omitempty"`
	// Conditions holds an array of metav1.Condition describing host state.
	// +kubebuilder:validation:Optional
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`
	// DesiredConfigVersion is a hash of the spec, used to detect spec changes and control retry behavior.
	// +kubebuilder:validation:Optional
	DesiredConfigVersion string `json:"desiredConfigVersion,omitempty"`
	// RunStrategy is the observed power state of the instance.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Always;Halted
	RunStrategy BareMetalInstanceRunStrategy `json:"runStrategy,omitempty"`
	// RestartTrigger is the observed restart version of the instance
	// +kubebuilder:validation:Optional
	RestartTrigger int64 `json:"restartTrigger"`
	// NetworkAttachmentStatuses captures runtime networking state for each NIC.
	// Populated by the operator after DHCP lease discovery.
	// +kubebuilder:validation:Optional
	NetworkAttachmentStatuses []BareMetalNetworkAttachmentStatus `json:"networkAttachmentStatuses,omitempty"`
	// Hardware holds physical hardware metadata fetched from the inventory backend at allocation time.
	// Absent until the inventory backend provides data.
	// +kubebuilder:validation:Optional
	Hardware *BareMetalHardware `json:"hardware,omitempty"`
}

// PrimaryIPAddress returns the IP address of the primary network attachment,
// or empty string if not yet discovered.
func (h *BareMetalInstance) PrimaryIPAddress() string {
	for _, nas := range h.Status.NetworkAttachmentStatuses {
		if nas.Primary && nas.IPAddress != "" {
			return nas.IPAddress
		}
	}
	// Single attachment is implicitly primary
	if len(h.Status.NetworkAttachmentStatuses) == 1 {
		return h.Status.NetworkAttachmentStatuses[0].IPAddress
	}
	return ""
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="has(self.spec) == has(oldSelf.spec)",message="spec presence is immutable after creation"
// +kubebuilder:resource:shortName=bmi
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Template",type=string,JSONPath=`.spec.templateID`
// +kubebuilder:printcolumn:name="HostClass",type=string,JSONPath=`.spec.hostClass`
// +kubebuilder:printcolumn:name="ExternalHostID",type=string,JSONPath=`.spec.externalHostID`

// BareMetalInstance is the Schema for the baremetalinstances API.
type BareMetalInstance struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   BareMetalInstanceSpec   `json:"spec,omitempty"`
	Status BareMetalInstanceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// BareMetalInstanceList contains a list of BareMetalInstance.
type BareMetalInstanceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BareMetalInstance `json:"items"`
}

func init() {
	SchemeBuilder.Register(&BareMetalInstance{}, &BareMetalInstanceList{})
}
