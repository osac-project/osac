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

var _ = Describe("Standalone BMaaS networking resilience", func() {
	It("cancels networking by deleting the BMI after NetworkAttachment appears", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		fixtures.SkipUnlessScenario(executions, "bmaas-standalone-lifecycle")

		if !executions.NetworkingEnabled {
			Skip("delete-during-provision requires networking-enabled profiles")
		}

		suffix := uuid.NewString()[:8]

		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("bmi-cancel-vn-%s", suffix), "10.221.0.0/16")
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})

		subnet := fixtures.CreateSubnet(
			ctx,
			tool,
			fmt.Sprintf("bmi-cancel-subnet-%s", suffix),
			network.GetId(),
			"10.221.1.0/24",
		)
		fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("bmi-cancel-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})

		bmiCatalog := catalog
		bmiCatalog.InstanceTypeName = defaultGroup.InstanceTypeName
		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("bmi-cancel-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
			false,
		)

		By("waiting only until the NetworkAttachment exists, then deleting the BMI")
		Eventually(func(g Gomega) {
			attachment, findErr := fixtures.FindNetworkAttachmentForBMI(ctx, environment, bmi.GetId())
			g.Expect(findErr).NotTo(HaveOccurred())
			g.Expect(attachment).NotTo(BeNil())
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

		fixtures.DeleteBareMetalInstance(ctx, tool, bmi.GetId())
		fixtures.WaitNetworkAttachmentAbsent(ctx, environment, bmi.GetId())

		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, defaultGroup.Inventory)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())

		fixtures.CaptureScenarioEvidence(
			executions.ProfileName,
			"bmaas-standalone-lifecycle",
			[]string{"apply_network_attachment", "delete_network_attachment"},
			map[string]any{
				"bare_metal_instance_id": bmi.GetId(),
				"path":                   "delete-during-provision",
				"fabric":                 executions.ExpectedFabric,
			},
			nil,
		)
	}, SpecTimeout(30*time.Minute))

	It("records ProvisioningDisabled for BMI NetworkAttachment when networking is disabled", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		fixtures.SkipUnlessScenario(executions, "bmaas-networking-disabled")
		Expect(executions.NetworkingEnabled).To(BeFalse())

		suffix := uuid.NewString()[:8]

		// Tenant defaults remain available when provisioning is disabled; READY
		// resources still accept BMI create while manager jobs stay suppressed.
		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("bmi-disabled-vn-%s", suffix), "10.222.0.0/16")
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})

		subnet := fixtures.CreateSubnet(
			ctx,
			tool,
			fmt.Sprintf("bmi-disabled-subnet-%s", suffix),
			network.GetId(),
			"10.222.1.0/24",
		)
		fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("bmi-disabled-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})

		bmiCatalog := catalog
		bmiCatalog.InstanceTypeName = defaultGroup.InstanceTypeName
		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("bmi-disabled-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
			false,
		)

		_ = fixtures.WaitBareMetalInstanceProjected(ctx, environment, bmi.GetId())
		attachment := fixtures.WaitNetworkAttachmentForBMI(ctx, environment, executions, pods, bmi.GetId())
		Expect(attachment.Status.Jobs).To(BeEmpty())

		response, getErr := publicv1.NewBareMetalInstancesClient(tool.ExternalView().UserConn()).Get(
			ctx,
			publicv1.BareMetalInstancesGetRequest_builder{Id: bmi.GetId()}.Build(),
		)
		Expect(getErr).NotTo(HaveOccurred())
		Expect(fixtures.FindBareMetalInstanceCondition(
			response.GetObject().GetStatus().GetConditions(),
			publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY,
		)).To(BeNil(), "NETWORK_READY must stay unset while provisioning is disabled")

		fixtures.DeleteBareMetalInstance(ctx, tool, bmi.GetId())
		fixtures.WaitNetworkAttachmentAbsent(ctx, environment, bmi.GetId())

		fixtures.CaptureScenarioEvidence(
			executions.ProfileName,
			"bmaas-networking-disabled",
			[]string{"apply_network_attachment"},
			map[string]any{
				"bare_metal_instance_id": bmi.GetId(),
				"network_attachment":     attachment.GetName(),
				"provisioning_disabled":  true,
			},
			nil,
		)
	}, SpecTimeout(25*time.Minute))
})
