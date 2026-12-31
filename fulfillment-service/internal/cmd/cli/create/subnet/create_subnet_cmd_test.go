/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package subnet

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

func TestCreateSubnet(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Create subnet command")
}

type fakeVirtualNetworksServer struct {
	publicv1.UnimplementedVirtualNetworksServer
}

func (s *fakeVirtualNetworksServer) List(context.Context,
	*publicv1.VirtualNetworksListRequest) (*publicv1.VirtualNetworksListResponse, error) {
	return publicv1.VirtualNetworksListResponse_builder{
		Items: []*publicv1.VirtualNetwork{publicv1.VirtualNetwork_builder{Id: "vn-id"}.Build()},
		Size:  1,
		Total: 1,
	}.Build(), nil
}

type fakeSubnetsServer struct {
	publicv1.UnimplementedSubnetsServer
	request *publicv1.SubnetsCreateRequest
}

func (s *fakeSubnetsServer) Create(_ context.Context,
	request *publicv1.SubnetsCreateRequest) (*publicv1.SubnetsCreateResponse, error) {
	s.request = request
	return publicv1.SubnetsCreateResponse_builder{Object: request.GetObject()}.Build(), nil
}

var _ = Describe("Create subnet", func() {
	DescribeTable("sends the address assignment",
		func(assignment publicv1.SubnetIpv4AddressAssignment, args ...string) {
			server := testutils.NewServer()
			DeferCleanup(server.Stop)
			subnets := &fakeSubnetsServer{}
			publicv1.RegisterVirtualNetworksServer(server.Registrar(), &fakeVirtualNetworksServer{})
			publicv1.RegisterSubnetsServer(server.Registrar(), subnets)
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
			cmd.SetArgs(append([]string{
				"--name", "oob", "--virtual-network", "oob", "--ipv4-cidr", "10.200.5.0/25",
			}, args...))
			Expect(cmd.Execute()).To(Succeed())
			spec := subnets.request.GetObject().GetSpec()
			Expect(spec.GetVirtualNetwork().GetId()).To(Equal("vn-id"))
			Expect(spec.GetIpv4AddressAssignment()).To(Equal(assignment))
		},
		Entry("left to the server by default",
			publicv1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_UNSPECIFIED),
		Entry("static", publicv1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC, "--static"),
	)
})
