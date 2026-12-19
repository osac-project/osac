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

// +kubebuilder:validation:Enum=INFERENCE;INGRESS;COMBINED
type AIGridRole string

const (
	AIGridRoleInference AIGridRole = "INFERENCE"
	AIGridRoleIngress   AIGridRole = "INGRESS"
	AIGridRoleCombined  AIGridRole = "COMBINED"
)

// +kubebuilder:validation:XValidation:rule="!(self.clusterTypes.exists(t, t == 'MAAS_HUB') && self.clusterTypes.exists(t, t == 'MAAS_SPOKE'))",message="a WorkloadCluster cannot be both a MaaS Hub and a MaaS spoke"
// +kubebuilder:validation:XValidation:rule="has(self.maasHubConfig) == self.clusterTypes.exists(t, t == 'MAAS_HUB')",message="maasHubConfig is required exactly for the MaaS Hub type"
// +kubebuilder:validation:XValidation:rule="has(self.maasSpokeConfig) == self.clusterTypes.exists(t, t == 'MAAS_SPOKE')",message="maasSpokeConfig is required exactly for the MaaS spoke type"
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

type MaasHubConfig struct {
	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`
}

type MaasSpokeConfig struct {
	// +kubebuilder:validation:Required
	MaasHub              string            `json:"maasHub"`
	Role                 AIGridRole        `json:"role"`
	ManagedClusterName   string            `json:"managedClusterName,omitempty"`
	AutoDiscovered       bool              `json:"autoDiscovered,omitempty"`
	ManagedClusterLabels map[string]string `json:"managedClusterLabels,omitempty"`
}

type WorkloadClusterStatus struct {
	// ObservedGeneration identifies the spoke spec used to evaluate LabelsReconciled.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// WatchID distinguishes Hub status writes across credential replacements.
	WatchID                string                     `json:"watchID,omitempty"`
	Conditions             []WorkloadClusterCondition `json:"conditions,omitempty"`
	ManagedClusterIdentity string                     `json:"managedClusterIdentity,omitempty"`
	MaasSpoke              *MaasSpokeObservation      `json:"maasSpoke,omitempty"`
}

type MaasSpokeObservation struct {
	AIGridEnabled bool       `json:"aiGridEnabled,omitempty"`
	AIGridRole    AIGridRole `json:"aiGridRole,omitempty"`
	Location      string     `json:"location,omitempty"`
	Site          string     `json:"site,omitempty"`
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
