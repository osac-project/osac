/*
Copyright 2025.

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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// ImageSourceType defines valid image source types
// +kubebuilder:validation:Enum=registry;http-url
type ImageSourceType string

const (
	// ImageSourceTypeRegistry indicates the image is from an OCI registry.
	ImageSourceTypeRegistry ImageSourceType = "registry"
	// ImageSourceTypeHTTPURL indicates a standalone disk image at an HTTP(S) URL.
	ImageSourceTypeHTTPURL ImageSourceType = "http-url"
)

// ImageSpec defines the VM image configuration.
// +kubebuilder:validation:XValidation:rule="self.sourceType != 'http-url' || has(self.sha256Digest)",message="sha256Digest is required for HTTP images"
type ImageSpec struct {
	// SourceType specifies the type of image source.
	// +kubebuilder:validation:Required
	SourceType ImageSourceType `json:"sourceType"`

	// SourceRef is the OCI image reference or HTTP(S) URL for the VM.
	// Example: "quay.io/fedora/fedora-coreos:stable"
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	SourceRef string `json:"sourceRef"`

	// SHA256Digest is the expected digest of the downloaded image.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F]{64}$`
	SHA256Digest string `json:"sha256Digest,omitempty"`
}

// DiskSpec defines disk configuration
type DiskSpec struct {
	// SizeGiB is the size of the disk in gibibytes
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	SizeGiB int32 `json:"sizeGiB"`

	// StorageTier is the name of the storage tier for this disk. Every disk must name a tier.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$`
	StorageTier string `json:"storageTier"`
}

// GpuSpec defines GPU passthrough configuration resolved from the InstanceType.
type GpuSpec struct {
	// PciDeviceSelector is the PCI vendor:device ID (e.g., "10DE:20B0").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	PciDeviceSelector string `json:"pciDeviceSelector"`

	// ResourceName is the Kubernetes device plugin resource (e.g., "nvidia.com/A100").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ResourceName string `json:"resourceName"`

	// Count is the number of GPU devices of this type.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=16
	Count int32 `json:"count"`
}

// RunStrategyType defines valid VM run strategies
// +kubebuilder:validation:Enum=Always;Halted
type RunStrategyType string

const (
	// RunStrategyAlways means the VM should always be running
	RunStrategyAlways RunStrategyType = "Always"

	// RunStrategyHalted means the VM should be stopped
	RunStrategyHalted RunStrategyType = "Halted"
)

// ComputeNetworkAttachment defines one NIC: a Subnet plus its SecurityGroups, by API ID.
type ComputeNetworkAttachment struct {
	// SubnetRef is the API ID of the Subnet.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	SubnetRef string `json:"subnetRef"`

	// SecurityGroupRefs lists the SecurityGroup API IDs.
	// +kubebuilder:validation:Optional
	SecurityGroupRefs []string `json:"securityGroupRefs,omitempty"`
}

// ComputeInstanceSpec defines the desired state of ComputeInstance
// +kubebuilder:validation:XValidation:rule="has(self.gpu) == has(oldSelf.gpu) && (!has(self.gpu) || self.gpu == oldSelf.gpu)",message="gpu is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.networkAttachments) == has(oldSelf.networkAttachments) && (!has(self.networkAttachments) || self.networkAttachments == oldSelf.networkAttachments)",message="networkAttachments are immutable after creation"
// +kubebuilder:validation:XValidation:rule="!(has(self.userDataSecretRef) && has(self.userDataFulfillmentSecretRef))",message="user data Secret references are mutually exclusive"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.userDataFulfillmentSecretRef) || (has(self.userDataFulfillmentSecretRef) && self.userDataFulfillmentSecretRef == oldSelf.userDataFulfillmentSecretRef)",message="userDataFulfillmentSecretRef is immutable once set"
type ComputeInstanceSpec struct {
	// TemplateID is the unique identifier of the compute instance template to use when creating this compute instance
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=^[a-zA-Z_][a-zA-Z0-9._]*$
	TemplateID string `json:"templateID"`

	// TemplateParameters allows passing additional template-specific parameters as JSON-encoded key-value pairs.
	// This complements the explicit fields (vCPUs, memoryGiB, etc.) and is used for:
	// - Template-specific parameters not covered by explicit fields (e.g., exposed_ports)
	// - Custom parameters defined by specific templates
	// +kubebuilder:validation:Optional
	TemplateParameters string `json:"templateParameters,omitempty"`

	// Image defines the VM image configuration
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="image is immutable"
	Image ImageSpec `json:"image"`

	// GuestOSFamily specifies the guest operating system family for the VM.
	// To support future OS families, this field is a freeform string.
	// Currently, any value other than "windows" will be treated as "linux".
	// This field is immutable after creation.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="guestOSFamily is immutable"
	GuestOSFamily string `json:"guestOSFamily,omitempty"`

	// VCPUs is the number of virtual CPUs
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=128
	VCPUs int32 `json:"vcpus"`

	// MemoryGiB is the memory in gibibytes
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	MemoryGiB int32 `json:"memoryGiB"`

	// BootDisk is the primary boot disk
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="bootDisk is immutable"
	BootDisk DiskSpec `json:"bootDisk"`

	// AdditionalDisks are supplementary disks
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="additionalDisks is immutable"
	AdditionalDisks []DiskSpec `json:"additionalDisks,omitempty"`

	// Gpu defines GPU passthrough configuration resolved from the InstanceType.
	// +kubebuilder:validation:Optional
	Gpu *GpuSpec `json:"gpu,omitempty"`

	// RunStrategy controls VM running state (MUTABLE)
	// +kubebuilder:validation:Required
	RunStrategy RunStrategyType `json:"runStrategy"`

	// UserDataSecretRef references cloud-init user data
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="userDataSecretRef is immutable"
	UserDataSecretRef *corev1.LocalObjectReference `json:"userDataSecretRef,omitempty"`

	// UserDataFulfillmentSecretRef references user data fetched by the provisioning job.
	// +kubebuilder:validation:Optional
	UserDataFulfillmentSecretRef *FulfillmentSecretReference `json:"userDataFulfillmentSecretRef,omitempty"`

	// SSHKey is the SSH public key
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="sshKey is immutable"
	SSHKey string `json:"sshKey,omitempty"`

	// NetworkAttachments optionally connects the instance to a Subnet and SecurityGroups.
	// At most one attachment is supported, and the complete value is immutable after creation.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:XValidation:rule="size(self) <= 1",message="at most one network attachment is supported"
	// +listType=map
	// +listMapKey=subnetRef
	NetworkAttachments []ComputeNetworkAttachment `json:"networkAttachments,omitempty"`

	// RestartRequestedAt is a timestamp signal to request a VM restart (MUTABLE).
	//
	// Set this field to the current time (usually NOW) to request a restart.
	// The controller will execute the restart if this timestamp is greater than
	// status.lastRestartedAt.
	//
	// This is a declarative signal mechanism - the timestamp is a monotonically
	// increasing value to detect new restart requests, not a scheduled time.
	// Typically set to the current time for immediate restarts.
	//
	// External schedulers can set this field on a schedule to implement
	// scheduled maintenance windows if needed.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Format=date-time
	RestartRequestedAt *metav1.Time `json:"restartRequestedAt,omitempty"`
}

// ComputeInstancePhaseType is a valid value for .status.phase
type ComputeInstancePhaseType string

const (
	// ComputeInstancePhaseStarting means the compute instance is starting
	ComputeInstancePhaseStarting ComputeInstancePhaseType = "Starting"

	// ComputeInstancePhaseRunning means the compute instance is running
	ComputeInstancePhaseRunning ComputeInstancePhaseType = "Running"

	// ComputeInstancePhaseFailed means the compute instance deployment or update has failed
	ComputeInstancePhaseFailed ComputeInstancePhaseType = "Failed"

	// ComputeInstancePhaseDeleting means there has been a request to delete the ComputeInstance
	ComputeInstancePhaseDeleting ComputeInstancePhaseType = "Deleting"

	// ComputeInstancePhaseStopping means the compute instance is in the process of being stopped
	ComputeInstancePhaseStopping ComputeInstancePhaseType = "Stopping"

	// ComputeInstancePhaseStopped means the compute instance is stopped
	ComputeInstancePhaseStopped ComputeInstancePhaseType = "Stopped"

	// ComputeInstancePhasePaused means the compute instance is paused
	ComputeInstancePhasePaused ComputeInstancePhaseType = "Paused"
)

// ComputeInstanceConditionType is a valid value for .status.conditions.type
type ComputeInstanceConditionType string

const (
	// ComputeInstanceConditionConfigurationApplied means the current spec configuration has been applied.
	// True when desiredConfigVersion == reconciledConfigVersion, False while configuration is being applied.
	ComputeInstanceConditionConfigurationApplied ComputeInstanceConditionType = "ConfigurationApplied"

	// ComputeInstanceConditionReady means the compute instance is ready (KubeVirt VM readiness reflected on the CR).
	ComputeInstanceConditionReady ComputeInstanceConditionType = "Ready"

	// ComputeInstanceConditionDiskRegistrationReady is set by Fulfillment after
	// it confirms the disk routes and publishes the direct-driver Volume IDs.
	ComputeInstanceConditionDiskRegistrationReady ComputeInstanceConditionType = "DiskRegistrationReady"

	// ComputeInstanceConditionRestartInProgress indicates a restart is in progress
	ComputeInstanceConditionRestartInProgress ComputeInstanceConditionType = "RestartInProgress"

	// ComputeInstanceConditionRestartFailed indicates a restart request has failed
	ComputeInstanceConditionRestartFailed ComputeInstanceConditionType = "RestartFailed"

	// ComputeInstanceConditionProvisioned means the infrastructure resources (compute, storage) have been allocated.
	// True when the KubeVirt VirtualMachine exists and storage provisioning is complete.
	ComputeInstanceConditionProvisioned ComputeInstanceConditionType = "Provisioned"

	// ComputeInstanceConditionRestartRequired means the compute instance requires a restart for
	// configuration changes to take effect. Synced from KubeVirt VM.Status.Conditions[RestartRequired].
	ComputeInstanceConditionRestartRequired ComputeInstanceConditionType = "RestartRequired"

	// ComputeInstanceConditionNetworkReady means the VM's NetworkAttachment is Ready and
	// its address is known (VMaaS networking design).
	ComputeInstanceConditionNetworkReady ComputeInstanceConditionType = "NetworkReady"
)

// NetworkReady condition reasons of a ComputeInstance (VMaaS networking design).
const (
	ComputeInstanceReasonNetworkAttachmentProgressing = "NetworkAttachmentProgressing"
	ComputeInstanceReasonNetworkAttachmentFailed      = "NetworkAttachmentFailed"
	ComputeInstanceReasonVMNotRunning                 = "VMNotRunning"
	ComputeInstanceReasonWaitingForIPAddress          = "WaitingForIPAddress"
	ComputeInstanceReasonWaitingForFabricBinding      = "WaitingForFabricBinding"
	ComputeInstanceReasonIPDiscovered                 = "IPDiscovered"
	// ReasonProvisioningDisabled (networking_common_types.go) is also a NetworkReady reason.
)

// VirtualMachineReferenceType contains a reference to the KubeVirt VirtualMachine CR created by this ComputeInstance
type VirtualMachineReferenceType struct {
	// Namespace that contains the VirtualMachine resources
	Namespace                  string `json:"namespace"`
	KubeVirtVirtualMachineName string `json:"kubeVirtVirtualMachineName"`
}

// TenantReferenceType contains a reference to the tenant that contains the ComputeInstance resources
type TenantReferenceType struct {
	// Name of the tenant
	Name string `json:"name"`
	// Namespace of the tenant
	Namespace string `json:"namespace"`
}

// ComputeInstanceProvisioningFailure is the latest tenant-safe provisioning failure.
type ComputeInstanceProvisioningFailure struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=ProviderReported;ResultRejected;TimedOut;JobLost;JobNotStarted;InvalidResult;ProviderError
	Reason string `json:"reason,omitempty"`
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Message string `json:"message,omitempty"`
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	Attempt int32 `json:"attempt,omitempty"`
	// +kubebuilder:validation:Required
	ObservedAt *metav1.Time `json:"observedAt,omitempty"`
}

// ComputeInstanceVolumeStatus describes the selected storage for a VM disk.
type ComputeInstanceVolumeStatus struct {
	// DiskKey is boot for the boot disk or disk-N for an additional disk.
	// +kubebuilder:validation:Pattern=`^(boot|disk-[1-9][0-9]*)$`
	DiskKey      string `json:"diskKey"`
	StorageClass string `json:"storageClass"`
	Provisioner  string `json:"provisioner"`
	// VolumeID is the Fulfillment Volume ID once registration is known.
	VolumeID string `json:"volumeID,omitempty"`
}

const OSACCSIProvisioner = "csi.osac.openshift.io"

// ComputeInstanceStatus defines the observed state of ComputeInstance.
type ComputeInstanceStatus struct {
	// Volumes describes the selected storage and registration of each disk.
	// +listType=map
	// +listMapKey=diskKey
	Volumes []ComputeInstanceVolumeStatus `json:"volumes,omitempty"`

	// LastProvisioningFailure retains the latest failure until success, deletion or a new configuration.
	// +kubebuilder:validation:Optional
	LastProvisioningFailure *ComputeInstanceProvisioningFailure `json:"lastProvisioningFailure,omitempty"`

	// Phase provides a single-value overview of the state of the ComputeInstance
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Enum=Starting;Running;Failed;Deleting;Stopping;Stopped;Paused
	Phase ComputeInstancePhaseType `json:"phase,omitempty"`

	// PhaseTransitionTime records when the controller last changed Phase. It moves only
	// when Phase changes, so metering can bill state changes from the moment they happened
	// rather than from when feedback noticed them: during a fulfillment outage every
	// transition would otherwise be dated at recovery. It follows the RunningConfigSince
	// pattern: stamped once per phase change, kept when unchanged.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Format=date-time
	PhaseTransitionTime *metav1.Time `json:"phaseTransitionTime,omitempty"`

	// Conditions holds an array of metav1.Condition that describe the state of the ComputeInstance
	// +kubebuilder:validation:Optional
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`

	// Reference to the KubeVirt VirtualMachine CR created by this ComputeInstance
	// +kubebuilder:validation:Optional
	VirtualMachineReference *VirtualMachineReferenceType `json:"virtualMachineReference,omitempty"`

	// Reference to the tenant that contains the ComputeInstance resources
	// +kubebuilder:validation:Optional
	TenantReference *TenantReferenceType `json:"tenantReference,omitempty"`

	// DesiredConfigVersion is the version (hash) of the desired configuration of the ComputeInstance
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	DesiredConfigVersion string `json:"desiredConfigVersion,omitempty"`

	// LastRestartedAt records when the last restart was initiated by the controller.
	//
	// This is set to spec.restartRequestedAt when the controller processes a restart request.
	// It will be empty if no restart has been performed yet.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Format=date-time
	LastRestartedAt *metav1.Time `json:"lastRestartedAt,omitempty"`

	// RunningConfigVersion is the desired config version that the controller observed
	// actually running: the instance is Running, that configuration is applied, and no
	// restart required to realize it is pending.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	RunningConfigVersion string `json:"runningConfigVersion,omitempty"`

	// RunningInstanceTypeName is the instance type name that was current when
	// RunningConfigVersion was recorded. It is part of the running-config identity:
	// the config version hashes the resolved resources, so two types with identical
	// cores and memory hash to the same version, and a resize between them must still
	// move RunningConfigSince.
	// +kubebuilder:validation:Optional
	RunningInstanceTypeName string `json:"runningInstanceTypeName,omitempty"`

	// RunningConfigSince records when the controller observed the configuration named
	// by RunningConfigVersion running. It moves only when RunningConfigVersion changes,
	// so metering can bill the running instance type from the time it actually started
	// running rather than from when the change was reported downstream.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Format=date-time
	RunningConfigSince *metav1.Time `json:"runningConfigSince,omitempty"`

	// StoragePreparationConfigVersion records the desiredConfigVersion used by
	// the latest prepare-storage attempt. A spec change allows a failed attempt
	// to run again while the disks still need StorageClasses.
	// +kubebuilder:validation:Optional
	StoragePreparationConfigVersion string `json:"storagePreparationConfigVersion,omitempty"`

	// ProvisionConfigVersion is the desiredConfigVersion the latest provision
	// attempt ran with. The configuration is applied when the provision entry
	// succeeded with the current desiredConfigVersion; a later spec change
	// (for example a restart request) runs the provision job again as a new attempt.
	// +kubebuilder:validation:Optional
	ProvisionConfigVersion string `json:"provisionConfigVersion,omitempty"`

	// ProvisioningJobs tracks the history of provision and deprovision operations
	// Ordered chronologically, with latest operations at the end
	// Limited to the last N jobs (configurable via OSAC_MAX_JOB_HISTORY, default 10)
	// +kubebuilder:validation:Optional
	ProvisioningJobs []JobStatus `json:"provisioningJobs,omitempty"`

	// Jobs tracks the provision and deprovision jobs (manager none), one entry
	// per task (network manager contract §4.7 Job tracking).
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=task
	// +listMapKey=manager
	Jobs []NetworkJobStatus `json:"jobs,omitempty"`

	// ComputeNetworkAttachmentStatuses reports the Subnet ID and IPv4 address for each configured network attachment.
	// +kubebuilder:validation:Optional
	ComputeNetworkAttachmentStatuses []ComputeNetworkAttachmentStatus `json:"computeNetworkAttachmentStatuses,omitempty"`

	// Interfaces reports addresses of OSAC-managed interfaces, independent of attachment readiness.
	// Without a running VMI, only MACs configured in the VM template are reported.
	// +kubebuilder:validation:Optional
	Interfaces []ComputeInstanceInterfaceStatus `json:"interfaces,omitempty"`

	// ExternalIPAddress is the external IP address attached to this instance via an ExternalIPAttachment.
	// Populated when an ExternalIPAttachment in state "Ready" references this ComputeInstance.
	// +kubebuilder:validation:Optional
	ExternalIPAddress string `json:"externalIPAddress,omitempty"`
}

// ComputeInstanceInterfaceStatus reports addresses of one guest-facing VM interface.
type ComputeInstanceInterfaceStatus struct {
	// Name is the interface name from the VMI network definition.
	Name string `json:"name"`

	// IPAddress is the IPv4 address accepted by the ComputeInstance controller, if known.
	// +kubebuilder:validation:Optional
	IPAddress string `json:"ipAddress,omitempty"`

	// MACAddress is the canonical guest-facing MAC reported by the VMI or configured in the VM template.
	// +kubebuilder:validation:Optional
	MACAddress string `json:"macAddress,omitempty"`
}

// ComputeNetworkAttachmentStatus contains the discovered Subnet ID and IP address for one network attachment.
type ComputeNetworkAttachmentStatus struct {
	// SubnetRef is the ID of the Subnet assigned to the attachment.
	SubnetRef string `json:"subnetRef"`

	// IPAddress is the IPv4 address reported by the VMI interface.
	// +kubebuilder:validation:Optional
	IPAddress string `json:"ipAddress,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ci
// +kubebuilder:printcolumn:name="Template",type=string,JSONPath=`.spec.templateID`
// +kubebuilder:printcolumn:name="vCPUs",type=integer,JSONPath=`.spec.vcpus`
// +kubebuilder:printcolumn:name="Memory",type=integer,JSONPath=`.spec.memoryGiB`
// +kubebuilder:printcolumn:name="OS",type=string,JSONPath=`.spec.guestOSFamily`
// +kubebuilder:printcolumn:name="RunStrategy",type=string,JSONPath=`.spec.runStrategy`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="IP",type=string,JSONPath=`.status.interfaces[0].ipAddress`
// +kubebuilder:printcolumn:name="ExternalIP",type=string,JSONPath=`.status.externalIPAddress`,priority=1

// ComputeInstance is the Schema for the computeinstances API
type ComputeInstance struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec defines the desired state of ComputeInstance
	// +required
	Spec ComputeInstanceSpec `json:"spec"`

	// status defines the observed state of ComputeInstance
	// +optional
	Status ComputeInstanceStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// ComputeInstanceList contains a list of ComputeInstance
type ComputeInstanceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ComputeInstance `json:"items"`
}

// GetName returns the name of the ComputeInstance resource
func (ci *ComputeInstance) GetName() string {
	return ci.ObjectMeta.Name
}

// PrimarySubnetRef returns the Subnet CR name used for VM placement and the subnet-namespace annotation:
// the first networkAttachments[].subnetRef when that list is non-empty, otherwise empty string.
func (s ComputeInstanceSpec) PrimarySubnetRef() string {
	if len(s.NetworkAttachments) > 0 {
		return s.NetworkAttachments[0].SubnetRef
	}
	return ""
}
