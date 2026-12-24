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

// requestsListCmd creates the "quota requests list" subcommand.
func requestsListCmd() *cobra.Command {
	runner := &requestsListRunner{}
	result := &cobra.Command{
		Use:   "list",
		Short: requestsListShortHelp,
		Long:  requestsListLongHelp,
		Args:  cobra.NoArgs,
		RunE:  runner.run,
	}
	return result
}

type requestsListRunner struct {
	console *terminal.Console
}

func (c *requestsListRunner) run(cmd *cobra.Command, args []string) (err error) {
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

	client := publicv1.NewQuotaLimitRequestsClient(conn)

	var predicates []string
	if tenant := config.TenantFromContext(ctx); tenant != "" {
		predicates = append(predicates, fmt.Sprintf("this.metadata.tenant == %s", strconv.Quote(tenant)))
	}
	var filter *string
	if len(predicates) > 0 {
		f := strings.Join(predicates, " && ")
		filter = &f
	}

	allItems, err := listAllQuotaLimitRequests(ctx, client, filter)
	if err != nil {
		return err
	}

	if len(allItems) == 0 {
		c.console.Infof(ctx, "No quota increase requests found.\n")
		return nil
	}

	return renderQuotaLimitRequestTable(c.console, allItems)
}

// listAllQuotaLimitRequests paginates through all increase requests that match the filter.
func listAllQuotaLimitRequests(
	ctx context.Context,
	client publicv1.QuotaLimitRequestsClient,
	filter *string,
) ([]*publicv1.QuotaLimitRequest, error) {
	var allItems []*publicv1.QuotaLimitRequest
	var offset int32
	for {
		resp, err := client.List(ctx, publicv1.QuotaLimitRequestsListRequest_builder{
			Filter: filter,
			Offset: new(offset),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to list quota increase requests: %w", err)
		}

		allItems = append(allItems, resp.GetItems()...)

		offset += resp.GetSize()
		if offset >= resp.GetTotal() || resp.GetSize() == 0 {
			break
		}
	}
	return allItems, nil
}

// renderQuotaLimitRequestTable writes a compact table of increase requests to the console.
func renderQuotaLimitRequestTable(w *terminal.Console, requests []*publicv1.QuotaLimitRequest) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, "ID\tDIMENSION\tREQUESTED\tSTATE"); err != nil {
		return fmt.Errorf("failed to render quota request table header: %w", err)
	}
	for _, request := range requests {
		state := strings.TrimPrefix(request.GetStatus().GetState().String(), "QUOTA_LIMIT_REQUEST_STATE_")
		if state == "UNSPECIFIED" || state == "" {
			state = "-"
		}
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n",
			request.GetId(),
			request.GetSpec().GetDimension(),
			strconv.FormatInt(request.GetSpec().GetRequestedValue(), 10),
			state,
		); err != nil {
			return fmt.Errorf("failed to render quota request table row: %w", err)
		}
	}
	return writer.Flush()
}

const requestsListShortHelp = `List quota increase requests`

const requestsListLongHelp = `
List quota increase requests for the current tenant.

Increase requests are tenant-scoped. Use the global *--tenant* flag to choose the tenant.

{{ bt 3 }}shell
{{ binary }} quota requests list
{{ bt 3 }}
`
