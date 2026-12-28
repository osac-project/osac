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
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"google.golang.org/protobuf/proto"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func (c *runnerContext) renderVolumes(objects []proto.Message) error {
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
