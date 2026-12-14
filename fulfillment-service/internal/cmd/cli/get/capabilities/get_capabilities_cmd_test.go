/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package capabilities

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/output"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func formatTable(response *publicv1.CapabilitiesGetResponse) string {
	buffer := &bytes.Buffer{}
	Expect(renderTable(buffer, response)).To(Succeed())
	return buffer.String()
}

var _ = Describe("renderTable", func() {
	It("renders the enabled services and the networking capability", func() {
		output := formatTable(publicv1.CapabilitiesGetResponse_builder{
			EnabledServices: []publicv1.ServiceTier{
				publicv1.ServiceTier_SERVICE_TIER_CAAS,
				publicv1.ServiceTier_SERVICE_TIER_VMAAS,
			},
			Networking: publicv1.NetworkingCapabilities_builder{SecondaryInterfaces: true}.Build(),
		}.Build())
		Expect(output).To(Equal("Services: caas, vmaas\nNetworking:\n  Secondary interfaces: true\n"))
	})

	It("renders false secondary interfaces when they are not offered", func() {
		output := formatTable(publicv1.CapabilitiesGetResponse_builder{
			EnabledServices: []publicv1.ServiceTier{publicv1.ServiceTier_SERVICE_TIER_VMAAS},
			Networking:      publicv1.NetworkingCapabilities_builder{SecondaryInterfaces: false}.Build(),
		}.Build())
		Expect(output).To(Equal("Services: vmaas\nNetworking:\n  Secondary interfaces: false\n"))
	})

	It("renders a placeholder when no service is enabled", func() {
		output := formatTable(publicv1.CapabilitiesGetResponse_builder{}.Build())
		Expect(output).To(Equal("Services: -\nNetworking:\n  Secondary interfaces: false\n"))
	})
})

var _ = Describe("output.Encode", func() {
	It("encodes the response with proto field names", func() {
		value, err := output.Encode(publicv1.CapabilitiesGetResponse_builder{
			Networking: publicv1.NetworkingCapabilities_builder{SecondaryInterfaces: true}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(value).To(HaveKeyWithValue("networking",
			map[string]any{"secondary_interfaces": true}))
	})
})
