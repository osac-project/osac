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
	"context"
	"log/slog"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type fakeCapabilitiesServer struct {
	publicv1.UnimplementedCapabilitiesServer
	response *publicv1.CapabilitiesGetResponse
	calls    int
}

func (s *fakeCapabilitiesServer) Get(context.Context,
	*publicv1.CapabilitiesGetRequest) (*publicv1.CapabilitiesGetResponse, error) {
	s.calls++
	return s.response, nil
}

var _ = Describe("Get capabilities", func() {
	var fake *fakeCapabilitiesServer

	run := func(args ...string) (string, error) {
		GinkgoHelper()
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		publicv1.RegisterCapabilitiesServer(server.Registrar(), fake)
		server.Start()

		logger := slog.New(slog.NewTextHandler(GinkgoWriter, nil))
		stdout := &bytes.Buffer{}
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(stdout).SetStderr(GinkgoWriter).Build()
		Expect(err).ToNot(HaveOccurred())
		settings, err := config.NewSettings().SetLogger(logger).SetDir(GinkgoT().TempDir()).Build()
		Expect(err).ToNot(HaveOccurred())
		settings.SetAddress(server.Address())
		settings.SetPlaintext(true)

		command := Cmd()
		command.SilenceErrors = true
		command.SilenceUsage = true
		command.SetArgs(append([]string{}, args...))
		ctx := terminal.ConsoleIntoContext(config.SettingsIntoContext(context.Background(), settings), console)
		err = command.ExecuteContext(ctx)
		return stdout.String(), err
	}

	BeforeEach(func() {
		fake = &fakeCapabilitiesServer{
			response: publicv1.CapabilitiesGetResponse_builder{
				EnabledServices: []publicv1.ServiceTier{
					publicv1.ServiceTier_SERVICE_TIER_CAAS,
					publicv1.ServiceTier_SERVICE_TIER_VMAAS,
				},
				Networking: publicv1.NetworkingCapabilities_builder{SecondaryInterfaces: true}.Build(),
			}.Build(),
		}
	})

	It("prints the services and the secondary interfaces", func() {
		Expect(run()).To(Equal("Services: caas, vmaas\nNetworking:\n  Secondary interfaces: true\n"))
	})

	It("prints false when the deployment offers no secondary interfaces", func() {
		fake.response.GetNetworking().SetSecondaryInterfaces(false)
		Expect(run()).To(Equal("Services: caas, vmaas\nNetworking:\n  Secondary interfaces: false\n"))
	})

	It("prints false and no services for an empty response", func() {
		fake.response = &publicv1.CapabilitiesGetResponse{}
		Expect(run()).To(Equal("Services: -\nNetworking:\n  Secondary interfaces: false\n"))
	})

	DescribeTable("prints the response in structured formats",
		func(format string, match func(any) OmegaMatcher) {
			stdout, err := run("-o", format)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(match(`{
				"enabled_services": ["SERVICE_TIER_CAAS", "SERVICE_TIER_VMAAS"],
				"networking": {"secondary_interfaces": true}
			}`))
		},
		Entry("JSON", "json", MatchJSON),
		Entry("YAML", "yaml", MatchYAML),
	)

	It("rejects an unknown format before calling the server", func() {
		_, err := run("-o", "xml")
		Expect(err).To(MatchError("unknown output format 'xml', should be 'table', 'json' or 'yaml'"))
		Expect(fake.calls).To(BeZero())
	})
})
