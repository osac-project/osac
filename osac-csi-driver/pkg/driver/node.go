package driver

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"k8s.io/klog/v2"

	"github.com/osac-project/osac/osac-csi-driver/pkg/proxy"
)

const (
	nodeNameEnv           = "NODE_NAME"
	lvmsNodeSocketEnv     = "OSAC_LVMS_NODE_SOCKET"
	defaultLVMSNodeSocket = "/run/topolvm/csi-topolvm.sock"

	backendContextKey        = "osac.backend"
	protocolContextKey       = "osac.protocol"
	vendorVolumeIDContextKey = "osac.volume-id"

	// defaultUnroutedUnmountRoot restricts local fallback unmounts during
	// NodeUnpublishVolume to Kubernetes pod volume directories.
	defaultUnroutedUnmountRoot = "/var/lib/kubelet/pods"
)

// mounter inspects and removes mounts on the node.
type mounter interface {
	IsMountPoint(path string) (bool, error)
	IsTmpfsMount(path string) (bool, error)
	Unmount(path string) error
}

// nodePublishHook runs backend- and protocol-specific checks before
// NodePublishVolume forwards to a vendor plugin and cleanup after a failed
// vendor publish.
type nodePublishHook interface {
	PrePublish(ctx context.Context, volumeID, targetPath string, volumeContext, publishContext map[string]string, m mounter) error
	OnPublishError(targetPath string, m mounter)
}

// NodeServer implements the CSI Node service.
// It routes node operations to the vendor CSI driver chosen by the backend
// and protocol in the volume context, and records that route so calls that
// carry no volume context can follow it.
type NodeServer struct {
	csi.UnimplementedNodeServer
	nodeID        string
	proxyMgr      *proxy.Manager
	vendorSockets map[string]string
	routes        nodeRouteStore
	mounter       mounter
	unmountRoot   string
	publishHooks  map[string]nodePublishHook
}

// NodeOption configures a NodeServer.
type NodeOption func(*NodeServer)

// WithRouteStore sets the store that keeps volume routes.
func WithRouteStore(s nodeRouteStore) NodeOption {
	return func(n *NodeServer) { n.routes = s }
}

// withMounter replaces the mounter used to inspect and clean up mounts.
func withMounter(m mounter) NodeOption {
	return func(n *NodeServer) { n.mounter = m }
}

// NewNodeServer creates a new CSI node server. Routes are kept in memory
// unless a store is set with WithRouteStore.
func NewNodeServer(nodeID string, proxyMgr *proxy.Manager, vendorSockets map[string]string, opts ...NodeOption) *NodeServer {
	n := &NodeServer{
		nodeID:        nodeID,
		proxyMgr:      proxyMgr,
		vendorSockets: normalizeVendorSockets(vendorSockets),
		routes:        newMemoryRouteStore(),
		mounter:       systemMounter{},
		unmountRoot:   defaultUnroutedUnmountRoot,
		publishHooks:  defaultNodePublishHooks(),
	}
	for _, opt := range opts {
		opt(n)
	}
	return n
}

// NodeStageVolume stages a volume at a staging path by proxying to the vendor CSI driver.
func (n *NodeServer) NodeStageVolume(ctx context.Context, req *csi.NodeStageVolumeRequest) (*csi.NodeStageVolumeResponse, error) {
	klog.Infof("NodeStageVolume called: volumeId=%s stagingPath=%s",
		req.GetVolumeId(), req.GetStagingTargetPath())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}
	if req.GetStagingTargetPath() == "" {
		return nil, status.Error(codes.InvalidArgument, "staging target path is required")
	}
	if req.GetVolumeCapability() == nil {
		return nil, status.Error(codes.InvalidArgument, "volume capability is required")
	}

	socketPath, route, err := n.routeFromContext(req.GetVolumeId(),
		routeContext(req.GetVolumeContext(), req.GetPublishContext()))
	if err != nil {
		return nil, err
	}

	vendorClient, err := n.vendorClient(socketPath)
	if err != nil {
		return nil, err
	}

	// Record the route before the vendor stages anything, so that unstage can
	// reach the vendor even when stage fails part way. A failed vendor stage
	// keeps the route for that reason.
	if err := n.ensureRoute(req.GetVolumeId(), route); err != nil {
		return nil, err
	}

	vendorReq := proto.Clone(req).(*csi.NodeStageVolumeRequest)
	vendorReq.VolumeId = route.VendorVolumeID
	vendorReq.PublishContext = withoutRouteKeys(req.GetPublishContext())
	resp, err := vendorClient.NodeStageVolume(ctx, vendorReq)
	if err != nil {
		if !isUnimplemented(err) {
			klog.Errorf("Vendor NodeStageVolume failed: %v", err)
			return nil, err
		}
		klog.Infof("Vendor does not implement NodeStageVolume, treating as no-op: volumeId=%s",
			req.GetVolumeId())
		resp = &csi.NodeStageVolumeResponse{}
	}

	klog.Infof("NodeStageVolume succeeded: volumeId=%s", req.GetVolumeId())
	return resp, nil
}

// NodeUnstageVolume unstages a volume by proxying to the vendor CSI driver.
func (n *NodeServer) NodeUnstageVolume(ctx context.Context, req *csi.NodeUnstageVolumeRequest) (*csi.NodeUnstageVolumeResponse, error) {
	klog.Infof("NodeUnstageVolume called: volumeId=%s stagingPath=%s",
		req.GetVolumeId(), req.GetStagingTargetPath())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}
	if req.GetStagingTargetPath() == "" {
		return nil, status.Error(codes.InvalidArgument, "staging target path is required")
	}

	socketPath, route, found, err := n.recordedRoute(req.GetVolumeId())
	if err != nil {
		return nil, err
	}
	if !found {
		klog.Infof("NodeUnstageVolume: no route recorded for volume %q, treating as no-op", req.GetVolumeId())
		return &csi.NodeUnstageVolumeResponse{}, nil
	}

	vendorClient, err := n.vendorClient(socketPath)
	if err != nil {
		return nil, err
	}
	vendorReq := proto.Clone(req).(*csi.NodeUnstageVolumeRequest)
	vendorReq.VolumeId = route.VendorVolumeID
	resp, err := vendorClient.NodeUnstageVolume(ctx, vendorReq)
	if err != nil {
		if !isUnimplemented(err) {
			// Keep the route so that kubelet's retry can still reach the vendor.
			klog.Errorf("Vendor NodeUnstageVolume failed: %v", err)
			return nil, err
		}
		klog.Infof("Vendor does not implement NodeUnstageVolume, treating as no-op: volumeId=%s",
			req.GetVolumeId())
		resp = &csi.NodeUnstageVolumeResponse{}
	}

	if err := n.routes.Delete(req.GetVolumeId()); err != nil {
		return nil, status.Errorf(codes.Internal, "removing route for volume %q: %v", req.GetVolumeId(), err)
	}
	klog.Infof("NodeUnstageVolume succeeded: volumeId=%s", req.GetVolumeId())
	return resp, nil
}

// NodePublishVolume publishes a volume at a target path by proxying to the vendor CSI driver.
func (n *NodeServer) NodePublishVolume(ctx context.Context, req *csi.NodePublishVolumeRequest) (*csi.NodePublishVolumeResponse, error) {
	klog.Infof("NodePublishVolume called: volumeId=%s targetPath=%s",
		req.GetVolumeId(), req.GetTargetPath())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}
	if req.GetTargetPath() == "" {
		return nil, status.Error(codes.InvalidArgument, "target path is required")
	}
	if req.GetVolumeCapability() == nil {
		return nil, status.Error(codes.InvalidArgument, "volume capability is required")
	}

	socketPath, route, err := n.routeFromContext(req.GetVolumeId(),
		routeContext(req.GetVolumeContext(), req.GetPublishContext()))
	if err != nil {
		return nil, err
	}
	publishContext := withoutRouteKeys(req.GetPublishContext())
	hook := n.publishHooks[route.Backend+"/"+route.Protocol]
	if hook != nil {
		if err := hook.PrePublish(ctx, req.GetVolumeId(), req.GetTargetPath(), req.GetVolumeContext(), publishContext, n.mounter); err != nil {
			return nil, err
		}
	}

	vendorClient, err := n.vendorClient(socketPath)
	if err != nil {
		return nil, err
	}

	// Record the route before the vendor mounts anything, so that unpublish
	// can always reach the vendor for a target it has mounted.
	if err := n.ensureRoute(req.GetVolumeId(), route); err != nil {
		return nil, err
	}

	vendorReq := proto.Clone(req).(*csi.NodePublishVolumeRequest)
	vendorReq.VolumeId = route.VendorVolumeID
	vendorReq.PublishContext = publishContext
	resp, err := vendorClient.NodePublishVolume(ctx, vendorReq)
	if err != nil {
		klog.Errorf("Vendor NodePublishVolume failed: %v", err)
		if hook != nil {
			if cleanTarget, pathErr := validateUnmountPath(req.GetTargetPath(), n.unmountRoot); pathErr != nil {
				klog.Warningf("Skipping post-publish error cleanup for %q: %v", req.GetTargetPath(), pathErr)
			} else {
				hook.OnPublishError(cleanTarget, n.mounter)
			}
		}
		return nil, err
	}

	klog.Infof("NodePublishVolume succeeded: volumeId=%s", req.GetVolumeId())
	return resp, nil
}

// NodeUnpublishVolume unpublishes a volume by proxying to the vendor CSI driver.
// The route is kept: NodeUnstageVolume follows and removes it.
func (n *NodeServer) NodeUnpublishVolume(ctx context.Context, req *csi.NodeUnpublishVolumeRequest) (*csi.NodeUnpublishVolumeResponse, error) {
	klog.Infof("NodeUnpublishVolume called: volumeId=%s targetPath=%s",
		req.GetVolumeId(), req.GetTargetPath())

	if req.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "volume ID is required")
	}
	if req.GetTargetPath() == "" {
		return nil, status.Error(codes.InvalidArgument, "target path is required")
	}

	socketPath, route, found, err := n.recordedRoute(req.GetVolumeId())
	if err != nil {
		return nil, err
	}
	if !found {
		if err := n.unmountUnroutedTarget(req.GetVolumeId(), req.GetTargetPath()); err != nil {
			return nil, err
		}
		return &csi.NodeUnpublishVolumeResponse{}, nil
	}

	vendorClient, err := n.vendorClient(socketPath)
	if err != nil {
		return nil, err
	}
	vendorReq := proto.Clone(req).(*csi.NodeUnpublishVolumeRequest)
	vendorReq.VolumeId = route.VendorVolumeID
	resp, err := vendorClient.NodeUnpublishVolume(ctx, vendorReq)
	if err != nil {
		klog.Errorf("Vendor NodeUnpublishVolume failed: %v", err)
		return nil, err
	}

	klog.Infof("NodeUnpublishVolume succeeded: volumeId=%s", req.GetVolumeId())
	return resp, nil
}

// maxUnroutedUnmounts bounds the mounts removed from one target, which can
// hold a vendor placeholder tmpfs under the volume mount.
const maxUnroutedUnmounts = 4

// unmountUnroutedTarget unmounts a target whose volume has no recorded route,
// such as one published before routes were kept on disk. Kubelet leaves a
// target that is still mounted after a successful unpublish, so the mount
// would otherwise outlive the pod.
func (n *NodeServer) unmountUnroutedTarget(volumeID, targetPath string) error {
	// The mount check and the unmount must act on the same path, so refuse a
	// relative path or one with ".." parts rather than resolve it.
	if !filepath.IsAbs(targetPath) || slices.Contains(strings.Split(targetPath, "/"), "..") {
		return status.Errorf(codes.InvalidArgument,
			"target path %q for volume %q must be absolute and contain no \"..\"", targetPath, volumeID)
	}
	targetPath = filepath.Clean(targetPath)
	for i := 0; ; i++ {
		mounted, err := n.mounter.IsMountPoint(targetPath)
		if err != nil {
			return status.Errorf(codes.Internal,
				"checking whether %s is mounted for volume %q: %v", targetPath, volumeID, err)
		}
		if !mounted {
			if i == 0 {
				klog.Infof("NodeUnpublishVolume: no route recorded for volume %q and %s is not mounted, treating as no-op",
					volumeID, targetPath)
			}
			return nil
		}
		if !isPathUnderRoot(targetPath, n.unmountRoot) {
			return status.Errorf(codes.InvalidArgument,
				"target path %q for volume %q is outside allowed unmount root %q",
				targetPath, volumeID, n.unmountRoot)
		}
		if i == maxUnroutedUnmounts {
			return status.Errorf(codes.Internal,
				"%s is still mounted after %d unmounts for volume %q", targetPath, i, volumeID)
		}
		klog.Warningf("NodeUnpublishVolume: no route recorded for volume %q, unmounting %s locally",
			volumeID, targetPath)
		if err := n.mounter.Unmount(targetPath); err != nil {
			return status.Errorf(codes.Internal,
				"unmounting %s for volume %q with no recorded route: %v", targetPath, volumeID, err)
		}
	}
}

// validateUnmountPath verifies that targetPath is absolute, contains no ".."
// segments, and cleans to a path strictly beneath root.
func validateUnmountPath(targetPath, root string) (string, error) {
	if !filepath.IsAbs(targetPath) || slices.Contains(strings.Split(targetPath, "/"), "..") {
		return "", status.Errorf(codes.InvalidArgument,
			"target path %q must be absolute and contain no \"..\"", targetPath)
	}
	cleanTarget := filepath.Clean(targetPath)
	if !isPathUnderRoot(cleanTarget, root) {
		return "", status.Errorf(codes.InvalidArgument,
			"target path %q is outside allowed unmount root %q", cleanTarget, root)
	}
	return cleanTarget, nil
}

// isPathUnderRoot reports whether cleanAbsPath is strictly beneath root.
func isPathUnderRoot(cleanAbsPath, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), cleanAbsPath)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// NodeGetCapabilities returns the capabilities supported by this node plugin.
func (n *NodeServer) NodeGetCapabilities(_ context.Context, _ *csi.NodeGetCapabilitiesRequest) (*csi.NodeGetCapabilitiesResponse, error) {
	klog.Infof("NodeGetCapabilities called")
	return &csi.NodeGetCapabilitiesResponse{
		Capabilities: []*csi.NodeServiceCapability{
			{
				Type: &csi.NodeServiceCapability_Rpc{
					Rpc: &csi.NodeServiceCapability_RPC{
						Type: csi.NodeServiceCapability_RPC_STAGE_UNSTAGE_VOLUME,
					},
				},
			},
		},
	}, nil
}

// NodeGetInfo returns information about this node.
func (n *NodeServer) NodeGetInfo(_ context.Context, _ *csi.NodeGetInfoRequest) (*csi.NodeGetInfoResponse, error) {
	nodeName := strings.TrimSpace(os.Getenv(nodeNameEnv))
	if nodeName == "" {
		return nil, status.Errorf(codes.FailedPrecondition,
			"%s environment variable is required", nodeNameEnv)
	}

	klog.Infof("NodeGetInfo called: nodeId=%s", nodeName)
	return &csi.NodeGetInfoResponse{
		NodeId: nodeName,
		AccessibleTopology: &csi.Topology{
			Segments: map[string]string{volumeNodeTopologyKey: nodeName},
		},
	}, nil
}

func normalizeVendorSockets(vendorSockets map[string]string) map[string]string {
	normalized := make(map[string]string, len(vendorSockets)+1)
	keys := make([]string, 0, len(vendorSockets))
	for key := range vendorSockets {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, rawKey := range keys {
		socketPath := vendorSockets[rawKey]
		key := rawKey
		if backend, protocol, ok := strings.Cut(rawKey, "/"); ok {
			key = backend + "/" + strings.ToLower(protocol)
		}
		if prev, exists := normalized[key]; exists && prev != socketPath {
			klog.Warningf("Duplicate vendor socket key %q (from %q) overrides previous value", key, rawKey)
		}
		normalized[key] = socketPath
	}

	lvmsSocket := strings.TrimSpace(os.Getenv(lvmsNodeSocketEnv))
	if lvmsSocket == "" {
		lvmsSocket = normalized[lvmsProvider]
	}
	if lvmsSocket == "" {
		lvmsSocket = defaultLVMSNodeSocket
	}
	normalized[lvmsProvider] = lvmsSocket
	return normalized
}

// NodeGetVolumeStats proxies the call to the vendor CSI driver for the given volume.
func (n *NodeServer) NodeGetVolumeStats(ctx context.Context, req *csi.NodeGetVolumeStatsRequest) (*csi.NodeGetVolumeStatsResponse, error) {
	klog.Infof("NodeGetVolumeStats called: volumeId=%s volumePath=%s",
		req.GetVolumeId(), req.GetVolumePath())

	socketPath, route, found, err := n.recordedRoute(req.GetVolumeId())
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, status.Errorf(codes.FailedPrecondition,
			"no route recorded for volume %q", req.GetVolumeId())
	}

	vendorClient, err := n.vendorClient(socketPath)
	if err != nil {
		return nil, err
	}
	vendorReq := proto.Clone(req).(*csi.NodeGetVolumeStatsRequest)
	vendorReq.VolumeId = route.VendorVolumeID
	return vendorClient.NodeGetVolumeStats(ctx, vendorReq)
}

func (n *NodeServer) vendorClient(socketPath string) (csi.NodeClient, error) {
	vendorConn, err := n.proxyMgr.GetConnection(socketPath)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable,
			"failed to connect to vendor CSI driver: %v", err)
	}
	return csi.NewNodeClient(vendorConn), nil
}

// resolveVendorSocket returns the vendor socket for the backend and protocol
// in a volume context.
func (n *NodeServer) resolveVendorSocket(volumeContext map[string]string) (string, error) {
	return vendorRoute(n.vendorSockets, volumeContext[backendContextKey], volumeContext[protocolContextKey])
}

// routeFromContext resolves the vendor socket and the route to record for a
// volume from its volume context.
func (n *NodeServer) routeFromContext(volumeID string, volumeContext map[string]string) (string, nodeRoute, error) {
	socketPath, err := n.resolveVendorSocket(volumeContext)
	if err != nil {
		return "", nodeRoute{}, err
	}
	return socketPath, nodeRoute{
		Version:        nodeRouteVersion,
		Backend:        volumeContext[backendContextKey],
		Protocol:       strings.ToLower(volumeContext[protocolContextKey]),
		VendorVolumeID: resolveVendorVolumeID(volumeID, volumeContext),
	}, nil
}

// routeKeys are the volume context keys that route a volume to a vendor
// plugin. ControllerPublishVolume returns in the publish context those whose
// resolved value the volume context lacks or contradicts.
var routeKeys = []string{backendContextKey, protocolContextKey, vendorVolumeIDContextKey}

// routeContext returns the volume context with each route key the publish
// context carries taken from there, even an empty one, so the node routes as
// attach did. Other keys come from the volume context.
func routeContext(volumeContext, publishContext map[string]string) map[string]string {
	merged := maps.Clone(volumeContext)
	if merged == nil {
		merged = map[string]string{}
	}
	for _, key := range routeKeys {
		if value, ok := publishContext[key]; ok {
			merged[key] = value
		}
	}
	if value, ok := publishContext[vendorVolumeIDContextKey]; ok {
		// resolveVendorVolumeID reads the topolvm alias first.
		merged[topolvmVolumeIDContextKey] = value
	}
	return merged
}

// withoutRouteKeys returns the publish context without the route keys, for
// the vendor plugin. The VAST NFS node plugin, for one, reads its mount
// details from a non-empty publish context and looks them up itself only
// when the publish context is empty.
func withoutRouteKeys(publishContext map[string]string) map[string]string {
	if publishContext == nil {
		return nil
	}
	vendorContext := maps.Clone(publishContext)
	for _, key := range routeKeys {
		delete(vendorContext, key)
	}
	if len(vendorContext) == 0 {
		return nil
	}
	return vendorContext
}

// recordedRoute loads the route recorded for a volume and resolves its
// vendor socket. found is false when no route is recorded.
func (n *NodeServer) recordedRoute(volumeID string) (socketPath string, route nodeRoute, found bool, err error) {
	route, found, err = n.routes.Load(volumeID)
	if err != nil {
		return "", nodeRoute{}, false, status.Errorf(codes.Internal,
			"loading route for volume %q: %v", volumeID, err)
	}
	if !found {
		return "", nodeRoute{}, false, nil
	}
	socketPath, err = vendorRoute(n.vendorSockets, route.Backend, route.Protocol)
	if err != nil {
		return "", nodeRoute{}, false, err
	}
	return socketPath, route, true, nil
}

// ensureRoute records a route unless the store already holds the same one. A
// route that cannot be loaded is replaced. A save failure is returned as
// Internal so that kubelet retries; vendor stage and publish are idempotent.
func (n *NodeServer) ensureRoute(volumeID string, route nodeRoute) error {
	if stored, found, err := n.routes.Load(volumeID); err == nil && found && stored == route {
		return nil
	}
	if err := n.routes.Save(volumeID, route); err != nil {
		return status.Errorf(codes.Internal, "recording route for volume %q: %v", volumeID, err)
	}
	return nil
}

// resolveVendorVolumeID returns the vendor's volume ID from the volume
// context, falling back to the CSI volume ID when none is recorded.
func resolveVendorVolumeID(volumeID string, volumeContext map[string]string) string {
	if vendorVolumeID := strings.TrimSpace(volumeContext[topolvmVolumeIDContextKey]); vendorVolumeID != "" {
		return vendorVolumeID
	}
	if vendorVolumeID := strings.TrimSpace(volumeContext[vendorVolumeIDContextKey]); vendorVolumeID != "" {
		return vendorVolumeID
	}
	return volumeID
}

func isUnimplemented(err error) bool {
	st, ok := status.FromError(err)
	return ok && (st.Code() == codes.Unimplemented ||
		strings.Contains(st.Message(), "not implemented"))
}
