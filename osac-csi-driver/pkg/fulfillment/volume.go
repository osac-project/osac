package fulfillment

import "context"

// VolumeState represents the lifecycle state of a volume managed by the
// fulfillment service.
type VolumeState string

const (
	VolumeStateCreating  VolumeState = "CREATING"
	VolumeStateAvailable VolumeState = "AVAILABLE"
	VolumeStateDeleting  VolumeState = "DELETING"
	VolumeStateError     VolumeState = "ERROR"
)

// VolumeInfo describes a volume managed by the fulfillment service.
type VolumeInfo struct {
	ID    string
	Name  string
	State VolumeState
	// Tenant is the tenant that owns the volume (metadata.tenant).
	Tenant string
	// Provider is the provider selected by server-side StorageTier resolution.
	// Backend is the provider alias used by the osac.backend CSI routing key.
	Provider string
	Backend  string
	// Message contains the detailed fulfillment/operator failure reason, when
	// the volume is in the error state.
	Message        string
	VendorVolumeID string
	Protocol       string
	CapacityBytes  int64

	// VendorContext holds backend-specific attach parameters (for example VAST's "subsystem" and
	// "vip_pool_name") needed by the vendor CSI controller's ControllerPublishVolume. Opaque to
	// this driver: set by the osac-operator at provisioning time and merged unchanged into
	// CreateVolume's CSI VolumeContext response so Kubernetes replays it on later attach calls.
	VendorContext map[string]string

	// OwnerClusterID is the id of the fulfillment Cluster that owns the volume
	// (spec.owner.cluster.id), or empty when no cluster owns it.
	OwnerClusterID string
	// OwnerComputeInstanceID is the id of the fulfillment ComputeInstance
	// that owns the volume (spec.owner.compute_instance.id), or empty when
	// no compute instance owns it.
	OwnerComputeInstanceID string
}

// VolumeTopology carries CSI-style placement segments for a volume request.
type VolumeTopology struct {
	Segments map[string]string
}

// CreateVolumeParams are the parameters for creating a volume through the
// fulfillment service.
type CreateVolumeParams struct {
	Tenant     string
	Project    string
	Tier       string
	SizeBytes  int64
	AccessMode string
	ClusterID  string
	// ComputeInstanceID is the id of the fulfillment ComputeInstance that
	// owns the volume (spec.owner.compute_instance.id), resolved from the
	// PVC's annotations on a VMaaS target. Mutually exclusive with ClusterID
	// in practice: cluster-scoped deployments set ClusterID, VM-disk
	// deployments resolve the ComputeInstance per volume.
	ComputeInstanceID string
	PVCRef            string
	Topology          *VolumeTopology
}

// ListVolumesParams are the filter parameters for listing volumes. Non-nil
// tenant and project filters select their scopes explicitly, including the
// tenant default project represented by an empty project string.
type ListVolumesParams struct {
	NameFilter    string
	TenantFilter  *string
	ProjectFilter *string
}

// VolumeClient is the interface for managing volumes through the OSAC
// fulfillment service. CreateVolume returns codes.AlreadyExists when the
// volume already exists.
type VolumeClient interface {
	CreateVolume(ctx context.Context, params CreateVolumeParams) (*VolumeInfo, error)
	GetVolume(ctx context.Context, volumeID string) (*VolumeInfo, error)
	ListVolumes(ctx context.Context, params ListVolumesParams) ([]*VolumeInfo, error)
	DeleteVolume(ctx context.Context, volumeID string) error
}
