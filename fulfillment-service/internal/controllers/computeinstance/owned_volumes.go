/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package computeinstance

import (
	"context"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// OwnerFromVolumeEvent routes Volume changes to the owning ComputeInstance.
func OwnerFromVolumeEvent(event *privatev1.Event) *privatev1.ComputeInstance {
	id := event.GetVolume().GetSpec().GetComputeInstance().GetId()
	if id == "" {
		return nil
	}
	return privatev1.ComputeInstance_builder{Id: id}.Build()
}

func (t *task) syncOwnedVolumeIDs(ctx context.Context) error {
	instance := t.computeInstance
	if !instance.GetSpec().HasBootDisk() {
		return nil
	}
	direct := diskRegistrationIntentKeys(instance)
	current := instance.GetStatus().GetVolumes()
	if _, err := diskVolumesByKey(current); err != nil {
		return err
	}
	volumeIDs, err := t.listOwnedVolumeIDs(ctx)
	if err != nil {
		return err
	}

	// The registration and deletion workflows use the persisted direct disk
	// mappings. Owned CSI records provide a Volume ID without a disk key.
	inventory := make([]*privatev1.ComputeInstanceVolume, 0, len(volumeIDs))
	seen := make(map[string]bool, len(volumeIDs))
	for _, volume := range current {
		if direct[volume.GetDiskKey()] {
			inventory = append(inventory, volume)
			seen[volume.GetVolumeId()] = true
		}
	}
	for _, id := range volumeIDs {
		if !seen[id] {
			inventory = append(inventory, privatev1.ComputeInstanceVolume_builder{VolumeId: id}.Build())
			seen[id] = true
		}
	}
	if slices.EqualFunc(inventory, current, func(left, right *privatev1.ComputeInstanceVolume) bool {
		return proto.Equal(left, right)
	}) {
		return nil
	}
	updated := proto.Clone(instance).(*privatev1.ComputeInstance)
	updated.GetStatus().SetVolumes(inventory)
	_, err = t.r.computeInstancesClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
		Object:     updated,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.volumes"}},
		Lock:       true,
	}.Build())
	return err
}

func (t *task) listOwnedVolumeIDs(ctx context.Context) ([]string, error) {
	instance := t.computeInstance
	metadata := instance.GetMetadata()
	filter := fmt.Sprintf("this.spec.compute_instance.id == %q && this.metadata.tenant == %q && this.metadata.project == %q",
		instance.GetId(), metadata.GetTenant(), metadata.GetProject())
	var volumeIDs []string
	for offset := int32(0); ; {
		page, err := t.r.volumesClient.List(ctx, privatev1.VolumesListRequest_builder{
			Filter: &filter,
			Offset: &offset,
		}.Build())
		if err != nil {
			return nil, fmt.Errorf("list volumes for ComputeInstance %q: %w", instance.GetId(), err)
		}
		if page == nil {
			return nil, fmt.Errorf("volume list returned no response for ComputeInstance %q", instance.GetId())
		}
		for _, volume := range page.GetItems() {
			md := volume.GetMetadata()
			if volume.GetSpec().GetComputeInstance().GetId() != instance.GetId() ||
				md.GetTenant() != metadata.GetTenant() || md.GetProject() != metadata.GetProject() || volume.GetId() == "" {
				return nil, fmt.Errorf("unexpected Volume %q in inventory for ComputeInstance %q", volume.GetId(), instance.GetId())
			}
			volumeIDs = append(volumeIDs, volume.GetId())
		}
		count := page.GetSize()
		if int(count) != len(page.GetItems()) {
			return nil, fmt.Errorf("incorrect Volume page size for ComputeInstance %q", instance.GetId())
		}
		if offset >= page.GetTotal() || count >= page.GetTotal()-offset {
			return volumeIDs, nil
		}
		if count == 0 {
			return nil, fmt.Errorf("incomplete Volume list for ComputeInstance %q", instance.GetId())
		}
		offset += count
	}
}
