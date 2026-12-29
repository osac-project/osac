package driver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
)

func TestNewDriverNodeOnlyAcceptsNilVolumeClient(t *testing.T) {
	d, err := NewDriver("csi.osac.openshift.io", "test", "unix:///unused.sock", "node-1", "",
		nil, nil, nil, WithNodeOnly())
	if err != nil {
		t.Fatalf("NewDriver in node-only mode: %v", err)
	}
	if d == nil {
		t.Fatal("expected a driver")
	}
}

func TestNewDriverRequiresVolumeClientWithoutNodeOnly(t *testing.T) {
	if _, err := NewDriver("csi.osac.openshift.io", "test", "unix:///unused.sock", "node-1", "",
		nil, nil, nil); err == nil {
		t.Fatal("expected an error for a nil volume client")
	}
}

func TestNewDriverValidationAndNodeStateDir(t *testing.T) {
	if _, err := NewDriver("", "test", "unix:///unused.sock", "node-1", "", nil, nil, nil, WithNodeOnly()); err == nil {
		t.Error("expected an error for an empty driver name")
	}
	if _, err := NewDriver("csi.osac.openshift.io", "test", "unix:///unused.sock", "", "", nil, nil, nil, WithNodeOnly()); err == nil {
		t.Error("expected an error for an empty node ID")
	}

	dir := t.TempDir()
	d, err := NewDriver("csi.osac.openshift.io", "test", "unix:///unused.sock", "node-1", "",
		nil, nil, nil, WithNodeOnly(), WithNodeStateDir(dir))
	if err != nil {
		t.Fatalf("NewDriver with WithNodeStateDir: %v", err)
	}
	ns, ok := d.node.(*NodeServer)
	if !ok {
		t.Fatalf("d.node has type %T, want *NodeServer", d.node)
	}
	fs, ok := ns.routes.(*fileRouteStore)
	if !ok {
		t.Fatalf("ns.routes has type %T, want *fileRouteStore", ns.routes)
	}
	if fs.dir != dir {
		t.Errorf("fileRouteStore.dir = %q, want %q", fs.dir, dir)
	}
}

func TestNewDriverPassesTenantToController(t *testing.T) {
	vc := &mockVolumeClient{}
	for name, tc := range map[string]struct {
		opts []DriverOption
		want string
	}{
		"tenant configured": {[]DriverOption{WithControllerTenant("acme")}, "acme"},
		"no tenant":         {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := NewDriver("csi.osac.openshift.io", "test", "unix:///unused.sock", "node-1", "",
				vc, nil, nil, tc.opts...)
			if err != nil {
				t.Fatalf("NewDriver: %v", err)
			}
			cs, ok := d.controller.(*ControllerServer)
			if !ok {
				t.Fatalf("controller is %T, want *ControllerServer", d.controller)
			}
			if cs.tenant != tc.want {
				t.Errorf("controller tenant = %q, want %q", cs.tenant, tc.want)
			}
		})
	}
}

func TestNodeOnlyDriverServesNoController(t *testing.T) {
	// Unix socket paths are length-limited, so keep the directory short.
	dir, err := os.MkdirTemp("", "osac-csi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("removing %s: %v", dir, err)
		}
	})
	socketPath := filepath.Join(dir, "csi.sock")

	d, err := NewDriver("csi.osac.openshift.io", "test", "unix://"+socketPath, "node-1", "",
		nil, nil, nil, WithNodeOnly())
	if err != nil {
		t.Fatalf("NewDriver in node-only mode: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- d.RunWithContext(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-runErr:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("driver stopped with an error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("driver did not stop after its context was cancelled")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(socketPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("driver socket did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}

	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("closing client connection: %v", err)
		}
	}()

	_, err = csi.NewControllerClient(conn).ControllerGetCapabilities(ctx, &csi.ControllerGetCapabilitiesRequest{})
	assertGRPCCode(t, err, codes.Unimplemented)

	if _, err := csi.NewNodeClient(conn).NodeGetCapabilities(ctx, &csi.NodeGetCapabilitiesRequest{}); err != nil {
		t.Errorf("node service not served: %v", err)
	}

	resp, err := csi.NewIdentityClient(conn).GetPluginCapabilities(ctx, &csi.GetPluginCapabilitiesRequest{})
	if err != nil {
		t.Fatalf("GetPluginCapabilities: %v", err)
	}
	for _, capability := range resp.GetCapabilities() {
		if capability.GetService().GetType() == csi.PluginCapability_Service_CONTROLLER_SERVICE {
			t.Error("node-only driver advertises CONTROLLER_SERVICE")
		}
	}
}
