// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package vmaas

import (
	"fmt"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var _ = Describe("VMaaS networking lifecycle", func() {
	It("creates NetworkAttachment before the VM and reaches NETWORK_READY when storage allows", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		fixtures.SkipUnlessScenario(executions, "vmaas-lifecycle")
		Expect(executions.NetworkingEnabled).To(BeTrue())

		suffix := uuid.NewString()[:8]
		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("ci-vn-%s", suffix), "10.230.0.0/16")
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})

		subnet := fixtures.CreateSubnet(ctx, tool, fmt.Sprintf("ci-subnet-%s", suffix), network.GetId(), "10.230.1.0/24")
		fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("ci-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)
		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})

		By("creating a ComputeInstance with an overlay attachment")

		instance := fixtures.CreateComputeInstance(
			ctx,
			tool,
			fmt.Sprintf("ci-net-%s", suffix),
			catalog,
			fixtures.ComputeNetworkAttachment(subnet.GetId(), group.GetId()),
			true,
		)

		instanceDeleted := false

		DeferCleanup(func(cleanupCtx SpecContext) {
			if !instanceDeleted {
				fixtures.DeleteComputeInstance(cleanupCtx, tool, instance.GetId())
			}
		})

		hub := fixtures.WaitComputeInstanceProjected(ctx, environment, instance.GetId())
		Expect(hub.GetUID()).NotTo(BeEmpty())

		By("requiring NetworkAttachment creation before VM provisioning")

		attachment := fixtures.WaitNetworkAttachmentForCompute(ctx, environment, executions, pods, instance.GetId())
		Expect(attachment.Spec.Interface.Type).To(Equal(osacv1.NetworkInterfaceOverlay))
		Expect(attachment.Status.VMAttachment).NotTo(BeNil())

		By("advancing through address discovery when tenant storage mapping is ready")

		var blockedByStorage bool

		Eventually(func(g Gomega) {
			fresh := &osacv1.ComputeInstance{}
			g.Expect(environment.Client.Get(ctx, client.ObjectKeyFromObject(hub), fresh)).To(Succeed())

			for _, condition := range fresh.Status.Conditions {
				if condition.Type == string(osacv1.ComputeInstanceConditionProvisioned) &&
					condition.Reason == osacv1.ReasonTenantNotReady {
					blockedByStorage = true
					return
				}
			}

			for _, attachmentStatus := range fresh.Status.ComputeNetworkAttachmentStatuses {
				if attachmentStatus.SubnetRef == subnet.GetId() && attachmentStatus.IPAddress != "" {
					blockedByStorage = false
					return
				}
			}

			g.Expect(fresh.Status.ComputeNetworkAttachmentStatuses).To(ContainElement(
				WithTransform(func(status osacv1.ComputeNetworkAttachmentStatus) string {
					if status.SubnetRef != subnet.GetId() {
						return ""
					}

					return status.IPAddress
				}, Not(BeEmpty())),
			))
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

		if blockedByStorage {
			fixtures.CaptureScenarioEvidence(
				executions.ProfileName,
				"vmaas-lifecycle",
				[]string{"apply_network_attachment"},
				map[string]any{
					"compute_instance_id": instance.GetId(),
					"network_attachment":  attachment.GetName(),
					"blocking":            "tenant-storage-class-mapping",
				},
				nil,
			)
			Fail(
				"blocking: Kind VMaaS NETWORK_READY needs tenant StorageClass " +
					"mapping for requested tiers (virt stub is ready; not waived)",
			)
		}

		ready := fixtures.WaitComputeInstanceNetworkReady(ctx, tool, instance.GetId())
		attachmentStatuses := ready.GetStatus().GetComputeNetworkAttachmentStatuses()
		Expect(attachmentStatuses).To(HaveLen(1))
		Expect(attachmentStatuses[0].GetSubnetRef()).To(Equal(subnet.GetId()))
		internalIP := attachmentStatuses[0].GetIpAddress()
		Expect(internalIP).NotTo(BeEmpty())

		By("deleting the ComputeInstance and requiring NetworkAttachment teardown")
		fixtures.DeleteComputeInstance(ctx, tool, instance.GetId())

		instanceDeleted = true

		fixtures.WaitComputeNetworkAttachmentTeardown(
			ctx,
			environment,
			executions,
			pods,
			instance.GetId(),
			attachment,
		)

		fixtures.CaptureScenarioEvidence(
			executions.ProfileName,
			"vmaas-lifecycle",
			[]string{
				"apply_network_attachment", "delete_network_attachment",
				"create_virtual_network", "create_subnet", "create_security_group",
			},
			map[string]any{
				"compute_instance_id": instance.GetId(),
				"network_attachment":  attachment.GetName(),
				"internal_ip":         internalIP,
				"fabric":              executions.ExpectedFabric,
			},
			nil,
		)
	}, SpecTimeout(40*time.Minute))
})
