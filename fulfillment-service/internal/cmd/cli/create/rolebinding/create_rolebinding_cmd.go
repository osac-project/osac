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
	"context"
	"fmt"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "rolebinding [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.RoleBinding)(nil)))},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVarP(&runner.name, "name", "n", "", nameFlagHelp)
	flags.StringVar(&runner.role, "role", "", roleFlagHelp)
	flags.StringVar(&runner.roleID, "role-id", "", roleIDFlagHelp)
	flags.StringArrayVar(&runner.users, "user", nil, userFlagHelp)
	flags.StringArrayVar(&runner.userIDs, "user-id", nil, userIDFlagHelp)
	flags.StringArrayVar(&runner.serviceAccountIDs, "service-account-id", nil, serviceAccountIDFlagHelp)
	result.MarkFlagsMutuallyExclusive("role", "role-id")
	result.MarkFlagsOneRequired("role", "role-id")
	return result
}

type runnerContext struct {
	name              string
	role              string
	roleID            string
	users             []string
	userIDs           []string
	serviceAccountIDs []string
}

func (c *runnerContext) run(cmd *cobra.Command, _ []string) error {
	if c.name == "" {
		return fmt.Errorf("--name is required")
	}
	if c.role == "" && c.roleID == "" {
		return fmt.Errorf("--role or --role-id must have a non-empty value")
	}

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
	binding, err := Create(ctx, client, c.binding(ctx))
	if err != nil {
		return err
	}

	terminal.ConsoleFromContext(ctx).Infof(ctx, "Created role binding '%s' (ID: %s).\n",
		binding.GetMetadata().GetName(), binding.GetId())
	return nil
}

// Create submits an ordinary role or account-use binding for server-side validation.
func Create(ctx context.Context, client publicv1.RoleBindingsClient, binding *publicv1.RoleBinding) (*publicv1.RoleBinding, error) {
	response, err := client.Create(ctx, publicv1.RoleBindingsCreateRequest_builder{Object: binding}.Build())
	if err != nil {
		return nil, fmt.Errorf("failed to create role binding: %w", err)
	}
	return response.GetObject(), nil
}

func (c *runnerContext) binding(ctx context.Context) *publicv1.RoleBinding {
	users := make([]*publicv1.UserReference, 0, len(c.users)+len(c.userIDs))
	for _, name := range c.users {
		users = append(users, publicv1.UserReference_builder{Name: name}.Build())
	}
	for _, id := range c.userIDs {
		users = append(users, publicv1.UserReference_builder{Id: id}.Build())
	}

	serviceAccounts := make([]*publicv1.ServiceAccountReference, 0, len(c.serviceAccountIDs))
	for _, id := range c.serviceAccountIDs {
		serviceAccounts = append(serviceAccounts, publicv1.ServiceAccountReference_builder{Id: id}.Build())
	}

	return publicv1.RoleBinding_builder{
		Metadata: metautil.ForTenantCreate(ctx, c.name).Build(),
		Spec: publicv1.RoleBindingSpec_builder{
			Role:            publicv1.RoleReference_builder{Name: c.role, Id: c.roleID}.Build(),
			Users:           users,
			ServiceAccounts: serviceAccounts,
		}.Build(),
	}.Build()
}

const shortHelp = "Create a role binding"

const longHelp = `
Grant a role to users or service accounts in a tenant. Fulfillment resolves the role
and subjects and checks whether the caller can grant the role.

{{ bt 3 }}shell
{{ binary }} create rolebinding --name alice-ci-viewer --role compute-instance-viewer --user alice
{{ bt 3 }}
`

const nameFlagHelp = "_NAME_ - Name of the role binding."
const roleFlagHelp = "_NAME_ - Name of the role to grant."
const roleIDFlagHelp = "_ID_ - Identifier of the role to grant."
const userFlagHelp = "_NAME_ - Name of an OSAC user to grant the role to. May be repeated."
const userIDFlagHelp = "_ID_ - Identifier of an OSAC user to grant the role to. May be repeated."
const serviceAccountIDFlagHelp = "_ID_ - Identifier of a service account to grant the role to. May be repeated."
