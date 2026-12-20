/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package spendstatus

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/get/statusdisplay"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/packages"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Cmd creates the command that shows the spend status of one tenant.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use: "spendstatus [TENANT] [FLAG...]",
		Aliases: []string{
			"spendstatuses",
			packages.PublicV1 + ".SpendStatus",
			packages.PrivateV1 + ".SpendStatus",
		},
		Short:   shortHelp,
		Long:    longHelp,
		Example: example,
		Args:    cobra.MaximumNArgs(1),
		RunE:    runner.run,
	}
	result.Flags().StringVarP(&runner.format, "output", "o", statusdisplay.FormatTable, outputFlagHelp)
	return result
}

type runnerContext struct {
	format string
}

// run fetches the spend status over gRPC and renders it in the requested format.
func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	if err := statusdisplay.ValidateFormat(c.format); err != nil {
		return err
	}
	// The tenant guidance below is useless to a machine that has never logged in, because selecting a tenant needs the
	// login first, so the login is checked before the tenant:
	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}
	tenant := ""
	if len(args) > 0 {
		tenant = strings.TrimSpace(args[0])
	}
	if tenant == "" {
		tenant = config.TenantFromContext(ctx)
	}
	if tenant == "" {
		return fmt.Errorf(
			"there is no tenant, specify one with the '--tenant' flag or select one with the 'tenant' command",
		)
	}
	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()
	console := terminal.ConsoleFromContext(ctx)
	status, err := c.get(ctx, conn, cfg.Private(), tenant)
	if err != nil {
		return err
	}
	return render(ctx, console, c.format, status)
}

// get reads one tenant's spend status, from the private API when private packages are enabled and from the public API
// otherwise.
func (c *runnerContext) get(ctx context.Context, conn *grpc.ClientConn, private bool, tenant string) (proto.Message, error) {
	if private {
		response, err := privatev1.NewSpendStatusesClient(conn).Get(ctx, privatev1.SpendStatusesGetRequest_builder{
			Tenant: tenant,
			Scope:  privatev1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT,
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to get spend status of tenant '%s': %w", tenant, err)
		}
		if !response.HasStatus() {
			return nil, fmt.Errorf("no status returned by spend status Get")
		}
		return response.GetStatus(), nil
	}
	response, err := publicv1.NewSpendStatusesClient(conn).Get(ctx, publicv1.SpendStatusesGetRequest_builder{
		Tenant: tenant,
		Scope:  publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT,
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to get spend status of tenant '%s': %w", tenant, err)
	}
	if !response.HasStatus() {
		return nil, fmt.Errorf("no status returned by spend status Get")
	}
	return response.GetStatus(), nil
}

// render writes the status as a table, JSON or YAML.
func render(ctx context.Context, console *terminal.Console, format string, status proto.Message) error {
	if format != statusdisplay.FormatTable {
		return statusdisplay.RenderStructured(ctx, console, format, status)
	}
	switch status := status.(type) {
	case *publicv1.SpendStatus:
		return renderTable(console, status)
	case *privatev1.SpendStatus:
		return renderTable(console, status)
	}
	return fmt.Errorf("unexpected spend status type %T", status)
}

// amountValue is the shape shared by the public and private amount messages.
type amountValue interface {
	GetAmount() string
	GetCurrency() string
}

// renderTable uses the same columns for both API versions without registering a collection layout.
func renderTable[S, F, E, P, R statusdisplay.Enum, A amountValue](console *terminal.Console, status interface {
	GetTenant() string
	GetFundingMode() F
	GetBalance() A
	GetRemainingPercentage() string
	GetRemainingPercentageSource() P
	GetState() S
	GetUnknownReason() R
	GetProvisioningEligibility() E
	GetRetrievedAt() *timestamppb.Timestamp
	GetStaleness() *durationpb.Duration
}) error {
	return statusdisplay.WriteTable(
		console,
		[]string{"TENANT", "FUNDING-MODE", "BALANCE", "REMAINING-%", "STATUS", "ELIGIBILITY", "RETRIEVED", "AGE"},
		[]string{
			statusdisplay.OrDash(status.GetTenant()),
			statusdisplay.EnumLabel(status.GetFundingMode(), "SPEND_FUNDING_MODE_"),
			amountLabel(status.GetBalance()),
			percentageLabel(
				status.GetRemainingPercentage(),
				statusdisplay.EnumLabel(status.GetRemainingPercentageSource(), "SPEND_VALUE_SOURCE_"),
			),
			statusLabel(status.GetState(), status.GetUnknownReason()),
			statusdisplay.EnumLabel(status.GetProvisioningEligibility(), "SPEND_PROVISIONING_ELIGIBILITY_"),
			retrievedLabel(status.GetRetrievedAt()),
			ageLabel(status.GetStaleness()),
		},
	)
}

// amountLabel renders an amount as decimal text followed by its currency, and a dash when the provider sent none.
func amountLabel[A amountValue](amount A) string {
	return statusdisplay.OrDash(strings.TrimSpace(amount.GetAmount() + " " + amount.GetCurrency()))
}

// percentageLabel renders the remaining percentage and marks a value that OSAC derived instead of the provider.
func percentageLabel(percentage, source string) string {
	if percentage == "" {
		return "-"
	}
	if source == "DERIVED" {
		return statusdisplay.OrDash(percentage) + " (derived)"
	}
	return statusdisplay.OrDash(percentage)
}

// statusLabel renders the provider state, with the reason when the state is unknown.
func statusLabel[S, R statusdisplay.Enum](state S, reason R) string {
	label := statusdisplay.EnumLabel(state, "SPEND_STATE_")
	if int32(reason) != 0 {
		label = fmt.Sprintf("%s(%s)", label, statusdisplay.EnumLabel(reason, "SPEND_UNKNOWN_REASON_"))
	}
	return label
}

// retrievedLabel renders when the provider answered, and a dash when the provider was not asked.
func retrievedLabel(timestamp *timestamppb.Timestamp) string {
	if timestamp == nil {
		return "-"
	}
	return timestamp.AsTime().Format(time.RFC3339Nano)
}

// ageLabel renders the age of the answer at response time.
func ageLabel(staleness *durationpb.Duration) string {
	if staleness == nil {
		return "-"
	}
	return staleness.AsDuration().String()
}

const shortHelp = `Show the spend status of a tenant`

const longHelp = `
Show whether a tenant can still spend and how much is left: the funding mode, the balance, the remaining percentage of
the ceiling, the provider-reported state, the provisioning eligibility and the freshness of the answer.

The status comes from one live read of the tenant's billing provider, so every value is as fresh as the provider's own
records. When the provider cannot answer, the state is {{ bt }}UNKNOWN{{ bt }} and the reason is shown next to it; an
unknown status is never shown as a zero balance or as funded.

The tenant defaults to the selected tenant. Only the tenant's own administrators and platform administrators may read
it.
`

const example = `  # Show the status of the selected tenant
  osac get spendstatus

  # Show the status of a specific tenant
  osac get spendstatus my-tenant

  # Show the status as JSON
  osac get spendstatus my-tenant -o json`

const outputFlagHelp = `_FORMAT_ - Output format. Must be one of {{ bt }}table{{ bt }}, {{ bt }}json{{ bt }} or {{ bt }}yaml{{ bt }}.`
