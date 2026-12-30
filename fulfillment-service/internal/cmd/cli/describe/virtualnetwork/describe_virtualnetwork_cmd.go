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
	"fmt"
	"io"
	"log/slog"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Cmd creates the command to describe a virtual network.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "virtualnetwork [FLAG...] ID|NAME",
		Aliases:               []string{"virtualnetworks"},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE:                  runner.run,
	}
	return result
}

type runnerContext struct {
	logger  *slog.Logger
	console *terminal.Console
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	ref := args[0]

	ctx := cmd.Context()

	c.logger = logging.LoggerFromContext(ctx)
	c.console = terminal.ConsoleFromContext(ctx)

	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	client := publicv1.NewVirtualNetworksClient(conn)

	matched, err := lookup.FindScoped(ctx, ref, "virtual network", func(filter string, limit int32) ([]*publicv1.VirtualNetwork, error) {
		resp, err := client.List(ctx, publicv1.VirtualNetworksListRequest_builder{
			Filter: new(filter),
			Limit:  new(limit),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to describe virtual network: %w", err)
		}
		return resp.GetItems(), nil
	})
	if err != nil {
		return err
	}

	return RenderVirtualNetwork(c.console, matched)
}

// RenderVirtualNetwork writes a formatted description of vn to w.
func RenderVirtualNetwork(w io.Writer, vn *publicv1.VirtualNetwork) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	name := "-"
	if v := vn.GetMetadata().GetName(); v != "" {
		name = v
	}

	ipv4Cidr := "-"
	if v := vn.GetSpec().GetIpv4Cidr(); v != "" {
		ipv4Cidr = v
	}

	// A server that doesn't know the role has only primary networks.
	interfaceRole := "PRIMARY"
	if vn.GetSpec().GetInterfaceRole() ==
		publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY {
		interfaceRole = "SECONDARY"
	}

	state := "-"
	message := "-"
	if vn.GetStatus() != nil {
		state = strings.TrimPrefix(vn.GetStatus().GetState().String(), "VIRTUAL_NETWORK_STATE_")
		if v := vn.GetStatus().GetMessage(); v != "" {
			message = v
		}
	}

	for _, field := range []struct {
		name  string
		value string
	}{
		{"ID", vn.GetId()},
		{"Name", name},
		{"IPv4 CIDR", ipv4Cidr},
		{"Interface role", interfaceRole},
		{"State", state},
		{"Message", message},
	} {
		if _, err := fmt.Fprintf(writer, "%s:\t%s\n", field.name, field.value); err != nil {
			return fmt.Errorf("failed to render virtual network %s: %w", field.name, err)
		}
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("failed to flush virtual network output: %w", err)
	}
	return nil
}

const shortHelp = `Describe a virtual network`

const longHelp = `
Display detailed information about a virtual network, referenced by identifier or name.

Examples:

{{ bt 3 }}shell
# Describe a virtual network by identifier:
{{ binary }} describe virtualnetwork 019e5ff1-4c40-7185-8402-b2f0372b65e7
{{ bt 3 }}

{{ bt 3 }}shell
# Describe a virtual network by name:
{{ binary }} describe virtualnetwork my-network
{{ bt 3 }}
`
