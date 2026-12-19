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
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/output"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Cmd creates the command that prints the capabilities of the deployment.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "capabilities [FLAG...]",
		Short:                 shortHelp,
		Long:                  longHelp,
		Example:               example,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVarP(
		&runner.format,
		"output",
		"o",
		output.Table,
		output.FormatFlagHelp,
	)
	return result
}

type runnerContext struct {
	console *terminal.Console
	format  string
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()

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

	client := publicv1.NewCapabilitiesClient(conn)
	response, err := client.Get(ctx, publicv1.CapabilitiesGetRequest_builder{}.Build())
	if err != nil {
		return fmt.Errorf("failed to get the capabilities: %w", err)
	}

	if err := output.Validate(c.format); err != nil {
		return err
	}
	if c.format == output.Table {
		return renderTable(c.console, response)
	}
	value, err := output.Encode(response)
	if err != nil {
		return fmt.Errorf("failed to encode the capabilities: %w", err)
	}
	if c.format == output.JSON {
		c.console.RenderJson(ctx, value)
	} else {
		c.console.RenderYaml(ctx, value)
	}
	return nil
}

// renderTable writes the capabilities the way the CLI UX guidelines ask for: the enabled services, then the
// networking capabilities under a heading of their own.
func renderTable(w io.Writer, response *publicv1.CapabilitiesGetResponse) error {
	services := serviceNames(response.GetEnabledServices())
	if len(services) == 0 {
		services = []string{"-"}
	}
	if _, err := fmt.Fprintf(w, "Services: %s\n", strings.Join(services, ", ")); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Networking:\n  Secondary interfaces: %t\n",
		response.GetNetworking().GetSecondaryInterfaces()); err != nil {
		return err
	}
	return nil
}

func serviceNames(tiers []publicv1.ServiceTier) []string {
	const prefix = "SERVICE_TIER_"
	names := make([]string, 0, len(tiers))
	for _, tier := range tiers {
		name, ok := strings.CutPrefix(tier.String(), prefix)
		if !ok || name == "UNSPECIFIED" {
			continue
		}
		names = append(names, strings.ToLower(name))
	}
	return names
}

const shortHelp = `Print the capabilities of the deployment`

const longHelp = `
Print the capabilities of the deployment: the enabled services and, under Networking, whether it offers secondary
interfaces for virtual machines. The networking capabilities can change while the deployment runs.
`

const example = `  # Print the capabilities
  osac get capabilities

  # Print the capabilities as JSON
  osac get capabilities -o json`
