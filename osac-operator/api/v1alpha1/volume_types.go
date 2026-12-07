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
)

// VolumeTopology carries CSI-style placement segments for a volume request.
type VolumeTopology struct {
	// Segments is a CSI-style topology map (e.g. {"osac.io/node": "worker-1"}).
	// Keys mirror CSI topology keys; values are scheduler-resolved.
	Segments map[string]string `json:"segments,omitempty"`
}

// ComputeInstanceLocalReference identifies the ComputeInstance that owns a
// volume. It follows the OSAC localReference standard and is carried
// verbatim from the ComputeInstance reference.
type ComputeInstanceLocalReference struct {
	// ID is the ComputeInstance API identifier.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`

	// Name is the ComputeInstance name, carried for observability.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name,omitempty"`
}

// ClusterLocalReference identifies the Cluster that owns a volume. It
// follows the OSAC localReference standard.
type ClusterLocalReference struct {
	// ID is the Cluster API identifier.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`

	// Name is the Cluster name, carried for observability.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name,omitempty"`
}

// DiskImageReference identifies a DiskImage catalog object that a volume is
// provisioned from. It follows the OSAC fullResourceReference standard,
// minus the legacy `shared` selector: that field is stripped before the
// record is persisted and is not projected onto the CR. The reference
// resolves by ID.
type DiskImageReference struct {
	// ID is the fulfillment record identifier of the DiskImage.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`

	// Name is the DiskImage name, carried for observability.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name,omitempty"`

	// Project is the DiskImage project, carried for observability.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	Project string `json:"project,omitempty"`
}

// VolumeSpec defines the desired state of Volume. The type-level rules keep
// the optional immutable fields' presence stable across updates: a field-level
// self == oldSelf rule alone is skipped by the API server when the field is
// absent from the old or the new object, so removing and re-adding the field
// would bypass the value check.
// +kubebuilder:validation:XValidation:rule="has(self.topology) == has(oldSelf.topology) && (!has(self.topology) || self.topology == oldSelf.topology)",message="topology is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.computeInstance) == has(oldSelf.computeInstance) && (!has(self.computeInstance) || self.computeInstance == oldSelf.computeInstance)",message="computeInstance owner is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.cluster) == has(oldSelf.cluster) && (!has(self.cluster) || self.cluster == oldSelf.cluster)",message="cluster owner is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.computeInstance) ? 1 : 0) + (has(self.cluster) ? 1 : 0) <= 1",message="at most one owner may be set"
// +kubebuilder:validation:XValidation:rule="has(self.diskImage) == has(oldSelf.diskImage) && (!has(self.diskImage) || self.diskImage == oldSelf.diskImage)",message="diskImage is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.diskKey) == has(oldSelf.diskKey) && (!has(self.diskKey) || self.diskKey == oldSelf.diskKey)",message="diskKey is immutable"
type VolumeSpec struct {
	// StorageTier is the name of the StorageTier that determines which provider
	// and protocol serve this volume.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="storageTier is immutable"
	StorageTier string `json:"storageTier"`

	// SizeGiB is the requested storage capacity in gibibytes.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="sizeGiB is immutable"
	SizeGiB int64 `json:"sizeGiB"`

	// AccessMode is the Kubernetes access mode for the volume.
	// https://kubernetes.io/docs/concepts/storage/persistent-volumes/#access-modes
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=ReadWriteOnce;ReadOnlyMany;ReadWriteMany;ReadWriteOncePod
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="accessMode is immutable"
	AccessMode VolumeAccessMode `json:"accessMode"`

	// Topology carries CSI-style placement constraints for this volume.
	// For node-local backends (e.g. LVMS), the "osac.io/node" segment
	// pins the volume to the scheduler-selected node; the ComputeInstance
	// using this volume is then node-pinned. For network backends,
	// topology may carry zone/region segments or be empty.
	// The target CSI driver must support WaitForFirstConsumer and
	// advertise VOLUME_ACCESSIBILITY_CONSTRAINTS for topology to take
	// effect. Immutable after creation.
	// +kubebuilder:validation:Optional
	Topology *VolumeTopology `json:"topology,omitempty"`

	// Owner: the workload that owns this volume's lifecycle. At most one
	// owner field may be set; unset means a standalone volume. Once set,
	// the owner is immutable — no owner-to-owner moves and no un-adopting.
	// CaaS volumes are owned by their CaaS cluster, for which a dedicated
	// owner arm is future work.
	ComputeInstance *ComputeInstanceLocalReference `json:"computeInstance,omitempty"`

	// Cluster that owns this volume. See the computeInstance field for
	// owner semantics.
	Cluster *ClusterLocalReference `json:"cluster,omitempty"`

	// DiskKey is which of the owner's disks this volume is ("boot",
	// "disk-1", ...), projected from the record. The Volume controller
	// uses it with the owner arm to derive the DataVolume name
	// (`ci-<owner-id>-<disk-key>`).
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	DiskKey string `json:"diskKey,omitempty"`

	// DiskImage references the DiskImage catalog object the volume is
	// provisioned from. Absent for blank disks. Immutable after creation.
	// +kubebuilder:validation:Optional
	DiskImage *DiskImageReference `json:"diskImage,omitempty"`
}

// VolumeAccessMode defines valid Kubernetes PersistentVolume access modes.
// https://kubernetes.io/docs/concepts/storage/persistent-volumes/#access-modes
// +kubebuilder:validation:Enum=ReadWriteOnce;ReadOnlyMany;ReadWriteMany;ReadWriteOncePod
type VolumeAccessMode string

const (
	VolumeAccessModeReadWriteOnce    VolumeAccessMode = "ReadWriteOnce"
	VolumeAccessModeReadOnlyMany     VolumeAccessMode = "ReadOnlyMany"
	VolumeAccessModeReadWriteMany    VolumeAccessMode = "ReadWriteMany"
	VolumeAccessModeReadWriteOncePod VolumeAccessMode = "ReadWriteOncePod"
)

// VolumeProtocol defines valid storage protocols for volumes.
// When adding a value here, also add it to the kubebuilder Enum below, to the
// crdProtocolToProto switch in internal/controller/volume_feedback_controller.go,
// and to allVolumeProtocols in that controller's test (which fails if the switch
// is left incomplete).
// +kubebuilder:validation:Enum=Block;NFS
type VolumeProtocol string

const (
	VolumeProtocolBlock VolumeProtocol = "Block"
	VolumeProtocolNFS   VolumeProtocol = "NFS"
)

// VolumePhaseType is a valid value for .status.phase
type VolumePhaseType string

const (
	VolumePhaseProgressing VolumePhaseType = "Progressing"
	VolumePhaseReady       VolumePhaseType = "Ready"
	VolumePhaseFailed      VolumePhaseType = "Failed"
	VolumePhaseDeleting    VolumePhaseType = "Deleting"
	VolumePhaseDeleted     VolumePhaseType = "Deleted"
)

// VolumeConditionType is a valid value for .status.conditions.type
type VolumeConditionType string

const (
	// VolumeConditionVendorProvisioned indicates whether the volume has been
	// provisioned on the vendor storage array.
	VolumeConditionVendorProvisioned VolumeConditionType = "VendorProvisioned"
	// VolumeConditionDataVolumeProvisioned indicates whether the DataVolume
	// backing a ComputeInstance-owned volume exists and is adopted by this
	// controller. It is informational: it never gates ordering, and import
	// progress or failure is reported through the phase and the condition
	// message, not through the condition status.
	VolumeConditionDataVolumeProvisioned VolumeConditionType = "DataVolumeProvisioned"
)

// VolumeStatus defines the observed state of Volume.
type VolumeStatus struct {
	// Phase provides a single-value overview of the state of the Volume.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Progressing;Ready;Failed;Deleting;Deleted
	Phase VolumePhaseType `json:"phase,omitempty"`

	// Conditions holds an array of metav1.Condition that describe the state of the Volume.
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=type
	// +patchStrategy=merge
	// +patchMergeKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// VendorVolumeID is the opaque identifier assigned by the vendor storage array.
	// Set by the Volume controller after vendor CSI CreateVolume succeeds.
	// +kubebuilder:validation:Optional
	VendorVolumeID string `json:"vendorVolumeID,omitempty"`

	// Provider identifies the registered VendorProvisioner implementation selected for this volume.
	// Resolved during tier resolution at creation time.
	// +kubebuilder:validation:Optional
	Provider string `json:"provider,omitempty"`

	// Protocol is the storage protocol used for this volume.
	// Resolved during tier resolution at creation time.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Block;NFS
	Protocol VolumeProtocol `json:"protocol,omitempty"`

	// VendorContext holds backend-specific attach parameters needed by the vendor CSI controller
	// (for example VAST's "subsystem" and "vip_pool_name"). Opaque to the operator's own
	// reconciliation logic: set from the same parameters used for the vendor CreateVolume call,
	// synced to fulfillment-service by the feedback controller, and forwarded unchanged by
	// osac-csi-driver to the vendor CSI controller's ControllerPublishVolume.
	// +kubebuilder:validation:Optional
	VendorContext map[string]string `json:"vendorContext,omitempty"`

	// StateTransitionTime is the authoritative time at which the lifecycle
	// phase last changed.
	// +kubebuilder:validation:Optional
	StateTransitionTime *metav1.Time `json:"stateTransitionTime,omitempty"`

	// ProvisionedSizeGiB is the capacity last committed on the vendor array.
	// +kubebuilder:validation:Optional
	ProvisionedSizeGiB int64 `json:"provisionedSizeGiB,omitempty"`

	// VMNamespace is the workload namespace recorded before creating storage
	// for a ComputeInstance-owned volume.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	VMNamespace string `json:"vmNamespace,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=vol
// +kubebuilder:printcolumn:name="Tier",type=string,JSONPath=`.spec.storageTier`
// +kubebuilder:printcolumn:name="Size",type=integer,JSONPath=`.spec.sizeGiB`
// +kubebuilder:printcolumn:name="Access",type=string,JSONPath=`.spec.accessMode`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=`.status.provider`,priority=1
// +kubebuilder:printcolumn:name="VendorID",type=string,JSONPath=`.status.vendorVolumeID`,priority=1

// Volume is the Schema for the volumes API.
type Volume struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// +required
	Spec VolumeSpec `json:"spec"`

	// +optional
	Status VolumeStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// VolumeList contains a list of Volume.
type VolumeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Volume `json:"items"`
}
