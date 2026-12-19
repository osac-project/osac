// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package vmaas covers ComputeInstance networking Kind/AWX scenarios.
package vmaas

import (
	"encoding/json"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var (
	environment    *harness.Environment
	tenantID       string
	executions     *awx.Installation
	tool           *fulfillmentit.Tool
	catalog        fixtures.StandaloneComputeCatalog
	vmaasSupported bool
)

type suiteData struct {
	TenantID       string
	VMaaSSupported bool
}

// TestVmaas runs ComputeInstance networking consumers against the prepared installation.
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
	class := fixtures.ExpectNetworkClassReady(ctx, environment, executions)
	fixtures.ExpectSupportedConsumerProfile(class, executions)

	tool = fixtures.OpenFulfillment(ctx, environment)
	tenantID = fixtures.Tenant(ctx, tool)

	supported, supportErr := fixtures.SupportsVMaaSConsumer(ctx, environment, tenantID, class, executions)
	Expect(supportErr).NotTo(HaveOccurred())

	vmaasSupported = supported
	if vmaasSupported {
		By("preparing reusable ComputeInstance catalog entries")

		catalog = fixtures.EnsureStandaloneComputeCatalog(
			ctx,
			tool.InternalView().AdminConn(),
			tool.ExternalView().UserConn(),
			tenantID,
		)
	}

	data, err := json.Marshal(suiteData{TenantID: tenantID, VMaaSSupported: vmaasSupported})
	Expect(err).NotTo(HaveOccurred())

	return data
}, func(ctx SpecContext, data []byte) {
	var shared suiteData

	Expect(json.Unmarshal(data, &shared)).To(Succeed())
	tenantID = shared.TenantID
	vmaasSupported = shared.VMaaSSupported

	if GinkgoParallelProcess() != 1 {
		By("connecting this process to the prepared installation")

		environment = fixtures.OpenKubernetes()
		executions = fixtures.OpenAWX(ctx, environment)
		class := fixtures.ExpectNetworkClassReady(ctx, environment, executions)
		fixtures.ExpectSupportedConsumerProfile(class, executions)

		tool = fixtures.OpenFulfillment(ctx, environment)

		supported, supportErr := fixtures.SupportsVMaaSConsumer(ctx, environment, tenantID, class, executions)
		Expect(supportErr).NotTo(HaveOccurred())
		Expect(supported).To(Equal(vmaasSupported),
			"all suite processes must select the same VMaaS profile")

		if vmaasSupported {
			catalog = fixtures.EnsureStandaloneComputeCatalog(
				ctx,
				tool.InternalView().AdminConn(),
				tool.ExternalView().UserConn(),
				tenantID,
			)
		}
	}
}, NodeTimeout(10*time.Minute))
