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

// thresholdsCmd creates the "quota thresholds" command group.
func thresholdsCmd() *cobra.Command {
	result := &cobra.Command{
		Use:     "thresholds",
		Aliases: []string{"threshold"},
		Short:   thresholdsShortHelp,
		Long:    thresholdsLongHelp,
	}
	result.AddCommand(thresholdsListCmd())
	result.AddCommand(thresholdsSetCmd())
	result.AddCommand(thresholdsClearCmd())
	return result
}

const thresholdsShortHelp = `Manage quota warning thresholds`

const thresholdsLongHelp = `
List and set usage warning thresholds for a tenant or project.

{{ bt 3 }}shell
{{ binary }} quota thresholds list
{{ bt 3 }}

To set a threshold:

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota thresholds set --dimension compute.vcpus --percent 80
{{ bt 3 }}

To clear a threshold:

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota thresholds clear --dimension compute.vcpus
{{ bt 3 }}
`
