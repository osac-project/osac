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

package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	"github.com/osac-project/osac/osac-operator/pkg/networkmanager"
)

// A standalone NetworkClass selects only a Kubernetes Manager (OSAC-7848). No
// Fabric Manager is recorded, so only the Kubernetes tasks of its resources
// run and no Fabric result (segment, l3_vni, VM address) is ever recorded.

const standaloneHub = "hub-a"

func standaloneManagers() *v1alpha1.NetworkManagers {
	return &v1alpha1.NetworkManagers{Kubernetes: &v1alpha1.NetworkManagerRef{
		Name: "k8s_only", AnsibleRole: "osac.templates.k8s_only", Cluster: standaloneHub}}
}

// standaloneNetworkClass resolves the NetworkClass of a standalone deployment
// with the real resolver, so the dispatch specs below consume the status the
// resolver produces rather than a hand-written one.
func (h *netHarness) standaloneNetworkClass() {
	Expect(k8sClient.Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "k8s-only", Namespace: h.ns,
			Labels: map[string]string{networkmanager.LabelK8sManager: "true"}},
		Immutable: ptr.To(true),
		Data: map[string]string{
			"name": "k8s_only", "ansible_role": "osac.templates.k8s_only",
			"fabric_manager_required": "false", "egress_guard_required": "true",
		},
	})).To(Succeed())
	nc := &v1alpha1.NetworkClass{
		ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: h.ns,
			Labels:      map[string]string{osacNetworkClassIDLabel: "nc-1"},
			Annotations: map[string]string{vmClusterAnnotation: standaloneHub}},
		Spec: v1alpha1.NetworkClassSpec{
			K8sManager:  "k8s_only",
			Defaults:    v1alpha1.NetworkClassDefaults{VirtualNetworkIPv4CIDR: "10.0.0.0/16", SubnetIPv4CIDR: "10.0.1.0/24"},
			AddressPlan: v1alpha1.SubnetAddressPlan{Overlay: 16},
			ExternalIPProtocolPorts: []v1alpha1.NetworkClassExternalIPProtocolPort{
				{Protocol: "TCP", Port: 22},
			},
		},
	}
	Expect(k8sClient.Create(ctx, nc)).To(Succeed())
	r := &NetworkClassReconciler{Client: k8sClient, APIReader: k8sClient,
		NetworkingNamespace: h.ns, RegistrationNamespace: h.ns, ProvisioningEnabled: true}
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(nc)})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(nc), nc)).To(Succeed())
	Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue(),
		"the standalone registration must resolve: %v", nc.Status.Conditions)
	Expect(nc.Status.NetworkManagers).To(Equal(standaloneManagers()))
	Expect(nc.Status.NetworkType).To(BeEmpty())
	Expect(nc.Status.SecurityGroupICMP).To(Equal(ptr.To(false)),
		"the standalone registration declares no security_group_icmp capability")
}

// standaloneVirtualNetwork is a Ready VirtualNetwork with the Kubernetes
// Manager of a standalone NetworkClass and no Fabric Manager.
func (h *netHarness) standaloneVirtualNetwork(id string) *v1alpha1.VirtualNetwork {
	vn := h.virtualNetwork(id)
	return markReady(vn, false, func(v *v1alpha1.VirtualNetwork) {
		v.SetNetworkManagers(standaloneManagers())
	})
}

// standaloneSubnet is a Ready Subnet of a standalone VirtualNetwork: no
// Fabric segment is recorded.
func (h *netHarness) standaloneSubnet(id, vnID string) *v1alpha1.Subnet {
	plan := v1alpha1.SubnetAddressPlan{Overlay: 16}
	subnet := h.subnet(id, vnID, "10.0.1.0/24", plan)
	return markReady(subnet, false, func(s *v1alpha1.Subnet) {
		s.SetNetworkManagers(standaloneManagers())
		ipam, err := networktask.Layout(s.Spec.IPv4CIDR, plan)
		Expect(err).NotTo(HaveOccurred())
		s.Status.IPAM = ipam
	})
}

// tenantNamespace creates the namespace of an accepted vm_attachment.
func (h *netHarness) tenantNamespace() string {
	name := crdTestName("osac-subnet")
	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name,
		Labels: map[string]string{networktask.TenantAnnotation: "tenant-a"}}})).To(Succeed())
	return name
}

var _ = Describe("Standalone Kubernetes Manager dispatch (OSAC-7848)", func() {
	var h *netHarness
	BeforeEach(func() {
		h = newNetHarness(true)
		h.standaloneNetworkClass()
	})

	It("creates the VirtualNetwork on Kubernetes only, with its hub and without network_type", func() {
		r := &VirtualNetworkReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		vn := h.virtualNetwork("vn-1")
		reconcileNet(r, vn)
		Expect(vn.Status.NetworkManagers).To(Equal(standaloneManagers()))
		Expect(vn.Status.NetworkType).To(BeEmpty(), "a standalone class publishes no network type")
		Expect(h.aap.tasks("vn-1")).To(Equal([]string{"create_virtual_network/kubernetes"}))
		launch := h.aap.latest(networktask.CreateVirtualNetwork, netK8s)
		Expect(launch.template).To(Equal("osac-create-virtual-network"))
		Expect(path(launch.vars, "manager", "ansible_role")).To(Equal("osac.templates.k8s_only"))
		Expect(path(launch.vars, "cluster", "id")).To(Equal(standaloneHub))
		Expect(launch.vars).NotTo(HaveKey("network_type"))
		Expect(vn.Status.TaskInput).NotTo(BeNil(), "the Kubernetes create stores the task input")

		h.aap.succeed(networktask.CreateVirtualNetwork, netK8s)
		reconcileNet(r, vn)
		expectReady(vn, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		Expect(vn.Status.L3VNI).To(BeZero())
	})

	It("creates the Subnet on Kubernetes only, without an l3_vni or segment wait", func() {
		r := &SubnetReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		h.standaloneVirtualNetwork("vn-1")
		subnet := h.subnet("sn-1", "vn-1", "10.0.1.0/24", v1alpha1.SubnetAddressPlan{Overlay: 16})
		reconcileNet(r, subnet)
		Expect(subnet.Status.NetworkManagers).To(Equal(standaloneManagers()))
		Expect(h.aap.tasks("sn-1")).To(Equal([]string{"create_subnet/kubernetes"}))
		launch := h.aap.latest(networktask.CreateSubnet, netK8s)
		Expect(path(launch.vars, "cluster", "id")).To(Equal(standaloneHub))
		Expect(launch.vars).NotTo(HaveKey("network_segment"))
		Expect(subnet.Status.TaskInput).NotTo(BeNil(), "the Kubernetes create stores the task input")
		Expect(subnet.Status.IPAM).NotTo(BeNil(), "the Kubernetes create records the IPAM layout")

		h.aap.succeed(networktask.CreateSubnet, netK8s)
		reconcileNet(r, subnet)
		expectReady(subnet, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
	})

	It("records the owner and sibling VM eligibility of the Kubernetes create", func() {
		r := &SubnetReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		h.standaloneVirtualNetwork("vn-1")
		owner := h.subnet("sn-owner", "vn-1", "10.0.1.0/24", v1alpha1.SubnetAddressPlan{Overlay: 16})
		reconcileNet(r, owner)
		Expect(h.aap.tasks("sn-owner")).To(Equal([]string{"create_subnet/kubernetes"}))
		h.aap.finish(networktask.CreateSubnet, netK8s, "successful",
			`{"osac_result":{"compute_instance_supported":true,"compute_instance_unsupported_reason":""}}`)
		reconcileNet(r, owner)
		expectReady(owner, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		Expect(owner.Status.ComputeInstanceSupported).To(Equal(ptr.To(true)))
		Expect(owner.Status.ComputeInstanceUnsupportedReason).To(BeEmpty())

		sibling := h.subnet("sn-sibling", "vn-1", "10.0.2.0/24", v1alpha1.SubnetAddressPlan{Overlay: 16})
		reconcileNet(r, sibling)
		Expect(h.aap.tasks("sn-sibling")).To(Equal([]string{"create_subnet/kubernetes"}))
		h.aap.finish(networktask.CreateSubnet, netK8s, "successful",
			`{"osac_result":{"compute_instance_supported":false,"compute_instance_unsupported_reason":"k8s_only supports VMs only on its VirtualNetwork owner Subnet"}}`)
		reconcileNet(r, sibling)
		expectReady(sibling, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		Expect(sibling.Status.ComputeInstanceSupported).To(Equal(ptr.To(false)))
		Expect(sibling.Status.ComputeInstanceUnsupportedReason).To(Equal(
			"k8s_only supports VMs only on its VirtualNetwork owner Subnet"))
	})

	It("creates the SecurityGroup on Kubernetes only", func() {
		r := &SecurityGroupReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		h.standaloneVirtualNetwork("vn-1")
		sg := &v1alpha1.SecurityGroup{ObjectMeta: h.meta(kindSecurityGroup, "sg-1"),
			Spec: v1alpha1.SecurityGroupSpec{VirtualNetwork: "vn-1", IngressRules: []v1alpha1.SecurityRule{{
				Protocol: v1alpha1.SecurityGroupProtocolTCP, PortFrom: ptr.To[int32](22), PortTo: ptr.To[int32](22),
				SourceCIDR: "0.0.0.0/0"}}}}
		Expect(k8sClient.Create(ctx, sg)).To(Succeed())
		reconcileNet(r, sg)
		Expect(h.aap.tasks("sg-1")).To(Equal([]string{"create_security_group/kubernetes"}))
		Expect(sg.Status.TaskInput).NotTo(BeNil(), "the Kubernetes create stores the task input")
		h.aap.succeed(networktask.CreateSecurityGroup, netK8s)
		reconcileNet(r, sg)
		expectReady(sg, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)

		// The stored rules let a later edit reach the Kubernetes create again.
		sg.Spec.IngressRules = []v1alpha1.SecurityRule{{
			Protocol: v1alpha1.SecurityGroupProtocolTCP, PortFrom: ptr.To[int32](443), PortTo: ptr.To[int32](443),
			SourceCIDR: "10.0.0.0/8"}}
		Expect(k8sClient.Update(ctx, sg)).To(Succeed())
		reconcileNet(r, sg)
		Expect(h.aap.latest(networktask.CreateSecurityGroup, netK8s).label).To(HaveSuffix("-2"))
		h.aap.succeed(networktask.CreateSecurityGroup, netK8s)
		reconcileNet(r, sg)
		expectReady(sg, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
	})

	It("applies and deletes a VM attachment on Kubernetes only", func() {
		r := &NetworkAttachmentReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		h.standaloneVirtualNetwork("vn-1")
		h.standaloneSubnet("sn-1", "vn-1")
		ciID := h.ns + "-ci"
		h.computeInstance(ciID, "sn-1", "")
		na := &v1alpha1.NetworkAttachment{
			ObjectMeta: metav1.ObjectMeta{Name: "computeinstance-" + ciID, Namespace: h.ns,
				Annotations: map[string]string{networktask.TenantAnnotation: "tenant-a"}},
			Spec: v1alpha1.NetworkAttachmentSpec{
				Target:         v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetComputeInstance, ID: ciID},
				Subnet:         "sn-1",
				SecurityGroups: []string{"sg-1"},
				Interface:      v1alpha1.NetworkAttachmentInterface{Type: v1alpha1.NetworkInterfaceOverlay},
			},
		}
		Expect(k8sClient.Create(ctx, na)).To(Succeed())
		reconcileNet(r, na)
		Expect(na.Status.NetworkManagers).To(Equal(standaloneManagers()))
		Expect(h.aap.tasks(ciID)).To(Equal([]string{"apply_network_attachment/kubernetes"}))
		Expect(h.aap.latest(networktask.ApplyNetworkAttachment, netK8s).vars).NotTo(HaveKey("network_segment"))

		namespace := h.tenantNamespace()
		h.aap.finish(networktask.ApplyNetworkAttachment, netK8s, "successful",
			`{"osac_result": {"vm_attachment": {"namespace": "`+namespace+`"}}}`)
		reconcileNet(r, na)
		Expect(na.Status.VMAttachment).To(Equal(&v1alpha1.NetworkAttachmentVMAttachment{Namespace: namespace}))
		expectReady(na, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)

		deleteNet(na)
		reconcileNet(r, na)
		h.aap.succeed(networktask.DeleteNetworkAttachment, netK8s)
		_, exists := reconcileNet(r, na)
		Expect(exists).To(BeFalse())
		Expect(h.aap.tasks(ciID)).To(Equal([]string{"apply_network_attachment/kubernetes",
			"delete_network_attachment/kubernetes"}))
	})

	It("fails a bare-metal attachment without a Fabric Manager, before any job", func() {
		r := &NetworkAttachmentReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		h.standaloneVirtualNetwork("vn-1")
		h.standaloneSubnet("sn-1", "vn-1")
		bmiID := h.ns + "-bmi"
		h.bareMetalInstance(bmiID, "rack1-node3")
		na := &v1alpha1.NetworkAttachment{
			ObjectMeta: metav1.ObjectMeta{Name: "baremetalinstance-" + bmiID, Namespace: h.ns,
				Annotations: map[string]string{networktask.TenantAnnotation: "tenant-a"}},
			Spec: v1alpha1.NetworkAttachmentSpec{
				Target:         v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetBareMetalInstance, ID: bmiID},
				Subnet:         "sn-1",
				SecurityGroups: []string{"sg-1"},
				Interface: v1alpha1.NetworkAttachmentInterface{Type: v1alpha1.NetworkInterfacePhysical,
					Name: "data-0", MACAddress: "aa:bb:cc:dd:ee:ff"},
			},
		}
		Expect(k8sClient.Create(ctx, na)).To(Succeed())
		reconcileNet(r, na)
		Expect(expectReady(na, metav1.ConditionFalse, v1alpha1.ReasonFailed).Message).
			To(Equal("Subnet sn-1 has no Fabric Manager for physical attachments"))
		Expect(h.aap.tasks("")).To(BeEmpty())
	})
})

var _ = Describe("Standalone ExternalIP manager selection", func() {
	var h *netHarness
	BeforeEach(func() {
		h = newNetHarness(true)
	})

	It("uses the Kubernetes Manager and its hub for a standalone NetworkClass", func() {
		pool := &v1alpha1.ExternalIPPool{ObjectMeta: h.meta(kindExternalIPPool, "pool-1")}
		copyExternalIPManagers(pool, standaloneManagers())
		Expect(pool.Status.NetworkManagers).To(Equal(standaloneManagers()))

		req := externalIPTaskRequest(pool, kindExternalIPPool, networktask.CreateExternalIPPool, nil)
		Expect(req.Manager).To(Equal(v1alpha1.NetworkJobManagerKubernetes))
		Expect(req.ManagerRef).To(Equal(standaloneManagers().Kubernetes))
		Expect(req.ManagerRef.Cluster).To(Equal(standaloneHub))
	})

	It("keeps ExternalIP tasks on Fabric when the NetworkClass has a Fabric Manager", func() {
		pool := &v1alpha1.ExternalIPPool{ObjectMeta: h.meta(kindExternalIPPool, "pool-1")}
		copyExternalIPManagers(pool, testManagers(true))
		Expect(pool.Status.NetworkManagers).To(Equal(&v1alpha1.NetworkManagers{Fabric: testFabricRef}))

		req := externalIPTaskRequest(pool, kindExternalIPPool, networktask.CreateExternalIPPool, nil)
		Expect(req.Manager).To(Equal(v1alpha1.NetworkJobManagerFabric))
		Expect(req.ManagerRef).To(Equal(testFabricRef))
	})
})
