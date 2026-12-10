/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package baremetalinstance

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func Cmd() *cobra.Command {
	result := &cobra.Command{
		Use:                   "baremetalinstance [FLAG...] ID|NAME",
		Aliases:               []string{"baremetalinstances"},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE:                  run,
	}
	return result
}

func run(cmd *cobra.Command, args []string) error {
	ref := args[0]
	ctx := cmd.Context()
	console := terminal.ConsoleFromContext(ctx)

	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	client := publicv1.NewBareMetalInstancesClient(conn)

	matched, err := lookup.FindScoped(ctx, ref, "bare metal instance", func(filter string, limit int32) ([]*publicv1.BareMetalInstance, error) {
		resp, err := client.List(ctx, publicv1.BareMetalInstancesListRequest_builder{
			Filter: proto.String(filter),
			Limit:  proto.Int32(limit),
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("failed to describe bare metal instance: %w", err)
		}
		return resp.GetItems(), nil
	})
	if err != nil {
		return err
	}

	renderBareMetalInstance(console, matched)
	return nil
}

func renderBareMetalInstance(w io.Writer, bmi *publicv1.BareMetalInstance) {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	catalogItem := "-"
	if bmi.Spec != nil {
		if id := bmi.Spec.GetCatalogItem(); id != nil {
			catalogItem = id.GetName()
		}
	}
	state := "-"
	if bmi.Status != nil {
		state = bmi.Status.State.String()
		state = strings.TrimPrefix(state, "BARE_METAL_INSTANCE_STATE_")
	}
	secureBootIntention := "-"
	if bmi.Spec != nil {
		secureBootIntention = strings.TrimPrefix(
			bmi.Spec.GetSecureBoot().String(),
			"BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_",
		)
	}
	secureBootRequest := "not reported"
	if bmi.Status != nil && bmi.Status.HasSecureBootRequested() {
		if bmi.Status.GetSecureBootRequested() {
			secureBootRequest = "requested"
		} else {
			secureBootRequest = "not requested"
		}
	}
	fmt.Fprintf(writer, "ID:\t%s\n", bmi.Id)
	fmt.Fprintf(writer, "Catalog Item:\t%s\n", catalogItem)
	fmt.Fprintf(writer, "Secure Boot Intention:\t%s\n", secureBootIntention)
	fmt.Fprintf(writer, "Secure Boot Provisioning Request:\t%s\n", secureBootRequest)
	fmt.Fprintf(writer, "State:\t%s\n", state)
	writer.Flush()

	fmt.Fprintf(w, "\nNetwork Interfaces:\n")
	if !bmi.GetStatus().HasHardware() || len(bmi.GetStatus().GetHardware().GetNics()) == 0 {
		fmt.Fprintf(w, "  (none)\n")
	} else {
		for _, nic := range bmi.GetStatus().GetHardware().GetNics() {
			fmt.Fprintf(w, "  %s\n", nic.GetMac())
		}
	}
}

const shortHelp = `Describe a bare metal instance`

const longHelp = `
Describe a bare metal instance.
`
