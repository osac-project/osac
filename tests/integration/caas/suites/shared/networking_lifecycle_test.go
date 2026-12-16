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

var _ = Describe("Shared networking resource lifecycle", func() {
	It("creates and deletes VirtualNetwork, Subnet and SecurityGroup through real AWX", func(ctx SpecContext) {
		environment := fixtures.OpenKubernetes()
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		executions := fixtures.OpenAWX(ctx, environment)
		fixtures.ExpectNetworkClassReady(ctx, environment, executions)
		fixtures.SkipUnlessScenario(executions, "shared-resource-lifecycle")

		tool := fixtures.OpenFulfillment(ctx, environment)
		_ = fixtures.Tenant(ctx, tool)

		suffix := uuid.NewString()[:8]
		vnCIDR := "10.210.0.0/16"
		subnetCIDR := "10.210.1.0/24"

		By("creating a VirtualNetwork and waiting for READY with manager evidence")

		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("shared-vn-%s", suffix), vnCIDR)
		hubNetwork := fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)

		By("creating a Subnet and SecurityGroup on the READY VirtualNetwork")

		subnet := fixtures.CreateSubnet(ctx, tool, fmt.Sprintf("shared-subnet-%s", suffix), network.GetId(), subnetCIDR)
		hubSubnet := fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("shared-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)
		hubGroup := fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)

		if executions.NetworkingEnabled && executions.ExpectedFabric == "netris" {
			fixtures.ExpectNetrisFixtureState(ctx, environment, []osacv1.NetworkResourceObject{
				hubNetwork, hubSubnet, hubGroup,
			})
		}

		if executions.NetworkingEnabled && executions.ExpectedFabric == "agentless_net" {
			fixtures.ExpectAgentlessFixtureState(ctx, []osacv1.NetworkResourceObject{
				hubNetwork, hubSubnet, hubGroup,
			})
		}

		fixtures.CaptureScenarioEvidence(
			executions.ProfileName,
			"shared-resource-lifecycle",
			[]string{
				"create_virtual_network", "create_subnet", "create_security_group",
				"delete_security_group", "delete_subnet", "delete_virtual_network",
			},
			map[string]any{
				"virtual_network_id": network.GetId(),
				"subnet_id":          subnet.GetId(),
				"security_group_id":  group.GetId(),
				"fabric":             executions.ExpectedFabric,
			},
			nil,
		)

		By("deleting resources in dependency order")

		observed := []fixtures.CleanupStep{
			{Name: "security_group"},
			{Name: "subnet"},
			{Name: "virtual_network"},
		}

		fixtures.DeleteSecurityGroup(ctx, tool, group.GetId())
		fixtures.DeleteSubnet(ctx, tool, subnet.GetId())
		fixtures.DeleteVirtualNetwork(ctx, tool, network.GetId())

		Expect(fixtures.CleanupOrder(
			[]fixtures.CleanupStep{
				{Name: "security_group"},
				{Name: "subnet"},
				{Name: "virtual_network"},
			},
			observed,
		)).To(Succeed())
	}, SpecTimeout(25*time.Minute))
})
