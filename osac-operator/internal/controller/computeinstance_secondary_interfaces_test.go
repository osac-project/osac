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
	"fmt"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	kubevirtv1 "kubevirt.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
)

// multiNICVM is one ComputeInstance with several network attachments, driven by
// the ComputeInstance and NetworkAttachment controllers on one fake AAP.
type multiNICVM struct {
	h         *netHarness
	vms       *ComputeInstanceReconciler
	nas       *NetworkAttachmentReconciler
	recorder  *events.FakeRecorder
	key       client.ObjectKey
	id        string
	namespace string // where the VM runs
	subnets   []string
}

func newMultiNICVM(subnets ...string) *multiNICVM {
	GinkgoHelper()
	h := newNetHarness(true)
	createReadyTenant(ctx, h.ns, h.tenant)
	local := testMcManager.GetLocalManager()
	engine := networktask.New(local.GetClient(), local.GetAPIReader(), h.aap, networktask.Config{
		TemplatePrefix: "osac", Organization: "osac", ProvisioningEnabled: true,
	})
	f := &multiNICVM{
		h: h,
		vms: NewComputeInstanceReconciler(testMcManager, h.ns, h.ns, h.ns, engine,
			"osac-create-compute-instance", "osac-delete-compute-instance", 100*time.Millisecond, mcmanager.LocalCluster),
		nas:       &NetworkAttachmentReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns},
		recorder:  events.NewFakeRecorder(100),
		key:       client.ObjectKey{Namespace: h.ns, Name: "vm"},
		id:        h.ns + "-vm",
		namespace: h.tenantNamespace(),
		subnets:   subnets,
	}
	f.vms.Recorder = f.recorder
	return f
}

// create creates the ComputeInstance, with one SecurityGroup per attachment, after the given changes.
func (f *multiNICVM) create(changes ...func(*v1alpha1.ComputeInstance)) {
	GinkgoHelper()
	ci := &v1alpha1.ComputeInstance{
		ObjectMeta: metav1.ObjectMeta{Name: f.key.Name, Namespace: f.key.Namespace,
			Labels:      map[string]string{osacComputeInstanceIDLabel: f.id},
			Annotations: map[string]string{osacTenantKey: f.h.tenant}},
		Spec: newTestComputeInstanceSpec("tpl"),
	}
	for i, subnet := range f.subnets {
		ci.Spec.NetworkAttachments = append(ci.Spec.NetworkAttachments,
			v1alpha1.ComputeNetworkAttachment{SubnetRef: subnet, SecurityGroupRefs: []string{fmt.Sprintf("sg-%d", i)}})
	}
	for _, change := range changes {
		change(ci)
	}
	Expect(k8sClient.Create(ctx, ci)).To(Succeed())
	waitForIndexedClientObject(ci)
}

func (f *multiNICVM) attachmentName(i int) string {
	if i == 0 {
		return "computeinstance-" + f.id
	}
	return fmt.Sprintf("computeinstance-%s-net%d", f.id, i)
}

// attachment is the NetworkAttachment of stored index i, or nil when there is none.
func (f *multiNICVM) attachment(i int) *v1alpha1.NetworkAttachment {
	GinkgoHelper()
	na := &v1alpha1.NetworkAttachment{}
	err := k8sClient.Get(ctx, client.ObjectKey{Namespace: f.h.ns, Name: f.attachmentName(i)}, na)
	if apierrors.IsNotFound(err) {
		return nil
	}
	Expect(err).NotTo(HaveOccurred())
	return na
}

const (
	// stepInterval is the pause between two rounds of reconciles.
	stepInterval = 50 * time.Millisecond
	// settleTimeout is how long the controllers may take to reach an expected state.
	settleTimeout = 15 * time.Second
	// quietPeriod is how long the controllers keep running in a check that something does not happen.
	quietPeriod = 500 * time.Millisecond
)

// until runs both controllers until check passes. A reconcile may report a
// write conflict while the cache catches up.
func (f *multiNICVM) until(check func(g Gomega, ci *v1alpha1.ComputeInstance)) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		f.step()
		ci := &v1alpha1.ComputeInstance{}
		g.Expect(k8sClient.Get(ctx, f.key, ci)).To(Succeed())
		check(g, ci)
	}, settleTimeout, stepInterval).Should(Succeed())
}

// stays keeps both controllers running and expects check to pass after every round.
func (f *multiNICVM) stays(check func(g Gomega)) {
	GinkgoHelper()
	Consistently(func(g Gomega) {
		f.step()
		check(g)
	}, quietPeriod, stepInterval).Should(Succeed())
}

func (f *multiNICVM) step() {
	_, _ = f.vms.Reconcile(ctx, mcreconcile.Request{Request: ctrl.Request{NamespacedName: f.key}})
	for i := range f.subnets {
		_, _ = f.nas.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKey{Namespace: f.h.ns, Name: f.attachmentName(i)}})
	}
}

// finishTask waits until the attachment's task runs in AAP and ends the job.
func (f *multiNICVM) finishTask(i int, task, manager, status, artifacts string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		f.step()
		na := f.attachment(i)
		g.Expect(na).NotTo(BeNil())
		entry := networktask.FindJob(na.Status.Jobs, task, v1alpha1.NetworkJobManager(manager))
		g.Expect(entry).NotTo(BeNil(), "%s has no %s on %s", na.Name, task, manager)
		id, err := strconv.Atoi(entry.JobID)
		g.Expect(err).NotTo(HaveOccurred())
		f.h.aap.finishJob(id, status, artifacts)
	}, settleTimeout, stepInterval).Should(Succeed())
}

func networkName(subnet string) string { return "osac-sn-" + subnet }

// prepare ends the Kubernetes apply of an attachment with its accepted result.
func (f *multiNICVM) prepare(i int) {
	GinkgoHelper()
	result := `{"osac_result": {"vm_attachment": {"namespace": "` + f.namespace + `"}}}`
	if i > 0 {
		networkDefinition(f.namespace, networkName(f.subnets[i]))
		result = `{"osac_result": {"vm_attachment": {"namespace": "` + f.namespace + `", "network": "` + networkName(f.subnets[i]) + `"}}}`
	}
	f.finishTask(i, networktask.ApplyNetworkAttachment, netK8s, "successful", result)
	f.until(func(g Gomega, _ *v1alpha1.ComputeInstance) {
		g.Expect(f.attachment(i).Status.VMAttachment).NotTo(BeNil())
	})
}

// bind ends the Fabric apply of an attachment.
func (f *multiNICVM) bind(i int) {
	GinkgoHelper()
	f.finishTask(i, networktask.ApplyNetworkAttachment, netFabric, "successful", "")
	f.until(func(g Gomega, _ *v1alpha1.ComputeInstance) { g.Expect(isReady(f.attachment(i))).To(BeTrue()) })
}

// provision prepares every attachment and ends the provision job.
func (f *multiNICVM) provision() {
	GinkgoHelper()
	for i := range f.subnets {
		f.prepare(i)
	}
	f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
		g.Expect(networkJob(ci, computeInstanceProvisionTask)).NotTo(BeNil())
		g.Expect(networkJob(ci, computeInstanceProvisionTask).JobID).NotTo(BeEmpty())
	})
	f.h.aap.finish(computeInstanceProvisionTask, "none", "successful", "")
	vm := &kubevirtv1.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: f.key.Name, Namespace: f.namespace, Labels: map[string]string{osacComputeInstanceNameLabel: f.key.Name}},
		Status: kubevirtv1.VirtualMachineStatus{
			PrintableStatus: kubevirtv1.VirtualMachineStatusRunning,
			Conditions:      []kubevirtv1.VirtualMachineCondition{{Type: kubevirtv1.VirtualMachineReady, Status: corev1.ConditionTrue}},
		},
	}
	Expect(k8sClient.Create(ctx, vm)).To(Succeed())
}

// vmiInterface is the VMI status entry of one interface; its MAC follows from the name.
func vmiInterface(name string, addresses ...string) kubevirtv1.VirtualMachineInstanceNetworkInterface {
	macs := map[string]string{"tenant": "02:00:00:00:00:00", "net1": "02:00:00:00:00:01", "net2": "02:00:00:00:00:02"}
	return kubevirtv1.VirtualMachineInstanceNetworkInterface{Name: name, MAC: macs[name], IPs: addresses}
}

// startVMI starts a VMI that reports the interfaces.
func (f *multiNICVM) startVMI(interfaces ...kubevirtv1.VirtualMachineInstanceNetworkInterface) {
	GinkgoHelper()
	vmi := &kubevirtv1.VirtualMachineInstance{
		ObjectMeta: metav1.ObjectMeta{Name: f.key.Name, Namespace: f.namespace, Labels: map[string]string{osacComputeInstanceNameLabel: f.key.Name}},
		Status: kubevirtv1.VirtualMachineInstanceStatus{
			Phase: kubevirtv1.Running, Interfaces: interfaces,
			PhaseTransitionTimestamps: []kubevirtv1.VirtualMachineInstancePhaseTransitionTimestamp{{
				Phase: kubevirtv1.Running, PhaseTransitionTimestamp: metav1.Now()}},
		},
	}
	for i := range f.subnets {
		vmi.Spec.Domain.Devices.Interfaces = append(vmi.Spec.Domain.Devices.Interfaces, kubevirtv1.Interface{Name: vmInterfaceName(i)})
	}
	Expect(k8sClient.Create(ctx, vmi)).To(Succeed())
}

// report changes what the running VMI reports.
func (f *multiNICVM) report(interfaces ...kubevirtv1.VirtualMachineInstanceNetworkInterface) {
	GinkgoHelper()
	vmi := &kubevirtv1.VirtualMachineInstance{}
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.namespace, Name: f.key.Name}, vmi)).To(Succeed())
	vmi.Status.Interfaces = interfaces
	Expect(k8sClient.Update(ctx, vmi)).To(Succeed())
}

func (f *multiNICVM) stopVMI() {
	GinkgoHelper()
	Expect(k8sClient.Delete(ctx, &kubevirtv1.VirtualMachineInstance{
		ObjectMeta: metav1.ObjectMeta{Name: f.key.Name, Namespace: f.namespace}})).To(Succeed())
}

// ready drives the VM until it is Ready, with the addresses of its interfaces.
func (f *multiNICVM) ready() {
	GinkgoHelper()
	f.provision()
	f.startVMI(vmiInterface("tenant", "10.0.1.17"), vmiInterface("net1", "10.200.1.9"), vmiInterface("net2", "10.201.5.40"))
	f.bind(0)
	f.bind(1)
	f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
		g.Expect(ci.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionReady)).To(BeTrue())
	})
}

func (f *multiNICVM) delete() {
	GinkgoHelper()
	Expect(k8sClient.Delete(ctx, &v1alpha1.ComputeInstance{ObjectMeta: metav1.ObjectMeta{Name: f.key.Name, Namespace: f.key.Namespace}})).To(Succeed())
}

func (f *multiNICVM) expectGone() {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		f.step()
		g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, f.key, &v1alpha1.ComputeInstance{}))).To(BeTrue())
	}, settleTimeout, stepInterval).Should(Succeed())
	for i := range f.subnets {
		Expect(f.attachment(i)).To(BeNil(), "the ComputeInstance goes last")
	}
}

// events returns the events of a reason emitted since the last call, and drops the others.
func (f *multiNICVM) events(reason string) []string {
	var out []string
	for {
		select {
		case event := <-f.recorder.Events:
			if strings.Contains(event, " "+reason+" ") {
				out = append(out, event)
			}
		default:
			return out
		}
	}
}

// addresses are the status entries as "<Subnet>=<address>", in order.
func addresses(ci *v1alpha1.ComputeInstance) []string {
	out := make([]string, 0, len(ci.Status.ComputeNetworkAttachmentStatuses))
	for _, status := range ci.Status.ComputeNetworkAttachmentStatuses {
		out = append(out, status.SubnetRef+"="+status.IPAddress)
	}
	return out
}

func expectNetworkReady(g Gomega, ci *v1alpha1.ComputeInstance, status metav1.ConditionStatus, reason string) string {
	condition := ci.GetStatusCondition(v1alpha1.ComputeInstanceConditionNetworkReady)
	g.ExpectWithOffset(1, condition).NotTo(BeNil())
	g.ExpectWithOffset(1, condition.Reason).To(Equal(reason), condition.Message)
	g.ExpectWithOffset(1, condition.Status).To(Equal(status), condition.Message)
	return condition.Message
}

var _ = Describe("ComputeInstance with secondary interfaces (OSAC-9006)", func() {
	const (
		apply  = networktask.ApplyNetworkAttachment
		remove = networktask.DeleteNetworkAttachment

		noAddresses = "sn-1= sn-dhcp= sn-static="
	)
	var f *multiNICVM

	// The VM has its primary interface on sn-1, net1 on a DHCP Subnet and net2 on a static one.
	BeforeEach(func() {
		f = newMultiNICVM("sn-1", "sn-dhcp", "sn-static")
		f.h.readyVirtualNetwork("vn-1", true)
		f.h.readySubnet("sn-1", "vn-1", true, testPlan)
		f.h.readySecondarySubnet("sn-dhcp", "10.200.1.0/24", 10200, false)
		f.h.readySecondarySubnet("sn-static", "10.201.5.0/24", 10300, true)
	})

	It("creates one NetworkAttachment per stored attachment and the VM once every one is prepared", func() {
		f.create()
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonNetworkAttachmentProgressing)
			g.Expect(strings.Join(addresses(ci), " ")).To(Equal(noAddresses))
		})
		for i, name := range []string{"", "net1", "net2"} {
			na := f.attachment(i)
			Expect(na).NotTo(BeNil())
			Expect(na.Finalizers).To(ContainElement(osacComputeInstanceFinalizer))
			Expect(na.Annotations).To(Equal(map[string]string{osacTenantKey: f.h.tenant}))
			Expect(na.Spec).To(Equal(v1alpha1.NetworkAttachmentSpec{
				Target:         v1alpha1.NetworkAttachmentTarget{Kind: v1alpha1.NetworkAttachmentTargetComputeInstance, ID: f.id},
				Subnet:         f.subnets[i],
				Interface:      v1alpha1.NetworkAttachmentInterface{Type: v1alpha1.NetworkInterfaceOverlay, Name: name},
				SecurityGroups: []string{fmt.Sprintf("sg-%d", i)},
			}))
		}

		By("waiting with the message of the first unprepared attachment in stored order")
		f.prepare(0)
		f.prepare(2)
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			message := expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonNetworkAttachmentProgressing)
			g.Expect(message).To(Equal(readyOf(f.attachment(1)).Message))
			g.Expect(message).NotTo(BeEmpty())
		})
		Expect(f.h.aap.tasks("")).NotTo(ContainElement("provision/none"))

		By("building the VM with one interface per attachment, in stored order")
		f.prepare(1)
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonVMNotRunning)
			g.Expect(networkJob(ci, computeInstanceProvisionTask)).NotTo(BeNil())
			g.Expect(ci.Status.VirtualMachineReference).To(Equal(&v1alpha1.VirtualMachineReferenceType{
				Namespace: f.namespace, KubeVirtVirtualMachineName: f.key.Name}))
		})
		Expect(f.h.aap.latest(computeInstanceProvisionTask, "none").vars["vm_network"]).To(Equal(map[string]any{
			"namespace": f.namespace,
			"networks": []any{
				map[string]any{"name": "tenant", "pod": map[string]any{}},
				map[string]any{"name": "net1", "multus": map[string]any{"networkName": "osac-sn-sn-dhcp"}},
				map[string]any{"name": "net2", "multus": map[string]any{"networkName": "osac-sn-sn-static"}},
			},
			"interfaces": []any{
				map[string]any{"name": "tenant", "binding": map[string]any{"name": "l2bridge"}},
				map[string]any{"name": "net1", "bridge": map[string]any{}},
				map[string]any{"name": "net2", "bridge": map[string]any{}},
			},
			"labels": map[string]any{computeInstanceIDVMLabel: f.id},
		}))
	})

	It("is Ready once every address that OSAC assigns is discovered and bound", func() {
		f.create()
		f.provision()

		By("ignoring addresses outside the Subnet's own range, of a static interface and of interfaces OSAC did not create")
		static := vmiInterface("net2", "10.201.5.40")
		f.startVMI(
			kubevirtv1.VirtualMachineInstanceNetworkInterface{IPs: []string{"10.200.1.77"}},
			vmiInterface("docker0", "10.0.1.78"),
			static,
			vmiInterface("net1", "fd00::9", "10.0.1.30", "10.200.1.200"),
			vmiInterface("tenant", "10.200.1.30", "10.0.1.200"))
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			message := expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonWaitingForIPAddress)
			g.Expect(message).To(Equal("waiting for an IPv4 address in 10.0.1.0/25 on the VM interface tenant, " +
				"an IPv4 address in 10.200.1.0/25 on the VM interface net1"))
			g.Expect(strings.Join(addresses(ci), " ")).To(Equal(noAddresses))
			g.Expect(ci.Status.Interfaces).To(ConsistOf(
				v1alpha1.ComputeInstanceInterfaceStatus{Name: "tenant", MACAddress: "02:00:00:00:00:00"},
				v1alpha1.ComputeInstanceInterfaceStatus{Name: "net1", MACAddress: "02:00:00:00:00:01"},
				v1alpha1.ComputeInstanceInterfaceStatus{Name: "net2", MACAddress: "02:00:00:00:00:02"},
			))
		})

		By("naming only the interfaces that still have no address")
		f.report(static, vmiInterface("net1"), vmiInterface("tenant", "10.0.1.17"))
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			message := expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonWaitingForIPAddress)
			g.Expect(message).To(Equal("waiting for an IPv4 address in 10.200.1.0/25 on the VM interface net1"))
			g.Expect(addresses(ci)).To(Equal([]string{"sn-1=10.0.1.17", "sn-dhcp=", "sn-static="}))
		})

		By("waiting for the Fabric binding of each, with the message of the first one in stored order")
		f.report(static, vmiInterface("net1", "fd00::9", "10.200.1.9"), vmiInterface("tenant", "10.0.1.17"))
		waitsFor := func(i int) {
			GinkgoHelper()
			f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
				message := expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonWaitingForFabricBinding)
				g.Expect(message).To(Equal(readyOf(f.attachment(i)).Message))
				g.Expect(addresses(ci)).To(Equal([]string{"sn-1=10.0.1.17", "sn-dhcp=10.200.1.9", "sn-static="}))
				g.Expect(ci.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionReady)).To(BeFalse())
			})
		}
		waitsFor(0)
		f.bind(0)
		waitsFor(1)
		Expect(f.events(eventReasonNetworkAttached)).To(BeEmpty())
		f.bind(1)
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionTrue, v1alpha1.ComputeInstanceReasonIPDiscovered)
			g.Expect(ci.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionReady)).To(BeTrue())
			g.Expect(ci.Status.Interfaces).To(HaveLen(3))
			g.Expect(ci.Status.Interfaces[0].Name).To(Equal("tenant"), "the primary interface comes first")
			g.Expect(ci.GetIPAddress()).To(Equal("10.0.1.17"))
		})
		Expect(f.events(eventReasonNetworkAttached)).To(ConsistOf(ContainSubstring("10.0.1.17, 10.200.1.9")))
		Expect(networktask.Started(f.attachment(2), apply, v1alpha1.NetworkJobManagerFabric)).To(BeFalse(),
			"OSAC knows no address of a static interface to bind")
	})

	It("clears the addresses of a halted VM and reads them again without another Fabric apply", func() {
		f.create()
		f.ready()
		tasks := f.h.aap.tasks("")
		f.events("")

		f.stopVMI()
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonVMNotRunning)
			g.Expect(strings.Join(addresses(ci), " ")).To(Equal(noAddresses))
			g.Expect(ci.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionReady)).To(BeFalse())
		})

		f.startVMI(vmiInterface("tenant", "10.0.1.17"), vmiInterface("net1", "10.200.1.9"), vmiInterface("net2"))
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionTrue, v1alpha1.ComputeInstanceReasonIPDiscovered)
			g.Expect(addresses(ci)).To(Equal([]string{"sn-1=10.0.1.17", "sn-dhcp=10.200.1.9", "sn-static="}))
		})
		Expect(f.h.aap.tasks("")).To(Equal(tasks))
		Expect(f.events(eventReasonIPAddressChanged)).To(BeEmpty())
	})

	It("warns once when an interface gets another address than the bound one", func() {
		f.create()
		f.ready()
		f.events("")

		f.report(vmiInterface("tenant", "10.0.1.17"), vmiInterface("net1", "10.200.1.10"), vmiInterface("net2", "10.201.5.41"))
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			g.Expect(addresses(ci)).To(Equal([]string{"sn-1=10.0.1.17", "sn-dhcp=10.200.1.10", "sn-static="}))
			expectNetworkReady(g, ci, metav1.ConditionTrue, v1alpha1.ComputeInstanceReasonIPDiscovered)
		})
		Expect(f.events(eventReasonIPAddressChanged)).To(ConsistOf(And(
			ContainSubstring("net1"), ContainSubstring("10.200.1.9"), ContainSubstring("10.200.1.10"))))
		f.stays(func(g Gomega) { g.Expect(f.events(eventReasonIPAddressChanged)).To(BeEmpty()) })
		Expect(boundIPv4Address(f.attachment(1))).To(Equal("10.200.1.9"))
	})

	It("warns once per VMI, ten minutes after it runs, naming the interfaces without an address", func() {
		f.create()
		f.provision()
		f.startVMI(vmiInterface("tenant", "10.0.1.17"), vmiInterface("net1"), vmiInterface("net2"))
		waiting := func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonWaitingForIPAddress)
		}
		f.until(waiting)
		Expect(f.events(eventReasonIPAddressNotFound)).To(BeEmpty())

		f.vms.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
		notFound := func() []string {
			GinkgoHelper()
			var out []string
			Eventually(func() []string {
				f.step()
				out = append(out, f.events(eventReasonIPAddressNotFound)...)
				return out
			}, settleTimeout, stepInterval).ShouldNot(BeEmpty())
			f.stays(func(g Gomega) { g.Expect(f.events(eventReasonIPAddressNotFound)).To(BeEmpty()) })
			return out
		}
		Expect(notFound()).To(ConsistOf(ContainSubstring("on interface net1 after")))

		By("starting another VMI that reports no address at all")
		f.stopVMI()
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonVMNotRunning)
		})
		f.startVMI(vmiInterface("tenant"), vmiInterface("net1"), vmiInterface("net2"))
		Expect(notFound()).To(ConsistOf(ContainSubstring("on interface tenant, net1 after")))
	})

	It("creates no VM when a secondary interface cannot be prepared, and cleans up only what started", func() {
		f.create()
		f.prepare(0)
		f.finishTask(1, apply, netK8s, "failed", `{"osac_error": {"message": "no bridge", "retryable": false}}`)
		f.prepare(2)
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			message := expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonNetworkAttachmentFailed)
			g.Expect(message).To(ContainSubstring("no bridge"))
			g.Expect(ci.Status.Phase).To(Equal(v1alpha1.ComputeInstancePhaseFailed))
		})
		Expect(f.events(eventReasonNetworkAttachmentFailed)).To(HaveLen(1))

		f.delete()
		for i := range f.subnets {
			f.finishTask(i, remove, netK8s, "successful", "")
		}
		f.expectGone()
		Expect(f.h.aap.tasks("")).NotTo(ContainElement("provision/none"))
		Expect(f.h.aap.tasks("")).NotTo(ContainElement("deprovision/none"))
		Expect(f.h.aap.tasks("")).NotTo(ContainElement("delete_network_attachment/fabric"))
	})

	It("fails but keeps the VM when a secondary interface cannot be bound on the Fabric", func() {
		f.create()
		f.provision()
		f.startVMI(vmiInterface("tenant", "10.0.1.17"), vmiInterface("net1", "10.200.1.9"), vmiInterface("net2"))
		f.bind(0)
		f.finishTask(1, apply, netFabric, "failed", `{"osac_error": {"message": "no ACL left", "retryable": false}}`)
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			message := expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonNetworkAttachmentFailed)
			g.Expect(message).To(ContainSubstring("no ACL left"))
			g.Expect(ci.Status.Phase).To(Equal(v1alpha1.ComputeInstancePhaseFailed))
			g.Expect(addresses(ci)).To(Equal([]string{"sn-1=10.0.1.17", "sn-dhcp=10.200.1.9", "sn-static="}))
		})
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.namespace, Name: f.key.Name}, &kubevirtv1.VirtualMachine{})).To(Succeed())
		Expect(f.h.aap.tasks("")).NotTo(ContainElement("deprovision/none"))
	})

	It("deletes the VM first, then every NetworkAttachment, then the ComputeInstance", func() {
		f.create()
		f.ready()
		f.delete()
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			g.Expect(networkJob(ci, computeInstanceDeprovisionTask)).NotTo(BeNil())
		})
		Expect(f.h.aap.latest(computeInstanceDeprovisionTask, "none").vars["vm_network"]).To(Equal(
			f.h.aap.latest(computeInstanceProvisionTask, "none").vars["vm_network"]))
		f.h.aap.finish(computeInstanceDeprovisionTask, "none", "successful", "")
		f.stays(func(g Gomega) {
			for i := range f.subnets {
				g.Expect(f.attachment(i)).NotTo(BeNil())
				g.Expect(f.attachment(i).DeletionTimestamp).To(BeNil(), "the VM still exists")
			}
		})

		f.stopVMI()
		Expect(k8sClient.Delete(ctx, &kubevirtv1.VirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: f.key.Name, Namespace: f.namespace}})).To(Succeed())
		f.until(func(g Gomega, _ *v1alpha1.ComputeInstance) {
			for i := range f.subnets {
				g.Expect(f.attachment(i).DeletionTimestamp).NotTo(BeNil())
			}
		})

		By("holding the ComputeInstance until the last one is gone")
		f.finishTask(2, remove, netK8s, "successful", "")
		f.finishTask(0, remove, netFabric, "successful", "")
		f.finishTask(0, remove, netK8s, "successful", "")
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			g.Expect(f.attachment(0)).To(BeNil())
			g.Expect(f.attachment(2)).To(BeNil())
			g.Expect(ci.Finalizers).To(ContainElement(osacComputeInstanceFinalizer))
		})
		f.finishTask(1, remove, netFabric, "successful", "")
		f.finishTask(1, remove, netK8s, "successful", "")
		f.expectGone()
	})

	It("removes attachments that are applying or did not start when the delete comes early", func() {
		f.create()
		f.until(func(g Gomega, _ *v1alpha1.ComputeInstance) {
			primary := f.attachment(0)
			g.Expect(primary).NotTo(BeNil())
			g.Expect(networktask.Started(primary, apply, v1alpha1.NetworkJobManagerKubernetes)).To(BeTrue())
		})
		f.delete()
		f.finishTask(0, remove, netK8s, "successful", "")
		f.expectGone()
		Expect(f.h.aap.tasks("")).To(Equal([]string{"apply_network_attachment/kubernetes", "delete_network_attachment/kubernetes"}))
		Expect(f.h.aap.cancelledJobs()).To(HaveLen(1))
	})

	It("creates only the missing NetworkAttachments after a restart between the creates", func() {
		existing := f.h.vmAttachment(f.id, "net1", "sn-dhcp", "sg-1")
		f.create()
		f.until(func(g Gomega, _ *v1alpha1.ComputeInstance) {
			for i := range f.subnets {
				g.Expect(f.attachment(i)).NotTo(BeNil())
			}
		})
		Expect(f.attachment(1).UID).To(Equal(existing.UID))
		list := &v1alpha1.NetworkAttachmentList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(f.h.ns))).To(Succeed())
		Expect(list.Items).To(HaveLen(3))
	})

	It("passes the VM-hosting cluster of the ComputeInstance to every NetworkAttachment", func() {
		f.create(func(ci *v1alpha1.ComputeInstance) { ci.Annotations[vmClusterAnnotation] = "hub-b" })
		f.until(func(g Gomega, _ *v1alpha1.ComputeInstance) {
			for i := range f.subnets {
				g.Expect(f.attachment(i)).NotTo(BeNil())
				g.Expect(f.attachment(i).Annotations).To(Equal(map[string]string{
					osacTenantKey: f.h.tenant, vmClusterAnnotation: "hub-b"}))
			}
		})
	})

	It("fails an attachment without SecurityGroups before it creates any NetworkAttachment", func() {
		f.create(func(ci *v1alpha1.ComputeInstance) { ci.Spec.NetworkAttachments[1].SecurityGroupRefs = nil })
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			expectNetworkReady(g, ci, metav1.ConditionFalse, v1alpha1.ComputeInstanceReasonNetworkAttachmentFailed)
			g.Expect(ci.Status.Phase).To(Equal(v1alpha1.ComputeInstancePhaseFailed))
		})
		Expect(f.attachment(0)).To(BeNil())
	})
})

var _ = Describe("ComputeInstance with eight interfaces (OSAC-9006)", func() {
	It("prepares seven secondary interfaces side by side and builds all of them into the VM", func() {
		subnets := []string{"sn-0"}
		for i := 1; i <= 7; i++ {
			subnets = append(subnets, fmt.Sprintf("sn-%d", i))
		}
		f := newMultiNICVM(subnets...)
		f.h.readyVirtualNetwork("vn-1", true)
		f.h.readySubnet("sn-0", "vn-1", true, testPlan)
		for i := 1; i <= 7; i++ {
			f.h.readySecondarySubnet(subnets[i], fmt.Sprintf("10.20%d.0.0/24", i), int32(10000+10*i), false)
		}
		f.create()
		f.prepare(0)
		f.until(func(g Gomega, _ *v1alpha1.ComputeInstance) {
			for i := 1; i <= 7; i++ {
				g.Expect(jobState(f.attachment(i), networktask.ApplyNetworkAttachment, v1alpha1.NetworkJobManagerKubernetes)).To(
					Equal(v1alpha1.NetworkJobStateRunning))
			}
		})
		// Out of order: the VM follows the stored order, not the order of the results.
		for i := 7; i >= 1; i-- {
			f.prepare(i)
		}
		f.until(func(g Gomega, ci *v1alpha1.ComputeInstance) {
			g.Expect(networkJob(ci, computeInstanceProvisionTask)).NotTo(BeNil())
			g.Expect(ci.Status.ComputeNetworkAttachmentStatuses).To(HaveLen(8))
		})
		network := f.h.aap.latest(computeInstanceProvisionTask, "none").vars["vm_network"].(map[string]any)
		networks, interfaces := network["networks"].([]any), network["interfaces"].([]any)
		Expect(networks).To(HaveLen(8))
		Expect(interfaces).To(HaveLen(8))
		for i := 1; i <= 7; i++ {
			name := fmt.Sprintf("net%d", i)
			Expect(networks[i]).To(Equal(map[string]any{"name": name, "multus": map[string]any{"networkName": networkName(subnets[i])}}))
			Expect(interfaces[i]).To(Equal(map[string]any{"name": name, "bridge": map[string]any{}}))
		}
	})
})
