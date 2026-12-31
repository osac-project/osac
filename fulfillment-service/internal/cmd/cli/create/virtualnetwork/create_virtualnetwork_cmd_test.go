/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package virtualnetwork

import (
	"context"
	"io"
	"log/slog"
	"testing"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func TestCreateVirtualNetwork(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Create virtual network command")
}

type fakeVirtualNetworksServer struct {
	publicv1.UnimplementedVirtualNetworksServer
	request *publicv1.VirtualNetworksCreateRequest
}

func (s *fakeVirtualNetworksServer) Create(_ context.Context,
	request *publicv1.VirtualNetworksCreateRequest) (*publicv1.VirtualNetworksCreateResponse, error) {
	s.request = request
	return publicv1.VirtualNetworksCreateResponse_builder{Object: request.GetObject()}.Build(), nil
}

var _ = Describe("Create virtual network", func() {
	run := func(args ...string) (*publicv1.VirtualNetworksCreateRequest, error) {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		virtualNetworks := &fakeVirtualNetworksServer{}
		publicv1.RegisterVirtualNetworksServer(server.Registrar(), virtualNetworks)
		server.Start()

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		settings, err := config.NewSettings().SetLogger(logger).SetDir(GinkgoT().TempDir()).Build()
		Expect(err).NotTo(HaveOccurred())
		settings.SetAddress(server.Address())
		settings.SetPlaintext(true)
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(io.Discard).SetStderr(io.Discard).Build()
		Expect(err).NotTo(HaveOccurred())
		ctx := logging.LoggerIntoContext(context.Background(), logger)
		ctx = config.SettingsIntoContext(ctx, settings)
		ctx = terminal.ConsoleIntoContext(ctx, console)

		cmd := Cmd()
		cmd.SetContext(ctx)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(append([]string{"--name", "oob", "--ipv4-cidr", "10.200.5.0/24"}, args...))
		err = cmd.Execute()
		return virtualNetworks.request, err
	}

	DescribeTable("sends the interface role",
		func(role publicv1.VirtualNetworkInterfaceRole, args ...string) {
			request, err := run(args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(request.GetObject().GetSpec().GetIpv4Cidr()).To(Equal("10.200.5.0/24"))
			Expect(request.GetObject().GetSpec().GetInterfaceRole()).To(Equal(role))
		},
		Entry("primary by default", publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY),
		Entry("primary", publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY,
			"--interface-role", "primary"),
		Entry("secondary", publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY,
			"--interface-role", "secondary"),
		Entry("in any case", publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY,
			"--interface-role", "Secondary"),
	)

	It("rejects an unknown role without sending a request", func() {
		request, err := run("--interface-role", "management")
		Expect(err).To(MatchError(`invalid interface-role "management", valid values: primary, secondary`))
		Expect(request).To(BeNil())
	})
})
