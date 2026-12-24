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

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// defaultsSetCmd creates the "quota defaults set" subcommand.
func defaultsSetCmd() *cobra.Command {
	runner := &defaultsSetRunner{}
	result := &cobra.Command{
		Use:                   "set",
		Short:                 defaultsSetShortHelp,
		Long:                  defaultsSetLongHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVar(
		&runner.dimension,
		"dimension",
		"",
		defaultsSetDimensionFlagHelp,
	)
	flags.StringVar(
		&runner.value,
		"value",
		"",
		defaultsSetValueFlagHelp,
	)
	_ = result.MarkFlagRequired("dimension")
	_ = result.MarkFlagRequired("value")
	return result
}

type defaultsSetRunner struct {
	console   *terminal.Console
	dimension string
	value     string
}

func (c *defaultsSetRunner) run(cmd *cobra.Command, args []string) (err error) {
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

	limitValue, err := parseQuotaValue(c.value)
	if err != nil {
		return err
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

	if existing != nil {
		_, err = client.Update(ctx, publicv1.QuotaDefaultLimitsUpdateRequest_builder{
			Object: publicv1.QuotaDefaultLimit_builder{
				Id: existing.GetId(),
				Spec: publicv1.QuotaDefaultLimitSpec_builder{
					Value: proto.Int64(limitValue),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.value"}},
		}.Build())
		if err != nil {
			return fmt.Errorf("failed to update quota default limit: %w", formatRPCError(err))
		}
		c.console.Infof(ctx, "Updated quota default limit for dimension %q.\n", dimension)
		return nil
	}

	_, err = client.Create(ctx, publicv1.QuotaDefaultLimitsCreateRequest_builder{
		Object: publicv1.QuotaDefaultLimit_builder{
			Metadata: publicv1.Metadata_builder{
				Name:   nameFromDimension(dimension),
				Tenant: auth.SharedTenant,
			}.Build(),
			Spec: publicv1.QuotaDefaultLimitSpec_builder{
				Dimension: dimension,
				Value:     proto.Int64(limitValue),
			}.Build(),
		}.Build(),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create quota default limit: %w", formatRPCError(err))
	}
	c.console.Infof(ctx, "Created quota default limit for dimension %q.\n", dimension)
	return nil
}

func findQuotaDefaultLimitForDimension(
	ctx context.Context,
	client publicv1.QuotaDefaultLimitsClient,
	dimension string,
) (*publicv1.QuotaDefaultLimit, error) {
	filter := fmt.Sprintf(
		"this.metadata.tenant == %s && this.spec.dimension == %s",
		strconv.Quote(auth.SharedTenant),
		strconv.Quote(dimension),
	)
	limits, err := listAllQuotaDefaultLimits(ctx, client, &filter)
	if err != nil {
		return nil, err
	}
	if len(limits) == 0 {
		return nil, nil
	}
	return limits[0], nil
}

const defaultsSetShortHelp = `Set a platform default quota limit`

const defaultsSetLongHelp = `
Create or update the default limit for a quota dimension.

Default limits live in the *shared* tenant. Omit the global *--tenant* flag or set it to *shared*.
Do not set *--project*. Requires a cloud provider admin identity.

{{ bt 3 }}shell
{{ binary }} quota defaults set --dimension compute.vcpus --value 8
{{ bt 3 }}
`

const defaultsSetDimensionFlagHelp = `*string* - Quota dimension, such as {{ bt }}compute.vcpus{{ bt }}`

const defaultsSetValueFlagHelp = `*integer* - Default limit (non-negative int64)`
