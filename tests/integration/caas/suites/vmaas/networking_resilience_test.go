// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package vmaas

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/tests/integration/caas/internal/scenarios"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

var _ = Describe("VMaaS networking resilience", func() {
	It("records contract-rejected VMaaS profiles as reject outcomes only", func() {
		fixtures.SkipUnlessScenario(executions, "vmaas-contract-rejection")

		catalog, err := scenarios.Load()
		Expect(err).NotTo(HaveOccurred())

		var matched bool

		for _, scenario := range catalog.ForProfile(executions.ProfileName) {
			if scenario.ID != "vmaas-contract-rejection" {
				continue
			}

			matched = true

			Expect(scenario.ExpectedOutcome).To(Equal(scenarios.OutcomeReject))
		}

		Expect(matched).To(BeTrue())

		fixtures.CaptureScenarioEvidence(
			executions.ProfileName,
			"vmaas-contract-rejection",
			nil,
			map[string]any{
				"profile": executions.ProfileName,
				"outcome": "reject",
			},
			nil,
		)
	}, SpecTimeout(2*time.Minute))
})
