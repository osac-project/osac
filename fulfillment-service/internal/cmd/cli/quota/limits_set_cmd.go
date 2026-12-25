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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// limitsSetCmd creates the "quota limits set" subcommand.
func limitsSetCmd() *cobra.Command {
	runner := &limitsSetRunner{}
	result := &cobra.Command{
		Use:                   "set",
		Short:                 limitsSetShortHelp,
		Long:                  limitsSetLongHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVar(
		&runner.dimension,
		"dimension",
		"",
		limitsSetDimensionFlagHelp,
	)
	flags.StringVar(
		&runner.value,
		"value",
		"",
		limitsSetValueFlagHelp,
	)
	_ = result.MarkFlagRequired("dimension")
	_ = result.MarkFlagRequired("value")
	return result
}

type limitsSetRunner struct {
	console   *terminal.Console
	dimension string
	value     string
}

func (c *limitsSetRunner) run(cmd *cobra.Command, args []string) (err error) {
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

	limitValue, err := parseQuotaValue(c.value)
	if err != nil {
		return err
	}
	dimension := strings.TrimSpace(c.dimension)
	if dimension == "" {
		return fmt.Errorf("dimension is required")
	}

	scope := publicv1.QuotaScope_QUOTA_SCOPE_TENANT
	if project != "" {
		scope = publicv1.QuotaScope_QUOTA_SCOPE_PROJECT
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

	if scope == publicv1.QuotaScope_QUOTA_SCOPE_PROJECT {
		usageClient := publicv1.NewQuotaUsageClient(conn)
		usage, err := usageClient.Get(ctx, publicv1.QuotaUsageGetRequest_builder{
			Tenant: tenant,
		}.Build())
		if err != nil {
			return fmt.Errorf("failed to read quota usage for ceiling checks: %w", formatRPCError(err))
		}
		ceilings := projectQuotaCeilings(usage.GetReport(), project)
		ceiling, hasCeiling := ceilings[dimension]
		if err := validateProjectLimitCeiling(dimension, limitValue, ceiling, hasCeiling); err != nil {
			return err
		}
	}

	limitsClient := publicv1.NewQuotaLimitsClient(conn)
	existing, err := findQuotaLimitForScope(ctx, limitsClient, tenant, project, dimension)
	if err != nil {
		return err
	}

	if existing != nil {
		_, err = limitsClient.Update(ctx, publicv1.QuotaLimitsUpdateRequest_builder{
			Object: publicv1.QuotaLimit_builder{
				Id: existing.GetId(),
				Spec: publicv1.QuotaLimitSpec_builder{
					Value: proto.Int64(limitValue),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.value"}},
		}.Build())
		if err != nil {
			return fmt.Errorf("failed to update quota limit: %w", formatRPCError(err))
		}
		c.console.Infof(ctx, "Updated quota limit for dimension %q.\n", dimension)
		return nil
	}

	_, err = limitsClient.Create(ctx, publicv1.QuotaLimitsCreateRequest_builder{
		Object: publicv1.QuotaLimit_builder{
			Metadata: publicv1.Metadata_builder{
				Name:    nameFromDimension(dimension),
				Tenant:  tenant,
				Project: project,
			}.Build(),
			Spec: publicv1.QuotaLimitSpec_builder{
				Dimension: dimension,
				Value:     proto.Int64(limitValue),
				Scope:     scope.Enum(),
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create quota limit: %w", formatRPCError(err))
	}
	c.console.Infof(ctx, "Created quota limit for dimension %q.\n", dimension)
	return nil
}

func findQuotaLimitForScope(
	ctx context.Context,
	client publicv1.QuotaLimitsClient,
	tenant, project, dimension string,
) (*publicv1.QuotaLimit, error) {
	filter := fmt.Sprintf(
		"this.metadata.tenant == %s && this.spec.dimension == %s",
		strconv.Quote(tenant),
		strconv.Quote(dimension),
	)
	if project != "" {
		filter += fmt.Sprintf(" && this.metadata.project == %s", strconv.Quote(project))
	}

	limits, err := listAllQuotaLimits(ctx, client, &filter)
	if err != nil {
		return nil, err
	}
	for _, limit := range limits {
		if project == "" && limit.GetMetadata().GetProject() != "" {
			continue
		}
		if project != "" && limit.GetMetadata().GetProject() != project {
			continue
		}
		return limit, nil
	}
	return nil, nil
}

const limitsSetShortHelp = `Set a quota limit override`

const limitsSetLongHelp = `
Create or update a tenant or project quota limit override.

Use the global *--tenant* flag. Use *--project* for a project limit; omit it for a tenant override.

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota limits set --dimension compute.vcpus --value 20
{{ bt 3 }}
`

const limitsSetDimensionFlagHelp = `*string* - Quota dimension to cap, such as {{ bt }}compute.vcpus{{ bt }}`

const limitsSetValueFlagHelp = `*integer* - Maximum amount allowed for the dimension (non-negative int64)`
