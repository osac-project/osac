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
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/datavolume"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const volumeDataVolumeFinalizer = "osac.openshift.io/volume-datavolume"

func (r *VolumeReconciler) ensureDataVolume(ctx context.Context, vol *v1alpha1.Volume) (ctrl.Result, error) {
	ownerID := vol.Spec.ComputeInstance.ID
	if ownerID == "" || vol.Spec.DiskKey == "" {
		return ctrl.Result{}, fmt.Errorf("volume %s requires a ComputeInstance ID and disk key", vol.Name)
	}
	diskName := datavolume.Name(ownerID, vol.Spec.DiskKey)
	if problems := validation.IsDNS1123Subdomain(diskName); len(problems) > 0 {
		return ctrl.Result{}, fmt.Errorf("volume %s has invalid DataVolume name %q: %s", vol.Name, diskName, strings.Join(problems, "; "))
	}
	if vol.Labels[osacVolumeIDLabel] == "" || vol.Annotations[osacTenantKey] == "" {
		return ctrl.Result{}, fmt.Errorf("volume %s requires a fulfillment volume ID and tenant", vol.Name)
	}
	if controllerutil.AddFinalizer(vol, volumeDataVolumeFinalizer) {
		// The metadata update triggers a fresh pass, including the deletion check.
		return ctrl.Result{}, r.Update(ctx, vol)
	}

	if vol.Status.VMNamespace == "" {
		namespace, err := r.resolveVMVolumeNamespace(ctx, vol, ownerID)
		if err != nil {
			return ctrl.Result{}, err
		}
		if namespace == "" {
			return ctrl.Result{RequeueAfter: defaultPreconditionRequeueInterval}, nil
		}
		// A later reconcile observes the committed namespace and deletion state
		// before attempting any storage write.
		vol.Status.VMNamespace = namespace
		return ctrl.Result{}, r.Status().Update(ctx, vol)
	}

	cluster, err := r.mgr.GetCluster(ctx, r.targetCluster)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get VM target cluster %q: %w", r.targetCluster, err)
	}
	key := client.ObjectKey{Namespace: vol.Status.VMNamespace, Name: diskName}
	reader := cluster.GetAPIReader()
	volumeID := vol.Labels[osacVolumeIDLabel]
	if err := checkDataVolumeOwner(ctx, reader, key, volumeID); !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}

	class, err := r.diskStorageClass(ctx, vol, reader)
	if err != nil {
		return ctrl.Result{}, err
	}
	image, err := r.resolveDiskImage(ctx, vol.Spec.DiskImage)
	if err != nil {
		return ctrl.Result{}, err
	}
	disk := datavolume.BuildDataVolume(vol, key.Namespace, image)
	disk.Spec.Storage.StorageClassName = &class
	err = cluster.GetClient().Create(ctx, disk)
	if apierrors.IsAlreadyExists(err) {
		// A competing create won after our GET. Verify its identity on the API server.
		err = checkDataVolumeOwner(ctx, reader, key, volumeID)
	}
	return ctrl.Result{}, err
}

func (r *VolumeReconciler) resolveVMVolumeNamespace(ctx context.Context, vol *v1alpha1.Volume, ownerID string) (string, error) {
	if !r.networkingEnabled {
		tenant, err := r.getVolumeTenant(ctx, vol)
		if err != nil {
			return "", err
		}
		if tenant.Status.Phase != v1alpha1.TenantPhaseReady {
			return "", nil
		}
		return tenantVMNamespace(tenant), nil
	}

	attachment, err := getComputeInstanceNetworkAttachment(ctx, r.volumeReader(), r.networkingNamespace, ownerID)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get NetworkAttachment for ComputeInstance %s: %w", ownerID, err)
	}
	if attachment.Annotations[osacTenantKey] != vol.Annotations[osacTenantKey] ||
		attachment.Spec.Target.Kind != v1alpha1.NetworkAttachmentTargetComputeInstance || attachment.Spec.Target.ID != ownerID {
		return "", fmt.Errorf("NetworkAttachment %s does not match the owner and tenant of volume %s", attachment.Name, vol.Name)
	}
	if !attachment.DeletionTimestamp.IsZero() {
		return "", nil
	}
	return vmAttachmentNamespace(attachment), nil
}

// A matching disk may already be importing. Its spec belongs to CDI after creation.
func checkDataVolumeOwner(ctx context.Context, reader client.Reader, key client.ObjectKey, volumeID string) error {
	disk := &cdiv1.DataVolume{}
	if err := reader.Get(ctx, key, disk); err != nil {
		return err
	}
	if id := disk.Annotations[datavolume.StorageVolumeIDAnnotation]; id != volumeID {
		return apierrors.NewConflict(cdiv1.SchemeGroupVersion.WithResource("datavolumes").GroupResource(), key.Name,
			fmt.Errorf("DataVolume %s has storage-volume-id %q, expected %q", key, id, volumeID))
	}
	return nil
}

func (r *VolumeReconciler) getVolumeTenant(ctx context.Context, vol *v1alpha1.Volume) (*v1alpha1.Tenant, error) {
	tenant := &v1alpha1.Tenant{}
	key := client.ObjectKey{Namespace: r.tenantNamespace, Name: vol.Annotations[osacTenantKey]}
	if err := r.volumeReader().Get(ctx, key, tenant); err != nil {
		return nil, fmt.Errorf("get tenant %s: %w", key, err)
	}
	if !tenant.DeletionTimestamp.IsZero() {
		return nil, fmt.Errorf("%w: %s", ErrTenantBeingDeleted, key)
	}
	return tenant, nil
}

func (r *VolumeReconciler) diskStorageClass(ctx context.Context, vol *v1alpha1.Volume, target client.Reader) (string, error) {
	tenant, err := r.getVolumeTenant(ctx, vol)
	if err != nil {
		return "", err
	}
	classes := tenant.Status.StorageClasses
	if !tenantStorageClassesAuthoritative(tenant) {
		resolution, err := getTenantStorageClasses(ctx, target, tenant.Name)
		if err != nil {
			return "", fmt.Errorf("list StorageClasses for tenant %s: %w", client.ObjectKeyFromObject(tenant), err)
		}
		classes = resolution.resolved
	}
	matches := filterStorageClassesToRequestedTiers(classes, []string{vol.Spec.StorageTier})
	if len(matches) != 1 {
		return "", fmt.Errorf("tenant %s has no unique StorageClass for tier %q", client.ObjectKeyFromObject(tenant), vol.Spec.StorageTier)
	}
	return matches[0].Name, nil
}

func (r *VolumeReconciler) resolveDiskImage(ctx context.Context, ref *v1alpha1.DiskImageReference) (*datavolume.ResolvedDiskImage, error) {
	if ref == nil {
		return nil, nil
	}
	if r.DiskImagesClient == nil {
		return nil, fmt.Errorf("cannot resolve DiskImage %q without a fulfillment connection", ref.ID)
	}
	resp, err := r.DiskImagesClient.Get(ctx, privatev1.DiskImagesGetRequest_builder{Id: ref.ID}.Build())
	if err != nil {
		return nil, fmt.Errorf("get DiskImage %q: %w", ref.ID, err)
	}
	url := resp.GetObject().GetSpec().GetSourceRef()
	if strings.TrimSpace(url) == "" {
		return nil, fmt.Errorf("DiskImage %q has no source reference", ref.ID)
	}
	return &datavolume.ResolvedDiskImage{URL: url}, nil
}
