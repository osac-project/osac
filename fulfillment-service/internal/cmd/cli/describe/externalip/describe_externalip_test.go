/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package externalip

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func formatExternalIP(eip *publicv1.ExternalIP) string {
	var buf bytes.Buffer
	RenderExternalIP(&buf, eip)
	return buf.String()
}

var _ = Describe("Describe External IP", func() {
	Describe("Rendering tests", func() {
		It("shows '-' for the consumer when the attribution is unset", func() {
			eip := publicv1.ExternalIP_builder{
				Id:     "eip-001",
				Status: publicv1.ExternalIPStatus_builder{}.Build(),
			}.Build()

			output := formatExternalIP(eip)
			Expect(output).To(MatchRegexp(`Consumer:\s+-`))
		})

		DescribeTable("renders the consuming resource from the attribution",
			func(attribution *publicv1.ExternalIPAttribution, expected string) {
				eip := publicv1.ExternalIP_builder{
					Id: "eip-002",
					Status: publicv1.ExternalIPStatus_builder{
						Attached:    true,
						Attribution: attribution,
					}.Build(),
				}.Build()

				output := formatExternalIP(eip)
				Expect(output).To(ContainSubstring("Attached:  true"))
				Expect(output).To(ContainSubstring(expected))
			},
			Entry("compute instance", publicv1.ExternalIPAttribution_builder{
				ComputeInstance: publicv1.ComputeInstanceLocalReference_builder{
					Id: "vm-001", Name: "web-server",
				}.Build(),
			}.Build(), "ComputeInstance web-server (vm-001)"),
			Entry("cluster", publicv1.ExternalIPAttribution_builder{
				Cluster: publicv1.ClusterLocalReference_builder{
					Id: "cluster-001", Name: "prod-cluster",
				}.Build(),
			}.Build(), "Cluster prod-cluster (cluster-001)"),
			Entry("bare metal instance", publicv1.ExternalIPAttribution_builder{
				BaremetalInstance: publicv1.BareMetalInstanceLocalReference_builder{
					Id: "bmi-001", Name: "metal-host",
				}.Build(),
			}.Build(), "BareMetalInstance metal-host (bmi-001)"),
			Entry("nat gateway", publicv1.ExternalIPAttribution_builder{
				NatGateway: publicv1.NATGatewayLocalReference_builder{
					Id: "nat-001", Name: "egress-gateway",
				}.Build(),
			}.Build(), "NATGateway egress-gateway (nat-001)"),
		)
	})
})
