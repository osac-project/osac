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
	"log/slog"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/netutil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "subnet [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.Subnet)(nil)))},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVarP(
		&runner.args.name,
		"name",
		"n",
		"",
		nameFlagHelp,
	)
	flags.StringVar(
		&runner.args.virtualNetwork,
		"virtual-network",
		"",
		virtualNetworkFlagHelp,
	)
	flags.StringVar(
		&runner.args.ipv4Cidr,
		"ipv4-cidr",
		"",
		ipv4CidrFlagHelp,
	)
	flags.BoolVar(
		&runner.args.static,
		"static",
		false,
		staticFlagHelp,
	)
	return result
}

type runnerContext struct {
	args struct {
		name           string
		virtualNetwork string
		ipv4Cidr       string
		static         bool
	}
	logger   *slog.Logger
	console  *terminal.Console
	settings *config.Settings
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()

	c.logger = logging.LoggerFromContext(ctx)
	c.console = terminal.ConsoleFromContext(ctx)

	c.settings = config.SettingsFromContext(ctx)
	if !c.settings.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	if err := netutil.ValidateVirtualNetwork(c.args.virtualNetwork); err != nil {
		return err
	}
	if err := netutil.ValidateIPv4CIDR(c.args.ipv4Cidr); err != nil {
		return err
	}

	conn, err := c.settings.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	vnClient := publicv1.NewVirtualNetworksClient(conn)
	vn, err := lookup.FindScoped(ctx, c.args.virtualNetwork, "virtual network", func(filter string, limit int32) ([]*publicv1.VirtualNetwork, error) {
		resp, err := vnClient.List(ctx, publicv1.VirtualNetworksListRequest_builder{
			Filter: new(filter),
			Limit:  new(limit),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to resolve virtual network %q: %w", c.args.virtualNetwork, err)
		}
		return resp.GetItems(), nil
	})
	if err != nil {
		return err
	}

	client := publicv1.NewSubnetsClient(conn)

	spec := publicv1.SubnetSpec_builder{
		VirtualNetwork: &publicv1.VirtualNetworkLocalReference{Id: vn.GetId()},
	}
	if c.args.ipv4Cidr != "" {
		spec.Ipv4Cidr = &c.args.ipv4Cidr
	}
	if c.args.static {
		spec.Ipv4AddressAssignment = publicv1.SubnetIPv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC
	}
	subnet := publicv1.Subnet_builder{
		Metadata: metautil.ForCreate(ctx, c.args.name).Build(),
		Spec:     spec.Build(),
	}.Build()

	response, err := client.Create(ctx, publicv1.SubnetsCreateRequest_builder{Object: subnet}.Build())
	if err != nil {
		return fmt.Errorf("failed to create subnet: %w", err)
	}

	c.console.Infof(ctx, "Created subnet '%s' (ID: %s).\n", response.Object.GetMetadata().GetName(), response.Object.GetId())

	return nil
}

const shortHelp = `Create a subnet`

const longHelp = `
Create an IPv4 subnet within an existing virtual network. The
{{ bt }}--ipv4-cidr{{ bt }} flag is required.

To create a subnet:

{{ bt 3 }}shell
{{ binary }} create subnet --name my-subnet --virtual-network vnet-abc123 --ipv4-cidr 10.0.1.0/24
{{ bt 3 }}

To create a subnet without DHCP in a virtual network with interface role
{{ bt }}secondary{{ bt }}:

{{ bt 3 }}shell
{{ binary }} create subnet --name oob-static --virtual-network oob --ipv4-cidr 10.200.5.0/25 --static
{{ bt 3 }}
`

const nameFlagHelp = `
_NAME_ - Name of the subnet.
`

const virtualNetworkFlagHelp = `
_ID|NAME_ - ID or name of the parent virtual network.
`

const ipv4CidrFlagHelp = `
_CIDR_ - IPv4 CIDR block for this subnet, for example
{{ bt }}10.0.1.0/24{{ bt }}.
`

const staticFlagHelp = `
_BOOL_ - Assign no addresses on this subnet: set the address of each interface
inside the guest. Only for a virtual network with interface role
{{ bt }}secondary{{ bt }}. The default is DHCP.
`
