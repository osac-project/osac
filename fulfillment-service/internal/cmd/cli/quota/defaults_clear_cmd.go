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

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// defaultsClearCmd creates the "quota defaults clear" subcommand.
func defaultsClearCmd() *cobra.Command {
	runner := &defaultsClearRunner{}
	result := &cobra.Command{
		Use:                   "clear",
		Short:                 defaultsClearShortHelp,
		Long:                  defaultsClearLongHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVar(
		&runner.dimension,
		"dimension",
		"",
		defaultsClearDimensionFlagHelp,
	)
	_ = result.MarkFlagRequired("dimension")
	return result
}

type defaultsClearRunner struct {
	console   *terminal.Console
	dimension string
}

func (c *defaultsClearRunner) run(cmd *cobra.Command, args []string) (err error) {
	ctx := cmd.Context()

	c.console = terminal.ConsoleFromContext(ctx)

	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	tenant := config.TenantFromContext(ctx)
	if tenant != "" && tenant != auth.SharedTenant {
		return fmt.Errorf(
			"default limits belong to the %q tenant; omit --tenant or pass --tenant %q",
			auth.SharedTenant, auth.SharedTenant,
		)
	}
	if project := config.ProjectFromContext(ctx); project != "" {
		return fmt.Errorf("default limits are platform-scoped; omit the --project flag")
	}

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

	client := publicv1.NewQuotaDefaultLimitsClient(conn)
	existing, err := findQuotaDefaultLimitForDimension(ctx, client, dimension)
	if err != nil {
		return err
	}
	if existing == nil {
		return fmt.Errorf("no quota default limit found for dimension %q", dimension)
	}

	_, err = client.Delete(ctx, publicv1.QuotaDefaultLimitsDeleteRequest_builder{
		Id: existing.GetId(),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to clear quota default limit: %w", formatRPCError(err))
	}
	c.console.Infof(ctx, "Cleared quota default limit for dimension %q.\n", dimension)
	return nil
}

const defaultsClearShortHelp = `Clear a platform default quota limit`

const defaultsClearLongHelp = `
Delete the default limit for a quota dimension.

Default limits live in the *shared* tenant. Omit the global *--tenant* flag or set it to *shared*.
Do not set *--project*. Requires a cloud provider admin identity.

{{ bt 3 }}shell
{{ binary }} quota defaults clear --dimension compute.vcpus
{{ bt 3 }}
`

const defaultsClearDimensionFlagHelp = `*string* - Quota dimension whose default to remove`
