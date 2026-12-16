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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func (t *task) prepareDiskStorageHandoff(
	ctx context.Context,
	object *osacv1alpha1.ComputeInstance,
) (publish, project bool, err error) {
	if !t.computeInstance.GetStatus().GetDiskStorageRouting() {
		project, err = t.reconcileDiskRegistrationForWorkload(ctx, object == nil)
		return false, project, err
	}
	if object == nil || object.IsStatusConditionTrue(osacv1alpha1.ComputeInstanceConditionDiskRegistrationReady) ||
		!diskStorageAcknowledged(t.computeInstance, object.Status.Volumes) {
		return false, true, nil
	}
	if hasDirectDriverDisks(t.computeInstance.GetStatus().GetVolumes()) {
		ready, err := t.reconcileDiskRegistrationForWorkload(ctx, true)
		if err != nil || !ready {
			return false, false, err
		}
	}
	return true, true, nil
}

// publishDiskStorageHandoff writes direct-driver IDs and the readiness condition together.
// The optimistic patch protects the operator's concurrent status updates.
func (t *task) publishDiskStorageHandoff(ctx context.Context, object *osacv1alpha1.ComputeInstance) error {
	parent := t.computeInstance
	if t.diskHandoffRead != nil {
		parent = t.diskHandoffRead
	}
	if !diskStorageAcknowledged(parent, object.Status.Volumes) {
		return fmt.Errorf("ComputeInstance disk storage changed during registration")
	}
	volumes, err := diskVolumesByKey(parent.GetStatus().GetVolumes())
	if err != nil {
		return err
	}
	previous := object.DeepCopy()
	for index := range object.Status.Volumes {
		disk := &object.Status.Volumes[index]
		volume := volumes[disk.DiskKey]
		if computeInstanceUsesCSIDisk(parent, volume) {
			continue
		}
		id := volume.GetVolumeId()
		if id == "" || (disk.VolumeID != "" && disk.VolumeID != id) {
			return fmt.Errorf("disk %q does not match its registered Volume ID", disk.DiskKey)
		}
		disk.VolumeID = id
	}
	object.SetStatusCondition(osacv1alpha1.ComputeInstanceConditionDiskRegistrationReady, metav1.ConditionTrue,
		"Disk storage is ready for provisioning.", "DiskRegistrationComplete")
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
