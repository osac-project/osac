package driver

import (
	"context"
	"maps"
	"strings"
	"time"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"

	"github.com/osac-project/osac/osac-csi-driver/pkg/fulfillment"
	"github.com/osac-project/osac/osac-csi-driver/pkg/proxy"
)

const (
	defaultPollInitialInterval = 1 * time.Second
	defaultPollMaxInterval     = 30 * time.Second
	volumeProvisioningError    = "volume provisioning failed"
	volumeNodeTopologyKey      = "osac.io/node"
	lvmsProvider               = "lvms"
	topolvmVolumeIDContextKey  = "osac.topolvm-volume-id"

	// noAttachEndpoint is the sentinel vendor-controller endpoint for backends
	// that need no controller-side attach/detach — node-local storage such as
	// lvms/topolvm, whose CSIDriver sets attachRequired=false and exposes no
	// network-reachable CSI controller. A backend mapped to this value makes
	// ControllerPublish/UnpublishVolume a no-op instead of dialing a vendor.
	noAttachEndpoint = "none"
)

// ControllerServer implements the CSI Controller service.
// It delegates volume lifecycle to the OSAC fulfillment service and proxies
// publish/unpublish operations to vendor CSI controllers.
type ControllerServer struct {
	csi.UnimplementedControllerServer
	volumes  fulfillment.VolumeClient
	proxyMgr *proxy.Manager
	// vendorControllers maps an "osac.backend" provider to the gRPC endpoint of that
	// vendor's CSI controller, used to proxy publish/unpublish operations.
	vendorControllers map[string]string
	clusterID         string
	// tenant, when set, is the only tenant this controller acts for. It comes
	// from the driver's own configuration, never from request parameters or PV
	// attributes.
	tenant string
	// readPVCAnnotations resolves the annotations of the PVC a volume is
	// created for. A controller that is neither cluster-owned nor
	// tenant-pinned requires it: the PVC annotations carry the owning
	// ComputeInstance and the project. Tests inject a fake.
	readPVCAnnotations pvcAnnotations

	pollInitialInterval time.Duration
	pollMaxInterval     time.Duration
}

// ControllerOption configures optional ControllerServer behavior.
type ControllerOption func(*ControllerServer)

// WithTenant restricts the controller to a single tenant.
func WithTenant(tenant string) ControllerOption {
	return func(c *ControllerServer) {
		c.tenant = tenant
	}
}

// WithPVCAnnotations overrides how the controller reads PVC annotations.
// Tests inject a fake; production uses the lazy in-cluster reader.
func WithPVCAnnotations(reader pvcAnnotations) ControllerOption {
	return func(c *ControllerServer) {
		c.readPVCAnnotations = reader
	}
}

// NewControllerServer creates a new CSI controller server. vendorControllers maps
// an "osac.backend" provider to the gRPC endpoint of that vendor's CSI controller.
func NewControllerServer(vc fulfillment.VolumeClient, proxyMgr *proxy.Manager, vendorControllers map[string]string, clusterID string, opts ...ControllerOption) *ControllerServer {
	c := &ControllerServer{
		volumes:             vc,
		proxyMgr:            proxyMgr,
		vendorControllers:   normalizeVendorControllers(vendorControllers),
		clusterID:           clusterID,
		readPVCAnnotations:  newInClusterPVCAnnotations(),
		pollInitialInterval: defaultPollInitialInterval,
		pollMaxInterval:     defaultPollMaxInterval,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// CreateVolume creates a volume through the fulfillment service and polls
// until it becomes available.
func (c *ControllerServer) CreateVolume(ctx context.Context, req *csi.CreateVolumeRequest) (*csi.CreateVolumeResponse, error) {
	klog.Infof("CreateVolume called: name=%s", req.GetName())

	if req.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume name is required")
	}
	if len(req.GetVolumeCapabilities()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "volume capabilities are required")
	}

	tier := req.GetParameters()["osac.tier"]
	if tier == "" {
		// Keep accepting the pre-OSAC-4361 parameter while StorageClasses
		// transition to the namespaced osac.tier key.
		tier = req.GetParameters()["tier"]
	}
	if tier == "" {
		return nil, status.Error(codes.InvalidArgument, "parameter 'osac.tier' is required")
	}

	tenant, err := c.requestTenant(req.GetParameters()["tenant"])
	if err != nil {
		return nil, err
	}
	project := req.GetParameters()["project"]

	// A cluster-scoped controller (--cluster-id, optionally --tenant) records
	// its cluster as the owner, as before. A controller serving a VMaaS
	// target is neither: it resolves the owning ComputeInstance and the
	// project from the PVC's annotations, which the AAP VM workflow stamps
	// on the DataVolume and CDI copies onto the PVC. The compute instance
	// annotation is mandatory there — every PVC created against these
	// StorageClasses is a VM disk, so its absence means the annotation chain
	// broke and the volume must not be created without its owner.
	var computeInstanceID string
	if c.clusterID == "" && c.tenant == "" {
		computeInstanceID, project, err = c.resolveVMDiskScope(ctx, req)
		if err != nil {
			return nil, err
		}
	}

	var sizeBytes int64
	if cr := req.GetCapacityRange(); cr != nil {
		sizeBytes = cr.GetRequiredBytes()
		if sizeBytes == 0 {
			sizeBytes = cr.GetLimitBytes()
		}
	}

	accessMode := ""
	if len(req.GetVolumeCapabilities()) > 0 {
		if am := req.GetVolumeCapabilities()[0].GetAccessMode(); am != nil {
			accessMode = am.GetMode().String()
		}
	}

	params := fulfillment.CreateVolumeParams{
		Tenant:            tenant,
		Project:           project,
		Tier:              tier,
		SizeBytes:         sizeBytes,
		AccessMode:        accessMode,
		ClusterID:         c.clusterID,
		ComputeInstanceID: computeInstanceID,
		PVCRef:            req.GetName(),
		Topology:          preferredVolumeTopology(req),
	}

	vol, err := c.volumes.CreateVolume(ctx, params)
	if err != nil {
		st, ok := status.FromError(err)
		if ok && st.Code() == codes.AlreadyExists {
			klog.Infof("Volume %q already exists, resolving via ListVolumes", req.GetName())
			vol, err = c.resolveExistingVolume(ctx, req.GetName(), tenant, project)
			if err != nil {
				return nil, err
			}
			// The owner is fixed at creation, so only a volume created for this
			// driver's own cluster is adopted; a driver with no cluster adopts
			// only a volume with no owner.
			if vol.OwnerClusterID != c.clusterID {
				return nil, status.Errorf(codes.AlreadyExists,
					"volume %q already exists with owner cluster %q, not %q",
					req.GetName(), vol.OwnerClusterID, c.clusterID)
			}
			// A VM disk retry adopts only a volume owned by the same
			// ComputeInstance this request resolved from the PVC.
			if vol.OwnerComputeInstanceID != computeInstanceID {
				return nil, status.Errorf(codes.AlreadyExists,
					"volume %q already exists with owner compute instance %q, not %q",
					req.GetName(), vol.OwnerComputeInstanceID, computeInstanceID)
			}
			if !capacityCompatible(vol.CapacityBytes, req.GetCapacityRange()) {
				return nil, status.Errorf(codes.AlreadyExists,
					"volume %q already exists with incompatible capacity", req.GetName())
			}
		} else {
			klog.Errorf("Failed to create volume: %v", err)
			// Fulfillment marks a missing storage tier with a structured
			// reason. The tier name comes from the caller's StorageClass, so
			// the message is built here from that name and carries nothing
			// from fulfillment.
			if ok && isStorageTierNotFound(st) {
				return nil, status.Errorf(codes.NotFound, "storage tier %q not found", tier)
			}
			return nil, safeVolumeProvisioningError(err)
		}
	}
	if vol == nil {
		return nil, status.Errorf(codes.Internal,
			"fulfillment service returned no volume for %q", req.GetName())
	}

	if vol.State != fulfillment.VolumeStateAvailable {
		klog.Infof("Volume %q in state %s, polling until AVAILABLE", vol.ID, vol.State)
		vol, err = c.pollVolumeUntilAvailable(ctx, vol.ID)
		if err != nil {
			return nil, err
		}
	}

	provider := resolvedVolumeProvider(vol)
	backend := vol.Backend
	if backend == "" {
		backend = provider
	}

	var accessibleTopology []*csi.Topology
	if provider == lvmsProvider {
		node, ok := volumeNodeFromTopology(params.Topology)
		if !ok {
			return nil, status.Errorf(codes.FailedPrecondition,
				"provider %q requires topology segment %q", lvmsProvider, volumeNodeTopologyKey)
		}
		accessibleTopology = []*csi.Topology{{
			Segments: map[string]string{volumeNodeTopologyKey: node},
		}}
	}

	klog.Infof("CreateVolume succeeded: volumeId=%s backend=%s provider=%s", vol.ID, backend, provider)

	// vol.VendorContext carries opaque, backend-specific attach parameters (e.g. VAST's
	// "subsystem" and "vip_pool_name"). Kubernetes caches this VolumeContext and replays it
	// unchanged on ControllerPublishVolume/NodeStageVolume, which is how those calls learn the
	// vendor parameters they need without this driver having to understand what they mean.
	volumeContext := make(map[string]string, len(vol.VendorContext)+3)
	maps.Copy(volumeContext, vol.VendorContext)
	volumeContext["osac.backend"] = backend
	volumeContext["osac.volume-id"] = vol.VendorVolumeID
	volumeContext["osac.protocol"] = vol.Protocol
	if provider == lvmsProvider {
		volumeContext[topolvmVolumeIDContextKey] = vol.VendorVolumeID
	}

	return &csi.CreateVolumeResponse{
		Volume: &csi.Volume{
			VolumeId:           vol.ID,
			CapacityBytes:      vol.CapacityBytes,
			VolumeContext:      volumeContext,
			AccessibleTopology: accessibleTopology,
		},
	}, nil
}

// DeleteVolume deletes a volume through the fulfillment service.
// The operator handles actual vendor-side deletion asynchronously.
func (c *ControllerServer) DeleteVolume(ctx context.Context, req *csi.DeleteVolumeRequest) (*csi.DeleteVolumeResponse, error) {
	klog.Infof("DeleteVolume called: volumeId=%s", req.GetVolumeId())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}

	if c.tenant != "" {
		vol, err := c.volumes.GetVolume(ctx, req.GetVolumeId())
		if err != nil {
			if status.Code(err) == codes.NotFound {
				klog.Infof("Volume %s already deleted", req.GetVolumeId())
				return &csi.DeleteVolumeResponse{}, nil
			}
			return nil, err
		}
		// A volume this tenant does not own does not exist from this
		// cluster's point of view. Reporting success lets the
		// external-provisioner drop a PV that named it.
		if c.foreignVolume(vol) {
			return &csi.DeleteVolumeResponse{}, nil
		}
	}

	if err := c.volumes.DeleteVolume(ctx, req.GetVolumeId()); err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			klog.Infof("Volume %s already deleted", req.GetVolumeId())
			return &csi.DeleteVolumeResponse{}, nil
		}
		klog.Errorf("Failed to delete volume %s: %v", req.GetVolumeId(), err)
		return nil, err
	}

	klog.Infof("DeleteVolume succeeded: volumeId=%s", req.GetVolumeId())
	return &csi.DeleteVolumeResponse{}, nil
}

// ControllerPublishVolume attaches a volume to a node by proxying to the vendor
// CSI controller for the volume's backend and protocol.
//
// OSAC-4187 (0.2, temporary): the controller talks to the vendor CSI controller
// directly, routed by "osac.backend" and "osac.protocol" (see vendorRoute),
// instead of going through a fulfillment control-plane attach API. A route to
// the "none" endpoint makes attach a no-op; VAST NFS uses it because its node
// plugin mounts from the volume context without a controller call.
func (c *ControllerServer) ControllerPublishVolume(ctx context.Context, req *csi.ControllerPublishVolumeRequest) (*csi.ControllerPublishVolumeResponse, error) {
	klog.Infof("ControllerPublishVolume called: volumeId=%s nodeId=%s", req.GetVolumeId(), req.GetNodeId())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}
	if req.GetNodeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "node ID is required")
	}
	if req.GetVolumeCapability() == nil {
		return nil, status.Error(codes.InvalidArgument, "volume capability is required")
	}

	target, err := c.resolvePublishTarget(ctx, req)
	if err != nil {
		return nil, err
	}

	vendorClient, err := c.vendorControllerClient(target.backend, target.protocol)
	if err != nil {
		return nil, err
	}
	if vendorClient == nil {
		klog.Infof("Backend %q protocol %q needs no controller attach, ControllerPublishVolume is a no-op: volumeId=%s",
			target.backend, target.protocol, req.GetVolumeId())
		return withRouteKeys(nil, req.GetVolumeContext(), target), nil
	}

	// Translate the fulfillment volume id to the vendor-side volume id and
	// forward the remaining fields (including secrets) unchanged.
	vendorReq := &csi.ControllerPublishVolumeRequest{
		VolumeId:         target.vendorVolumeID,
		NodeId:           req.GetNodeId(),
		VolumeCapability: req.GetVolumeCapability(),
		Readonly:         req.GetReadonly(),
		Secrets:          req.GetSecrets(),
		VolumeContext:    target.volumeContext,
	}

	resp, err := vendorClient.ControllerPublishVolume(ctx, vendorReq)
	if err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.AlreadyExists {
			klog.Infof("Volume %s already published to node %s", req.GetVolumeId(), req.GetNodeId())
			return withRouteKeys(nil, req.GetVolumeContext(), target), nil
		}
		if isUnimplemented(err) {
			klog.Infof("Vendor does not implement ControllerPublishVolume, treating as no-op: volumeId=%s", req.GetVolumeId())
			return withRouteKeys(nil, req.GetVolumeContext(), target), nil
		}
		klog.Errorf("Vendor ControllerPublishVolume failed for volume %s (vendor id %s): %v", req.GetVolumeId(), target.vendorVolumeID, err)
		return nil, err
	}

	klog.Infof("ControllerPublishVolume succeeded: volumeId=%s nodeId=%s", req.GetVolumeId(), req.GetNodeId())
	return withRouteKeys(resp, req.GetVolumeContext(), target), nil
}

// withRouteKeys adds to the publish context of resp each route key whose
// value publish resolved and the request's volume context lacks or
// contradicts. The node prefers these keys to the volume context, so stage and
// publish reach the same vendor plugin as attach did, both for a hand-written
// PV without a route key and for a PV whose keys a tenant-scoped controller
// ignored. Keys the volume context carries unchanged are not repeated.
func withRouteKeys(resp *csi.ControllerPublishVolumeResponse, volumeContext map[string]string,
	target publishTarget) *csi.ControllerPublishVolumeResponse {
	if resp == nil {
		resp = &csi.ControllerPublishVolumeResponse{}
	}
	for key, value := range map[string]string{
		backendContextKey:        target.backend,
		protocolContextKey:       target.protocol,
		vendorVolumeIDContextKey: target.vendorVolumeID,
	} {
		// An empty resolved value that the volume context contradicts is
		// returned too: an empty protocol routes to the bare backend key.
		current := volumeContext[key]
		if key == vendorVolumeIDContextKey {
			// The node uses the topolvm alias before osac.volume-id.
			current = resolveVendorVolumeID("", volumeContext)
		}
		if current == value || (key == protocolContextKey && strings.EqualFold(current, value)) {
			continue
		}
		if resp.PublishContext == nil {
			resp.PublishContext = map[string]string{}
		}
		resp.PublishContext[key] = value
	}
	return resp
}

// ControllerUnpublishVolume detaches a volume from a node by proxying to the
// vendor CSI controller for the volume's backend.
//
// OSAC-4187 (0.2, temporary): see ControllerPublishVolume. The unpublish request
// carries no volume context, so the backend, protocol and vendor-side volume id
// are resolved from the fulfillment service.
func (c *ControllerServer) ControllerUnpublishVolume(ctx context.Context, req *csi.ControllerUnpublishVolumeRequest) (*csi.ControllerUnpublishVolumeResponse, error) {
	klog.Infof("ControllerUnpublishVolume called: volumeId=%s nodeId=%s", req.GetVolumeId(), req.GetNodeId())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}

	vol, err := c.volumes.GetVolume(ctx, req.GetVolumeId())
	if err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			klog.Infof("Volume %s not found, treating unpublish as no-op", req.GetVolumeId())
			return &csi.ControllerUnpublishVolumeResponse{}, nil
		}
		return nil, err
	}
	// Nothing of another tenant's can have been published by this cluster.
	if c.foreignVolume(vol) {
		return &csi.ControllerUnpublishVolumeResponse{}, nil
	}

	vendorClient, err := c.vendorControllerClient(vol.Backend, vol.Protocol)
	if err != nil {
		return nil, err
	}
	if vendorClient == nil {
		klog.Infof("Backend %q protocol %q needs no controller attach, ControllerUnpublishVolume is a no-op: volumeId=%s",
			vol.Backend, vol.Protocol, req.GetVolumeId())
		return &csi.ControllerUnpublishVolumeResponse{}, nil
	}

	vendorReq := &csi.ControllerUnpublishVolumeRequest{
		VolumeId: vol.VendorVolumeID,
		NodeId:   req.GetNodeId(),
		Secrets:  req.GetSecrets(),
	}

	if _, err := vendorClient.ControllerUnpublishVolume(ctx, vendorReq); err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			klog.Infof("Volume %s already unpublished from node %s", req.GetVolumeId(), req.GetNodeId())
			return &csi.ControllerUnpublishVolumeResponse{}, nil
		}
		if isUnimplemented(err) {
			klog.Infof("Vendor does not implement ControllerUnpublishVolume, treating as no-op: volumeId=%s", req.GetVolumeId())
			return &csi.ControllerUnpublishVolumeResponse{}, nil
		}
		klog.Errorf("Vendor ControllerUnpublishVolume failed for volume %s (vendor id %s): %v", req.GetVolumeId(), vol.VendorVolumeID, err)
		return nil, err
	}

	klog.Infof("ControllerUnpublishVolume succeeded: volumeId=%s nodeId=%s", req.GetVolumeId(), req.GetNodeId())
	return &csi.ControllerUnpublishVolumeResponse{}, nil
}

// publishTarget is where and how a publish request is forwarded.
type publishTarget struct {
	backend        string
	protocol       string
	vendorVolumeID string
	volumeContext  map[string]string
}

// resolvePublishTarget determines the backend, protocol, vendor-side volume id
// and the volume context to forward for a publish request.
//
// Without a configured tenant it prefers the request's volume context and takes
// any value the context lacks from the fulfillment record. Volume contexts this
// driver creates carry the backend, protocol and vendor volume id, so only
// other contexts, such as a hand-written PV's, need the lookup.
//
// With a configured tenant the volume context is not trusted, because a PV's
// attributes are chosen on the guest: everything comes from the fulfillment
// record, and a volume owned by another tenant is reported as not found.
//
// The protocol is empty only when the record has none; it then routes to the
// bare backend key.
func (c *ControllerServer) resolvePublishTarget(ctx context.Context, req *csi.ControllerPublishVolumeRequest) (publishTarget, error) {
	if c.tenant != "" {
		vol, err := c.volumes.GetVolume(ctx, req.GetVolumeId())
		if err != nil {
			return publishTarget{}, err
		}
		if c.foreignVolume(vol) {
			return publishTarget{}, status.Errorf(codes.NotFound, "volume %q not found", req.GetVolumeId())
		}
		volumeContext := make(map[string]string, len(vol.VendorContext))
		maps.Copy(volumeContext, vol.VendorContext)
		return publishTarget{
			backend:        vol.Backend,
			protocol:       vol.Protocol,
			vendorVolumeID: vol.VendorVolumeID,
			volumeContext:  volumeContext,
		}, nil
	}

	vctx := req.GetVolumeContext()
	target := publishTarget{
		backend:        vctx["osac.backend"],
		protocol:       vctx["osac.protocol"],
		vendorVolumeID: vctx["osac.volume-id"],
		volumeContext:  vctx,
	}
	if target.backend != "" && target.protocol != "" && target.vendorVolumeID != "" {
		return target, nil
	}

	vol, err := c.volumes.GetVolume(ctx, req.GetVolumeId())
	if err != nil {
		return publishTarget{}, err
	}
	if target.backend == "" {
		target.backend = vol.Backend
	}
	if target.vendorVolumeID == "" {
		target.vendorVolumeID = vol.VendorVolumeID
	}
	if target.protocol == "" {
		target.protocol = vol.Protocol
	}
	return target, nil
}

// requestTenant returns the tenant a CreateVolume request is made for. A
// tenant-scoped controller always uses its configured tenant and rejects a
// StorageClass that names a different one; otherwise the StorageClass
// "tenant" parameter is used. With neither, the request is refused rather than
// attributed to a guessed tenant.
func (c *ControllerServer) requestTenant(param string) (string, error) {
	if c.tenant == "" {
		if param == "" {
			return "", status.Error(codes.InvalidArgument,
				"no tenant for this volume: start the controller with --tenant or set the StorageClass parameter 'tenant'")
		}
		return param, nil
	}
	if param != "" && param != c.tenant {
		return "", status.Errorf(codes.InvalidArgument,
			"StorageClass parameter tenant=%q does not match this cluster's tenant %q", param, c.tenant)
	}
	return c.tenant, nil
}

// foreignVolume reports whether a tenant-scoped controller must refuse to act
// on vol because another tenant owns it. It logs each refusal.
func (c *ControllerServer) foreignVolume(vol *fulfillment.VolumeInfo) bool {
	if c.tenant == "" || vol.Tenant == c.tenant {
		return false
	}
	klog.Warningf("Refusing volume %s: owned by tenant %q, this controller serves tenant %q",
		vol.ID, vol.Tenant, c.tenant)
	return true
}

// vendorControllerClient resolves the vendor CSI controller endpoint for a
// backend and protocol (see vendorRoute) and returns a client connected to it.
// It returns a nil client (and nil error) when the route is the
// noAttachEndpoint sentinel, signalling that the caller should treat
// attach/detach as a no-op.
func (c *ControllerServer) vendorControllerClient(backend, protocol string) (csi.ControllerClient, error) {
	endpoint, err := vendorRoute(c.vendorControllers, backend, protocol)
	if err != nil {
		return nil, err
	}
	if endpoint == noAttachEndpoint {
		return nil, nil
	}
	conn, err := c.proxyMgr.GetConnection(endpoint)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable,
			"failed to connect to vendor CSI controller for backend %q protocol %q: %v", backend, protocol, err)
	}
	return csi.NewControllerClient(conn), nil
}

// ValidateVolumeCapabilities confirms volume existence and capabilities.
func (c *ControllerServer) ValidateVolumeCapabilities(ctx context.Context, req *csi.ValidateVolumeCapabilitiesRequest) (*csi.ValidateVolumeCapabilitiesResponse, error) {
	klog.Infof("ValidateVolumeCapabilities called: volumeId=%s", req.GetVolumeId())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}
	if len(req.GetVolumeCapabilities()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "volume capabilities are required")
	}

	vol, err := c.volumes.GetVolume(ctx, req.GetVolumeId())
	if err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			return nil, status.Errorf(codes.NotFound, "volume %q not found", req.GetVolumeId())
		}
		return nil, err
	}
	if c.foreignVolume(vol) {
		return nil, status.Errorf(codes.NotFound, "volume %q not found", req.GetVolumeId())
	}

	return &csi.ValidateVolumeCapabilitiesResponse{
		Confirmed: &csi.ValidateVolumeCapabilitiesResponse_Confirmed{
			VolumeCapabilities: req.GetVolumeCapabilities(),
		},
	}, nil
}

// ControllerGetCapabilities returns the capabilities supported by this controller.
func (c *ControllerServer) ControllerGetCapabilities(_ context.Context, _ *csi.ControllerGetCapabilitiesRequest) (*csi.ControllerGetCapabilitiesResponse, error) {
	klog.Infof("ControllerGetCapabilities called")
	return &csi.ControllerGetCapabilitiesResponse{
		Capabilities: []*csi.ControllerServiceCapability{
			{
				Type: &csi.ControllerServiceCapability_Rpc{
					Rpc: &csi.ControllerServiceCapability_RPC{
						Type: csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME,
					},
				},
			},
			{
				Type: &csi.ControllerServiceCapability_Rpc{
					Rpc: &csi.ControllerServiceCapability_RPC{
						Type: csi.ControllerServiceCapability_RPC_PUBLISH_UNPUBLISH_VOLUME,
					},
				},
			},
		},
	}, nil
}

func (c *ControllerServer) resolveExistingVolume(ctx context.Context, name, tenant, project string) (*fulfillment.VolumeInfo, error) {
	volumes, err := c.volumes.ListVolumes(ctx, fulfillment.ListVolumesParams{
		NameFilter:    name,
		TenantFilter:  &tenant,
		ProjectFilter: &project,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list volumes: %v", err)
	}
	for _, v := range volumes {
		if v != nil && v.Name == name {
			return v, nil
		}
	}
	return nil, status.Errorf(codes.AlreadyExists,
		"volume %q already exists with a different project", name)
}

func capacityCompatible(volBytes int64, cr *csi.CapacityRange) bool {
	if cr == nil {
		return true
	}
	if cr.GetRequiredBytes() > 0 && volBytes < cr.GetRequiredBytes() {
		return false
	}
	if cr.GetLimitBytes() > 0 && volBytes > cr.GetLimitBytes() {
		return false
	}
	return true
}

func preferredVolumeTopology(req *csi.CreateVolumeRequest) *fulfillment.VolumeTopology {
	requirements := req.GetAccessibilityRequirements()
	preferred := requirements.GetPreferred()
	if len(preferred) == 0 {
		return nil
	}

	segments := preferred[0].GetSegments()
	cloned := make(map[string]string, len(segments))
	maps.Copy(cloned, segments)
	return &fulfillment.VolumeTopology{Segments: cloned}
}

func volumeNodeFromTopology(topology *fulfillment.VolumeTopology) (string, bool) {
	if topology == nil {
		return "", false
	}
	node := topology.Segments[volumeNodeTopologyKey]
	return node, node != ""
}

func resolvedVolumeProvider(vol *fulfillment.VolumeInfo) string {
	if vol.Provider != "" {
		return vol.Provider
	}
	return vol.Backend
}

func (c *ControllerServer) pollVolumeUntilAvailable(ctx context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
	interval := c.pollInitialInterval
	for {
		vol, err := c.volumes.GetVolume(ctx, volumeID)
		if err != nil {
			klog.Errorf("Failed to get volume %s while waiting for provisioning: %v", volumeID, err)
			return nil, safeVolumeProvisioningError(err)
		}

		switch vol.State {
		case fulfillment.VolumeStateAvailable:
			return vol, nil
		case fulfillment.VolumeStateError:
			// Keep detailed provisioning diagnostics in the control plane; the
			// message may contain backend-specific information.
			klog.Errorf("Volume %s entered error state", volumeID)
			return nil, status.Error(codes.Internal, volumeProvisioningError)
		case fulfillment.VolumeStateCreating:
			// continue polling
		default:
			klog.Errorf("Volume %s entered unexpected state %s", volumeID, vol.State)
			return nil, status.Error(codes.Internal, volumeProvisioningError)
		}

		select {
		case <-ctx.Done():
			return nil, status.Errorf(codes.DeadlineExceeded,
				"timed out waiting for volume %s to become available", volumeID)
		case <-time.After(interval):
		}

		interval = min(interval*2, c.pollMaxInterval)
	}
}

// storageTierNotFoundReason is the ErrorInfo reason, in the "osac" domain, that
// fulfillment-service attaches to a Volume create naming a storage tier that
// does not exist (see storageTierNotFound in fulfillment-service's grpcserver
// package).
const storageTierNotFoundReason = "STORAGE_TIER_NOT_FOUND"

// isStorageTierNotFound reports whether a fulfillment error is NotFound
// because the requested storage tier does not exist.
func isStorageTierNotFound(st *status.Status) bool {
	if st.Code() != codes.NotFound {
		return false
	}
	for _, detail := range st.Details() {
		info, ok := detail.(*errdetails.ErrorInfo)
		if ok && info.GetReason() == storageTierNotFoundReason && info.GetDomain() == "osac" {
			return true
		}
	}
	return false
}

func safeVolumeProvisioningError(err error) error {
	code := codes.Internal
	if st, ok := status.FromError(err); ok && st.Code() != codes.OK {
		code = st.Code()
	}
	return status.Error(code, volumeProvisioningError)
}
