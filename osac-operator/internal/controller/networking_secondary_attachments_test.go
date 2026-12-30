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
	"context"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
)

// networkDefinition creates a NetworkAttachmentDefinition, as OVN-Kubernetes does for an exposed Subnet.
func networkDefinition(namespace, name string) {
	nad := &unstructured.Unstructured{}
	nad.SetAPIVersion("k8s.cni.cncf.io/v1")
	nad.SetKind("NetworkAttachmentDefinition")
	nad.SetNamespace(namespace)
	nad.SetName(name)
	Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, nad))).To(Succeed())
}

// readySecondarySubnet is a Ready Subnet of its own Ready secondary-role VirtualNetwork.
func (h *netHarness) readySecondarySubnet(id, cidr string, l2VNI int32, static bool) *v1alpha1.Subnet {
	vnID := "vn-of-" + id
	markReady(h.roleVirtualNetwork(vnID, v1alpha1.InterfaceRoleSecondary, cidr), true, func(vn *v1alpha1.VirtualNetwork) {
		vn.Status.NetworkManagers = secondaryManagers()
		vn.Status.NetworkType = v1alpha1.NetworkTypeEVPN
		vn.Status.L3VNI = l2VNI + 1
	})
	var subnet *v1alpha1.Subnet
	services := &v1alpha1.VMServices{DHCP: v1alpha1.VMDHCPKubernetes}
	if static {
		subnet = h.staticSubnet(id, vnID, cidr, testPlan)
		services.DHCP = v1alpha1.VMDHCPNone
	} else {
		subnet = h.subnet(id, vnID, cidr, testPlan)
	}
	return markReady(subnet, true, func(s *v1alpha1.Subnet) {
		ipam, err := subnetLayout(s)
		Expect(err).NotTo(HaveOccurred())
		s.Status.IPAM = ipam
		s.Status.NetworkManagers = secondaryManagers()
		s.Status.NetworkType = v1alpha1.NetworkTypeEVPN
		s.Status.NetworkSegment = &v1alpha1.NetworkSegment{Type: v1alpha1.NetworkTypeEVPN, L2VNI: l2VNI}
		s.Status.VMServices = services
	})
}

// vmAttachment creates the NetworkAttachment of one VM interface; the primary one has no name.
func (h *netHarness) vmAttachment(vmID, iface, subnet, group string) *v1alpha1.NetworkAttachment {
	na := &v1alpha1.NetworkAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.NetworkAttachmentName(v1alpha1.NetworkAttachmentTargetComputeInstance, vmID, iface),
			Namespace: h.ns, Annotations: map[string]string{networktask.TenantAnnotation: h.tenant}},
		Spec: v1alpha1.NetworkAttachmentSpec{
			Target:         v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetComputeInstance, ID: vmID},
			Subnet:         subnet,
			Interface:      v1alpha1.NetworkAttachmentInterface{Type: v1alpha1.NetworkInterfaceOverlay, Name: iface},
			SecurityGroups: []string{group},
		},
	}
	Expect(k8sClient.Create(ctx, na)).To(Succeed())
	return na
}

var _ = Describe("NetworkAttachments of a VM's secondary interfaces (OSAC-9005)", func() {
	const (
		apply  = networktask.ApplyNetworkAttachment
		remove = networktask.DeleteNetworkAttachment
	)
	var (
		h                     *netHarness
		r                     *NetworkAttachmentReconciler
		vmID                  string
		namespace, other      string // of the tenant; the VM runs in namespace
		vm                    *v1alpha1.ComputeInstance
		primary, dhcp, static *v1alpha1.NetworkAttachment
	)
	reconcileAll := func() {
		GinkgoHelper()
		for _, na := range []*v1alpha1.NetworkAttachment{dhcp, static, primary} {
			reconcileNet(r, na)
		}
	}
	// launchOf is the launch of the job that na tracks: the jobs of a VM's attachments run side by side.
	launchOf := func(na *v1alpha1.NetworkAttachment, task, manager string) netLaunch {
		GinkgoHelper()
		entry := networktask.FindJob(na.Status.Jobs, task, v1alpha1.NetworkJobManager(manager))
		Expect(entry).NotTo(BeNil(), "%s has no %s on %s", na.Name, task, manager)
		for _, launch := range h.aap.launches {
			if strconv.Itoa(launch.id) == entry.JobID {
				return launch
			}
		}
		Fail("no launch of job " + entry.JobID)
		return netLaunch{}
	}
	finish := func(na *v1alpha1.NetworkAttachment, task, manager, status, artifacts string) {
		GinkgoHelper()
		h.aap.finishJob(launchOf(na, task, manager).id, status, artifacts)
	}
	vmAttachmentResult := func(namespace, network string) string {
		if network == "" {
			return `{"osac_result": {"vm_attachment": {"namespace": "` + namespace + `"}}}`
		}
		return `{"osac_result": {"vm_attachment": {"namespace": "` + namespace + `", "network": "` + network + `"}}}`
	}
	// jobs are the "<task>/<manager>" entries of na, in the order they started.
	jobs := func(na *v1alpha1.NetworkAttachment) []string {
		out := make([]string, 0, len(na.Status.Jobs))
		for _, job := range na.Status.Jobs {
			out = append(out, job.Task+"/"+string(job.Manager))
		}
		return out
	}
	acceptPrimary := func() {
		GinkgoHelper()
		reconcileNet(r, primary)
		finish(primary, apply, netK8s, "successful", vmAttachmentResult(namespace, ""))
		reconcileNet(r, primary)
	}
	acceptSecondary := func(na *v1alpha1.NetworkAttachment) {
		GinkgoHelper()
		network := "osac-sn-" + na.Spec.Subnet
		networkDefinition(namespace, network)
		reconcileNet(r, na)
		finish(na, apply, netK8s, "successful", vmAttachmentResult(namespace, network))
		reconcileNet(r, na)
		Expect(na.Status.VMAttachment).To(Equal(&v1alpha1.NetworkAttachmentVMAttachment{Namespace: namespace, Network: network}))
	}

	BeforeEach(func() {
		h = newNetHarness(true)
		r = &NetworkAttachmentReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns}
		vmID, namespace, other = h.ns+"-vm", h.tenantNamespace(), h.tenantNamespace()
		h.readyVirtualNetwork("vn-1", true)
		h.readySubnet("sn-1", "vn-1", true, testPlan)
		h.readySecondarySubnet("sn-dhcp", "10.200.1.0/24", 10200, false)
		h.readySecondarySubnet("sn-static", "10.201.5.0/24", 10300, true)
		vm = h.computeInstance(vmID, "sn-1", "")
		primary = h.vmAttachment(vmID, "", "sn-1", "sg-1")
		dhcp = h.vmAttachment(vmID, "net1", "sn-dhcp", "sg-2")
		static = h.vmAttachment(vmID, "net2", "sn-static", "sg-3")
	})

	It("prepares them side by side after the primary interface, binds only the DHCP one on the Fabric, and deletes each on its own", func() {
		By("starting no job of a secondary interface before the primary one has an accepted result")
		reconcileAll()
		reconcileAll()
		Expect(h.aap.tasks("")).To(Equal([]string{"apply_network_attachment/kubernetes"}))
		Expect(jobs(primary)).To(HaveLen(1))
		for _, na := range []*v1alpha1.NetworkAttachment{dhcp, static} {
			Expect(expectReady(na, metav1.ConditionFalse, v1alpha1.ReasonProgressing).Message).To(Equal(msgWaitingForVMNamespace))
			Expect(na.Status.TaskInput).To(BeNil(), "the stored input needs the VM's namespace")
		}

		By("starting both Kubernetes applies with that namespace")
		acceptPrimary()
		Expect(primary.Status.VMAttachment).To(Equal(&v1alpha1.NetworkAttachmentVMAttachment{Namespace: namespace}))
		reconcileAll()
		for _, tc := range []struct {
			na       *v1alpha1.NetworkAttachment
			dhcp     string
			segment  int
			services v1alpha1.VMServices
		}{
			{dhcp, "kubernetes", 10200, v1alpha1.VMServices{DHCP: v1alpha1.VMDHCPKubernetes}},
			{static, "none", 10300, v1alpha1.VMServices{DHCP: v1alpha1.VMDHCPNone}},
		} {
			name := tc.na.Spec.Interface.Name
			launch := launchOf(tc.na, apply, netK8s)
			Expect(jobState(tc.na, apply, v1alpha1.NetworkJobManagerKubernetes)).To(Equal(v1alpha1.NetworkJobStateRunning))
			Expect(launch.label).To(Equal("osac-apply_network_attachment-kubernetes-" + vmID + "-" + name + "-1"))
			Expect(path(launch.vars, "manager", "ansible_role")).To(Equal(testSecondaryRef.AnsibleRole))
			Expect(launch.vars["cluster"]).To(Equal(map[string]any{"id": testSecondaryRef.Cluster}))
			attachment := map[string]any{"subnet": tc.na.Spec.Subnet, "interface": map[string]any{"type": "overlay", "name": name},
				"security_group_ids": []any{tc.na.Spec.SecurityGroups[0]}, "vm_namespace": namespace}
			Expect(launch.vars["network_attachment"]).To(Equal(attachment))
			Expect(launch.vars["vm_services"]).To(Equal(vmServicesKey(tc.dhcp, false)))
			Expect(launch.vars["network_segment"]).To(Equal(map[string]any{"type": "evpn", "l2_vni": float64(tc.segment)}))
			Expect(path(launch.vars, "virtual_network", "status")).To(Equal(map[string]any{"l3Vni": float64(tc.segment + 1)}))
			Expect(tc.na.Status.VMServices).To(Equal(&tc.services))
			Expect(tc.na.Status.NetworkManagers).To(Equal(secondaryManagers()))
			Expect(taskInput(tc.na)["network_attachment"]).To(Equal(attachment))
			Expect(taskInput(tc.na)).NotTo(HaveKey("vm_services"))
		}

		By("making the static attachment Ready after its only task, before the VM exists")
		acceptSecondary(static)
		expectReady(static, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		acceptSecondary(dhcp)
		Expect(expectReady(dhcp, metav1.ConditionFalse, v1alpha1.ReasonProgressing).Message).To(Equal(msgWaitingForVMAddress))

		By("binding each address on the Fabric once it is in the ComputeInstance status")
		addresses := []v1alpha1.ComputeNetworkAttachmentStatus{
			{SubnetRef: "sn-1", IPAddress: "10.0.1.17"}, {SubnetRef: "sn-dhcp"}, {SubnetRef: "sn-static"}}
		vm.Status.ComputeNetworkAttachmentStatuses = addresses
		Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())
		reconcileAll()
		Expect(path(launchOf(primary, apply, netFabric).vars, "network_attachment", "interface")).To(Equal(
			map[string]any{"type": "overlay", "ipv4_address": "10.0.1.17"}))
		Expect(jobs(dhcp)).To(HaveLen(1), "the address of another interface does not count")
		addresses[1].IPAddress = "10.200.1.9"
		vm.Status.ComputeNetworkAttachmentStatuses = addresses
		Expect(k8sClient.Status().Update(ctx, vm)).To(Succeed())
		reconcileAll()
		fabric := launchOf(dhcp, apply, netFabric)
		Expect(fabric.label).To(Equal("osac-apply_network_attachment-fabric-" + vmID + "-net1-1"))
		bound := map[string]any{"type": "overlay", "name": "net1", "ipv4_address": "10.200.1.9"}
		Expect(path(fabric.vars, "network_attachment", "interface")).To(Equal(bound))
		Expect(fabric.vars["vm_services"]).To(Equal(vmServicesKey("kubernetes", false)))
		Expect(fabric.vars).NotTo(HaveKey("cluster"))
		Expect(path(taskInput(dhcp), "network_attachment", "interface")).To(Equal(bound))
		finish(primary, apply, netFabric, "successful", "")
		finish(dhcp, apply, netFabric, "successful", "")
		reconcileAll()
		expectReady(primary, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		expectReady(dhcp, metav1.ConditionTrue, v1alpha1.ReasonSucceeded)
		Expect(jobs(static)).To(Equal([]string{"apply_network_attachment/kubernetes"}))

		By("deleting the static attachment with its Kubernetes task only")
		deleteNet(static)
		reconcileNet(r, static)
		Expect(jobs(static)).To(Equal([]string{"apply_network_attachment/kubernetes", "delete_network_attachment/kubernetes"}))
		launch := launchOf(static, remove, netK8s)
		Expect(launch.vars["network_attachment"]).To(Equal(launchOf(static, apply, netK8s).vars["network_attachment"]))
		Expect(launch.vars["vm_services"]).To(Equal(vmServicesKey("none", false)))
		finish(static, remove, netK8s, "successful", "")
		_, exists := reconcileNet(r, static)
		Expect(exists).To(BeFalse())

		By("deleting the DHCP attachment on the Fabric, then on Kubernetes")
		deleteNet(dhcp)
		reconcileNet(r, dhcp)
		Expect(jobs(dhcp)[2:]).To(Equal([]string{"delete_network_attachment/fabric"}))
		Expect(launchOf(dhcp, remove, netFabric).vars["vm_services"]).To(Equal(vmServicesKey("kubernetes", false)))
		finish(dhcp, remove, netFabric, "successful", "")
		reconcileNet(r, dhcp)
		Expect(jobs(dhcp)[2:]).To(Equal([]string{"delete_network_attachment/fabric", "delete_network_attachment/kubernetes"}))
		launch = launchOf(dhcp, remove, netK8s)
		Expect(launch.vars["vm_services"]).To(Equal(vmServicesKey("kubernetes", false)))
		Expect(path(launch.vars, "network_attachment", "interface")).To(Equal(bound))
		Expect(path(launch.vars, "network_attachment", "vm_namespace")).To(Equal(namespace))
		finish(dhcp, remove, netK8s, "successful", "")
		_, exists = reconcileNet(r, dhcp)
		Expect(exists).To(BeFalse())
	})

	DescribeTable("rejects a Kubernetes result that would plug the VM in elsewhere",
		func(iface string, result func() string, reason func() string) {
			na := primary
			if iface != "" {
				acceptPrimary()
				na = dhcp
			}
			reconcileNet(r, na)
			finish(na, apply, netK8s, "successful", result())
			reconcileNet(r, na)
			Expect(expectReady(na, metav1.ConditionFalse, v1alpha1.ReasonFailed).Message).To(Equal(
				"OSAC rejected the apply_network_attachment result: " + reason()))
			Expect(na.Status.VMAttachment).To(BeNil())
			Expect(jobs(na)).To(HaveLen(1))
		},
		Entry("a secondary interface in another namespace of the tenant", "net1", func() string {
			networkDefinition(other, "osac-sn-dhcp")
			return vmAttachmentResult(other, "osac-sn-dhcp")
		}, func() string {
			return "vm_attachment.namespace " + other + " is not the namespace of the VM's primary interface"
		}),
		Entry("a secondary interface without a network", "net1", func() string { return vmAttachmentResult(namespace, "") },
			func() string { return "vm_attachment must have exactly the keys namespace, network" }),
		Entry("a network that does not exist", "net1", func() string { return vmAttachmentResult(namespace, "osac-sn-dhcp") },
			func() string { return "vm_attachment network osac-sn-dhcp does not exist in namespace " + namespace }),
		Entry("a network on the primary interface", "", func() string {
			networkDefinition(namespace, "osac-sn-1")
			return vmAttachmentResult(namespace, "osac-sn-1")
		}, func() string { return "vm_attachment must have exactly the keys namespace" }),
	)

	DescribeTable("refuses a Subnet of the other interface role before any job",
		func(attach func(id string) *v1alpha1.NetworkAttachment, message string) {
			na := attach(vmID + "-2")
			reconcileNet(r, na)
			Expect(expectReady(na, metav1.ConditionFalse, v1alpha1.ReasonFailed).Message).To(Equal(message))
			Expect(na.Status.Jobs).To(BeEmpty())
			Expect(na.Status.TaskInput).To(BeNil())
		},
		Entry("a VM's primary interface on a secondary network", func(id string) *v1alpha1.NetworkAttachment {
			h.computeInstance(id, "sn-dhcp", "")
			return h.vmAttachment(id, "", "sn-dhcp", "sg-2")
		}, "Subnet sn-dhcp serves only the secondary interfaces of VMs"),
		Entry("a VM's secondary interface on a primary network", func(id string) *v1alpha1.NetworkAttachment {
			h.computeInstance(id, "sn-1", "")
			return h.vmAttachment(id, "net1", "sn-1", "sg-1")
		}, "Subnet sn-1 does not serve secondary interfaces"),
		Entry("a bare-metal server on a secondary network", func(id string) *v1alpha1.NetworkAttachment {
			h.bareMetalInstance(id, "host-1")
			na := &v1alpha1.NetworkAttachment{
				ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.NetworkAttachmentName(v1alpha1.NetworkAttachmentTargetBareMetalInstance, id, "data-0"),
					Namespace: h.ns, Annotations: map[string]string{networktask.TenantAnnotation: h.tenant}},
				Spec: v1alpha1.NetworkAttachmentSpec{
					Target:         v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetBareMetalInstance, ID: id},
					Subnet:         "sn-dhcp",
					Interface:      v1alpha1.NetworkAttachmentInterface{Type: v1alpha1.NetworkInterfacePhysical, Name: "data-0", MACAddress: "aa:bb:cc:dd:ee:ff"},
					SecurityGroups: []string{"sg-2"},
				},
			}
			Expect(k8sClient.Create(ctx, na)).To(Succeed())
			return na
		}, "Subnet sn-dhcp serves only the secondary interfaces of VMs"),
	)

	It("starts no job for them after the primary interface failed, and deletes them without a task", func() {
		reconcileNet(r, primary)
		finish(primary, apply, netK8s, "failed", `{"osac_error": {"message": "no network", "retryable": false}}`)
		reconcileAll()
		reconcileAll()
		expectReady(primary, metav1.ConditionFalse, v1alpha1.ReasonFailed)
		for _, na := range []*v1alpha1.NetworkAttachment{dhcp, static} {
			Expect(na.Status.Jobs).To(BeEmpty())
			deleteNet(na)
			_, exists := reconcileNet(r, na)
			Expect(exists).To(BeFalse())
		}
		Expect(h.aap.tasks("")).To(HaveLen(1))
	})

	It("cancels only the running job of the attachment that is deleted", func() {
		acceptPrimary()
		reconcileAll()
		running := launchOf(dhcp, apply, netK8s).id
		deleteNet(dhcp)
		reconcileNet(r, dhcp)
		reconcileNet(r, dhcp)
		Expect(h.aap.cancelledJobs()).To(Equal([]int{running}))
		Expect(jobs(dhcp)).To(Equal([]string{"apply_network_attachment/kubernetes", "delete_network_attachment/kubernetes"}),
			"its Kubernetes apply started, so its delete runs there, and only there")
		reconcileNet(r, static)
		Expect(jobState(static, apply, v1alpha1.NetworkJobManagerKubernetes)).To(Equal(v1alpha1.NetworkJobStateRunning))
	})

	It("starts them on the watch event of the accepted primary result, before their next periodic check", func() {
		localManager, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:     k8sClient.Scheme(),
			Metrics:    metricsserver.Options{BindAddress: "0"},
			Cache:      cache.Options{DefaultNamespaces: map[string]cache.Config{h.ns: {}}},
			Controller: ctrlconfig.Controller{SkipNameValidation: ptr.To(true)},
		})
		Expect(err).NotTo(HaveOccurred())
		manager, err := mcmanager.WithMultiCluster(localManager, nil)
		Expect(err).NotTo(HaveOccurred())
		// The primary job is polled at once, so only the watch decides when the others start.
		r.Engine = networktask.New(k8sClient, k8sClient, h.aap, networktask.Config{TemplatePrefix: "osac", Organization: "osac",
			ProvisioningEnabled: true, PollInterval: 50 * time.Millisecond})
		Expect(r.SetupWithManager(manager)).To(Succeed())
		startCtx, stop := context.WithCancel(ctx)
		managerErr := make(chan error, 1)
		go func() { managerErr <- localManager.Start(startCtx) }()
		DeferCleanup(func() {
			stop()
			Eventually(managerErr, 10*time.Second).Should(Receive(Not(HaveOccurred())))
		})
		read := func(na *v1alpha1.NetworkAttachment) *v1alpha1.NetworkAttachment {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(na), na)).To(Succeed())
			return na
		}
		waiting := func(na *v1alpha1.NetworkAttachment) func() string {
			return func() string {
				if ready := readyOf(read(na)); ready != nil {
					return ready.Message
				}
				return ""
			}
		}
		Eventually(waiting(dhcp), 5*time.Second, 20*time.Millisecond).Should(Equal(msgWaitingForVMNamespace))
		Eventually(waiting(static), 5*time.Second, 20*time.Millisecond).Should(Equal(msgWaitingForVMNamespace))
		Eventually(func() []string { return h.aap.tasks("") }, 5*time.Second, 20*time.Millisecond).Should(HaveLen(1))
		h.aap.finish(apply, netK8s, "successful", vmAttachmentResult(namespace, ""))
		started := func() int { return len(read(dhcp).Status.Jobs) + len(read(static).Status.Jobs) }
		Eventually(started, networkingWaitInterval/2, 20*time.Millisecond).Should(Equal(2))
	})

	It("gives the tasks of a primary interface its Subnet's VM services", func() {
		reconcileNet(r, primary)
		services := &v1alpha1.VMServices{DHCP: v1alpha1.VMDHCPKubernetes, DefaultRoute: true}
		Expect(launchOf(primary, apply, netK8s).vars["vm_services"]).To(Equal(vmServicesKey("kubernetes", true)))
		Expect(primary.Status.VMServices).To(Equal(services))
		Expect(taskInput(primary)).NotTo(HaveKey("vm_services"))
	})
})
