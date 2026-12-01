// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package bmaas

import (
	"fmt"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var _ = Describe("Standalone BMaaS networking lifecycle", func() {
	It("provisions a BareMetalInstance through NetworkAttachment to NETWORK_READY", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		scenarioID := "bmaas-standalone-lifecycle"
		if executions.ExpectedFabric == "agentless_net" {
			scenarioID = "bmaas-agentless-lifecycle"
		}

		fixtures.SkipUnlessScenario(executions, scenarioID)
		Expect(executions.NetworkingEnabled).To(BeTrue(), "lifecycle success rows require networking enabled")

		suffix := uuid.NewString()[:8]
		vnCIDR := "10.220.0.0/16"
		subnetCIDR := "10.220.1.0/24"

		By("creating tenant networking used by the standalone BMI attachment")

		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("bmi-vn-%s", suffix), vnCIDR)
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})

		subnet := fixtures.CreateSubnet(ctx, tool, fmt.Sprintf("bmi-subnet-%s", suffix), network.GetId(), subnetCIDR)
		fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("bmi-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})

		By("creating a standalone BareMetalInstance with fabric attachment and auto ExternalIP")

		bmiCatalog := catalog
		bmiCatalog.InstanceTypeName = defaultGroup.InstanceTypeName
		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("bmi-net-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
			true,
		)
		Expect(bmi.GetStatus().GetCluster()).To(BeNil(), "standalone BMI must not bind a Cluster")

		By("waiting for hub projection, NetworkAttachment manager jobs, and NETWORK_READY")

		hub := fixtures.WaitBareMetalInstanceProjected(ctx, environment, bmi.GetId())
		Expect(hub.GetUID()).NotTo(BeEmpty())

		attachment := fixtures.WaitNetworkAttachmentForBMI(ctx, environment, executions, pods, bmi.GetId())
		Expect(attachment.Spec.Subnet).To(Equal(subnet.GetId()))
		Expect(attachment.Status.DHCPLease.IPAddress).NotTo(BeEmpty())

		ready := fixtures.WaitBareMetalInstanceNetworkReady(ctx, tool, bmi.GetId())
		Expect(ready.GetStatus().GetNetworkAttachmentStatuses()[0].GetIpAddress()).
			To(Equal(attachment.Status.DHCPLease.IPAddress))

		if executions.ExpectedFabric == "netris" {
			fixtures.ExpectNetrisFixtureState(ctx)
		}

		if executions.ExpectedFabric == "agentless_net" {
			fixtures.ExpectAgentlessFixtureState()
		}

		observedCleanup := []fixtures.CleanupStep{}

		By("deleting the BMI and verifying NetworkAttachment teardown")
		fixtures.DeleteBareMetalInstance(ctx, tool, bmi.GetId())

		observedCleanup = append(observedCleanup, fixtures.CleanupStep{Name: "workload"})

		fixtures.WaitNetworkAttachmentAbsent(ctx, environment, bmi.GetId())

		observedCleanup = append(observedCleanup, fixtures.CleanupStep{Name: "network_attachment"})

		Expect(fixtures.CleanupOrder(
			[]fixtures.CleanupStep{
				{Name: "workload"},
				{Name: "network_attachment"},
			},
			observedCleanup,
		)).To(Succeed())

		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, defaultGroup.Inventory)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())

		fixtures.CaptureScenarioEvidence(
			executions.ProfileName,
			scenarioID,
			[]string{
				"apply_network_attachment", "query_dhcp_lease",
				"attach_external_ip", "detach_external_ip",
				"delete_network_attachment",
			},
			map[string]any{
				"bare_metal_instance_id": bmi.GetId(),
				"network_attachment":     attachment.GetName(),
				"dhcp_ip":                attachment.Status.DHCPLease.IPAddress,
				"fabric":                 executions.ExpectedFabric,
				"inventory_group":        defaultGroup.Name,
			},
			nil,
		)
	}, SpecTimeout(35*time.Minute))
})
