/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package subnet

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

// Cmd creates the command to describe a subnet.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "subnet [FLAG...] ID|NAME",
		Aliases:               []string{"subnets"},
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

	client := publicv1.NewSubnetsClient(conn)

	matched, err := lookup.FindScoped(ctx, ref, "subnet", func(filter string, limit int32) ([]*publicv1.Subnet, error) {
		resp, err := client.List(ctx, publicv1.SubnetsListRequest_builder{
			Filter: new(filter),
			Limit:  new(limit),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to describe subnet: %w", err)
		}
		return resp.GetItems(), nil
	})
	if err != nil {
		return err
	}

	return RenderSubnet(c.console, matched)
}

// RenderSubnet writes a formatted description of s to w.
func RenderSubnet(w io.Writer, s *publicv1.Subnet) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	name := "-"
	if v := s.GetMetadata().GetName(); v != "" {
		name = v
	}

	ipv4Cidr := "-"
	if v := s.GetSpec().GetIpv4Cidr(); v != "" {
		ipv4Cidr = v
	}

	// A server that doesn't know the assignment has only DHCP subnets.
	addressAssignment := "DHCP"
	if s.GetSpec().GetIpv4AddressAssignment() ==
		publicv1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC {
		addressAssignment = "STATIC"
	}

	state := "-"
	message := "-"
	if s.GetStatus() != nil {
		state = strings.TrimPrefix(s.GetStatus().GetState().String(), "SUBNET_STATE_")
		if v := s.GetStatus().GetMessage(); v != "" {
			message = v
		}
	}

	vmSupported := "unknown"
	if s.GetStatus().HasComputeInstanceSupported() {
		vmSupported = fmt.Sprint(s.GetStatus().GetComputeInstanceSupported())
	}

	for _, field := range []struct {
		name  string
		value any
	}{
		{"ID", s.GetId()},
		{"Name", name},
		{"Virtual Network", s.GetSpec().GetVirtualNetwork()},
		{"IPv4 CIDR", ipv4Cidr},
		{"Address assignment", addressAssignment},
		{"State", state},
		{"Message", message},
		{"VM supported", vmSupported},
		{"VM support reason", s.GetStatus().GetComputeInstanceUnsupportedReason()},
	} {
		if _, err := fmt.Fprintf(writer, "%s:\t%v\n", field.name, field.value); err != nil {
			return fmt.Errorf("failed to render subnet %s: %w", field.name, err)
		}
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("failed to flush subnet output: %w", err)
	}
	return nil
}

const shortHelp = "Describe a subnet"

const longHelp = `
Display detailed information about a subnet, referenced by identifier or name.

Examples:

{{ bt 3 }}shell
# Describe a subnet by identifier:
{{ binary }} describe subnet 019e5ff0-6266-7310-acf3-94e99a3786c9
{{ bt 3 }}

{{ bt 3 }}shell
# Describe a subnet by name:
{{ binary }} describe subnet my-subnet
{{ bt 3 }}
`
