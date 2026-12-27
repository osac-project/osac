package driver

import (
	"context"
	"testing"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/osac-csi-driver/pkg/fulfillment"
	"github.com/osac-project/osac/osac-csi-driver/pkg/proxy"
)

const (
	enforcedTenant = "acme"
	otherTenant    = "globex"
)

// newTenantController builds a controller that enforces enforcedTenant.
func newTenantController(vc fulfillment.VolumeClient, vendorControllers map[string]string) *ControllerServer {
	cs := NewControllerServer(vc, proxy.NewManager(nil), vendorControllers, "test-cluster", WithTenant(enforcedTenant))
	cs.pollInitialInterval = 0
	cs.pollMaxInterval = 0
	return cs
}

// tenantVolume returns an available volume owned by tenant.
func tenantVolume(id, tenant string) *fulfillment.VolumeInfo {
	vol := availableVolume(id, "pvc-"+id)
	vol.Tenant = tenant
	return vol
}

// getVolumeReturning serves GetVolume from a fixed set of volumes and answers
// NotFound for any other id.
func getVolumeReturning(vols ...*fulfillment.VolumeInfo) func(context.Context, string) (*fulfillment.VolumeInfo, error) {
	byID := make(map[string]*fulfillment.VolumeInfo, len(vols))
	for _, v := range vols {
		byID[v.ID] = v
	}
	return func(_ context.Context, id string) (*fulfillment.VolumeInfo, error) {
		if v, ok := byID[id]; ok {
			return v, nil
		}
		return nil, status.Errorf(codes.NotFound, "volume %q not found", id)
	}
}

func failOnDelete(t *testing.T) func(context.Context, string) error {
	return func(_ context.Context, id string) error {
		t.Errorf("fulfillment DeleteVolume must not be called, got id %q", id)
		return nil
	}
}

func TestTenant_CreateUsesConfiguredTenant(t *testing.T) {
	for name, params := range map[string]map[string]string{
		"no tenant parameter":       {"osac.tier": "gold"},
		"matching tenant parameter": {"osac.tier": "gold", "tenant": enforcedTenant},
	} {
		t.Run(name, func(t *testing.T) {
			var got string
			vc := &mockVolumeClient{
				createVolumeFn: func(_ context.Context, p fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
					got = p.Tenant
					return tenantVolume("vol-1", enforcedTenant), nil
				},
			}
			_, err := newTenantController(vc, nil).CreateVolume(context.Background(), &csi.CreateVolumeRequest{
				Name:               "pvc-1",
				VolumeCapabilities: defaultCaps(),
				Parameters:         params,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != enforcedTenant {
				t.Errorf("fulfillment received tenant %q, want %q", got, enforcedTenant)
			}
		})
	}
}

func TestTenant_CreateRejectsOtherTenantParameter(t *testing.T) {
	vc := &mockVolumeClient{
		createVolumeFn: func(_ context.Context, p fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			t.Errorf("fulfillment CreateVolume must not be called, got tenant %q", p.Tenant)
			return nil, nil
		},
	}
	_, err := newTenantController(vc, nil).CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-1",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "gold", "tenant": otherTenant},
	})
	assertCode(t, err, codes.InvalidArgument)
}

func TestTenant_AlreadyExistsListsConfiguredTenant(t *testing.T) {
	var gotFilter string
	existing := tenantVolume("vol-1", enforcedTenant)
	existing.Name = "pvc-1"
	vc := &mockVolumeClient{
		createVolumeFn: func(context.Context, fulfillment.CreateVolumeParams) (*fulfillment.VolumeInfo, error) {
			return nil, status.Error(codes.AlreadyExists, "exists")
		},
		listVolumesFn: func(_ context.Context, p fulfillment.ListVolumesParams) ([]*fulfillment.VolumeInfo, error) {
			if p.TenantFilter != nil {
				gotFilter = *p.TenantFilter
			}
			return []*fulfillment.VolumeInfo{existing}, nil
		},
	}
	_, err := newTenantController(vc, nil).CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               "pvc-1",
		VolumeCapabilities: defaultCaps(),
		Parameters:         map[string]string{"osac.tier": "gold"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotFilter != enforcedTenant {
		t.Errorf("ListVolumes tenant filter = %q, want %q", gotFilter, enforcedTenant)
	}
}

// A static PV can name any volume ID. Deleting another tenant's volume must
// not reach fulfillment, and must succeed so the external-provisioner stops
// retrying.
func TestTenant_DeleteOtherTenantsVolumeIsNoop(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn:    getVolumeReturning(tenantVolume("vol-b", otherTenant)),
		deleteVolumeFn: failOnDelete(t),
	}
	if _, err := newTenantController(vc, nil).DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{VolumeId: "vol-b"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTenant_DeleteOwnVolume(t *testing.T) {
	var deleted string
	vc := &mockVolumeClient{
		getVolumeFn: getVolumeReturning(tenantVolume("vol-a", enforcedTenant)),
		deleteVolumeFn: func(_ context.Context, id string) error {
			deleted = id
			return nil
		},
	}
	if _, err := newTenantController(vc, nil).DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{VolumeId: "vol-a"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if deleted != "vol-a" {
		t.Errorf("fulfillment DeleteVolume id = %q, want vol-a", deleted)
	}
}

func TestTenant_DeleteMissingVolumeIsSuccess(t *testing.T) {
	vc := &mockVolumeClient{
		getVolumeFn:    getVolumeReturning(),
		deleteVolumeFn: failOnDelete(t),
	}
	if _, err := newTenantController(vc, nil).DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{VolumeId: "gone"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// The ownership check runs before routing, so another tenant's NFS volume is
// refused even though NFS publish would otherwise be a no-op.
func TestTenant_PublishOtherTenantsVolumeIsRefused(t *testing.T) {
	for _, protocol := range []string{"nfs", "block"} {
		t.Run(protocol, func(t *testing.T) {
			vendor := &fakeVendorController{}
			socket := startFakeVendorController(t, vendor)
			foreign := tenantVolume("vol-b", otherTenant)
			foreign.Protocol = protocol
			vc := &mockVolumeClient{getVolumeFn: getVolumeReturning(foreign)}
			cs := newTenantController(vc, map[string]string{"test-backend": socket})

			_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
				VolumeId:         "vol-b",
				NodeId:           "node-1",
				VolumeCapability: singleCap(),
				VolumeContext: map[string]string{
					"osac.backend":   "test-backend",
					"osac.volume-id": "vendor-vol-b",
					"osac.protocol":  protocol,
				},
			})
			assertCode(t, err, codes.NotFound)
			if vendor.lastPublish() != nil {
				t.Error("vendor must not receive a publish request")
			}
		})
	}
}

// With the deployed VAST routes ("vast/nfs" mapped to "none"), the ownership
// check still runs before the no-op: another tenant's NFS volume is refused,
// while the tenant's own NFS volume is a no-op with no vendor call.
func TestTenant_PublishWithNFSNoneRoute(t *testing.T) {
	for _, tc := range []struct {
		name     string
		owner    string
		wantCode codes.Code
	}{
		{"other tenant refused", otherTenant, codes.NotFound},
		{"own volume is a no-op", enforcedTenant, codes.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vendor := &fakeVendorController{}
			socket := startFakeVendorController(t, vendor)
			vol := tenantVolume("vol-n", tc.owner)
			vol.Backend = "vast"
			vol.Protocol = "nfs"
			vc := &mockVolumeClient{getVolumeFn: getVolumeReturning(vol)}
			cs := newTenantController(vc, map[string]string{"vast": socket, "vast/nfs": "none"})

			_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
				VolumeId:         "vol-n",
				NodeId:           "node-1",
				VolumeCapability: singleCap(),
				VolumeContext: map[string]string{
					"osac.backend":   "vast",
					"osac.volume-id": "vendor-vol-n",
					"osac.protocol":  "nfs",
				},
			})
			if tc.wantCode == codes.OK {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else {
				assertCode(t, err, tc.wantCode)
			}
			if vendor.lastPublish() != nil {
				t.Error("vendor must not receive a publish request")
			}
		})
	}
}

func TestTenant_UnpublishWithNFSNoneRouteIsNoopForOtherTenant(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	foreign := tenantVolume("vol-n", otherTenant)
	foreign.Backend = "vast"
	foreign.Protocol = "nfs"
	vc := &mockVolumeClient{getVolumeFn: getVolumeReturning(foreign)}
	cs := newTenantController(vc, map[string]string{"vast": socket, "vast/nfs": "none"})

	if _, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-n",
		NodeId:   "node-1",
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vendor.lastUnpublish() != nil {
		t.Error("vendor must not receive an unpublish request")
	}
}

// PV attributes are guest-controlled: with a tenant configured, publish uses
// the backend, vendor volume ID and vendor context recorded in fulfillment.
func TestTenant_PublishIgnoresForgedVolumeContext(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	own := tenantVolume("vol-a", enforcedTenant)
	own.Protocol = "block"
	own.VendorContext = map[string]string{"subsystem": "own-subsystem"}
	vc := &mockVolumeClient{getVolumeFn: getVolumeReturning(own)}
	// A forged backend or protocol would select a "none" route, so the vendor
	// would receive no publish request.
	cs := newTenantController(vc, map[string]string{
		"test-backend": socket, "test-backend/nfs": "none", "forged-backend": "none",
	})

	_, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId:         "vol-a",
		NodeId:           "node-1",
		VolumeCapability: singleCap(),
		VolumeContext: map[string]string{
			"osac.backend":   "forged-backend",
			"osac.volume-id": "vendor-of-another-tenant",
			"osac.protocol":  "nfs",
			"subsystem":      "another-tenants-subsystem",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	last := vendor.lastPublish()
	if last == nil {
		t.Fatal("vendor did not receive a publish request")
	}
	if last.GetVolumeId() != "vendor-vol-a" {
		t.Errorf("vendor volume ID = %q, want vendor-vol-a", last.GetVolumeId())
	}
	if got := last.GetVolumeContext()["subsystem"]; got != "own-subsystem" {
		t.Errorf("vendor volume context subsystem = %q, want own-subsystem", got)
	}
}

func TestTenant_UnpublishOtherTenantsVolumeIsNoop(t *testing.T) {
	vendor := &fakeVendorController{}
	socket := startFakeVendorController(t, vendor)
	foreign := tenantVolume("vol-b", otherTenant)
	foreign.Protocol = "block"
	vc := &mockVolumeClient{getVolumeFn: getVolumeReturning(foreign)}
	cs := newTenantController(vc, map[string]string{"test-backend": socket})

	if _, err := cs.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{
		VolumeId: "vol-b",
		NodeId:   "node-1",
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vendor.lastUnpublish() != nil {
		t.Error("vendor must not receive an unpublish request")
	}
}

func TestTenant_ValidateOtherTenantsVolumeIsNotFound(t *testing.T) {
	vc := &mockVolumeClient{getVolumeFn: getVolumeReturning(tenantVolume("vol-b", otherTenant))}
	_, err := newTenantController(vc, nil).ValidateVolumeCapabilities(context.Background(), &csi.ValidateVolumeCapabilitiesRequest{
		VolumeId:           "vol-b",
		VolumeCapabilities: defaultCaps(),
	})
	assertCode(t, err, codes.NotFound)
}
