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

// requestsCmd creates the "quota requests" command group.
func requestsCmd() *cobra.Command {
	result := &cobra.Command{
		Use:     "requests",
		Aliases: []string{"request"},
		Short:   requestsShortHelp,
		Long:    requestsLongHelp,
	}
	result.AddCommand(requestsListCmd())
	result.AddCommand(requestsCreateCmd())
	result.AddCommand(requestsDeleteCmd())
	return result
}

const requestsShortHelp = `Manage quota increase requests`

const requestsLongHelp = `
List and submit tenant quota increase requests.

{{ bt 3 }}shell
{{ binary }} quota requests list
{{ bt 3 }}

To request an increase:

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota requests create --dimension compute.vcpus --requested-value 20
{{ bt 3 }}

To withdraw a pending request:

{{ bt 3 }}shell
{{ binary }} --tenant my-tenant quota requests delete REQUEST_ID
{{ bt 3 }}
`
