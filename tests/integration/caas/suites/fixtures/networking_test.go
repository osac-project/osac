// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var _ = Describe("BMaaS operator availability", func() {
	It("finds the BMF operator by its chart alias label", func() {
		replicas := int32(1)
		deployment := appsv1.Deployment{
			Name: "bmf-operator-controller-manager",
			Labels: map[string]string{
				"app.kubernetes.io/name": "bmf",
			},
			Spec:   appsv1.DeploymentSpec{Replicas: &replicas},
			Status: appsv1.DeploymentStatus{AvailableReplicas: 1},
		}

		Expect(bmaasDeploymentAvailable([]appsv1.Deployment{deployment})).To(BeTrue())
	})
})

var _ = Describe("Agentless provider resource IDs", func() {
	It("queries a partial resource set", func(ctx SpecContext) {
		subnet := &osacv1.Subnet{
			Labels: map[string]string{"osac.openshift.io/subnet-uuid": "subnet-id"},
		}

		ids := agentlessResourceIDs([]osacv1.NetworkResourceObject{subnet})
		encodedIDs, err := json.Marshal(ids)
		Expect(err).NotTo(HaveOccurred())

		expectedIDs := `{"virtual_networks":[],"subnets":["subnet-id"],` +
			`"external_ips":[],"external_ip_attachments":[],"nat_gateways":[]}`
		Expect(string(encodedIDs)).To(MatchJSON(expectedIDs))

		const createDatabase = `
import sqlite3, sys, tempfile
with tempfile.NamedTemporaryFile() as file:
    db = sqlite3.connect(file.name)
    db.executescript("""
        CREATE TABLE virtual_networks (uid TEXT);
        CREATE TABLE subnets (uid TEXT, vlan_id INTEGER, phase TEXT);
        CREATE TABLE external_ips (uid TEXT);
        CREATE TABLE attachments (uid TEXT, phase TEXT);
        CREATE TABLE nat_gateways (uid TEXT);
    """)
    db.commit()
    db.close()
    file.seek(0)
    sys.stdout.buffer.write(file.read())
`

		command := exec.CommandContext(ctx, "python3", "-c", createDatabase)
		database, err := command.Output()

		Expect(err).NotTo(HaveOccurred())

		state := inspectAgentlessProviderState(ctx, database, ids)
		Expect(state.VirtualNetworks).To(BeEmpty())
		Expect(state.Subnets).To(HaveKey("subnet-id"))
		Expect(state.Subnets["subnet-id"]).To(BeNil())
		Expect(state.ExternalIPs).To(BeEmpty())
		Expect(state.Attachments).To(BeEmpty())
		Expect(state.NATGateways).To(BeEmpty())

		endpointIDs := agentlessEndpointIDs("api-id", "attachment-id")
		endpointState := inspectAgentlessProviderState(ctx, database, endpointIDs)
		Expect(endpointState.ExternalIPs).To(HaveKeyWithValue("api-id", false))
		Expect(endpointState.Attachments).To(HaveKeyWithValue("attachment-id", BeNil()))
	})
})

var _ = Describe("network attachment delete managers", func() {
	It("expects only the Fabric Manager for physical attachments", func() {
		attachment := &osacv1.NetworkAttachment{
			Spec: osacv1.NetworkAttachmentSpec{
				Interface: osacv1.NetworkAttachmentInterface{Type: osacv1.NetworkInterfacePhysical},
			},
			Status: osacv1.NetworkAttachmentStatus{
				NetworkManagers: &osacv1.NetworkManagers{
					Fabric:     &osacv1.NetworkManagerRef{Name: "netris"},
					Kubernetes: &osacv1.NetworkManagerRef{Name: "cudn_evpn"},
				},
			},
		}

		Expect(networkDeleteManagerSet(attachment)).To(Equal(map[string]bool{"netris": true}))
	})

	It("expects both managers for overlay attachments", func() {
		attachment := &osacv1.NetworkAttachment{
			Spec: osacv1.NetworkAttachmentSpec{
				Interface: osacv1.NetworkAttachmentInterface{Type: osacv1.NetworkInterfaceOverlay},
			},
			Status: osacv1.NetworkAttachmentStatus{
				NetworkManagers: &osacv1.NetworkManagers{
					Fabric:     &osacv1.NetworkManagerRef{Name: "netris"},
					Kubernetes: &osacv1.NetworkManagerRef{Name: "cudn_evpn"},
				},
			},
		}

		Expect(networkDeleteManagerSet(attachment)).To(Equal(map[string]bool{
			"netris":    true,
			"cudn_evpn": true,
		}))
	})
})

var _ = Describe("Netris fixture admin access", func() {
	It("does not duplicate seeded inventory hosts or ports", func() {
		state := netrisFixtureInventoryState{
			Servers: []netrisFixtureServer{{ID: 50, Name: "p1-worker-01"}},
			ServerPorts: map[string][]netrisFixturePort{
				"50": {{ID: 51, Port: "eth0"}},
			},
		}

		seeds := buildNetrisFixtureInventorySeeds([]string{"p1-worker-01"}, state)

		Expect(seeds).To(HaveLen(2))
		Expect(seeds[0].Objects).To(BeEmpty())
		Expect(seeds[1].Objects).To(BeEmpty())
	})

	It("uses the fixture HTTPS certificate for loopback-only admin calls", func(ctx SpecContext) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()

			Expect(r.URL.Path).To(Equal("/__admin/state"))

			_, writeErr := w.Write([]byte(`{"ready":true}`))
			Expect(writeErr).NotTo(HaveOccurred())
		}))
		DeferCleanup(server.Close)

		certificate := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: server.TLS.Certificates[0].Certificate[0],
		})
		target, err := url.Parse(server.URL)
		Expect(err).NotTo(HaveOccurred())
		port, err := strconv.Atoi(target.Port())
		Expect(err).NotTo(HaveOccurred())

		body, err := getNetrisFixtureAdmin(ctx, port, target.Hostname(), certificate, "/__admin/state")

		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal(`{"ready":true}`))
	})

	It("posts scoped fixture state through the fixture HTTPS certificate", func(ctx SpecContext) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()

			Expect(r.Method).To(Equal(http.MethodPost))
			Expect(r.URL.Path).To(Equal("/__admin/seed"))
			Expect(r.Header.Get("Content-Type")).To(Equal("application/json"))

			var body map[string]any

			Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
			Expect(body).To(HaveKeyWithValue("collection", "servers"))

			_, writeErr := w.Write([]byte(`{"ok":true}`))
			Expect(writeErr).NotTo(HaveOccurred())
		}))
		DeferCleanup(server.Close)

		certificate := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: server.TLS.Certificates[0].Certificate[0],
		})
		target, err := url.Parse(server.URL)
		Expect(err).NotTo(HaveOccurred())
		port, err := strconv.Atoi(target.Port())
		Expect(err).NotTo(HaveOccurred())

		body, err := postNetrisFixtureAdmin(ctx, port, target.Hostname(), certificate, "/__admin/seed", map[string]any{
			"collection": "servers",
			"objects":    []map[string]any{{"id": 801, "name": "bmi-p1-worker-01"}},
		})

		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal(`{"ok":true}`))
	})

	It("reports early kubectl port-forward failures", func(ctx SpecContext) {
		kubectl := filepath.Join(GinkgoT().TempDir(), "kubectl")
		err := os.WriteFile(kubectl, []byte("#!/bin/sh\nprintf '%s\\n' 'fixture kubectl failure' >&2\nexit 42\n"), 0o700)
		Expect(err).NotTo(HaveOccurred())

		previousPath := os.Getenv("PATH")
		Expect(os.Setenv("PATH", filepath.Dir(kubectl)+string(os.PathListSeparator)+previousPath)).To(Succeed())
		DeferCleanup(func() {
			Expect(os.Setenv("PATH", previousPath)).To(Succeed())
		})

		port, stop, err := startNetrisAdminPortForward(ctx, "osac")
		Expect(port).To(BeZero())
		Expect(stop).To(BeNil())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exit status 42"))
		Expect(err.Error()).To(ContainSubstring("fixture kubectl failure"))
	})

	It("rejects non-HTTPS, non-loopback, and non-admin URLs", func() {
		updated, err := localNetrisAdminURL("https://127.0.0.1:8080", "/__admin/update")
		Expect(err).NotTo(HaveOccurred())
		Expect(updated).To(Equal("https://127.0.0.1:8080/__admin/update"))

		for _, target := range []struct {
			url  string
			path string
		}{
			{url: "http://127.0.0.1:8080", path: "/__admin/state"},
			{url: "https://example.com:8080", path: "/__admin/state"},
			{url: "https://127.0.0.1:8080", path: "/api/v2/vpc"},
			{url: "https://127.0.0.1:8080", path: "/__admin/reset"},
		} {
			_, err := localNetrisAdminURL(target.url, target.path)
			Expect(err).To(HaveOccurred(), fmt.Sprintf("%s %s must be rejected", target.url, target.path))
		}
	})
})

var _ = Describe("Netris attachment fixture leases", func() {
	It("chooses unique usable addresses from the physical IPAM range", func() {
		ipam := &osacv1.SubnetIPAM{
			GatewayIPv4:       "10.220.1.1",
			PhysicalIPv4CIDRs: []string{"10.220.1.192/26"},
		}

		addresses, err := netrisAttachmentLeaseIPs(ipam, 2)

		Expect(err).NotTo(HaveOccurred())
		Expect(addresses).To(Equal([]string{"10.220.1.193", "10.220.1.194"}))
	})
})

var _ = Describe("Netris provisioning V-Net fixture", func() {
	It("creates the base V-Net with the suite hosts' eth0 ports", func() {
		state := netrisFixtureInventoryState{
			Servers: []netrisFixtureServer{
				{ID: 50, Name: "p1-worker-01"},
				{ID: 60, Name: "p1-worker-02"},
			},
			ServerPorts: map[string][]netrisFixturePort{
				"50": {{ID: 51, Port: "eth0"}},
				"60": {{ID: 61, Port: "eth0"}},
			},
		}

		plan, err := buildNetrisFixtureProvisioningVNetPlan([]string{"p1-worker-01", "p1-worker-02"}, state)

		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Create).To(BeTrue())
		Expect(plan.Changed).To(BeTrue())
		Expect(plan.Ports).To(Equal([]netrisFixtureVNetPort{
			{ID: 51, State: "active", AccessMode: true},
			{ID: 61, State: "active", AccessMode: true},
		}))
	})

	It("adds missing ports while preserving the existing provisioning V-Net members", func() {
		state := netrisFixtureInventoryState{
			Servers:     []netrisFixtureServer{{ID: 50, Name: "p1-worker-01"}},
			ServerPorts: map[string][]netrisFixturePort{"50": {{ID: 51, Port: "eth0"}}},
			Vnets: []netrisFixtureVNet{{
				ID: 401, Name: caasNetrisProvisioningVNet, State: "active",
				Ports: []netrisFixtureVNetPort{{ID: 99, State: "active", AccessMode: true}},
			}},
		}

		plan, err := buildNetrisFixtureProvisioningVNetPlan([]string{"p1-worker-01"}, state)

		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Create).To(BeFalse())
		Expect(plan.ID).To(Equal(401))
		Expect(plan.Changed).To(BeTrue())
		Expect(plan.Ports).To(Equal([]netrisFixtureVNetPort{
			{ID: 99, State: "active", AccessMode: true},
			{ID: 51, State: "active", AccessMode: true},
		}))
	})

	It("leaves an already prepared provisioning V-Net unchanged", func() {
		state := netrisFixtureInventoryState{
			Servers:     []netrisFixtureServer{{ID: 50, Name: "p1-worker-01"}},
			ServerPorts: map[string][]netrisFixturePort{"50": {{ID: 51, Port: "eth0"}}},
			Vnets: []netrisFixtureVNet{{
				ID: 401, Name: caasNetrisProvisioningVNet, State: "active",
				Ports: []netrisFixtureVNetPort{{ID: 51, State: "active", AccessMode: true}},
			}},
		}

		plan, err := buildNetrisFixtureProvisioningVNetPlan([]string{"p1-worker-01"}, state)

		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Create).To(BeFalse())
		Expect(plan.ID).To(Equal(401))
		Expect(plan.Changed).To(BeFalse())
		Expect(plan.Ports).To(Equal(state.Vnets[0].Ports))
	})

	It("marks the provisioning V-Net active before a worker attaches to it", func() {
		state := netrisFixtureInventoryState{
			Servers:     []netrisFixtureServer{{ID: 50, Name: "p1-worker-01"}},
			ServerPorts: map[string][]netrisFixturePort{"50": {{ID: 51, Port: "eth0"}}},
			Vnets: []netrisFixtureVNet{{
				ID: 401, Name: caasNetrisProvisioningVNet,
				Ports: []netrisFixtureVNetPort{{ID: 51, State: "active", AccessMode: true}},
			}},
		}

		plan, err := buildNetrisFixtureProvisioningVNetPlan([]string{"p1-worker-01"}, state)

		Expect(err).NotTo(HaveOccurred())
		Expect(plan.State).To(Equal("active"))
		Expect(plan.Changed).To(BeTrue())
		Expect(plan.Ports).To(Equal(state.Vnets[0].Ports))
	})

	It("reports missing provider hosts or ports instead of creating an incomplete V-Net", func() {
		_, err := buildNetrisFixtureProvisioningVNetPlan([]string{"p1-worker-01"}, netrisFixtureInventoryState{})
		Expect(err).To(MatchError("netris server p1-worker-01 is not registered"))

		state := netrisFixtureInventoryState{Servers: []netrisFixtureServer{{ID: 50, Name: "p1-worker-01"}}}
		_, err = buildNetrisFixtureProvisioningVNetPlan([]string{"p1-worker-01"}, state)
		Expect(err).To(MatchError("netris server p1-worker-01 has no eth0 port"))
	})
})
