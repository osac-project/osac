// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package virt

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kubevirtv1 "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/kube"
)

var _ = Describe("hostAddress", func() {
	It("picks a stable host offset inside an IPv4 CIDR", func() {
		address, err := hostAddress("10.9.0.0/25", 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(address).To(Equal("10.9.0.10"))
	})

	It("rejects offsets outside the CIDR", func() {
		_, err := hostAddress("10.9.0.0/30", 10)
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("VirtualMachineReconciler overlay network", func() {
	It("selects the CUDN by namespace labels and preserves the declared VM network", func() {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())

		cudnGV := schema.GroupVersion{Group: "k8s.ovn.org", Version: "v1"}
		scheme.AddKnownTypeWithName(cudnGV.WithKind("ClusterUserDefinedNetwork"), &kube.CUDN{})
		scheme.AddKnownTypeWithName(cudnGV.WithKind("ClusterUserDefinedNetworkList"), &kube.CUDNList{})
		metav1.AddToGroupVersion(scheme, cudnGV)

		store := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&corev1.Namespace{
				Name: "tenant-a", Labels: map[string]string{"osac.openshift.io/tenant": "tenant-a"},
			},
			&kube.CUDN{
				Name: "tenant-a",
				Spec: kube.CUDNSpec{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"osac.openshift.io/tenant": "tenant-b"}},
				},
			},
			&kube.CUDN{
				Name: "private-overlay",
				Spec: kube.CUDNSpec{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"osac.openshift.io/tenant": "tenant-a"}},
					Network: kube.CUDNNetworkSpec{
						Transport: "EVPN",
						Layer2:    &kube.CUDNLayer2Spec{Subnets: []string{"10.20.0.0/24"}},
					},
				},
			},
		).
			Build()
		vm := &kubevirtv1.VirtualMachine{Namespace: "tenant-a", Name: "vm-a"}
		vm.Spec.Template = &kubevirtv1.VirtualMachineInstanceTemplateSpec{Spec: kubevirtv1.VirtualMachineInstanceSpec{
			Domain: kubevirtv1.DomainSpec{Devices: kubevirtv1.Devices{Interfaces: []kubevirtv1.Interface{{
				Name: "private", Bridge: &kubevirtv1.InterfaceBridge{},
			}}}},
			Networks: []kubevirtv1.Network{
				{Name: "private", Pod: &kubevirtv1.PodNetwork{}},
			},
		}}

		network, address, err := (&VirtualMachineReconciler{APIReader: store}).overlayNetwork(context.Background(), vm)
		Expect(err).NotTo(HaveOccurred())
		Expect(network).To(Equal("private"))
		Expect(address).NotTo(BeEmpty())
	})
})
