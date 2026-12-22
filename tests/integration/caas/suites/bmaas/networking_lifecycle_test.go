// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package bmaas

import (
	"fmt"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var _ = Describe("Standalone BMaaS networking lifecycle", Label("caas-it"), func() {
	It("provisions a BareMetalInstance through NetworkAttachment to NETWORK_READY", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		scenarioID := "bmaas-standalone-lifecycle"
		if networkClass.Spec.FabricManager == "agentless_net" {
			scenarioID = "bmaas-agentless-lifecycle"
		}

		if !environment.NetworkingEnabled ||
			(networkClass.Spec.FabricManager != "netris" && networkClass.Spec.FabricManager != "agentless_net") {
			Skip("standalone BMaaS lifecycle requires networking-enabled Netris or AgentlessNet")
		}

		var (
			providerResources []osacv1.NetworkResourceObject
			agentlessVLAN     int
			agentlessPorts    []string
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.ExpectNetworkProviderCleanup(
				cleanupCtx, environment, executions, networkClass, providerResources, agentlessVLAN,
			)
		})

		suffix := uuid.NewString()[:8]
		vnCIDR := "10.220.0.0/16"
		subnetCIDR := "10.220.1.0/24"

		By("creating tenant networking used by the standalone BMI attachment")

		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("bmi-vn-%s", suffix), vnCIDR)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})

		hubNetwork := fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)
		providerResources = append(providerResources, hubNetwork)

		subnet := fixtures.CreateSubnet(ctx, tool, fmt.Sprintf("bmi-subnet-%s", suffix), network.GetId(), subnetCIDR)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})

		hubSubnet := fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)
		providerResources = append(providerResources, hubSubnet)
		if networkClass.Spec.FabricManager == "netris" {
			fixtures.SeedNetrisAttachmentFixtures(ctx, environment, hubSubnet, defaultGroup.Inventory)
		}

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("bmi-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})

		hubGroup := fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)
		providerResources = append(providerResources, hubGroup)

		By("checking provider network state before the BMI attachment moves its switch port")

		if networkClass.Spec.FabricManager == "netris" {
			fixtures.ExpectNetrisFixtureState(ctx, environment, providerResources)
		}

		if networkClass.Spec.FabricManager == "agentless_net" {
			// Each process owns two adjacent worker ports, starting at swp4 for p1.
			firstOwnedPort := 2*GinkgoParallelProcess() + 2
			agentlessPorts = []string{
				fmt.Sprintf("swp%d", firstOwnedPort),
				fmt.Sprintf("swp%d", firstOwnedPort+1),
			}
			agentlessVLAN = fixtures.ExpectAgentlessFixtureState(
				ctx,
				providerResources,
				agentlessPorts...,
			)
		}

		By("creating a standalone BareMetalInstance with fabric attachment")

		bmiCatalog := catalog
		bmiCatalog.InstanceTypeName = defaultGroup.InstanceTypeName
		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("bmi-net-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.CleanupBareMetalInstance(cleanupCtx, environment, tool, bmi.GetId())
			Eventually(func() error {
				return fixtures.CheckInventoryReleased(cleanupCtx, environment, defaultGroup.Inventory)
			}).WithContext(cleanupCtx).WithTimeout(3 * time.Minute).Should(Succeed())
		}, NodeTimeout(18*time.Minute))
		Expect(bmi.GetStatus().GetCluster()).To(BeNil(), "standalone BMI must not bind a Cluster")

		By("waiting for hub projection, NetworkAttachment manager jobs, and NETWORK_READY")

		hub := fixtures.WaitBareMetalInstanceProjected(ctx, environment, bmi.GetId())
		Expect(hub.GetUID()).NotTo(BeEmpty())
		fixtures.ExpectStartedJob(ctx, executions, hub, fixtures.BareMetalCreatePlaybook, pods)
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.BareMetalCreatePlaybook, pods)

		attachment := fixtures.WaitNetworkAttachmentForBMI(ctx, environment, executions, pods, bmi.GetId())
		Expect(attachment.Spec.Subnet).To(Equal(subnet.GetId()))
		Expect(attachment.Status.DHCPLease.IPAddress).NotTo(BeEmpty())

		ready := fixtures.WaitBareMetalInstanceNetworkReady(ctx, tool, bmi.GetId())
		hostName := fixtures.WaitBareMetalInstanceHostName(ctx, environment, defaultGroup.Inventory, string(hub.GetUID()))

		Expect(ready.GetStatus().GetNetworkAttachmentStatuses()[0].GetIpAddress()).
			To(Equal(attachment.Status.DHCPLease.IPAddress))

		if networkClass.Spec.FabricManager == "netris" {
			fixtures.ExpectNetrisAttachmentPortAttached(ctx, environment, hubSubnet, hostName)
		}

		if networkClass.Spec.FabricManager == "agentless_net" {
			selectedAgentlessPort := ""

			for index, host := range defaultGroup.Inventory.Hosts {
				if host.Name == hostName && index < len(agentlessPorts) {
					selectedAgentlessPort = agentlessPorts[index]
					break
				}
			}

			Expect(selectedAgentlessPort).NotTo(BeEmpty(), "allocated host must map to an AgentlessNet fixture port")

			if selectedAgentlessPort != "" {
				fixtures.ExpectAgentlessAccessPortsVLAN(ctx, []string{selectedAgentlessPort}, agentlessVLAN)
			}

			agentlessPorts = []string{selectedAgentlessPort}
		}

		By("deleting the BMI and verifying NetworkAttachment teardown")
		fixtures.DeleteBareMetalInstance(ctx, tool, bmi.GetId())

		fixtures.WaitBareMetalNetworkAttachmentTeardown(
			ctx, environment, executions, pods, bmi.GetId(), attachment,
		)
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.BareMetalDeletePlaybook, pods)

		if networkClass.Spec.FabricManager == "netris" {
			fixtures.ExpectNetrisAttachmentPortReturned(ctx, environment, hostName)
		}

		if networkClass.Spec.FabricManager == "agentless_net" {
			if len(agentlessPorts) == 1 && agentlessPorts[0] != "" {
				fixtures.ExpectAgentlessAccessPortsVLAN(ctx, agentlessPorts, 30)
			}
		}

		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, defaultGroup.Inventory)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())

		AddReportEntry("networking consumer evidence", map[string]any{
			"profile":     fixtures.ConsumerProfileName(networkClass, environment),
			"scenario_id": scenarioID,
			"entrypoints": []string{
				"apply_network_attachment", "query_dhcp_lease", "delete_network_attachment",
			},
			"bare_metal_instance_id": bmi.GetId(),
			"network_attachment":     attachment.GetName(),
			"dhcp_ip":                attachment.Status.DHCPLease.IPAddress,
			"fabric":                 networkClass.Spec.FabricManager,
			"inventory_group":        defaultGroup.Name,
		})
	}, SpecTimeout(35*time.Minute))
})
