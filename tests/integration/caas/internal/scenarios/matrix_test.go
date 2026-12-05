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

	It("loads every checked-in networking profile name", func() {
		Expect(catalog.ProfileNames()).To(ContainElements(
			"networking-disabled",
			"bmaas-netris",
			"bmaas-agentless-net",
			"vmaas-netris-cudn-evpn",
			"all-services-netris-cudn-evpn",
			"caas-agentless-net",
			"vmaas-agentless-cudn-evpn",
			"vmaas-no-kubernetes-manager",
		))
	})

	It("never marks contract-rejected or unqualified profiles as success targets", func() {
		for _, scenario := range catalog.Scenarios() {
			for _, profile := range scenario.Profiles {
				status := catalog.ProfileStatus(profile)

				Expect(status).NotTo(Equal(ProfileUnqualified),
					"%s must not target unqualified profile %s", scenario.ID, profile)

				if status == ProfileContractRejected {
					Expect(scenario.ExpectedOutcome).To(Equal(OutcomeReject),
						"%s targets contract-rejected profile %s but expects %s",
						scenario.ID, profile, scenario.ExpectedOutcome)
				}
			}
		}
	})

	It("keeps shared, bmaas, and vmaas scenario slices non-empty", func() {
		Expect(catalog.ForPackage("shared")).NotTo(BeEmpty())
		Expect(catalog.ForPackage("bmaas")).NotTo(BeEmpty())
		Expect(catalog.ForPackage("vmaas")).NotTo(BeEmpty())
	})

	It("maps bmaas-agentless-net into the BMaaS slice and omits caas-agentless-net success coverage", func() {
		var bmaasAgentless []Scenario

		for _, scenario := range catalog.ForProfile("bmaas-agentless-net") {
			if scenario.Package == "bmaas" && scenario.ExpectedOutcome == OutcomeSuccess {
				bmaasAgentless = append(bmaasAgentless, scenario)
			}
		}

		Expect(bmaasAgentless).NotTo(BeEmpty())

		for _, scenario := range catalog.Scenarios() {
			Expect(scenario.Profiles).NotTo(ContainElement("caas-agentless-net"),
				"%s must not claim unqualified caas-agentless-net", scenario.ID)
		}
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
