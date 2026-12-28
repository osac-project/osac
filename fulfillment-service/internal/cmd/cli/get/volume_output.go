/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package get

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// LegacyVolumeCommands map the noun-first list and get spellings to the shared get handler.
func LegacyVolumeCommands() []*cobra.Command {
	var result []*cobra.Command
	for _, command := range []struct {
		use, short string
		args       cobra.PositionalArgs
	}{
		{"list", "List volumes", cobra.NoArgs},
		{"get [FLAG...] ID|NAME", "Get volume details", cobra.ExactArgs(1)},
	} {
		runner := &runnerContext{legacyVolume: true}
		runner.args.format = outputFormatTable
		result = append(result, &cobra.Command{
			Use:                   command.use,
			Short:                 command.short,
			DisableFlagsInUseLine: true,
			Args:                  command.args,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runner.run(cmd, append([]string{lookup.PublicVolumeType}, args...))
			},
		})
	}
	return result
}

func (c *runnerContext) renderVolumes(ctx context.Context, refs []string, objects []proto.Message) error {
	if c.legacyVolume && len(refs) == 1 {
		switch len(objects) {
		case 0:
			return &lookup.ErrNotFound{Ref: refs[0], Kind: "volume"}
		case 1:
			return renderVolume(c.console, objects[0].(*publicv1.Volume))
		default:
			return &lookup.ErrAmbiguous{Ref: refs[0], Kind: "volume"}
		}
	}
	if len(objects) == 0 {
		c.console.Infof(ctx, "No volumes found.\n")
		return nil
	}
	volumes := make([]*publicv1.Volume, len(objects))
	for i, object := range objects {
		volumes[i] = object.(*publicv1.Volume)
	}
	return renderVolumeTable(c.console, volumes)
}

// renderVolumeTable writes a compact table of volumes to the console and returns any write error.
func renderVolumeTable(w io.Writer, volumes []*publicv1.Volume) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, "ID\tNAME\tSTORAGE TIER\tSIZE (GiB)\tACCESS MODE\tSTATE\tOWNER"); err != nil {
		return fmt.Errorf("failed to render volume table header: %w", err)
	}
	for _, v := range volumes {
		name := v.GetMetadata().GetName()
		if name == "" {
			name = "-"
		}
		storageTier := v.GetSpec().GetStorageTier()
		if storageTier == "" {
			storageTier = "-"
		}
		sizeGib := strconv.FormatInt(v.GetSpec().GetSizeGib(), 10)
		accessMode := strings.TrimPrefix(v.GetSpec().GetAccessMode().String(), "VOLUME_ACCESS_MODE_")
		state := strings.TrimPrefix(v.GetStatus().GetState().String(), "VOLUME_STATE_")
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			v.GetId(), name, storageTier, sizeGib, accessMode, state, volumeOwnerLabel(v)); err != nil {
			return fmt.Errorf("failed to render volume table row: %w", err)
		}
	}
	return writer.Flush()
}

// renderVolume writes a detailed key-value description of a volume to w and returns any write error.
func renderVolume(w io.Writer, v *publicv1.Volume) error {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	name := "-"
	if val := v.GetMetadata().GetName(); val != "" {
		name = val
	}

	project := "-"
	if val := v.GetMetadata().GetProject(); val != "" {
		project = val
	}

	storageTier := "-"
	if val := v.GetSpec().GetStorageTier(); val != "" {
		storageTier = val
	}

	accessMode := strings.TrimPrefix(v.GetSpec().GetAccessMode().String(), "VOLUME_ACCESS_MODE_")
	state := strings.TrimPrefix(v.GetStatus().GetState().String(), "VOLUME_STATE_")

	message := "-"
	if v.GetStatus().HasMessage() {
		if val := v.GetStatus().GetMessage(); val != "" {
			message = val
		}
	}

	fields := []struct {
		label string
		value any
	}{
		{"ID", v.GetId()},
		{"Name", name},
		{"Project", project},
		{"Storage Tier", storageTier},
		{"Size (GiB)", v.GetSpec().GetSizeGib()},
		{"Access Mode", accessMode},
		{"Owner", volumeOwnerLabel(v)},
		{"State", state},
		{"Message", message},
	}

	for _, f := range fields {
		if _, err := fmt.Fprintf(writer, "%s:\t%v\n", f.label, f.value); err != nil {
			return fmt.Errorf("failed to render volume detail: %w", err)
		}
	}

	return writer.Flush()
}

// volumeOwnerLabel renders the volume's owner as a displayable
// "TYPE/reference" label, or "-" when no workload owns the volume.
func volumeOwnerLabel(v *publicv1.Volume) string {
	spec := v.GetSpec()
	if ref := spec.GetComputeInstance(); ref != nil && ref.GetId() != "" {
		return fmt.Sprintf("COMPUTE_INSTANCE/%s", ref.GetId())
	}
	if ref := spec.GetCluster(); ref != nil && ref.GetId() != "" {
		return fmt.Sprintf("CLUSTER/%s", ref.GetId())
	}
	return "-"
}
