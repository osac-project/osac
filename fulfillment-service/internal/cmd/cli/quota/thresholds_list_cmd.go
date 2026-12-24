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
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// thresholdsListCmd creates the "quota thresholds list" subcommand.
func thresholdsListCmd() *cobra.Command {
	runner := &thresholdsListRunner{}
	result := &cobra.Command{
		Use:   "list",
		Short: thresholdsListShortHelp,
		Long:  thresholdsListLongHelp,
		Args:  cobra.NoArgs,
		RunE:  runner.run,
	}
	return result
}

type thresholdsListRunner struct {
	console *terminal.Console
}

func (c *thresholdsListRunner) run(cmd *cobra.Command, args []string) (err error) {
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

	client := publicv1.NewQuotaThresholdsClient(conn)

	var predicates []string
	if tenant := config.TenantFromContext(ctx); tenant != "" {
		predicates = append(predicates, fmt.Sprintf("this.metadata.tenant == %s", strconv.Quote(tenant)))
	}
	if project := config.ProjectFromContext(ctx); project != "" {
		predicates = append(predicates, fmt.Sprintf("this.metadata.project == %s", strconv.Quote(project)))
	}
	var filter *string
	if len(predicates) > 0 {
		f := strings.Join(predicates, " && ")
		filter = &f
	}

	allItems, err := listAllQuotaThresholds(ctx, client, filter)
	if err != nil {
		return err
	}

	if len(allItems) == 0 {
		c.console.Infof(ctx, "No quota thresholds found.\n")
		return nil
	}

	return renderQuotaThresholdTable(c.console, allItems)
}

// listAllQuotaThresholds paginates through all quota thresholds that match the filter.
func listAllQuotaThresholds(
	ctx context.Context,
	client publicv1.QuotaThresholdsClient,
	filter *string,
) ([]*publicv1.QuotaThreshold, error) {
	var allItems []*publicv1.QuotaThreshold
	var offset int32
	for {
		resp, err := client.List(ctx, publicv1.QuotaThresholdsListRequest_builder{
			Filter: filter,
			Offset: new(offset),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to list quota thresholds: %w", err)
		}

		allItems = append(allItems, resp.GetItems()...)

		offset += resp.GetSize()
		if offset >= resp.GetTotal() || resp.GetSize() == 0 {
			break
		}
	}
	return allItems, nil
}

// renderQuotaThresholdTable writes a compact table of thresholds to the console.
func renderQuotaThresholdTable(w *terminal.Console, thresholds []*publicv1.QuotaThreshold) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, "ID\tDIMENSION\tPERCENT\tSCOPE\tPROJECT"); err != nil {
		return fmt.Errorf("failed to render quota threshold table header: %w", err)
	}
	for _, threshold := range thresholds {
		project := threshold.GetMetadata().GetProject()
		if project == "" {
			project = "-"
		}
		scope := strings.TrimPrefix(threshold.GetSpec().GetScope().String(), "QUOTA_SCOPE_")
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n",
			threshold.GetId(),
			threshold.GetSpec().GetDimension(),
			strconv.FormatInt(int64(threshold.GetSpec().GetPercent()), 10),
			scope,
			project,
		); err != nil {
			return fmt.Errorf("failed to render quota threshold table row: %w", err)
		}
	}
	return writer.Flush()
}

const thresholdsListShortHelp = `List quota warning thresholds`

const thresholdsListLongHelp = `
List usage warning thresholds for the current tenant or project.

Use the global *--tenant* and *--project* flags to choose scope.

{{ bt 3 }}shell
{{ binary }} quota thresholds list
{{ bt 3 }}
`
