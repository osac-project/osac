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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/networkmanager"
)

const managersTestNamespace = "osac-system"

// managerRegistration is a valid registration ConfigMap.
func managerRegistration(namespace, configMap, label string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: configMap, Namespace: namespace, Labels: map[string]string{label: "true"}},
		Immutable:  ptr.To(true),
		Data:       data,
	}
}

func testFabricRegistration(namespace string, capabilities string) *corev1.ConfigMap {
	return managerRegistration(namespace, "fabric", networkmanager.LabelFabricManager, map[string]string{
		"name": "acme_fabric", "ansible_role": "acme.network.fabric", "network_types": "evpn", "capabilities": capabilities})
}

func testK8sRegistration(namespace string) *corev1.ConfigMap {
	return managerRegistration(namespace, "k8s", networkmanager.LabelK8sManager, map[string]string{
		"name": "cudn_evpn", "ansible_role": "osac.templates.cudn_evpn", "network_type": "evpn"})
}

// countingReader counts the reads that reach the API server.
type countingReader struct {
	client.Reader
	reads int
}

func (c *countingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object,
	opts ...client.GetOption) error {
	c.reads++
	return c.Reader.Get(ctx, key, obj, opts...)
}

func (c *countingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	c.reads++
	return c.Reader.List(ctx, list, opts...)
}

func managersFakeClient(objects ...client.Object) client.Client {
	scheme := runtime.NewScheme()
	Expect(clientgoscheme.AddToScheme(scheme)).To(Succeed())
	Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

var _ = Describe("ManagerResolver", func() {
	enabled := ManagerSettings{ProvisioningEnabled: true, FabricManager: "acme_fabric", K8sManager: "cudn_evpn"}

	It("returns an empty resolution without reading registrations when provisioning is disabled", func() {
		r := &ManagerResolver{Reader: managersFakeClient(), Namespace: managersTestNamespace,
			Settings: ManagerSettings{FabricManager: "acme_fabric"}}
		res, err := r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(&networkmanager.Resolution{}))
		Expect(managersOf(res, "hub-a")).To(BeNil())
	})

	It("fails naming a missing registration, then resolves once it exists and caches the result", func() {
		c := managersFakeClient(testFabricRegistration(managersTestNamespace, ""))
		r := &ManagerResolver{Reader: c, Namespace: managersTestNamespace, Settings: enabled}
		_, err := r.Resolve(ctx)
		Expect(err).To(MatchError(ContainSubstring(`"cudn_evpn"`)))

		k8s := testK8sRegistration(managersTestNamespace)
		Expect(c.Create(ctx, k8s)).To(Succeed())
		r.forgetFailure()
		res, err := r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.NetworkType).To(Equal("evpn"))
		Expect(managersOf(res, "hub-a")).To(Equal(&v1alpha1.NetworkManagers{
			Fabric:     &v1alpha1.NetworkManagerRef{Name: "acme_fabric", AnsibleRole: "acme.network.fabric"},
			Kubernetes: &v1alpha1.NetworkManagerRef{Name: "cudn_evpn", AnsibleRole: "osac.templates.cudn_evpn"},
		}))

		By("deleting the registration: the cached resolution stays")
		Expect(c.Delete(ctx, k8s)).To(Succeed())
		again, err := r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(again).To(BeIdenticalTo(res))
	})

	It("remembers a failure for failedResolutionTTL instead of reading again", func() {
		reader := &countingReader{Reader: managersFakeClient(testFabricRegistration(managersTestNamespace, ""))}
		now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		r := &ManagerResolver{Reader: reader, Namespace: managersTestNamespace, Settings: enabled,
			now: func() time.Time { return now }}
		_, err := r.Resolve(ctx)
		Expect(err).To(MatchError(ContainSubstring(`"cudn_evpn"`)))
		reads := reader.reads
		Expect(reads).To(BeNumerically(">", 0))

		By("resolving again inside the interval: the remembered error, no read")
		Expect(reader.Reader.(client.Client).Create(ctx, testK8sRegistration(managersTestNamespace))).To(Succeed())
		now = now.Add(failedResolutionTTL - time.Millisecond)
		_, again := r.Resolve(ctx)
		Expect(again).To(BeIdenticalTo(err))
		Expect(reader.reads).To(Equal(reads))

		By("resolving after the interval: a fresh read, then the success is cached")
		now = now.Add(time.Millisecond)
		res, err := r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.NetworkType).To(Equal("evpn"))
		reads = reader.reads
		now = now.Add(time.Hour)
		_, err = r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(reader.reads).To(Equal(reads))
	})

	It("fails when the default rules use icmp and a manager lacks security_group_icmp", func() {
		c := managersFakeClient(testFabricRegistration(managersTestNamespace, "security_group_icmp"),
			testK8sRegistration(managersTestNamespace))
		settings := enabled
		settings.DefaultRulesICMP = true
		r := &ManagerResolver{Reader: c, Namespace: managersTestNamespace, Settings: settings}
		_, err := r.Resolve(ctx)
		Expect(err).To(MatchError(errDefaultRulesICMP))

		r = &ManagerResolver{Reader: c, Namespace: managersTestNamespace,
			Settings: ManagerSettings{ProvisioningEnabled: true, FabricManager: "acme_fabric", DefaultRulesICMP: true}}
		_, err = r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred(), "the Fabric Manager alone declares security_group_icmp")
	})

	It("resolves the secondary Kubernetes Manager without recording it on resources", func() {
		settings := enabled
		settings.SecondaryK8sManager = "openperouter_evpn"
		c := managersFakeClient(testFabricRegistration(managersTestNamespace, ""), testK8sRegistration(managersTestNamespace))
		r := &ManagerResolver{Reader: c, Namespace: managersTestNamespace, Settings: settings}
		_, err := r.Resolve(ctx)
		Expect(err).To(MatchError(ContainSubstring(`"openperouter_evpn"`)))

		secondary := testK8sRegistration(managersTestNamespace)
		secondary.Name = "secondary"
		secondary.Data["name"] = "openperouter_evpn"
		secondary.Data["ansible_role"] = "osac.templates.openperouter_evpn"
		secondary.Data["interface_roles"] = "secondary"
		Expect(c.Create(ctx, secondary)).To(Succeed())
		r.forgetFailure()
		res, err := r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.SecondaryKubernetes.Name).To(Equal("openperouter_evpn"))
		Expect(managersOf(res, "hub-a").Kubernetes.Name).To(Equal("cudn_evpn"))
	})

	It("keeps resolving when the ICMP setting differs from the registrations", func() {
		c := managersFakeClient(testFabricRegistration(managersTestNamespace, ""))
		r := &ManagerResolver{Reader: c, Namespace: managersTestNamespace,
			Settings: ManagerSettings{ProvisioningEnabled: true, FabricManager: "acme_fabric", SecurityGroupICMP: true}}
		res, err := r.Resolve(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.SecurityGroupICMP()).To(BeFalse())
	})

	It("reads the settings from the environment", func() {
		GinkgoT().Setenv("OSAC_PROVISIONING_ENABLED", "")
		GinkgoT().Setenv("OSAC_NETWORKING_FABRIC_MANAGER", "netris")
		GinkgoT().Setenv("OSAC_NETWORKING_K8S_MANAGER", "cudn_evpn")
		GinkgoT().Setenv("OSAC_NETWORKING_EAST_WEST_ETHERNET", "true")
		GinkgoT().Setenv("OSAC_NETWORKING_DEFAULT_RULES_ICMP", "false")
		GinkgoT().Setenv("OSAC_NETWORKING_SECONDARY_K8S_MANAGER", "openperouter_evpn")
		GinkgoT().Setenv("OSAC_NETWORKING_SECURITY_GROUP_ICMP", "true")
		Expect(ManagerSettingsFromEnv()).To(Equal(ManagerSettings{ProvisioningEnabled: true,
			FabricManager: "netris", K8sManager: "cudn_evpn", SecondaryK8sManager: "openperouter_evpn",
			EastWestEthernet: true, SecurityGroupICMP: true}))
	})
})

// CheckRecordedManagers reads the CRs from the API server (envtest), as the
// operator's uncached startup reader does.
var _ = Describe("CheckRecordedManagers", func() {
	settings := ManagerSettings{ProvisioningEnabled: true, FabricManager: "acme", K8sManager: "cudn_evpn"}
	var h *netHarness
	BeforeEach(func() { h = newNetHarness(true) })

	recorded := func(fabric, k8s string) *v1alpha1.NetworkManagers {
		m := &v1alpha1.NetworkManagers{Fabric: &v1alpha1.NetworkManagerRef{Name: fabric, AnsibleRole: "x.y." + fabric}}
		if k8s != "" {
			m.Kubernetes = &v1alpha1.NetworkManagerRef{Name: k8s, AnsibleRole: "x.y." + k8s}
		}
		return m
	}
	vn := func(id string, managers *v1alpha1.NetworkManagers) string {
		obj := h.virtualNetwork(id)
		if managers != nil {
			obj.Status.NetworkManagers = managers
			Expect(k8sClient.Status().Update(ctx, obj)).To(Succeed())
		}
		return obj.Name
	}
	pool := func(id string, managers *v1alpha1.NetworkManagers) string {
		obj := &v1alpha1.ExternalIPPool{ObjectMeta: h.meta(kindExternalIPPool, id),
			Spec: v1alpha1.ExternalIPPoolSpec{CIDRs: []string{"198.51.100.0/24"}, IPFamily: "IPv4"}}
		Expect(k8sClient.Create(ctx, obj)).To(Succeed())
		if managers != nil {
			obj.Status.NetworkManagers = managers
			Expect(k8sClient.Status().Update(ctx, obj)).To(Succeed())
		}
		return obj.Name
	}
	check := func(s ManagerSettings) error {
		return CheckRecordedManagers(ctx, k8sClient, h.ns, s)
	}

	It("refuses a changed Fabric Manager name", func() {
		name := vn("vn-a", recorded("netris", "cudn_evpn"))
		Expect(check(settings)).To(MatchError(
			"global.networking.fabricManager cannot change while networking resources exist: " +
				"VirtualNetwork " + name + " records netris"))
	})

	It("refuses a changed Kubernetes Manager name", func() {
		name := vn("vn-a", recorded("acme", "other_k8s"))
		Expect(check(settings)).To(MatchError(
			"global.networking.k8sManager cannot change while networking resources exist: " +
				"VirtualNetwork " + name + " records other_k8s"))
	})

	It("refuses a changed Fabric Manager name recorded on an ExternalIPPool", func() {
		name := pool("pool-a", recorded("netris", ""))
		Expect(check(settings)).To(MatchError(
			"global.networking.fabricManager cannot change while networking resources exist: " +
				"ExternalIPPool " + name + " records netris"))
	})

	It("refuses adding a Fabric Manager to a standalone installation", func() {
		name := vn("vn-a", standaloneManagers())
		Expect(check(ManagerSettings{ProvisioningEnabled: true, FabricManager: "acme", K8sManager: "k8s_only"})).
			To(MatchError("global.networking.fabricManager cannot change while networking resources exist: " +
				"VirtualNetwork " + name + " records no Fabric Manager"))
		Expect(check(ManagerSettings{ProvisioningEnabled: true, K8sManager: "k8s_only"})).To(Succeed())
	})

	It("accepts the same names and CRs without recorded managers", func() {
		vn("vn-a", recorded("acme", "cudn_evpn"))
		pool("pool-a", recorded("acme", ""))
		vn("vn-b", nil)
		pool("pool-b", nil)
		Expect(check(settings)).To(Succeed())
	})

	It("checks nothing when provisioning is disabled", func() {
		vn("vn-a", recorded("netris", "cudn_evpn"))
		disabled := settings
		disabled.ProvisioningEnabled = false
		Expect(check(disabled)).To(Succeed())
	})
})

var _ = Describe("Manager registration events", func() {
	p := registrationEvents()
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
