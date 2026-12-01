// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Networking consumer helpers", func() {
	Describe("RedactSecrets", func() {
		It("removes credential-like keys and preserves non-secret fields", func() {
			input := map[string]any{
				"profile":  "bmaas-netris",
				"password": "secret-value",
				"token":    "abc",
				"nested": map[string]any{
					"NETRIS_PASSWORD": "x",
					"job_id":          7,
				},
			}

			redacted, ok := RedactSecrets(input).(map[string]any)
			Expect(ok).To(BeTrue())

			Expect(redacted["profile"]).To(Equal("bmaas-netris"))
			Expect(redacted).NotTo(HaveKey("password"))
			Expect(redacted).NotTo(HaveKey("token"))

			nested, ok := redacted["nested"].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(nested).NotTo(HaveKey("NETRIS_PASSWORD"))
			Expect(nested["job_id"]).To(Equal(7))
		})
	})

	Describe("CaptureScenarioEvidence", func() {
		It("records profile, scenario, entrypoints and redacted fixture snapshot", func() {
			evidence := CaptureScenarioEvidence(
				"bmaas-netris",
				"bmaas-standalone-lifecycle",
				[]string{"apply_network_attachment", "query_dhcp_lease"},
				map[string]any{"password": "nope", "switches": 1},
				[]int{11, 12},
			)

			Expect(evidence.Profile).To(Equal("bmaas-netris"))
			Expect(evidence.ScenarioID).To(Equal("bmaas-standalone-lifecycle"))
			Expect(evidence.Entrypoints).To(Equal([]string{
				"apply_network_attachment", "query_dhcp_lease",
			}))
			Expect(evidence.AWXJobIDs).To(Equal([]int{11, 12}))
			Expect(evidence.FixtureSnapshot).To(ContainSubstring(`"switches":1`))
			Expect(evidence.FixtureSnapshot).NotTo(ContainSubstring("nope"))
			Expect(evidence.FixtureSnapshot).NotTo(ContainSubstring("password"))
		})
	})

	Describe("CleanupOrder", func() {
		It("accepts observed steps that respect required precedence", func() {
			required := []CleanupStep{
				{Name: "external_ip_attachment"},
				{Name: "external_ip"},
				{Name: "workload"},
				{Name: "network_attachment"},
			}
			observed := []CleanupStep{
				{Name: "external_ip_attachment"},
				{Name: "other"},
				{Name: "external_ip"},
				{Name: "workload"},
				{Name: "network_attachment"},
			}

			Expect(CleanupOrder(required, observed)).To(Succeed())
		})

		It("rejects out-of-order required cleanup steps", func() {
			required := []CleanupStep{
				{Name: "external_ip_attachment"},
				{Name: "network_attachment"},
			}
			observed := []CleanupStep{
				{Name: "network_attachment"},
				{Name: "external_ip_attachment"},
			}

			Expect(CleanupOrder(required, observed)).To(MatchError(ContainSubstring("cleanup order")))
		})
	})

	Describe("MatchRejection", func() {
		It("requires every substring to appear in the error text", func() {
			err := MatchRejection(
				"rpc error: code = FailedPrecondition desc = eastWestEthernet unsupported",
				"FailedPrecondition", "eastWestEthernet",
			)
			Expect(err).NotTo(HaveOccurred())
		})

		It("fails when a required substring is missing", func() {
			err := MatchRejection("INVALID_ARGUMENT: immutable field", "FailedPrecondition")
			Expect(err).To(MatchError(ContainSubstring("FailedPrecondition")))
		})
	})
})
