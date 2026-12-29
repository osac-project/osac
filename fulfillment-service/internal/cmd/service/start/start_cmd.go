/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package start

import (
	"github.com/spf13/cobra"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/auditconsumer"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/consoleproxy"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/controller"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/eventpublisher"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/grpcserver"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/mcpserver"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/restgateway"
)

// Cmd creates and returns the `start` command.
func Cmd() *cobra.Command {
	result := &cobra.Command{
		Use:                   "start COMMAND [FLAG...]",
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
	}
	result.AddCommand(consoleproxy.Cmd())
	result.AddCommand(auditconsumer.Cmd())
	result.AddCommand(controller.Cmd())
	result.AddCommand(eventpublisher.Cmd())
	result.AddCommand(grpcserver.Cmd())
	result.AddCommand(mcpserver.Cmd())
	result.AddCommand(restgateway.Cmd())
	return result
}

const shortHelp = `Starts components`

const longHelp = `
Starts components.
`
