/*
Copyright 2026 Red Hat Inc.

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
	"strconv"

	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func (t *task) prepareDiskStorageHandoff(
	ctx context.Context,
	object *osacv1alpha1.ComputeInstance,
) (osacv1alpha1.ComputeInstanceDiskStoragePhase, bool, error) {
	if object == nil && t.computeInstance.GetStatus().GetDiskStorageRouting() {
		return osacv1alpha1.ComputeInstanceDiskStorageResolving, true, nil
	}
	if object == nil || object.Spec.DiskStoragePhase == "" {
		ready, err := t.reconcileDiskRegistrationForWorkload(ctx, object == nil)
		return "", ready, err
	}
	if object.Spec.DiskStoragePhase == osacv1alpha1.ComputeInstanceDiskStorageReady {
		return osacv1alpha1.ComputeInstanceDiskStorageReady, true, nil
	}
	if !t.computeInstance.GetStatus().GetDiskStorageRouting() ||
		!diskStorageAcknowledged(t.computeInstance, object.Status.Volumes) {
		return osacv1alpha1.ComputeInstanceDiskStorageResolving, true, nil
	}
	if hasDirectDriverDisks(t.computeInstance.GetStatus().GetVolumes()) {
		ready, err := t.reconcileDiskRegistrationForWorkload(ctx, true)
		if err != nil || !ready {
			return osacv1alpha1.ComputeInstanceDiskStorageResolving, false, err
		}
	}
	return osacv1alpha1.ComputeInstanceDiskStorageReady, true, nil
}

// publishDiskVolumeIDs writes the registered direct-driver IDs before Ready.
// The optimistic patch protects the operator's concurrent status updates.
func (t *task) publishDiskVolumeIDs(ctx context.Context, object *osacv1alpha1.ComputeInstance) error {
	if !diskStorageAcknowledged(t.diskHandoffRead, object.Status.Volumes) {
		return fmt.Errorf("ComputeInstance disk storage changed during registration")
	}
	volumes, err := diskVolumesByKey(t.registeredVolumes)
	if err != nil {
		return err
	}
	previous := object.DeepCopy()
	changed := false
	for index := range object.Status.Volumes {
		disk := &object.Status.Volumes[index]
		volume := volumes[disk.DiskKey]
		if computeInstanceUsesCSIDisk(t.diskHandoffRead, volume) {
			continue
		}
		id := volume.GetVolumeId()
		if id == "" || (disk.VolumeID != "" && disk.VolumeID != id) {
			return fmt.Errorf("disk %q does not match its registered Volume ID", disk.DiskKey)
		}
		if disk.VolumeID == "" {
			disk.VolumeID = id
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return t.hubClient.Status().Patch(ctx, object, clnt.MergeFromWithOptions(previous, clnt.MergeFromWithOptimisticLock{}))
}

func diskStorageAcknowledged(
	instance *privatev1.ComputeInstance,
	disks []osacv1alpha1.ComputeInstanceVolumeStatus,
) bool {
	report, err := diskVolumesByKey(instance.GetStatus().GetVolumes())
	diskCount := 1 + len(instance.GetSpec().GetAdditionalDisks().GetItems())
	if err != nil || len(report) != diskCount || len(disks) != diskCount {
		return false
	}
	byKey := make(map[string]osacv1alpha1.ComputeInstanceVolumeStatus, len(disks))
	for _, disk := range disks {
		byKey[disk.DiskKey] = disk
	}
	for index := range diskCount {
		key := "boot"
		if index > 0 {
			key = "disk-" + strconv.Itoa(index)
		}
		disk := byKey[key]
		if disk.StorageClass == "" || disk.Provisioner == "" ||
			report[key].GetStorageClass() != disk.StorageClass ||
			report[key].GetProvisioner() != disk.Provisioner {
			return false
		}
	}
	return true
}

func computeInstanceUsesCSIDisk(instance *privatev1.ComputeInstance, volume *privatev1.ComputeInstanceVolume) bool {
	return instance.GetStatus().GetDiskStorageRouting() &&
		volume.GetProvisioner() == osacv1alpha1.OSACCSIProvisioner
}

func hasDirectDriverDisks(volumes []*privatev1.ComputeInstanceVolume) bool {
	for _, disk := range volumes {
		if disk.GetProvisioner() != osacv1alpha1.OSACCSIProvisioner {
			return true
		}
	}
	return false
}
