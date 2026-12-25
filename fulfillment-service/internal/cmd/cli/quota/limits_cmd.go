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

// limitsCmd creates the "quota limits" command group.
func limitsCmd() *cobra.Command {
	result := &cobra.Command{
		Use:     "limits",
		Aliases: []string{"limit"},
		Short:   limitsShortHelp,
		Long:    limitsLongHelp,
	}
	result.AddCommand(limitsListCmd())
	result.AddCommand(limitsSetCmd())
	result.AddCommand(limitsClearCmd())
	return result
}

const limitsShortHelp = `Manage quota limit overrides`

const limitsLongHelp = `
List, set, and clear tenant or project quota limit overrides.

To set a limit:

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota limits set --dimension compute.vcpus --value 20
{{ bt 3 }}

To clear an override:

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota limits clear --dimension compute.vcpus
{{ bt 3 }}

To list limit overrides for the current tenant or project:

{{ bt 3 }}shell
{{ binary }} quota limits list
{{ bt 3 }}
`
