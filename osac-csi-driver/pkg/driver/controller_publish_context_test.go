package driver

import (
	"context"
	"maps"
	"testing"

	csi "github.com/container-storage-interface/spec/lib/go/csi"

	"github.com/osac-project/osac/osac-csi-driver/pkg/fulfillment"
)

// A hand-written PV can omit the route keys. Publish resolves them from the
// fulfillment record, and returns in the publish context each key the volume
// context lacked, so that the node routes stage and publish the same way.
func TestControllerPublishVolume_PublishContextCarriesMissingRoute(t *testing.T) {
	for _, tc := range []struct {
		name          string
		tenant        bool
		volumeContext map[string]string
		recorded      string
		vendorContext map[string]string
		want          map[string]string
	}{
		{
			name:          "no protocol, recorded nfs",
			volumeContext: map[string]string{"osac.backend": "vast", "osac.volume-id": "vendor-vol-1"},
			recorded:      "nfs",
			want:          map[string]string{"osac.protocol": "nfs"},
		},
		{
			name:          "no protocol, recorded block, vendor keys kept",
			volumeContext: map[string]string{"osac.backend": "vast", "osac.volume-id": "vendor-vol-1"},
			recorded:      "block",
			vendorContext: map[string]string{"lun": "7"},
			want:          map[string]string{"lun": "7", "osac.protocol": "block"},
		},
		{
			name: "complete volume context adds nothing",
			volumeContext: map[string]string{
				"osac.backend": "vast", "osac.protocol": "block", "osac.volume-id": "vendor-vol-1",
			},
			recorded:      "block",
			vendorContext: map[string]string{"lun": "7"},
			want:          map[string]string{"lun": "7"},
		},
		{
			name:          "tenant controller, empty volume context",
			tenant:        true,
			volumeContext: map[string]string{},
			recorded:      "nfs",
			want: map[string]string{
				"osac.backend": "vast", "osac.protocol": "nfs", "osac.volume-id": "vendor-vol-1",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vendor := &fakeVendorController{}
			if tc.vendorContext != nil {
				vendor.publishResp = &csi.ControllerPublishVolumeResponse{PublishContext: tc.vendorContext}
			}
			socket := startFakeVendorController(t, vendor)
			vol := vastVolume("vol-1", tc.recorded)
			vol.VendorVolumeID = "vendor-vol-1"
			vol.Tenant = enforcedTenant
			vc := &mockVolumeClient{getVolumeFn: func(context.Context, string) (*fulfillment.VolumeInfo, error) {
				return vol, nil
			}}
			routes := map[string]string{"vast": socket, "vast/nfs": "none"}
			cs := newTestControllerWithVendor(vc, routes)
			if tc.tenant {
				cs = newTenantController(vc, routes)
			}

			resp, err := cs.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
				VolumeId:         "vol-1",
				NodeId:           "node-1",
				VolumeCapability: singleCap(),
				VolumeContext:    tc.volumeContext,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := resp.GetPublishContext(); !maps.Equal(got, tc.want) {
				t.Errorf("publish context = %v, want %v", got, tc.want)
			}
		})
	}
}
