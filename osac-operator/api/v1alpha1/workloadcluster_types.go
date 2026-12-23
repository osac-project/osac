/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +kubebuilder:validation:Enum=MAAS_HUB;MAAS_SPOKE;VMAAS;CLAAS
type WorkloadClusterType string

const (
	WorkloadClusterTypeMaaSHub   WorkloadClusterType = "MAAS_HUB"
	WorkloadClusterTypeMaaSSpoke WorkloadClusterType = "MAAS_SPOKE"
	WorkloadClusterTypeVMaaS     WorkloadClusterType = "VMAAS"
	WorkloadClusterTypeCLaaS     WorkloadClusterType = "CLAAS"
)

// +kubebuilder:validation:XValidation:rule="!(self.clusterTypes.exists(t, t == 'MAAS_HUB') && self.clusterTypes.exists(t, t == 'MAAS_SPOKE'))",message="a WorkloadCluster cannot be both a MaaS Hub and a MaaS spoke"
// +kubebuilder:validation:XValidation:rule="has(self.maasSpokeConfig) == self.clusterTypes.exists(t, t == 'MAAS_SPOKE')",message="maasSpokeConfig is required exactly for the MaaS spoke type"
// +kubebuilder:validation:XValidation:rule="has(self.maasHubConfig) == self.clusterTypes.exists(t, t == 'MAAS_HUB')",message="maasHubConfig is required exactly for the MaaS Hub type"
// +kubebuilder:validation:XValidation:rule="has(self.secret) == self.clusterTypes.exists(t, t == 'MAAS_HUB')",message="secret is required exactly for the MaaS Hub type"
// +kubebuilder:validation:XValidation:rule="!self.clusterTypes.exists(t, t == 'MAAS_SPOKE') || size(self.maasSpokeConfig.maasHub) > 0",message="a MaaS spoke must reference its MaaS Hub WorkloadCluster"
type WorkloadClusterSpec struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	SourceHub string `json:"sourceHub"`
	// +kubebuilder:validation:MinLength=1
	Secret string `json:"secret,omitempty"`
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=4
	// +listType=set
	ClusterTypes    []WorkloadClusterType `json:"clusterTypes"`
	MaasHubConfig   *MaasHubConfig        `json:"maasHubConfig,omitempty"`
	MaasSpokeConfig *MaasSpokeConfig      `json:"maasSpokeConfig,omitempty"`
}

type MaasHubConfig struct{}

type MaasSpokeConfig struct {
	// +kubebuilder:validation:Required
	MaasHub        string                    `json:"maasHub"`
	AutoDiscovered bool                      `json:"autoDiscovered,omitempty"`
	ManagedCluster *MaasManagedClusterConfig `json:"managedCluster,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="!has(self.labels) || !(\"ai-grid/role\" in self.labels) || self.labels[\"ai-grid/role\"] in ['ingress', 'inference', 'combined']",message="ai-grid/role must be ingress, inference, or combined"
type MaasManagedClusterConfig struct {
	Name             string            `json:"name,omitempty"`
	Labels           map[string]string `json:"labels,omitempty"`
	Annotations      map[string]string `json:"annotations,omitempty"`
	HubAcceptsClient *bool             `json:"hubAcceptsClient,omitempty"`
}

type WorkloadClusterStatus struct {
	// ObservedGeneration identifies the spoke spec used to evaluate LabelsReconciled.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Deprecated: retained during upgrade so the MaaS controller can move an
	// identity written by the previous CRD into maasSpokeStatus.managedCluster.
	ManagedClusterIdentity string                     `json:"managedClusterIdentity,omitempty"`
	Conditions             []WorkloadClusterCondition `json:"conditions,omitempty"`
	MaaSSpokeStatus        *MaaSSpokeStatus           `json:"maasSpokeStatus,omitempty"`
}

type MaaSSpokeStatus struct {
	ManagedCluster *MaaSManagedClusterStatus `json:"managedCluster,omitempty"`
}

type MaaSManagedClusterStatus struct {
	Identity               string                      `json:"identity,omitempty"`
	CreationTimestamp      *metav1.Time                `json:"creationTimestamp,omitempty"`
	KubernetesVersion      string                      `json:"kubernetesVersion,omitempty"`
	Capacity               map[string]string           `json:"capacity,omitempty"`
	Allocatable            map[string]string           `json:"allocatable,omitempty"`
	State                  string                      `json:"state,omitempty"`
	StateMessage           string                      `json:"stateMessage,omitempty"`
	Location               *MaaSManagedClusterLocation `json:"location,omitempty"`
	GPUs                   *MaaSGPUInventory           `json:"gpus,omitempty"`
	AIGridMember           bool                        `json:"aiGridMember,omitempty"`
	Role                   string                      `json:"role,omitempty"`
	Site                   string                      `json:"site,omitempty"`
	LocationLabel          string                      `json:"locationLabel,omitempty"`
	Provisioning           string                      `json:"provisioning,omitempty"`
	Platform               string                      `json:"platform,omitempty"`
	Product                string                      `json:"product,omitempty"`
	ConsoleURL             string                      `json:"consoleUrl,omitempty"`
	OpenShiftVersion       string                      `json:"openshiftVersion,omitempty"`
	OpenShiftVersionClaim  string                      `json:"openshiftVersionClaim,omitempty"`
	MonitoringAPIServerURL string                      `json:"monitoringApiServerUrl,omitempty"`
}

type MaaSManagedClusterLocation struct {
	SiteName  string   `json:"siteName,omitempty"`
	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`
	Source    string   `json:"source,omitempty"`
	Problem   string   `json:"problem,omitempty"`
	Region    string   `json:"region,omitempty"`
}

type MaaSGPUInventory struct {
	Total          int32                  `json:"total,omitempty"`
	NodeCount      int32                  `json:"nodeCount,omitempty"`
	Configurations []MaaSGPUConfiguration `json:"configurations,omitempty"`
	Nodes          []MaaSGPUNode          `json:"nodes,omitempty"`
	// ObservedAt is the time of the last successful inventory search.
	ObservedAt *metav1.Time `json:"observedAt,omitempty"`
}

type MaaSGPUConfiguration struct {
	Product     string          `json:"product,omitempty"`
	MemoryMiB   int64           `json:"memoryMib,omitempty"`
	GPUsPerNode int32           `json:"gpusPerNode,omitempty"`
	NodeCount   int32           `json:"nodeCount,omitempty"`
	Sharing     *MaaSGPUSharing `json:"sharing,omitempty"`
}

type MaaSGPUSharing struct {
	Strategy    string `json:"strategy,omitempty"`
	Replicas    int32  `json:"replicas,omitempty"`
	MIGStrategy string `json:"migStrategy,omitempty"`
}

type MaaSGPUNode struct {
	Name               string          `json:"name,omitempty"`
	Vendor             string          `json:"vendor,omitempty"`
	Product            string          `json:"product,omitempty"`
	Count              int32           `json:"count,omitempty"`
	MemoryMiB          int64           `json:"memoryMib,omitempty"`
	Family             string          `json:"family,omitempty"`
	ComputeCapability  string          `json:"computeCapability,omitempty"`
	DriverVersion      string          `json:"driverVersion,omitempty"`
	CUDARuntimeVersion string          `json:"cudaRuntimeVersion,omitempty"`
	Sharing            *MaaSGPUSharing `json:"sharing,omitempty"`
	InstanceType       string          `json:"instanceType,omitempty"`
	Ready              bool            `json:"ready,omitempty"`
}

type WorkloadClusterCondition struct {
	Type               string                          `json:"type"`
	Status             metav1.ConditionStatus          `json:"status"`
	Reason             string                          `json:"reason,omitempty"`
	Message            string                          `json:"message,omitempty"`
	LastTransitionTime metav1.Time                     `json:"lastTransitionTime,omitempty"`
	LastObservedTime   *WorkloadClusterObservationTime `json:"lastObservedTime,omitempty"`
}

// WorkloadClusterObservationTime orders observations that complete within the same second.
// time.Time accepts both legacy whole-second values and fractional RFC3339 timestamps.
// +kubebuilder:validation:Type=string
// +kubebuilder:validation:Format=date-time
type WorkloadClusterObservationTime struct {
	time.Time
}

func (in *WorkloadClusterObservationTime) DeepCopyInto(out *WorkloadClusterObservationTime) {
	*out = *in
}

// WorkloadCluster registers a provider-managed Kubernetes cluster for OSAC workloads.
// +kubebuilder:object:root=true
// +kubebuilder:validation:XValidation:rule="(has(self.spec) && has(self.spec.maasSpokeConfig) && has(self.spec.maasSpokeConfig.autoDiscovered) && self.spec.maasSpokeConfig.autoDiscovered) == (has(oldSelf.spec) && has(oldSelf.spec.maasSpokeConfig) && has(oldSelf.spec.maasSpokeConfig.autoDiscovered) && oldSelf.spec.maasSpokeConfig.autoDiscovered)",message="autoDiscovered is immutable"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=wc
// +kubebuilder:printcolumn:name="TYPES",type=string,JSONPath=`.spec.clusterTypes`
// +kubebuilder:printcolumn:name="AVAILABLE",type=string,JSONPath=`.status.conditions[?(@.type=="Available")].status`
type WorkloadCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:validation:Required
	Spec   WorkloadClusterSpec   `json:"spec"`
	Status WorkloadClusterStatus `json:"status,omitempty"`
}

// WorkloadClusterList contains a list of WorkloadCluster objects.
// +kubebuilder:object:root=true
type WorkloadClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkloadCluster `json:"items"`
}
