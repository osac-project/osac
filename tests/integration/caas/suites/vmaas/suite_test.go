// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package vmaas covers ComputeInstance networking Kind/AWX scenarios.
package vmaas

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
	"github.com/osac-project/osac/tests/integration/caas/internal/scenarios"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var (
	environment *harness.Environment
	tenantID    string
	executions  *awx.Installation
	tool        *fulfillmentit.Tool
	catalog     fixtures.StandaloneComputeCatalog
)

// TestVmaas runs ComputeInstance networking consumer scenarios against a prepared profile.
func TestVmaas(t *testing.T) {
	RegisterFailHandler(Fail)
	fixtures.ConfigureLogging("vmaas")
	SetDefaultEventuallyPollingInterval(time.Second)
	RunSpecs(t, "Networking VMaaS consumer")
}

var _ = SynchronizedBeforeSuite(func(ctx SpecContext) []byte {
	By("connecting to the prepared installation")

	environment = fixtures.OpenKubernetes()
	executions = fixtures.OpenAWX(ctx, environment)
	fixtures.ExpectNetworkClassReady(ctx, environment, executions)
	tool = fixtures.OpenFulfillment(ctx, environment)
	tenantID = fixtures.Tenant(ctx, tool)

	By("preparing reusable ComputeInstance catalog entries")

	catalog = fixtures.EnsureStandaloneComputeCatalog(
		ctx,
		tool.InternalView().AdminConn(),
		tool.ExternalView().UserConn(),
		tenantID,
	)

	return []byte(tenantID)
}, func(ctx SpecContext, data []byte) {
	tenantID = string(data)

	if GinkgoParallelProcess() != 1 {
		By("connecting this process to the prepared installation")

		environment = fixtures.OpenKubernetes()
		executions = fixtures.OpenAWX(ctx, environment)
		fixtures.ExpectNetworkClassReady(ctx, environment, executions)
		tool = fixtures.OpenFulfillment(ctx, environment)
		catalog = fixtures.EnsureStandaloneComputeCatalog(
			ctx,
			tool.InternalView().AdminConn(),
			tool.ExternalView().UserConn(),
			tenantID,
		)
	}
}, NodeTimeout(10*time.Minute))

var _ = Describe("VMaaS consumer scaffolding", func() {
	It("loads the runnable VMaaS lifecycle scenario", func() {
		loaded, err := scenarios.Load()
		Expect(err).NotTo(HaveOccurred())

		rows := loaded.ForProfile("vmaas-netris-cudn-evpn")

		var found bool

		for _, row := range rows {
			if row.ID == "vmaas-lifecycle" {
				found = true

				Expect(row.ExpectedOutcome).To(Equal(scenarios.OutcomeSuccess))
			}
		}

		Expect(found).To(BeTrue(), "the runnable VMaaS profile must include its lifecycle scenario")
	})
})
