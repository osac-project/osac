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
	"github.com/spf13/cobra"
)

// defaultsCmd creates the "quota defaults" command group.
func defaultsCmd() *cobra.Command {
	result := &cobra.Command{
		Use:     "defaults",
		Aliases: []string{"default"},
		Short:   defaultsShortHelp,
		Long:    defaultsLongHelp,
	}
	result.AddCommand(defaultsListCmd())
	result.AddCommand(defaultsSetCmd())
	result.AddCommand(defaultsClearCmd())
	return result
}

const defaultsShortHelp = `Manage platform quota default limits`

const defaultsLongHelp = `
List and set the default quota limits that apply to every tenant without an override.

{{ bt 3 }}shell
{{ binary }} quota defaults list
{{ bt 3 }}

To set a default limit:

{{ bt 3 }}shell
{{ binary }} quota defaults set --dimension compute.vcpus --value 8
{{ bt 3 }}

To clear a default limit:

{{ bt 3 }}shell
{{ binary }} quota defaults clear --dimension compute.vcpus
{{ bt 3 }}
`
