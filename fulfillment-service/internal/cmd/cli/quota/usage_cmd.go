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
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// usageCmd creates the "quota usage" command.
func usageCmd() *cobra.Command {
	runner := &usageRunner{}
	return &cobra.Command{
		Use:   "usage",
		Short: usageShortHelp,
		Long:  usageLongHelp,
		Args:  cobra.NoArgs,
		RunE:  runner.run,
	}
}

type usageRunner struct {
	console *terminal.Console
}

func (c *usageRunner) run(cmd *cobra.Command, args []string) (err error) {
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

	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close gRPC connection: %w", closeErr)
		}
	}()

	response, err := publicv1.NewQuotaUsageClient(conn).Get(ctx, publicv1.QuotaUsageGetRequest_builder{
		Tenant: tenant,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to read quota usage: %w", formatRPCError(err))
	}

	rows := quotaUsageRows(response.GetReport(), project)
	if len(rows) == 0 {
		c.console.Infof(ctx, "No quota usage found.\n")
		return nil
	}
	return renderQuotaUsageTable(c.console, rows)
}

func renderQuotaUsageTable(w *terminal.Console, rows []quotaUsageRow) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, "DIMENSION\tUSAGE\tLIMIT"); err != nil {
		return fmt.Errorf("failed to render quota usage table header: %w", err)
	}
	for _, row := range rows {
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\n",
			row.dimension,
			strconv.FormatInt(row.usage, 10),
			strconv.FormatInt(row.limit, 10),
		); err != nil {
			return fmt.Errorf("failed to render quota usage table row: %w", err)
		}
	}
	return writer.Flush()
}

const usageShortHelp = `Show quota usage and limits`

const usageLongHelp = `
Show how much of each quota dimension is in use and the effective limit at the current scope.

Use the global *--tenant* flag. Omit *--project* for tenant totals; set it to view one project's
subtree usage and effective limits.

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota usage
{{ bt 3 }}
`
