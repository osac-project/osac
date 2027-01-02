// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/protobuf/proto"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
)

const (
	networkPlaybook            = "osac-aap/playbook_osac_network_task.yml"
	caasIntegrationPoolName    = "caas-it-networking-pool"
	caasIntegrationPoolCIDR    = "198.51.100.0/28"
	caasNetrisProvisioningVNet = "bm-provisioning"
)

type cudnStatusResource struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     struct {
		Network struct {
			Transport string `json:"transport"`
		} `json:"network"`
	} `json:"spec"`
	Status struct {
		Conditions []metav1.Condition `json:"conditions"`
	} `json:"status"`
}

// RFC2136FixtureState exposes observed DNS records and signed update count from the local primary.
type RFC2136FixtureState struct {
	Zone         string             `json:"zone"`
	Updates      int                `json:"updates"`
	Records      []RFC2136DNSRecord `json:"records"`
	FailedWrites []string           `json:"failedWrites"`
}

// RFC2136DNSRecord is one authoritative record set held by the CaaS DNS fixture.
type RFC2136DNSRecord struct {
	Name   string   `json:"name"`
	Type   string   `json:"type"`
	TTL    int      `json:"ttl"`
	Values []string `json:"values"`
}

type cudnStatusList struct {
	Items []cudnStatusResource `json:"items"`
}

// ExpectNetworkClassReady waits for the installed manager registrations to resolve.
func ExpectNetworkClassReady(
	ctx SpecContext,
	environment *harness.Environment,
) *osacv1.NetworkClass {
	GinkgoHelper()

	var selected *osacv1.NetworkClass

	Eventually(func(g Gomega) {
		class, err := findNetworkClass(ctx, environment)
		g.Expect(err).NotTo(HaveOccurred())

		if err != nil {
			return
		}

		selected = class.DeepCopy()
		ready, message := networkClassReadiness(class)
		g.Expect(ready).To(BeTrue(), "%s", message)

		if !ready {
			return
		}

		deployments, err := environment.Kube.AppsV1().Deployments(environment.Namespace).List(ctx, metav1.ListOptions{})
		g.Expect(err).NotTo(HaveOccurred())

		if err != nil {
			return
		}

		_, operatorSettings, operatorAvailable := findOperatorSettings(deployments.Items)
		g.Expect(operatorSettings).NotTo(BeNil(), "the OSAC operator deployment must expose controller settings")
		g.Expect(operatorAvailable).To(BeTrue(), "the OSAC operator deployment must be available")

		if operatorSettings == nil || !operatorAvailable {
			return
		}

		provisioningEnabled, parseErr := strconv.ParseBool(operatorSettings["OSAC_PROVISIONING_ENABLED"])
		g.Expect(parseErr).NotTo(HaveOccurred(), "OSAC_PROVISIONING_ENABLED must be a boolean setting")

		if parseErr != nil {
			return
		}

		environment.NetworkingEnabled = provisioningEnabled
		if environment.NetworkingEnabled {
			g.Expect(class.Status.NetworkManagers).NotTo(BeNil(), "the managers must be resolved when provisioning is enabled")
			g.Expect(class.Status.NetworkManagers.Fabric).NotTo(BeNil(), "the Fabric Manager must be resolved")
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2*time.Minute).
		Should(Succeed(), "NetworkClass must be ready before tenant networking starts")

	if environment.NetworkingEnabled && selected != nil {
		expectResolvedNetworkManagers(selected)
	}

	reportNetworkClass(selected, environment)

	return selected
}

// ConsumerProfileName names the CI values configuration selected by a NetworkClass.
func ConsumerProfileName(class *osacv1.NetworkClass, environment *harness.Environment) string {
	if environment == nil || !environment.NetworkingEnabled {
		return "networking-disabled"
	}

	switch {
	case class.Spec.FabricManager == "netris" && class.Spec.K8sManager == "cudn_evpn":
		return "netris"
	case class.Spec.FabricManager == "agentless_net" && class.Spec.K8sManager == "":
		return "agentless-net"
	default:
		kubernetesManager := class.Spec.K8sManager
		if kubernetesManager == "" {
			kubernetesManager = "no-kubernetes-manager"
		}

		return fmt.Sprintf("%s-%s", class.Spec.FabricManager, kubernetesManager)
	}
}

// ExpectSupportedConsumerProfile fails when consumer tests would silently skip an unknown manager pair.
func ExpectSupportedConsumerProfile(class *osacv1.NetworkClass, environment *harness.Environment) {
	GinkgoHelper()

	if class == nil {
		Fail("consumer suites require one ready NetworkClass")
		return
	}

	if !environment.NetworkingEnabled {
		return
	}

	supported := (class.Spec.FabricManager == "netris" &&
		(class.Spec.K8sManager == "cudn_evpn" || class.Spec.K8sManager == "")) ||
		(class.Spec.FabricManager == "agentless_net" && class.Spec.K8sManager == "")

	Expect(supported).To(
		BeTrue(),
		"no consumer integration coverage is defined for fabric manager %q and Kubernetes manager %q",
		class.Spec.FabricManager, class.Spec.K8sManager)
}

// SupportsVMaaSNetworkProfile reports whether this manager pair has VMaaS coverage.
func SupportsVMaaSNetworkProfile(class *osacv1.NetworkClass, environment *harness.Environment) bool {
	return environment != nil && environment.NetworkingEnabled && class != nil &&
		class.Spec.FabricManager == "netris" && class.Spec.K8sManager == "cudn_evpn"
}

// SupportsVMaaSConsumer waits for the tenant StorageClass mapping after its tier has been created.
func SupportsVMaaSConsumer(
	ctx context.Context,
	environment *harness.Environment,
	tenantID string,
	class *osacv1.NetworkClass,
) (bool, error) {
	GinkgoHelper()

	if !SupportsVMaaSNetworkProfile(class, environment) {
		return false, nil
	}

	var lastObserved string

	err := wait.PollUntilContextTimeout(
		ctx, time.Second, 2*time.Minute, true,
		func(pollCtx context.Context) (bool, error) {
			ready, observed, err := tenantVMaaSStorageClassReady(pollCtx, environment, tenantID)

			if observed != "" {
				lastObserved = observed
			}

			return ready, err
		},
	)
	if err != nil {
		return false, fmt.Errorf(
			"wait for tenant %q StorageClass mapping for tier %q: %s: %w",
			tenantID, standaloneComputeTierName, lastObserved, err,
		)
	}

	return true, nil
}

// tenantVMaaSStorageClassReady reports whether a tenant's compute-tier mapping is usable.
func tenantVMaaSStorageClassReady(
	ctx context.Context,
	environment *harness.Environment,
	tenantID string,
) (bool, string, error) {
	tenant := &osacv1.Tenant{}
	if err := environment.Client.Get(ctx, client.ObjectKey{
		Namespace: environment.Namespace,
		Name:      tenantID,
	}, tenant); err != nil {
		if apierrors.IsNotFound(err) {
			return false, "tenant projection is not available yet", nil
		}

		return false, "", fmt.Errorf("get tenant %q storage mappings: %w", tenantID, err)
	}

	foundMapping := false
	lastObserved := ""

	for _, mapping := range tenant.Status.StorageClasses {
		if mapping.Tier != standaloneComputeTierName {
			continue
		}

		foundMapping = true

		if mapping.Name == "" {
			lastObserved = fmt.Sprintf("tenant mapping for tier %q has no StorageClass name", standaloneComputeTierName)
			continue
		}

		_, err := environment.Kube.StorageV1().StorageClasses().Get(ctx, mapping.Name, metav1.GetOptions{})
		if err == nil {
			return true, "", nil
		}

		if !apierrors.IsNotFound(err) {
			return false, "", fmt.Errorf("get tenant StorageClass %q for tier %q: %w", mapping.Name, mapping.Tier, err)
		}

		lastObserved = fmt.Sprintf("mapped StorageClass %q for tier %q is not available yet", mapping.Name, mapping.Tier)
	}

	if !foundMapping {
		lastObserved = fmt.Sprintf("tenant has no StorageClass mapping for tier %q", standaloneComputeTierName)
	}

	return false, lastObserved, nil
}

// findNetworkClass reads the single NetworkClass owned by the CaaS installation.
func findNetworkClass(ctx SpecContext, environment *harness.Environment) (*osacv1.NetworkClass, error) {
	var classes osacv1.NetworkClassList

	if err := environment.Client.List(ctx, &classes, client.InNamespace(environment.Namespace)); err != nil {
		return nil, err
	}

	if len(classes.Items) != 1 {
		return nil, fmt.Errorf("expected exactly one NetworkClass, found %d", len(classes.Items))
	}

	return &classes.Items[0], nil
}

// networkClassReadiness returns the Ready condition and useful polling detail.
func networkClassReadiness(class *osacv1.NetworkClass) (bool, string) {
	for _, condition := range class.Status.Conditions {
		if condition.Type == "Ready" {
			return condition.Status == metav1.ConditionTrue,
				fmt.Sprintf("NetworkClass is %s: %s", condition.Reason, condition.Message)
		}
	}

	return false, "NetworkClass has no Ready condition"
}

// expectResolvedNetworkManagers checks resolved registrations against the class spec.
func expectResolvedNetworkManagers(class *osacv1.NetworkClass) {
	managers := class.Status.NetworkManagers
	Expect(managers).NotTo(BeNil())
	Expect(managers.Fabric).NotTo(BeNil())
	Expect(managers.Fabric.Name).To(Equal(class.Spec.FabricManager))

	if class.Spec.K8sManager == "" {
		Expect(managers.Kubernetes).To(BeNil())
		return
	}

	Expect(managers.Kubernetes).NotTo(BeNil())
	Expect(managers.Kubernetes.Name).To(Equal(class.Spec.K8sManager))
}

// ExpectReportedNetworkManagers waits until the fulfillment NetworkClass reports the managers of the hub CR: the
// deployed operator copies every role, and leaves out a role the CR does not record.
func ExpectReportedNetworkManagers(ctx SpecContext, tool *fulfillmentit.Tool, class *osacv1.NetworkClass) {
	GinkgoHelper()

	expected := &privatev1.NetworkManagers{}
	reference := func(manager *osacv1.NetworkManagerRef) *privatev1.NetworkManager {
		if manager == nil {
			return nil
		}

		return privatev1.NetworkManager_builder{
			Name: manager.Name, AnsibleRole: manager.AnsibleRole, Cluster: manager.Cluster,
		}.Build()
	}

	if managers := class.Status.NetworkManagers; managers != nil {
		expected = privatev1.NetworkManagers_builder{
			Fabric:              reference(managers.Fabric),
			Kubernetes:          reference(managers.Kubernetes),
			SecondaryKubernetes: reference(managers.SecondaryKubernetes),
		}.Build()
	}

	classes := privatev1.NewNetworkClassesClient(tool.InternalView().AdminConn())

	Eventually(func(g Gomega) {
		response, err := classes.List(ctx, privatev1.NetworkClassesListRequest_builder{}.Build())
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(response.GetItems()).To(HaveLen(1))

		reported := response.GetItems()[0].GetStatus().GetNetworkManagers()
		if reported == nil {
			reported = &privatev1.NetworkManagers{}
		}

		g.Expect(proto.Equal(reported, expected)).To(BeTrue(), "reported %v, the CR records %v", reported, expected)
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2*time.Minute).
		Should(Succeed(), "fulfillment must report the managers the operator resolved")
}

// reportNetworkClass records the installed manager choices in the test report.
func reportNetworkClass(class *osacv1.NetworkClass, environment *harness.Environment) {
	if environment.NetworkingEnabled && class != nil && class.Status.NetworkManagers != nil {
		resolved := map[string]string{}
		if manager := class.Status.NetworkManagers.Fabric; manager != nil {
			resolved["fabric"] = manager.Name
		}

		if manager := class.Status.NetworkManagers.Kubernetes; manager != nil {
			resolved["kubernetes"] = manager.Name
		}

		AddReportEntry("Resolved networking managers", resolved)
	}
}

// ExpectServiceControllers checks controller availability against installed service settings.
func ExpectServiceControllers(ctx SpecContext, environment *harness.Environment) {
	GinkgoHelper()

	var (
		deploymentNames     []string
		observedControllers map[string]string
		operatorAvailable   bool
	)

	Eventually(func(g Gomega) {
		deployments, err := environment.Kube.AppsV1().Deployments(environment.Namespace).List(ctx, metav1.ListOptions{})
		g.Expect(err).NotTo(HaveOccurred())

		if err != nil {
			return
		}

		deploymentNames, observedControllers, operatorAvailable = findOperatorSettings(deployments.Items)

		g.Expect(observedControllers).NotTo(BeNil(), "the OSAC operator deployment must expose controller settings")
		g.Expect(operatorAvailable).To(BeTrue(), "the OSAC operator deployment must be available")

		if observedControllers == nil {
			return
		}

		for _, variable := range []string{
			"OSAC_ENABLE_CLUSTER_CONTROLLER",
			"OSAC_ENABLE_BAREMETAL_INSTANCE_CONTROLLER",
			"OSAC_ENABLE_COMPUTE_INSTANCE_CONTROLLER",
			"OSAC_ENABLE_NETWORKING_CONTROLLER",
		} {
			_, parseErr := strconv.ParseBool(observedControllers[variable])
			g.Expect(parseErr).NotTo(HaveOccurred(), "%s must be a boolean setting", variable)
		}

		g.Expect(observedControllers["OSAC_ENABLE_COMPUTE_INSTANCE_CONTROLLER"]).To(Equal("true"),
			"the ComputeInstance controller must be enabled in the common integration values")
		g.Expect(observedControllers["OSAC_ENABLE_NETWORKING_CONTROLLER"]).To(Equal("true"))
		g.Expect(observedControllers["OSAC_PROVISIONING_ENABLED"]).
			To(Equal(strconv.FormatBool(environment.NetworkingEnabled)))

		bmaasEnabled := observedControllers["OSAC_ENABLE_BAREMETAL_INSTANCE_CONTROLLER"] == "true"
		if observedControllers["OSAC_ENABLE_CLUSTER_CONTROLLER"] == "true" {
			g.Expect(bmaasEnabled).To(BeTrue(), "CaaS requires the BMaaS controller for bare-metal workers")
		}

		if bmaasEnabled {
			g.Expect(bmaasDeploymentAvailable(deployments.Items)).To(BeTrue(),
				"the BMaaS controller must be available when BMaaS is enabled")
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2*time.Minute).
		Should(Succeed(), "service controllers must match the installed configuration")

	AddReportEntry("Selected service controllers", map[string]any{
		"operatorSettings": observedControllers,
		"deployments":      deploymentNames,
	})
}

// findOperatorSettings collects deployment names and the OSAC controller environment.
func findOperatorSettings(deployments []appsv1.Deployment) ([]string, map[string]string, bool) {
	names := make([]string, 0, len(deployments))

	var observed map[string]string

	operatorAvailable := false

	for index := range deployments {
		deployment := &deployments[index]
		names = append(names, deployment.Name)

		if observed != nil {
			continue
		}

		for _, container := range deployment.Spec.Template.Spec.Containers {
			settings := controllerSettings(container.Env)
			if _, found := settings["OSAC_ENABLE_CLUSTER_CONTROLLER"]; found {
				observed = settings
				operatorAvailable = deployment.Status.AvailableReplicas > 0
				continue
			}
		}
	}

	return names, observed, operatorAvailable
}

// controllerSettings selects the OSAC controller environment variables.
func controllerSettings(environment []corev1.EnvVar) map[string]string {
	settings := map[string]string{}

	for _, variable := range environment {
		if strings.HasPrefix(variable.Name, "OSAC_ENABLE_") || variable.Name == "OSAC_PROVISIONING_ENABLED" {
			settings[variable.Name] = variable.Value
		}
	}

	return settings
}

// bmaasDeploymentAvailable reports whether the BMaaS controller deployment is ready.
func bmaasDeploymentAvailable(deployments []appsv1.Deployment) bool {
	for index := range deployments {
		deployment := &deployments[index]
		if deployment.Labels["app.kubernetes.io/name"] == "bmf" {
			return deployment.Spec.Replicas != nil && *deployment.Spec.Replicas > 0 &&
				deployment.Status.AvailableReplicas > 0
		}
	}

	return false
}

// EnsureExternalIPPoolPrerequisite prepares the pool required by tenant NAT defaults.
func EnsureExternalIPPoolPrerequisite(
	ctx SpecContext,
	environment *harness.Environment,
	tool *fulfillmentit.Tool,
) {
	GinkgoHelper()

	if !environment.NetworkingEnabled {
		return
	}

	pools := privatev1.NewExternalIPPoolsClient(tool.InternalView().AdminConn())
	filter := fmt.Sprintf("this.metadata.name == %q && !has(this.metadata.deletion_timestamp)", caasIntegrationPoolName)
	response, err := pools.List(ctx, privatev1.ExternalIPPoolsListRequest_builder{Filter: &filter}.Build())
	Expect(err).NotTo(HaveOccurred())

	var pool *privatev1.ExternalIPPool

	switch len(response.GetItems()) {
	case 0:
		created, createErr := pools.Create(ctx, privatev1.ExternalIPPoolsCreateRequest_builder{
			Object: privatev1.ExternalIPPool_builder{
				Metadata: privatev1.Metadata_builder{Name: caasIntegrationPoolName}.Build(),
				Spec: privatev1.ExternalIPPoolSpec_builder{
					Cidrs:    []string{caasIntegrationPoolCIDR},
					IpFamily: privatev1.IPFamily_IP_FAMILY_IPV4,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(createErr).NotTo(HaveOccurred())

		pool = created.GetObject()
	case 1:
		pool = response.GetItems()[0]
	default:
		Fail("the networking setup must have exactly one ExternalIPPool")
	}

	Expect(pool.GetSpec().GetCidrs()).To(Equal([]string{caasIntegrationPoolCIDR}))
	Expect(pool.GetSpec().GetIpFamily()).To(Equal(privatev1.IPFamily_IP_FAMILY_IPV4))

	var resources osacv1.ExternalIPPoolList

	Eventually(func(g Gomega) {
		g.Expect(environment.Client.List(ctx, &resources, client.InNamespace(environment.Namespace), client.MatchingLabels{
			"osac.openshift.io/externalippool-uuid": pool.GetId(),
		})).To(Succeed())
		g.Expect(resources.Items).To(HaveLen(1), "the ExternalIPPool must be projected into the networking hub")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2*time.Minute).
		Should(Succeed(), "the ExternalIPPool must reach the OSAC hub")

	Eventually(func(g Gomega) {
		observed, getErr := pools.Get(ctx, privatev1.ExternalIPPoolsGetRequest_builder{Id: pool.GetId()}.Build())
		g.Expect(getErr).NotTo(HaveOccurred())
		g.Expect(observed.GetObject().GetStatus().GetState()).To(Equal(
			privatev1.ExternalIPPoolState_EXTERNAL_IP_POOL_STATE_READY,
		), "the ExternalIPPool task must report ready before tenant defaults start")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3*time.Minute).
		Should(Succeed(), "the ExternalIPPool must be ready before tenant defaults start")

	AddReportEntry("CaaS ExternalIPPool prerequisite", map[string]string{
		"name": caasIntegrationPoolName,
		"id":   pool.GetId(),
		"cidr": caasIntegrationPoolCIDR,
	})
}

// SeedNetrisFixtureHosts registers suite-owned hardware and its logical port in the fake controller.
func SeedNetrisFixtureHosts(ctx context.Context, environment *harness.Environment, hosts []harness.Host) error {
	stateBody, err := callNetrisFixtureAdmin(ctx, environment, http.MethodGet, "/__admin/state", nil)
	if err != nil {
		return fmt.Errorf("read Netris inventory before seeding: %w", err)
	}

	var state netrisFixtureInventoryState

	if err := json.Unmarshal(stateBody, &state); err != nil {
		return fmt.Errorf("decode Netris inventory before seeding: %w", err)
	}

	hostNames := make([]string, 0, len(hosts))
	for _, host := range hosts {
		hostNames = append(hostNames, host.Name)
	}

	for _, seed := range buildNetrisFixtureInventorySeeds(hostNames, state) {
		if len(seed.Objects) == 0 {
			continue
		}

		if err := seedNetrisFixtureCollection(ctx, environment, seed); err != nil {
			return err
		}
	}

	return seedNetrisFixtureProvisioningVNet(ctx, environment, hostNames)
}

type netrisFixtureInventoryState struct {
	Servers     []netrisFixtureServer           `json:"servers"`
	ServerPorts map[string][]netrisFixturePort  `json:"server_ports"`
	Vnets       []netrisFixtureVNet             `json:"vnets"`
	IPAMSubnets []netrisFixtureIPAMSubnet       `json:"ipam_subnets"`
	IPAMHosts   map[string][]netrisFixtureLease `json:"ipam_hosts"`
}

type netrisFixtureServer struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type netrisFixturePort struct {
	ID   int    `json:"id"`
	Port string `json:"port"`
}

type netrisFixtureVNet struct {
	ID    int                     `json:"id"`
	Name  string                  `json:"name"`
	State string                  `json:"state"`
	Ports []netrisFixtureVNetPort `json:"ports"`
}

type netrisFixtureVNetPort struct {
	ID         int    `json:"id"`
	State      string `json:"state,omitempty"`
	AccessMode bool   `json:"accessMode,omitempty"`
}

type netrisFixtureIPAMSubnet struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type netrisFixtureLease struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	MAC     []struct {
		Address string `json:"address"`
	} `json:"mac"`
}

type netrisFixtureInventorySeed struct {
	Collection string
	Objects    []map[string]any
}

type netrisFixtureProvisioningVNetPlan struct {
	ID      int
	Create  bool
	Changed bool
	State   string
	Ports   []netrisFixtureVNetPort
}

// buildNetrisFixtureInventorySeeds adds only missing inventory servers and eth0 ports.
func buildNetrisFixtureInventorySeeds(
	hostNames []string,
	state netrisFixtureInventoryState,
) []netrisFixtureInventorySeed {
	serverIDs, usedServerIDs, usedPortIDs := netrisFixtureInventoryIndexes(state)
	servers := make([]map[string]any, 0, len(hostNames))
	ports := make([]map[string]any, 0, len(hostNames))
	nextServerID, nextPortID := 1001, 2001

	for _, hostName := range hostNames {
		serverID, exists := serverIDs[hostName]
		if !exists {
			serverID = nextFreeFixtureID(usedServerIDs, &nextServerID)
			serverIDs[hostName] = serverID
			servers = append(servers, map[string]any{"id": serverID, "name": hostName})
		}

		portKey := strconv.Itoa(serverID)
		if netrisFixtureHasPort(state.ServerPorts[portKey], "eth0") {
			continue
		}

		portID := nextFreeFixtureID(usedPortIDs, &nextPortID)
		ports = append(ports, map[string]any{
			"key":  portKey,
			"rows": []map[string]any{{"id": portID, "port": "eth0"}},
		})
	}

	return []netrisFixtureInventorySeed{
		{Collection: "servers", Objects: servers},
		{Collection: "server_ports", Objects: ports},
	}
}

// netrisFixtureInventoryIndexes indexes existing provider IDs without changing fake state.
func netrisFixtureInventoryIndexes(
	state netrisFixtureInventoryState,
) (map[string]int, map[int]bool, map[int]bool) {
	serverIDs := make(map[string]int, len(state.Servers))
	usedServerIDs := make(map[int]bool, len(state.Servers))
	usedPortIDs := make(map[int]bool)

	for _, server := range state.Servers {
		serverIDs[server.Name] = server.ID
		usedServerIDs[server.ID] = true
	}

	for _, ports := range state.ServerPorts {
		for _, port := range ports {
			usedPortIDs[port.ID] = true
		}
	}

	return serverIDs, usedServerIDs, usedPortIDs
}

// nextFreeFixtureID reserves and returns the next unused provider fixture ID.
func nextFreeFixtureID(used map[int]bool, candidate *int) int {
	for used[*candidate] {
		*candidate++
	}

	value := *candidate
	used[value] = true
	*candidate++

	return value
}

// netrisFixtureHasPort reports whether a provider server already has the named port.
func netrisFixtureHasPort(ports []netrisFixturePort, name string) bool {
	for _, port := range ports {
		if port.Port == name {
			return true
		}
	}

	return false
}

// seedNetrisFixtureProvisioningVNet restores suite inventory ports to the configured base V-Net.
func seedNetrisFixtureProvisioningVNet(
	ctx context.Context,
	environment *harness.Environment,
	hostNames []string,
) error {
	stateBody, err := callNetrisFixtureAdmin(ctx, environment, http.MethodGet, "/__admin/state", nil)
	if err != nil {
		return fmt.Errorf("read Netris inventory before seeding provisioning V-Net: %w", err)
	}

	var state netrisFixtureInventoryState

	if err := json.Unmarshal(stateBody, &state); err != nil {
		return fmt.Errorf("decode Netris inventory before seeding provisioning V-Net: %w", err)
	}

	plan, err := buildNetrisFixtureProvisioningVNetPlan(hostNames, state)
	if err != nil {
		return err
	}

	if !plan.Changed {
		return nil
	}

	if plan.Create {
		return seedNetrisFixtureCollection(ctx, environment, netrisFixtureInventorySeed{
			Collection: "vnets",
			Objects: []map[string]any{{
				"name":  caasNetrisProvisioningVNet,
				"state": plan.State,
				"ports": plan.Ports,
			}},
		})
	}

	_, err = callNetrisFixtureAdmin(ctx, environment, http.MethodPost, "/__admin/update", map[string]any{
		"collection": "vnets",
		"id":         plan.ID,
		"fields": map[string]any{
			"ports": plan.Ports,
			"state": plan.State,
		},
	})
	if err != nil {
		return fmt.Errorf("add suite inventory ports to Netris provisioning V-Net: %w", err)
	}

	return nil
}

// buildNetrisFixtureProvisioningVNetPlan adds missing eth0 ports without replacing existing members.
func buildNetrisFixtureProvisioningVNetPlan(
	hostNames []string,
	state netrisFixtureInventoryState,
) (netrisFixtureProvisioningVNetPlan, error) {
	desiredPorts, err := netrisFixtureProvisioningVNetPorts(hostNames, state)
	if err != nil {
		return netrisFixtureProvisioningVNetPlan{}, err
	}

	for _, vnet := range state.Vnets {
		if vnet.Name == caasNetrisProvisioningVNet {
			return extendNetrisFixtureProvisioningVNet(vnet, desiredPorts)
		}
	}

	return netrisFixtureProvisioningVNetPlan{
		Create:  true,
		Changed: true,
		State:   "active",
		Ports:   desiredPorts,
	}, nil
}

// netrisFixtureProvisioningVNetPorts resolves each suite host's eth0 provider port.
func netrisFixtureProvisioningVNetPorts(
	hostNames []string,
	state netrisFixtureInventoryState,
) ([]netrisFixtureVNetPort, error) {
	serverIDs, _, _ := netrisFixtureInventoryIndexes(state)
	desiredPorts := make([]netrisFixtureVNetPort, 0, len(hostNames))
	seenPorts := make(map[int]bool, len(hostNames))

	for _, hostName := range hostNames {
		serverID, found := serverIDs[hostName]
		if !found {
			return nil, fmt.Errorf("netris server %s is not registered", hostName)
		}

		portID, found := netrisFixtureEth0PortID(state.ServerPorts[strconv.Itoa(serverID)])
		if !found {
			return nil, fmt.Errorf("netris server %s has no eth0 port", hostName)
		}

		if !seenPorts[portID] {
			seenPorts[portID] = true
			desiredPorts = append(desiredPorts, netrisFixtureVNetPort{ID: portID, State: "active", AccessMode: true})
		}
	}

	return desiredPorts, nil
}

// netrisFixtureEth0PortID returns a host's eth0 port identity when it is registered.
func netrisFixtureEth0PortID(ports []netrisFixturePort) (int, bool) {
	for _, port := range ports {
		if port.Port == "eth0" && port.ID != 0 {
			return port.ID, true
		}
	}

	return 0, false
}

// extendNetrisFixtureProvisioningVNet preserves existing ports and adds missing suite ports.
func extendNetrisFixtureProvisioningVNet(
	vnet netrisFixtureVNet,
	desiredPorts []netrisFixtureVNetPort,
) (netrisFixtureProvisioningVNetPlan, error) {
	if vnet.ID == 0 {
		return netrisFixtureProvisioningVNetPlan{}, fmt.Errorf("netris provisioning V-Net has no provider ID")
	}

	plan := netrisFixtureProvisioningVNetPlan{
		ID:    vnet.ID,
		State: "active",
		Ports: append([]netrisFixtureVNetPort(nil), vnet.Ports...),
	}
	plan.Changed = vnet.State != plan.State
	existingPorts := make(map[int]bool, len(vnet.Ports))

	for _, port := range vnet.Ports {
		existingPorts[port.ID] = true
	}

	for _, port := range desiredPorts {
		if existingPorts[port.ID] {
			continue
		}

		plan.Ports = append(plan.Ports, port)
		plan.Changed = true
	}

	return plan, nil
}

// seedNetrisFixtureCollection writes one collection through the loopback fixture admin API.
func seedNetrisFixtureCollection(
	ctx context.Context,
	environment *harness.Environment,
	seed netrisFixtureInventorySeed,
) error {
	_, err := callNetrisFixtureAdmin(ctx, environment, http.MethodPost, "/__admin/seed", map[string]any{
		"collection": seed.Collection,
		"objects":    seed.Objects,
	})
	if err != nil {
		return fmt.Errorf("seed Netris %s for CaaS inventory: %w", seed.Collection, err)
	}

	return nil
}

// SeedNetrisFixtureDHCPLease registers the simulated worker lease in the fake controller.
func SeedNetrisFixtureDHCPLease(
	ctx context.Context,
	environment *harness.Environment,
	subnetID string,
	hostName string,
	macAddress string,
	ipAddress string,
) error {
	stateBody, err := callNetrisFixtureAdmin(ctx, environment, http.MethodGet, "/__admin/state", nil)
	if err != nil {
		return fmt.Errorf("read Netris state before seeding DHCP lease: %w", err)
	}

	var state netrisFixtureInventoryState

	if err := json.Unmarshal(stateBody, &state); err != nil {
		return fmt.Errorf("decode Netris state before seeding DHCP lease: %w", err)
	}

	return seedNetrisFixtureLease(state, ctx, environment, subnetID, hostName, macAddress, ipAddress)
}

// seedNetrisFixtureLease adds one lease when the fake has no matching MAC yet.
func seedNetrisFixtureLease(
	state netrisFixtureInventoryState,
	ctx context.Context,
	environment *harness.Environment,
	subnetID string,
	hostName string,
	macAddress string,
	ipAddress string,
) error {
	if subnetID == "" || hostName == "" || macAddress == "" || net.ParseIP(ipAddress) == nil {
		return fmt.Errorf("netris fixture DHCP lease requires a subnet, host, MAC address, and valid IP address")
	}

	var ipamSubnetID int

	ipamSubnetName := "osac-sn-" + subnetID
	for _, subnet := range state.IPAMSubnets {
		if subnet.Name == ipamSubnetName {
			ipamSubnetID = subnet.ID
			break
		}
	}

	if ipamSubnetID == 0 {
		return fmt.Errorf("netris IPAM subnet %s is not registered", ipamSubnetName)
	}

	ipamID := strconv.Itoa(ipamSubnetID)
	for _, lease := range state.IPAMHosts[ipamID] {
		for _, mac := range lease.MAC {
			if strings.EqualFold(mac.Address, macAddress) {
				return nil
			}
		}
	}

	return seedNetrisFixtureCollection(ctx, environment, netrisFixtureInventorySeed{
		Collection: "ipam_hosts",
		Objects: []map[string]any{{
			"key": ipamID,
			"rows": []map[string]any{{
				"name": hostName, "address": ipAddress,
				"mac": []map[string]string{{"address": macAddress, "source": "dhcp", "state": "active"}},
			}},
		}},
	})
}

// ExpectTenantNetworkJobs verifies manager selection and job execution for a tenant's defaults.
func ExpectTenantNetworkJobs(
	ctx SpecContext,
	environment *harness.Environment,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	tenantID string,
	class *osacv1.NetworkClass,
) int {
	GinkgoHelper()

	var resources []osacv1.NetworkResourceObject

	Eventually(func(g Gomega) {
		var err error

		resources, err = DefaultNetworkResources(ctx, environment, tenantID)
		g.Expect(err).NotTo(HaveOccurred())
		expectTenantDefaultNetworkResourceKinds(g, resources, environment)

		if environment.NetworkingEnabled {
			expectTenantNetworkResourceManagers(g, resources, class)
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2*time.Minute).
		Should(Succeed(), "tenant default networking resources must be created")

	for _, resource := range resources {
		if !environment.NetworkingEnabled {
			expectNoNetworkJobs(ctx, executions, resource)
			continue
		}

		ExpectSuccessfulJobs(ctx, executions, resource, networkPlaybook, pods)
		ExpectNetworkManagerJobs(ctx, executions, resource)
	}

	agentlessVLAN := 0

	if environment.NetworkingEnabled && class.Spec.FabricManager == "netris" {
		ExpectNetrisFixtureState(ctx, environment, resources)
	}

	if environment.NetworkingEnabled && class.Spec.FabricManager == "agentless_net" {
		agentlessVLAN = ExpectAgentlessFixtureState(ctx, resources)
	}

	return agentlessVLAN
}

// expectTenantDefaultNetworkResourceKinds checks the complete default resource set for a tenant.
func expectTenantDefaultNetworkResourceKinds(
	g Gomega,
	resources []osacv1.NetworkResourceObject,
	environment *harness.Environment,
) {
	expected := []string{"VirtualNetwork", "Subnet", "SecurityGroup"}
	if environment.NetworkingEnabled {
		expected = append(expected, "ExternalIP", "NATGateway")
	}

	g.Expect(resources).To(HaveLen(len(expected)), "tenant must have all default networking resources")

	counts := make(map[string]int, len(expected))

	for _, resource := range resources {
		switch resource.(type) {
		case *osacv1.VirtualNetwork:
			counts["VirtualNetwork"]++
		case *osacv1.Subnet:
			counts["Subnet"]++
		case *osacv1.SecurityGroup:
			counts["SecurityGroup"]++
		case *osacv1.ExternalIP:
			counts["ExternalIP"]++
		case *osacv1.NATGateway:
			counts["NATGateway"]++
		}
	}

	for _, kind := range expected {
		g.Expect(counts[kind]).To(Equal(1), "tenant must have exactly one default %s", kind)
	}
}

// ExpectNetworkingTenantCleanup verifies manager delete jobs and natural hub resource cleanup.
func ExpectNetworkingTenantCleanup(
	ctx SpecContext,
	environment *harness.Environment,
	executions *awx.Installation,
	pods *awx.JobPodObserver,
	tenantID string,
	resources []osacv1.NetworkResourceObject,
	agentlessVLAN int,
) {
	GinkgoHelper()
	expectTenantDefaultNetworkResourceKinds(Default, resources, environment)

	for _, resource := range resources {
		if !environment.NetworkingEnabled {
			expectNoNetworkJobs(ctx, executions, resource)
			continue
		}

		expectNetworkDeleteJobs(ctx, executions, resource, pods)
	}

	Eventually(func(g Gomega) {
		remaining, err := DefaultNetworkResources(ctx, environment, tenantID)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(remaining).To(BeEmpty(), "tenant networking resources must be removed after tenant deletion")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3*time.Minute).
		Should(Succeed(), "OSAC must naturally remove the deleted tenant's networking resources")

	switch networkFabricManager(resources) {
	case "netris":
		ExpectNetrisFixtureCleanup(ctx, environment, resources)
	case "agentless_net":
		ExpectAgentlessFixtureCleanup(ctx, resources, agentlessVLAN)
	}
}

// ExpectNetworkProviderCleanup verifies this test's provider objects were removed.
func ExpectNetworkProviderCleanup(
	ctx SpecContext,
	environment *harness.Environment,
	executions *awx.Installation,
	class *osacv1.NetworkClass,
	resources []osacv1.NetworkResourceObject,
	agentlessVLAN int,
) {
	GinkgoHelper()

	if !environment.NetworkingEnabled || len(resources) == 0 {
		return
	}

	if class == nil {
		Fail("cannot verify provider cleanup without a NetworkClass")
		return
	}

	switch class.Spec.FabricManager {
	case "netris":
		ExpectNetrisFixtureCleanup(ctx, environment, resources)
	case "agentless_net":
		ExpectAgentlessFixtureCleanup(ctx, resources, agentlessVLAN)
	default:
		Fail(fmt.Sprintf("cannot verify cleanup for unsupported fabric %q", class.Spec.FabricManager))
	}
}

// networkFabricManager returns the Fabric Manager recorded on a tenant's resources.
func networkFabricManager(resources []osacv1.NetworkResourceObject) string {
	GinkgoHelper()

	for _, resource := range resources {
		managers := resource.GetNetworkManagers()
		if managers != nil && managers.Fabric != nil {
			return managers.Fabric.Name
		}
	}

	return ""
}

func expectNoNetworkJobs(ctx SpecContext, executions *awx.Installation, resource osacv1.NetworkResourceObject) {
	GinkgoHelper()

	jobs, err := executions.JobsForResource(ctx, resource, networkPlaybook)
	Expect(err).NotTo(HaveOccurred())
	Expect(jobs).To(BeEmpty(), "disabled provisioning must not launch manager jobs for %s", resource.GetName())
}

func expectNetworkDeleteJobs(
	ctx SpecContext,
	executions *awx.Installation,
	resource osacv1.NetworkResourceObject,
	pods *awx.JobPodObserver,
) {
	GinkgoHelper()

	task, supported := networkDeleteTask(resource)
	Expect(supported).To(BeTrue(), "unsupported network resource type %T", resource)

	if !supported {
		return
	}

	expected := networkDeleteManagerSet(resource)
	Expect(expected).NotTo(BeEmpty(), "the resource must record its selected managers")

	Eventually(func(g Gomega) {
		jobs, err := executions.JobsForResource(ctx, resource, networkPlaybook)
		g.Expect(err).NotTo(HaveOccurred())

		succeeded := map[string]bool{}

		for _, job := range jobs {
			var input struct {
				JobVars struct {
					Task    string `json:"task"`
					Manager struct {
						Name string `json:"name"`
					} `json:"manager"`
				} `json:"osac_job_vars"`
			}

			g.Expect(json.Unmarshal([]byte(job.ExtraVars), &input)).To(Succeed())

			if input.JobVars.Task != task {
				continue
			}

			g.Expect(expected).To(HaveKey(input.JobVars.Manager.Name),
				"delete job %d must use a selected manager", job.ID)

			if job.Status == "successful" {
				succeeded[input.JobVars.Manager.Name] = true
			}

			g.Expect(job.Status).NotTo(BeElementOf("failed", "error", "canceled"),
				"network delete job %d must succeed", job.ID)
		}

		for manager := range expected {
			g.Expect(succeeded[manager]).To(BeTrue(), "%s must complete %s", manager, task)
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3*time.Minute).
		Should(Succeed(), "network manager delete jobs must finish for %s", resource.GetName())

	ExpectSuccessfulJobs(ctx, executions, resource, networkPlaybook, pods)
}

// networkDeleteManagerSet returns the managers that run the delete task.
// Physical attachments are detached by the Fabric Manager only; overlay
// attachments are deleted by both the Fabric and Kubernetes Managers.
func networkDeleteManagerSet(resource osacv1.NetworkResourceObject) map[string]bool {
	expected := managerNameSet(resource)

	attachment, ok := resource.(*osacv1.NetworkAttachment)
	if !ok || attachment.Spec.Interface.Type != osacv1.NetworkInterfacePhysical {
		return expected
	}

	managers := attachment.GetNetworkManagers()
	if managers == nil || managers.Fabric == nil {
		return map[string]bool{}
	}

	return map[string]bool{managers.Fabric.Name: true}
}

// ExpectNetworkManagerJobs requires a successful create task from every assigned manager.
func ExpectNetworkManagerJobs(
	ctx context.Context,
	executions *awx.Installation,
	resource osacv1.NetworkResourceObject,
) {
	GinkgoHelper()

	task, ok := networkCreateTask(resource)
	Expect(ok).To(BeTrue(), "unsupported default network resource type %T", resource)

	if !ok {
		return
	}

	expected := managerNames(resource)

	Expect(expected).NotTo(BeEmpty(),
		"%s must have at least one selected network manager", resource.GetName())

	expectedManagers := managerNameSet(resource)

	Eventually(func(g Gomega) {
		jobs, err := executions.JobsForResource(ctx, resource, networkPlaybook)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(jobs).NotTo(BeEmpty(), "network create jobs must identify %s", resource.GetName())

		succeeded := make(map[string]bool, len(expectedManagers))

		for _, job := range jobs {
			var input struct {
				JobVars struct {
					Task    string `json:"task"`
					Manager struct {
						Name string `json:"name"`
					} `json:"manager"`
				} `json:"osac_job_vars"`
			}

			if err := json.Unmarshal([]byte(job.ExtraVars), &input); err != nil {
				g.Expect(err).NotTo(HaveOccurred(), "network job %d must include its manager and task", job.ID)
				continue
			}

			g.Expect(input.JobVars.Task).To(Equal(task), "network job %d must run the resource create task", job.ID)
			manager := input.JobVars.Manager.Name
			g.Expect(expectedManagers).To(HaveKey(manager), "network job %d must use a selected manager", job.ID)

			switch job.Status {
			case "successful":
				succeeded[manager] = true
			case "failed", "error", "canceled":
				g.Expect(job.Status).To(Equal("successful"), "network job %d for %s must succeed", job.ID, manager)
			}
		}

		for _, manager := range expected {
			g.Expect(succeeded[manager]).To(BeTrue(), "%s must have a successful %s job", manager, task)
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2*time.Minute).
		Should(Succeed(), "every selected manager must complete the create task for %s", resource.GetName())
}

func managerNames(resource osacv1.NetworkResourceObject) []string {
	managers := resource.GetNetworkManagers()
	names := make([]string, 0, 2)
	if managers == nil {
		return names
	}

	if managers.Fabric != nil {
		names = append(names, managers.Fabric.Name)
	}

	if managers.Kubernetes != nil {
		names = append(names, managers.Kubernetes.Name)
	}

	return names
}

func managerNameSet(resource osacv1.NetworkResourceObject) map[string]bool {
	names := managerNames(resource)
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}

	return set
}

// networkCreateTask returns the create task used for one default networking resource.
func networkCreateTask(resource osacv1.NetworkResourceObject) (string, bool) {
	switch resource.(type) {
	case *osacv1.VirtualNetwork:
		return "create_virtual_network", true
	case *osacv1.Subnet:
		return "create_subnet", true
	case *osacv1.SecurityGroup:
		return "create_security_group", true
	case *osacv1.ExternalIP:
		return "create_external_ip", true
	case *osacv1.NATGateway:
		return "create_nat_gateway", true
	default:
		return "", false
	}
}

// networkDeleteTask returns the manager task dispatched when a network resource is removed.
func networkDeleteTask(resource osacv1.NetworkResourceObject) (string, bool) {
	switch resource.(type) {
	case *osacv1.NetworkAttachment:
		return "delete_network_attachment", true
	case *osacv1.VirtualNetwork:
		return "delete_virtual_network", true
	case *osacv1.Subnet:
		return "delete_subnet", true
	case *osacv1.SecurityGroup:
		return "delete_security_group", true
	case *osacv1.ExternalIP:
		return "delete_external_ip", true
	case *osacv1.NATGateway:
		return "delete_nat_gateway", true
	default:
		return "", false
	}
}

// expectTenantNetworkResourceManagers checks each default resource's manager selection.
func expectTenantNetworkResourceManagers(
	g Gomega,
	resources []osacv1.NetworkResourceObject,
	class *osacv1.NetworkClass,
) {
	for _, resource := range resources {
		managers := resource.GetNetworkManagers()
		g.Expect(managers).NotTo(BeNil(), "%s must record its selected managers", resource.GetName())
		g.Expect(managers.Fabric).NotTo(BeNil())
		g.Expect(managers.Fabric.Name).To(Equal(class.Spec.FabricManager))

		if class.Spec.K8sManager == "" {
			g.Expect(managers.Kubernetes).To(BeNil())
			continue
		}

		if class.Spec.K8sManager == "cudn_evpn" && cudnEvpnHasNoTask(resource) {
			g.Expect(managers.Kubernetes).To(BeNil(), "%T has no cudn_evpn task", resource)
			continue
		}

		g.Expect(managers.Kubernetes).NotTo(BeNil())
		g.Expect(managers.Kubernetes.Name).To(Equal(class.Spec.K8sManager))
	}
}

// cudnEvpnHasNoTask identifies default resources without a cudn_evpn task.
func cudnEvpnHasNoTask(resource osacv1.NetworkResourceObject) bool {
	switch resource.(type) {
	case *osacv1.ExternalIP, *osacv1.NATGateway:
		return true
	default:
		return false
	}
}

// ExpectAgentlessFixtureState verifies test-owned resources and returns their assigned Subnet VLAN.
// Optional access ports scope the switch baseline to those owned by a parallel test process.
func ExpectAgentlessFixtureState(
	ctx SpecContext,
	resources []osacv1.NetworkResourceObject,
	ownedAccessPorts ...string,
) int {
	GinkgoHelper()

	providerIDs := agentlessResourceIDs(resources)
	Expect(providerIDs.VirtualNetworks).NotTo(BeEmpty(), "the test must own a VirtualNetwork")
	Expect(providerIDs.Subnets).To(HaveLen(1), "the test must own one Subnet")

	database := readAgentlessFixtureFile(ctx, "caas/network.sqlite3")
	providerState := inspectAgentlessProviderState(ctx, database, providerIDs)

	for id, ready := range providerState.VirtualNetworks {
		Expect(ready).To(BeTrue(), "AgentlessNet must retain the test VirtualNetwork %s", id)
	}

	for id, state := range providerState.Subnets {
		Expect(state).NotTo(BeNil(), "AgentlessNet must retain the test Subnet %s", id)
		Expect(state.Phase).To(Equal("ready"), "AgentlessNet Subnet %s must be ready", id)
	}

	for id, exists := range providerState.ExternalIPs {
		Expect(exists).To(BeTrue(), "AgentlessNet must retain the test ExternalIP %s", id)
	}

	for id, state := range providerState.Attachments {
		Expect(state).NotTo(BeNil(), "AgentlessNet must retain the test ExternalIPAttachment %s", id)
		Expect(state.Phase).To(Equal("ready"), "AgentlessNet ExternalIPAttachment %s must be ready", id)
	}

	for id, exists := range providerState.NATGateways {
		Expect(exists).To(BeTrue(), "AgentlessNet must retain the test NATGateway %s", id)
	}

	var subnetVLAN int

	for _, state := range providerState.Subnets {
		subnetVLAN = state.VLANID
	}

	Expect(subnetVLAN).To(BeNumerically(">", 0), "the test Subnet must receive an AgentlessNet VLAN")

	body := readAgentlessFixtureFile(ctx, "caas/switch.json")

	var state struct {
		Ports      map[string][]int `json:"ports"`
		VLANs      []int            `json:"vlans"`
		TrunkPorts []string         `json:"trunk_ports"`
		TrunkVLANs map[string][]int `json:"trunk_vlans"`
	}

	Expect(json.Unmarshal(body, &state)).To(Succeed())

	expectedPorts := map[string][]int{"swp1": {30}, "swp2": {30}, "swp3": {200}}

	if len(ownedAccessPorts) == 0 {
		for port := 4; port <= 11; port++ {
			expectedPorts[fmt.Sprintf("swp%d", port)] = []int{30}
		}
	} else {
		for _, port := range ownedAccessPorts {
			expectedPorts[port] = []int{30}
		}
	}

	if len(ownedAccessPorts) == 0 {
		Expect(state.Ports).To(Equal(expectedPorts), "default Subnet setup must preserve the seeded access-port VLANs")
	} else {
		for port, vlans := range expectedPorts {
			Expect(state.Ports[port]).To(Equal(vlans),
				"default Subnet setup must preserve the seeded VLANs on %s", port)
		}
	}

	Expect(state.VLANs).To(ContainElement(subnetVLAN), "default Subnet setup must create its allocated VLAN")
	Expect(state.TrunkPorts).To(Equal([]string{"swp100"}), "default Subnet setup must configure the declared trunk")
	Expect(state.TrunkVLANs["swp100"]).To(ContainElement(subnetVLAN),
		"the declared trunk must carry the VLAN assigned to the test Subnet")

	AddReportEntry("AgentlessNet fixture switch state", map[string]any{
		"testSubnetVLAN": subnetVLAN, "vlans": state.VLANs,
		"trunkPorts": state.TrunkPorts, "trunkVlans": state.TrunkVLANs,
	})

	return subnetVLAN
}

// ExpectAgentlessAccessPortsVLAN waits until the selected fixture ports have the expected VLAN.
func ExpectAgentlessAccessPortsVLAN(ctx context.Context, ports []string, vlan int) {
	GinkgoHelper()
	Expect(ports).NotTo(BeEmpty())

	Eventually(func(g Gomega) {
		var state struct {
			Ports map[string][]int `json:"ports"`
		}

		g.Expect(json.Unmarshal(readAgentlessFixtureFile(ctx, "caas/switch.json"), &state)).To(Succeed())

		for _, port := range ports {
			g.Expect(state.Ports[port]).To(Equal([]int{vlan}),
				"AgentlessNet port %s must be on VLAN %d", port, vlan)
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3 * time.Minute).Should(Succeed())
}

type agentlessProviderIDs struct {
	VirtualNetworks       []string `json:"virtual_networks"`
	Subnets               []string `json:"subnets"`
	ExternalIPs           []string `json:"external_ips"`
	ExternalIPAttachments []string `json:"external_ip_attachments"`
	NATGateways           []string `json:"nat_gateways"`
}

type agentlessSubnetState struct {
	VLANID int    `json:"vlan_id"`
	Phase  string `json:"phase"`
}

type agentlessAttachmentState struct {
	Phase string `json:"phase"`
}

type agentlessProviderState struct {
	VirtualNetworks map[string]bool                      `json:"virtual_networks"`
	Subnets         map[string]*agentlessSubnetState     `json:"subnets"`
	ExternalIPs     map[string]bool                      `json:"external_ips"`
	Attachments     map[string]*agentlessAttachmentState `json:"external_ip_attachments"`
	NATGateways     map[string]bool                      `json:"nat_gateways"`
}

// agentlessEndpointIDs keeps the unused provider collections as JSON arrays.
func agentlessEndpointIDs(apiID, attachmentID string) agentlessProviderIDs {
	return agentlessProviderIDs{
		VirtualNetworks:       []string{},
		Subnets:               []string{},
		ExternalIPs:           []string{apiID},
		ExternalIPAttachments: []string{attachmentID},
		NATGateways:           []string{},
	}
}

// agentlessResourceIDs collects API IDs from the tenant resources under test.
func agentlessResourceIDs(resources []osacv1.NetworkResourceObject) agentlessProviderIDs {
	GinkgoHelper()

	ids := agentlessProviderIDs{
		VirtualNetworks:       []string{},
		Subnets:               []string{},
		ExternalIPs:           []string{},
		ExternalIPAttachments: []string{},
		NATGateways:           []string{},
	}

	for _, resource := range resources {
		switch resource.(type) {
		case *osacv1.VirtualNetwork:
			ids.VirtualNetworks = append(ids.VirtualNetworks, networkResourceID(resource, "virtualnetwork"))
		case *osacv1.Subnet:
			ids.Subnets = append(ids.Subnets, networkResourceID(resource, "subnet"))
		case *osacv1.ExternalIP:
			ids.ExternalIPs = append(ids.ExternalIPs, networkResourceID(resource, "externalip"))
		case *osacv1.ExternalIPAttachment:
			ids.ExternalIPAttachments = append(ids.ExternalIPAttachments,
				networkResourceID(resource, "externalipattachment"))
		case *osacv1.NATGateway:
			ids.NATGateways = append(ids.NATGateways, networkResourceID(resource, "natgateway"))
		}
	}

	return ids
}

// networkResourceID returns a networking API ID from the label OSAC puts on its hub resource.
func networkResourceID(resource osacv1.NetworkResourceObject, kind string) string {
	GinkgoHelper()

	id := resource.GetLabels()["osac.openshift.io/"+kind+"-uuid"]
	Expect(id).NotTo(BeEmpty(), "%s must carry its OSAC API ID label", resource.GetName())

	return id
}

// readAgentlessFixtureFile reads shared provider state from the selected Kind node.
func readAgentlessFixtureFile(ctx context.Context, relativePath string) []byte {
	GinkgoHelper()

	containerTool := os.Getenv("CONTAINER_TOOL")
	clusterName := os.Getenv("KIND_CLUSTER_NAME")
	nodePath := os.Getenv("AGENTLESS_FIXTURE_NODE_PATH")

	Expect(containerTool).To(BeElementOf("podman", "docker"),
		"CONTAINER_TOOL must select podman or docker")
	Expect(clusterName).To(MatchRegexp(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`),
		"the Makefile must select a valid Kind cluster name")
	Expect(nodePath).To(Equal("/osac-agentless-fixture"),
		"the Makefile must set the fixed AgentlessNet node path")
	Expect(relativePath).To(BeElementOf("caas/network.sqlite3", "caas/switch.json"),
		"only known AgentlessNet fixture files may be read")

	switch containerTool {
	case "podman":
		return readAgentlessFixtureFileWithRuntime(ctx, "podman", clusterName, nodePath, relativePath)
	case "docker":
		return readAgentlessFixtureFileWithRuntime(ctx, "docker", clusterName, nodePath, relativePath)
	default:
		Fail("CONTAINER_TOOL must select podman or docker")
		return nil
	}
}

func readAgentlessFixtureFileWithRuntime(
	ctx context.Context,
	runtime string,
	clusterName string,
	nodePath string,
	relativePath string,
) []byte {
	GinkgoHelper()

	// #nosec G204 G702 -- fixed runtime, validated data arguments, and no shell are used.
	command := exec.CommandContext(ctx, runtime, "exec", "--user", "0",
		clusterName+"-control-plane", "cat", "--", nodePath+"/"+relativePath)
	body, err := command.Output()
	Expect(err).NotTo(HaveOccurred(), "read AgentlessNet provider state from the Kind node")

	return body
}

// inspectAgentlessProviderState reads the requested API IDs from the provider's SQLite database.
func inspectAgentlessProviderState(
	ctx context.Context,
	database []byte,
	ids agentlessProviderIDs,
) agentlessProviderState {
	GinkgoHelper()

	idsJSON, err := json.Marshal(ids)
	Expect(err).NotTo(HaveOccurred(), "encode test resource IDs for the AgentlessNet state query")

	const query = `
import json, sqlite3, sys, tempfile
ids = json.loads(sys.argv[1])
with tempfile.NamedTemporaryFile() as file:
    file.write(sys.stdin.buffer.read())
    file.flush()
    db = sqlite3.connect(file.name)
    result = {}
    for table, result_key, resource_ids in (
        ("virtual_networks", "virtual_networks", ids["virtual_networks"]),
        ("subnets", "subnets", ids["subnets"]),
        ("external_ips", "external_ips", ids["external_ips"]),
        ("attachments", "external_ip_attachments", ids["external_ip_attachments"]),
        ("nat_gateways", "nat_gateways", ids["nat_gateways"]),
    ):
        result[result_key] = {}
        for resource_id in resource_ids:
            columns = "vlan_id, phase" if table == "subnets" else "phase" if table == "attachments" else "1"
            row = db.execute(f"SELECT {columns} FROM {table} WHERE uid = ?", (resource_id,)).fetchone()
            if table == "subnets":
                result[result_key][resource_id] = None if row is None else {"vlan_id": row[0], "phase": row[1]}
            elif table == "attachments":
                result[result_key][resource_id] = None if row is None else {"phase": row[0]}
            else:
                result[result_key][resource_id] = row is not None
    print(json.dumps(result))
`

	// #nosec G204 -- the script is fixed; resource IDs are data and SQL uses bound parameters.
	command := exec.CommandContext(ctx, "python3", "-c", query, string(idsJSON))
	command.Stdin = bytes.NewReader(database)
	output, err := command.Output()
	Expect(err).NotTo(HaveOccurred(), "query AgentlessNet state for the test resource IDs")

	var state agentlessProviderState

	Expect(json.Unmarshal(output, &state)).To(Succeed(), "decode the AgentlessNet provider state query")

	return state
}

// ExpectAgentlessFixtureCleanup verifies test-owned rows and switch VLANs were removed.
func ExpectAgentlessFixtureCleanup(
	ctx SpecContext,
	resources []osacv1.NetworkResourceObject,
	subnetVLAN int,
) {
	GinkgoHelper()

	providerIDs := agentlessResourceIDs(resources)
	if len(providerIDs.VirtualNetworks) == 0 &&
		len(providerIDs.Subnets) == 0 &&
		len(providerIDs.ExternalIPs) == 0 &&
		len(providerIDs.ExternalIPAttachments) == 0 &&
		len(providerIDs.NATGateways) == 0 {
		return
	}

	Eventually(func(g Gomega) {
		database := readAgentlessFixtureFile(ctx, "caas/network.sqlite3")
		providerState := inspectAgentlessProviderState(ctx, database, providerIDs)

		for id, exists := range providerState.VirtualNetworks {
			g.Expect(exists).To(BeFalse(), "AgentlessNet must remove the test VirtualNetwork %s", id)
		}

		for id, state := range providerState.Subnets {
			g.Expect(state).To(BeNil(), "AgentlessNet must remove the test Subnet %s", id)
		}

		for id, exists := range providerState.ExternalIPs {
			g.Expect(exists).To(BeFalse(), "AgentlessNet must remove the test ExternalIP %s", id)
		}

		for id, state := range providerState.Attachments {
			g.Expect(state).To(BeNil(), "AgentlessNet must remove the test ExternalIPAttachment %s", id)
		}

		for id, exists := range providerState.NATGateways {
			g.Expect(exists).To(BeFalse(), "AgentlessNet must remove the test NATGateway %s", id)
		}

		if subnetVLAN == 0 {
			return
		}

		body := readAgentlessFixtureFile(ctx, "caas/switch.json")

		var state struct {
			TrunkVLANs map[string][]int `json:"trunk_vlans"`
		}

		g.Expect(json.Unmarshal(body, &state)).To(Succeed())
		g.Expect(state.TrunkVLANs["swp100"]).NotTo(ContainElement(subnetVLAN),
			"the declared trunk must release the test Subnet's VLAN after deletion")
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3*time.Minute).
		Should(Succeed(), "AgentlessNet must remove this test's provider objects and release its VLAN")
}

// ExpectNetrisFixtureState confirms test-owned resources exist in the fake controller.
func ExpectNetrisFixtureState(
	ctx SpecContext,
	environment *harness.Environment,
	resources []osacv1.NetworkResourceObject,
) {
	GinkgoHelper()

	state, err := readNetrisFixtureState(ctx, environment)
	Expect(err).NotTo(HaveOccurred(), "read the Netris fixture's recorded state")

	if err != nil {
		return
	}

	expected := netrisResourceNames(resources)
	actual, err := matchingNetrisResourceNames(state, expected)
	Expect(err).NotTo(HaveOccurred(), "decode Netris objects for the test resources")

	if err != nil {
		return
	}

	for collection, names := range expected {
		Expect(actual[collection]).To(HaveLen(len(names)),
			"successful Netris jobs must create one of this test's %s objects per resource", collection)

		for _, name := range names {
			Expect(actual[collection]).To(ContainElement(name),
				"successful Netris jobs must create %s for this test", name)
		}
	}

	AddReportEntry("Netris fixture resources", expected)
}

// ExpectManagedEndpointProviderState checks observed API and attachment objects in the selected fake provider.
func ExpectManagedEndpointProviderState(
	ctx context.Context,
	environment *harness.Environment,
	fabricManager string,
	externalIP *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
) {
	GinkgoHelper()

	apiID := networkResourceID(externalIP, "externalip")
	attachmentID := networkResourceID(attachment, "externalipattachment")

	switch fabricManager {
	case "netris":
		state, err := readNetrisFixtureState(ctx, environment)
		Expect(err).NotTo(HaveOccurred(), "read the Netris fixture's recorded state")

		if err != nil {
			return
		}

		actual, err := matchingNetrisResourceNames(state, map[string][]string{
			"ipam_subnets": {"osac-eip-" + apiID},
			"nats":         {"osac-eipa-" + attachmentID},
		})
		Expect(err).NotTo(HaveOccurred(), "decode Netris endpoint objects")

		if err == nil {
			Expect(actual["ipam_subnets"]).To(ConsistOf("osac-eip-" + apiID))
			Expect(actual["nats"]).To(ConsistOf("osac-eipa-" + attachmentID))
		}
	case "agentless_net":
		database := readAgentlessFixtureFile(ctx, "caas/network.sqlite3")
		state := inspectAgentlessProviderState(ctx, database, agentlessEndpointIDs(apiID, attachmentID))
		Expect(state.ExternalIPs[apiID]).To(BeTrue(), "AgentlessNet must retain the automatic API ExternalIP")
		Expect(state.Attachments[attachmentID]).NotTo(BeNil(),
			"AgentlessNet must retain the automatic API ExternalIPAttachment")

		if state.Attachments[attachmentID] != nil {
			Expect(state.Attachments[attachmentID].Phase).To(Equal("ready"))
		}
	default:
		Fail("unsupported managed endpoint Fabric Manager: " + fabricManager)
	}
}

// ExpectManagedEndpointProviderCleanup waits for the fake provider to release endpoint state after cluster deletion.
func ExpectManagedEndpointProviderCleanup(
	ctx context.Context,
	environment *harness.Environment,
	fabricManager string,
	externalIP *osacv1.ExternalIP,
	attachment *osacv1.ExternalIPAttachment,
) {
	GinkgoHelper()

	apiID := networkResourceID(externalIP, "externalip")
	attachmentID := networkResourceID(attachment, "externalipattachment")

	switch fabricManager {
	case "netris":
		Eventually(func(g Gomega) {
			state, err := readNetrisFixtureState(ctx, environment)
			g.Expect(err).NotTo(HaveOccurred(), "read Netris state after cluster deletion")

			if err != nil {
				return
			}

			actual, err := matchingNetrisResourceNames(state, map[string][]string{
				"ipam_subnets": {"osac-eip-" + apiID},
				"nats":         {"osac-eipa-" + attachmentID},
			})
			g.Expect(err).NotTo(HaveOccurred(), "decode Netris endpoint objects after cluster deletion")

			if err == nil {
				g.Expect(actual["ipam_subnets"]).To(BeEmpty())
				g.Expect(actual["nats"]).To(BeEmpty())
			}
		}).WithContext(ctx).WithPolling(time.Second).Should(Succeed(),
			"Netris must release the automatic API ExternalIP and attachment")
	case "agentless_net":
		Eventually(func(g Gomega) {
			database := readAgentlessFixtureFile(ctx, "caas/network.sqlite3")
			state := inspectAgentlessProviderState(ctx, database, agentlessEndpointIDs(apiID, attachmentID))
			g.Expect(state.ExternalIPs[apiID]).To(BeFalse())
			g.Expect(state.Attachments[attachmentID]).To(BeNil())
		}).WithContext(ctx).WithPolling(time.Second).Should(Succeed(),
			"AgentlessNet must release the automatic API ExternalIP and attachment")
	default:
		Fail("unsupported managed endpoint Fabric Manager: " + fabricManager)
	}
}

// ExpectNetrisFixtureCleanup verifies provider objects created for this tenant were removed.
func ExpectNetrisFixtureCleanup(
	ctx SpecContext,
	environment *harness.Environment,
	resources []osacv1.NetworkResourceObject,
) {
	GinkgoHelper()

	expected := netrisResourceNames(resources)

	Eventually(func(g Gomega) {
		state, err := readNetrisFixtureState(ctx, environment)
		g.Expect(err).NotTo(HaveOccurred(), "read Netris state after the tenant delete")

		if err != nil {
			return
		}

		actual, err := matchingNetrisResourceNames(state, expected)
		g.Expect(err).NotTo(HaveOccurred(), "decode Netris objects for the test resources")

		if err != nil {
			return
		}

		for collection := range expected {
			g.Expect(actual[collection]).To(BeEmpty(),
				"Netris must remove this tenant's %s objects", collection)
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(3*time.Minute).
		Should(Succeed(), "Netris must remove this tenant's provider objects")
}

type netrisFixtureObject struct {
	Name string `json:"name"`
}

// netrisResourceNames maps the test resources to the Netris names produced from their API IDs.
func netrisResourceNames(resources []osacv1.NetworkResourceObject) map[string][]string {
	GinkgoHelper()

	expected := make(map[string][]string)

	for _, resource := range resources {
		switch resource := resource.(type) {
		case *osacv1.VirtualNetwork:
			id := networkResourceID(resource, "virtualnetwork")
			expected["vpcs"] = append(expected["vpcs"], "osac-vn-"+id)
			expected["allocations"] = append(expected["allocations"], "osac-vn-"+id)
		case *osacv1.Subnet:
			id := networkResourceID(resource, "subnet")
			expected["ipam_subnets"] = append(expected["ipam_subnets"], "osac-sn-"+id)
			expected["vnets"] = append(expected["vnets"], "osac-sn-"+id)
		case *osacv1.ExternalIP:
			id := networkResourceID(resource, "externalip")
			expected["ipam_subnets"] = append(expected["ipam_subnets"], "osac-eip-"+id)
		case *osacv1.NATGateway:
			id := networkResourceID(resource, "natgateway")
			expected["nats"] = append(expected["nats"], "osac-natgw-"+id)
		}
	}

	Expect(expected).NotTo(BeEmpty(), "test resources must identify Netris objects")

	return expected
}

// matchingNetrisResourceNames returns only provider names derived from the test resources.
func matchingNetrisResourceNames(
	state map[string]json.RawMessage,
	expected map[string][]string,
) (map[string][]string, error) {
	actual := make(map[string][]string, len(expected))
	for collection, expectedNames := range expected {
		var objects []netrisFixtureObject

		if err := json.Unmarshal(state[collection], &objects); err != nil {
			return nil, fmt.Errorf("read Netris %s: %w", collection, err)
		}

		for _, object := range objects {
			for _, name := range expectedNames {
				if object.Name == name {
					actual[collection] = append(actual[collection], object.Name)
				}
			}
		}
	}

	return actual, nil
}

// readNetrisFixtureState returns the fake controller's current resource collections.
func readNetrisFixtureState(
	ctx context.Context,
	environment *harness.Environment,
) (map[string]json.RawMessage, error) {
	admin, err := netrisFixtureAdminConnection(ctx, environment)
	if err != nil {
		return nil, err
	}
	defer admin.stop()

	stateBody, err := getNetrisFixtureAdmin(ctx, admin.port, admin.serverName, admin.caPEM, "/__admin/state")
	if err != nil {
		return nil, fmt.Errorf("get the Netris fixture state: %w", err)
	}

	var state map[string]json.RawMessage

	if err := json.Unmarshal(stateBody, &state); err != nil {
		return nil, fmt.Errorf("decode the Netris fixture state: %w", err)
	}

	return state, nil
}

// callNetrisFixtureAdmin sends a scoped request through the fixture's verified HTTPS port-forward.
func callNetrisFixtureAdmin(
	ctx context.Context,
	environment *harness.Environment,
	method string,
	path string,
	value any,
) ([]byte, error) {
	admin, err := netrisFixtureAdminConnection(ctx, environment)
	if err != nil {
		return nil, err
	}
	defer admin.stop()

	return requestNetrisFixtureAdmin(ctx, method, admin.port, admin.serverName, admin.caPEM, path, value)
}

// getNetrisFixtureAdmin calls one of the loopback-only fake-controller endpoints.
func getNetrisFixtureAdmin(
	ctx context.Context,
	port int,
	serverName string,
	caPEM []byte,
	path string,
) ([]byte, error) {
	return requestNetrisFixtureAdmin(ctx, http.MethodGet, port, serverName, caPEM, path, nil)
}

// postNetrisFixtureAdmin sends a scoped mutation to the loopback-only Netris fixture.
func postNetrisFixtureAdmin(
	ctx context.Context,
	port int,
	serverName string,
	caPEM []byte,
	path string,
	body any,
) ([]byte, error) {
	return requestNetrisFixtureAdmin(ctx, http.MethodPost, port, serverName, caPEM, path, body)
}

// requestNetrisFixtureAdmin uses only the fixture's read and scoped mutation endpoints.
func requestNetrisFixtureAdmin(
	ctx context.Context,
	method string,
	port int,
	serverName string,
	caPEM []byte,
	path string,
	body any,
) ([]byte, error) {
	allowed := (method == http.MethodGet && (path == "/__admin/state" || path == "/__admin/calls")) ||
		(method == http.MethodPost && (path == "/__admin/seed" || path == "/__admin/remove" || path == "/__admin/update"))
	if !allowed {
		return nil, fmt.Errorf("unsupported netris fixture admin method and path")
	}

	rawURL := (&url.URL{Scheme: "https", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}).String()

	target, err := localNetrisAdminURL(rawURL, path)
	if err != nil {
		return nil, err
	}

	var requestBody io.Reader

	if body != nil {
		encoded, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			return nil, fmt.Errorf("encode Netris fixture admin request: %w", marshalErr)
		}

		requestBody = bytes.NewReader(encoded)
	}

	// #nosec G704 -- target is reconstructed as a loopback URL by localNetrisAdminURL.
	request, err := http.NewRequestWithContext(ctx, method, target, requestBody)
	if err != nil {
		return nil, err
	}

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	if len(caPEM) == 0 {
		return nil, fmt.Errorf("netris fixture admin CA certificate is not configured")
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("parse Netris fixture admin CA certificate")
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
			ServerName: serverName,
		}},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	// #nosec G704 -- target is fixed to loopback and redirects are disabled.
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("netris fixture admin request returned HTTP %d", response.StatusCode)
	}

	return io.ReadAll(response.Body)
}

// startNetrisAdminPortForward forwards the installed fixture Service to a free loopback port.
func startNetrisAdminPortForward(ctx context.Context, namespace string) (int, func(), error) {
	return startFixtureAdminPortForward(ctx, namespace, "caas-it-netris-fake", 8080)
}

// startRFC2136AdminPortForward forwards the local authoritative DNS fixture's observation API.
func startRFC2136AdminPortForward(ctx context.Context, namespace string) (int, func(), error) {
	return startFixtureAdminPortForward(ctx, namespace, "caas-it-rfc2136-fake", 8080)
}

// startFixtureAdminPortForward forwards one installed fixture Service to a loopback port.
func startFixtureAdminPortForward(
	ctx context.Context,
	namespace string,
	service string,
	servicePort uint16,
) (int, func(), error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, fmt.Errorf("select local port for %s fixture: %w", service, err)
	}

	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return 0, nil, fmt.Errorf("release local Netris fixture port: %w", err)
	}

	forwardCtx, cancel := context.WithCancel(ctx)
	// #nosec G204 -- exec passes fixed kubectl arguments without a shell.
	command := exec.CommandContext(forwardCtx, "kubectl", "--namespace", namespace,
		"port-forward", "--address", "127.0.0.1", "service/"+service, fmt.Sprintf("%d:%d", port, servicePort))

	command.Stdout = io.Discard

	var stderr bytes.Buffer

	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		cancel()
		return 0, nil, fmt.Errorf("start %s fixture port-forward: %w", service, err)
	}

	waitCh := make(chan error, 1)
	waitDone := make(chan struct{})

	go func() {
		waitCh <- command.Wait()

		close(waitDone)
	}()

	stop := func() {
		cancel()

		<-waitDone
	}

	deadline := time.NewTimer(10 * time.Second)

	defer deadline.Stop()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		dialer := net.Dialer{Timeout: 100 * time.Millisecond}

		connection, dialErr := dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if dialErr == nil {
			_ = connection.Close()
			return port, stop, nil
		}

		select {
		case waitErr := <-waitCh:
			cancel()

			stderrText := strings.TrimSpace(stderr.String())
			if stderrText != "" {
				return 0, nil, fmt.Errorf("%s fixture port-forward exited: %w: %s", service, waitErr, stderrText)
			}

			if waitErr != nil {
				return 0, nil, fmt.Errorf("%s fixture port-forward exited: %w", service, waitErr)
			}

			return 0, nil, fmt.Errorf("%s fixture port-forward exited before becoming ready", service)
		case <-ctx.Done():
			stop()
			return 0, nil, ctx.Err()
		case <-deadline.C:
			stop()

			stderrText := strings.TrimSpace(stderr.String())
			if stderrText != "" {
				return 0, nil, fmt.Errorf("%s fixture port-forward did not become ready: %s", service, stderrText)
			}

			return 0, nil, fmt.Errorf("%s fixture port-forward did not become ready", service)
		case <-ticker.C:
		}
	}
}

// ReadRFC2136FixtureState returns the local authoritative server's observed record sets.
func ReadRFC2136FixtureState(
	ctx context.Context,
	environment *harness.Environment,
) (*RFC2136FixtureState, error) {
	port, stop, err := startRFC2136AdminPortForward(ctx, environment.Namespace)
	if err != nil {
		return nil, err
	}
	defer stop()

	endpoint := (&url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		Path:   "/__admin/state",
	}).String()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}

	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	// #nosec G704 -- endpoint is reconstructed as a loopback-only port-forward URL.
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("RFC 2136 fixture admin request returned HTTP %d", response.StatusCode)
	}

	state := &RFC2136FixtureState{}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(state); err != nil {
		return nil, fmt.Errorf("decode RFC 2136 fixture state: %w", err)
	}

	return state, nil
}

// RFC2136DNSWriteFault applies one record-scoped write fault through a local
// port-forward to the DNS fixture's administration port.
type RFC2136DNSWriteFault struct {
	Namespace string
}

// SetWriteFailure fails or restores writes for one authoritative record owner.
func (fault RFC2136DNSWriteFault) SetWriteFailure(ctx context.Context, name string, enabled bool) error {
	port, stop, err := startRFC2136AdminPortForward(ctx, fault.Namespace)
	if err != nil {
		return err
	}
	defer stop()

	body, err := json.Marshal(map[string]any{"name": name, "enabled": enabled})
	if err != nil {
		return fmt.Errorf("encode DNS write-failure request: %w", err)
	}

	endpoint := (&url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		Path:   "/__admin/write-failure",
	}).String()

	request, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}

	request.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	// #nosec G704 -- endpoint is reconstructed as a loopback-only port-forward URL.
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("DNS write-failure request returned HTTP %d", response.StatusCode)
	}

	return nil
}

// localNetrisAdminURL accepts only loopback port-forward URLs and fixed admin paths.
func localNetrisAdminURL(rawURL, path string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse Netris fixture admin URL: %w", err)
	}

	if parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") ||
		(parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") {
		return "", fmt.Errorf("netris fixture admin URL must use a loopback-only port forward")
	}

	if path != "/__admin/state" && path != "/__admin/calls" &&
		path != "/__admin/seed" && path != "/__admin/remove" && path != "/__admin/update" {
		return "", fmt.Errorf("unsupported Netris fixture admin path")
	}

	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("netris fixture admin URL must include a valid port")
	}

	return (&url.URL{Scheme: "https", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), Path: path}).String(), nil
}

// ExpectCUDNManagerReady verifies this tenant's CUDNs were accepted by the OVN fixture.
func ExpectCUDNManagerReady(ctx SpecContext, environment *harness.Environment, tenantID string) {
	GinkgoHelper()

	var list cudnStatusList

	var observed int

	Eventually(func(g Gomega) {
		body, err := environment.Kube.CoreV1().RESTClient().Get().
			AbsPath("/apis/k8s.ovn.org/v1/clusteruserdefinednetworks").
			Do(ctx).Raw()
		g.Expect(err).NotTo(HaveOccurred())

		if err != nil {
			return
		}

		g.Expect(json.Unmarshal(body, &list)).To(Succeed())

		selected := make([]cudnStatusResource, 0, len(list.Items))
		for _, cudn := range list.Items {
			if cudn.Spec.Network.Transport == "EVPN" &&
				cudn.Metadata.Annotations[harness.TenantAnnotation] == tenantID {
				selected = append(selected, cudn)
			}
		}

		g.Expect(selected).NotTo(BeEmpty(),
			"the production Kubernetes Manager must create an EVPN CUDN for tenant %s", tenantID)

		observed = len(selected)
		for _, cudn := range selected {
			g.Expect(cudn.Metadata.Labels["osac.openshift.io/k8s-manager"]).To(Equal("cudn_evpn"),
				"CUDN %s created by OSAC must identify its Kubernetes Manager", cudn.Metadata.Name)
			g.Expect(cudn.Status.Conditions).NotTo(BeEmpty(),
				"CUDN %s must receive OVN fixture status", cudn.Metadata.Name)

			ready := map[string]bool{}

			for _, condition := range cudn.Status.Conditions {
				if condition.Status == metav1.ConditionTrue {
					ready[condition.Type] = true
				}
			}

			g.Expect(ready["TransportAccepted"]).To(BeTrue(), "CUDN %s transport must be accepted", cudn.Metadata.Name)
			g.Expect(ready["NetworkCreated"]).To(BeTrue(), "CUDN %s network must be created", cudn.Metadata.Name)
			g.Expect(ready["NetworkAllocationSucceeded"]).To(BeTrue(), "CUDN %s allocation must succeed", cudn.Metadata.Name)
		}
	}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2*time.Minute).
		Should(Succeed(), "production Kubernetes Manager resources must be accepted by the OVN fixture")

	AddReportEntry("tenant OVN fixture CUDN count", observed)
}

// DefaultNetworkResources returns one tenant's hub resources for AWX correlation.
func DefaultNetworkResources(
	ctx SpecContext,
	environment *harness.Environment,
	tenantID string,
) ([]osacv1.NetworkResourceObject, error) {
	GinkgoHelper()

	resources := make([]osacv1.NetworkResourceObject, 0, 5)

	var virtualNetworks osacv1.VirtualNetworkList

	if err := environment.Client.List(ctx, &virtualNetworks, client.InNamespace(environment.Namespace)); err != nil {
		return nil, fmt.Errorf("list tenant VirtualNetworks: %w", err)
	}

	for index := range virtualNetworks.Items {
		resource := &virtualNetworks.Items[index]
		if resource.GetAnnotations()[harness.TenantAnnotation] == tenantID {
			resources = append(resources, resource)
		}
	}

	var subnets osacv1.SubnetList

	if err := environment.Client.List(ctx, &subnets, client.InNamespace(environment.Namespace)); err != nil {
		return nil, fmt.Errorf("list tenant Subnets: %w", err)
	}

	for index := range subnets.Items {
		resource := &subnets.Items[index]
		if resource.GetAnnotations()[harness.TenantAnnotation] == tenantID {
			resources = append(resources, resource)
		}
	}

	var securityGroups osacv1.SecurityGroupList

	if err := environment.Client.List(ctx, &securityGroups, client.InNamespace(environment.Namespace)); err != nil {
		return nil, fmt.Errorf("list tenant SecurityGroups: %w", err)
	}

	for index := range securityGroups.Items {
		resource := &securityGroups.Items[index]
		if resource.GetAnnotations()[harness.TenantAnnotation] == tenantID {
			resources = append(resources, resource)
		}
	}

	var externalIPs osacv1.ExternalIPList

	if err := environment.Client.List(ctx, &externalIPs, client.InNamespace(environment.Namespace)); err != nil {
		return nil, fmt.Errorf("list tenant ExternalIPs: %w", err)
	}

	for index := range externalIPs.Items {
		resource := &externalIPs.Items[index]
		if resource.GetAnnotations()[harness.TenantAnnotation] == tenantID {
			resources = append(resources, resource)
		}
	}

	var natGateways osacv1.NATGatewayList

	if err := environment.Client.List(ctx, &natGateways, client.InNamespace(environment.Namespace)); err != nil {
		return nil, fmt.Errorf("list tenant NATGateways: %w", err)
	}

	for index := range natGateways.Items {
		resource := &natGateways.Items[index]
		if resource.GetAnnotations()[harness.TenantAnnotation] == tenantID {
			resources = append(resources, resource)
		}
	}

	return resources, nil
}

// ExpectResourceManagers confirms each tenant resource uses its immutable NetworkClass selection.
func ExpectResourceManagers(resource osacv1.NetworkResourceObject, class *osacv1.NetworkClass) {
	GinkgoHelper()

	managers := resource.GetNetworkManagers()
	Expect(managers).NotTo(BeNil(), "%s must record its selected managers", resource.GetName())
	Expect(managers.Fabric).NotTo(BeNil())
	Expect(managers.Fabric.Name).To(Equal(class.Spec.FabricManager))

	if class.Spec.K8sManager == "" {
		Expect(managers.Kubernetes).To(BeNil())
		return
	}

	Expect(managers.Kubernetes).NotTo(BeNil())
	Expect(managers.Kubernetes.Name).To(Equal(class.Spec.K8sManager))
}
