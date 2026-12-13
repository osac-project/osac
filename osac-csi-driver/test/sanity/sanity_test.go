package sanity_test

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kubernetes-csi/csi-test/v5/pkg/sanity"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"

	"github.com/osac-project/osac/osac-csi-driver/pkg/driver"
	"github.com/osac-project/osac/osac-csi-driver/pkg/fulfillment"
)

// metaDriverSkips lists CSI sanity tests that don't apply to the OSAC
// controller. Publish/unpublish are proxied to the fake vendor controller, a
// permissive test double that accepts any volume and node id (volume creation
// is decoupled from attach in stub mode), so it does not reproduce the
// volume/node existence failures these tests expect.
var metaDriverSkips = []string{
	"ControllerPublishVolume.*should fail when the volume does not exist",
	"ControllerPublishVolume.*should fail when the node does not exist",
}

const nodeID = "test-node-1"

// sanityRoute is one driver configuration the sanity suite runs against.
type sanityRoute struct {
	name     string
	backend  string
	protocol string
	// vendorControllers builds the controller map from the fake vendor's
	// socket and an endpoint nothing listens on. A publish or unpublish that
	// reaches the unserved endpoint fails, so a route that names it must never
	// be chosen.
	vendorControllers func(vendor, unserved string) map[string]string
}

var sanityRoutes = []sanityRoute{
	{
		name: "bare backend key", backend: "fake", protocol: "nfs",
		vendorControllers: func(vendor, _ string) map[string]string {
			return map[string]string{"fake": vendor}
		},
	},
	{
		// The chart default: VAST NFS needs no controller attach.
		name: "vast/nfs=none", backend: "vast", protocol: "nfs",
		vendorControllers: func(_, unserved string) map[string]string {
			return map[string]string{"vast": unserved, "vast/nfs": "none"}
		},
	},
	{
		name: "protocol-specific block key", backend: "vast", protocol: "block",
		vendorControllers: func(vendor, unserved string) map[string]string {
			return map[string]string{"vast": unserved, "vast/block": vendor}
		},
	},
}

func TestSanity(t *testing.T) {
	if f := flag.Lookup("ginkgo.skip"); f != nil {
		existing := f.Value.String()
		skip := strings.Join(metaDriverSkips, "|")
		if existing != "" {
			skip = existing + "|" + skip
		}
		_ = f.Value.Set(skip)
	}

	tmpDir := t.TempDir()
	t.Setenv("NODE_NAME", nodeID)

	vendorSocket := filepath.Join(tmpDir, "vendor.sock")
	vendorSrv, _, err := startFakeVendor(vendorSocket, nodeID)
	if err != nil {
		t.Fatalf("starting fake vendor: %v", err)
	}
	defer vendorSrv.GracefulStop()

	secretsFile, err := filepath.Abs(filepath.Join("testdata", "secrets.yaml"))
	if err != nil {
		t.Fatalf("resolving secrets path: %v", err)
	}
	if _, err := os.Stat(secretsFile); err != nil {
		t.Fatalf("secrets file not found: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var contexts []*sanity.TestContext
	for i, route := range sanityRoutes {
		// Unix socket paths are length-limited, so keep the directory short.
		dir := filepath.Join(tmpDir, string(rune('a'+i)))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("creating directory for route %q: %v", route.name, err)
		}
		config := startDriver(ctx, t, dir, route, vendorSocket)
		config.SecretsFile = secretsFile
		ginkgo.Describe(route.name, func() {
			contexts = append(contexts, sanity.GinkgoTest(config))
		})
	}

	gomega.RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "CSI Driver Test Suite")
	for _, sc := range contexts {
		sc.Finalize()
	}
}

// startDriver runs an OSAC CSI driver for route with its sockets and state
// under dir, and returns the sanity configuration that targets it.
func startDriver(
	ctx context.Context, t *testing.T, dir string, route sanityRoute, vendorSocket string,
) *sanity.TestConfig {
	t.Helper()

	driverSocket := filepath.Join(dir, "driver.sock")
	routesDir := filepath.Join(dir, "routes")
	if err := os.Mkdir(routesDir, 0o700); err != nil {
		t.Fatalf("creating routes directory: %v", err)
	}

	// The node plugin routes on backend and protocol. The controller proxies
	// publish/unpublish to the same fake vendor, which serves the CSI
	// controller service on its socket alongside the node service.
	d, err := driver.NewDriver(
		"csi.osac.openshift.io",
		"0.0.1-test",
		"unix://"+driverSocket,
		nodeID,
		"test-cluster",
		fulfillment.NewVolumeStub(route.backend, route.protocol),
		map[string]string{route.backend + "/" + route.protocol: vendorSocket},
		route.vendorControllers(vendorSocket, filepath.Join(dir, "unserved.sock")),
		driver.WithNodeStateDir(routesDir),
	)
	if err != nil {
		t.Fatalf("creating driver for route %q: %v", route.name, err)
	}

	go func() {
		if err := d.RunWithContext(ctx); err != nil && ctx.Err() == nil {
			t.Errorf("driver for route %q exited with error: %v", route.name, err)
		}
	}()

	config := sanity.NewTestConfig()
	config.Address = driverSocket
	config.TestVolumeParameters = map[string]string{
		"osac.tier": "default",
		"tenant":    "test-tenant",
	}
	config.TargetPath = filepath.Join(dir, "target")
	config.StagingPath = filepath.Join(dir, "staging")
	return &config
}
