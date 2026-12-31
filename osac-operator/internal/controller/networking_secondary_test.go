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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
)

// testSecondaryRef records a cluster, as the NetworkClass controller does for a secondary manager.
var testSecondaryRef = &v1alpha1.NetworkManagerRef{
	Name: "openperouter_evpn", AnsibleRole: "osac.templates.openperouter_evpn", Cluster: "hub-a"}

// secondaryManagers are the managers a secondary-role VirtualNetwork records.
func secondaryManagers() *v1alpha1.NetworkManagers {
	return &v1alpha1.NetworkManagers{Fabric: testFabricRef.DeepCopy(), Kubernetes: testSecondaryRef.DeepCopy()}
}

// secondaryNetworkClass creates a Ready NetworkClass with a Kubernetes Manager for each interface role.
func (h *netHarness) secondaryNetworkClass() {
	h.networkClass(true, false)
	nc := &v1alpha1.NetworkClass{}
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "default"}, nc)).To(Succeed())
	nc.Status.NetworkManagers.SecondaryKubernetes = testSecondaryRef.DeepCopy()
	Expect(k8sClient.Status().Update(ctx, nc)).To(Succeed())
}

func (h *netHarness) roleVirtualNetwork(id string, role v1alpha1.InterfaceRole, cidr string) *v1alpha1.VirtualNetwork {
	vn := &v1alpha1.VirtualNetwork{ObjectMeta: h.meta(kindVirtualNetwork, id),
		Spec: v1alpha1.VirtualNetworkSpec{IPv4CIDR: cidr, InterfaceRole: role}}
	Expect(k8sClient.Create(ctx, vn)).To(Succeed())
	return vn
}

func (h *netHarness) staticSubnet(id, vnID, cidr string, plan v1alpha1.SubnetAddressPlan) *v1alpha1.Subnet {
	s := &v1alpha1.Subnet{ObjectMeta: h.meta(kindSubnet, id), Spec: v1alpha1.SubnetSpec{
		VirtualNetwork: vnID, IPv4CIDR: cidr, AddressPlan: plan, IPv4AddressAssignment: v1alpha1.IPv4AddressAssignmentStatic}}
	s.Labels[networktask.VirtualNetworkIDLabel] = vnID
	Expect(k8sClient.Create(ctx, s)).To(Succeed())
	return s
}

func vmServicesKey(dhcp string, defaultRoute bool) map[string]any {
	return map[string]any{"dhcp": dhcp, "default_route": defaultRoute}
}

var _ = Describe("Interface roles and VM services (OSAC-8999)", func() {
	var (
		h       *netHarness
		vns     *VirtualNetworkReconciler
		subnets *SubnetReconciler
		groups  *SecurityGroupReconciler
	)
	BeforeEach(func() {
		h = newNetHarness(true)
		vns = &VirtualNetworkReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		subnets = &SubnetReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		groups = &SecurityGroupReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
	})

	// expectLaunch checks the manager role and vm_services of the latest launch, and that vm_services is not stored.
	expectLaunch := func(obj networkResource, task, manager string, ref *v1alpha1.NetworkManagerRef, services map[string]any) map[string]any {
		GinkgoHelper()
		vars := h.aap.latest(task, manager).vars
		Expect(path(vars, "manager", "ansible_role")).To(Equal(ref.AnsibleRole))
		Expect(vars["vm_services"]).To(Equal(services))
		if ref.Cluster != "" {
			Expect(vars["cluster"]).To(Equal(map[string]any{"id": ref.Cluster}))
		} else {
			Expect(vars).NotTo(HaveKey("cluster"))
		}
		Expect(taskInput(obj)).NotTo(HaveKey("vm_services"))
		return vars
	}
	readyNetwork := func(role v1alpha1.InterfaceRole) *v1alpha1.VirtualNetwork {
		vn := h.roleVirtualNetwork("vn-1", role, "10.0.0.0/16")
		reconcileNet(vns, vn)
		h.aap.finish(networktask.CreateVirtualNetwork, netFabric, "successful", `{"osac_result": {"l3_vni": 20001}}`)
		reconcileNet(vns, vn)
		h.aap.succeed(networktask.CreateVirtualNetwork, netK8s)
		reconcileNet(vns, vn)
		expectReady(vn, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		return vn
	}

	DescribeTable("runs every VirtualNetwork, Subnet and SecurityGroup task on the manager of the interface role",
		func(role v1alpha1.InterfaceRole, managers *v1alpha1.NetworkManagers, defaultRoute bool) {
			h.secondaryNetworkClass()
			services := vmServicesKey("kubernetes", defaultRoute)
			l3 := map[string]any{"l3Vni": float64(20001)}

			vn := readyNetwork(role)
			Expect(vn.Status.NetworkManagers).To(Equal(managers))
			Expect(vn.Status.NetworkType).To(Equal(v1alpha1.NetworkTypeEVPN))
			Expect(h.aap.tasks("vn-1")).To(Equal([]string{"create_virtual_network/fabric", "create_virtual_network/kubernetes"}))
			fabric := expectLaunch(vn, networktask.CreateVirtualNetwork, netFabric, managers.Fabric, services)
			Expect(fabric["resource"]).NotTo(HaveKey("status"))
			k8s := expectLaunch(vn, networktask.CreateVirtualNetwork, netK8s, managers.Kubernetes, services)
			Expect(path(k8s, "resource", "status")).To(Equal(l3))
			Expect(taskInput(vn)["resource"]).NotTo(HaveKey("status"))

			// A DHCP Subnet of either role uses the address plan's layout.
			sn := h.subnet("sn-1", "vn-1", "10.0.1.0/24", v1alpha1.SubnetAddressPlan{Overlay: 12, Fabric: 4})
			reconcileNet(subnets, sn)
			Expect(sn.Status.NetworkManagers).To(Equal(managers))
			Expect(sn.Status.VMServices).To(Equal(&v1alpha1.VMServices{DHCP: v1alpha1.VMDHCPKubernetes, DefaultRoute: defaultRoute}))
			fabric = expectLaunch(sn, networktask.CreateSubnet, netFabric, managers.Fabric, services)
			Expect(path(fabric, "ipam", "overlay_ipv4_cidrs")).To(Equal([]any{"10.0.1.0/25", "10.0.1.128/26"}))
			Expect(path(fabric, "ipam", "physical_ipv4_cidrs")).To(Equal([]any{"10.0.1.192/26"}))
			Expect(h.aap.tasks("sn-1")).To(Equal([]string{"create_subnet/fabric"}))
			h.aap.finish(networktask.CreateSubnet, netFabric, "successful",
				`{"osac_result": {"network_segment": {"type": "evpn", "l2_vni": 10100}}}`)
			reconcileNet(subnets, sn)
			k8s = expectLaunch(sn, networktask.CreateSubnet, netK8s, managers.Kubernetes, services)
			Expect(k8s["ipam"]).To(Equal(fabric["ipam"]))
			Expect(path(k8s, "virtual_network", "status")).To(Equal(l3))
			Expect(k8s["network_segment"]).To(Equal(map[string]any{"type": "evpn", "l2_vni": float64(10100)}))
			h.aap.finish(networktask.CreateSubnet, netK8s, "successful", `{"osac_result": {"compute_instance_supported": true}}`)
			reconcileNet(subnets, sn)
			expectReady(sn, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
			Expect(sn.Status.ComputeInstanceSupported).To(HaveValue(BeTrue()))

			sg := &v1alpha1.SecurityGroup{ObjectMeta: h.meta(kindSecurityGroup, "sg-1"), Spec: v1alpha1.SecurityGroupSpec{
				VirtualNetwork: "vn-1", IngressRules: []v1alpha1.SecurityRule{{Protocol: v1alpha1.SecurityGroupProtocolAll, SourceCIDR: "10.0.0.0/8"}}}}
			Expect(k8sClient.Create(ctx, sg)).To(Succeed())
			runGroup := func() {
				GinkgoHelper()
				reconcileNet(groups, sg)
				expectLaunch(sg, networktask.CreateSecurityGroup, netFabric, managers.Fabric, services)
				h.aap.succeed(networktask.CreateSecurityGroup, netFabric)
				reconcileNet(groups, sg)
				expectLaunch(sg, networktask.CreateSecurityGroup, netK8s, managers.Kubernetes, services)
				h.aap.succeed(networktask.CreateSecurityGroup, netK8s)
				reconcileNet(groups, sg)
				expectReady(sg, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
			}
			runGroup()
			Expect(sg.Status.NetworkManagers).To(Equal(managers))
			sg.Spec.IngressRules[0].SourceCIDR = "10.1.0.0/16"
			Expect(k8sClient.Update(ctx, sg)).To(Succeed())
			runGroup()
			Expect(h.aap.tasks("sg-1")).To(HaveLen(4), "the rule update ran again on both managers")

			// The deletes stay on the recorded managers after the NetworkClass is gone.
			nc := &v1alpha1.NetworkClass{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: h.ns}}
			Expect(k8sClient.Delete(ctx, nc)).To(Succeed())

			deleteNet(sg)
			reconcileNet(groups, sg)
			expectLaunch(sg, networktask.DeleteSecurityGroup, netK8s, managers.Kubernetes, services)
			h.aap.succeed(networktask.DeleteSecurityGroup, netK8s)
			reconcileNet(groups, sg)
			expectLaunch(sg, networktask.DeleteSecurityGroup, netFabric, managers.Fabric, services)
			h.aap.succeed(networktask.DeleteSecurityGroup, netFabric)
			_, exists := reconcileNet(groups, sg)
			Expect(exists).To(BeFalse())

			deleteNet(sn)
			reconcileNet(subnets, sn)
			expectLaunch(sn, networktask.DeleteSubnet, netK8s, managers.Kubernetes, services)
			h.aap.succeed(networktask.DeleteSubnet, netK8s)
			reconcileNet(subnets, sn)
			expectLaunch(sn, networktask.DeleteSubnet, netFabric, managers.Fabric, services)
			h.aap.succeed(networktask.DeleteSubnet, netFabric)
			_, exists = reconcileNet(subnets, sn)
			Expect(exists).To(BeFalse())

			deleteNet(vn)
			reconcileNet(vns, vn)
			k8s = expectLaunch(vn, networktask.DeleteVirtualNetwork, netK8s, managers.Kubernetes, services)
			Expect(path(k8s, "resource", "status")).To(Equal(l3))
			h.aap.succeed(networktask.DeleteVirtualNetwork, netK8s)
			reconcileNet(vns, vn)
			fabric = expectLaunch(vn, networktask.DeleteVirtualNetwork, netFabric, managers.Fabric, services)
			Expect(fabric["resource"]).NotTo(HaveKey("status"))
			h.aap.succeed(networktask.DeleteVirtualNetwork, netFabric)
			_, exists = reconcileNet(vns, vn)
			Expect(exists).To(BeFalse())
		},
		Entry("primary", v1alpha1.InterfaceRolePrimary, testManagers(true), true),
		Entry("secondary", v1alpha1.InterfaceRoleSecondary, secondaryManagers(), false),
	)

	It("lays a static Subnet out as one overlay range, whatever the plan, and sends dhcp none", func() {
		h.secondaryNetworkClass()
		readyNetwork(v1alpha1.InterfaceRoleSecondary)
		services := vmServicesKey("none", false)
		sn := h.staticSubnet("sn-1", "vn-1", "10.0.5.0/24", testPlan)
		reconcileNet(subnets, sn)
		Expect(sn.Status.VMServices).To(Equal(&v1alpha1.VMServices{DHCP: v1alpha1.VMDHCPNone}))
		Expect(sn.Status.IPAM).To(Equal(&v1alpha1.SubnetIPAM{GatewayIPv4: "10.0.5.1", OverlayIPv4CIDRs: []string{"10.0.5.0/24"}}))
		ipam := map[string]any{"gateway_ipv4": "10.0.5.1", "overlay_ipv4_cidrs": []any{"10.0.5.0/24"},
			"physical_ipv4_cidrs": []any{}, "lb_vip_ipv4_cidrs": []any{}}
		Expect(expectLaunch(sn, networktask.CreateSubnet, netFabric, testFabricRef, services)["ipam"]).To(Equal(ipam))
		h.aap.finish(networktask.CreateSubnet, netFabric, "successful",
			`{"osac_result": {"network_segment": {"type": "evpn", "l2_vni": 10100}}}`)
		reconcileNet(subnets, sn)
		Expect(expectLaunch(sn, networktask.CreateSubnet, netK8s, testSecondaryRef, services)["ipam"]).To(Equal(ipam))
		h.aap.succeed(networktask.CreateSubnet, netK8s)
		reconcileNet(subnets, sn)
		expectReady(sn, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		deleteNet(sn)
		reconcileNet(subnets, sn)
		expectLaunch(sn, networktask.DeleteSubnet, netK8s, testSecondaryRef, services)
	})

	It("retries on the recorded cluster after the NetworkClass is gone", func() {
		clock := clocktesting.NewFakeClock(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
		h.engine.WithClock(clock)
		h.secondaryNetworkClass()
		vn := h.roleVirtualNetwork("vn-1", v1alpha1.InterfaceRoleSecondary, "10.0.0.0/16")
		reconcileNet(vns, vn)
		h.aap.finish(networktask.CreateVirtualNetwork, netFabric, "successful", `{"osac_result": {"l3_vni": 20001}}`)
		reconcileNet(vns, vn)
		h.aap.finish(networktask.CreateVirtualNetwork, netK8s, "failed",
			`{"osac_error": {"message": "No kubeconfig is available for cluster hub-a", "retryable": true}}`)
		result, _ := reconcileNet(vns, vn)
		Expect(k8sClient.Delete(ctx, &v1alpha1.NetworkClass{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: h.ns}})).To(Succeed())

		clock.Step(result.RequeueAfter)
		reconcileNet(vns, vn)
		Expect(h.aap.tasks("vn-1")).To(Equal([]string{
			"create_virtual_network/fabric", "create_virtual_network/kubernetes", "create_virtual_network/kubernetes"}))
		expectLaunch(vn, networktask.CreateVirtualNetwork, netK8s, testSecondaryRef, vmServicesKey("kubernetes", false))
	})

	It("fails a secondary-role VirtualNetwork without a job when the NetworkClass has no secondary Kubernetes Manager", func() {
		h.networkClass(true, false)
		vn := h.roleVirtualNetwork("vn-1", v1alpha1.InterfaceRoleSecondary, "10.0.0.0/16")
		reconcileNet(vns, vn)
		Expect(expectReady(vn, metav1.ConditionFalse, v1alpha1.ReasonFailed).Message).To(Equal(msgNoSecondaryManager))
		Expect(vn.Status.NetworkManagers).To(BeNil())
		Expect(h.aap.tasks("")).To(BeEmpty())
	})

	It("fails a secondary-role VirtualNetwork without a job while its Kubernetes Manager records no cluster", func() {
		h.secondaryNetworkClass()
		nc := &v1alpha1.NetworkClass{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "default"}, nc)).To(Succeed())
		nc.Status.NetworkManagers.SecondaryKubernetes.Cluster = ""
		Expect(k8sClient.Status().Update(ctx, nc)).To(Succeed())
		vn := h.roleVirtualNetwork("vn-1", v1alpha1.InterfaceRoleSecondary, "10.0.0.0/16")
		reconcileNet(vns, vn)
		Expect(expectReady(vn, metav1.ConditionFalse, v1alpha1.ReasonFailed).Message).To(Equal(msgNoSecondaryCluster))
		Expect(vn.Status.NetworkManagers).To(BeNil())
		Expect(h.aap.tasks("")).To(BeEmpty())
		primary := h.virtualNetwork("vn-2")
		reconcileNet(vns, primary)
		Expect(h.aap.tasks("vn-2")).To(Equal([]string{"create_virtual_network/fabric"}))
		deleteNet(vn)
		_, exists := reconcileNet(vns, vn)
		Expect(exists).To(BeFalse())
	})

	It("fails a static Subnet of a primary-role VirtualNetwork without a job", func() {
		h.readyVirtualNetwork("vn-1", true)
		sn := h.staticSubnet("sn-1", "vn-1", "10.0.5.0/24", testPlan)
		reconcileNet(subnets, sn)
		Expect(expectReady(sn, metav1.ConditionFalse, v1alpha1.ReasonFailed).Message).To(Equal(msgStaticNeedsSecondary))
		Expect(sn.Status.VMServices).To(BeNil())
		Expect(sn.Status.TaskInput).To(BeNil())
		Expect(h.aap.tasks("")).To(BeEmpty())
		deleteNet(sn)
		_, exists := reconcileNet(subnets, sn)
		Expect(exists).To(BeFalse())
	})

	It("sends no vm_services without a Kubernetes Manager", func() {
		h.readyVirtualNetwork("vn-1", false)
		sn := h.subnet("sn-1", "vn-1", "10.0.1.0/24", testPlan)
		reconcileNet(subnets, sn)
		Expect(h.aap.latest(networktask.CreateSubnet, netFabric).vars).NotTo(HaveKey("vm_services"))
	})

	It("treats a Subnet stored before status.vmServices existed as a primary-role DHCP Subnet", func() {
		h.readyVirtualNetwork("vn-1", true)
		sn := h.subnet("sn-1", "vn-1", "10.0.1.0/24", testPlan)
		reconcileNet(subnets, sn)
		sn.Status.VMServices = nil
		Expect(k8sClient.Status().Update(ctx, sn)).To(Succeed())
		h.aap.finish(networktask.CreateSubnet, netFabric, "successful",
			`{"osac_result": {"network_segment": {"type": "evpn", "l2_vni": 10100}}}`)
		reconcileNet(subnets, sn)
		expectLaunch(sn, networktask.CreateSubnet, netK8s, testK8sRef, vmServicesKey("kubernetes", true))
		Expect(sn.Status.VMServices).To(Equal(&v1alpha1.VMServices{DHCP: v1alpha1.VMDHCPKubernetes, DefaultRoute: true}))
	})
})
