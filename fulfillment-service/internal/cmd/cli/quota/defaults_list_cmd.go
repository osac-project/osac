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
	"context"
	"fmt"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// defaultsListCmd creates the "quota defaults list" subcommand.
func defaultsListCmd() *cobra.Command {
	runner := &defaultsListRunner{}
	result := &cobra.Command{
		Use:   "list",
		Short: defaultsListShortHelp,
		Long:  defaultsListLongHelp,
		Args:  cobra.NoArgs,
		RunE:  runner.run,
	}
	return result
}

type defaultsListRunner struct {
	console *terminal.Console
}

func (c *defaultsListRunner) run(cmd *cobra.Command, args []string) (err error) {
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
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close gRPC connection: %w", closeErr)
		}
	}()

	client := publicv1.NewQuotaDefaultLimitsClient(conn)

	tenant := config.TenantFromContext(ctx)
	if tenant == "" {
		tenant = auth.SharedTenant
	}
	filter := fmt.Sprintf("this.metadata.tenant == %s", strconv.Quote(tenant))

	allItems, err := listAllQuotaDefaultLimits(ctx, client, &filter)
	if err != nil {
		return err
	}

	if len(allItems) == 0 {
		c.console.Infof(ctx, "No quota default limits found.\n")
		return nil
	}

	return renderQuotaDefaultLimitTable(c.console, allItems)
}

// listAllQuotaDefaultLimits paginates through all default limits that match the filter.
func listAllQuotaDefaultLimits(
	ctx context.Context,
	client publicv1.QuotaDefaultLimitsClient,
	filter *string,
) ([]*publicv1.QuotaDefaultLimit, error) {
	var allItems []*publicv1.QuotaDefaultLimit
	var offset int32
	for {
		resp, err := client.List(ctx, publicv1.QuotaDefaultLimitsListRequest_builder{
			Filter: filter,
			Offset: new(offset),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to list quota default limits: %w", err)
		}

		allItems = append(allItems, resp.GetItems()...)

		offset += resp.GetSize()
		if offset >= resp.GetTotal() || resp.GetSize() == 0 {
			break
		}
	}
	return allItems, nil
}

// renderQuotaDefaultLimitTable writes a compact table of default limits to the console.
func renderQuotaDefaultLimitTable(w *terminal.Console, limits []*publicv1.QuotaDefaultLimit) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, "ID\tDIMENSION\tDEFAULT LIMIT"); err != nil {
		return fmt.Errorf("failed to render quota default limit table header: %w", err)
	}
	for _, limit := range limits {
		dimension := limit.GetSpec().GetDimension()
		if dimension == "" {
			dimension = "-"
		}
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\n",
			limit.GetId(),
			dimension,
			strconv.FormatInt(limit.GetSpec().GetValue(), 10),
		); err != nil {
			return fmt.Errorf("failed to render quota default limit table row: %w", err)
		}
	}
	return writer.Flush()
}

const defaultsListShortHelp = `List platform default quota limits`

const defaultsListLongHelp = `
List default quota limits that apply to every tenant without an override.

Default limits are stored in the *shared* tenant. When no *--tenant* flag is set, this command lists
defaults for that tenant automatically.

{{ bt 3 }}shell
{{ binary }} quota defaults list
{{ bt 3 }}
`
