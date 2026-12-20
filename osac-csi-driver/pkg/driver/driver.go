// Package driver implements the OSAC CSI meta-driver gRPC services.
package driver

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"k8s.io/klog/v2"

	"github.com/osac-project/osac/osac-csi-driver/pkg/fulfillment"
	"github.com/osac-project/osac/osac-csi-driver/pkg/proxy"
)

// Driver is the OSAC CSI meta-driver that proxies CSI calls to vendor CSI drivers.
type Driver struct {
	name     string
	version  string
	nodeID   string
	endpoint string
	srv      *grpc.Server

	identity   csi.IdentityServer
	controller csi.ControllerServer
	node       csi.NodeServer
	proxyMgr   *proxy.Manager
}

type driverOptions struct {
	nodeStateDir string
	nodeOnly     bool
	tenant       string
}

// DriverOption configures a Driver.
type DriverOption func(*driverOptions)

// WithNodeStateDir keeps node volume routes as files under dir, which must
// exist, so that they survive a restart. Without it routes are kept in
// memory.
func WithNodeStateDir(dir string) DriverOption {
	return func(o *driverOptions) { o.nodeStateDir = dir }
}

// WithNodeOnly serves only the Identity and Node services. The volume client
// is not used and may be nil.
func WithNodeOnly() DriverOption {
	return func(o *driverOptions) { o.nodeOnly = true }
}

// WithControllerTenant restricts the controller service to one tenant (see
// WithTenant). It has no effect in node-only mode.
func WithControllerTenant(tenant string) DriverOption {
	return func(o *driverOptions) { o.tenant = tenant }
}

// NewDriver creates a new OSAC CSI driver instance. vendorSockets maps a
// provider to the vendor node CSI socket (used by the node plugin), and
// vendorControllers maps a provider to the vendor CSI controller endpoint
// (used by the controller plugin for publish/unpublish). Keys of both maps
// follow vendorRoute.
func NewDriver(name, version, endpoint, nodeID, clusterID string, vc fulfillment.VolumeClient,
	vendorSockets, vendorControllers map[string]string, opts ...DriverOption) (*Driver, error) {
	var o driverOptions
	for _, opt := range opts {
		opt(&o)
	}

	if name == "" {
		return nil, fmt.Errorf("driver name is required")
	}
	if nodeID == "" {
		return nil, fmt.Errorf("node ID is required")
	}
	if vc == nil && !o.nodeOnly {
		return nil, fmt.Errorf("volume client is required")
	}

	// clusterID is optional — the fulfillment service may identify the
	// cluster from connection credentials or a mounted ConfigMap.

	vendorSockets = normalizeVendorSockets(vendorSockets)
	proxyMgr := proxy.NewManager(vendorSockets)

	routes := newMemoryRouteStore()
	if o.nodeStateDir != "" {
		routes = newFileRouteStore(o.nodeStateDir)
	}

	identity := NewIdentityServer(name, version)
	identity.nodeOnly = o.nodeOnly

	d := &Driver{
		name:     name,
		version:  version,
		nodeID:   nodeID,
		endpoint: endpoint,
		identity: identity,
		node:     NewNodeServer(nodeID, proxyMgr, vendorSockets, WithRouteStore(routes)),
		proxyMgr: proxyMgr,
	}
	if !o.nodeOnly {
		d.controller = NewControllerServer(vc, proxyMgr, vendorControllers, clusterID, WithTenant(o.tenant))
	}
	return d, nil
}

// Run starts the gRPC server and listens for CSI requests.
// It blocks until a SIGTERM or SIGINT is received.
func (d *Driver) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return d.RunWithContext(ctx)
}

// RunWithContext starts the gRPC server and blocks until the context is cancelled.
func (d *Driver) RunWithContext(ctx context.Context) error {
	u, err := url.Parse(d.endpoint)
	if err != nil {
		return fmt.Errorf("parsing endpoint URL %q: %w", d.endpoint, err)
	}

	if u.Scheme != "unix" {
		return fmt.Errorf("only unix:// endpoints are supported, got %q", u.Scheme)
	}

	socketPath := u.Path

	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing old socket file %q: %w", socketPath, err)
	}

	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listening on %q: %w", socketPath, err)
	}

	if err := os.Chmod(socketPath, 0666); err != nil {
		_ = listener.Close()
		return fmt.Errorf("setting socket permissions on %q: %w", socketPath, err)
	}

	klog.Infof("OSAC CSI driver %q starting on %s", d.name, d.endpoint)

	d.srv = grpc.NewServer(
		grpc.UnaryInterceptor(loggingInterceptor),
	)

	csi.RegisterIdentityServer(d.srv, d.identity)
	if d.controller != nil {
		csi.RegisterControllerServer(d.srv, d.controller)
	}
	csi.RegisterNodeServer(d.srv, d.node)

	go func() {
		<-ctx.Done()
		klog.Infof("Context cancelled, stopping gracefully...")
		d.Stop()
	}()

	klog.Infof("OSAC CSI driver serving on %s", socketPath)
	if err := d.srv.Serve(listener); err != nil {
		return fmt.Errorf("serving gRPC: %w", err)
	}

	return nil
}

// Stop gracefully stops the gRPC server and closes cached vendor connections.
func (d *Driver) Stop() {
	if d.srv != nil {
		klog.Infof("Stopping OSAC CSI driver...")
		d.srv.GracefulStop()
	}
	if d.proxyMgr != nil {
		if err := d.proxyMgr.Close(); err != nil {
			klog.Warningf("error closing vendor proxy connections: %v", err)
		}
	}
}

func loggingInterceptor(
	ctx context.Context,
	req interface{},
	info *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler,
) (interface{}, error) {
	klog.Infof("gRPC call: %s", info.FullMethod)
	resp, err := handler(ctx, req)
	if err != nil {
		klog.Errorf("gRPC call %s failed: %v", info.FullMethod, err)
	} else {
		klog.Infof("gRPC call %s succeeded", info.FullMethod)
	}
	return resp, err
}
