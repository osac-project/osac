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

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// requestsCreateCmd creates the "quota requests create" subcommand.
func requestsCreateCmd() *cobra.Command {
	runner := &requestsCreateRunner{}
	result := &cobra.Command{
		Use:                   "create",
		Short:                 requestsCreateShortHelp,
		Long:                  requestsCreateLongHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVar(
		&runner.dimension,
		"dimension",
		"",
		requestsCreateDimensionFlagHelp,
	)
	flags.StringVar(
		&runner.requestedValue,
		"requested-value",
		"",
		requestsCreateValueFlagHelp,
	)
	_ = result.MarkFlagRequired("dimension")
	_ = result.MarkFlagRequired("requested-value")
	return result
}

type requestsCreateRunner struct {
	console        *terminal.Console
	dimension      string
	requestedValue string
}

func (c *requestsCreateRunner) run(cmd *cobra.Command, args []string) (err error) {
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

	dimension := strings.TrimSpace(c.dimension)
	if dimension == "" {
		return fmt.Errorf("dimension is required")
	}
	value, err := parseQuotaValue(c.requestedValue)
	if err != nil {
		return err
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

	if err := validateQuotaIncreaseRequest(ctx, conn, tenant, dimension, value); err != nil {
		return err
	}

	client := publicv1.NewQuotaLimitRequestsClient(conn)
	response, err := client.Create(ctx, publicv1.QuotaLimitRequestsCreateRequest_builder{
		Object: publicv1.QuotaLimitRequest_builder{
			Metadata: publicv1.Metadata_builder{
				Name:   requestNameFromDimension(dimension),
				Tenant: tenant,
			}.Build(),
			Spec: publicv1.QuotaLimitRequestSpec_builder{
				Dimension:      dimension,
				RequestedValue: proto.Int64(value),
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create quota increase request: %w", formatRPCError(err))
	}
	c.console.Infof(ctx, "Created quota increase request %s for dimension %q.\n",
		response.GetObject().GetId(), dimension)
	return nil
}

func validateQuotaIncreaseRequest(
	ctx context.Context,
	conn *grpc.ClientConn,
	tenant, dimension string,
	requested int64,
) error {
	pendingFilter := fmt.Sprintf(
		"this.metadata.tenant == %s && this.spec.dimension == %s && this.status.state == %d",
		strconv.Quote(tenant),
		strconv.Quote(dimension),
		int(publicv1.QuotaLimitRequestState_QUOTA_LIMIT_REQUEST_STATE_PENDING),
	)
	pending, err := listAllQuotaLimitRequests(ctx, publicv1.NewQuotaLimitRequestsClient(conn), &pendingFilter)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return fmt.Errorf("a pending quota increase request already exists for dimension %q", dimension)
	}

	usage, err := publicv1.NewQuotaUsageClient(conn).Get(ctx, publicv1.QuotaUsageGetRequest_builder{
		Tenant: tenant,
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to read quota usage: %w", formatRPCError(err))
	}
	current := effectiveTenantLimit(usage.GetReport(), dimension)
	if current != nil && requested == *current {
		return fmt.Errorf(
			"dimension %q: requested limit %d matches the current effective limit",
			dimension, requested,
		)
	}
	return nil
}

func effectiveTenantLimit(report *publicv1.QuotaUsageReport, dimension string) *int64 {
	for _, entry := range report.GetDimensions() {
		if entry.GetDimension() == dimension {
			limit := entry.GetLimit()
			return &limit
		}
	}
	return nil
}

const requestsCreateShortHelp = `Request a quota increase`

const requestsCreateLongHelp = `
Submit a tenant quota increase request for provider review.

Use the global *--tenant* flag only; do not set *--project*.

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota requests create --dimension compute.vcpus --requested-value 20
{{ bt 3 }}
`

const requestsCreateDimensionFlagHelp = `*string* - Quota dimension to raise`

const requestsCreateValueFlagHelp = `*integer* - Requested limit (non-negative int64)`
