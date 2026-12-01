// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package vmaas covers ComputeInstance networking Kind/AWX scenarios.
package vmaas

import (
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/tests/integration/caas/internal/scenarios"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

// TestVmaas runs VMaaS networking consumer scenarios against a prepared profile.
func TestVmaas(t *testing.T) {
	RegisterFailHandler(Fail)
	fixtures.ConfigureLogging("vmaas")
	SetDefaultEventuallyPollingInterval(time.Second)
	RunSpecs(t, "Networking VMaaS consumer")
}

var _ = Describe("VMaaS consumer scaffolding", func() {
	It("loads VMaaS lifecycle and contract-rejection scenario rows", func() {
		catalog, err := scenarios.Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(catalog.ForPackage("vmaas")).NotTo(BeEmpty())
		Expect(catalog.Matching(scenarios.ScenarioGate{
			Packages: []string{"vmaas"},
			Outcomes: []scenarios.Outcome{scenarios.OutcomeReject},
		})).NotTo(BeEmpty())
	})
})
