// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package virt

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	osacGroup   = "osac.openshift.io"
	osacVersion = "v1alpha1"
)

var (
	computeInstanceGVK = schema.GroupVersionKind{
		Group:   osacGroup,
		Version: osacVersion,
		Kind:    "ComputeInstance",
	}
	subnetGVK = schema.GroupVersionKind{
		Group:   osacGroup,
		Version: osacVersion,
		Kind:    "Subnet",
	}
)

// ComputeInstance is the minimal typed shape needed to read overlay attachments.
type ComputeInstance struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              ComputeInstanceSpec `json:"spec"`
}

// ComputeInstanceSpec carries only the attachment references used for address discovery.
type ComputeInstanceSpec struct {
	NetworkAttachments []ComputeNetworkAttachment `json:"networkAttachments,omitempty"`
}

// ComputeNetworkAttachment names the Subnet used for the tenant interface.
type ComputeNetworkAttachment struct {
	SubnetRef string `json:"subnetRef"`
}

// ComputeInstanceList is a typed list of ComputeInstance objects.
type ComputeInstanceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []ComputeInstance `json:"items"`
}

// Subnet is the minimal typed shape needed to read overlay CIDRs.
type Subnet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              SubnetSpec   `json:"spec"`
	Status            SubnetStatus `json:"status,omitzero"`
}

// SubnetSpec carries the canonical IPv4 CIDR.
type SubnetSpec struct {
	IPv4CIDR string `json:"ipv4Cidr,omitempty"`
}

// SubnetStatus carries the computed IPAM layout.
type SubnetStatus struct {
	IPAM *SubnetIPAM `json:"ipam,omitempty"`
}

// SubnetIPAM carries overlay ranges written by the networking managers.
type SubnetIPAM struct {
	OverlayIPv4CIDRs []string `json:"overlayIpv4Cidrs,omitempty"`
}

// SubnetList is a typed list of Subnet objects.
type SubnetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Subnet `json:"items"`
}

// DeepCopyObject returns a detached ComputeInstance for Kubernetes clients.
func (object *ComputeInstance) DeepCopyObject() runtime.Object {
	if object == nil {
		return nil
	}

	copy := *object
	object.DeepCopyInto(&copy.ObjectMeta)
	copy.Spec.NetworkAttachments = append([]ComputeNetworkAttachment(nil), object.Spec.NetworkAttachments...)

	return &copy
}

// DeepCopyObject returns a detached ComputeInstanceList for Kubernetes clients.
func (list *ComputeInstanceList) DeepCopyObject() runtime.Object {
	if list == nil {
		return nil
	}

	copy := *list
	copy.ListMeta = *list.DeepCopy()
	copy.Items = make([]ComputeInstance, len(list.Items))

	for index := range list.Items {
		copy.Items[index] = *list.Items[index].DeepCopyObject().(*ComputeInstance)
	}

	return &copy
}

// DeepCopyObject returns a detached Subnet for Kubernetes clients.
func (object *Subnet) DeepCopyObject() runtime.Object {
	if object == nil {
		return nil
	}

	copy := *object
	object.DeepCopyInto(&copy.ObjectMeta)
	copy.Spec = object.Spec

	if object.Status.IPAM != nil {
		ipam := *object.Status.IPAM
		ipam.OverlayIPv4CIDRs = append([]string(nil), object.Status.IPAM.OverlayIPv4CIDRs...)
		copy.Status.IPAM = &ipam
	}

	return &copy
}

// DeepCopyObject returns a detached SubnetList for Kubernetes clients.
func (list *SubnetList) DeepCopyObject() runtime.Object {
	if list == nil {
		return nil
	}

	copy := *list
	copy.ListMeta = *list.DeepCopy()
	copy.Items = make([]Subnet, len(list.Items))

	for index := range list.Items {
		copy.Items[index] = *list.Items[index].DeepCopyObject().(*Subnet)
	}

	return &copy
}

// AddToScheme registers the minimal OSAC API shapes used by the virt stub.
func AddToScheme(scheme *runtime.Scheme) error {
	scheme.AddKnownTypeWithName(computeInstanceGVK, &ComputeInstance{})
	scheme.AddKnownTypeWithName(
		computeInstanceGVK.GroupVersion().WithKind(computeInstanceGVK.Kind+"List"),
		&ComputeInstanceList{},
	)
	scheme.AddKnownTypeWithName(subnetGVK, &Subnet{})
	scheme.AddKnownTypeWithName(subnetGVK.GroupVersion().WithKind(subnetGVK.Kind+"List"), &SubnetList{})
	metav1.AddToGroupVersion(scheme, schema.GroupVersion{Group: osacGroup, Version: osacVersion})

	return nil
}
