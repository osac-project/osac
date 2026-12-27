// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// CUDN is the native ClusterUserDefinedNetwork resource shape used by the simulator.
type CUDN struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              CUDNSpec   `json:"spec,omitzero"`
	Status            CUDNStatus `json:"status,omitzero"`
}

// CUDNSpec contains the network configuration used by the simulator.
type CUDNSpec struct {
	NamespaceSelector *metav1.LabelSelector `json:"namespaceSelector,omitempty"`
	Network           CUDNNetworkSpec       `json:"network,omitzero"`
}

// CUDNNetworkSpec contains the EVPN transport and Layer2 address pools.
type CUDNNetworkSpec struct {
	Transport string          `json:"transport,omitempty"`
	Layer2    *CUDNLayer2Spec `json:"layer2,omitempty"`
}

// CUDNLayer2Spec contains network ranges used for VM address synthesis.
type CUDNLayer2Spec struct {
	Subnets               []string `json:"subnets,omitempty"`
	DefaultGatewayIPs     []string `json:"defaultGatewayIPs,omitempty"`
	InfrastructureSubnets []string `json:"infrastructureSubnets,omitempty"`
	ReservedSubnets       []string `json:"reservedSubnets,omitempty"`
}

// CUDNStatus contains conditions reported by OVN-Kubernetes.
type CUDNStatus struct {
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// DeepCopyObject returns a detached CUDN copy for Kubernetes clients.
func (object *CUDN) DeepCopyObject() runtime.Object {
	if object == nil {
		return nil
	}

	copy := *object
	object.DeepCopyInto(&copy.ObjectMeta)

	if object.Spec.NamespaceSelector != nil {
		copy.Spec.NamespaceSelector = object.Spec.NamespaceSelector.DeepCopy()
	}

	if object.Spec.Network.Layer2 != nil {
		layer2 := *object.Spec.Network.Layer2
		layer2.Subnets = append([]string(nil), object.Spec.Network.Layer2.Subnets...)
		layer2.DefaultGatewayIPs = append([]string(nil), object.Spec.Network.Layer2.DefaultGatewayIPs...)
		layer2.InfrastructureSubnets = append([]string(nil), object.Spec.Network.Layer2.InfrastructureSubnets...)
		layer2.ReservedSubnets = append([]string(nil), object.Spec.Network.Layer2.ReservedSubnets...)
		copy.Spec.Network.Layer2 = &layer2
	}

	copy.Status.Conditions = append([]metav1.Condition(nil), object.Status.Conditions...)

	return &copy
}

// CUDNList is the native ClusterUserDefinedNetwork list shape.
type CUDNList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []CUDN `json:"items"`
}

// DeepCopyObject returns a detached CUDN list for Kubernetes clients.
func (list *CUDNList) DeepCopyObject() runtime.Object {
	if list == nil {
		return nil
	}

	copy := *list

	copy.ListMeta = *list.DeepCopy()
	copy.Items = make([]CUDN, len(list.Items))
	for index := range list.Items {
		copy.Items[index] = *list.Items[index].DeepCopyObject().(*CUDN)
	}

	return &copy
}
