// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package scenarios

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Consumer scenario matrix", func() {
	var catalog *Catalog

	BeforeEach(func() {
		var err error

		catalog, err = Load()
		Expect(err).NotTo(HaveOccurred())
	})

	It("loads the current CaaS networking configurations", func() {
		Expect(catalog.ProfileNames()).To(ConsistOf(
			"networking-disabled",
			"netris",
			"agentless-net",
		))
	})

	It("only maps consumer scenarios to runnable configurations", func() {
		for _, scenario := range catalog.Scenarios() {
			for _, profile := range scenario.Profiles {
				Expect(catalog.ProfileStatus(profile)).To(Equal(ProfileRunnable),
					"%s must target a runnable configuration %s", scenario.ID, profile)
			}
		}
	})

	It("keeps shared, bmaas, and vmaas scenario slices non-empty", func() {
		Expect(catalog.ForPackage("shared")).NotTo(BeEmpty())
		Expect(catalog.ForPackage("bmaas")).NotTo(BeEmpty())
		Expect(catalog.ForPackage("vmaas")).NotTo(BeEmpty())
	})

	It("maps the AgentlessNet configuration into the BMaaS slice", func() {
		var bmaasAgentless []Scenario

		for _, scenario := range catalog.ForProfile("agentless-net") {
			if scenario.Package == "bmaas" && scenario.ExpectedOutcome == OutcomeSuccess {
				bmaasAgentless = append(bmaasAgentless, scenario)
			}
		}

		Expect(bmaasAgentless).NotTo(BeEmpty())
	})

	It("requires every success scenario to name at least one production entrypoint", func() {
		for _, scenario := range catalog.Scenarios() {
			if scenario.ExpectedOutcome != OutcomeSuccess {
				continue
			}

			Expect(scenario.Entrypoints).NotTo(BeEmpty(),
				"%s success scenario must map production entrypoints", scenario.ID)
		}
	})

	It("selects profiles that declare required services", func() {
		selected := catalog.Matching(ScenarioGate{
			RequireServices: []string{"vmaas"},
			Outcomes:        []Outcome{OutcomeSuccess},
		})

		Expect(selected).NotTo(BeEmpty())

		for _, scenario := range selected {
			for _, profile := range scenario.Profiles {
				Expect(catalog.ProfileServices(profile)).To(ContainElement("vmaas"),
					"%s profile %s missing vmaas", scenario.ID, profile)
			}
		}
	})
})
