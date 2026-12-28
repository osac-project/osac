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

// NetworkClassDefaults are the tenant networking defaults of the deployment.
type NetworkClassDefaults struct {
	// VirtualNetworkIPv4CIDR is the default VirtualNetwork CIDR.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:XValidation:rule="string(cidr(self).masked()) == self && !self.contains(':')",message="virtualNetworkIpv4Cidr must be a canonical IPv4 CIDR"
	VirtualNetworkIPv4CIDR string `json:"virtualNetworkIpv4Cidr"`

	// SubnetIPv4CIDR is the default Subnet CIDR, inside VirtualNetworkIPv4CIDR.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:XValidation:rule="string(cidr(self).masked()) == self && !self.contains(':')",message="subnetIpv4Cidr must be a canonical IPv4 CIDR"
	SubnetIPv4CIDR string `json:"subnetIpv4Cidr"`

	// IngressRules are the rules of the default SecurityGroup for ingress traffic.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=100
	IngressRules []SecurityRule `json:"ingressRules,omitempty"`

	// EgressRules are the rules of the default SecurityGroup for egress traffic.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=100
	EgressRules []SecurityRule `json:"egressRules,omitempty"`
}

// NetworkClassEastWestCapabilities enables east-west fabrics.
type NetworkClassEastWestCapabilities struct {
	// SupportsEastWestEthernet enables Ethernet east-west FabricDomains.
	// +kubebuilder:validation:Optional
	SupportsEastWestEthernet bool `json:"supportsEastWestEthernet,omitempty"`
}

// NetworkClassSpec defines the desired state of NetworkClass. It is immutable
// after creation.
// +kubebuilder:validation:XValidation:rule="(has(self.fabricManager) && self.fabricManager != '') || (has(self.k8sManager) && self.k8sManager != '')",message="fabricManager is required unless a k8sManager is selected"
// +kubebuilder:validation:XValidation:rule="(has(self.fabricManager) ? self.fabricManager : '') == (has(oldSelf.fabricManager) ? oldSelf.fabricManager : '')",message="fabricManager is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.k8sManager) == has(oldSelf.k8sManager) && (!has(self.k8sManager) || self.k8sManager == oldSelf.k8sManager)",message="k8sManager is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.secondaryK8sManager) ? self.secondaryK8sManager : '') == (has(oldSelf.secondaryK8sManager) ? oldSelf.secondaryK8sManager : '')",message="secondaryK8sManager is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.eastWestCapabilities) == has(oldSelf.eastWestCapabilities) && (!has(self.eastWestCapabilities) || self.eastWestCapabilities == oldSelf.eastWestCapabilities)",message="eastWestCapabilities is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.externalIPProtocolPorts) == has(oldSelf.externalIPProtocolPorts) && (!has(self.externalIPProtocolPorts) || self.externalIPProtocolPorts == oldSelf.externalIPProtocolPorts)",message="externalIPProtocolPorts is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.fabricManager) && self.fabricManager != '') || (has(self.externalIPProtocolPorts) && size(self.externalIPProtocolPorts) > 0)",message="externalIPProtocolPorts is required when fabricManager is empty: a Kubernetes-only class needs at least one protocol and port pair"
type NetworkClassSpec struct {
	// FabricManager is the registration name of the Fabric Manager. A Kubernetes-only
	// deployment leaves it empty and selects a Kubernetes Manager whose registration
	// permits standalone operation.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	FabricManager string `json:"fabricManager,omitempty"`

	// K8sManager is the registration name of the OSAC Kubernetes Manager; empty for none.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	K8sManager string `json:"k8sManager,omitempty"`

	// SecondaryK8sManager is the registration name of the OSAC Kubernetes Manager of secondary-role
	// VirtualNetworks; empty for none. It needs K8sManager and FabricManager.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=63
	SecondaryK8sManager string `json:"secondaryK8sManager,omitempty"`

	// Defaults are the tenant networking defaults.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="defaults is immutable"
	Defaults NetworkClassDefaults `json:"defaults"`

	// EastWestCapabilities enables east-west fabrics.
	// +kubebuilder:validation:Optional
	EastWestCapabilities *NetworkClassEastWestCapabilities `json:"eastWestCapabilities,omitempty"`

	// AddressPlan is the Subnet address plan, in sixteenths.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="addressPlan is immutable"
	AddressPlan SubnetAddressPlan `json:"addressPlan"`

	// ExternalIPProtocolPorts are the inbound protocol and port pairs a Kubernetes-only installation offers to tenant
	// VMs. A Fabric-backed class carries none: its ExternalIP is an address mapping, not a port surface.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:XValidation:rule="self.all(x, self.exists_one(y, y == x))",message="externalIPProtocolPorts must not repeat a protocol and port pair"
	ExternalIPProtocolPorts []NetworkClassExternalIPProtocolPort `json:"externalIPProtocolPorts,omitempty"`
}

// NetworkClassExternalIPProtocolPort is one inbound ExternalIP protocol and port pair.
type NetworkClassExternalIPProtocolPort struct {
	// Protocol is the Service protocol.
	// +kubebuilder:validation:Enum=TCP;UDP
	Protocol string `json:"protocol"`

	// Port is the Service port.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`
}

// NetworkClassStatus defines the observed state of NetworkClass.
type NetworkClassStatus struct {
	// Conditions holds the Ready condition: True with reason Succeeded once the
	// managers resolved, False with reason Failed and the reason in its message.
	// +kubebuilder:validation:Optional
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`

	// NetworkManagers are the resolved managers.
	// +kubebuilder:validation:Optional
	NetworkManagers *NetworkManagers `json:"networkManagers,omitempty"`

	// NetworkType is the resolved network type; empty without a Kubernetes Manager.
	// +kubebuilder:validation:Optional
	NetworkType NetworkType `json:"networkType,omitempty"`

	// SecurityGroupICMP is true when every resolved manager declares
	// security_group_icmp. Unset while the managers are not resolved.
	// +kubebuilder:validation:Optional
	SecurityGroupICMP *bool `json:"securityGroupIcmp,omitempty"`

	// SecurityGroupPhysicalNoop is true when the resolved Fabric Manager declares
	// security_group_physical_noop, so physical worker traffic is unfiltered. It is
	// false when the manager does not declare the capability, and unset while the
	// managers are not resolved, while resolution failed, or when provider
	// networking is disabled.
	// +kubebuilder:validation:Optional
	SecurityGroupPhysicalNoop *bool `json:"securityGroupPhysicalNoop,omitempty"`

	// EgressGuardRequired is true when the resolved Kubernetes Manager requires
	// the OSAC egress guard: no VM traffic may leave the VirtualNetwork while no
	// NATGateway path is available. It is derived from the registration's
	// egress_guard_required property, which defaults to false, and is independent
	// of standalone capability. Unset while the managers are not resolved.
	// +kubebuilder:validation:Optional
	EgressGuardRequired *bool `json:"egressGuardRequired,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=nc
// +kubebuilder:printcolumn:name="FabricManager",type=string,JSONPath=`.spec.fabricManager`
// +kubebuilder:printcolumn:name="K8sManager",type=string,JSONPath=`.spec.k8sManager`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// NetworkClass is the deployment's network manager selection, tenant defaults
// and Subnet address plan. The fulfillment controller creates it in the hub
// networking namespace with the label osac.openshift.io/networkclass-uuid.
type NetworkClass struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec defines the desired state of NetworkClass
	// +required
	Spec NetworkClassSpec `json:"spec"`

	// status defines the observed state of NetworkClass
	// +optional
	Status NetworkClassStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// NetworkClassList contains a list of NetworkClass
type NetworkClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NetworkClass `json:"items"`
}
