/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"math"
	"testing"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// newPureProvisioner builds a Pure provisioner wired to the given fake CSI client
// and a fake secret store containing the provided secret (if non-nil).
func newPureProvisioner(t *testing.T, csiCli *fakeCSIClient, secret *corev1.Secret) (*PureVendorProvisioner, *fakeCSIClient) {
	t.Helper()
	builder := fake.NewClientBuilder()
	if secret != nil {
		builder = builder.WithObjects(secret)
	}
	dialed := csiCli
	return &PureVendorProvisioner{
		reader:          builder.Build(),
		configNamespace: "osac-system",
		dial: func(_ context.Context, endpoint string) (vendorCSIClient, func() error, error) {
			dialed.dialedEndpoint = endpoint
			dialed.dials++
			return dialed, func() error { return nil }, nil
		},
	}, dialed
}

// pureSecret returns a hub Secret with all required keys populated for Pure.
func pureSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "pure-tenant-config-acme", Namespace: "osac-system"},
		Data: map[string][]byte{
			pureSecretKeyRealmName:             []byte("danni-test-1"),
			pureSecretKeyNFSServer:             []byte("nfs-server"),
			pureSecretKeyNFSPolicy:             []byte("export-policy"),
			pureSecretKeyCSIControllerEndpoint: []byte("pure-csi-abc123.osac-csi-backends.svc:50051"),
			pureSecretKeyTenantUIDHash:         []byte("abc123"),
		},
	}
}

func pureNFSCreateReq() VendorCreateVolumeRequest {
	return VendorCreateVolumeRequest{
		Name:       "pvc-1",
		Provider:   "pure",
		Tenant:     "acme",
		Tier:       "gold",
		SizeGiB:    10,
		AccessMode: v1alpha1.VolumeAccessModeReadWriteMany,
		Protocol:   v1alpha1.VolumeProtocolNFS,
	}
}

func TestPureCreateVolumeNFSSuccess(t *testing.T) {
	csiResp := &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "pure-vol-1"}}
	p, cli := newPureProvisioner(t, &fakeCSIClient{createResp: csiResp}, pureSecret())

	resp, err := p.CreateVolume(context.Background(), pureNFSCreateReq())
	if err != nil {
		t.Fatalf("CreateVolume error: %v", err)
	}
	if resp.VendorVolumeID != "pure-vol-1" {
		t.Errorf("VendorVolumeID = %q, want pure-vol-1", resp.VendorVolumeID)
	}
	if resp.Protocol != "NFS" {
		t.Errorf("resp protocol = %q, want NFS", resp.Protocol)
	}

	req := cli.createReq
	if got := req.GetParameters()["backend"]; got != "pure_file" {
		t.Errorf("backend = %q, want pure_file", got)
	}
	if got := req.GetParameters()["pure_nfs_server"]; got != "nfs-server" {
		t.Errorf("pure_nfs_server = %q, want nfs-server", got)
	}
	if got := req.GetParameters()["pure_nfs_policy"]; got != "export-policy" {
		t.Errorf("pure_nfs_policy = %q, want export-policy", got)
	}
	if got := req.GetParameters()["pure_fb_hard_limit_enabled"]; got != "true" {
		t.Errorf("pure_fb_hard_limit_enabled = %q, want true", got)
	}
	// No per-request secrets
	if len(req.GetSecrets()) != 0 {
		t.Errorf("secrets should be empty, got %v", req.GetSecrets())
	}
	if got := req.GetCapacityRange().GetRequiredBytes(); got != 10*bytesPerGiB {
		t.Errorf("required_bytes = %d, want %d", got, int64(10)*bytesPerGiB)
	}
	cap := req.GetVolumeCapabilities()[0]
	if cap.GetMount() == nil {
		t.Errorf("expected a mount volume capability")
	}
	if cap.GetMount().GetFsType() != "nfs" {
		t.Errorf("fs_type = %q, want nfs", cap.GetMount().GetFsType())
	}
	if cap.GetAccessMode().GetMode() != csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER {
		t.Errorf("access mode = %v, want MULTI_NODE_MULTI_WRITER", cap.GetAccessMode().GetMode())
	}
}

func TestPureCreateVolumeRejectsOversized(t *testing.T) {
	p, cli := newPureProvisioner(t, &fakeCSIClient{}, pureSecret())
	req := pureNFSCreateReq()
	req.SizeGiB = math.MaxInt64/bytesPerGiB + 1
	if _, err := p.CreateVolume(context.Background(), req); err == nil {
		t.Fatalf("expected error for oversized volume, got nil")
	}
	if cli.createReq != nil {
		t.Errorf("CreateVolume should not call the vendor for an oversized volume")
	}
}

func TestPureCreateVolumeRejectsBlock(t *testing.T) {
	p, cli := newPureProvisioner(t, &fakeCSIClient{}, pureSecret())
	req := pureNFSCreateReq()
	req.Protocol = v1alpha1.VolumeProtocolBlock
	if _, err := p.CreateVolume(context.Background(), req); err == nil {
		t.Fatalf("expected error for Block protocol, got nil")
	}
	if cli.createReq != nil {
		t.Errorf("CreateVolume should not call the vendor for a Block volume")
	}
}

func TestPureCreateVolumeMissingSecret(t *testing.T) {
	p, _ := newPureProvisioner(t, &fakeCSIClient{}, nil)
	if _, err := p.CreateVolume(context.Background(), pureNFSCreateReq()); err == nil {
		t.Fatalf("expected error for missing secret, got nil")
	}
}

func TestPureCreateVolumeMissingNFSServer(t *testing.T) {
	secret := pureSecret()
	delete(secret.Data, pureSecretKeyNFSServer)
	p, _ := newPureProvisioner(t, &fakeCSIClient{}, secret)
	if _, err := p.CreateVolume(context.Background(), pureNFSCreateReq()); err == nil {
		t.Fatalf("expected error for missing nfs_server, got nil")
	}
}

func TestPureCreateVolumeMissingControllerEndpoint(t *testing.T) {
	secret := pureSecret()
	delete(secret.Data, pureSecretKeyCSIControllerEndpoint)
	p, _ := newPureProvisioner(t, &fakeCSIClient{}, secret)
	if _, err := p.CreateVolume(context.Background(), pureNFSCreateReq()); err == nil {
		t.Fatalf("expected error for missing controller endpoint, got nil")
	}
}

func TestPureCreateVolumeVendorError(t *testing.T) {
	p, _ := newPureProvisioner(t, &fakeCSIClient{createErr: errors.New("boom")}, pureSecret())
	if _, err := p.CreateVolume(context.Background(), pureNFSCreateReq()); err == nil {
		t.Fatalf("expected vendor error to propagate, got nil")
	}
}

func TestPureCreateVolumeNoVolumeIDIsUnresolved(t *testing.T) {
	cases := map[string]*csi.Volume{
		"missing volume": nil,
		"empty id":       {},
	}
	for name, volume := range cases {
		t.Run(name, func(t *testing.T) {
			csiResp := &csi.CreateVolumeResponse{Volume: volume}
			p, _ := newPureProvisioner(t, &fakeCSIClient{createResp: csiResp}, pureSecret())
			if _, err := p.CreateVolume(context.Background(), pureNFSCreateReq()); !errors.Is(err, ErrVendorCreateOutcomeUnknown) {
				t.Fatalf("CreateVolume error = %v, want ErrVendorCreateOutcomeUnknown", err)
			}
		})
	}
}

func TestPureDeleteVolumeSuccess(t *testing.T) {
	p, cli := newPureProvisioner(t, &fakeCSIClient{}, pureSecret())
	err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pure-vol-1", Provider: "pure", Tenant: "acme",
	})
	if err != nil {
		t.Fatalf("DeleteVolume error: %v", err)
	}
	if cli.deleteReq.GetVolumeId() != "pure-vol-1" {
		t.Errorf("delete volume id = %q, want pure-vol-1", cli.deleteReq.GetVolumeId())
	}
	// No per-request secrets
	if len(cli.deleteReq.GetSecrets()) != 0 {
		t.Errorf("secrets should be empty, got %v", cli.deleteReq.GetSecrets())
	}
}

func TestPureCreateVolumeRecordsControllerEndpoint(t *testing.T) {
	csiResp := &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "pure-vol-1"}}
	p, _ := newPureProvisioner(t, &fakeCSIClient{createResp: csiResp}, pureSecret())

	resp, err := p.CreateVolume(context.Background(), pureNFSCreateReq())
	if err != nil {
		t.Fatalf("CreateVolume error: %v", err)
	}
	const want = "pure-csi-abc123.osac-csi-backends.svc:50051"
	if got := resp.VendorContext[pureControllerEndpointContextKey]; got != want {
		t.Errorf("vendor context endpoint = %q, want %q", got, want)
	}
	// The endpoint alone cannot identify the allocation once a re-onboarding
	// reuses the same Service name, so the Realm is recorded too.
	if got := resp.VendorContext[pureAllocationRealmContextKey]; got != "danni-test-1" {
		t.Errorf("vendor context realm = %q, want danni-test-1", got)
	}
	// The CSI parameters NodeStageVolume replays must survive alongside it.
	if got := resp.VendorContext["pure_nfs_server"]; got != "nfs-server" {
		t.Errorf("vendor context pure_nfs_server = %q, want nfs-server", got)
	}
}

func TestPureDeleteVolumeDialsCreatingController(t *testing.T) {
	// The tenant was re-onboarded onto another backend, so the hub Secret now
	// names a different controller than the one that created the volume.
	const createdEndpoint = "pure-csi-legacy000.osac-csi-backends.svc:50051"
	p, cli := newPureProvisioner(t, &fakeCSIClient{}, pureSecret())
	err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pure-vol-1", Provider: "pure", Tenant: "acme",
		VendorContext: map[string]string{pureControllerEndpointContextKey: createdEndpoint},
	})
	if err != nil {
		t.Fatalf("DeleteVolume error: %v", err)
	}
	if cli.dialedEndpoint != createdEndpoint {
		t.Errorf("dialled %q, want the creating controller %q", cli.dialedEndpoint, createdEndpoint)
	}
}

func TestPureDeleteVolumeFallsBackToCurrentController(t *testing.T) {
	// A volume created before the endpoint was recorded has no context entry, so
	// deletion keeps using the tenant's current controller.
	p, cli := newPureProvisioner(t, &fakeCSIClient{}, pureSecret())
	if err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pure-vol-1", Provider: "pure", Tenant: "acme",
	}); err != nil {
		t.Fatalf("DeleteVolume error: %v", err)
	}
	const want = "pure-csi-abc123.osac-csi-backends.svc:50051"
	if cli.dialedEndpoint != want {
		t.Errorf("dialled %q, want the hub Secret endpoint %q", cli.dialedEndpoint, want)
	}
}

func TestPureDeleteVolumeRefusesMovedAllocation(t *testing.T) {
	// The tenant was re-onboarded onto another Realm, so the replacement
	// controller answers on the same Service address. Its NotFound would lie
	// about the filesystem that still lives on the original array.
	p, cli := newPureProvisioner(t, &fakeCSIClient{}, pureSecret())
	err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pure-vol-1", Provider: "pure", Tenant: "acme",
		VendorContext: map[string]string{
			pureAllocationRealmContextKey: "other-realm",
		},
	})
	if !errors.Is(err, ErrPureTenantConfig) {
		t.Fatalf("expected ErrPureTenantConfig, got %v", err)
	}
	if cli.dials != 0 {
		t.Errorf("dialled %d controllers, want none: %q", cli.dials, cli.dialedEndpoint)
	}
}

func TestPureDeleteVolumeAcceptsMatchingRealm(t *testing.T) {
	// Same Realm as the allocation, so the recorded identity checks out.
	p, _ := newPureProvisioner(t, &fakeCSIClient{}, pureSecret())
	if err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pure-vol-1", Provider: "pure", Tenant: "acme",
		VendorContext: map[string]string{pureAllocationRealmContextKey: "danni-test-1"},
	}); err != nil {
		t.Fatalf("DeleteVolume error: %v", err)
	}
}

func TestPureDeleteVolumeNotFoundIsSuccess(t *testing.T) {
	p, _ := newPureProvisioner(t, &fakeCSIClient{deleteErr: grpcstatus.Error(codes.NotFound, "gone")}, pureSecret())
	if err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pure-vol-1", Provider: "pure", Tenant: "acme",
	}); err != nil {
		t.Fatalf("NotFound should be treated as success, got %v", err)
	}
}

func TestPureDeleteVolumeVendorError(t *testing.T) {
	p, _ := newPureProvisioner(t, &fakeCSIClient{deleteErr: grpcstatus.Error(codes.Internal, "boom")}, pureSecret())
	if err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "pure-vol-1", Provider: "pure", Tenant: "acme",
	}); err == nil {
		t.Fatalf("expected vendor error to propagate, got nil")
	}
}

func TestNewPureVendorProvisionerFailFast(t *testing.T) {
	reader := fake.NewClientBuilder().Build()
	if _, err := NewPureVendorProvisioner(reader, ""); err == nil {
		t.Errorf("expected error for empty config namespace")
	}
	if _, err := NewPureVendorProvisioner(nil, "osac-system"); err == nil {
		t.Errorf("expected error for nil reader")
	}
}
