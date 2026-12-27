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

var _ = Describe("Standalone BMaaS networking resilience", Label("caas-it"), func() {
	It("cancels networking by deleting the BMI after NetworkAttachment appears", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		if !environment.NetworkingEnabled || networkClass.Spec.FabricManager != "netris" {
			Skip("delete-during-provision requires networking-enabled Netris configuration")
		}

		suffix := uuid.NewString()[:8]

		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("bmi-cancel-vn-%s", suffix), "10.221.0.0/16")

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)

		subnet := fixtures.CreateSubnet(
			ctx,
			tool,
			fmt.Sprintf("bmi-cancel-subnet-%s", suffix),
			network.GetId(),
			"10.221.1.0/24",
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})

		hubSubnet := fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)

		var cleanupNetrisFixtures func(SpecContext)

		if networkClass.Spec.FabricManager == "netris" {
			cleanupNetrisFixtures = fixtures.SeedNetrisAttachmentFixtures(ctx, environment, hubSubnet, defaultGroup.Inventory)
		}

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("bmi-cancel-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)

		bmiCatalog := catalog
		bmiCatalog.InstanceTypeName = defaultGroup.InstanceTypeName
		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("bmi-cancel-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.CleanupBareMetalInstance(cleanupCtx, environment, tool, bmi.GetId())
			Eventually(func() error {
				return fixtures.CheckInventoryReleased(cleanupCtx, environment, defaultGroup.Inventory)
			}).WithContext(cleanupCtx).WithTimeout(3 * time.Minute).Should(Succeed())
		}, NodeTimeout(18*time.Minute))

		hub := fixtures.WaitBareMetalInstanceProjected(ctx, environment, bmi.GetId())
		fixtures.ExpectStartedJob(ctx, executions, hub, fixtures.BareMetalCreatePlaybook, pods)
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.BareMetalCreatePlaybook, pods)
		hostName := fixtures.WaitBareMetalInstanceHostName(ctx, environment, defaultGroup.Inventory, string(hub.GetUID()))

		By("waiting for NetworkAttachment manager work to be in progress, then deleting the BMI")
		Eventually(func(g Gomega) {
			attachment, findErr := fixtures.FindNetworkAttachmentForBMI(ctx, environment, bmi.GetId())
			g.Expect(findErr).NotTo(HaveOccurred())

			if findErr != nil {
				return
			}

			g.Expect(attachment).NotTo(BeNil())

			if attachment == nil {
				return
			}

			inProgress := false

			for _, job := range attachment.Status.Jobs {
				if job.State == osacv1.NetworkJobStateRunning || job.State == osacv1.NetworkJobStateRetrying {
					inProgress = true
					break
				}
			}

			g.Expect(inProgress).To(BeTrue(),
				"the NetworkAttachment must have a running or retrying manager job before BMI deletion")
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

		fixtures.DeleteBareMetalInstance(ctx, tool, bmi.GetId())
		fixtures.WaitNetworkAttachmentAbsent(ctx, environment, bmi.GetId())
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.BareMetalDeletePlaybook, pods)

		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, defaultGroup.Inventory)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())
		fixtures.ExpectNetrisAttachmentPortReturned(ctx, environment, hostName)

		if cleanupNetrisFixtures != nil {
			cleanupNetrisFixtures(ctx)
		}

		AddReportEntry("networking consumer evidence", map[string]any{
			"profile":                fixtures.ConsumerProfileName(networkClass, environment),
			"scenario_id":            "bmaas-standalone-lifecycle",
			"entrypoints":            []string{"apply_network_attachment", "delete_network_attachment"},
			"bare_metal_instance_id": bmi.GetId(),
			"path":                   "delete-during-provision",
			"fabric":                 networkClass.Spec.FabricManager,
		})
	}, SpecTimeout(30*time.Minute))

	It("records ProvisioningDisabled for BMI NetworkAttachment when networking is disabled", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		if environment.NetworkingEnabled {
			Skip("ProvisioningDisabled coverage requires networking to be disabled")
		}

		suffix := uuid.NewString()[:8]

		// Tenant defaults remain available when provisioning is disabled; READY
		// resources still accept BMI create while manager jobs stay suppressed.
		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("bmi-disabled-vn-%s", suffix), "10.222.0.0/16")

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)

		subnet := fixtures.CreateSubnet(
			ctx,
			tool,
			fmt.Sprintf("bmi-disabled-subnet-%s", suffix),
			network.GetId(),
			"10.222.1.0/24",
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})
		fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("bmi-disabled-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)

		bmiCatalog := catalog
		bmiCatalog.InstanceTypeName = defaultGroup.InstanceTypeName
		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("bmi-disabled-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.CleanupBareMetalInstance(cleanupCtx, environment, tool, bmi.GetId())
			Eventually(func() error {
				return fixtures.CheckInventoryReleased(cleanupCtx, environment, defaultGroup.Inventory)
			}).WithContext(cleanupCtx).WithTimeout(3 * time.Minute).Should(Succeed())
		}, NodeTimeout(18*time.Minute))

		hub := fixtures.WaitBareMetalInstanceProjected(ctx, environment, bmi.GetId())
		fixtures.ExpectStartedJob(ctx, executions, hub, fixtures.BareMetalCreatePlaybook, pods)
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.BareMetalCreatePlaybook, pods)

		instances := publicv1.NewBareMetalInstancesClient(tool.ExternalView().UserConn())

		var networkReady *publicv1.BareMetalInstanceCondition

		Eventually(func(g Gomega) {
			response, getErr := instances.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{Id: bmi.GetId()}.Build())
			g.Expect(getErr).NotTo(HaveOccurred())

			if getErr != nil {
				return
			}

			networkReady = fixtures.FindBareMetalInstanceCondition(
				response.GetObject().GetStatus().GetConditions(),
				publicv1.BareMetalInstanceConditionType_BARE_METAL_INSTANCE_CONDITION_TYPE_NETWORK_READY,
			)
			g.Expect(networkReady).NotTo(BeNil(), "NETWORK_READY must be reported while provisioning is disabled")

			if networkReady == nil {
				return
			}

			g.Expect(networkReady.GetStatus()).To(Equal(publicv1.ConditionStatus_CONDITION_STATUS_TRUE))
			g.Expect(networkReady.GetReason()).To(Equal("ProvisioningDisabled"))
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

		Consistently(func(g Gomega) {
			attachment, findErr := fixtures.FindNetworkAttachmentForBMI(ctx, environment, bmi.GetId())
			g.Expect(findErr).NotTo(HaveOccurred())
			g.Expect(attachment).To(BeNil(), "disabled provisioning must not create a NetworkAttachment")
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(2 * time.Minute).Should(Succeed())

		fixtures.CleanupBareMetalInstance(ctx, environment, tool, bmi.GetId())
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.BareMetalDeletePlaybook, pods)
		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, defaultGroup.Inventory)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())

		AddReportEntry("networking consumer evidence", map[string]any{
			"profile":                fixtures.ConsumerProfileName(networkClass, environment),
			"scenario_id":            "bmaas-networking-disabled",
			"entrypoints":            []string{},
			"bare_metal_instance_id": bmi.GetId(),
			"subnet_id":              subnet.GetId(),
			"provisioning_disabled":  true,
		})
	}, SpecTimeout(25*time.Minute))
})
