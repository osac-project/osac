/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package natgateway

import (
	"context"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type tenantVirtualNetworksServer struct {
	publicv1.UnimplementedVirtualNetworksServer
	filter string
	items  []*publicv1.VirtualNetwork
}

func (s *tenantVirtualNetworksServer) List(
	_ context.Context, request *publicv1.VirtualNetworksListRequest,
) (*publicv1.VirtualNetworksListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.VirtualNetworksListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

type tenantExternalIPsServer struct {
	publicv1.UnimplementedExternalIPsServer
	filter string
	items  []*publicv1.ExternalIP
	called bool
}

func (s *tenantExternalIPsServer) List(
	_ context.Context, request *publicv1.ExternalIPsListRequest,
) (*publicv1.ExternalIPsListResponse, error) {
	s.called = true
	s.filter = request.GetFilter()
	return publicv1.ExternalIPsListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

type tenantNATGatewaysServer struct {
	publicv1.UnimplementedNATGatewaysServer
	request *publicv1.NATGatewaysCreateRequest
}

func (s *tenantNATGatewaysServer) Create(
	_ context.Context, request *publicv1.NATGatewaysCreateRequest,
) (*publicv1.NATGatewaysCreateResponse, error) {
	s.request = request
	return publicv1.NATGatewaysCreateResponse_builder{
		Object: request.GetObject(),
	}.Build(), nil
}

var _ = Describe("Create NAT gateway", func() {
	runCreate := func(virtualNetworks []*publicv1.VirtualNetwork, externalIPs []*publicv1.ExternalIP) (
		*tenantVirtualNetworksServer, *tenantExternalIPsServer, *tenantNATGatewaysServer, error,
	) {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		vns := &tenantVirtualNetworksServer{items: virtualNetworks}
		eips := &tenantExternalIPsServer{items: externalIPs}
		natGateways := &tenantNATGatewaysServer{}
		publicv1.RegisterVirtualNetworksServer(server.Registrar(), vns)
		publicv1.RegisterExternalIPsServer(server.Registrar(), eips)
		publicv1.RegisterNATGatewaysServer(server.Registrar(), natGateways)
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
		ctx = config.TenantIntoContext(ctx, "tenant-a")
		ctx = config.ProjectIntoContext(ctx, "project-a")

		cmd := Cmd()
		cmd.SetContext(ctx)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{
			"--name", "natgw",
			"--virtual-network", "tenant-net",
			"--externalip", "tenant-eip",
		})
		return vns, eips, natGateways, cmd.Execute()
	}

	It("scopes both dependencies to the selected tenant and creates the gateway", func() {
		vns, eips, natGateways, err := runCreate(
			[]*publicv1.VirtualNetwork{publicv1.VirtualNetwork_builder{Id: "vn-id"}.Build()},
			[]*publicv1.ExternalIP{publicv1.ExternalIP_builder{Id: "eip-id"}.Build()},
		)
		Expect(err).NotTo(HaveOccurred())

		Expect(vns.filter).To(Equal(
			`(this.id == "tenant-net" || this.metadata.name == "tenant-net") && this.metadata.tenant == "tenant-a"`,
		))
		Expect(eips.filter).To(Equal(
			`(this.id == "tenant-eip" || this.metadata.name == "tenant-eip") && this.metadata.tenant == "tenant-a"`,
		))

		Expect(natGateways.request).NotTo(BeNil())
		Expect(natGateways.request.GetObject().GetMetadata().GetTenant()).To(Equal("tenant-a"))
		Expect(natGateways.request.GetObject().GetMetadata().GetProject()).To(Equal("project-a"))
		Expect(natGateways.request.GetObject().GetSpec().GetVirtualNetwork().GetId()).To(Equal("vn-id"))
		Expect(natGateways.request.GetObject().GetSpec().GetExternalIp().GetId()).To(Equal("eip-id"))
	})

	It("does not create a gateway when the virtual network is outside the selected tenant", func() {
		vns, eips, natGateways, err := runCreate(nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not found"))

		Expect(vns.filter).To(Equal(
			`(this.id == "tenant-net" || this.metadata.name == "tenant-net") && this.metadata.tenant == "tenant-a"`,
		))
		Expect(eips.called).To(BeFalse())
		Expect(natGateways.request).To(BeNil())
	})
})
