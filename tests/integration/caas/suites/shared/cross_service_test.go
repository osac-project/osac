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

var _ = Describe("Cross-service networking isolation", func() {
	It("runs concurrent BMI and ComputeInstance attachments on a shared Subnet", func(ctx SpecContext) {
		environment := fixtures.OpenKubernetes()
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		executions := fixtures.OpenAWX(ctx, environment)
		class := fixtures.ExpectNetworkClassReady(ctx, environment, executions)
		fixtures.ExpectSupportedConsumerProfile(class, executions)

		tool := fixtures.OpenFulfillment(ctx, environment)
		tenantID := fixtures.Tenant(ctx, tool)
		supported, supportErr := fixtures.SupportsVMaaSConsumer(ctx, environment, tenantID, class, executions)
		Expect(supportErr).NotTo(HaveOccurred())

		if !supported {
			Skip("cross-service isolation requires Netris cudn_evpn and a tenant StorageClass mapping for the compute tier")
		}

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
		fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)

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

		DeferCleanup(func(cleanupCtx SpecContext) {
			Eventually(func() error {
				return owned.Delete(cleanupCtx, environment)
			}).WithContext(cleanupCtx).WithTimeout(time.Minute).Should(Succeed())
		})

		bmiCatalog := fixtures.EnsureStandaloneBMICatalog(
			ctx,
			tool.InternalView().AdminConn(),
			tool.ExternalView().UserConn(),
			tenantID,
			groups,
		)
		computeCatalog := fixtures.EnsureStandaloneComputeCatalog(
			ctx,
			tool.InternalView().AdminConn(),
			tool.ExternalView().UserConn(),
			tenantID,
		)

		By("creating BMI and ComputeInstance concurrently on the shared Subnet")

		bmi := fixtures.CreateBareMetalInstance(
			ctx,
			tool,
			fmt.Sprintf("cross-bmi-%s", suffix),
			bmiCatalog,
			fixtures.BareMetalNetworkAttachment(subnet.GetId(), group.GetId()),
			false,
		)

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

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.CleanupComputeInstance(cleanupCtx, environment, tool, compute.GetId())
		}, NodeTimeout(20*time.Minute))

		_ = fixtures.WaitBareMetalInstanceProjected(ctx, environment, bmi.GetId())
		_ = fixtures.WaitComputeInstanceProjected(ctx, environment, compute.GetId())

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
		fixtures.DeleteComputeInstance(ctx, tool, compute.GetId())
		fixtures.WaitComputeNetworkAttachmentTeardown(
			ctx, environment, executions, pods, compute.GetId(), computeAttachment,
		)

		Eventually(func() error {
			return fixtures.CheckInventoryReleased(ctx, environment, owned)
		}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())

		fixtures.CaptureScenarioEvidence(
			executions.ProfileName,
			"cross-service-isolation",
			[]string{
				"apply_network_attachment", "delete_network_attachment",
				"create_subnet", "create_security_group",
			},
			map[string]any{
				"bare_metal_instance_id": bmi.GetId(),
				"compute_instance_id":    compute.GetId(),
				"subnet_id":              subnet.GetId(),
				"bmi_attachment":         bmiAttachment.GetName(),
				"compute_attachment":     computeAttachment.GetName(),
			},
			nil,
		)
	}, SpecTimeout(45*time.Minute))
})
