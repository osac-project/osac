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

// thresholdsSetCmd creates the "quota thresholds set" subcommand.
func thresholdsSetCmd() *cobra.Command {
	runner := &thresholdsSetRunner{}
	result := &cobra.Command{
		Use:                   "set",
		Short:                 thresholdsSetShortHelp,
		Long:                  thresholdsSetLongHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVar(
		&runner.dimension,
		"dimension",
		"",
		thresholdsSetDimensionFlagHelp,
	)
	flags.StringVar(
		&runner.percent,
		"percent",
		"",
		thresholdsSetPercentFlagHelp,
	)
	_ = result.MarkFlagRequired("dimension")
	_ = result.MarkFlagRequired("percent")
	return result
}

type thresholdsSetRunner struct {
	console   *terminal.Console
	dimension string
	percent   string
}

func (c *thresholdsSetRunner) run(cmd *cobra.Command, args []string) (err error) {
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

	percent, err := parseQuotaPercent(c.percent)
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

	client := publicv1.NewQuotaThresholdsClient(conn)
	existing, err := findQuotaThresholdForScope(ctx, client, tenant, project, dimension)
	if err != nil {
		return err
	}

	if existing != nil {
		_, err = client.Update(ctx, publicv1.QuotaThresholdsUpdateRequest_builder{
			Object: publicv1.QuotaThreshold_builder{
				Id: existing.GetId(),
				Spec: publicv1.QuotaThresholdSpec_builder{
					Percent: proto.Int32(percent),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.percent"}},
		}.Build())
		if err != nil {
			return fmt.Errorf("failed to update quota threshold: %w", formatRPCError(err))
		}
		c.console.Infof(ctx, "Updated quota threshold for dimension %q.\n", dimension)
		return nil
	}

	_, err = client.Create(ctx, publicv1.QuotaThresholdsCreateRequest_builder{
		Object: publicv1.QuotaThreshold_builder{
			Metadata: publicv1.Metadata_builder{
				Name:    nameFromDimension(dimension),
				Tenant:  tenant,
				Project: project,
			}.Build(),
			Spec: publicv1.QuotaThresholdSpec_builder{
				Dimension: dimension,
				Percent:   proto.Int32(percent),
				Scope:     scope.Enum(),
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create quota threshold: %w", formatRPCError(err))
	}
	c.console.Infof(ctx, "Created quota threshold for dimension %q.\n", dimension)
	return nil
}

func findQuotaThresholdForScope(
	ctx context.Context,
	client publicv1.QuotaThresholdsClient,
	tenant, project, dimension string,
) (*publicv1.QuotaThreshold, error) {
	filter := fmt.Sprintf(
		"this.metadata.tenant == %s && this.spec.dimension == %s",
		strconv.Quote(tenant),
		strconv.Quote(dimension),
	)
	thresholds, err := listAllQuotaThresholds(ctx, client, &filter)
	if err != nil {
		return nil, err
	}
	for _, threshold := range thresholds {
		if project == "" {
			if threshold.GetMetadata().GetProject() == "" &&
				threshold.GetSpec().GetScope() == publicv1.QuotaScope_QUOTA_SCOPE_TENANT {
				return threshold, nil
			}
			continue
		}
		if threshold.GetMetadata().GetProject() == project &&
			threshold.GetSpec().GetScope() == publicv1.QuotaScope_QUOTA_SCOPE_PROJECT {
			return threshold, nil
		}
	}
	return nil, nil
}

const thresholdsSetShortHelp = `Set a quota warning threshold`

const thresholdsSetLongHelp = `
Create or update the usage warning threshold for a quota dimension.

The threshold is a percentage (1–100) of the effective limit at that scope. A limit must already
exist for the dimension. Use the global *--tenant* flag; use *--project* for a project threshold.

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota thresholds set --dimension compute.vcpus --percent 80
{{ bt 3 }}
`

const thresholdsSetDimensionFlagHelp = `*string* - Quota dimension to watch`

const thresholdsSetPercentFlagHelp = `*integer* - Warning threshold percent (1–100)`
