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
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var _ = Describe("Cross-service networking isolation", Label("caas-it"), func() {
	It("runs concurrent BMI and ComputeInstance attachments on a shared Subnet", func(ctx SpecContext) {
		environment := fixtures.OpenKubernetes()
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		executions := fixtures.OpenAWX(ctx, environment)
		class := fixtures.ExpectNetworkClassReady(ctx, environment)
		fixtures.ExpectSupportedConsumerProfile(class, environment)

		if !fixtures.SupportsVMaaSNetworkProfile(class, environment) {
			Skip("cross-service isolation requires the Netris cudn_evpn VMaaS profile")
		}

		tool := fixtures.OpenFulfillment(ctx, environment)
		tenantID := fixtures.Tenant(ctx, tool)
		computeCatalog := fixtures.EnsureStandaloneComputeCatalog(
			ctx,
			tool.InternalView().AdminConn(),
			tool.ExternalView().UserConn(),
			tenantID,
		)
		supported, supportErr := fixtures.SupportsVMaaSConsumer(ctx, environment, tenantID, class)
		Expect(supportErr).NotTo(HaveOccurred())
		Expect(supported).To(BeTrue(), "the compute catalog must expose the tier's StorageClass before workload creation")

		suffix := uuid.NewString()[:8]

		By("creating shared networking for both workloads")

		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("cross-vn-%s", suffix), "10.240.0.0/16")

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)

		subnet := fixtures.CreateSubnet(ctx, tool, fmt.Sprintf("cross-subnet-%s", suffix), network.GetId(), "10.240.1.0/24")

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})

		hubSubnet := fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("cross-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)

		By("preparing standalone catalogs for both services")
		// Cross-service isolation needs one inventory host for BMI; create a
		// one-group batch owned by this spec and release it on cleanup.
		groups, invErr := fixtures.CreateInventoryGroups(ctx, environment, []string{"cross-" + suffix}, 1)
		Expect(invErr).NotTo(HaveOccurred())

		owned := groups[0].Inventory

		var cleanupNetrisFixtures func(SpecContext)

		if class.Spec.FabricManager == "netris" {
			fixtures.EnsureNetrisBMProvisioningVNet(ctx, environment)
			cleanupNetrisFixtures = fixtures.SeedNetrisAttachmentFixtures(ctx, environment, hubSubnet, owned)
		}

		var bmiID, computeID string

		DeferCleanup(func(cleanupCtx SpecContext) {
			Eventually(func() error {
				if bmiID != "" {
					_, getErr := publicv1.NewBareMetalInstancesClient(tool.ExternalView().UserConn()).Get(
						cleanupCtx, publicv1.BareMetalInstancesGetRequest_builder{Id: bmiID}.Build(),
					)
					if getErr == nil {
						return fmt.Errorf("BareMetalInstance %s still exists", bmiID)
					}

					if grpcstatus.Code(getErr) != codes.NotFound {
						return fmt.Errorf("check BareMetalInstance %s deletion: %w", bmiID, getErr)
					}
				}

				if computeID != "" {
					_, getErr := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn()).Get(
						cleanupCtx, publicv1.ComputeInstancesGetRequest_builder{Id: computeID}.Build(),
					)
					if getErr == nil {
						return fmt.Errorf("ComputeInstance %s still exists", computeID)
					}

					if grpcstatus.Code(getErr) != codes.NotFound {
						return fmt.Errorf("check ComputeInstance %s deletion: %w", computeID, getErr)
					}
				}

				if err := fixtures.CheckInventoryReleased(cleanupCtx, environment, owned); err != nil {
					return err
				}

				return owned.Delete(cleanupCtx, environment)
			}).WithContext(cleanupCtx).WithTimeout(4 * time.Minute).Should(Succeed())
		})

		bmiCatalog := fixtures.EnsureStandaloneBMICatalog(
			ctx,
			tool.InternalView().AdminConn(),
			tool.ExternalView().UserConn(),
			tenantID,
			groups,
		)

		By("creating BMI and ComputeInstance concurrently on the shared Subnet")

		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("cross-bmi-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
		)
		bmiID = bmi.GetId()

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.CleanupBareMetalInstance(cleanupCtx, environment, tool, bmi.GetId())
			Eventually(func() error {
				return fixtures.CheckInventoryReleased(cleanupCtx, environment, owned)
			}).WithContext(cleanupCtx).WithTimeout(3 * time.Minute).Should(Succeed())
		}, NodeTimeout(18*time.Minute))

		compute := fixtures.CreateComputeInstance(
			ctx,
			tool,
			fmt.Sprintf("cross-ci-%s", suffix),
			computeCatalog,
			fixtures.ComputeNetworkAttachment(subnet.GetId(), group.GetId()),
			false,
		)
		computeID = compute.GetId()

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.CleanupComputeInstance(cleanupCtx, environment, tool, compute.GetId())
		}, NodeTimeout(20*time.Minute))

		bmiHub := fixtures.WaitBareMetalInstanceProjected(ctx, environment, bmi.GetId())
		computeHub := fixtures.WaitComputeInstanceProjected(ctx, environment, compute.GetId())
		fixtures.ExpectStartedJob(ctx, executions, bmiHub, fixtures.BareMetalCreatePlaybook, pods)
		fixtures.ExpectSuccessfulJobs(ctx, executions, bmiHub, fixtures.BareMetalCreatePlaybook, pods)
		fixtures.ExpectStartedJob(ctx, executions, computeHub, fixtures.ComputeInstanceCreatePlaybook, pods)
		fixtures.ExpectSuccessfulJobs(ctx, executions, computeHub, fixtures.ComputeInstanceCreatePlaybook, pods)

		bmiAttachment := fixtures.WaitNetworkAttachmentForBMI(ctx, environment, executions, pods, bmi.GetId())

		var computeAttachment *osacv1.NetworkAttachment

		Eventually(func(g Gomega) {
			found, findErr := fixtures.FindNetworkAttachmentForCompute(ctx, environment, compute.GetId())
			g.Expect(findErr).NotTo(HaveOccurred())
			g.Expect(found).NotTo(BeNil(), "ComputeInstance must create its NetworkAttachment")
			g.Expect(found.Spec.Subnet).To(Equal(subnet.GetId()))
			computeAttachment = found
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

		Expect(bmiAttachment.Spec.Subnet).To(Equal(subnet.GetId()))
		Expect(bmiAttachment.GetName()).NotTo(Equal(computeAttachment.GetName()))

		computeReady := fixtures.WaitComputeInstanceNetworkReady(ctx, tool, compute.GetId())
		computeStatuses := computeReady.GetStatus().GetComputeNetworkAttachmentStatuses()
		Expect(computeStatuses).To(HaveLen(1))
		computeAddress := computeStatuses[0].GetIpAddress()
		Expect(computeAddress).NotTo(BeEmpty())

		bmiHostName := fixtures.WaitBareMetalInstanceHostName(ctx, environment, owned, string(bmiHub.GetUID()))
		if class.Spec.FabricManager == "netris" {
			fixtures.ExpectNetrisAttachmentPortAttached(ctx, environment, hubSubnet, bmiHostName)
		}

		By("rejecting parent Subnet delete while child attachments exist")

		subnets := publicv1.NewSubnetsClient(tool.ExternalView().UserConn())
		_, deleteErr := subnets.Delete(
			ctx,
			publicv1.SubnetsDeleteRequest_builder{Id: subnet.GetId()}.Build(),
		)
		Expect(grpcstatus.Code(deleteErr)).To(Equal(codes.FailedPrecondition))
		Expect(grpcstatus.Convert(deleteErr).Message()).To(ContainSubstring(fmt.Sprintf(
			"cannot delete subnet '%s': it is in use by at least one compute instance",
			subnet.GetId(),
		)))

		afterRejectedDelete, getErr := subnets.Get(
			ctx,
			publicv1.SubnetsGetRequest_builder{Id: subnet.GetId()}.Build(),
		)
		Expect(getErr).NotTo(HaveOccurred(), "the rejected delete must preserve the Subnet")
		Expect(afterRejectedDelete.GetObject().GetId()).To(Equal(subnet.GetId()))

		By("tearing down workloads then verifying no NetworkAttachment leak")
		fixtures.DeleteBareMetalInstance(ctx, tool, bmi.GetId())
		fixtures.WaitBareMetalNetworkAttachmentTeardown(
			ctx, environment, executions, pods, bmi.GetId(), bmiAttachment,
		)
		fixtures.ExpectSuccessfulJobs(ctx, executions, bmiHub, fixtures.BareMetalDeletePlaybook, pods)
		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, owned)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())

		if cleanupNetrisFixtures != nil {
			cleanupNetrisFixtures(ctx)
		}

		By("confirming BMI teardown left the VM network and shared resources intact")

		survivingAttachment := fixtures.WaitNetworkAttachmentForCompute(ctx, environment, executions, pods, compute.GetId())
		Expect(survivingAttachment.GetName()).To(Equal(computeAttachment.GetName()))
		Expect(survivingAttachment.GetUID()).To(Equal(computeAttachment.GetUID()))

		afterBMIReady := fixtures.WaitComputeInstanceNetworkReady(ctx, tool, compute.GetId())
		afterBMIStatuses := afterBMIReady.GetStatus().GetComputeNetworkAttachmentStatuses()
		Expect(afterBMIStatuses).To(HaveLen(1))
		Expect(afterBMIStatuses[0].GetIpAddress()).To(Equal(computeAddress))
		fixtures.ExpectCUDNManagerReady(ctx, environment, tenantID)

		_, deleteErr = subnets.Delete(
			ctx,
			publicv1.SubnetsDeleteRequest_builder{Id: subnet.GetId()}.Build(),
		)
		Expect(grpcstatus.Code(deleteErr)).To(Equal(codes.FailedPrecondition),
			"Subnet deletion must remain blocked while the ComputeInstance attachment exists")

		afterBMIRejectedDelete, getErr := subnets.Get(
			ctx,
			publicv1.SubnetsGetRequest_builder{Id: subnet.GetId()}.Build(),
		)
		Expect(getErr).NotTo(HaveOccurred(), "the rejected Subnet delete must preserve the shared resource")
		Expect(afterBMIRejectedDelete.GetObject().GetId()).To(Equal(subnet.GetId()))

		fixtures.DeleteComputeInstance(ctx, tool, compute.GetId())
		fixtures.WaitComputeNetworkAttachmentTeardown(
			ctx, environment, executions, pods, compute.GetId(), computeAttachment,
		)
		fixtures.ExpectSuccessfulJobs(ctx, executions, computeHub, fixtures.ComputeInstanceDeletePlaybook, pods)

		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, owned)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())

		AddReportEntry("networking consumer evidence", map[string]any{
			"profile":     fixtures.ConsumerProfileName(class, environment),
			"scenario_id": "cross-service-isolation",
			"entrypoints": []string{
				"apply_network_attachment", "delete_network_attachment",
				"create_subnet", "create_security_group",
			},
			"bare_metal_instance_id": bmi.GetId(),
			"compute_instance_id":    compute.GetId(),
			"subnet_id":              subnet.GetId(),
			"bmi_attachment":         bmiAttachment.GetName(),
			"compute_attachment":     computeAttachment.GetName(),
		})
	}, SpecTimeout(45*time.Minute))
})
