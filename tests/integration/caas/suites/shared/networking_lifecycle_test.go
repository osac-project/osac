// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package shared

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

var _ = Describe("Shared networking resource lifecycle", Label("caas-it"), func() {
	It("creates and deletes VirtualNetwork, Subnet and SecurityGroup through real AWX", func(ctx SpecContext) {
		environment := fixtures.OpenKubernetes()
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		executions := fixtures.OpenAWX(ctx, environment)
		class := fixtures.ExpectNetworkClassReady(ctx, environment, executions)
		fixtures.ExpectSupportedConsumerProfile(class, executions)

		var (
			providerResources []osacv1.NetworkResourceObject
			agentlessVLAN     int
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.ExpectNetworkProviderCleanup(
				cleanupCtx, environment, executions, class, providerResources, agentlessVLAN,
			)
		})

		tool := fixtures.OpenFulfillment(ctx, environment)
		_ = fixtures.Tenant(ctx, tool)

		suffix := uuid.NewString()[:8]
		vnCIDR := "10.210.0.0/16"
		subnetCIDR := "10.210.1.0/24"

		By("creating a VirtualNetwork and waiting for READY with manager evidence")

		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("shared-vn-%s", suffix), vnCIDR)
		networkDeleted := false

		DeferCleanup(func(cleanupCtx SpecContext) {
			if !networkDeleted {
				fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
			}
		})

		hubNetwork := fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)
		providerResources = append(providerResources, hubNetwork)

		By("creating a Subnet and SecurityGroup on the READY VirtualNetwork")

		subnet := fixtures.CreateSubnet(ctx, tool, fmt.Sprintf("shared-subnet-%s", suffix), network.GetId(), subnetCIDR)
		subnetDeleted := false

		DeferCleanup(func(cleanupCtx SpecContext) {
			if !subnetDeleted {
				fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
			}
		})

		hubSubnet := fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)
		providerResources = append(providerResources, hubSubnet)

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("shared-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)
		groupDeleted := false

		DeferCleanup(func(cleanupCtx SpecContext) {
			if !groupDeleted {
				fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
			}
		})

		hubGroup := fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)
		providerResources = append(providerResources, hubGroup)

		if executions.NetworkingEnabled && class.Spec.FabricManager == "netris" {
			fixtures.ExpectNetrisFixtureState(ctx, environment, providerResources)
		}

		if executions.NetworkingEnabled && class.Spec.FabricManager == "agentless_net" {
			agentlessVLAN = fixtures.ExpectAgentlessFixtureState(ctx, providerResources)
		}

		AddReportEntry("networking consumer evidence", map[string]any{
			"profile":     fixtures.ConsumerProfileName(class, executions),
			"scenario_id": "shared-resource-lifecycle",
			"entrypoints": []string{
				"create_virtual_network", "create_subnet", "create_security_group",
				"delete_security_group", "delete_subnet", "delete_virtual_network",
			},
			"virtual_network_id": network.GetId(),
			"subnet_id":          subnet.GetId(),
			"security_group_id":  group.GetId(),
			"fabric":             class.Spec.FabricManager,
		})

		By("deleting resources in dependency order")

		fixtures.DeleteSecurityGroup(ctx, tool, group.GetId())

		groupDeleted = true

		fixtures.DeleteSubnet(ctx, tool, subnet.GetId())

		subnetDeleted = true

		fixtures.DeleteVirtualNetwork(ctx, tool, network.GetId())

		networkDeleted = true
	}, SpecTimeout(25*time.Minute))
})
