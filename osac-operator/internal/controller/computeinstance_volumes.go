package controller

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/datavolume"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var errComputeInstanceVolumeWorkloadChanged = errors.New("ComputeInstance changed before disk provisioning")

type diskVolumeProvisioningError struct {
	diskKey string
	detail  string
}

func (e *diskVolumeProvisioningError) Error() string {
	return fmt.Sprintf("disk %q: %s", e.diskKey, e.detail)
}

func handleDiskVolumeProvisioningError(instance *v1alpha1.ComputeInstance, condition v1alpha1.ComputeInstanceConditionType, vmAbsent bool, err error) error {
	if errors.Is(err, errComputeInstanceVolumeWorkloadChanged) {
		return nil
	}
	var diskErr *diskVolumeProvisioningError
	if !errors.As(err, &diskErr) {
		return err
	}
	instance.SetStatusCondition(condition, metav1.ConditionFalse, diskErr.Error(), v1alpha1.ReasonProvisioningFailed)
	if vmAbsent {
		setComputeInstancePhase(&instance.Status, v1alpha1.ComputeInstancePhaseFailed)
	}
	return nil
}

func (r *ComputeInstanceReconciler) prepareDiskVolumes(ctx context.Context, instance *v1alpha1.ComputeInstance) (map[string]string, error) {
	id := instance.Labels[osacComputeInstanceIDLabel]
	if id == "" {
		return nil, nil
	}
	if r.ComputeInstancesClient == nil || r.VolumesClient == nil {
		return nil, errors.New("provisioning a Fulfillment ComputeInstance requires Volume API clients")
	}
	if !instance.DeletionTimestamp.IsZero() {
		return nil, errComputeInstanceVolumeWorkloadChanged
	}

	response, err := r.ComputeInstancesClient.Get(ctx, privatev1.ComputeInstancesGetRequest_builder{Id: id}.Build())
	if err != nil {
		return nil, fmt.Errorf("read ComputeInstance for disk provisioning: %w", err)
	}
	parent := response.GetObject()
	metadata := parent.GetMetadata()
	if parent.GetId() != id || metadata.GetTenant() == "" || metadata.GetTenant() != instance.Annotations[osacTenantKey] {
		return nil, fmt.Errorf("API ComputeInstance %q does not match the Kubernetes object and tenant", id)
	}
	if metadata.HasDeletionTimestamp() {
		return nil, errComputeInstanceVolumeWorkloadChanged
	}

	disks, err := computeInstanceDiskVolumes(instance, parent)
	if err != nil {
		return nil, err
	}
	projected := parent.GetStatus().GetVolumes()
	ids := make(map[string]string, len(projected))
	for _, volume := range projected {
		key, volumeID := volume.GetDiskKey(), volume.GetVolumeId()
		if key == "" || volumeID == "" || ids[key] != "" {
			return nil, &diskVolumeProvisioningError{key, "the saved Volume projection contains a missing or duplicate identity"}
		}
		ids[key] = volumeID
	}

	names := make(map[string]string, len(disks))
	projection := make([]*privatev1.ComputeInstanceVolume, 0, len(disks))
	seenIDs := make(map[string]struct{}, len(disks))
	for _, desired := range disks {
		key := desired.GetSpec().GetDiskKey()
		volume, err := r.resolveDiskVolume(ctx, instance, desired, ids[key])
		if err != nil {
			return nil, err
		}
		delete(ids, key)
		if _, exists := seenIDs[volume.GetId()]; exists {
			return nil, &diskVolumeProvisioningError{key, "the same Volume ID is associated with multiple disks"}
		}
		seenIDs[volume.GetId()] = struct{}{}
		names[key] = volume.GetMetadata().GetName()
		projection = append(projection, privatev1.ComputeInstanceVolume_builder{DiskKey: key, VolumeId: volume.GetId()}.Build())
	}
	for key := range ids {
		return nil, &diskVolumeProvisioningError{key, "the saved Volume projection contains an unexpected disk"}
	}
	if len(projected) == len(disks) {
		return names, nil
	}
	if err := r.checkDiskVolumeWorkload(ctx, instance); err != nil {
		return nil, err
	}

	patch := privatev1.ComputeInstance_builder{
		Id:       id,
		Metadata: privatev1.Metadata_builder{Version: metadata.GetVersion()}.Build(),
		Status:   privatev1.ComputeInstanceStatus_builder{Volumes: projection}.Build(),
	}.Build()
	_, err = r.ComputeInstancesClient.Update(ctx, privatev1.ComputeInstancesUpdateRequest_builder{
		Object:     patch,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.volumes"}},
		Lock:       true,
	}.Build())
	if err != nil {
		return nil, fmt.Errorf("save ComputeInstance disk Volume IDs: %w", err)
	}
	return names, nil
}

func computeInstanceDiskVolumes(instance *v1alpha1.ComputeInstance, parent *privatev1.ComputeInstance) ([]*privatev1.Volume, error) {
	disks := make([]v1alpha1.DiskSpec, 0, 1+len(instance.Spec.AdditionalDisks))
	disks = append(disks, instance.Spec.BootDisk)
	disks = append(disks, instance.Spec.AdditionalDisks...)

	owner := privatev1.ComputeInstanceLocalReference_builder{Id: parent.GetId(), Name: parent.GetMetadata().GetName()}.Build()
	volumes := make([]*privatev1.Volume, 0, len(disks))
	for i, disk := range disks {
		key := "boot"
		if i > 0 {
			key = fmt.Sprintf("disk-%d", i)
		}
		if disk.SizeGiB <= 0 || disk.StorageTier == "" {
			return nil, &diskVolumeProvisioningError{key, "a positive size and resolved storage tier are required"}
		}
		name := datavolume.Name(parent.GetId(), key)
		if len(validation.IsDNS1123Label(name)) != 0 {
			return nil, &diskVolumeProvisioningError{key, "the ComputeInstance ID does not produce a valid Volume name"}
		}
		var image *privatev1.DiskImageReference
		if ref := instance.Spec.DiskImage; i == 0 && ref != nil {
			image = privatev1.DiskImageReference_builder{
				Id: ref.ID, Name: ref.Name, Tenant: ref.Tenant, Project: ref.Project, Shared: ref.Shared,
			}.Build()
		}
		volumes = append(volumes, privatev1.Volume_builder{
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: parent.GetMetadata().GetTenant(), Project: parent.GetMetadata().GetProject()}.Build(),
			Spec: privatev1.VolumeSpec_builder{
				StorageTier: disk.StorageTier, SizeGib: int64(disk.SizeGiB),
				AccessMode:      privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
				ComputeInstance: owner, DiskKey: proto.String(key), DiskImage: image,
			}.Build(),
		}.Build())
	}
	return volumes, nil
}

func (r *ComputeInstanceReconciler) checkDiskVolumeWorkload(ctx context.Context, instance *v1alpha1.ComputeInstance) error {
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	current := &v1alpha1.ComputeInstance{}
	err := reader.Get(ctx, client.ObjectKeyFromObject(instance), current)
	if apierrors.IsNotFound(err) {
		return errComputeInstanceVolumeWorkloadChanged
	}
	if err != nil {
		return fmt.Errorf("check ComputeInstance before disk provisioning: %w", err)
	}
	if current.UID != instance.UID || current.Generation != instance.Generation || !current.DeletionTimestamp.IsZero() ||
		current.Labels[osacComputeInstanceIDLabel] != instance.Labels[osacComputeInstanceIDLabel] ||
		current.Annotations[osacTenantKey] != instance.Annotations[osacTenantKey] ||
		current.Annotations[osacComputeInstanceManagementStateAnnotation] != instance.Annotations[osacComputeInstanceManagementStateAnnotation] {
		return errComputeInstanceVolumeWorkloadChanged
	}
	return nil
}

func (r *ComputeInstanceReconciler) resolveDiskVolume(ctx context.Context, instance *v1alpha1.ComputeInstance, desired *privatev1.Volume, recordedID string) (*privatev1.Volume, error) {
	key := desired.GetSpec().GetDiskKey()
	var volume *privatev1.Volume
	if recordedID != "" {
		response, err := r.VolumesClient.Get(ctx, privatev1.VolumesGetRequest_builder{Id: recordedID}.Build())
		if status.Code(err) == codes.NotFound {
			return nil, &diskVolumeProvisioningError{key, "the recorded Volume no longer exists"}
		}
		if err != nil {
			return nil, fmt.Errorf("get Volume for disk %q: %w", key, err)
		}
		volume = response.GetObject()
		if volume.GetId() != recordedID {
			return nil, &diskVolumeProvisioningError{key, "the returned Volume has a different recorded ID"}
		}
	} else {
		if err := r.checkDiskVolumeWorkload(ctx, instance); err != nil {
			return nil, err
		}
		response, err := r.VolumesClient.Create(ctx, privatev1.VolumesCreateRequest_builder{Object: desired}.Build())
		switch status.Code(err) {
		case codes.AlreadyExists:
			volume, err = r.findDiskVolume(ctx, desired)
			if err != nil {
				return nil, err
			}
		case codes.OK:
			volume = response.GetObject()
		case codes.InvalidArgument, codes.FailedPrecondition:
			return nil, &diskVolumeProvisioningError{key, fmt.Sprintf("Volume Create was rejected (%s)", status.Code(err))}
		default:
			return nil, fmt.Errorf("create Volume for disk %q: %w", key, err)
		}
	}
	if field := conflictingDiskVolumeField(volume, desired); field != "" {
		return nil, &diskVolumeProvisioningError{key, fmt.Sprintf("the Volume conflicts on %s", field)}
	}
	return volume, nil
}

func (r *ComputeInstanceReconciler) findDiskVolume(ctx context.Context, desired *privatev1.Volume) (*privatev1.Volume, error) {
	metadata := desired.GetMetadata()
	ownerID := desired.GetSpec().GetComputeInstance().GetId()
	filter := fmt.Sprintf("this.spec.compute_instance.id == %q && this.metadata.tenant == %q && this.metadata.name == %q",
		ownerID, metadata.GetTenant(), metadata.GetName())
	response, err := r.VolumesClient.List(ctx, privatev1.VolumesListRequest_builder{Filter: proto.String(filter), Limit: proto.Int32(2)}.Build())
	key := desired.GetSpec().GetDiskKey()
	if err != nil {
		return nil, fmt.Errorf("list owned Volumes for disk %q: %w", key, err)
	}
	if response == nil || response.GetTotal() != 1 || len(response.GetItems()) != 1 {
		return nil, &diskVolumeProvisioningError{key, "the Volume name is taken and the owner lookup did not find exactly one match"}
	}
	candidate := response.GetItems()[0]
	if candidate.GetMetadata().GetName() != metadata.GetName() {
		return nil, &diskVolumeProvisioningError{key, "the Volume conflicts on metadata.name"}
	}
	return candidate, nil
}

func conflictingDiskVolumeField(existing, desired *privatev1.Volume) string {
	metadata := existing.GetMetadata()
	spec := existing.GetSpec()
	want := desired.GetSpec()
	switch {
	case existing.GetId() == "":
		return "id"
	case len(validation.IsDNS1123Subdomain(metadata.GetName())) != 0:
		return "metadata.name"
	case metadata.GetTenant() != desired.GetMetadata().GetTenant():
		return "metadata.tenant"
	case metadata.GetProject() != desired.GetMetadata().GetProject():
		return "metadata.project"
	case metadata.HasDeletionTimestamp(), existing.GetStatus().GetState() == privatev1.VolumeState_VOLUME_STATE_DELETING,
		existing.GetStatus().GetState() == privatev1.VolumeState_VOLUME_STATE_DELETED:
		return "deletion state"
	case spec.GetComputeInstance().GetId() != want.GetComputeInstance().GetId():
		return "compute_instance.id"
	case spec.GetDiskKey() != want.GetDiskKey():
		return "disk_key"
	case spec.GetStorageTier() != want.GetStorageTier():
		return "storage_tier"
	case spec.GetSizeGib() != want.GetSizeGib():
		return "size_gib"
	case spec.GetAccessMode() != want.GetAccessMode():
		return "access_mode"
	case spec.HasDiskImage() != want.HasDiskImage(), spec.GetDiskImage().GetId() != want.GetDiskImage().GetId():
		return "disk_image.id"
	default:
		return ""
	}
}
