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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubevirtv1 "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var _ = Describe("VMaaS networking lifecycle", Label("caas-it"), func() {
	It("creates NetworkAttachment before the VM and reaches NETWORK_READY when storage allows", func(ctx SpecContext) {
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		if !vmaasSupported {
			Skip("VMaaS lifecycle requires Netris cudn_evpn and a tenant StorageClass mapping for the compute tier")
		}

		suffix := uuid.NewString()[:8]
		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("ci-vn-%s", suffix), "10.230.0.0/16")

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)

		subnet := fixtures.CreateSubnet(ctx, tool, fmt.Sprintf("ci-subnet-%s", suffix), network.GetId(), "10.230.1.0/24")

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSubnet(cleanupCtx, tool, subnet.GetId())
		})
		fixtures.WaitSubnetReady(ctx, environment, tool, executions, pods, subnet)

		group := fixtures.CreateSecurityGroup(
			ctx,
			tool,
			fmt.Sprintf("ci-sg-%s", suffix),
			network.GetId(),
			[]*publicv1.SecurityRule{fixtures.TCPIngressRule("0.0.0.0/0", 22)},
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteSecurityGroup(cleanupCtx, tool, group.GetId())
		})
		fixtures.WaitSecurityGroupReady(ctx, environment, tool, executions, pods, group)

		By("creating a ComputeInstance with an overlay attachment")

		instance := fixtures.CreateComputeInstance(
			ctx,
			tool,
			fmt.Sprintf("ci-net-%s", suffix),
			catalog,
			fixtures.ComputeNetworkAttachment(subnet.GetId(), group.GetId()),
			true,
		)

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.CleanupComputeInstance(cleanupCtx, environment, tool, instance.GetId())
		}, NodeTimeout(20*time.Minute))

		hub := fixtures.WaitComputeInstanceProjected(ctx, environment, instance.GetId())
		Expect(hub.GetUID()).NotTo(BeEmpty())

		By("requiring NetworkAttachment creation before VM provisioning")

		attachment := fixtures.WaitNetworkAttachmentForCompute(ctx, environment, executions, pods, instance.GetId())
		Expect(attachment.Spec.Interface.Type).To(Equal(osacv1.NetworkInterfaceOverlay))
		Expect(attachment.Status.VMAttachment).NotTo(BeNil())

		var attachmentReady metav1.Time

		for _, condition := range attachment.Status.Conditions {
			if condition.Type == "Ready" && condition.Status == metav1.ConditionTrue {
				attachmentReady = condition.LastTransitionTime
			}
		}

		Expect(attachmentReady).NotTo(BeZero(), "NetworkAttachment readiness must include its transition time")

		var vm *kubevirtv1.VirtualMachine

		Eventually(func() error {
			freshHub := &osacv1.ComputeInstance{}
			if err := environment.Client.Get(ctx, client.ObjectKeyFromObject(hub), freshHub); err != nil {
				return err
			}

			vmKey := client.ObjectKey{
				Namespace: freshHub.GetVirtualMachineReferenceNamespace(),
				Name:      freshHub.GetVirtualMachineReferenceKubeVirtVirtualMachineName(),
			}
			if vmKey.Namespace == "" || vmKey.Name == "" {
				return fmt.Errorf("ComputeInstance has not reported its VirtualMachine reference")
			}

			vm = &kubevirtv1.VirtualMachine{}

			return environment.Client.Get(ctx, vmKey, vm)
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5*time.Minute).Should(Succeed(),
			"the VM should be created after its NetworkAttachment becomes ready")
		Expect(vm.CreationTimestamp.Time).NotTo(BeTemporally("<", attachmentReady.Time),
			"VM creation must follow NetworkAttachment readiness")

		By("advancing through address discovery when tenant storage mapping is ready")

		var (
			internalIP        string
			latestProvisioned string
		)

		Eventually(func() error {
			fresh := &osacv1.ComputeInstance{}
			if err := environment.Client.Get(ctx, client.ObjectKeyFromObject(hub), fresh); err != nil {
				return err
			}

			latestProvisioned = "not reported"

			for _, condition := range fresh.Status.Conditions {
				if condition.Type == string(osacv1.ComputeInstanceConditionProvisioned) {
					latestProvisioned = fmt.Sprintf("%s: %s", condition.Reason, condition.Message)
				}
			}

			for _, attachmentStatus := range fresh.Status.ComputeNetworkAttachmentStatuses {
				if attachmentStatus.SubnetRef == subnet.GetId() && attachmentStatus.IPAddress != "" {
					internalIP = attachmentStatus.IPAddress
					return nil
				}
			}

			return fmt.Errorf("ComputeInstance has no address for Subnet %s; latest PROVISIONED condition: %s",
				subnet.GetId(), latestProvisioned)
		}).WithContext(ctx).WithPolling(time.Second).WithTimeout(5 * time.Minute).Should(Succeed())

		ready := fixtures.WaitComputeInstanceNetworkReady(ctx, tool, instance.GetId())
		attachmentStatuses := ready.GetStatus().GetComputeNetworkAttachmentStatuses()
		Expect(attachmentStatuses).To(HaveLen(1))
		Expect(attachmentStatuses[0].GetSubnetRef()).To(Equal(subnet.GetId()))
		Expect(attachmentStatuses[0].GetIpAddress()).To(Equal(internalIP))
		fixtures.ExpectStartedJob(ctx, executions, hub, fixtures.ComputeInstanceCreatePlaybook, pods)
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.ComputeInstanceCreatePlaybook, pods)

		By("deleting the ComputeInstance and requiring NetworkAttachment teardown")
		fixtures.DeleteComputeInstance(ctx, tool, instance.GetId())

		fixtures.WaitComputeNetworkAttachmentTeardown(
			ctx,
			environment,
			executions,
			pods,
			instance.GetId(),
			attachment,
		)
		fixtures.ExpectSuccessfulJobs(ctx, executions, hub, fixtures.ComputeInstanceDeletePlaybook, pods)

		AddReportEntry("networking consumer evidence", map[string]any{
			"profile":     fixtures.ConsumerProfileName(networkClass, environment),
			"scenario_id": "vmaas-lifecycle",
			"entrypoints": []string{
				"apply_network_attachment", "delete_network_attachment",
				"create_virtual_network", "create_subnet", "create_security_group",
			},
			"compute_instance_id": instance.GetId(),
			"network_attachment":  attachment.GetName(),
			"internal_ip":         internalIP,
			"fabric":              networkClass.Spec.FabricManager,
		})
	}, SpecTimeout(40*time.Minute))
})
