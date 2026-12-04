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
	"testing"
	"time"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

const fixtureVendorPreparedPassword = "prepared-password"

// fakeCSIClient records the last request and returns canned responses/errors.
type fakeCSIClient struct {
	createReq      *csi.CreateVolumeRequest
	createResp     *csi.CreateVolumeResponse
	createErr      error
	createDeadline time.Time

	deleteReq      *csi.DeleteVolumeRequest
	deleteErr      error
	deleteDeadline time.Time
}

func (f *fakeCSIClient) CreateVolume(ctx context.Context, in *csi.CreateVolumeRequest, _ ...grpc.CallOption) (*csi.CreateVolumeResponse, error) {
	f.createReq = in
	f.createDeadline, _ = ctx.Deadline()
	return f.createResp, f.createErr
}

func (f *fakeCSIClient) DeleteVolume(ctx context.Context, in *csi.DeleteVolumeRequest, _ ...grpc.CallOption) (*csi.DeleteVolumeResponse, error) {
	f.deleteReq = in
	f.deleteDeadline, _ = ctx.Deadline()
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	return &csi.DeleteVolumeResponse{}, nil
}

// newProvisioner builds a provisioner wired to the given fake CSI client and a
// fake secret store containing the provided secret (if non-nil).
func newProvisioner(t *testing.T, csiCli *fakeCSIClient, secret *corev1.Secret) (*VastVendorProvisioner, *fakeCSIClient) {
	t.Helper()
	builder := fake.NewClientBuilder()
	if secret != nil {
		builder = builder.WithObjects(secret)
	}
	dialed := csiCli
	return &VastVendorProvisioner{
		reader:          builder.Build(),
		configNamespace: "osac-system",
		endpoints:       map[string]string{"vast": "vast-csi-controller.osac-csi-backends.svc:50051"},
		dial: func(_ string, _ v1alpha1.VolumeProtocol) (vendorCSIClient, func() error, error) {
			return dialed, func() error { return nil }, nil
		},
	}, dialed
}

// fullSecret returns a hub Secret with all required keys populated.
func fullSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "vast-tenant-config-acme", Namespace: "osac-system"},
		Data: map[string][]byte{
			secretKeyManagerUsername: []byte("osac-acme"),
			secretKeyManagerPassword: []byte("s3cret"),
			secretKeyVastEndpoint:    []byte("vms.example.com"),
			secretKeyVipPoolName:     []byte("osac-shared"),
			secretKeyTenantUIDHash:   []byte("abc123"),
		},
	}
}

func blockCreateReq() VendorCreateVolumeRequest {
	return VendorCreateVolumeRequest{
		Name:       "pvc-1",
		Provider:   "vast",
		Tenant:     "acme",
		Tier:       "gold",
		SizeGiB:    10,
		AccessMode: v1alpha1.VolumeAccessModeReadWriteOnce,
		Protocol:   v1alpha1.VolumeProtocolBlock,
	}
}

func TestCreateVolumeBlockSuccess(t *testing.T) {
	csiResp := &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "vendor-vol-1"}}
	p, cli := newProvisioner(t, &fakeCSIClient{createResp: csiResp}, fullSecret())

	resp, err := p.CreateVolume(context.Background(), blockCreateReq())
	if err != nil {
		t.Fatalf("CreateVolume error: %v", err)
	}
	if resp.VendorVolumeID != "vendor-vol-1" {
		t.Errorf("VendorVolumeID = %q, want vendor-vol-1", resp.VendorVolumeID)
	}
	if resp.Protocol != "Block" {
		t.Errorf("resp protocol = %q, want Block", resp.Protocol)
	}

	req := cli.createReq
	if got := req.GetParameters()["subsystem"]; got != "view-acme-abc123-gold" {
		t.Errorf("subsystem = %q, want view-acme-abc123-gold", got)
	}
	if got := req.GetParameters()["vip_pool_name"]; got != "osac-shared" {
		t.Errorf("vip_pool_name = %q, want osac-shared", got)
	}
	if got := req.GetSecrets()["username"]; got != "osac-acme" {
		t.Errorf("secrets.username = %q, want osac-acme", got)
	}
	if got := req.GetSecrets()["endpoint"]; got != "vms.example.com" {
		t.Errorf("secrets.endpoint = %q, want vms.example.com", got)
	}
	if got := req.GetSecrets()["tenant"]; got != "acme" {
		t.Errorf("secrets.tenant = %q, want acme", got)
	}
	if got := req.GetCapacityRange().GetRequiredBytes(); got != 10*bytesPerGiB {
		t.Errorf("required_bytes = %d, want %d", got, int64(10)*bytesPerGiB)
	}
	cap := req.GetVolumeCapabilities()[0]
	if cap.GetBlock() == nil {
		t.Errorf("expected a block volume capability")
	}
	if cap.GetAccessMode().GetMode() != csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER {
		t.Errorf("access mode = %v, want SINGLE_NODE_WRITER", cap.GetAccessMode().GetMode())
	}
}

func TestCreateVolumeVipPoolFQDNPreferred(t *testing.T) {
	secret := fullSecret()
	secret.Data[secretKeyVipPoolFQDN] = []byte("pool.example.com")
	p, cli := newProvisioner(t, &fakeCSIClient{createResp: &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: "v"}}}, secret)

	if _, err := p.CreateVolume(context.Background(), blockCreateReq()); err != nil {
		t.Fatalf("CreateVolume error: %v", err)
	}
	if got := cli.createReq.GetParameters()["vip_pool_fqdn"]; got != "pool.example.com" {
		t.Errorf("vip_pool_fqdn = %q, want pool.example.com", got)
	}
	if _, ok := cli.createReq.GetParameters()["vip_pool_name"]; ok {
		t.Errorf("vip_pool_name should be omitted when fqdn is set")
	}
}

func TestCreateVolumeRejectsNonBlock(t *testing.T) {
	p, _ := newProvisioner(t, &fakeCSIClient{}, fullSecret())
	req := blockCreateReq()
	req.Protocol = v1alpha1.VolumeProtocolNFS
	if _, err := p.CreateVolume(context.Background(), req); err == nil {
		t.Fatalf("expected error for NFS protocol, got nil")
	}
}

func TestCreateVolumeMissingSecret(t *testing.T) {
	p, _ := newProvisioner(t, &fakeCSIClient{}, nil)
	if _, err := p.CreateVolume(context.Background(), blockCreateReq()); err == nil {
		t.Fatalf("expected error for missing secret, got nil")
	}
}

func TestCreateVolumeMissingVipPool(t *testing.T) {
	secret := fullSecret()
	delete(secret.Data, secretKeyVipPoolName)
	p, _ := newProvisioner(t, &fakeCSIClient{}, secret)
	if _, err := p.CreateVolume(context.Background(), blockCreateReq()); err == nil {
		t.Fatalf("expected error for missing vip pool, got nil")
	}
}

func TestCreateVolumeUnknownProvider(t *testing.T) {
	p, _ := newProvisioner(t, &fakeCSIClient{}, fullSecret())
	req := blockCreateReq()
	req.Provider = "nope"
	if _, err := p.CreateVolume(context.Background(), req); err == nil {
		t.Fatalf("expected error for unknown provider, got nil")
	}
}

func TestCreateVolumeVendorError(t *testing.T) {
	p, _ := newProvisioner(t, &fakeCSIClient{createErr: errors.New("boom")}, fullSecret())
	if _, err := p.CreateVolume(context.Background(), blockCreateReq()); err == nil {
		t.Fatalf("expected vendor error to propagate, got nil")
	}
}

func TestDeleteVolumeSuccess(t *testing.T) {
	p, cli := newProvisioner(t, &fakeCSIClient{}, fullSecret())
	err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "vendor-vol-1", Provider: "vast", Tenant: "acme",
	})
	if err != nil {
		t.Fatalf("DeleteVolume error: %v", err)
	}
	if cli.deleteReq.GetVolumeId() != "vendor-vol-1" {
		t.Errorf("delete volume id = %q, want vendor-vol-1", cli.deleteReq.GetVolumeId())
	}
	if cli.deleteReq.GetSecrets()["username"] != "osac-acme" {
		t.Errorf("delete secrets.username = %q", cli.deleteReq.GetSecrets()["username"])
	}
	if got := cli.deleteReq.GetSecrets()["tenant"]; got != "acme" {
		t.Errorf("delete secrets.tenant = %q, want acme", got)
	}
}

func TestDeleteVolumeNotFoundIsSuccess(t *testing.T) {
	p, _ := newProvisioner(t, &fakeCSIClient{deleteErr: grpcstatus.Error(codes.NotFound, "gone")}, fullSecret())
	if err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "vendor-vol-1", Provider: "vast", Tenant: "acme",
	}); err != nil {
		t.Fatalf("NotFound should be treated as success, got %v", err)
	}
}

func TestDeleteVolumeVendorError(t *testing.T) {
	p, _ := newProvisioner(t, &fakeCSIClient{deleteErr: grpcstatus.Error(codes.Internal, "boom")}, fullSecret())
	if err := p.DeleteVolume(context.Background(), VendorDeleteVolumeRequest{
		VendorVolumeID: "vendor-vol-1", Provider: "vast", Tenant: "acme",
	}); err == nil {
		t.Fatalf("expected vendor error to propagate, got nil")
	}
}

func TestNewVastVendorProvisionerFailFast(t *testing.T) {
	reader := fake.NewClientBuilder().Build()
	if _, err := NewVastVendorProvisioner(reader, "osac-system", nil, ""); err == nil {
		t.Errorf("expected error for empty endpoints")
	}
	if _, err := NewVastVendorProvisioner(reader, "", map[string]string{"vast": "x:50051"}, ""); err == nil {
		t.Errorf("expected error for empty config namespace")
	}
	if _, err := NewVastVendorProvisioner(nil, "osac-system", map[string]string{"vast": "x:50051"}, ""); err == nil {
		t.Errorf("expected error for nil reader")
	}
	if _, err := NewVastVendorProvisioner(reader, "osac-system", map[string]string{"vast": "x:50051"}, ""); err != nil {
		t.Errorf("unexpected error for valid config: %v", err)
	}
}

func TestVastVendorProvisionerEndpointForPrefersScopedBlockRoute(t *testing.T) {
	provisioner := &VastVendorProvisioner{endpoints: map[string]string{
		"vast":       "vast-default.svc:50051",
		"vast/block": "vast-block.svc:50051",
	}}

	endpoint, err := provisioner.endpointFor("vast", v1alpha1.VolumeProtocolBlock)
	if err != nil {
		t.Fatalf("resolve VAST block endpoint: %v", err)
	}
	if endpoint != "vast-block.svc:50051" {
		t.Fatalf("endpoint = %q, want scoped block endpoint", endpoint)
	}
}

func TestVastVendorProvisionerNFSUsesResolvedPreparation(t *testing.T) {
	csiClient := &fakeCSIClient{createResp: vastNFSPreparedVendorResponse()}
	provisioner, _ := newProvisioner(t, csiClient, nil)
	provisioner.endpoints["vast/nfs"] = "nfs.svc:50051"
	config := &VASTNFSConfig{
		ManagementEndpoint: "https://vast-manager.example.com",
		StorageTenant:      "acme-on-vast",
		Username:           "prepared-user",
		Password:           fixtureVendorPreparedPassword,
		RootExport:         "/acme/claas",
		ViewPolicy:         "acme-claas",
		NFSAddress:         "acme-nfs.example.com",
	}
	req := blockCreateReq()
	req.Name = "pvc-n"
	req.Protocol = v1alpha1.VolumeProtocolNFS
	req.NFS = nil
	req.VASTNFSConfig = config

	response, err := provisioner.CreateVolume(t.Context(), req)
	if err != nil {
		t.Fatalf("CreateVolume with resolved preparation: %v", err)
	}
	if response.VendorVolumeID != "pvc-n" || csiClient.createReq == nil {
		t.Fatal("expected the CSI driver response to be returned")
	}
	if csiClient.createReq.Parameters["root_export"] != config.RootExport ||
		csiClient.createReq.Parameters["view_policy"] != config.ViewPolicy ||
		csiClient.createReq.Parameters["vip_pool_fqdn"] != config.NFSAddress {
		t.Fatalf("CSI parameters = %#v", csiClient.createReq.Parameters)
	}
	if _, exists := csiClient.createReq.Parameters["vip_pool_name"]; exists {
		t.Fatal("MVP NFS request must use the configured FQDN, not a VIP pool name")
	}
	if csiClient.createDeadline.IsZero() || !csiClient.createDeadline.After(time.Now()) ||
		time.Until(csiClient.createDeadline) > vastNFSCSIRPCTimeout {
		t.Fatalf("NFS CreateVolume deadline = %v, want a deadline within %s", csiClient.createDeadline, vastNFSCSIRPCTimeout)
	}
	if response.VendorContext["vip_pool_fqdn_random_prefix"] != "false" {
		t.Fatalf("node volume context random-prefix flag = %q, want explicit false", response.VendorContext["vip_pool_fqdn_random_prefix"])
	}
	wantSecrets := map[string]string{
		"username": "prepared-user",
		"password": fixtureVendorPreparedPassword,
		"endpoint": "https://vast-manager.example.com",
		"tenant":   "acme-on-vast",
	}
	assertCSISecretsMatch(t, csiClient.createReq.Secrets, wantSecrets)
}

func vastNFSPreparedVendorResponse() *csi.CreateVolumeResponse {
	return &csi.CreateVolumeResponse{Volume: &csi.Volume{
		VolumeId: "pvc-n",
		VolumeContext: map[string]string{
			"root_export":   "/fixture",
			"view_policy":   "fixture-policy",
			"vip_pool_fqdn": "acme-nfs.example.com",
			"protocol":      "NFS",
		},
	}}
}

func TestVastVendorProvisionerNFSDeleteUsesResolvedPreparation(t *testing.T) {
	csiClient := &fakeCSIClient{}
	provisioner, _ := newProvisioner(t, csiClient, nil)
	provisioner.endpoints["vast/nfs"] = "nfs.svc:50051"
	config := &VASTNFSConfig{
		ManagementEndpoint: "https://vast-manager.example.com",
		StorageTenant:      "acme-on-vast",
		Username:           "prepared-user",
		Password:           fixtureVendorPreparedPassword,
	}

	err := provisioner.DeleteVolume(t.Context(), VendorDeleteVolumeRequest{
		Name:           "volume-1",
		VendorVolumeID: "vast-volume-1",
		Provider:       "vast",
		Protocol:       v1alpha1.VolumeProtocolNFS,
		Tenant:         "acme",
		VASTNFSConfig:  config,
	})
	if err != nil {
		t.Fatalf("DeleteVolume with resolved preparation: %v", err)
	}
	if csiClient.deleteDeadline.IsZero() || !csiClient.deleteDeadline.After(time.Now()) ||
		time.Until(csiClient.deleteDeadline) > vastNFSCSIRPCTimeout {
		t.Fatalf("NFS DeleteVolume deadline = %v, want a deadline within %s", csiClient.deleteDeadline, vastNFSCSIRPCTimeout)
	}
	if csiClient.deleteReq == nil || csiClient.deleteReq.GetVolumeId() != "vast-volume-1" {
		t.Fatal("expected DeleteVolume to use the persisted vendor volume ID")
	}
	wantSecrets := map[string]string{
		"username": "prepared-user",
		"password": fixtureVendorPreparedPassword,
		"endpoint": "https://vast-manager.example.com",
		"tenant":   "acme-on-vast",
	}
	assertCSISecretsMatch(t, csiClient.deleteReq.Secrets, wantSecrets)
}

func assertCSISecretsMatch(t *testing.T, got, want map[string]string) {
	t.Helper()
	for key, wantValue := range want {
		gotValue, exists := got[key]
		if !exists {
			t.Errorf("CSI secret key %q is missing", key)
			continue
		}
		if gotValue != wantValue {
			t.Errorf("CSI secret %q does not match the expected value", key)
		}
	}
	for key := range got {
		if _, exists := want[key]; !exists {
			t.Errorf("unexpected CSI secret key %q", key)
		}
	}
}

func TestValidateVASTNFSConfigForCreateRequiresNFSAddress(t *testing.T) {
	config := &VASTNFSConfig{
		ManagementEndpoint: "https://vast-manager.example.com",
		StorageTenant:      "acme-on-vast",
		Username:           "prepared-user",
		Password:           fixtureVendorPreparedPassword,
		RootExport:         "/acme/claas",
		ViewPolicy:         "acme-claas",
	}
	if err := validateVASTNFSConfigForCreate(config); err == nil {
		t.Fatal("expected missing NFS address to be rejected")
	}
}

func TestToCSIAccessMode(t *testing.T) {
	cases := map[v1alpha1.VolumeAccessMode]csi.VolumeCapability_AccessMode_Mode{
		v1alpha1.VolumeAccessModeReadWriteOnce:    csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
		v1alpha1.VolumeAccessModeReadWriteOncePod: csi.VolumeCapability_AccessMode_SINGLE_NODE_SINGLE_WRITER,
		v1alpha1.VolumeAccessModeReadOnlyMany:     csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY,
		v1alpha1.VolumeAccessModeReadWriteMany:    csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
	}
	for mode, want := range cases {
		if got := toCSIAccessMode(mode); got != want {
			t.Errorf("toCSIAccessMode(%q) = %v, want %v", mode, got, want)
		}
	}
}
