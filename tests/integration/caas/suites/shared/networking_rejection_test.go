// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package shared

import (
	"fmt"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var _ = Describe("Shared networking capability rejection", Label("caas-it"), func() {
	It("rejects FabricDomain create when east-west Ethernet is unsupported", func(ctx SpecContext) {
		environment := fixtures.OpenKubernetes()
		pods, err := awx.ObserveJobPods(ctx, environment)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pods.Close)

		executions := fixtures.OpenAWX(ctx, environment)
		class := fixtures.ExpectNetworkClassReady(ctx, environment, executions)
		fixtures.ExpectSupportedConsumerProfile(class, executions)

		if !executions.NetworkingEnabled || class.Spec.FabricManager != "agentless_net" {
			Skip("FabricDomain rejection is specific to the AgentlessNet configuration")
		}

		Expect(class.Spec.FabricManager).To(Equal("agentless_net"),
			"the rejection scenario is specific to AgentlessNet capability coverage")

		tool := fixtures.OpenFulfillment(ctx, environment)
		tenantID := fixtures.Tenant(ctx, tool)

		suffix := uuid.NewString()[:8]
		network := fixtures.CreateVirtualNetwork(ctx, tool, fmt.Sprintf("reject-vn-%s", suffix), "10.211.0.0/16")

		DeferCleanup(func(cleanupCtx SpecContext) {
			fixtures.DeleteVirtualNetwork(cleanupCtx, tool, network.GetId())
		})
		fixtures.WaitVirtualNetworkReady(ctx, environment, tool, executions, pods, network)

		By("attempting an east-west FabricDomain create against AgentlessNet")

		request := publicv1.FabricDomainsCreateRequest_builder{
			Object: publicv1.FabricDomain_builder{
				Metadata: publicv1.Metadata_builder{
					Name:   fmt.Sprintf("reject-fd-%s", suffix),
					Tenant: tenantID,
				}.Build(),
				Spec: publicv1.FabricDomainSpec_builder{
					Type:           publicv1.FabricDomainType_FABRIC_DOMAIN_TYPE_ETHERNET_EW,
					Servers:        []string{"server-missing.example.test"},
					VirtualNetwork: network.GetId(),
				}.Build(),
			}.Build(),
		}.Build()

		_, createErr := publicv1.NewFabricDomainsClient(tool.ExternalView().AdminConn()).Create(ctx, request)
		Expect(createErr).To(HaveOccurred())
		Expect(status.Code(createErr)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(createErr).Message()).To(ContainSubstring("east_west"))

		_, tenantErr := publicv1.NewFabricDomainsClient(tool.ExternalView().UserConn()).Create(ctx, request)
		Expect(tenantErr).To(HaveOccurred())
		Expect(status.Code(tenantErr)).To(Equal(codes.PermissionDenied))

		AddReportEntry("networking consumer evidence", map[string]any{
			"profile":              fixtures.ConsumerProfileName(class, executions),
			"scenario_id":          "shared-capability-rejection",
			"entrypoints":          []string{"create_fabric_domain"},
			"fabric":               class.Spec.FabricManager,
			"rejection":            status.Code(createErr).String(),
			"tenant_authorization": status.Code(tenantErr).String(),
			"virtual_network_id":   network.GetId(),
		})
	}, SpecTimeout(20*time.Minute))
})
