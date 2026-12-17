package driver

import (
	"context"
	"maps"
	"testing"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
)

func stageAndPublishWith(t *testing.T, ns *NodeServer, volumeID string, volumeContext, publishContext map[string]string) {
	t.Helper()
	if _, err := ns.NodeStageVolume(context.Background(), &csi.NodeStageVolumeRequest{
		VolumeId:          volumeID,
		StagingTargetPath: "/staging/" + volumeID,
		VolumeCapability:  blockCap(),
		VolumeContext:     volumeContext,
		PublishContext:    publishContext,
	}); err != nil {
		t.Fatalf("stage %s: %v", volumeID, err)
	}
	if _, err := ns.NodePublishVolume(context.Background(), &csi.NodePublishVolumeRequest{
		VolumeId:         volumeID,
		TargetPath:       "/target/" + volumeID,
		VolumeCapability: blockCap(),
		VolumeContext:    volumeContext,
		PublishContext:   publishContext,
	}); err != nil {
		t.Fatalf("publish %s: %v", volumeID, err)
	}
}

// The controller returns in the publish context each route key whose value
// differs from the volume context or is missing from it. The node prefers a
// key from there over the volume context, and removes the keys before calling
// the vendor, whose node plugin may treat a non-empty publish context as its
// own.
func TestNodeRoutesByPublishContext(t *testing.T) {
	for _, tc := range []struct {
		name           string
		volumeContext  map[string]string
		publishContext map[string]string
		wantNFS        bool
		wantVendorCtx  map[string]string
	}{
		{
			name:           "protocol from publish context",
			volumeContext:  map[string]string{"osac.backend": "vast", "osac.volume-id": "pvc-n"},
			publishContext: map[string]string{"osac.protocol": "nfs"},
			wantNFS:        true,
		},
		{
			name: "whole route from publish context",
			publishContext: map[string]string{
				"osac.backend": "vast", "osac.protocol": "nfs", "osac.volume-id": "pvc-n",
			},
			wantNFS: true,
		},
		{
			name: "publish context wins",
			volumeContext: map[string]string{
				"osac.backend": "vast", "osac.protocol": "block", "osac.volume-id": "pvc-n",
			},
			publishContext: map[string]string{"osac.protocol": "nfs"},
			wantNFS:        true,
		},
		{
			name: "empty protocol in publish context wins",
			volumeContext: map[string]string{
				"osac.backend": "vast", "osac.protocol": "nfs", "osac.volume-id": "pvc-n",
			},
			publishContext: map[string]string{"osac.protocol": ""},
			wantNFS:        false,
		},
		{
			name: "volume id in publish context beats the topolvm alias",
			volumeContext: map[string]string{
				"osac.backend": "vast", "osac.protocol": "nfs", "osac.volume-id": "pvc-n",
				"osac.topolvm-volume-id": "alias-x",
			},
			publishContext: map[string]string{"osac.volume-id": "pvc-n"},
			wantNFS:        true,
		},
		{
			name: "volume context used when publish context has no key",
			volumeContext: map[string]string{
				"osac.backend": "vast", "osac.protocol": "nfs", "osac.volume-id": "pvc-n",
			},
			wantNFS: true,
		},
		{
			name:           "vendor keys reach the vendor",
			volumeContext:  map[string]string{"osac.backend": "vast", "osac.volume-id": "pvc-n"},
			publishContext: map[string]string{"osac.protocol": "block", "lun": "7"},
			wantNFS:        false,
			wantVendorCtx:  map[string]string{"lun": "7"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nfsSock, nfsPlugin, nfsCleanup := startFakeNodePlugin(t)
			defer nfsCleanup()
			blockSock, blockPlugin, blockCleanup := startFakeNodePlugin(t)
			defer blockCleanup()
			ns := newNodeServerWithSockets(t, map[string]string{"vast/nfs": nfsSock, "vast": blockSock})

			stageAndPublishWith(t, ns, "vol-p", tc.volumeContext, tc.publishContext)

			want, other := blockPlugin, nfsPlugin
			if tc.wantNFS {
				want, other = nfsPlugin, blockPlugin
			}
			if !want.stageCalled || want.stageVolumeID != "pvc-n" {
				t.Errorf("stage did not reach the expected plugin with pvc-n: %+v", want)
			}
			if !want.publishCalled || want.publishVolumeID != "pvc-n" {
				t.Errorf("publish did not reach the expected plugin with pvc-n: %+v", want)
			}
			if other.anyCalled() {
				t.Error("the other plugin was called")
			}
			if !maps.Equal(want.stagePubContext, tc.wantVendorCtx) {
				t.Errorf("vendor stage publish context = %v, want %v", want.stagePubContext, tc.wantVendorCtx)
			}
			if !maps.Equal(want.publishPubContext, tc.wantVendorCtx) {
				t.Errorf("vendor publish context = %v, want %v", want.publishPubContext, tc.wantVendorCtx)
			}

			// Unstage has no publish context and uses the route recorded at stage.
			want.unstageCalled = false
			if err := unstage(ns, "vol-p"); err != nil {
				t.Fatalf("unstage: %v", err)
			}
			if !want.unstageCalled {
				t.Error("unstage did not reach the plugin that staged the volume")
			}
		})
	}
}
