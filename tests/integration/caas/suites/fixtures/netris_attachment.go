// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/netip"
	"strconv"
	"strings"
	"time"

	metal3v1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
)

type netrisAttachmentFixture struct {
	ipamSubnetID string
	hosts        []netrisAttachmentHost
}

type netrisAttachmentHost struct {
	name     string
	serverID int64
	portID   int64
	mac      string
	leaseIP  string
}

type netrisAttachmentServer struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// EnsureNetrisBMProvisioningVNet installs the shared destination V-Net used when
// the fabric returns a physical interface after deleting its NetworkAttachment.
func EnsureNetrisBMProvisioningVNet(ctx SpecContext, environment *harness.Environment) {
	GinkgoHelper()

	state, err := readNetrisFixtureState(ctx, environment)
	Expect(err).NotTo(HaveOccurred(), "read the Netris state before seeding BM provisioning")

	if err != nil {
		return
	}

	var vnets []struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		State string `json:"state"`
	}

	if err := json.Unmarshal(state["vnets"], &vnets); err != nil {
		Expect(err).NotTo(HaveOccurred(), "decode Netris V-Nets before seeding BM provisioning")
		return
	}

	const vnetName = "bm-provisioning"

	for _, vnet := range vnets {
		if vnet.Name != vnetName {
			continue
		}

		Expect(vnet.ID).To(BeNumerically(">", 0), "the BM provisioning V-Net must have a provider ID")
		Expect(vnet.State).To(Equal("active"), "the BM provisioning V-Net must be active")
		AddReportEntry("Netris BM provisioning V-Net", map[string]any{"id": vnet.ID, "name": vnet.Name})

		return
	}

	admin, err := netrisFixtureAdminConnection(ctx, environment)
	Expect(err).NotTo(HaveOccurred(), "connect to the Netris fixture admin endpoint")

	if err != nil {
		return
	}

	defer admin.stop()

	_, err = postNetrisFixtureAdmin(ctx, admin.port, admin.serverName, admin.caPEM, "/__admin/seed", map[string]any{
		"collection": "vnets",
		"objects": []map[string]any{{
			"id": 900, "name": vnetName, "state": "active",
			"vpc": map[string]int{"id": 4}, "tenant": map[string]int{"id": 1},
			"gateways": []any{}, "ports": []any{},
		}},
	})
	Expect(err).NotTo(HaveOccurred(), "seed the shared Netris BM provisioning V-Net")

	if err == nil {
		AddReportEntry("Netris BM provisioning V-Net", map[string]any{"id": 900, "name": vnetName})
	}
}

// SeedNetrisAttachmentFixtures registers the simulator's inventory hosts and DHCP leases.
func SeedNetrisAttachmentFixtures(
	ctx SpecContext,
	environment *harness.Environment,
	subnet *osacv1.Subnet,
	inventory harness.Inventory,
) func(SpecContext) {
	GinkgoHelper()

	fixture, err := newNetrisAttachmentFixture(ctx, environment, subnet, inventory)
	Expect(err).NotTo(HaveOccurred(), "prepare Netris BMaaS simulator fixture data")

	if err != nil {
		return func(SpecContext) {}
	}

	removed := false
	cleanup := func(cleanupCtx SpecContext) {
		if removed {
			return
		}

		Eventually(func() error {
			return CheckInventoryReleased(cleanupCtx, environment, inventory)
		}).WithContext(cleanupCtx).WithPolling(time.Second).WithTimeout(3*time.Minute).Should(Succeed(),
			"retain Netris host records until BMaaS releases the original inventory")

		for _, host := range fixture.hosts {
			ExpectNetrisAttachmentPortReturned(cleanupCtx, environment, host.name)
		}

		Eventually(func() error {
			return removeNetrisAttachmentFixture(cleanupCtx, environment, fixture)
		}).WithContext(cleanupCtx).WithPolling(time.Second).WithTimeout(time.Minute).Should(Succeed(),
			"remove only this test's Netris host, port, and DHCP fixture data")

		removed = true
	}
	DeferCleanup(cleanup)

	if err := seedNetrisAttachmentFixture(ctx, environment, fixture); err != nil {
		Expect(err).NotTo(HaveOccurred(), "seed Netris BMaaS simulator fixture data")
		return cleanup
	}

	AddReportEntry("Netris BMaaS simulator hosts", fixture.hosts)

	return cleanup
}

// ExpectNetrisAttachmentPortAttached checks the allocated port moved to the Subnet V-Net.
func ExpectNetrisAttachmentPortAttached(
	ctx SpecContext,
	environment *harness.Environment,
	subnet *osacv1.Subnet,
	hostName string,
) {
	GinkgoHelper()
	Expect(subnet).NotTo(BeNil())
	Expect(hostName).NotTo(BeEmpty())

	apiID := subnet.Labels[subnetUUIDLabel]
	Expect(apiID).NotTo(BeEmpty(), "attached Subnet must expose its API ID")
	wantedVNet := "osac-sn-" + apiID
	expectNetrisAttachmentPortVNet(ctx, environment, hostName, wantedVNet)
}

// ExpectNetrisAttachmentPortReturned checks the allocated port returned to the BM provisioning V-Net.
func ExpectNetrisAttachmentPortReturned(
	ctx SpecContext,
	environment *harness.Environment,
	hostName string,
) {
	GinkgoHelper()
	Expect(hostName).NotTo(BeEmpty())
	expectNetrisAttachmentPortVNet(ctx, environment, hostName, "bm-provisioning")
}

// expectNetrisAttachmentPortVNet waits until a fixture port has one expected V-Net assignment.
func expectNetrisAttachmentPortVNet(
	ctx SpecContext,
	environment *harness.Environment,
	hostName string,
	wantedVNet string,
) {
	GinkgoHelper()

	portID := netrisAttachmentServerID(hostName) + 1_000_000_000

	Eventually(func(g Gomega) {
		state, err := readNetrisFixtureState(ctx, environment)
		g.Expect(err).NotTo(HaveOccurred())

		if err != nil {
			return
		}

		var vnets []struct {
			Name  string `json:"name"`
			Ports []struct {
				ID int64 `json:"id"`
			} `json:"ports"`
		}

		g.Expect(json.Unmarshal(state["vnets"], &vnets)).To(Succeed())

		locations := make(map[int64][]string, 1)

		for _, vnet := range vnets {
			for _, port := range vnet.Ports {
				locations[port.ID] = append(locations[port.ID], vnet.Name)
			}
		}

		g.Expect(locations[portID]).To(Equal([]string{wantedVNet}),
			"Netris port for host %s must be attached exactly once to V-Net %s", hostName, wantedVNet)
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())
}

// newNetrisAttachmentFixture builds scoped fake server and lease identities from a ready Subnet.
func newNetrisAttachmentFixture(
	ctx SpecContext,
	environment *harness.Environment,
	subnet *osacv1.Subnet,
	inventory harness.Inventory,
) (netrisAttachmentFixture, error) {
	if subnet == nil || subnet.Status.IPAM == nil {
		return netrisAttachmentFixture{}, fmt.Errorf("ready Subnet and its IPAM ranges are required")
	}

	if len(inventory.Hosts) == 0 {
		return netrisAttachmentFixture{}, fmt.Errorf("at least one inventory host is required")
	}

	subnetID := subnet.Labels[subnetUUIDLabel]
	if subnetID == "" {
		return netrisAttachmentFixture{}, fmt.Errorf("subnet has no API ID label")
	}

	state, err := readNetrisFixtureState(ctx, environment)
	if err != nil {
		return netrisAttachmentFixture{}, fmt.Errorf("read Netris state: %w", err)
	}

	ipamSubnetID, err := netrisAttachmentIPAMSubnetID(state, subnetID)
	if err != nil {
		return netrisAttachmentFixture{}, err
	}

	leaseIPs, err := netrisAttachmentLeaseIPs(subnet.Status.IPAM, len(inventory.Hosts))
	if err != nil {
		return netrisAttachmentFixture{}, err
	}

	fixture := netrisAttachmentFixture{ipamSubnetID: ipamSubnetID}

	for index, host := range inventory.Hosts {
		mac, err := netrisAttachmentHostMAC(ctx, environment, host.Namespace, host.Name)
		if err != nil {
			return netrisAttachmentFixture{}, err
		}

		serverID := netrisAttachmentServerID(host.Name)
		fixture.hosts = append(fixture.hosts, netrisAttachmentHost{
			name:     host.Name,
			serverID: serverID,
			portID:   serverID + 1_000_000_000,
			mac:      mac,
			leaseIP:  leaseIPs[index],
		})
	}

	if err := validateNetrisAttachmentFixtureState(state, fixture); err != nil {
		return netrisAttachmentFixture{}, err
	}

	return fixture, nil
}

// netrisAttachmentHostMAC reads the HardwareData NIC selected by the BMaaS template.
func netrisAttachmentHostMAC(
	ctx SpecContext,
	environment *harness.Environment,
	namespace string,
	name string,
) (string, error) {
	hardware := &metal3v1.HardwareData{}
	key := client.ObjectKey{Namespace: namespace, Name: name}
	if err := environment.Client.Get(ctx, key, hardware); err != nil {
		return "", fmt.Errorf("get HardwareData for Netris host %s: %w", name, err)
	}

	if hardware.Spec.HardwareDetails == nil {
		return "", fmt.Errorf("hardware data for netris host %s has no NIC details", name)
	}

	for _, nic := range hardware.Spec.HardwareDetails.NIC {
		if nic.Name == "eth0" && nic.MAC != "" {
			return strings.ToLower(nic.MAC), nil
		}
	}

	return "", fmt.Errorf("hardware data for netris host %s has no eth0 MAC", name)
}

// netrisAttachmentIPAMSubnetID finds the provider subnet created for the test Subnet.
func netrisAttachmentIPAMSubnetID(state map[string]json.RawMessage, subnetID string) (string, error) {
	var subnets []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}

	if err := json.Unmarshal(state["ipam_subnets"], &subnets); err != nil {
		return "", fmt.Errorf("decode Netris IPAM subnets: %w", err)
	}

	expected := "osac-sn-" + subnetID

	var matchedID string

	for _, subnet := range subnets {
		if subnet.Name != expected {
			continue
		}

		if subnet.ID <= 0 || matchedID != "" {
			return "", fmt.Errorf("netris IPAM subnet %q has an invalid or duplicate ID", expected)
		}

		matchedID = strconv.FormatInt(subnet.ID, 10)
	}

	if matchedID == "" {
		return "", fmt.Errorf("netris IPAM subnet %q is missing", expected)
	}

	return matchedID, nil
}

// netrisAttachmentLeaseIPs chooses unique usable addresses from the Fabric ranges.
func netrisAttachmentLeaseIPs(ipam *osacv1.SubnetIPAM, count int) ([]string, error) {
	if ipam == nil || count < 1 {
		return nil, fmt.Errorf("IPAM ranges and at least one host are required")
	}

	gateway, err := netip.ParseAddr(ipam.GatewayIPv4)
	if err != nil || !gateway.Is4() {
		return nil, fmt.Errorf("subnet has an invalid IPv4 gateway %q", ipam.GatewayIPv4)
	}

	addresses := make([]string, 0, count)
	used := map[netip.Addr]bool{gateway: true}

	for _, cidr := range ipam.PhysicalIPv4CIDRs {
		prefix, parseErr := netip.ParsePrefix(cidr)
		if parseErr != nil || !prefix.Addr().Is4() {
			return nil, fmt.Errorf("subnet has an invalid physical IPv4 range %q", cidr)
		}

		prefix = prefix.Masked()
		for address := prefix.Addr().Next(); prefix.Contains(address); address = address.Next() {
			if !prefix.Contains(address.Next()) || used[address] {
				continue
			}

			used[address] = true
			addresses = append(addresses, address.String())

			if len(addresses) == count {
				return addresses, nil
			}
		}
	}

	return nil, fmt.Errorf("physical ranges contain %d usable address(es), need %d", len(addresses), count)
}

// netrisAttachmentServerID gives each simulator host a stable ID outside fixture baseline IDs.
func netrisAttachmentServerID(name string) int64 {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(name))

	return 700_000_000 + int64(hash.Sum32()%100_000_000)
}

// validateNetrisAttachmentFixtureState prevents the fixture from replacing pre-existing fake state.
func validateNetrisAttachmentFixtureState(state map[string]json.RawMessage, fixture netrisAttachmentFixture) error {
	var servers []netrisAttachmentServer

	if err := json.Unmarshal(state["servers"], &servers); err != nil {
		return fmt.Errorf("decode Netris servers: %w", err)
	}

	serverIDs := make(map[int64]string, len(servers))
	serverNames := make(map[string]bool, len(servers))
	for _, server := range servers {
		serverIDs[server.ID] = server.Name
		serverNames[server.Name] = true
	}

	var ports map[string]json.RawMessage

	if err := json.Unmarshal(state["server_ports"], &ports); err != nil {
		return fmt.Errorf("decode Netris server ports: %w", err)
	}

	var leases map[string]json.RawMessage

	if err := json.Unmarshal(state["ipam_hosts"], &leases); err != nil {
		return fmt.Errorf("decode Netris IPAM hosts: %w", err)
	}

	if _, exists := leases[fixture.ipamSubnetID]; exists {
		return fmt.Errorf("netris IPAM subnet %s already has fixture hosts", fixture.ipamSubnetID)
	}

	seen := make(map[int64]bool, len(fixture.hosts))
	for _, host := range fixture.hosts {
		if existing, exists := serverIDs[host.serverID]; exists {
			return fmt.Errorf("netris fixture server ID %d is already used by %q", host.serverID, existing)
		}

		if serverNames[host.name] {
			return fmt.Errorf("netris fixture server %q already exists", host.name)
		}

		if seen[host.serverID] {
			return fmt.Errorf("netris fixture server ID collision for %q", host.name)
		}

		if _, exists := ports[strconv.FormatInt(host.serverID, 10)]; exists {
			return fmt.Errorf("netris fixture server port key %d already exists", host.serverID)
		}

		seen[host.serverID] = true
	}

	return nil
}

// seedNetrisAttachmentFixture adds host registration, eth0 ports, and DHCP leases to the fake.
func seedNetrisAttachmentFixture(
	ctx SpecContext,
	environment *harness.Environment,
	fixture netrisAttachmentFixture,
) error {
	admin, err := netrisFixtureAdminConnection(ctx, environment)
	if err != nil {
		return err
	}
	defer admin.stop()

	servers := make([]map[string]any, 0, len(fixture.hosts))
	ports := make([]map[string]any, 0, len(fixture.hosts))
	leases := make([]map[string]any, 0, len(fixture.hosts))

	for _, host := range fixture.hosts {
		servers = append(servers, map[string]any{
			"id": host.serverID, "name": host.name, "site": map[string]any{"id": 1},
		})
		ports = append(ports, map[string]any{
			"key":  strconv.FormatInt(host.serverID, 10),
			"rows": []map[string]any{{"id": host.portID, "port": "eth0"}},
		})
		leases = append(leases, map[string]any{
			"name":    host.name,
			"address": host.leaseIP,
			"mac":     []map[string]any{{"address": host.mac, "source": "dhcp", "state": "active"}},
		})
	}

	seeds := []struct {
		collection string
		objects    []map[string]any
	}{
		{collection: "servers", objects: servers},
		{collection: "server_ports", objects: ports},
		{collection: "ipam_hosts", objects: []map[string]any{{
			"key": fixture.ipamSubnetID, "rows": leases,
		}}},
	}
	for _, seed := range seeds {
		_, err := postNetrisFixtureAdmin(ctx, admin.port, admin.serverName, admin.caPEM,
			"/__admin/seed", map[string]any{"collection": seed.collection, "objects": seed.objects})
		if err != nil {
			return fmt.Errorf("seed Netris %s: %w", seed.collection, err)
		}
	}

	return nil
}

// removeNetrisAttachmentFixture removes only the test's servers, port maps, and IPAM subnet leases.
func removeNetrisAttachmentFixture(
	ctx SpecContext,
	environment *harness.Environment,
	fixture netrisAttachmentFixture,
) error {
	admin, err := netrisFixtureAdminConnection(ctx, environment)
	if err != nil {
		return err
	}
	defer admin.stop()

	var removeErrors []string

	remove := func(collection, id string) {
		_, removeErr := postNetrisFixtureAdmin(ctx, admin.port, admin.serverName, admin.caPEM,
			"/__admin/remove", map[string]string{"collection": collection, "id": id})
		if removeErr != nil {
			removeErrors = append(removeErrors, fmt.Sprintf("remove %s %s: %v", collection, id, removeErr))
		}
	}

	remove("ipam_hosts", fixture.ipamSubnetID)

	for _, host := range fixture.hosts {
		serverID := strconv.FormatInt(host.serverID, 10)
		remove("server_ports", serverID)
		remove("servers", serverID)
	}

	if len(removeErrors) > 0 {
		return fmt.Errorf("netris fixture cleanup failed: %s", strings.Join(removeErrors, "; "))
	}

	return nil
}

type netrisFixtureAdmin struct {
	port       int
	stop       func()
	serverName string
	caPEM      []byte
}

// netrisFixtureAdminConnection opens the bounded HTTPS port-forward used by Netris state helpers.
func netrisFixtureAdminConnection(
	ctx context.Context,
	environment *harness.Environment,
) (*netrisFixtureAdmin, error) {
	tlsSecret, err := environment.Kube.CoreV1().Secrets(environment.Namespace).Get(
		ctx, "caas-it-netris-fake-tls", metav1.GetOptions{},
	)
	if err != nil {
		return nil, fmt.Errorf("get the Netris fixture TLS Secret: %w", err)
	}

	caPEM := tlsSecret.Data["ca.crt"]
	if len(caPEM) == 0 {
		return nil, fmt.Errorf("the Netris fixture TLS Secret has no CA certificate")
	}

	port, stop, err := startNetrisAdminPortForward(ctx, environment.Namespace)
	if err != nil {
		return nil, fmt.Errorf("forward the Netris fixture admin endpoint: %w", err)
	}

	return &netrisFixtureAdmin{
		port:       port,
		stop:       stop,
		serverName: fmt.Sprintf("caas-it-netris-fake.%s.svc.cluster.local", environment.Namespace),
		caPEM:      caPEM,
	}, nil
}
