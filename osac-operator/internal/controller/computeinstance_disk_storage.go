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
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/internal/networktask"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

const computeInstanceStorageTask = "prepare-storage"

var (
	errUnmappedComputeInstanceTier = errors.New("no StorageClass mapping")
	errStorageClassRead            = errors.New("could not read StorageClass")
)

type storageClassReadError struct {
	message string
	cause   error
}

func (e *storageClassReadError) Error() string {
	return e.message + ": " + e.cause.Error()
}

func (e *storageClassReadError) Unwrap() []error {
	return []error{errStorageClassRead, e.cause}
}

// Keep workload API details out of ComputeInstance conditions and events.
func diskStorageStatusMessage(err error) string {
	var readErr *storageClassReadError
	if errors.As(err, &readErr) {
		return readErr.message
	}
	return err.Error()
}

func (r *ComputeInstanceReconciler) reconcileComputeInstanceCSIVolumes(
	ctx context.Context,
	instance *v1alpha1.ComputeInstance,
) ctrl.Result {
	if !instance.IsStatusConditionTrue(v1alpha1.ComputeInstanceConditionDiskRegistrationReady) ||
		instance.Status.VirtualMachineReference == nil {
		return ctrl.Result{}
	}
	pending, err := r.observeComputeInstanceCSIVolumes(ctx, instance, instance.Status.VirtualMachineReference.Namespace)
	if err != nil {
		ctrllog.FromContext(ctx).Error(err, "could not report the VM disk's CSI Volume ID")
	}
	if pending || err != nil {
		return ctrl.Result{RequeueAfter: r.StatusPollInterval}
	}
	return ctrl.Result{}
}

func (r *ComputeInstanceReconciler) observeComputeInstanceCSIVolumes(
	ctx context.Context,
	instance *v1alpha1.ComputeInstance,
	namespace string,
) (bool, error) {
	pending := false
	var reader client.Reader
	for index := range instance.Status.Volumes {
		disk := &instance.Status.Volumes[index]
		if disk.Provisioner != v1alpha1.OSACCSIProvisioner || disk.VolumeID != "" {
			continue
		}
		if reader == nil {
			cluster, err := r.mgr.GetCluster(ctx, r.targetCluster)
			if err != nil {
				return false, err
			}
			reader = cluster.GetAPIReader()
		}
		diskName := disk.DiskKey
		if diskName == "boot" {
			diskName = "root-disk"
		}
		name := client.ObjectKey{Namespace: namespace, Name: instance.Name + "-" + diskName}
		id, err := readComputeInstanceCSIVolumeID(ctx, reader, instance, name, disk.StorageClass)
		if err != nil {
			return false, err
		}
		if id == "" {
			pending = true
			continue
		}
		disk.VolumeID = id
	}
	return pending, nil
}

func readComputeInstanceCSIVolumeID(
	ctx context.Context,
	reader client.Reader,
	instance *v1alpha1.ComputeInstance,
	name client.ObjectKey,
	className string,
) (string, error) {
	var pvc corev1.PersistentVolumeClaim
	if err := reader.Get(ctx, name, &pvc); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	if pvc.Status.Phase != corev1.ClaimBound || pvc.Spec.VolumeName == "" {
		return "", nil
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != className {
		return "", fmt.Errorf("PVC %s does not use the selected StorageClass %q", name, className)
	}

	dv := &unstructured.Unstructured{}
	dv.SetGroupVersionKind(schema.GroupVersionKind{Group: "cdi.kubevirt.io", Version: "v1beta1", Kind: "DataVolume"})
	if err := reader.Get(ctx, name, dv); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	owner := metav1.GetControllerOf(&pvc)
	instanceID := instance.Labels[osacComputeInstanceIDLabel]
	if instanceID == "" || owner == nil || owner.UID != dv.GetUID() || owner.Kind != dv.GetKind() ||
		dv.GetLabels()[computeInstanceIDVMLabel] != instanceID ||
		dv.GetAnnotations()[osacTenantKey] != instance.GetAnnotations()[osacTenantKey] {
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
	if pv.Spec.StorageClassName != className || pv.Spec.CSI == nil ||
		pv.Spec.CSI.Driver != v1alpha1.OSACCSIProvisioner || pv.Spec.CSI.VolumeHandle == "" {
		return "", fmt.Errorf("PersistentVolume %q has an invalid OSAC CSI volume handle or driver", pv.Name)
	}
	return pv.Spec.CSI.VolumeHandle, nil
}

func (r *ComputeInstanceReconciler) prepareComputeInstanceDiskStorage(
	ctx context.Context,
	targetClient client.Client,
	instance *v1alpha1.ComputeInstance,
	tenant *v1alpha1.Tenant,
) (ctrl.Result, error) {
	wait := ctrl.Result{RequeueAfter: defaultPreconditionRequeueInterval}
	if len(instance.Status.Volumes) > 0 {
		if reason := conditionReason(instance, v1alpha1.ComputeInstanceConditionProvisioned); reason != "WaitingForDiskRegistration" {
			instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse,
				"StorageClasses resolved; waiting for disk registration.", "WaitingForDiskRegistration")
		}
		return wait, nil
	}

	ctx, message, err := r.prepareStorageContext(ctx, targetClient, instance, tenant)
	if err != nil {
		return ctrl.Result{}, err
	}
	deferStorage := func(message string) {
		const gate = v1alpha1.ComputeInstanceConditionProvisioned
		r.deferProvisioningForStorage(ctx, instance, tenant, gate, conditionReason(instance, gate), message)
	}
	if message != "" {
		deferStorage(message)
		return wait, nil
	}
	classes := provisioning.TenantStorageClassesFromContext(ctx)
	entry := networktask.FindJob(instance.Status.Jobs, computeInstanceStorageTask, v1alpha1.NetworkJobManagerNone)
	if entry == nil || entry.State == v1alpha1.NetworkJobStateFailed ||
		entry.State == v1alpha1.NetworkJobStateCancelled {
		disks, resolveErr := resolveComputeInstanceDiskStorage(ctx, targetClient, instance, classes)
		if resolveErr == nil {
			instance.Status.Volumes = disks
			return wait, nil
		}
		if !errors.Is(resolveErr, errUnmappedComputeInstanceTier) || len(provisioning.StorageTierDefinitionsFromContext(ctx)) == 0 {
			deferStorage(diskStorageStatusMessage(resolveErr))
			return wait, nil
		}
	}

	vars, err := provisioning.JobVars(ctx, instance)
	if err != nil {
		return ctrl.Result{}, err
	}
	vars["storage_resolution_only"] = true
	if entry != nil && entry.State == v1alpha1.NetworkJobStateFailed &&
		instance.Status.StoragePreparationConfigVersion != instance.Status.DesiredConfigVersion {
		r.Engine.MarkForRerun(instance, computeInstanceStorageTask, v1alpha1.NetworkJobManagerNone)
	}
	result, err := r.Engine.Run(ctx, instance, networktask.Request{
		Task:     computeInstanceStorageTask,
		Manager:  v1alpha1.NetworkJobManagerNone,
		Kind:     kindComputeInstance,
		Template: r.ProvisionTemplate,
		Vars:     vars,
		BeforeLaunch: func() error {
			instance.Status.StoragePreparationConfigVersion = instance.Status.DesiredConfigVersion
			return nil
		},
		Accept: func(ctx context.Context, result networktask.Result) error {
			var preparedClasses []v1alpha1.ResolvedStorageClass
			if err := json.Unmarshal(result["storage_classes"], &preparedClasses); err != nil || len(preparedClasses) == 0 {
				return networktask.Reject("storage preparation did not return StorageClasses")
			}
			disks, err := resolveComputeInstanceDiskStorage(ctx, targetClient, instance, preparedClasses)
			if errors.Is(err, errStorageClassRead) {
				// Reconcile the same successful job again. RetryError would relaunch AAP.
				return err
			}
			if err != nil {
				return networktask.Reject("%s", err)
			}
			instance.Status.Volumes = disks
			return nil
		},
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	message = "Preparing StorageClasses for VM disks."
	reason := "ResolvingDiskStorage"
	if result.Failed() {
		message = "Storage preparation failed. Check the AAP job result and StorageClass configuration."
		reason = "DiskStoragePreparationFailed"
	}
	instance.SetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned, metav1.ConditionFalse, message, reason)
	return mergeReconcileResult(wait, ctrl.Result{RequeueAfter: result.RequeueAfter}), nil
}

func useResolvedComputeInstanceDiskStorage(
	ctx context.Context,
	reader client.Reader,
	instance *v1alpha1.ComputeInstance,
) (context.Context, string) {
	routes := make(map[string]v1alpha1.ComputeInstanceVolumeStatus, len(instance.Status.Volumes))
	for _, disk := range instance.Status.Volumes {
		routes[disk.DiskKey] = disk
	}
	classes := make([]v1alpha1.ResolvedStorageClass, 0, len(routes))
	for index, disk := range append([]v1alpha1.DiskSpec{instance.Spec.BootDisk}, instance.Spec.AdditionalDisks...) {
		classes = append(classes, v1alpha1.ResolvedStorageClass{
			Tier: disk.StorageTier,
			Name: routes[computeInstanceDiskKey(index)].StorageClass,
		})
	}
	resolved, err := resolveComputeInstanceDiskStorage(ctx, reader, instance, classes)
	if err != nil {
		return ctx, diskStorageStatusMessage(err)
	}
	const storageChanged = "A StorageClass provisioner changed after VM disk registration."
	if len(resolved) != len(routes) {
		return ctx, storageChanged
	}
	for _, disk := range resolved {
		previous := routes[disk.DiskKey]
		if disk.StorageClass != previous.StorageClass || disk.Provisioner != previous.Provisioner {
			return ctx, storageChanged
		}
		if disk.Provisioner != v1alpha1.OSACCSIProvisioner && previous.VolumeID == "" {
			return ctx, fmt.Sprintf("Waiting for the registered Volume ID for disk %q.", disk.DiskKey)
		}
	}
	return provisioning.WithTenantStorageClasses(ctx, classes), ""
}

func computeInstanceDiskKey(index int) string {
	if index == 0 {
		return "boot"
	}
	return fmt.Sprintf("disk-%d", index)
}

func resolveComputeInstanceDiskStorage(
	ctx context.Context,
	reader client.Reader,
	instance *v1alpha1.ComputeInstance,
	classes []v1alpha1.ResolvedStorageClass,
) ([]v1alpha1.ComputeInstanceVolumeStatus, error) {
	disks := append([]v1alpha1.DiskSpec{instance.Spec.BootDisk}, instance.Spec.AdditionalDisks...)
	resolved := make([]v1alpha1.ComputeInstanceVolumeStatus, 0, len(disks))
	provisioners := make(map[string]string)
	for index, disk := range disks {
		key := computeInstanceDiskKey(index)
		tier := strings.TrimSpace(disk.StorageTier)
		var className string
		for _, class := range classes {
			name := strings.TrimSpace(class.Name)
			if name == "" || !strings.EqualFold(strings.TrimSpace(class.Tier), tier) {
				continue
			}
			if className != "" && className != name {
				return nil, fmt.Errorf("disk %q tier %q matches multiple StorageClasses", key, tier)
			}
			className = name
		}
		if className == "" || tier == "" {
			return nil, fmt.Errorf("disk %q tier %q: %w", key, tier, errUnmappedComputeInstanceTier)
		}
		provisioner, found := provisioners[className]
		if !found {
			var class storagev1.StorageClass
			if err := reader.Get(ctx, client.ObjectKey{Name: className}, &class); err != nil {
				return nil, &storageClassReadError{
					message: fmt.Sprintf("%s %q for disk %q on the workload cluster", errStorageClassRead, className, key),
					cause:   err,
				}
			}
			provisioner = class.Provisioner
			if provisioner == "" {
				return nil, fmt.Errorf("StorageClass %q for disk %q has no provisioner", className, key)
			}
			provisioners[className] = provisioner
		}
		resolved = append(resolved, v1alpha1.ComputeInstanceVolumeStatus{
			DiskKey: key, StorageClass: className, Provisioner: provisioner,
		})
	}
	return resolved, nil
}
