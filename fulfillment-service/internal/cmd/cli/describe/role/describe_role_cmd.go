/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package role

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func Cmd() *cobra.Command {
	return &cobra.Command{
		Use:                   "role [FLAG...] ID|NAME",
		Aliases:               []string{"roles"},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE:                  run,
	}
}

func run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	settings := config.SettingsFromContext(ctx)
	if !settings.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}
	conn, err := settings.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			logging.LoggerFromContext(ctx).ErrorContext(
				ctx,
				"Failed to close gRPC connection",
				slog.Any("error", closeErr),
			)
		}
	}()

	client := publicv1.NewRolesClient(conn)
	role, err := lookup.FindScoped(ctx, args[0], "role", func(filter string, limit int32) ([]*publicv1.Role, error) {
		response, err := client.List(ctx, publicv1.RolesListRequest_builder{
			Filter: proto.String(filter),
			Limit:  proto.Int32(limit),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to describe role: %w", err)
		}
		return response.GetItems(), nil
	})
	if err != nil {
		return err
	}
	return renderRole(terminal.ConsoleFromContext(ctx), role)
}

func renderRole(output io.Writer, role *publicv1.Role) error {
	writer := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	metadata, spec, status := role.GetMetadata(), role.GetSpec(), role.GetStatus()
	fmt.Fprintf(writer, "ID:\t%s\n", sanitizeText(role.GetId(), false))
	fmt.Fprintf(writer, "Name:\t%s\n", sanitizeText(metadata.GetName(), false))
	fmt.Fprintf(writer, "Tenant:\t%s\n", sanitizeText(metadata.GetTenant(), false))
	fmt.Fprintf(writer, "Title:\t%s\n", sanitizeText(spec.GetTitle(), false))
	state := strings.TrimPrefix(status.GetState().String(), "ROLE_STATE_")
	fmt.Fprintf(writer, "State:\t%s\n", state)
	if message := status.GetMessage(); message != "" {
		fmt.Fprintf(writer, "Message:\t%s\n", sanitizeText(message, false))
	}
	if description := spec.GetDescription(); description != "" {
		fmt.Fprintf(writer, "\nDescription:\n%s\n", sanitizeText(description, true))
	}
	fmt.Fprintln(writer, "\nPermissions:")
	if len(spec.GetPermissions()) == 0 {
		fmt.Fprintln(writer, "  (none)")
	}
	for _, rule := range spec.GetPermissions() {
		fmt.Fprintf(writer, "  %s\t%s\n", sanitizeText(rule.GetService(), false),
			sanitizeText(strings.Join(rule.GetMethods(), ", "), false))
	}
	return writer.Flush()
}

// sanitizeText removes terminal controls and invisible formatting from role output.
func sanitizeText(text string, multiline bool) string {
	return strings.Map(func(r rune) rune {
		if multiline && r == '\n' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
}

const shortHelp = `Describe a role`

const longHelp = `
Display a role's permissions and status by ID or name. The selected tenant limits
the lookup. Use {{ bt }}--tenant shared{{ bt }} to look up a shared role.
`
