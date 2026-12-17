/*
Copyright 2026.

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

package controller

import (
	"context"
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const osacCSIProvisioner = "csi.osac.openshift.io"

func (r *ComputeInstanceFeedbackReconciler) configureCSIVolumeFeedback(
	readerForTarget func(context.Context) (client.Reader, error),
	pollInterval time.Duration,
) {
	if pollInterval <= 0 {
		pollInterval = provisioning.DefaultStatusPollInterval
	}
	r.bridge.SyncUpdate = func(ctx context.Context, obj *v1alpha1.ComputeInstance, remote *privatev1.ComputeInstance) error {
		if err := syncComputeInstanceUpdate(ctx, obj, remote); err != nil {
			return err
		}
		keys := unreportedComputeInstanceCSIDisks(obj, remote)
		if len(keys) == 0 {
			return nil
		}
		reader, err := readerForTarget(ctx)
		if err != nil {
			ctrllog.FromContext(ctx).Error(err, "could not read workload storage")
			return nil
		}
		syncComputeInstanceCSIVolumes(ctx, reader, obj, remote, keys)
		return nil
	}
	// Keep publishing the rest of the VM status while CDI and CSI bind disks.
	r.bridge.ResultForUpdate = func(obj *v1alpha1.ComputeInstance, remote *privatev1.ComputeInstance) ctrl.Result {
		if len(unreportedComputeInstanceCSIDisks(obj, remote)) != 0 {
			return ctrl.Result{RequeueAfter: pollInterval}
		}
		return ctrl.Result{}
	}
}

func unreportedComputeInstanceCSIDisks(obj *v1alpha1.ComputeInstance, remote *privatev1.ComputeInstance) []string {
	if obj.Status.VirtualMachineReference == nil || obj.Status.VirtualMachineReference.Namespace == "" ||
		remote.GetMetadata().HasDeletionTimestamp() || !remote.GetSpec().HasBootDisk() {
		return nil
	}
	var keys []string
	known := make(map[string]bool)
	for _, intent := range remote.GetStatus().GetVolumeRegistration() {
		known[intent.GetDiskKey()] = true
	}
	for _, disk := range remote.GetStatus().GetVolumes() {
		if disk.GetVolumeId() != "" {
			known[disk.GetDiskKey()] = true
		}
	}
	for index := range len(remote.GetSpec().GetAdditionalDisks().GetItems()) + 1 {
		key := "boot"
		if index > 0 {
			key = "disk-" + strconv.Itoa(index)
		}
		if !known[key] {
			keys = append(keys, key)
		}
	}
	return keys
}

func syncComputeInstanceCSIVolumes(
	ctx context.Context,
	reader client.Reader,
	instance *v1alpha1.ComputeInstance,
	remote *privatev1.ComputeInstance,
	keys []string,
) {
	log := ctrllog.FromContext(ctx)
	status := remote.GetStatus()
	volumes := status.GetVolumes()
	byKey := make(map[string]*privatev1.ComputeInstanceVolume, len(volumes))
	ids := make(map[string]string, len(volumes))
	for _, volume := range volumes {
		byKey[volume.GetDiskKey()] = volume
		if id := volume.GetVolumeId(); id != "" {
			ids[id] = volume.GetDiskKey()
		}
	}
	for _, key := range keys {
		name := key
		if key == "boot" {
			name = "root-disk"
		}
		claim := client.ObjectKey{
			Namespace: instance.Status.VirtualMachineReference.Namespace,
			Name:      instance.Name + "-" + name,
		}
		id, err := readComputeInstanceCSIVolumeID(ctx, reader, instance, claim)
		if err != nil {
			log.Error(err, "could not report the VM disk's CSI Volume ID", "disk", key)
			continue
		}
		if id == "" {
			continue
		}
		if previous := ids[id]; previous != "" {
			log.Error(fmt.Errorf("CSI ID for disk %q is already recorded for disk %q", key, previous),
				"could not report the VM disk's CSI Volume ID")
			continue
		}
		if volume := byKey[key]; volume != nil {
			volume.SetVolumeId(id)
		} else {
			volumes = append(volumes, privatev1.ComputeInstanceVolume_builder{DiskKey: key, VolumeId: id}.Build())
		}
		ids[id] = key
	}
	status.SetVolumes(volumes)
}

func readComputeInstanceCSIVolumeID(
	ctx context.Context,
	reader client.Reader,
	instance *v1alpha1.ComputeInstance,
	name client.ObjectKey,
) (string, error) {
	var pvc corev1.PersistentVolumeClaim
	if err := reader.Get(ctx, name, &pvc); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	if pvc.Status.Phase != corev1.ClaimBound || pvc.Spec.VolumeName == "" {
		return "", nil
	}

	dv := &unstructured.Unstructured{}
	dv.SetGroupVersionKind(schema.GroupVersionKind{Group: "cdi.kubevirt.io", Version: "v1beta1", Kind: "DataVolume"})
	if err := reader.Get(ctx, name, dv); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	owner := metav1.GetControllerOf(&pvc)
	instanceID := instance.Labels[osacComputeInstanceIDLabel]
	tenant := instance.GetAnnotations()[osacTenantKey]
	if instanceID == "" || tenant == "" || owner == nil || owner.UID != dv.GetUID() || owner.Kind != dv.GetKind() ||
		dv.GetLabels()[computeInstanceIDVMLabel] != instanceID || dv.GetAnnotations()[osacTenantKey] != tenant {
		return "", fmt.Errorf("PVC %s is not owned by this ComputeInstance's DataVolume", name)
	}

	var pv corev1.PersistentVolume
	if err := reader.Get(ctx, client.ObjectKey{Name: pvc.Spec.VolumeName}, &pv); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	claim := pv.Spec.ClaimRef
	if claim == nil || claim.UID != pvc.UID || claim.Namespace != name.Namespace || claim.Name != name.Name {
		return "", fmt.Errorf("PersistentVolume %q is not bound to PVC %s", pv.Name, name)
	}
	if pv.Spec.CSI == nil || pv.Spec.CSI.Driver != osacCSIProvisioner || pv.Spec.CSI.VolumeHandle == "" {
		return "", fmt.Errorf("PersistentVolume %q has an invalid OSAC CSI volume handle or driver", pv.Name)
	}
	return pv.Spec.CSI.VolumeHandle, nil
}
