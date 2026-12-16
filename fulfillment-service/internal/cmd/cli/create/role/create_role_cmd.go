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
	"strings"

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
		Use:                   "role [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.Role)(nil)))},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVarP(&runner.args.name, "name", "n", "", nameFlagHelp)
	flags.StringVar(&runner.args.title, "title", "", titleFlagHelp)
	flags.StringVar(&runner.args.description, "description", "", descriptionFlagHelp)
	flags.StringArrayVar(&runner.args.permissions, "permission", nil, permissionFlagHelp)
	return result
}

type runnerContext struct {
	args struct {
		name        string
		title       string
		description string
		permissions []string
	}
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	settings := config.SettingsFromContext(ctx)
	if !settings.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}
	if c.args.name == "" {
		return fmt.Errorf("--name is required")
	}
	permissions, err := parsePermissions(c.args.permissions)
	if err != nil {
		return err
	}

	conn, err := settings.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	role := publicv1.Role_builder{
		Metadata: metautil.ForTenantCreate(ctx, c.args.name).Build(),
		Spec: publicv1.RoleSpec_builder{
			Title:       c.args.title,
			Description: c.args.description,
			Permissions: permissions,
		}.Build(),
	}.Build()
	client := publicv1.NewRolesClient(conn)
	response, err := client.Create(ctx, publicv1.RolesCreateRequest_builder{Object: role}.Build())
	if err != nil {
		return fmt.Errorf("failed to create role: %w", err)
	}
	created := response.GetObject()
	console := terminal.ConsoleFromContext(ctx)
	console.Infof(ctx, "Created role '%s' (ID: %s).\n", created.GetMetadata().GetName(), created.GetId())
	return nil
}

func parsePermissions(values []string) ([]*publicv1.PermissionRule, error) {
	var rules []*publicv1.PermissionRule
	for _, value := range values {
		service, methodsValue, ok := strings.Cut(value, "=")
		service = strings.TrimSpace(service)
		if !ok || service == "" {
			return nil, fmt.Errorf("invalid --permission value %q, expected SERVICE=METHOD[,METHOD...]", value)
		}
		methods := strings.Split(methodsValue, ",")
		for i, method := range methods {
			methods[i] = strings.TrimSpace(method)
			if methods[i] == "" {
				return nil, fmt.Errorf("invalid --permission value %q, method must not be empty", value)
			}
		}
		rules = append(rules, publicv1.PermissionRule_builder{Service: service, Methods: methods}.Build())
	}
	return rules, nil
}

const shortHelp = `Create a role`

const longHelp = `
Create a role in the selected tenant. Roles are independent of the selected project.
For manifest creation with {{ bt }}create -f{{ bt }}, the selected tenant overrides the
role's {{ bt }}metadata.tenant{{ bt }}. Use {{ bt }}--tenant=shared{{ bt }} to select the shared
tenant, or {{ bt }}--tenant={{ bt }} to clear the saved selection for one invocation.

{{ bt 3 }}shell
{{ binary }} create role --name vm-reader --title 'VM Reader' \
  --permission osac.public.computeinstances=get,list
{{ bt 3 }}
`

const nameFlagHelp = `_NAME_ - Name of the role. Required.`

const titleFlagHelp = `_TEXT_ - Short title for the role.`

const descriptionFlagHelp = `_TEXT_ - Description of what the role grants.`

const permissionFlagHelp = `
_RULE_ - Permission in {{ bt }}SERVICE=METHOD[,METHOD...]{{ bt }} format. Repeat to add rules.
Quote values that use the {{ bt }}*{{ bt }} wildcard.
`
