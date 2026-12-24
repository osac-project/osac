/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package quota

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// thresholdsClearCmd creates the "quota thresholds clear" subcommand.
func thresholdsClearCmd() *cobra.Command {
	runner := &thresholdsClearRunner{}
	result := &cobra.Command{
		Use:                   "clear",
		Short:                 thresholdsClearShortHelp,
		Long:                  thresholdsClearLongHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVar(
		&runner.dimension,
		"dimension",
		"",
		thresholdsClearDimensionFlagHelp,
	)
	_ = result.MarkFlagRequired("dimension")
	return result
}

type thresholdsClearRunner struct {
	console   *terminal.Console
	dimension string
}

func (c *thresholdsClearRunner) run(cmd *cobra.Command, args []string) (err error) {
	ctx := cmd.Context()

	c.console = terminal.ConsoleFromContext(ctx)

	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	tenant := config.TenantFromContext(ctx)
	if tenant == "" {
		return fmt.Errorf("tenant is required, use the global --tenant flag")
	}
	project := config.ProjectFromContext(ctx)

	dimension := strings.TrimSpace(c.dimension)
	if dimension == "" {
		return fmt.Errorf("dimension is required")
	}

	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close gRPC connection: %w", closeErr)
		}
	}()

	client := publicv1.NewQuotaThresholdsClient(conn)
	existing, err := findQuotaThresholdForScope(ctx, client, tenant, project, dimension)
	if err != nil {
		return err
	}
	if existing == nil {
		return fmt.Errorf("no quota threshold found for dimension %q", dimension)
	}

	_, err = client.Delete(ctx, publicv1.QuotaThresholdsDeleteRequest_builder{
		Id: existing.GetId(),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to clear quota threshold: %w", formatRPCError(err))
	}
	c.console.Infof(ctx, "Cleared quota threshold for dimension %q.\n", dimension)
	return nil
}

const thresholdsClearShortHelp = `Clear a quota warning threshold`

const thresholdsClearLongHelp = `
Delete the usage warning threshold for a quota dimension.

Use the global *--tenant* flag. Use *--project* when clearing a project threshold.

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota thresholds clear --dimension compute.vcpus
{{ bt 3 }}
`

const thresholdsClearDimensionFlagHelp = `*string* - Quota dimension whose threshold to remove`
