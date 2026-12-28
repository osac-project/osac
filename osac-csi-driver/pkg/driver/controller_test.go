package driver

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"

	"github.com/osac-project/osac/osac-csi-driver/pkg/fulfillment"
	"github.com/osac-project/osac/osac-csi-driver/pkg/proxy"
)

// --- mocks ---

type mockVolumeClient struct {
	createVolumeFn func(ctx context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error)
	getVolumeFn    func(ctx context.Context, volumeID string) (*fulfillment.VolumeInfo, error)
	listVolumesFn  func(ctx context.Context, params fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error)
	deleteVolumeFn func(ctx context.Context, volumeID string) error
}

func (m *mockVolumeClient) CreateVolume(ctx context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
	return m.createVolumeFn(ctx, params)
}

func (m *mockVolumeClient) GetVolume(ctx context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
	return m.getVolumeFn(ctx, volumeID)
}

func (m *mockVolumeClient) ListVolumes(ctx context.Context, params fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
	return m.listVolumesFn(ctx, params)
}

func (m *mockVolumeClient) DeleteVolume(ctx context.Context, volumeID string) error {
	return m.deleteVolumeFn(ctx, volumeID)
}

// fakeVendorController is an in-process CSI controller used to exercise the
// controller-side vendor proxy. It records the requests it receives and can be
// configured to return a specific response or error.
type fakeVendorController struct {
	csi.UnimplementedControllerServer

	mu            sync.Mutex
	publishReqs   []*csi.ControllerPublishVolumeRequest
	unpublishReqs []*csi.ControllerUnpublishVolumeRequest

	publishResp  *csi.ControllerPublishVolumeResponse
	publishErr   error
	unpublishErr error
}

func (f *fakeVendorController) ControllerPublishVolume(_ context.Context, req *csi.ControllerPublishVolumeRequest) (*csi.ControllerPublishVolumeResponse, error) {
	f.mu.Lock()
	f.publishReqs = append(f.publishReqs, req)
	resp, err := f.publishResp, f.publishErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if resp != nil {
		return resp, nil
	}
	return &csi.ControllerPublishVolumeResponse{}, nil
}

func (f *fakeVendorController) ControllerUnpublishVolume(_ context.Context, req *csi.ControllerUnpublishVolumeRequest) (*csi.ControllerUnpublishVolumeResponse, error) {
	f.mu.Lock()
	f.unpublishReqs = append(f.unpublishReqs, req)
	err := f.unpublishErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &csi.ControllerUnpublishVolumeResponse{}, nil
}

func (f *fakeVendorController) lastPublish() *csi.ControllerPublishVolumeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.publishReqs) == 0 {
		return nil
	}
	return f.publishReqs[len(f.publishReqs)-1]
}

func (f *fakeVendorController) lastUnpublish() *csi.ControllerUnpublishVolumeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.unpublishReqs) == 0 {
		return nil
	}
	return f.unpublishReqs[len(f.unpublishReqs)-1]
}

// startFakeVendorController serves the given controller on a unix socket and
// returns the socket path. The server is stopped when the test finishes.
func startFakeVendorController(t *testing.T, vendor csi.ControllerServer) string {
	t.Helper()
	socketPath := filepath.Join(t.TempDir(), "vendor.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listening on vendor socket: %v", err)
	}
	srv := grpc.NewServer()
	csi.RegisterControllerServer(srv, vendor)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(srv.Stop)
	return socketPath
}

// --- helpers ---

func newTestController(vc fulfillment.VolumeClient) *ControllerServer {
	return newTestControllerWithVendor(vc, nil)
}

func newTestControllerWithVendor(vc fulfillment.VolumeClient, vendorControllers map[string]string) *ControllerServer {
	cs := NewControllerServer(vc, proxy.NewManager(nil), vendorControllers, "test-cluster")
	cs.pollInitialInterval = 1 * time.Millisecond
	cs.pollMaxInterval = 5 * time.Millisecond
	return cs
}

func singleCap() *csi.VolumeCapability {
	return defaultCaps()[0]
}

func defaultCaps() []*csi.VolumeCapability {
	return []*csi.VolumeCapability{
		{
			AccessType: &csi.VolumeCapability_Mount{
				Mount: &csi.VolumeCapability_MountVolume{},
			},
			AccessMode: &csi.VolumeCapability_AccessMode{
				Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
			},
		},
	}
}

func availableVolume(id, name string) *fulfillment.VolumeInfo {
	return &fulfillment.VolumeInfo{
		ID:             id,
		Name:           name,
		State:          fulfillment.VolumeStateAvailable,
		Backend:        "test-backend",
		VendorVolumeID: "vendor-" + id,
		Protocol:       "nfs",
		CapacityBytes:  1024,
		OwnerClusterID: "test-cluster",
	}
}

func assertCode(t *testing.T, err error, expected codes.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %v, got nil", expected)
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %v", err)
	}
	if st.Code() != expected {
		t.Fatalf("expected code %v, got %v: %s", expected, st.Code(), st.Message())
	}
}

// --- CreateVolume tests ---

func TestCreateVolume_Success(t *testing.T) {
	vol := availableVolume("vol-1", "pvc-123")
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			if params.Tier != "gold" {
				t.Errorf("expected tier 'gold', got %q", params.Tier)
			}
			if params.Tenant != "my-tenant" {
				t.Errorf("expected tenant 'my-tenant', got %q", params.Tenant)
			}
			if params.Project != "my-project" {
				t.Errorf("expected project 'my-project', got %q", params.Project)
			}
			if params.ClusterID != "test-cluster" {
				t.Errorf("expected clusterID 'test-cluster', got %q", params.ClusterID)
			}
			if params.PVCRef != "pvc-123" {
				t.Errorf("expected pvcRef 'pvc-123', got %q", params.PVCRef)
			}
			if params.SizeBytes != 1024 {
				t.Errorf("expected sizeBytes 1024, got %d", params.SizeBytes)
			}
			return vol, nil
		},
	}
	cs := newTestController(vc)

	resp, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "my-tenant", "project": "my-project"},
		CapacityRange:      &csi.CapacityRange{RequiredBytes: 1024},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.Volume.VolumeId != "vol-1" {
		t.Errorf("expected volume ID 'vol-1', got %q", resp.Volume.VolumeId)
	}
	if resp.Volume.VolumeContext["osac.backend"] != "test-backend" {
		t.Errorf("expected backend 'test-backend', got %q", resp.Volume.VolumeContext["osac.backend"])
	}
	if resp.Volume.VolumeContext["osac.volume-id"] != "vendor-vol-1" {
		t.Errorf("expected vendor volume ID 'vendor-vol-1', got %q", resp.Volume.VolumeContext["osac.volume-id"])
	}
	if resp.Volume.VolumeContext["osac.protocol"] != "nfs" {
		t.Errorf("expected protocol 'nfs', got %q", resp.Volume.VolumeContext["osac.protocol"])
	}
}

func TestCreateVolume_LVMSTopology(t *testing.T) {
	vol := availableVolume("vol-lvms", "pvc-lvms")
	vol.Provider = "lvms"
	vol.Backend = "lvms"
	vol.VendorVolumeID = "topolvm-volume-1"

	var gotParams fulfillment.CreateVolumeParams
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			gotParams = params
			return vol, nil
		},
	}
	cs := newTestController(vc)

	resp, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-lvms",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "local", "tenant": "default"},
		AccessibilityRequirements: &csi.TopologyRequirement{
			Preferred: []*csi.Topology{
				{Segments: map[string]string{"osac.io/node": "worker-1"}},
				{Segments: map[string]string{"osac.io/node": "worker-2"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotParams.Topology == nil {
		t.Fatal("expected preferred topology to reach fulfillment")
	}
	if got := gotParams.Topology.Segments["osac.io/node"]; got != "worker-1" {
		t.Errorf("topology node = %q, want worker-1", got)
	}

	accessible := resp.GetVolume().GetAccessibleTopology()
	if len(accessible) != 1 {
		t.Fatalf("expected one accessible topology, got %d", len(accessible))
	}
	if got := accessible[0].GetSegments()["osac.io/node"]; got != "worker-1" {
		t.Errorf("accessible topology node = %q, want worker-1", got)
	}
	if got := resp.GetVolume().GetVolumeContext()["osac.topolvm-volume-id"]; got != "topolvm-volume-1" {
		t.Errorf("osac.topolvm-volume-id = %q, want topolvm-volume-1", got)
	}
}

func TestCreateVolume_VASTHasNoAccessibleTopology(t *testing.T) {
	vol := availableVolume("vol-vast", "pvc-vast")
	vol.Provider = "vast"
	vol.Backend = "vast"

	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return vol, nil
		},
	}
	cs := newTestController(vc)

	resp, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-vast",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "network", "tenant": "default"},
		AccessibilityRequirements: &csi.TopologyRequirement{
			Preferred: []*csi.Topology{{Segments: map[string]string{"osac.io/node": "worker-1"}}},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := resp.GetVolume().GetAccessibleTopology(); len(got) != 0 {
		t.Errorf("expected no accessible topology for VAST, got %#v", got)
	}
	if _, ok := resp.GetVolume().GetVolumeContext()["osac.topolvm-volume-id"]; ok {
		t.Error("did not expect osac.topolvm-volume-id for VAST")
	}
}

func TestCreateVolume_LVMSMissingTopologyReturnsFailedPrecondition(t *testing.T) {
	vol := availableVolume("vol-lvms", "pvc-lvms")
	vol.Provider = "lvms"
	vol.Backend = "lvms"

	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return vol, nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-lvms",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "local", "tenant": "default"},
	})
	assertCode(t, err, codes.FailedPrecondition)
}

// A controller without --tenant must not guess a tenant: a StorageClass
// without a tenant parameter is refused before fulfillment is called.
func TestCreateVolume_NoTenantRefused(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			t.Errorf("fulfillment CreateVolume must not be called, got tenant %q", params.Tenant)
			return availableVolume("vol-1", "pvc-123"), nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "gold"},
	})
	assertCode(t, err, codes.InvalidArgument)
}

func TestCreateVolume_TenantParameterWithoutControllerTenant(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			if params.Tenant != "acme" {
				t.Errorf("expected tenant %q, got %q", "acme", params.Tenant)
			}
			if params.Project != "" {
				t.Errorf("expected empty project, got %q", params.Project)
			}
			return availableVolume("vol-1", "pvc-123"), nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "gold", "tenant": "acme"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCreateVolume_PollsUntilAvailable(t *testing.T) {
	var calls atomic.Int32
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return &fulfillment.VolumeInfo{
				ID:    "vol-1",
				Name:  "pvc-123",
				State: fulfillment.VolumeStateCreating,
			}, nil
		},
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			n := calls.Add(1)
			if n < 3 {
				return &fulfillment.VolumeInfo{
					ID:    volumeID,
					State: fulfillment.VolumeStateCreating,
				}, nil
			}
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestController(vc)

	resp, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Volume.VolumeId != "vol-1" {
		t.Errorf("expected volume ID 'vol-1', got %q", resp.Volume.VolumeId)
	}
	if got := calls.Load(); got < 3 {
		t.Errorf("expected at least 3 GetVolume calls, got %d", got)
	}
}

func TestCreateVolume_AlreadyExists(t *testing.T) {
	vol := availableVolume("existing-vol", "pvc-123")
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "already exists")
		},
		listVolumesFn: func(_ context.Context, params fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			if params.NameFilter != "pvc-123" {
				t.Errorf("expected name filter 'pvc-123', got %q", params.NameFilter)
			}
			if params.TenantFilter == nil || *params.TenantFilter != "default" {
				t.Errorf("expected default tenant filter, got %v", params.TenantFilter)
			}
			if params.ProjectFilter == nil || *params.ProjectFilter != "" {
				t.Errorf("expected default project filter, got %v", params.ProjectFilter)
			}
			return []*fulfillment.VolumeInfo{vol}, nil
		},
	}
	cs := newTestController(vc)

	resp, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Volume.VolumeId != "existing-vol" {
		t.Errorf("expected volume ID 'existing-vol', got %q", resp.Volume.VolumeId)
	}
}

// existingVolumeController returns a controller for clusterID whose fulfillment
// client reports AlreadyExists on create and then lists existing.
func existingVolumeController(clusterID string, existing *fulfillment.VolumeInfo) *ControllerServer {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "already exists")
		},
		listVolumesFn: func(_ context.Context, _ fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			return []*fulfillment.VolumeInfo{existing}, nil
		},
	}
	cs := NewControllerServer(vc, proxy.NewManager(nil), nil, clusterID)
	cs.pollInitialInterval = 1 * time.Millisecond
	cs.pollMaxInterval = 5 * time.Millisecond
	return cs
}

func TestCreateVolume_AlreadyExistsOwnerComparison(t *testing.T) {
	tests := []struct {
		name                 string
		clusterID            string
		storedClusterOwner   string
		storedComputeOwnerID string
		vmDisk               bool // flag-less controller: supply PVC params + the CI annotation
		wantAdopted          bool
		wantInMessage        []string
	}{
		{name: "same cluster owner adopts", clusterID: "cluster-a", storedClusterOwner: "cluster-a", wantAdopted: true},
		{name: "different cluster owner refused", clusterID: "cluster-a", storedClusterOwner: "cluster-b",
			wantInMessage: []string{`"cluster-a"`, `"cluster-b"`}},
		{name: "stored without owner refused when a cluster is configured", clusterID: "cluster-a",
			wantInMessage: []string{`"cluster-a"`, `""`}},
		{name: "same compute instance owner adopts", vmDisk: true, storedComputeOwnerID: "ci-abc", wantAdopted: true},
		{name: "different compute instance owner refused", vmDisk: true, storedComputeOwnerID: "ci-other",
			wantInMessage: []string{`"ci-other"`, `"ci-abc"`}},
		{name: "vm disk retry against ownerless record refused", vmDisk: true,
			wantInMessage: []string{`""`, `"ci-abc"`}},
		{name: "vm disk retry against cluster-owned record refused", vmDisk: true, storedClusterOwner: "cluster-b",
			wantInMessage: []string{`"cluster-b"`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			existing := availableVolume("existing-vol", "pvc-123")
			existing.OwnerClusterID = tc.storedClusterOwner
			existing.OwnerComputeInstanceID = tc.storedComputeOwnerID

			var cs *ControllerServer
			if tc.vmDisk {
				cs = existingVMVolumeController(existing)
			} else {
				cs = existingVolumeController(tc.clusterID, existing)
			}

			req := &csi.CreateVolumeRequest{
				Name:               "pvc-123",
				VolumeCapabilities: defaultCaps(),
				Parameters:         map[string]string{"tier": "gold", "tenant": "my-tenant"},
			}
			if tc.vmDisk {
				req = vmDiskRequest("pvc-123", true)
			}

			resp, err := cs.CreateVolume(context.Background(), req)
			if tc.wantAdopted {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp.Volume.VolumeId != "existing-vol" {
					t.Errorf("expected volume ID 'existing-vol', got %q", resp.Volume.VolumeId)
				}
				return
			}
			assertCode(t, err, codes.AlreadyExists)
			for _, want := range tc.wantInMessage {
				if !strings.Contains(status.Convert(err).Message(), want) {
					t.Errorf("message %q does not name owner %s", status.Convert(err).Message(), want)
				}
			}
		})
	}
}

// existingVMVolumeController is existingVolumeController for a VMaaS-target
// controller: flag-less, with a PVC reader carrying the ci-abc owner
// annotation that the retry request also resolves.
func existingVMVolumeController(existing *fulfillment.VolumeInfo) *ControllerServer {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "already exists")
		},
		listVolumesFn: func(_ context.Context, _ fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			return []*fulfillment.VolumeInfo{existing}, nil
		},
	}
	cs := NewControllerServer(vc, proxy.NewManager(nil), nil, "", WithPVCAnnotations(
		func(_ context.Context, _, _ string) (map[string]string, error) {
			return map[string]string{"osac.openshift.io/compute-instance-id": "ci-abc"}, nil
		}))
	cs.pollInitialInterval = 1 * time.Millisecond
	cs.pollMaxInterval = 5 * time.Millisecond
	return cs
}

func TestCreateVolume_AlreadyExistsWithDifferentProject(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "already exists")
		},
		listVolumesFn: func(_ context.Context, params fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			if params.TenantFilter == nil || *params.TenantFilter != "my-tenant" {
				t.Errorf("expected tenant filter 'my-tenant', got %v", params.TenantFilter)
			}
			if params.ProjectFilter == nil || *params.ProjectFilter != "project-a" {
				t.Errorf("expected project filter 'project-a', got %v", params.ProjectFilter)
			}
			return nil, nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "my-tenant", "project": "project-a"},
	})
	assertCode(t, err, codes.AlreadyExists)
}

func TestCreateVolume_AlreadyExistsDifferentCapacity(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "already exists")
		},
		listVolumesFn: func(_ context.Context, _ fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			vol := availableVolume("existing-vol", "pvc-123")
			vol.CapacityBytes = 512
			return []*fulfillment.VolumeInfo{vol}, nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
		CapacityRange:      &csi.CapacityRange{RequiredBytes: 1024},
	})
	assertCode(t, err, codes.AlreadyExists)
}

func TestCreateVolume_AlreadyExistsCompatibleCapacityRange(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "already exists")
		},
		listVolumesFn: func(_ context.Context, _ fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			vol := availableVolume("existing-vol", "pvc-123")
			vol.CapacityBytes = 2048
			return []*fulfillment.VolumeInfo{vol}, nil
		},
	}
	cs := newTestController(vc)

	resp, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
		CapacityRange:      &csi.CapacityRange{RequiredBytes: 1024, LimitBytes: 4096},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Volume.VolumeId != "existing-vol" {
		t.Errorf("expected volume ID 'existing-vol', got %q", resp.Volume.VolumeId)
	}
}

func TestCreateVolume_AlreadyExistsNotFoundViaList(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "already exists")
		},
		listVolumesFn: func(_ context.Context, _ fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			return nil, nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
	})
	assertCode(t, err, codes.AlreadyExists)
}

func TestCreateVolume_ErrorState(t *testing.T) {
	var logOutput bytes.Buffer
	klog.SetOutput(&logOutput)
	klog.LogToStderr(false)
	defer func() {
		klog.SetOutput(os.Stderr)
		klog.LogToStderr(true)
	}()

	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return &fulfillment.VolumeInfo{
				ID:    "vol-1",
				State: fulfillment.VolumeStateCreating,
			}, nil
		},
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return &fulfillment.VolumeInfo{
				ID:      volumeID,
				State:   fulfillment.VolumeStateError,
				Message: "insufficient vg1 capacity",
			}, nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
	})
	assertCode(t, err, codes.Internal)
	if got, want := status.Convert(err).Message(), "volume provisioning failed"; got != want {
		t.Fatalf("error message = %q, want %q", got, want)
	}
	klog.Flush()
	if strings.Contains(logOutput.String(), "insufficient vg1 capacity") {
		t.Fatalf("CSI driver logged the detailed fulfillment message: %s", logOutput.String())
	}
}

func TestCreateVolume_ContextCancelled(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return &fulfillment.VolumeInfo{
				ID:    "vol-1",
				State: fulfillment.VolumeStateCreating,
			}, nil
		},
		getVolumeFn: func(_ context.Context, _ string) (*fulfillment.VolumeInfo, error) {
			return &fulfillment.VolumeInfo{
				ID:    "vol-1",
				State: fulfillment.VolumeStateCreating,
			}, nil
		},
	}
	cs := newTestController(vc)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, err := cs.CreateVolume(ctx, &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
	})
	assertCode(t, err, codes.DeadlineExceeded)
}

func TestCreateVolume_MissingName(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
	})
	assertCode(t, err, codes.InvalidArgument)
}

func TestCreateVolume_MissingCapabilities(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:       "pvc-123",
		Parameters: map[string]string{"tier": "gold", "tenant": "default"},
	})
	assertCode(t, err, codes.InvalidArgument)
}

func TestCreateVolume_MissingTier(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{},
	})
	assertCode(t, err, codes.InvalidArgument)
}

func TestCreateVolume_CreateError(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.Unavailable, "connection refused")
		},
	}
	cs := newTestController(vc)

	_, err := cs.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"tier": "gold", "tenant": "default"},
	})
	assertCode(t, err, codes.Unavailable)
	if got, want := status.Convert(err).Message(), "volume provisioning failed"; got != want {
		t.Fatalf("error message = %q, want %q", got, want)
	}
}

// notFoundWithReason returns a NotFound error from fulfillment carrying an
// ErrorInfo detail.
func notFoundWithReason(t *testing.T, reason, domain string) error {
	t.Helper()
	st, err := status.New(codes.NotFound, "internal detail from fulfillment").
		WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: domain})
	if err != nil {
		t.Fatalf("attaching error details: %v", err)
	}
	return st.Err()
}

// A StorageClass naming a storage tier that does not exist gets a message
// built by the driver from the tier the StorageClass names. Nothing from the
// fulfillment error reaches the caller.
func TestCreateVolume_MissingTierNamesTheTier(t *testing.T) {
	for name, params := range map[string]map[string]string{
		"osac.tier":  {"osac.tier": "no-such-tier", "tenant": "my-tenant"},
		"legacy key": {"tier": "no-such-tier", "tenant": "my-tenant"},
	} {
		t.Run(name, func(t *testing.T) {
			vc := &mockVolumeClient{
				createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
					return nil, notFoundWithReason(t, "STORAGE_TIER_NOT_FOUND", "osac")
				},
			}
			_, err := newTestController(vc).CreateVolume(context.Background(), &csi.CreateVolumeRequest{
				Name:               "pvc-123",
				VolumeCapabilities: defaultCaps(),
				Parameters:         params,
			})
			assertCode(t, err, codes.NotFound)
			if got, want := status.Convert(err).Message(), `storage tier "no-such-tier" not found`; got != want {
				t.Fatalf("error message = %q, want %q", got, want)
			}
		})
	}
}

// Only fulfillment's missing tier reason names the tier. A NotFound without
// it, or with another reason or domain, keeps the generic message.
func TestCreateVolume_NotFoundWithoutTierReasonStaysGeneric(t *testing.T) {
	for name, fulfillmentErr := range map[string]error{
		"no reason":      status.Error(codes.NotFound, "internal detail from fulfillment"),
		"other reason":   notFoundWithReason(t, "VOLUME_CREATE_NOT_PERSISTED", "osac"),
		"other domain":   notFoundWithReason(t, "STORAGE_TIER_NOT_FOUND", "example.com"),
		"missing domain": notFoundWithReason(t, "STORAGE_TIER_NOT_FOUND", ""),
	} {
		t.Run(name, func(t *testing.T) {
			vc := &mockVolumeClient{
				createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
					return nil, fulfillmentErr
				},
			}
			_, err := newTestController(vc).CreateVolume(context.Background(), &csi.CreateVolumeRequest{
				Name:               "pvc-123",
				VolumeCapabilities: defaultCaps(),
				Parameters:         map[string]string{"osac.tier": "gold", "tenant": "my-tenant"},
			})
			assertCode(t, err, codes.NotFound)
			if got, want := status.Convert(err).Message(), "volume provisioning failed"; got != want {
				t.Fatalf("error message = %q, want %q", got, want)
			}
		})
	}
}

// Every other CreateVolume failure keeps the generic message and its code.
func TestCreateVolume_OtherErrorsStayGeneric(t *testing.T) {
	for _, code := range []codes.Code{
		codes.Unavailable, codes.FailedPrecondition, codes.InvalidArgument,
		codes.ResourceExhausted, codes.PermissionDenied, codes.Unknown,
	} {
		t.Run(code.String(), func(t *testing.T) {
			vc := &mockVolumeClient{
				createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
					return nil, status.Error(code, `storage tier "gold" is not active`)
				},
			}
			_, err := newTestController(vc).CreateVolume(context.Background(), &csi.CreateVolumeRequest{
				Name:               "pvc-123",
				VolumeCapabilities: defaultCaps(),
				Parameters:         map[string]string{"osac.tier": "gold", "tenant": "my-tenant"},
			})
			assertCode(t, err, code)
			if got, want := status.Convert(err).Message(), "volume provisioning failed"; got != want {
				t.Fatalf("error message = %q, want %q", got, want)
			}
		})
	}
}

// A volume that disappears while CreateVolume waits for it is not a missing
// tier, so the poll keeps the generic message.
func TestCreateVolume_NotFoundWhilePollingStaysGeneric(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return &fulfillment.VolumeInfo{ID: "vol-1", State: fulfillment.VolumeStateCreating}, nil
		},
		getVolumeFn: func(_ context.Context, _ string) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.NotFound, "volume not found")
		},
	}
	_, err := newTestController(vc).CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-123",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "gold", "tenant": "my-tenant"},
	})
	assertCode(t, err, codes.NotFound)
	if got, want := status.Convert(err).Message(), "volume provisioning failed"; got != want {
		t.Fatalf("error message = %q, want %q", got, want)
	}
}

// --- DeleteVolume tests ---

func TestDeleteVolume_Success(t *testing.T) {
	var deletedID string
	vc := &mockVolumeClient{
		deleteVolumeFn: func(_ context.Context, volumeID string) error {
			deletedID = volumeID
			return nil
		},
	}
	cs := newTestController(vc)

	_, err := cs.DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{
		VolumeId: "vol-1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if deletedID != "vol-1" {
		t.Errorf("expected deleted volume ID 'vol-1', got %q", deletedID)
	}
}

func TestDeleteVolume_MissingVolumeID(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{})
	assertCode(t, err, codes.InvalidArgument)
}

func TestDeleteVolume_NotFoundIsSuccess(t *testing.T) {
	vc := &mockVolumeClient{
		deleteVolumeFn: func(_ context.Context, _ string) error {
			return status.Error(codes.NotFound, "volume not found")
		},
	}
	cs := newTestController(vc)

	_, err := cs.DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{
		VolumeId: "vol-1",
	})
	if err != nil {
		t.Fatalf("expected success for NotFound, got: %v", err)
	}
}

func TestDeleteVolume_Error(t *testing.T) {
	vc := &mockVolumeClient{
		deleteVolumeFn: func(_ context.Context, _ string) error {
			return status.Error(codes.Unavailable, "service down")
		},
	}
	cs := newTestController(vc)

	_, err := cs.DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{
		VolumeId: "vol-1",
	})
	assertCode(t, err, codes.Unavailable)
}

// --- ControllerPublishVolume tests ---

func TestControllerPublishVolume_Success(t *testing.T) {
	vendor := &fakeVendorController{
		publishResp: &csi.ControllerPublishVolumeResponse{
			PublishContext: map[string]string{"vendor.device": "/dev/sdx"},
		},
	}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{}, map[string]string{"test-backend": socket})

	resp, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext: map[string]string{
			"osac.backend":   "test-backend",
			"osac.volume-id": "vendor-vol-1",
			"osac.protocol":  "nfs",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// The vendor's publish context must be forwarded back to the CO.
	if resp.GetPublishContext()["vendor.device"] != "/dev/sdx" {
		t.Errorf("expected vendor publish context to be forwarded, got %v", resp.GetPublishContext())
	}
	last := vendor.lastPublish()
	if last == nil {
		t.Fatal("vendor did not receive a publish request")
	}
	// The fulfillment volume id must be translated to the vendor volume id.
	if last.GetVolumeId() != "vendor-vol-1" {
		t.Errorf("expected vendor volume ID 'vendor-vol-1', got %q", last.GetVolumeId())
	}
	if last.GetNodeId() != "node-1" {
		t.Errorf("expected node ID 'node-1', got %q", last.GetNodeId())
	}
}

// When the request carries no volume context (or partial context), the backend
// and vendor volume id are resolved from the fulfillment service.
func TestControllerPublishVolume_ResolvesViaVolumeClient(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{"test-backend": socket})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	last := vendor.lastPublish()
	if last == nil || last.GetVolumeId() != "vendor-vol-1" {
		t.Fatalf("expected vendor volume ID 'vendor-vol-1' resolved via GetVolume, got %v", last)
	}
}

func TestControllerPublishVolume_MissingVolumeID(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
	})
	assertCode(t, err, codes.InvalidArgument)
}

func TestControllerPublishVolume_MissingNodeID(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		VolumeCapability: singleCap(),
	})
	assertCode(t, err, codes.InvalidArgument)
}

func TestControllerPublishVolume_MissingCapability(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	assertCode(t, err, codes.InvalidArgument)
}

// An unknown backend has no configured vendor controller to route to.
func TestControllerPublishVolume_UnknownBackend(t *testing.T) {
	cs := newTestControllerWithVendor(&mockVolumeClient{}, map[string]string{})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext: map[string]string{
			"osac.backend":   "test-backend",
			"osac.volume-id": "vendor-vol-1",
			"osac.protocol":  "nfs",
		},
	})
	assertCode(t, err, codes.NotFound)
}

// A nonexistent volume with no context cannot be resolved for publish.
func TestControllerPublishVolume_VolumeNotFound(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, _ string) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.NotFound, "not found")
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{"test-backend": "unused"})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
	})
	assertCode(t, err, codes.NotFound)
}

func TestControllerPublishVolume_AlreadyExistsIsSuccess(t *testing.T) {
	vendor := &fakeVendorController{
		publishErr: status.Error(codes.AlreadyExists, "already published"),
	}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{}, map[string]string{"test-backend": socket})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext: map[string]string{
			"osac.backend":   "test-backend",
			"osac.volume-id": "vendor-vol-1",
			"osac.protocol":  "nfs",
		},
	})
	if err != nil {
		t.Fatalf("expected success for AlreadyExists, got: %v", err)
	}
}

// NFS-style vendors that do not implement controller attach are treated as a no-op.
func TestControllerPublishVolume_UnimplementedIsSuccess(t *testing.T) {
	vendor := &fakeVendorController{
		publishErr: status.Error(codes.Unimplemented, "not implemented"),
	}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{}, map[string]string{"test-backend": socket})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext: map[string]string{
			"osac.backend":   "test-backend",
			"osac.volume-id": "vendor-vol-1",
			"osac.protocol":  "nfs",
		},
	})
	if err != nil {
		t.Fatalf("expected success for Unimplemented, got: %v", err)
	}
}

func TestControllerPublishVolume_Error(t *testing.T) {
	vendor := &fakeVendorController{
		publishErr: status.Error(codes.Unavailable, "service down"),
	}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{}, map[string]string{"test-backend": socket})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext: map[string]string{
			"osac.backend":   "test-backend",
			"osac.volume-id": "vendor-vol-1",
			"osac.protocol":  "nfs",
		},
	})
	assertCode(t, err, codes.Unavailable)
}

// A backend mapped to the "none" sentinel (node-local storage such as lvms)
// needs no controller-side attach, so publish is a no-op and no vendor
// controller is dialed.
func TestControllerPublishVolume_NoAttachBackendIsNoop(t *testing.T) {
	cs := newTestControllerWithVendor(&mockVolumeClient{}, map[string]string{"lvms": noAttachEndpoint})

	resp, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext: map[string]string{
			"osac.backend":   "lvms",
			"osac.volume-id": "vendor-vol-1",
			"osac.protocol":  "block",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resp.GetPublishContext()) != 0 {
		t.Errorf("expected empty publish context for no-attach backend, got %v", resp.GetPublishContext())
	}
}

// --- ControllerUnpublishVolume tests ---

func TestControllerUnpublishVolume_Success(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{"test-backend": socket})

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	last := vendor.lastUnpublish()
	if last == nil {
		t.Fatal("vendor did not receive an unpublish request")
	}
	// The backend and vendor volume id are resolved from the fulfillment service
	// because the unpublish request carries no volume context.
	if last.GetVolumeId() != "vendor-vol-1" {
		t.Errorf("expected vendor volume ID 'vendor-vol-1', got %q", last.GetVolumeId())
	}
	if last.GetNodeId() != "node-1" {
		t.Errorf("expected node ID 'node-1', got %q", last.GetNodeId())
	}
}

func TestControllerUnpublishVolume_MissingVolumeID(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		NodeId: "node-1",
	})
	assertCode(t, err, codes.InvalidArgument)
}

// A volume the fulfillment service no longer knows about is already detached.
func TestControllerUnpublishVolume_VolumeNotFoundIsSuccess(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, _ string) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.NotFound, "volume not found")
		},
	}
	cs := newTestControllerWithVendor(vc, nil)

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	if err != nil {
		t.Fatalf("expected success when volume not found, got: %v", err)
	}
}

func TestControllerUnpublishVolume_VendorNotFoundIsSuccess(t *testing.T) {
	vendor := &fakeVendorController{
		unpublishErr: status.Error(codes.NotFound, "not published"),
	}
	socket := startFakeVendorController(t, vendor)
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{"test-backend": socket})

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	if err != nil {
		t.Fatalf("expected success for NotFound, got: %v", err)
	}
}

func TestControllerUnpublishVolume_UnimplementedIsSuccess(t *testing.T) {
	vendor := &fakeVendorController{
		unpublishErr: status.Error(codes.Unimplemented, "not implemented"),
	}
	socket := startFakeVendorController(t, vendor)
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{"test-backend": socket})

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	if err != nil {
		t.Fatalf("expected success for Unimplemented, got: %v", err)
	}
}

func TestControllerUnpublishVolume_UnknownBackend(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{})

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	assertCode(t, err, codes.NotFound)
}

func TestControllerUnpublishVolume_Error(t *testing.T) {
	vendor := &fakeVendorController{
		unpublishErr: status.Error(codes.Unavailable, "service down"),
	}
	socket := startFakeVendorController(t, vendor)
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{"test-backend": socket})

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	assertCode(t, err, codes.Unavailable)
}

// A backend mapped to the "none" sentinel needs no controller-side detach, so
// unpublish is a no-op and no vendor controller is dialed.
func TestControllerUnpublishVolume_NoAttachBackendIsNoop(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			vol := availableVolume(volumeID, "pvc-123")
			vol.Backend = "lvms"
			return vol, nil
		},
	}
	cs := newTestControllerWithVendor(vc, map[string]string{"lvms": noAttachEndpoint})

	_, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-1",
		NodeId:   "node-1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// --- ValidateVolumeCapabilities tests ---

func TestValidateVolumeCapabilities_Success(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return availableVolume(volumeID, "pvc-123"), nil
		},
	}
	cs := newTestController(vc)

	resp, err := cs.ValidateVolumeCapabilities(context.Background(), &csi.ValidateVolumeCapabilitiesRequest{
		VolumeId:           "vol-1",
		VolumeCapabilities: defaultCaps(),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Confirmed == nil {
		t.Fatal("expected capabilities to be confirmed")
	}
}

func TestValidateVolumeCapabilities_VolumeNotFound(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn: func(_ context.Context, volumeID string) (*fulfillment.VolumeInfo, error) {
			return nil, status.Errorf(codes.NotFound, "not found")
		},
	}
	cs := newTestController(vc)

	_, err := cs.ValidateVolumeCapabilities(context.Background(), &csi.ValidateVolumeCapabilitiesRequest{
		VolumeId:           "vol-1",
		VolumeCapabilities: defaultCaps(),
	})
	assertCode(t, err, codes.NotFound)
}

// --- ControllerGetCapabilities tests ---

func TestControllerGetCapabilities(t *testing.T) {
	cs := newTestController(&mockVolumeClient{})

	resp, err := cs.ControllerGetCapabilities(context.Background(), &csi.ControllerGetCapabilitiesRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resp.Capabilities) != 2 {
		t.Fatalf("expected 2 capabilities, got %d", len(resp.Capabilities))
	}

	found := make(map[csi.ControllerServiceCapability_RPC_Type]bool)
	for _, cap := range resp.Capabilities {
		found[cap.GetRpc().GetType()] = true
	}
	if !found[csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME] {
		t.Error("missing CREATE_DELETE_VOLUME capability")
	}
	if !found[csi.ControllerServiceCapability_RPC_PUBLISH_UNPUBLISH_VOLUME] {
		t.Error("missing PUBLISH_UNPUBLISH_VOLUME capability")
	}
}

// --- Protocol routing for publish and unpublish ---
//
// VAST NFS needs no controller attach: the install maps "vast/nfs" to the
// "none" endpoint while block keeps the bare "vast" key.

func vastVolume(id, protocol string) *fulfillment.VolumeInfo {
	vol := availableVolume(id, "pvc-"+id)
	vol.Backend = "vast"
	vol.Protocol = protocol
	return vol
}

func failOnGetVolume(t *testing.T) func(context.Context, string) (*fulfillment.VolumeInfo, error) {
	return func(_ context.Context, id string) (*fulfillment.VolumeInfo, error) {
		t.Errorf("GetVolume must not be called, got id %q", id)
		return nil, status.Error(codes.Internal, "unexpected GetVolume")
	}
}

func publishVast(t *testing.T, cs *ControllerServer, protocol string) (*csi.ControllerPublishVolumeResponse, error) {
	t.Helper()
	vctx := map[string]string{"osac.backend": "vast", "osac.volume-id": "vendor-vol-1", "osac.protocol": protocol}
	return cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext:    vctx,
	})
}

func TestControllerPublishVolume_VastNFSIsNoop(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{getVolumeFn: failOnGetVolume(t)},
		map[string]string{"vast": socket, "vast/nfs": "none"})

	resp, err := publishVast(t, cs, "nfs")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resp.GetPublishContext()) != 0 {
		t.Errorf("expected an empty publish context, got %v", resp.GetPublishContext())
	}
	if vendor.lastPublish() != nil {
		t.Error("vendor must not receive a publish request for NFS")
	}
}

func TestControllerPublishVolume_VastBlockForwards(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{getVolumeFn: failOnGetVolume(t)},
		map[string]string{"vast": socket, "vast/nfs": "none"})

	if _, err := publishVast(t, cs, "block"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if last := vendor.lastPublish(); last == nil || last.GetVolumeId() != "vendor-vol-1" {
		t.Fatalf("expected the vendor to receive vendor-vol-1, got %v", last)
	}
}

// A vendor controller key with a mixed-case protocol routes like its lowercase
// form, as vendor socket keys do.
func TestControllerPublishVolume_MixedCaseProtocolKey(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{getVolumeFn: failOnGetVolume(t)},
		map[string]string{"vast": socket, "vast/NFS": "none"})

	if _, err := publishVast(t, cs, "nfs"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vendor.lastPublish() != nil {
		t.Error("vendor must not receive a publish request for NFS")
	}
}

// When publish resolves the target from the fulfillment record (no volume
// context), the protocol comes from the record too; an empty recorded protocol
// uses the bare backend key.
func TestControllerPublishVolume_ProtocolFromVolumeRecord(t *testing.T) {
	for _, tc := range []struct {
		recorded      string
		wantForwarded bool
	}{
		{"nfs", false},
		{"", true},
	} {
		t.Run("recorded protocol "+tc.recorded, func(t *testing.T) {
			vendor := &fakeVendorController{}
			socket := startFakeVendorController(t, vendor)
			var calls int
			vc := &mockVolumeClient{getVolumeFn: func(_ context.Context, id string) (*fulfillment.VolumeInfo, error) {
				calls++
				return vastVolume(id, tc.recorded), nil
			}}
			cs := newTestControllerWithVendor(vc, map[string]string{"vast": socket, "vast/nfs": "none"})

			if _, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
				VolumeId:         "vol-1",
				NodeId:           "node-1",
				VolumeCapability: singleCap(),
			}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if calls != 1 {
				t.Errorf("GetVolume called %d times, want 1", calls)
			}
			if forwarded := vendor.lastPublish() != nil; forwarded != tc.wantForwarded {
				t.Errorf("forwarded to vendor = %v, want %v", forwarded, tc.wantForwarded)
			}
		})
	}
}

// A volume context can name the backend and the vendor volume but carry no
// protocol, for example in a hand-written PV. Publish then routes by the
// recorded protocol, as unpublish does, and by the bare key only when the
// record has none either.
func TestControllerPublishVolume_MissingProtocolUsesRecord(t *testing.T) {
	noProtocol := map[string]string{"osac.backend": "vast", "osac.volume-id": "vendor-vol-1"}
	emptyProtocol := map[string]string{"osac.backend": "vast", "osac.volume-id": "vendor-vol-1", "osac.protocol": ""}
	for _, tc := range []struct {
		name          string
		volumeContext map[string]string
		recorded      string
		wantForwarded bool
	}{
		{"no protocol, recorded nfs", noProtocol, "nfs", false},
		{"empty protocol, recorded nfs", emptyProtocol, "nfs", false},
		{"no protocol, recorded block", noProtocol, "block", true},
		{"no protocol, none recorded", noProtocol, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vendor := &fakeVendorController{}
			socket := startFakeVendorController(t, vendor)
			vc := &mockVolumeClient{getVolumeFn: func(_ context.Context, id string) (*fulfillment.VolumeInfo, error) {
				return vastVolume(id, tc.recorded), nil
			}}
			cs := newTestControllerWithVendor(vc, map[string]string{"vast": socket, "vast/nfs": "none"})

			if _, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
				VolumeId:         "vol-1",
				NodeId:           "node-1",
				VolumeCapability: singleCap(),
				VolumeContext:    tc.volumeContext,
			}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if forwarded := vendor.lastPublish() != nil; forwarded != tc.wantForwarded {
				t.Errorf("forwarded to vendor = %v, want %v", forwarded, tc.wantForwarded)
			}
		})
	}
}

// When the recorded protocol cannot be read, publish fails instead of guessing
// the bare route.
func TestControllerPublishVolume_MissingProtocolLookupFails(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	vc := &mockVolumeClient{getVolumeFn: func(context.Context, string) (*fulfillment.VolumeInfo, error) {
		return nil, status.Error(codes.Unavailable, "fulfillment is down")
	}}
	cs := newTestControllerWithVendor(vc, map[string]string{"vast": socket, "vast/nfs": "none"})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext:    map[string]string{"osac.backend": "vast", "osac.volume-id": "vendor-vol-1"},
	})
	assertCode(t, err, codes.Unavailable)
	if vendor.lastPublish() != nil {
		t.Error("vendor must not receive a publish request")
	}
}

// Without a "vast/nfs" key, NFS falls back to the bare "vast" endpoint, so the
// install must set "vast/nfs=none" explicitly.
func TestControllerPublishVolume_VastNFSWithoutNoneKeyUsesBareKey(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	cs := newTestControllerWithVendor(&mockVolumeClient{getVolumeFn: failOnGetVolume(t)},
		map[string]string{"vast": socket})

	if _, err := publishVast(t, cs, "nfs"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vendor.lastPublish() == nil {
		t.Error("expected NFS to reach the bare vast endpoint")
	}
}

func TestControllerUnpublishVolume_RoutesByRecordedProtocol(t *testing.T) {
	for _, tc := range []struct {
		recorded      string
		wantForwarded bool
	}{
		{"nfs", false},
		{"block", true},
		{"", true},
	} {
		t.Run("recorded protocol "+tc.recorded, func(t *testing.T) {
			vendor := &fakeVendorController{}
			socket := startFakeVendorController(t, vendor)
			vc := &mockVolumeClient{getVolumeFn: func(_ context.Context, id string) (*fulfillment.VolumeInfo, error) {
				return vastVolume(id, tc.recorded), nil
			}}
			cs := newTestControllerWithVendor(vc, map[string]string{"vast": socket, "vast/nfs": "none"})

			if _, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
				VolumeId: "vol-1",
				NodeId:   "node-1",
			}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if forwarded := vendor.lastUnpublish() != nil; forwarded != tc.wantForwarded {
				t.Errorf("forwarded to vendor = %v, want %v", forwarded, tc.wantForwarded)
			}
		})
	}
}

func TestControllerPublishVolume_RoutingErrors(t *testing.T) {
	cs := newTestControllerWithVendor(&mockVolumeClient{getVolumeFn: failOnGetVolume(t)},
		map[string]string{"vast": "none"})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-1",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext:    map[string]string{"osac.backend": "netapp", "osac.volume-id": "v", "osac.protocol": "nfs"},
	})
	assertCode(t, err, codes.NotFound)
}

// --- VM disk scope resolution (Part 3) ---

// newVMTestController returns a controller that is neither cluster-owned nor
// tenant-pinned — the configuration of a driver serving a VMaaS target — with
// the given PVC annotation fake.
func newVMTestController(vc fulfillment.VolumeClient, annotations map[string]string, readErr error) *ControllerServer {
	cs := NewControllerServer(vc, proxy.NewManager(nil), nil, "", WithPVCAnnotations(
		func(_ context.Context, _, _ string) (map[string]string, error) {
			return annotations, readErr
		}))
	cs.pollInitialInterval = 1 * time.Millisecond
	cs.pollMaxInterval = 5 * time.Millisecond
	return cs
}

// vmDiskRequest builds a CreateVolume request carrying the PVC coordinates
// the csi-provisioner sidecar injects.
func vmDiskRequest(name string, withPVCParams bool) *csi.CreateVolumeRequest {
	params := map[string]string{"tier": "gold", "tenant": "my-tenant"}
	if withPVCParams {
		params["csi.storage.k8s.io/pvc/name"] = name
		params["csi.storage.k8s.io/pvc/namespace"] = "vm-ns"
	}
	return &csi.CreateVolumeRequest{
		Name:               name,
		VolumeCapabilities: defaultCaps(),
		Parameters:         params,
		CapacityRange:      &csi.CapacityRange{RequiredBytes: 1024},
	}
}

func TestCreateVolume_VMResolvesOwnerAndProjectFromPVC(t *testing.T) {
	var gotParams fulfillment.CreateVolumeParams
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			gotParams = params
			return availableVolume("vol-vm", "pvc-vm"), nil
		},
	}
	cs := newVMTestController(vc, map[string]string{
		"osac.openshift.io/project":             "proj-a",
		"osac.openshift.io/compute-instance-id": "ci-abc",
	}, nil)

	if _, err := cs.CreateVolume(context.Background(), vmDiskRequest("pvc-vm", true)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotParams.ComputeInstanceID != "ci-abc" {
		t.Errorf("ComputeInstanceID = %q, want ci-abc", gotParams.ComputeInstanceID)
	}
	if gotParams.Project != "proj-a" {
		t.Errorf("Project = %q, want proj-a (from the PVC annotation, not the class parameter)", gotParams.Project)
	}
	if gotParams.ClusterID != "" {
		t.Errorf("ClusterID = %q, want empty on a VMaaS target", gotParams.ClusterID)
	}
	if gotParams.Tenant != "my-tenant" {
		t.Errorf("Tenant = %q, want my-tenant (still from the class parameter)", gotParams.Tenant)
	}
}

func TestCreateVolume_VMMissingProjectAnnotationMeansDefaultProject(t *testing.T) {
	var gotParams fulfillment.CreateVolumeParams
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			gotParams = params
			return availableVolume("vol-vm", "pvc-vm"), nil
		},
	}
	cs := newVMTestController(vc, map[string]string{
		"osac.openshift.io/compute-instance-id": "ci-abc",
	}, nil)

	if _, err := cs.CreateVolume(context.Background(), vmDiskRequest("pvc-vm", true)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotParams.Project != "" {
		t.Errorf("Project = %q, want empty (absent annotation is the tenant default project)", gotParams.Project)
	}
}

func TestCreateVolume_VMMissingComputeInstanceAnnotationFails(t *testing.T) {
	created := false
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			created = true
			return availableVolume("vol-vm", "pvc-vm"), nil
		},
	}
	cs := newVMTestController(vc, map[string]string{
		"osac.openshift.io/project": "proj-a",
	}, nil)

	_, err := cs.CreateVolume(context.Background(), vmDiskRequest("pvc-vm", true))
	assertCode(t, err, codes.InvalidArgument)
	if !strings.Contains(err.Error(), "osac.openshift.io/compute-instance-id") {
		t.Errorf("error does not name the missing annotation: %v", err)
	}
	if !strings.Contains(err.Error(), "vm-ns/pvc-vm") {
		t.Errorf("error does not name the PVC: %v", err)
	}
	if created {
		t.Errorf("volume was created despite the missing owner annotation")
	}
}

func TestCreateVolume_VMMissingPVCParametersFails(t *testing.T) {
	created := false
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			created = true
			return availableVolume("vol-vm", "pvc-vm"), nil
		},
	}
	cs := newVMTestController(vc, nil, nil)

	_, err := cs.CreateVolume(context.Background(), vmDiskRequest("pvc-vm", false))
	assertCode(t, err, codes.InvalidArgument)
	if !strings.Contains(err.Error(), "csi.storage.k8s.io/pvc/name") {
		t.Errorf("error does not name the missing parameters: %v", err)
	}
	if created {
		t.Errorf("volume was created without PVC coordinates")
	}
}

func TestCreateVolume_VMPVCReadFailureIsRetryable(t *testing.T) {
	created := false
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			created = true
			return availableVolume("vol-vm", "pvc-vm"), nil
		},
	}
	cs := newVMTestController(vc, nil, errors.New("apiserver down"))

	_, err := cs.CreateVolume(context.Background(), vmDiskRequest("pvc-vm", true))
	assertCode(t, err, codes.Unavailable)
	if !strings.Contains(err.Error(), "vm-ns/pvc-vm") {
		t.Errorf("error does not name the PVC: %v", err)
	}
	if created {
		t.Errorf("volume was created despite the PVC read failure")
	}
}

func TestCreateVolume_ClusterScopedSkipsPVCResolution(t *testing.T) {
	// The cluster-scoped reader fails the test if it is ever called: the
	// CaaS deployments have no PVC annotations to read, and in hubController
	// mode no PVC-read RBAC at all.
	reader := WithPVCAnnotations(func(_ context.Context, _, _ string) (map[string]string, error) {
		t.Error("cluster-scoped controller must not read PVC annotations")
		return nil, errors.New("unexpected PVC read")
	})
	var gotParams fulfillment.CreateVolumeParams
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, params fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			gotParams = params
			return availableVolume("vol-c", "pvc-c"), nil
		},
	}
	cs := NewControllerServer(vc, proxy.NewManager(nil), nil, "test-cluster", reader)
	cs.pollInitialInterval = 1 * time.Millisecond
	cs.pollMaxInterval = 5 * time.Millisecond

	// No PVC parameters at all — exactly what a CaaS deployment receives.
	if _, err := cs.CreateVolume(context.Background(), vmDiskRequest("pvc-c", false)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotParams.ComputeInstanceID != "" {
		t.Errorf("ComputeInstanceID = %q, want empty in cluster-scoped mode", gotParams.ComputeInstanceID)
	}
	if gotParams.ClusterID != "test-cluster" {
		t.Errorf("ClusterID = %q, want test-cluster", gotParams.ClusterID)
	}
}

func TestCreateVolume_TenantPinnedSkipsPVCResolution(t *testing.T) {
	reader := WithTenant("tenant-b")
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, _ fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return availableVolume("vol-t", "pvc-t"), nil
		},
	}
	cs := NewControllerServer(vc, proxy.NewManager(nil), nil, "", reader)
	cs.readPVCAnnotations = func(_ context.Context, _, _ string) (map[string]string, error) {
		t.Error("tenant-pinned controller must not read PVC annotations")
		return nil, errors.New("unexpected PVC read")
	}
	cs.pollInitialInterval = 1 * time.Millisecond
	cs.pollMaxInterval = 5 * time.Millisecond

	req := vmDiskRequest("pvc-t", false)
	req.Parameters["tenant"] = "tenant-b"
	if _, err := cs.CreateVolume(context.Background(), req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
