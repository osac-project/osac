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

// Cmd creates the top-level quota command group.
func Cmd() *cobra.Command {
	result := &cobra.Command{
		Use:   "quota",
		Short: shortHelp,
		Long:  longHelp,
	}
	result.AddCommand(defaultsCmd())
	result.AddCommand(limitsCmd())
	result.AddCommand(requestsCmd())
	result.AddCommand(thresholdsCmd())
	result.AddCommand(usageCmd())
	return result
}

const shortHelp = `Manage quota limits and requests`

const longHelp = `
Manage quota limits, defaults, thresholds, increase requests, and usage for the current tenant or
project.

Use the global *--tenant* and *--project* flags to choose scope the same way as other *{{ binary }}*
resource commands.

To list platform default limits:

{{ bt 3 }}shell
{{ binary }} quota defaults list
{{ bt 3 }}

To list limit overrides:

{{ bt 3 }}shell
{{ binary }} quota limits list
{{ bt 3 }}

To list warning thresholds:

{{ bt 3 }}shell
{{ binary }} quota thresholds list
{{ bt 3 }}

To list quota increase requests:

{{ bt 3 }}shell
{{ binary }} quota requests list
{{ bt 3 }}

To show usage and effective limits:

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota usage
{{ bt 3 }}
`
