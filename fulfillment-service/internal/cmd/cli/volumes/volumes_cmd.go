/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package volumes

import (
	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/delete"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/get"
)

// Cmd maps the legacy Volume spellings to the shared verbs.
func Cmd() *cobra.Command {
	result := &cobra.Command{
		Use:    "volumes",
		Short:  shortHelp,
		Long:   longHelp,
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	result.AddCommand(get.LegacyVolumeCommands()...)
	result.AddCommand(create.LegacyVolumeCmd(), delete.LegacyVolumeCmd())
	return result
}

const shortHelp = `Manage volumes`

const longHelp = `
Use the verb-first commands to manage standalone block storage volumes.

To list all volumes:

{{ bt 3 }}shell
{{ binary }} get volumes
{{ bt 3 }}

To get details of a specific volume:

{{ bt 3 }}shell
{{ binary }} get volume my-volume -o yaml
{{ bt 3 }}

To create a new volume:

{{ bt 3 }}shell
{{ binary }} create volume --name my-volume --storage-tier gold --size-gib 100
{{ bt 3 }}

To delete a volume:

{{ bt 3 }}shell
{{ binary }} delete volume my-volume
{{ bt 3 }}
`
