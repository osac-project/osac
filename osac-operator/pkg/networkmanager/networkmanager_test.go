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

package networkmanager_test

import (
	"context"
	"maps"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/pkg/networkmanager"
)

const ns = "osac-operator"

func registration(cmName string, label string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		Name: cmName, Namespace: ns, Labels: map[string]string{label: "true"},
		Immutable: new(true),
		Data:      data,
	}
}

func fabric(data map[string]string) *corev1.ConfigMap {
	base := map[string]string{"name": "acme_fabric", "ansible_role": "acme.network.fabric", "network_types": "evpn"}
	maps.Copy(base, data)
	for k, v := range base {
		if v == "<delete>" {
			delete(base, k)
		}
	}
	return registration("network-manager-acme-fabric", networkmanager.LabelFabricManager, base)
}

func k8s(data map[string]string) *corev1.ConfigMap {
	base := map[string]string{"name": "cudn_evpn", "ansible_role": "osac.service.cudn_evpn", "network_type": "evpn"}
	maps.Copy(base, data)
	for k, v := range base {
		if v == "<delete>" {
			delete(base, k)
		}
	}
	return registration("network-manager-cudn-evpn", networkmanager.LabelK8sManager, base)
}

// secondary is a Kubernetes Manager registration that can build only the secondary interface role.
func secondary(data map[string]string) *corev1.ConfigMap {
	base := map[string]string{
		"name": "openperouter_evpn", "ansible_role": "osac.templates.openperouter_evpn",
		"network_type": "evpn", "interface_roles": "secondary",
	}
	maps.Copy(base, data)
	for k, v := range base {
		if v == "<delete>" {
			delete(base, k)
		}
	}
	return registration("network-manager-openperouter-evpn", networkmanager.LabelK8sManager, base)
}

func resolveSelection(sel networkmanager.Selection, objs ...client.Object) (*networkmanager.Resolution, error) {
	scheme := runtime.NewScheme()
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	d, err := networkmanager.NewDiscovery(c, ns)
	Expect(err).NotTo(HaveOccurred())
	return d.Resolve(context.Background(), sel)
}

func resolve(eastWest bool, k8sName string, objs ...client.Object) (*networkmanager.Resolution, error) {
	return resolveSelection(networkmanager.Selection{
		FabricManager: "acme_fabric", K8sManager: k8sName, EastWestEthernet: eastWest,
	}, objs...)
}

// standalone resolves a NetworkClass that selects no Fabric Manager.
func standalone(k8sName string, objs ...client.Object) (*networkmanager.Resolution, error) {
	return resolveSelection(networkmanager.Selection{K8sManager: k8sName}, objs...)
}

// standaloneK8s is a Kubernetes Manager registration that permits standalone
// operation: it needs no Fabric Manager and omits the network type.
func standaloneK8s(data map[string]string) *corev1.ConfigMap {
	base := map[string]string{
		"name": "k8s_only", "ansible_role": "osac.templates.k8s_only", "network_type": "<delete>",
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
	return registration("network-manager-k8s-only", networkmanager.LabelK8sManager, base)
}

var _ = Describe("Resolve (TC-REG-01)", func() {
	It("resolves a valid Fabric and Kubernetes Manager and records the network type", func() {
		res, err := resolve(false, "cudn_evpn", fabric(nil), k8s(nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Fabric.Name).To(Equal("acme_fabric"))
		Expect(res.Fabric.AnsibleRole).To(Equal("acme.network.fabric"))
		Expect(res.Kubernetes.AnsibleRole).To(Equal("osac.service.cudn_evpn"))
		Expect(res.NetworkType).To(Equal("evpn"))
	})

	It("leaves the network type empty without a Kubernetes Manager", func() {
		res, err := resolve(false, "", fabric(map[string]string{"network_types": "<delete>"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Kubernetes).To(BeNil())
		Expect(res.NetworkType).To(BeEmpty())
	})

	It("accepts a key with an empty value as absent", func() {
		res, err := resolve(false, "", fabric(map[string]string{"capabilities": "", "description": ""}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Fabric.Capabilities).To(BeEmpty())
	})

	It("accepts eastWestEthernet when east-west is enabled", func() {
		_, err := resolve(true, "", fabric(map[string]string{"capabilities": "eastWestEthernet"}))
		Expect(err).NotTo(HaveOccurred())
	})

	It("accepts security_group_icmp on a Fabric and a Kubernetes Manager", func() {
		res, err := resolve(false, "cudn_evpn",
			fabric(map[string]string{"capabilities": "eastWestEthernet,security_group_icmp"}),
			k8s(map[string]string{"capabilities": "security_group_icmp"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Fabric.HasCapability(networkmanager.CapabilitySecurityGroupICMP)).To(BeTrue())
		Expect(res.Kubernetes.HasCapability(networkmanager.CapabilitySecurityGroupICMP)).To(BeTrue())
	})

	It("accepts security_group_physical_noop on a Fabric Manager", func() {
		res, err := resolve(false, "", fabric(map[string]string{
			"capabilities": "eastWestEthernet,security_group_icmp,security_group_physical_noop",
		}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Fabric.HasCapability(networkmanager.CapabilitySecurityGroupPhysicalNoop)).To(BeTrue())
	})

	DescribeTable("SecurityGroupICMP",
		func(k8sName string, want bool, objs ...client.Object) {
			res, err := resolve(false, k8sName, objs...)
			Expect(err).NotTo(HaveOccurred())
			Expect(res.SecurityGroupICMP()).To(Equal(want))
		},
		Entry("Fabric alone declares it", "", true,
			fabric(map[string]string{"capabilities": "security_group_icmp"})),
		Entry("Fabric alone without it", "", false, fabric(nil)),
		Entry("both declare it", "cudn_evpn", true,
			fabric(map[string]string{"capabilities": "security_group_icmp"}),
			k8s(map[string]string{"capabilities": "security_group_icmp"})),
		Entry("only the Fabric Manager declares it", "cudn_evpn", false,
			fabric(map[string]string{"capabilities": "security_group_icmp"}), k8s(nil)),
		Entry("only the Kubernetes Manager declares it", "cudn_evpn", false,
			fabric(nil), k8s(map[string]string{"capabilities": "security_group_icmp"})),
	)

	DescribeTable("SecurityGroupPhysicalNoop",
		func(k8sName string, want bool, objs ...client.Object) {
			res, err := resolve(false, k8sName, objs...)
			Expect(err).NotTo(HaveOccurred())
			Expect(res.SecurityGroupPhysicalNoop()).To(Equal(want))
		},
		Entry("Fabric declares it", "", true,
			fabric(map[string]string{"capabilities": "security_group_physical_noop"})),
		Entry("Fabric does not declare it", "", false, fabric(nil)),
	)

	It("rejects a malformed name", func() {
		cm := &corev1.ConfigMap{Name: "n", Namespace: ns,
			Immutable: new(true), Data: map[string]string{"name": "Acme-Fabric", "ansible_role": "a.b.c"}}
		_, err := networkmanager.ParseConfigMap(cm, networkmanager.FabricManager)
		Expect(err).To(MatchError(`ConfigMap osac-operator/n: name "Acme-Fabric" must start with a lowercase letter and use only lowercase letters, digits, and underscores`))
	})

	It("ignores a bad unrelated registration", func() {
		other := registration("other", networkmanager.LabelFabricManager, map[string]string{"name": "Bad Name", "typo": "x"})
		_, err := resolve(false, "", fabric(nil), other)
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("fails with the reason",
		func(k8sName string, eastWest bool, message string, objs ...client.Object) {
			_, err := resolve(eastWest, k8sName, objs...)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(Equal(message))
		},
		Entry("no Fabric registration", "", false,
			`fabric manager "acme_fabric" matches no ConfigMap labelled osac.openshift.io/network-fabric-manager`),
		Entry("a Fabric name registered only as a Kubernetes Manager", "", false,
			`fabric manager "acme_fabric" matches no ConfigMap labelled osac.openshift.io/network-fabric-manager`,
			registration("x", networkmanager.LabelK8sManager, map[string]string{"name": "acme_fabric"})),
		Entry("two matching registrations", "", false,
			`fabric manager "acme_fabric" matches more than one ConfigMap: a, b`,
			registration("a", networkmanager.LabelFabricManager, map[string]string{"name": "acme_fabric"}),
			registration("b", networkmanager.LabelFabricManager, map[string]string{"name": "acme_fabric"})),
		Entry("both manager-type labels", "", false,
			`ConfigMap osac-operator/both carries both manager-type labels`,
			&corev1.ConfigMap{Name: "both", Namespace: ns, Labels: map[string]string{
				networkmanager.LabelFabricManager: "true", networkmanager.LabelK8sManager: "true"},
				Immutable: new(true), Data: map[string]string{"name": "acme_fabric", "ansible_role": "a.b.c"}}),
		Entry("not immutable", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric must set immutable: true`,
			func() client.Object { cm := fabric(nil); cm.Immutable = nil; return cm }()),
		Entry("immutable false", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric must set immutable: true`,
			func() client.Object { cm := fabric(nil); cm.Immutable = new(false); return cm }()),
		Entry("missing ansible_role", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: ansible_role "" is not a fully qualified role name <namespace>.<collection>.<role>`,
			fabric(map[string]string{"ansible_role": "<delete>"})),
		Entry("malformed ansible_role", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: ansible_role "acme.fabric" is not a fully qualified role name <namespace>.<collection>.<role>`,
			fabric(map[string]string{"ansible_role": "acme.fabric"})),
		Entry("unknown capability", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: unknown capability "ipv4"`,
			fabric(map[string]string{"capabilities": "ipv4"})),
		Entry("repeated capability", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: capabilities has an empty or repeated value "eastWestEthernet"`,
			fabric(map[string]string{"capabilities": "eastWestEthernet,eastWestEthernet"})),
		Entry("empty list entry", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: network_types has an empty or repeated value ""`,
			fabric(map[string]string{"network_types": "evpn,"})),
		Entry("space in a list", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: unknown network type " evpn"`,
			fabric(map[string]string{"network_types": "evpn, evpn"})),
		Entry("unknown network type", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: unknown network type "vlan"`,
			fabric(map[string]string{"network_types": "vlan"})),
		Entry("typo networkTypes", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: unknown data key "networkTypes" for a fabric manager registration`,
			fabric(map[string]string{"networkTypes": "evpn"})),
		Entry("network_type on a Fabric Manager", "", false,
			`ConfigMap osac-operator/network-manager-acme-fabric: unknown data key "network_type" for a fabric manager registration`,
			fabric(map[string]string{"network_type": "evpn"})),
		Entry("capabilities on a Kubernetes Manager", "cudn_evpn", false,
			`ConfigMap osac-operator/network-manager-cudn-evpn: unknown capability "eastWestEthernet"`,
			fabric(nil), k8s(map[string]string{"capabilities": "eastWestEthernet"})),
		Entry("physical noop on a Kubernetes Manager", "cudn_evpn", false,
			`ConfigMap osac-operator/network-manager-cudn-evpn: unknown capability "security_group_physical_noop"`,
			fabric(nil), k8s(map[string]string{"capabilities": "security_group_physical_noop"})),
		Entry("no Kubernetes registration", "cudn_evpn", false,
			`kubernetes manager "cudn_evpn" matches no ConfigMap labelled osac.openshift.io/network-k8s-manager`,
			fabric(nil)),
		Entry("Kubernetes Manager without network_type", "cudn_evpn", false,
			`Kubernetes Manager "cudn_evpn" has no network_type to pair with Fabric Manager "acme_fabric"`,
			fabric(nil), k8s(map[string]string{"network_type": ""})),
		Entry("Kubernetes Manager with an unknown network_type", "cudn_evpn", false,
			`ConfigMap osac-operator/network-manager-cudn-evpn: unknown network type "vlan"`,
			fabric(nil), k8s(map[string]string{"network_type": "vlan"})),
		Entry("Kubernetes Manager outside osac.*", "cudn_evpn", false,
			`Kubernetes Manager "cudn_evpn": ansible_role "acme.network.k8s" must be in an osac.* collection`,
			fabric(nil), k8s(map[string]string{"ansible_role": "acme.network.k8s"})),
		Entry("network type the Fabric Manager does not declare", "cudn_evpn", false,
			`Kubernetes Manager "cudn_evpn" network type "evpn" is not in the network_types of Fabric Manager "acme_fabric"`,
			fabric(map[string]string{"network_types": ""}), k8s(nil)),
		Entry("east-west without the capability", "", true,
			`east-west Ethernet is enabled but Fabric Manager "acme_fabric" does not declare eastWestEthernet`,
			fabric(nil)),
	)
})

var _ = Describe("Resolve a standalone Kubernetes Manager (OSAC-7848)", func() {
	It("resolves the Kubernetes Manager alone and records its guard requirement", func() {
		res, err := standalone("k8s_only", standaloneK8s(nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Fabric).To(BeNil())
		Expect(res.Kubernetes.Name).To(Equal("k8s_only"))
		Expect(res.Kubernetes.AnsibleRole).To(Equal("osac.templates.k8s_only"))
		Expect(res.Kubernetes.FabricManagerRequired).To(BeFalse())
		Expect(res.Kubernetes.EgressGuardRequired).To(BeTrue())
		Expect(res.NetworkType).To(BeEmpty())
	})

	It("publishes no network type even when the registration declares one", func() {
		// The network type is the pairing with a Fabric Manager: without one it
		// describes nothing the class can use.
		res, err := standalone("k8s_only", standaloneK8s(map[string]string{"network_type": "evpn"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Kubernetes.NetworkType).To(Equal("evpn"))
		Expect(res.NetworkType).To(BeEmpty())
	})

	It("defaults the guard requirement to false", func() {
		res, err := standalone("k8s_only", standaloneK8s(map[string]string{"egress_guard_required": "<delete>"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Kubernetes.EgressGuardRequired).To(BeFalse())
	})

	It("derives SecurityGroup ICMP support without a Fabric Manager", func() {
		res, err := standalone("k8s_only", standaloneK8s(map[string]string{"capabilities": "security_group_icmp"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.SecurityGroupICMP()).To(BeTrue())
		res, err = standalone("k8s_only", standaloneK8s(nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.SecurityGroupICMP()).To(BeFalse())
	})

	DescribeTable("fails with the reason",
		func(k8sName string, message string, objs ...client.Object) {
			_, err := standalone(k8sName, objs...)
			Expect(err).To(MatchError(message))
		},
		Entry("no manager at all", "", `a NetworkClass needs a Fabric Manager or a Kubernetes Manager`),
		Entry("fabric_manager_required defaults to true", "k8s_only",
			`Kubernetes Manager "k8s_only" requires a Fabric Manager but the NetworkClass has none; its registration must set fabric_manager_required: false to run without one`,
			standaloneK8s(map[string]string{"fabric_manager_required": "<delete>"})),
		Entry("fabric_manager_required set to true", "k8s_only",
			`Kubernetes Manager "k8s_only" requires a Fabric Manager but the NetworkClass has none; its registration must set fabric_manager_required: false to run without one`,
			standaloneK8s(map[string]string{"fabric_manager_required": "true"})),
		Entry("fabric_manager_required is not a boolean", "k8s_only",
			`ConfigMap osac-operator/network-manager-k8s-only: fabric_manager_required "nope" is not true or false`,
			standaloneK8s(map[string]string{"fabric_manager_required": "nope"})),
		Entry("egress_guard_required is not a boolean", "k8s_only",
			`ConfigMap osac-operator/network-manager-k8s-only: egress_guard_required "yes" is not true or false`,
			standaloneK8s(map[string]string{"egress_guard_required": "yes"})),
		Entry("no Kubernetes registration", "k8s_only",
			`kubernetes manager "k8s_only" matches no ConfigMap labelled osac.openshift.io/network-k8s-manager`),
	)

	It("rejects east-west Ethernet without a Fabric Manager", func() {
		_, err := resolveSelection(networkmanager.Selection{K8sManager: "k8s_only", EastWestEthernet: true}, standaloneK8s(nil))
		Expect(err).To(MatchError(`east-west Ethernet needs a Fabric Manager, and the NetworkClass selects none`))
	})

	It("rejects the standalone properties on a Fabric Manager registration", func() {
		cm := fabric(map[string]string{"fabric_manager_required": "false"})
		_, err := networkmanager.ParseConfigMap(cm, networkmanager.FabricManager)
		Expect(err).To(MatchError(`ConfigMap osac-operator/network-manager-acme-fabric: unknown data key "fabric_manager_required" for a fabric manager registration`))
	})
})

var _ = Describe("Interface roles of a Kubernetes Manager registration", func() {
	DescribeTable("parses interface_roles",
		func(value string, want []string) {
			m, err := networkmanager.ParseConfigMap(k8s(map[string]string{"interface_roles": value}), networkmanager.KubernetesManager)
			Expect(err).NotTo(HaveOccurred())
			Expect(m.InterfaceRoles).To(Equal(want))
		},
		Entry("absent", "<delete>", []string{"primary"}),
		Entry("empty, which counts as absent", "", []string{"primary"}),
		Entry("primary", "primary", []string{"primary"}),
		Entry("secondary", "secondary", []string{"secondary"}),
		Entry("both", "primary,secondary", []string{"primary", "secondary"}),
	)

	DescribeTable("rejects a bad key or value",
		func(data map[string]string, message string) {
			_, err := networkmanager.ParseConfigMap(k8s(data), networkmanager.KubernetesManager)
			Expect(err).To(MatchError("ConfigMap osac-operator/network-manager-cudn-evpn: " + message))
		},
		Entry("unknown role", map[string]string{"interface_roles": "extra"}, `unknown interface role "extra"`),
		Entry("repeated role", map[string]string{"interface_roles": "primary,primary"},
			`interface_roles has an empty or repeated value "primary"`),
		Entry("empty list entry", map[string]string{"interface_roles": "primary,"},
			`interface_roles has an empty or repeated value ""`),
		Entry("vm_gateway", map[string]string{"vm_gateway": "fabric"},
			`unknown data key "vm_gateway" for a kubernetes manager registration`),
		Entry("vm_dhcp", map[string]string{"vm_dhcp": "fabric"},
			`unknown data key "vm_dhcp" for a kubernetes manager registration`),
	)

	It("rejects interface_roles on a Fabric Manager registration", func() {
		_, err := networkmanager.ParseConfigMap(fabric(map[string]string{"interface_roles": "primary"}), networkmanager.FabricManager)
		Expect(err).To(MatchError(`ConfigMap osac-operator/network-manager-acme-fabric: unknown data key "interface_roles" for a fabric manager registration`))
	})
})

var _ = Describe("Resolve a secondary Kubernetes Manager (TC-REG-01)", func() {
	all := networkmanager.Selection{
		FabricManager: "acme_fabric", K8sManager: "cudn_evpn", SecondaryK8sManager: "openperouter_evpn",
	}

	It("resolves one Kubernetes Manager per interface role", func() {
		res, err := resolveSelection(all, fabric(nil), k8s(nil), secondary(nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Kubernetes.Name).To(Equal("cudn_evpn"))
		Expect(res.SecondaryKubernetes.Name).To(Equal("openperouter_evpn"))
		Expect(res.SecondaryKubernetes.AnsibleRole).To(Equal("osac.templates.openperouter_evpn"))
		Expect(res.NetworkType).To(Equal("evpn"))
	})

	It("resolves no secondary manager when none is selected", func() {
		res, err := resolve(false, "cudn_evpn", fabric(nil), k8s(nil), secondary(nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.SecondaryKubernetes).To(BeNil())
	})

	It("accepts one registration that lists both roles for both selections", func() {
		sel := all
		sel.SecondaryK8sManager = "cudn_evpn"
		res, err := resolveSelection(sel, fabric(nil), k8s(map[string]string{"interface_roles": "primary,secondary"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Kubernetes.Name).To(Equal("cudn_evpn"))
		Expect(res.SecondaryKubernetes.Name).To(Equal("cudn_evpn"))
	})

	DescribeTable("SecurityGroupICMP needs the secondary manager to declare it too",
		func(capabilities string, want bool) {
			icmp := map[string]string{"capabilities": "security_group_icmp"}
			res, err := resolveSelection(all, fabric(icmp), k8s(icmp), secondary(map[string]string{"capabilities": capabilities}))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.SecurityGroupICMP()).To(Equal(want))
		},
		Entry("declared", "security_group_icmp", true),
		Entry("not declared", "", false),
	)

	DescribeTable("fails with the reason",
		func(sel networkmanager.Selection, message string, objs ...client.Object) {
			_, err := resolveSelection(sel, objs...)
			Expect(err).To(MatchError(message))
		},
		Entry("no k8s_manager",
			networkmanager.Selection{FabricManager: "acme_fabric", SecondaryK8sManager: "openperouter_evpn"},
			`secondary_k8s_manager "openperouter_evpn" needs a k8s_manager, and the NetworkClass selects none`,
			fabric(nil), secondary(nil)),
		Entry("a standalone class",
			networkmanager.Selection{K8sManager: "k8s_only", SecondaryK8sManager: "openperouter_evpn"},
			`secondary_k8s_manager "openperouter_evpn" needs a fabric_manager, and the NetworkClass selects none`,
			standaloneK8s(nil), secondary(nil)),
		Entry("no registration", all,
			`kubernetes manager "openperouter_evpn" matches no ConfigMap labelled osac.openshift.io/network-k8s-manager`,
			fabric(nil), k8s(nil)),
		Entry("k8s_manager does not list primary", all,
			`Kubernetes Manager "cudn_evpn" does not list primary in interface_roles`,
			fabric(nil), k8s(map[string]string{"interface_roles": "secondary"}), secondary(nil)),
		Entry("secondary_k8s_manager does not list secondary", all,
			`Kubernetes Manager "openperouter_evpn" does not list secondary in interface_roles`,
			fabric(nil), k8s(nil), secondary(map[string]string{"interface_roles": "<delete>"})),
		Entry("outside osac.*", all,
			`Kubernetes Manager "openperouter_evpn": ansible_role "acme.network.k8s" must be in an osac.* collection`,
			fabric(nil), k8s(nil), secondary(map[string]string{"ansible_role": "acme.network.k8s"})),
		Entry("no network_type", all,
			`Kubernetes Manager "openperouter_evpn" has no network_type to pair with Fabric Manager "acme_fabric"`,
			fabric(nil), k8s(nil), secondary(map[string]string{"network_type": "<delete>"})),
		Entry("fabric_manager_required: false", all,
			`Kubernetes Manager "openperouter_evpn" sets fabric_manager_required: false, which a secondary_k8s_manager must not set`,
			fabric(nil), k8s(nil), secondary(map[string]string{"fabric_manager_required": "false"})),
		Entry("egress_guard_required: true", all,
			`Kubernetes Manager "openperouter_evpn" sets egress_guard_required: true, which a secondary_k8s_manager must not set`,
			fabric(nil), k8s(nil), secondary(map[string]string{"egress_guard_required": "true"})),
	)

	It("fails a primary selection of a manager that builds only the secondary role", func() {
		_, err := resolve(false, "openperouter_evpn", fabric(nil), secondary(nil))
		Expect(err).To(MatchError(`Kubernetes Manager "openperouter_evpn" does not list primary in interface_roles`))
	})
})
