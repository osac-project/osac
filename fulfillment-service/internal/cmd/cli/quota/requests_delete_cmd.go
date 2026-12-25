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

// requestsDeleteCmd creates the "quota requests delete" subcommand.
func requestsDeleteCmd() *cobra.Command {
	runner := &requestsDeleteRunner{}
	result := &cobra.Command{
		Use:                   "delete ID",
		Short:                 requestsDeleteShortHelp,
		Long:                  requestsDeleteLongHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE:                  runner.run,
	}
	return result
}

type requestsDeleteRunner struct {
	console *terminal.Console
}

func (c *requestsDeleteRunner) run(cmd *cobra.Command, args []string) (err error) {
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
	if project := config.ProjectFromContext(ctx); project != "" {
		return fmt.Errorf("quota increase requests are tenant-scoped; omit the --project flag")
	}

	id := strings.TrimSpace(args[0])
	if id == "" {
		return fmt.Errorf("request ID is required")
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
	_, err = client.Delete(ctx, publicv1.QuotaLimitRequestsDeleteRequest_builder{
		Id: id,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to withdraw quota increase request: %w", formatRPCError(err))
	}
	c.console.Infof(ctx, "Withdrew quota increase request %s.\n", id)
	return nil
}

const requestsDeleteShortHelp = `Withdraw a quota increase request`

const requestsDeleteLongHelp = `
Delete a pending quota increase request for the current tenant.

Use the global *--tenant* flag only; do not set *--project*. Pass the request ID from
*quota requests list*.

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota requests delete 01a2a781-b704-7477-876b-9384442fb509
{{ bt 3 }}
`
