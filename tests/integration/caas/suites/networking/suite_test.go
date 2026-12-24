// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package networking verifies installed manager dispatch and native provider cleanup.
package networking

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

func TestNetworking(t *testing.T) {
	RegisterFailHandler(Fail)
	fixtures.ConfigureLogging("networking")
	SetDefaultEventuallyPollingInterval(time.Second)
	SetDefaultConsistentlyPollingInterval(time.Second)
	RunSpecs(t, "CaaS networking")
}

var _ = Describe("installed networking managers", Label("caas-it"), func() {
	It("runs default networking through the selected managers and cleans it up", Label("networking-smoke"),
		func(ctx SpecContext) {
			environment := fixtures.OpenKubernetes()
			pods, err := awx.ObserveJobPods(ctx, environment)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(pods.Close)

			executions := fixtures.OpenAWX(ctx, environment)
			class := fixtures.ExpectNetworkClassReady(ctx, environment, executions)

			tool := fixtures.NewFulfillmentTool(environment)
			DeferCleanup(tool.Close, NodeTimeout(2*time.Minute))
			Expect(tool.Connect(ctx)).To(Succeed())
			fixtures.ExpectReportedNetworkManagers(ctx, tool, class)

			tenantID := fixtures.CreateNetworkingTenant(ctx, tool)

			var resources []osacv1.NetworkResourceObject

			agentlessVLAN := 0

			DeferCleanup(func(cleanupCtx SpecContext) {
				fixtures.DeleteNetworkingTenant(cleanupCtx, tool, tenantID)
				fixtures.ExpectNetworkingTenantCleanup(
					cleanupCtx, environment, executions, pods, tenantID, resources, agentlessVLAN,
				)
			}, NodeTimeout(25*time.Minute))

			fixtures.WaitForTenantReady(ctx, tool, tenantID)
			resources, err = fixtures.DefaultNetworkResources(ctx, environment, tenantID)
			Expect(err).NotTo(HaveOccurred())
			Expect(resources).NotTo(BeEmpty(), "the test tenant must own its default networking resources")

			agentlessVLAN = fixtures.ExpectTenantNetworkJobs(ctx, environment, executions, pods, tenantID, class)

			if executions.NetworkingEnabled && class.Spec.K8sManager == "cudn_evpn" {
				fixtures.ExpectCUDNManagerReady(ctx, environment, tenantID)
			}
		}, SpecTimeout(35*time.Minute))
})
