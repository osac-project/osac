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
	"log/slog"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/netutil"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "virtualnetwork [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.VirtualNetwork)(nil)))},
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
		&runner.args.ipv4Cidr,
		"ipv4-cidr",
		"",
		ipv4CidrFlagHelp,
	)
	flags.StringVar(
		&runner.args.interfaceRole,
		"interface-role",
		"primary",
		interfaceRoleFlagHelp,
	)
	return result
}

type runnerContext struct {
	args struct {
		name          string
		ipv4Cidr      string
		interfaceRole string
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

	if err := netutil.ValidateIPv4CIDR(c.args.ipv4Cidr); err != nil {
		return err
	}
	interfaceRole, err := parseInterfaceRole(c.args.interfaceRole)
	if err != nil {
		return err
	}

	conn, err := c.settings.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	client := publicv1.NewVirtualNetworksClient(conn)

	spec := publicv1.VirtualNetworkSpec_builder{InterfaceRole: interfaceRole}
	if c.args.ipv4Cidr != "" {
		spec.Ipv4Cidr = &c.args.ipv4Cidr
	}
	vn := publicv1.VirtualNetwork_builder{
		Metadata: metautil.ForCreate(ctx, c.args.name).Build(),
		Spec:     spec.Build(),
	}.Build()

	response, err := client.Create(ctx, publicv1.VirtualNetworksCreateRequest_builder{Object: vn}.Build())
	if err != nil {
		return fmt.Errorf("failed to create virtual network: %w", err)
	}

	c.console.Infof(ctx, "Created virtual network '%s' (ID: %s).\n", response.Object.GetMetadata().GetName(), response.Object.GetId())

	return nil
}

func parseInterfaceRole(value string) (publicv1.VirtualNetworkInterfaceRole, error) {
	switch value {
	case "primary":
		return publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY, nil
	case "secondary":
		return publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_SECONDARY, nil
	default:
		return publicv1.VirtualNetworkInterfaceRole_VIRTUAL_NETWORK_INTERFACE_ROLE_UNSPECIFIED,
			fmt.Errorf("invalid interface role %q: must be one of primary or secondary", value)
	}
}

const shortHelp = `Create a virtual network`

const longHelp = `
Create an IPv4 virtual network. The {{ bt }}--ipv4-cidr{{ bt }} flag is
required.

To create a virtual network:

{{ bt 3 }}shell
{{ binary }} create virtualnetwork --name my-network --ipv4-cidr 10.0.0.0/16
{{ bt 3 }}

To create a virtual network for the secondary interfaces of compute instances,
for example a management or storage network:

{{ bt 3 }}shell
{{ binary }} create virtualnetwork --name oob --ipv4-cidr 10.200.5.0/24 --interface-role secondary
{{ bt 3 }}

The {{ bt }}get capabilities{{ bt }} command shows whether the deployment
offers secondary interfaces.
`

const nameFlagHelp = `
_NAME_ - Name of the virtual network.
`

const ipv4CidrFlagHelp = `
_CIDR_ - IPv4 CIDR block for this network, for example
{{ bt }}10.0.0.0/16{{ bt }}.
`

const interfaceRoleFlagHelp = `
_ROLE_ - Compute instance interfaces that this network serves:
{{ bt }}primary{{ bt }} or {{ bt }}secondary{{ bt }}. It can't be changed later.
`
