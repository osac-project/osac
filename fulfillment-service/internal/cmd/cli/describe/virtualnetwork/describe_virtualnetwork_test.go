/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package virtualnetwork

import (
	"bytes"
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

func formatVirtualNetwork(vn *publicv1.VirtualNetwork) string {
	var buf bytes.Buffer
	Expect(RenderVirtualNetwork(&buf, vn)).To(Succeed())
	return buf.String()
}

var _ = Describe("Describe Virtual Network", func() {
	Describe("Rendering tests", func() {
		It("should display all fields when set", func() {
			msg := "Network ready"
			vn := publicv1.VirtualNetwork_builder{
				Id: "vnet-001",
				Metadata: publicv1.Metadata_builder{
					Name: "example-vn",
				}.Build(),
				Spec: publicv1.VirtualNetworkSpec_builder{
					Ipv4Cidr: new("10.0.0.0/16"),
				}.Build(),
				Status: publicv1.VirtualNetworkStatus_builder{
					State:   publicv1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
					Message: &msg,
				}.Build(),
			}.Build()

			output := formatVirtualNetwork(vn)
			Expect(output).To(ContainSubstring("vnet-001"))
			Expect(output).To(ContainSubstring("example-vn"))
			Expect(output).To(ContainSubstring("10.0.0.0/16"))
			Expect(output).To(ContainSubstring("READY"))
			Expect(output).To(ContainSubstring("Network ready"))
		})

		It("should show '-' for name, state, and message when status is nil", func() {
			vn := publicv1.VirtualNetwork_builder{
				Id:   "vnet-002",
				Spec: publicv1.VirtualNetworkSpec_builder{}.Build(),
			}.Build()

			output := formatVirtualNetwork(vn)
			Expect(output).To(MatchRegexp(`Name:\s+-`))
			Expect(output).To(MatchRegexp(`State:\s+-`))
			Expect(output).To(MatchRegexp(`Message:\s+-`))
		})

		It("should show the interface role, primary when unset", func() {
			Expect(formatVirtualNetwork(&publicv1.VirtualNetwork{})).To(MatchRegexp(`Interface role:\s+PRIMARY`))
			vn := publicv1.VirtualNetwork_builder{
				Spec: publicv1.VirtualNetworkSpec_builder{
					InterfaceRole: publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY,
				}.Build(),
			}.Build()
			Expect(formatVirtualNetwork(vn)).To(MatchRegexp(`Interface role:\s+SECONDARY`))
		})

		It("should show '-' for IPv4 CIDR when not set", func() {
			vn := publicv1.VirtualNetwork_builder{
				Id:   "vnet-003",
				Spec: publicv1.VirtualNetworkSpec_builder{}.Build(),
			}.Build()

			output := formatVirtualNetwork(vn)
			Expect(output).To(MatchRegexp(`IPv4 CIDR:\s+-`))
			Expect(output).NotTo(ContainSubstring("IPv6"))
		})

		It("should strip VIRTUAL_NETWORK_STATE_ prefix from state", func() {
			vn := publicv1.VirtualNetwork_builder{
				Id:   "vnet-005",
				Spec: publicv1.VirtualNetworkSpec_builder{}.Build(),
				Status: publicv1.VirtualNetworkStatus_builder{
					State: publicv1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
				}.Build(),
			}.Build()

			output := formatVirtualNetwork(vn)
			Expect(output).To(ContainSubstring("READY"))
			Expect(output).NotTo(ContainSubstring("VIRTUAL_NETWORK_STATE_"))
		})

		It("should show '-' for message when status has no message", func() {
			vn := publicv1.VirtualNetwork_builder{
				Id:   "vnet-006",
				Spec: publicv1.VirtualNetworkSpec_builder{}.Build(),
				Status: publicv1.VirtualNetworkStatus_builder{
					State: publicv1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
				}.Build(),
			}.Build()

			output := formatVirtualNetwork(vn)
			Expect(output).To(MatchRegexp(`Message:\s+-`))
		})
	})
})

type tenantScopedVirtualNetworksServer struct {
	publicv1.UnimplementedVirtualNetworksServer
	filter string
	items  []*publicv1.VirtualNetwork
}

func (s *tenantScopedVirtualNetworksServer) List(
	_ context.Context, request *publicv1.VirtualNetworksListRequest,
) (*publicv1.VirtualNetworksListResponse, error) {
	s.filter = request.GetFilter()
	return publicv1.VirtualNetworksListResponse_builder{
		Items: s.items,
		Size:  int32(len(s.items)),
		Total: int32(len(s.items)),
	}.Build(), nil
}

var _ = Describe("Describe Virtual Network tenant scoping", func() {
	It("scopes the lookup to the selected tenant", func() {
		server := testutils.NewServer()
		DeferCleanup(server.Stop)
		virtualNetworks := &tenantScopedVirtualNetworksServer{
			items: []*publicv1.VirtualNetwork{publicv1.VirtualNetwork_builder{Id: "vn-id"}.Build()},
		}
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
		ctx = config.TenantIntoContext(ctx, "tenant-a")

		cmd := Cmd()
		cmd.SetContext(ctx)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"tenant-net"})
		Expect(cmd.Execute()).To(Succeed())

		Expect(virtualNetworks.filter).To(Equal(
			`(this.id == "tenant-net" || this.metadata.name == "tenant-net") && this.metadata.tenant == "tenant-a"`,
		))
	})
})
