/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package rolebinding

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func Cmd() *cobra.Command {
	return &cobra.Command{
		Use:                   "rolebinding [FLAG...] ID|NAME",
		Aliases:               []string{"rolebindings"},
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
	defer conn.Close()

	client := publicv1.NewRoleBindingsClient(conn)
	binding, err := lookup.FindScoped(ctx, args[0], "role binding", func(filter string, limit int32) ([]*publicv1.RoleBinding, error) {
		if project := config.ProjectFromContext(ctx); project != "" {
			filter = fmt.Sprintf("(%s) && this.metadata.project == %q", filter, project)
		}
		response, err := client.List(ctx, publicv1.RoleBindingsListRequest_builder{
			Filter: proto.String(filter),
			Limit:  proto.Int32(limit),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to describe role binding: %w", err)
		}
		return response.GetItems(), nil
	})
	if err != nil {
		return err
	}

	return renderBinding(terminal.ConsoleFromContext(ctx), binding)
}

func renderBinding(w io.Writer, binding *publicv1.RoleBinding) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	metadata := binding.GetMetadata()
	spec := binding.GetSpec()
	status := binding.GetStatus()
	state := strings.TrimPrefix(status.GetState().String(), "ROLE_BINDING_STATE_")

	users := make([]string, 0, len(spec.GetUsers()))
	for _, user := range spec.GetUsers() {
		users = append(users, formatReference(user.GetName(), user.GetId()))
	}
	serviceAccounts := make([]string, 0, len(spec.GetServiceAccounts()))
	for _, account := range spec.GetServiceAccounts() {
		serviceAccounts = append(serviceAccounts, formatReference(account.GetName(), account.GetId()))
	}

	fmt.Fprintf(writer, "ID:\t%s\n", displayValue(binding.GetId()))
	fmt.Fprintf(writer, "Name:\t%s\n", displayValue(metadata.GetName()))
	fmt.Fprintf(writer, "Tenant:\t%s\n", displayValue(metadata.GetTenant()))
	fmt.Fprintf(writer, "Project:\t%s\n", displayValue(metadata.GetProject()))
	fmt.Fprintf(writer, "Role:\t%s\n", displayValue(formatReference(spec.GetRole().GetName(), spec.GetRole().GetId())))
	fmt.Fprintf(writer, "Users:\t%s\n", displayValue(strings.Join(users, ", ")))
	fmt.Fprintf(writer, "Service accounts:\t%s\n", displayValue(strings.Join(serviceAccounts, ", ")))
	fmt.Fprintf(writer, "State:\t%s\n", state)
	fmt.Fprintf(writer, "Message:\t%s\n", displayValue(status.GetMessage()))
	return writer.Flush()
}

func formatReference(name, id string) string {
	if name == "" {
		return displayValue(id)
	}
	if id == "" {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, id)
}

func displayValue(value string) string {
	if value == "" {
		return "-"
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, value)
}

const shortHelp = "Describe a role binding"

const longHelp = `
Display the role, subjects, and status of a role binding by identifier or name.

{{ bt 3 }}shell
{{ binary }} describe rolebinding alice-reader
{{ bt 3 }}
`
