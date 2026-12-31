/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package controller

import (
	"encoding/json"
	"maps"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/networkmanager"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("NetworkClass resolution", func() {
	var (
		namespace  string
		reconciler *NetworkClassReconciler
	)

	registration := func(name, label string, data map[string]string) *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{label: "true"}},
			Immutable:  ptr.To(true),
			Data:       data,
		}
	}
	fabricRegistration := func() *corev1.ConfigMap {
		return registration("fabric", networkmanager.LabelFabricManager, map[string]string{
			"name": "acme_fabric", "ansible_role": "acme.network.fabric", "network_types": "evpn"})
	}
	k8sRegistration := func() *corev1.ConfigMap {
		return registration("k8s", networkmanager.LabelK8sManager, map[string]string{
			"name": "cudn_evpn", "ansible_role": "osac.templates.cudn_evpn", "network_type": "evpn"})
	}
	withICMP := func(cm *corev1.ConfigMap) *corev1.ConfigMap {
		cm.Data["capabilities"] = "security_group_icmp"
		return cm
	}
	withPhysicalNoop := func(cm *corev1.ConfigMap) *corev1.ConfigMap {
		cm.Data["capabilities"] = "security_group_icmp,security_group_physical_noop"
		return cm
	}
	newClassWithDefaults := func(k8sManager string, mutate func(*v1alpha1.NetworkClassDefaults)) *v1alpha1.NetworkClass {
		nc := &v1alpha1.NetworkClass{
			ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: namespace,
				Labels: map[string]string{osacNetworkClassIDLabel: "nc-1"}},
			Spec: v1alpha1.NetworkClassSpec{
				FabricManager: "acme_fabric", K8sManager: k8sManager,
				Defaults:    v1alpha1.NetworkClassDefaults{VirtualNetworkIPv4CIDR: "10.0.0.0/16", SubnetIPv4CIDR: "10.0.1.0/24"},
				AddressPlan: v1alpha1.SubnetAddressPlan{Overlay: 8, Fabric: 4, LBVIP: 4},
			},
		}
		if mutate != nil {
			mutate(&nc.Spec.Defaults)
		}
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())
		return nc
	}
	newClass := func(k8sManager string) *v1alpha1.NetworkClass {
		return newClassWithDefaults(k8sManager, nil)
	}
	secondaryRegistration := func(data map[string]string) *corev1.ConfigMap {
		base := map[string]string{
			"name": "openperouter_evpn", "ansible_role": "osac.templates.openperouter_evpn",
			"network_type": "evpn", "interface_roles": "secondary",
		}
		maps.Copy(base, data)
		return registration("secondary", networkmanager.LabelK8sManager, base)
	}
	newClassWithSecondary := func(k8sManager, secondaryManager string) *v1alpha1.NetworkClass {
		nc := &v1alpha1.NetworkClass{
			ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: namespace,
				Labels:      map[string]string{osacNetworkClassIDLabel: "nc-1"},
				Annotations: map[string]string{vmClusterAnnotation: "hub"}},
			Spec: v1alpha1.NetworkClassSpec{
				FabricManager: "acme_fabric", K8sManager: k8sManager, SecondaryK8sManager: secondaryManager,
				Defaults:    v1alpha1.NetworkClassDefaults{VirtualNetworkIPv4CIDR: "10.0.0.0/16", SubnetIPv4CIDR: "10.0.1.0/24"},
				AddressPlan: v1alpha1.SubnetAddressPlan{Overlay: 8, Fabric: 4, LBVIP: 4},
			},
		}
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())
		return nc
	}
	expectFailed := func(nc *v1alpha1.NetworkClass, message string) {
		GinkgoHelper()
		ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Reason).To(Equal(v1alpha1.ReasonFailed))
		Expect(ready.Message).To(Equal(message))
		Expect(nc.Status.NetworkManagers).To(BeNil())
		Expect(nc.Status.SecurityGroupICMP).To(BeNil())
	}
	resolve := func(nc *v1alpha1.NetworkClass) *v1alpha1.NetworkClass {
		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(nc)})
		Expect(err).NotTo(HaveOccurred())
		updated := &v1alpha1.NetworkClass{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(nc), updated)).To(Succeed())
		return updated
	}

	BeforeEach(func() {
		namespace = crdTestName("ncres")
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).To(Succeed())
		reconciler = &NetworkClassReconciler{Client: k8sClient, APIReader: k8sClient,
			NetworkingNamespace: namespace, RegistrationNamespace: namespace, ProvisioningEnabled: true}
	})

	It("resolves registrations created before the CR and records the managers and network type", func() {
		Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
		Expect(k8sClient.Create(ctx, k8sRegistration())).To(Succeed())
		nc := resolve(newClass("cudn_evpn"))
		ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
		Expect(ready.Status).To(Equal(metav1.ConditionTrue))
		Expect(ready.Reason).To(Equal(v1alpha1.ReasonSucceeded))
		Expect(nc.Status.NetworkManagers.Fabric).To(Equal(&v1alpha1.NetworkManagerRef{Name: "acme_fabric", AnsibleRole: "acme.network.fabric"}))
		Expect(nc.Status.NetworkManagers.Kubernetes).To(Equal(&v1alpha1.NetworkManagerRef{Name: "cudn_evpn", AnsibleRole: "osac.templates.cudn_evpn"}))
		Expect(nc.Status.NetworkManagers.SecondaryKubernetes).To(BeNil())
		Expect(nc.Status.NetworkType).To(Equal(v1alpha1.NetworkTypeEVPN))
	})

	It("leaves the network type empty without a Kubernetes Manager", func() {
		Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
		nc := resolve(newClass(""))
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
		Expect(nc.Status.NetworkManagers.Kubernetes).To(BeNil())
		Expect(nc.Status.NetworkType).To(BeEmpty())
	})

	It("marks the NetworkClass ready without resolving managers when provisioning is disabled", func() {
		reconciler.ProvisioningEnabled = false
		nc := resolve(newClass("example_k8s"))

		ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
		Expect(ready.Status).To(Equal(metav1.ConditionTrue))
		Expect(ready.Reason).To(Equal(v1alpha1.ReasonProvisioningDisabled))
		Expect(ready.ObservedGeneration).To(Equal(nc.Generation))
		Expect(nc.Status.NetworkManagers).To(BeNil())
		Expect(nc.Status.NetworkType).To(BeEmpty())
		Expect(nc.Status.SecurityGroupICMP).To(BeNil())
		Expect(nc.Status.SecurityGroupPhysicalNoop).To(BeNil())
	})

	It("records security_group_icmp true when every manager declares it", func() {
		Expect(k8sClient.Create(ctx, withICMP(fabricRegistration()))).To(Succeed())
		Expect(k8sClient.Create(ctx, withICMP(k8sRegistration()))).To(Succeed())
		nc := resolve(newClass("cudn_evpn"))
		Expect(nc.Status.SecurityGroupICMP).To(Equal(ptr.To(true)))
	})

	It("records false when the Kubernetes Manager does not declare it", func() {
		Expect(k8sClient.Create(ctx, withICMP(fabricRegistration()))).To(Succeed())
		Expect(k8sClient.Create(ctx, k8sRegistration())).To(Succeed())
		nc := resolve(newClass("cudn_evpn"))
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
		Expect(nc.Status.SecurityGroupICMP).NotTo(BeNil())
		Expect(*nc.Status.SecurityGroupICMP).To(BeFalse())
	})

	It("records true for a Fabric Manager alone that declares it", func() {
		Expect(k8sClient.Create(ctx, withICMP(fabricRegistration()))).To(Succeed())
		nc := resolve(newClass(""))
		Expect(nc.Status.SecurityGroupICMP).To(Equal(ptr.To(true)))
	})

	It("records false when no manager declares it", func() {
		Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
		nc := resolve(newClass(""))
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
		Expect(nc.Status.SecurityGroupICMP).NotTo(BeNil())
		Expect(*nc.Status.SecurityGroupICMP).To(BeFalse())
	})

	It("records security_group_physical_noop true when the Fabric Manager declares it", func() {
		Expect(k8sClient.Create(ctx, withPhysicalNoop(fabricRegistration()))).To(Succeed())
		nc := resolve(newClass(""))
		Expect(nc.Status.SecurityGroupPhysicalNoop).To(Equal(ptr.To(true)))
	})

	It("records security_group_physical_noop false when the Fabric Manager does not declare it", func() {
		Expect(k8sClient.Create(ctx, withICMP(fabricRegistration()))).To(Succeed())
		nc := resolve(newClass(""))
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
		Expect(nc.Status.SecurityGroupPhysicalNoop).NotTo(BeNil())
		Expect(*nc.Status.SecurityGroupPhysicalNoop).To(BeFalse())
	})

	It("leaves security_group_physical_noop unset when resolution fails", func() {
		Expect(k8sClient.Create(ctx, withPhysicalNoop(fabricRegistration()))).To(Succeed())
		nc := resolve(newClass("cudn_evpn"))
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeFalse())
		Expect(nc.Status.SecurityGroupPhysicalNoop).To(BeNil())
	})

	It("fails a NetworkClass whose default rules use icmp without the capability", func() {
		icmpDefaults := func(d *v1alpha1.NetworkClassDefaults) {
			d.IngressRules = []v1alpha1.SecurityRule{{Protocol: v1alpha1.SecurityGroupProtocolICMP, SourceCIDR: "10.0.0.0/8"}}
		}
		Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
		nc := resolve(newClassWithDefaults("", icmpDefaults))
		ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Reason).To(Equal(v1alpha1.ReasonFailed))
		Expect(ready.Message).To(Equal("default SecurityGroup rules use protocol icmp but not every " +
			"network manager declares security_group_icmp; use protocol all"))
		Expect(nc.Status.SecurityGroupICMP).To(BeNil())

		// The same defaults resolve once the managers declare the capability.
		Expect(k8sClient.Delete(ctx, fabricRegistration())).To(Succeed())
		Expect(k8sClient.Create(ctx, withICMP(registration("fabric-icmp", networkmanager.LabelFabricManager,
			map[string]string{"name": "acme_fabric", "ansible_role": "acme.network.fabric", "network_types": "evpn"})))).To(Succeed())
		nc = resolve(nc)
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
		Expect(nc.Status.SecurityGroupICMP).To(Equal(ptr.To(true)))
	})

	It("fails with the reason, resolves again once the registration exists, and never resolves a Ready class again", func() {
		nc := resolve(newClass("cudn_evpn"))
		ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Reason).To(Equal(v1alpha1.ReasonFailed))
		Expect(ready.Message).To(ContainSubstring(`fabric manager "acme_fabric" matches no ConfigMap`))
		Expect(nc.Status.SecurityGroupICMP).To(BeNil())

		Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
		Expect(reconciler.notReadyNetworkClasses(ctx, nil)).To(HaveLen(1))
		nc = resolve(nc)
		Expect(meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady).Message).
			To(Equal(`kubernetes manager "cudn_evpn" matches no ConfigMap labelled osac.openshift.io/network-k8s-manager`))

		Expect(k8sClient.Create(ctx, k8sRegistration())).To(Succeed())
		nc = resolve(nc)
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
		Expect(reconciler.notReadyNetworkClasses(ctx, nil)).To(BeEmpty())

		// Deleting a registration of a READY class keeps it READY.
		Expect(k8sClient.Delete(ctx, k8sRegistration())).To(Succeed())
		nc = resolve(nc)
		Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
		Expect(nc.Status.NetworkManagers.Kubernetes).NotTo(BeNil())
	})

	It("fails a registration that is not immutable", func() {
		cm := fabricRegistration()
		cm.Immutable = nil
		Expect(k8sClient.Create(ctx, cm)).To(Succeed())
		nc := resolve(newClass(""))
		Expect(meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady).Message).
			To(Equal("ConfigMap " + namespace + "/fabric must set immutable: true"))
	})

	Describe("secondary Kubernetes Manager (OSAC-9066)", func() {
		It("records one Kubernetes Manager per interface role, and the hub only for the secondary one", func() {
			Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
			Expect(k8sClient.Create(ctx, k8sRegistration())).To(Succeed())
			Expect(k8sClient.Create(ctx, secondaryRegistration(nil))).To(Succeed())
			nc := resolve(newClassWithSecondary("cudn_evpn", "openperouter_evpn"))
			Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
			Expect(nc.Status.NetworkManagers).To(Equal(&v1alpha1.NetworkManagers{
				Fabric:     &v1alpha1.NetworkManagerRef{Name: "acme_fabric", AnsibleRole: "acme.network.fabric"},
				Kubernetes: &v1alpha1.NetworkManagerRef{Name: "cudn_evpn", AnsibleRole: "osac.templates.cudn_evpn"},
				SecondaryKubernetes: &v1alpha1.NetworkManagerRef{
					Name: "openperouter_evpn", AnsibleRole: "osac.templates.openperouter_evpn", Cluster: "hub"},
			}))
			Expect(nc.Status.NetworkType).To(Equal(v1alpha1.NetworkTypeEVPN))
			Expect(nc.Status.SecurityGroupICMP).To(Equal(ptr.To(false)))
		})

		DescribeTable("records security_group_icmp true only when the secondary manager declares it too",
			func(capabilities string, want bool) {
				Expect(k8sClient.Create(ctx, withICMP(fabricRegistration()))).To(Succeed())
				Expect(k8sClient.Create(ctx, withICMP(k8sRegistration()))).To(Succeed())
				Expect(k8sClient.Create(ctx, secondaryRegistration(map[string]string{"capabilities": capabilities}))).To(Succeed())
				nc := resolve(newClassWithSecondary("cudn_evpn", "openperouter_evpn"))
				Expect(nc.Status.SecurityGroupICMP).To(Equal(ptr.To(want)))
			},
			Entry("declared", "security_group_icmp", true),
			Entry("not declared", "", false),
		)

		DescribeTable("fails with the reason",
			func(k8sManager, secondaryManager string, k8sData, secondaryData map[string]string, message string) {
				Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
				primary := k8sRegistration()
				maps.Copy(primary.Data, k8sData)
				Expect(k8sClient.Create(ctx, primary)).To(Succeed())
				Expect(k8sClient.Create(ctx, secondaryRegistration(secondaryData))).To(Succeed())
				expectFailed(resolve(newClassWithSecondary(k8sManager, secondaryManager)),
					strings.ReplaceAll(message, "<namespace>", namespace))
			},
			Entry("without k8s_manager", "", "openperouter_evpn", nil, nil,
				`secondary_k8s_manager "openperouter_evpn" needs a k8s_manager, and the NetworkClass selects none`),
			Entry("k8s_manager does not list primary", "openperouter_evpn", "", nil, nil,
				`Kubernetes Manager "openperouter_evpn" does not list primary in interface_roles`),
			Entry("secondary_k8s_manager does not list secondary", "cudn_evpn", "cudn_evpn", nil, nil,
				`Kubernetes Manager "cudn_evpn" does not list secondary in interface_roles`),
			Entry("unknown interface role", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"interface_roles": "extra"},
				`ConfigMap <namespace>/secondary: unknown interface role "extra"`),
			Entry("empty interface role", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"interface_roles": "secondary,"},
				`ConfigMap <namespace>/secondary: interface_roles has an empty or repeated value ""`),
			Entry("repeated interface role on k8s_manager", "cudn_evpn", "openperouter_evpn",
				map[string]string{"interface_roles": "primary,primary"}, nil,
				`ConfigMap <namespace>/k8s: interface_roles has an empty or repeated value "primary"`),
			Entry("vm_gateway key", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"vm_gateway": "fabric"},
				`ConfigMap <namespace>/secondary: unknown data key "vm_gateway" for a kubernetes manager registration`),
			Entry("vm_dhcp key", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"vm_dhcp": "fabric"},
				`ConfigMap <namespace>/secondary: unknown data key "vm_dhcp" for a kubernetes manager registration`),
			Entry("no network_type", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"network_type": ""},
				`Kubernetes Manager "openperouter_evpn" has no network_type to pair with Fabric Manager "acme_fabric"`),
			Entry("role outside osac.*", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"ansible_role": "acme.network.k8s"},
				`Kubernetes Manager "openperouter_evpn": ansible_role "acme.network.k8s" must be in an osac.* collection`),
			Entry("fabric_manager_required: false", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"fabric_manager_required": "false"},
				`Kubernetes Manager "openperouter_evpn" sets fabric_manager_required: false, which a secondary_k8s_manager must not set`),
			Entry("egress_guard_required: true", "cudn_evpn", "openperouter_evpn", nil, map[string]string{"egress_guard_required": "true"},
				`Kubernetes Manager "openperouter_evpn" sets egress_guard_required: true, which a secondary_k8s_manager must not set`),
		)

		It("resolves a Failed class once the secondary registration exists", func() {
			Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
			Expect(k8sClient.Create(ctx, k8sRegistration())).To(Succeed())
			nc := resolve(newClassWithSecondary("cudn_evpn", "openperouter_evpn"))
			expectFailed(nc, `kubernetes manager "openperouter_evpn" matches no ConfigMap labelled osac.openshift.io/network-k8s-manager`)

			Expect(k8sClient.Create(ctx, secondaryRegistration(nil))).To(Succeed())
			nc = resolve(nc)
			Expect(nc.Status.NetworkManagers.SecondaryKubernetes.Name).To(Equal("openperouter_evpn"))
		})

		It("fails without the hub annotation and resolves once it is set", func() {
			Expect(k8sClient.Create(ctx, fabricRegistration())).To(Succeed())
			Expect(k8sClient.Create(ctx, k8sRegistration())).To(Succeed())
			Expect(k8sClient.Create(ctx, secondaryRegistration(nil))).To(Succeed())
			nc := newClassWithSecondary("cudn_evpn", "openperouter_evpn")
			nc.Annotations = nil
			Expect(k8sClient.Update(ctx, nc)).To(Succeed())
			nc = resolve(nc)
			expectFailed(nc, "a NetworkClass with a secondary_k8s_manager needs the osac.openshift.io/vm-cluster annotation: "+
				"it names the hub whose credential runs that manager's tasks")

			nc.Annotations = map[string]string{vmClusterAnnotation: "hub"}
			Expect(k8sClient.Update(ctx, nc)).To(Succeed())
			nc = resolve(nc)
			Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
			Expect(nc.Status.NetworkManagers.SecondaryKubernetes.Cluster).To(Equal("hub"))
		})

		DescribeTable("rejects a change of secondaryK8sManager",
			func(from, to string) {
				nc := newClassWithSecondary("cudn_evpn", from)
				nc.Spec.SecondaryK8sManager = to
				Expect(k8sClient.Update(ctx, nc)).To(MatchError(ContainSubstring("secondaryK8sManager is immutable")))
			},
			Entry("setting it", "", "openperouter_evpn"),
			Entry("changing it", "openperouter_evpn", "other"),
			Entry("removing it", "openperouter_evpn", ""),
		)

		It("treats an empty secondaryK8sManager as absent, so a typed update that drops it is accepted", func() {
			nc := newClassWithSecondary("cudn_evpn", "")
			Expect(k8sClient.Patch(ctx, nc, client.RawPatch(types.MergePatchType,
				[]byte(`{"spec":{"secondaryK8sManager":""}}`)))).To(Succeed())
			nc.Labels["example.com/changed"] = "true"
			Expect(k8sClient.Update(ctx, nc)).To(Succeed())
		})
	})

	Describe("standalone Kubernetes Manager (OSAC-7848)", func() {
		standaloneRegistration := func(data map[string]string) *corev1.ConfigMap {
			base := map[string]string{
				"name": "k8s_only", "ansible_role": "osac.templates.k8s_only",
				"fabric_manager_required": "false", "egress_guard_required": "true",
			}
			for k, v := range data {
				base[k] = v
			}
			for k, v := range base {
				if v == "<delete>" {
					delete(base, k)
				}
			}
			return registration("k8s-only", networkmanager.LabelK8sManager, base)
		}
		newStandaloneClass := func() *v1alpha1.NetworkClass {
			nc := &v1alpha1.NetworkClass{
				ObjectMeta: metav1.ObjectMeta{Name: "standalone", Namespace: namespace,
					Labels:      map[string]string{osacNetworkClassIDLabel: "nc-1"},
					Annotations: map[string]string{vmClusterAnnotation: "hub"}},
				Spec: v1alpha1.NetworkClassSpec{
					K8sManager:  "k8s_only",
					Defaults:    v1alpha1.NetworkClassDefaults{VirtualNetworkIPv4CIDR: "10.0.0.0/16", SubnetIPv4CIDR: "10.0.1.0/24"},
					AddressPlan: v1alpha1.SubnetAddressPlan{Overlay: 16, Fabric: 0, LBVIP: 0},
					ExternalIPProtocolPorts: []v1alpha1.NetworkClassExternalIPProtocolPort{
						{Protocol: "TCP", Port: 22},
					},
				},
			}
			Expect(k8sClient.Create(ctx, nc)).To(Succeed())
			return nc
		}

		It("records only the Kubernetes Manager and its hub, and omits the network type", func() {
			Expect(k8sClient.Create(ctx, standaloneRegistration(nil))).To(Succeed())
			nc := resolve(newStandaloneClass())
			Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
			Expect(nc.Status.NetworkManagers.Fabric).To(BeNil())
			Expect(nc.Status.NetworkManagers.Kubernetes).To(Equal(&v1alpha1.NetworkManagerRef{
				Name: "k8s_only", AnsibleRole: "osac.templates.k8s_only", Cluster: "hub"}))
			Expect(nc.Status.NetworkType).To(BeEmpty())
			Expect(nc.Status.EgressGuardRequired).To(Equal(ptr.To(true)))

			// The zero-value network type is omitted from the serialized status, so a
			// client never sees an empty value it could mistake for a resolution.
			data, err := json.Marshal(nc)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).NotTo(ContainSubstring(`"networkType"`))
			Expect(string(data)).To(ContainSubstring(`"egressGuardRequired":true`))
		})

		It("fails a standalone class without its hub annotation and resolves once it is set", func() {
			Expect(k8sClient.Create(ctx, standaloneRegistration(nil))).To(Succeed())
			nc := newStandaloneClass()
			nc.Annotations = nil
			Expect(k8sClient.Update(ctx, nc)).To(Succeed())
			nc = resolve(nc)
			ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Reason).To(Equal(v1alpha1.ReasonFailed))
			Expect(ready.Message).To(ContainSubstring(vmClusterAnnotation))
			Expect(nc.Status.NetworkManagers).To(BeNil())
			Expect(nc.Status.EgressGuardRequired).To(BeNil())

			// The hub reaches the resource as an annotation only, so supplying it
			// resolves the same class without touching its spec.
			nc.Annotations = map[string]string{vmClusterAnnotation: "hub"}
			Expect(k8sClient.Update(ctx, nc)).To(Succeed())
			nc = resolve(nc)
			Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
			Expect(nc.Status.NetworkManagers.Kubernetes.Cluster).To(Equal("hub"))
		})

		It("fails a standalone class that selects a secondary Kubernetes Manager", func() {
			Expect(k8sClient.Create(ctx, standaloneRegistration(nil))).To(Succeed())
			Expect(k8sClient.Create(ctx, secondaryRegistration(nil))).To(Succeed())
			nc := &v1alpha1.NetworkClass{
				ObjectMeta: metav1.ObjectMeta{Name: "standalone", Namespace: namespace,
					Annotations: map[string]string{vmClusterAnnotation: "hub"}},
				Spec: v1alpha1.NetworkClassSpec{
					K8sManager: "k8s_only", SecondaryK8sManager: "openperouter_evpn",
					Defaults:                v1alpha1.NetworkClassDefaults{VirtualNetworkIPv4CIDR: "10.0.0.0/16", SubnetIPv4CIDR: "10.0.1.0/24"},
					AddressPlan:             v1alpha1.SubnetAddressPlan{Overlay: 16},
					ExternalIPProtocolPorts: []v1alpha1.NetworkClassExternalIPProtocolPort{{Protocol: "TCP", Port: 22}},
				},
			}
			Expect(k8sClient.Create(ctx, nc)).To(Succeed())
			expectFailed(resolve(nc),
				`secondary_k8s_manager "openperouter_evpn" needs a fabric_manager, and the NetworkClass selects none`)
		})

		It("defaults the guard requirement to false", func() {
			Expect(k8sClient.Create(ctx, standaloneRegistration(map[string]string{"egress_guard_required": "<delete>"}))).To(Succeed())
			nc := resolve(newStandaloneClass())
			Expect(meta.IsStatusConditionTrue(nc.Status.Conditions, v1alpha1.NetworkConditionReady)).To(BeTrue())
			Expect(nc.Status.EgressGuardRequired).To(Equal(ptr.To(false)))
		})

		It("fails a registration that does not permit standalone operation", func() {
			Expect(k8sClient.Create(ctx, standaloneRegistration(map[string]string{"fabric_manager_required": "<delete>"}))).To(Succeed())
			nc := resolve(newStandaloneClass())
			ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Reason).To(Equal(v1alpha1.ReasonFailed))
			Expect(ready.Message).To(ContainSubstring("fabric_manager_required: false"))
			Expect(nc.Status.NetworkManagers).To(BeNil())
			Expect(nc.Status.EgressGuardRequired).To(BeNil())
		})

		It("rejects a standalone class without an ExternalIP protocol and port pair", func() {
			Expect(k8sClient.Create(ctx, standaloneRegistration(nil))).To(Succeed())
			nc := &v1alpha1.NetworkClass{
				ObjectMeta: metav1.ObjectMeta{Name: "no-pairs", Namespace: namespace,
					Labels: map[string]string{osacNetworkClassIDLabel: "nc-1"}},
				Spec: v1alpha1.NetworkClassSpec{
					K8sManager:  "k8s_only",
					Defaults:    v1alpha1.NetworkClassDefaults{VirtualNetworkIPv4CIDR: "10.0.0.0/16", SubnetIPv4CIDR: "10.0.1.0/24"},
					AddressPlan: v1alpha1.SubnetAddressPlan{Overlay: 16, Fabric: 0, LBVIP: 0},
				},
			}
			err := k8sClient.Create(ctx, nc)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("externalIPProtocolPorts is required when fabricManager is empty"))
		})

		It("fails when the Kubernetes Manager registration is missing", func() {
			nc := resolve(newStandaloneClass())
			ready := meta.FindStatusCondition(nc.Status.Conditions, v1alpha1.NetworkConditionReady)
			Expect(ready.Message).To(ContainSubstring(`kubernetes manager "k8s_only" matches no ConfigMap`))
		})
	})
})

var _ = Describe("NetworkClass registration events", func() {
	p := registrationChanged()
	labelled := func(labels map[string]string) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cm", Labels: labels}}
	}
	fabric := map[string]string{networkmanager.LabelFabricManager: "true"}

	It("reacts to creating or deleting a registration", func() {
		Expect(p.Create(event.TypedCreateEvent[*corev1.ConfigMap]{Object: labelled(fabric)})).To(BeTrue())
		Expect(p.Delete(event.TypedDeleteEvent[*corev1.ConfigMap]{Object: labelled(fabric)})).To(BeTrue())
		Expect(p.Create(event.TypedCreateEvent[*corev1.ConfigMap]{Object: labelled(nil)})).To(BeFalse())
	})

	It("reacts to adding or removing a manager-type label only", func() {
		Expect(p.Update(event.TypedUpdateEvent[*corev1.ConfigMap]{ObjectOld: labelled(nil), ObjectNew: labelled(fabric)})).To(BeTrue())
		Expect(p.Update(event.TypedUpdateEvent[*corev1.ConfigMap]{ObjectOld: labelled(fabric), ObjectNew: labelled(nil)})).To(BeTrue())
		changed := labelled(fabric)
		changed.Data = map[string]string{"description": "x"}
		Expect(p.Update(event.TypedUpdateEvent[*corev1.ConfigMap]{ObjectOld: labelled(fabric), ObjectNew: changed})).To(BeFalse())
	})
})

var _ = Describe("NetworkClass feedback", func() {
	It("maps the resolution to the record", func() {
		nc := &v1alpha1.NetworkClass{}
		remote := privatev1.NetworkClass_builder{Status: &privatev1.NetworkClassStatus{}}.Build()
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().GetState()).To(Equal(privatev1.NetworkClassState_NETWORK_CLASS_STATE_PENDING))

		meta.SetStatusCondition(&nc.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: "Failed", Message: "no registration"})
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().GetState()).To(Equal(privatev1.NetworkClassState_NETWORK_CLASS_STATE_FAILED))
		Expect(remote.GetStatus().GetMessage()).To(Equal("no registration"))

		meta.SetStatusCondition(&nc.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Succeeded"})
		nc.Status.NetworkManagers = &v1alpha1.NetworkManagers{
			Fabric:     &v1alpha1.NetworkManagerRef{Name: "f", AnsibleRole: "a.b.f"},
			Kubernetes: &v1alpha1.NetworkManagerRef{Name: "k", AnsibleRole: "osac.b.k"},
		}
		nc.Status.NetworkType = v1alpha1.NetworkTypeEVPN
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().GetState()).To(Equal(privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY))
		Expect(remote.GetStatus().HasMessage()).To(BeFalse())
		Expect(remote.GetStatus().GetNetworkManagers().GetKubernetes().GetAnsibleRole()).To(Equal("osac.b.k"))
		Expect(remote.GetStatus().GetNetworkType()).To(Equal("evpn"))
		Expect(remote.GetStatus().HasSecurityGroupIcmp()).To(BeFalse())

		nc.Status.SecurityGroupICMP = ptr.To(true)
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().GetSecurityGroupIcmp()).To(BeTrue())

		nc.Status.SecurityGroupICMP = ptr.To(false)
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().HasSecurityGroupIcmp()).To(BeTrue())
		Expect(remote.GetStatus().GetSecurityGroupIcmp()).To(BeFalse())

		nc.Status.SecurityGroupICMP = nil
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().HasSecurityGroupIcmp()).To(BeFalse())

		nc.Status.SecurityGroupPhysicalNoop = ptr.To(true)
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().HasSecurityGroupPhysicalNoop()).To(BeTrue())
		Expect(remote.GetStatus().GetSecurityGroupPhysicalNoop()).To(BeTrue())

		nc.Status.SecurityGroupPhysicalNoop = ptr.To(false)
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().HasSecurityGroupPhysicalNoop()).To(BeTrue())
		Expect(remote.GetStatus().GetSecurityGroupPhysicalNoop()).To(BeFalse())

		nc.Status.SecurityGroupPhysicalNoop = nil
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().HasSecurityGroupPhysicalNoop()).To(BeFalse())
	})

	It("maps the secondary Kubernetes Manager", func() {
		nc := &v1alpha1.NetworkClass{}
		remote := privatev1.NetworkClass_builder{Status: &privatev1.NetworkClassStatus{}}.Build()
		nc.Status.NetworkManagers = &v1alpha1.NetworkManagers{
			Fabric:     &v1alpha1.NetworkManagerRef{Name: "f", AnsibleRole: "a.b.f"},
			Kubernetes: &v1alpha1.NetworkManagerRef{Name: "k", AnsibleRole: "osac.b.k"},
		}
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().GetNetworkManagers().HasSecondaryKubernetes()).To(BeFalse())

		nc.Status.NetworkManagers.SecondaryKubernetes = &v1alpha1.NetworkManagerRef{Name: "s", AnsibleRole: "osac.b.s", Cluster: "hub"}
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		managers := remote.GetStatus().GetNetworkManagers()
		Expect(managers.GetKubernetes().GetName()).To(Equal("k"))
		Expect(managers.GetSecondaryKubernetes().GetName()).To(Equal("s"))
		Expect(managers.GetSecondaryKubernetes().GetCluster()).To(Equal("hub"))
		Expect(managers.GetSecondaryKubernetes().GetAnsibleRole()).To(Equal("osac.b.s"))
	})

	It("maps a standalone resolution without a Fabric Manager", func() {
		nc := &v1alpha1.NetworkClass{}
		remote := privatev1.NetworkClass_builder{Status: &privatev1.NetworkClassStatus{}}.Build()
		meta.SetStatusCondition(&nc.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Succeeded"})
		nc.Status.NetworkManagers = &v1alpha1.NetworkManagers{
			Kubernetes: &v1alpha1.NetworkManagerRef{
				Name: "k8s_only", AnsibleRole: "osac.templates.k8s_only", Cluster: "hub"},
		}
		nc.Status.EgressGuardRequired = ptr.To(true)
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().GetState()).To(Equal(privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY))
		Expect(remote.GetStatus().GetNetworkManagers().HasFabric()).To(BeFalse())
		Expect(remote.GetStatus().GetNetworkManagers().GetKubernetes().GetCluster()).To(Equal("hub"))
		Expect(remote.GetStatus().GetNetworkType()).To(BeEmpty())
		Expect(remote.GetStatus().GetEgressGuardRequired()).To(BeTrue())

		nc.Status.EgressGuardRequired = nil
		Expect(syncNetworkClass(ctx, nc, remote)).To(Succeed())
		Expect(remote.GetStatus().HasEgressGuardRequired()).To(BeFalse())
	})
})

var _ = Describe("Networking feedback state (provisional)", func() {
	It("maps the Ready condition", func() {
		vn := &v1alpha1.VirtualNetwork{}
		state, _ := networkFeedback(vn, vn.Status.Conditions)
		Expect(state).To(Equal(networkFeedbackPending))
		meta.SetStatusCondition(&vn.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonProvisioningDisabled, Message: "m"})
		state, message := networkFeedback(vn, vn.Status.Conditions)
		Expect(state).To(Equal(networkFeedbackReady))
		Expect(message).To(Equal("m"))
		meta.SetStatusCondition(&vn.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonFailed})
		state, _ = networkFeedback(vn, vn.Status.Conditions)
		Expect(state).To(Equal(networkFeedbackFailed))
		now := metav1.Now()
		vn.DeletionTimestamp = &now
		state, _ = networkFeedback(vn, vn.Status.Conditions)
		Expect(state).To(Equal(networkFeedbackDeleting))
	})
})

var _ = Describe("NetworkClass externalIPProtocolPorts", func() {
	var namespace string

	newClass := func() *v1alpha1.NetworkClass {
		return &v1alpha1.NetworkClass{
			ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: namespace},
			Spec: v1alpha1.NetworkClassSpec{
				FabricManager: "acme_fabric",
				Defaults: v1alpha1.NetworkClassDefaults{
					VirtualNetworkIPv4CIDR: "10.0.0.0/16",
					SubnetIPv4CIDR:         "10.0.1.0/24",
				},
				AddressPlan: v1alpha1.SubnetAddressPlan{Overlay: 8, Fabric: 4, LBVIP: 4},
				ExternalIPProtocolPorts: []v1alpha1.NetworkClassExternalIPProtocolPort{
					{Protocol: "TCP", Port: 22},
				},
			},
		}
	}

	BeforeEach(func() {
		namespace = crdTestName("ncports")
		Expect(k8sClient.Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
		})).To(Succeed())
	})

	It("stores the protocol and port pairs", func() {
		nc := newClass()
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())
		stored := &v1alpha1.NetworkClass{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
		Expect(stored.Spec.ExternalIPProtocolPorts).To(Equal(nc.Spec.ExternalIPProtocolPorts))
	})

	It("rejects changing the protocol and port pairs", func() {
		nc := newClass()
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())
		stored := &v1alpha1.NetworkClass{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
		stored.Spec.ExternalIPProtocolPorts = append(stored.Spec.ExternalIPProtocolPorts,
			v1alpha1.NetworkClassExternalIPProtocolPort{Protocol: "UDP", Port: 53})
		err := k8sClient.Update(ctx, stored)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("externalIPProtocolPorts is immutable"))
	})

	It("rejects removing the protocol and port pairs", func() {
		// The field-level transition rule alone is skipped when a field is
		// added or removed, so clearing the list must still be rejected: otherwise
		// a second update could install a different list.
		nc := newClass()
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())
		stored := &v1alpha1.NetworkClass{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(nc), stored)).To(Succeed())
		stored.Spec.ExternalIPProtocolPorts = nil
		err := k8sClient.Update(ctx, stored)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("externalIPProtocolPorts is immutable"))
	})

	It("rejects repeated protocol and port pairs", func() {
		nc := newClass()
		nc.Spec.ExternalIPProtocolPorts = append(nc.Spec.ExternalIPProtocolPorts,
			v1alpha1.NetworkClassExternalIPProtocolPort{Protocol: "TCP", Port: 22})
		err := k8sClient.Create(ctx, nc)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("must not repeat a protocol and port pair"))
	})

	It("allows one port on both protocols", func() {
		nc := newClass()
		nc.Spec.ExternalIPProtocolPorts = append(nc.Spec.ExternalIPProtocolPorts,
			v1alpha1.NetworkClassExternalIPProtocolPort{Protocol: "UDP", Port: 22})
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())
	})

	It("rejects an unsupported protocol", func() {
		nc := newClass()
		nc.Spec.ExternalIPProtocolPorts[0].Protocol = "SCTP"
		err := k8sClient.Create(ctx, nc)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("protocol"))
	})

	It("rejects a port outside the valid range", func() {
		nc := newClass()
		nc.Spec.ExternalIPProtocolPorts[0].Port = 65536
		err := k8sClient.Create(ctx, nc)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("port"))
	})
})
