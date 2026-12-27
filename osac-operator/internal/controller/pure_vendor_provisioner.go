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
	"fmt"
	"math"
	"time"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// Hub Secret keys (Secret "pure-tenant-config-<tenant>"), populated
// during Pure FlashBlade tenant onboarding. Kept in sync with the writer in
// osac-aap's pure_storage role (setup.yaml).
const (
	pureSecretKeyRealmName             = "realm_name"
	pureSecretKeyNFSServer             = "nfs_server"
	pureSecretKeyNFSPolicy             = "nfs_policy"
	pureSecretKeyCSIControllerEndpoint = "csi_controller_endpoint"
	pureSecretKeyTenantUIDHash         = "tenant_uid_hash"
)

// pureControllerEndpointContextKey records, in Volume.Status.VendorContext, the
// tenant controller that created the volume. Deletion must dial that controller
// rather than the tenant's current one: onboarding a tenant onto another backend
// or Realm rewrites the hub Secret's endpoint, so asking the new controller to
// delete an old volume id answers NotFound, which this provisioner treats as
// success and would leave the filesystem behind on the previous array.
const pureControllerEndpointContextKey = "pure_controller_endpoint"

// pureAllocationRealmContextKey records the Realm a volume was created on. The
// controller endpoint alone cannot identify the allocation: the Service name
// derives from the tenant name only, so a replacement controller for another
// Realm reuses the same address. Deletion compares the recorded Realm with the
// tenant's current one and refuses to confirm deletion when they differ,
// because the old filesystem can only be removed with the old allocation's
// credentials.
const pureAllocationRealmContextKey = "pure_allocation_realm"

const storageProviderPure = "pure"

// pureCSIOperationTimeout bounds each Pure CSI RPC. The reconcile context has
// no deadline of its own, so without this a CSI controller that accepts the
// connection but never answers blocks the Volume until the context is
// canceled, stalling both provisioning and cleanup.
const pureCSIOperationTimeout = 5 * time.Minute

// ErrPureTenantConfig marks a failure before the CSI RPC: reading or
// validating the per-tenant hub Secret, or dialing the per-tenant controller.
// The Volume reconciler treats these separately from CSI failures because a
// preflight failure says nothing about whether an earlier create reached the
// array.
var ErrPureTenantConfig = errors.New("pure tenant configuration")

// pureVendorDialer opens a connection to a per-tenant Pure CSI controller
// endpoint and returns a client plus a close function. Production uses
// dialPureVendorController; tests inject a fake.
type pureVendorDialer func(ctx context.Context, endpoint string) (vendorCSIClient, func() error, error)

// PureVendorProvisioner is the production VendorProvisioner for Pure FlashBlade.
// It provisions volumes by calling a per-tenant Portworx CSI controller over gRPC.
//
// Per-tenant controller model:
// Each tenant gets its own Portworx controller Deployment, created during
// onboarding and recorded in the hub Secret's "csi_controller_endpoint" field.
// The controller is provisioned with the tenant's realm-scoped credentials at
// startup via px-pure-secret; Portworx ignores per-request CSI secrets, so this
// provisioner passes no credentials in the CreateVolume/DeleteVolume calls.
//
// Only NFS volumes are implemented. The CSI contract is verified against the
// Portworx Pure CSI driver (docker.io/portworx/px-pure-csi-driver:26.3.0):
//
//	https://github.com/purestorage/purestorage.csi.driver
//
// NFS parameters: "backend: pure_file", "pure_nfs_server", "pure_nfs_policy",
// and "pure_fb_hard_limit_enabled: true".
type PureVendorProvisioner struct {
	// reader reads the per-tenant hub Secret. The operator already has
	// cluster-wide secret read via its manager ClusterRole, so no extra RBAC is
	// required.
	reader client.Reader
	// configNamespace is where the hub "pure-tenant-config-<tenant>" Secrets
	// live (OSAC_STORAGE_CONFIG_NAMESPACE).
	configNamespace string
	dial            pureVendorDialer
}

// NewPureVendorProvisioner constructs a PureVendorProvisioner and fails fast on
// invalid configuration.
func NewPureVendorProvisioner(reader client.Reader, configNamespace string) (*PureVendorProvisioner, error) {
	if reader == nil {
		return nil, fmt.Errorf("client reader is required")
	}
	if configNamespace == "" {
		return nil, fmt.Errorf("storage config namespace is required")
	}
	return &PureVendorProvisioner{
		reader:          reader,
		configNamespace: configNamespace,
		dial:            dialPureVendorController,
	}, nil
}

// pureTenantConfig holds the per-tenant values read from the hub Secret.
type pureTenantConfig struct {
	realmName             string
	nfsServer             string
	nfsPolicy             string
	csiControllerEndpoint string
	uidHash               string
}

// ValidateTenantConfig reads and validates the tenant's hub Secret without
// contacting the vendor. The Volume controller calls it before it records a
// create-intent checkpoint, so a tenant whose configuration is missing or
// incomplete fails before that checkpoint exists. Errors carry
// ErrPureTenantConfig so the caller classifies them as preflight failures.
func (p *PureVendorProvisioner) ValidateTenantConfig(ctx context.Context, tenant string) error {
	if _, err := p.readTenantConfig(ctx, tenant); err != nil {
		return fmt.Errorf("%w: %w", ErrPureTenantConfig, err)
	}
	return nil
}

// CreateVolume provisions an NFS volume on the Pure FlashBlade. It reads the
// per-tenant config from the hub Secret (including the per-tenant controller
// endpoint), dials that controller, and issues a CSI CreateVolume with NFS
// parameters. CSI CreateVolume is idempotent, so a retried call for an existing
// volume returns that volume rather than erroring.
func (p *PureVendorProvisioner) CreateVolume(ctx context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error) {
	if req.Protocol != v1alpha1.VolumeProtocolNFS {
		return VendorCreateVolumeResponse{}, fmt.Errorf(
			"vendor provisioner supports only NFS volumes; protocol %q is not yet implemented", req.Protocol)
	}

	// Reject sizes whose byte count would overflow int64 before multiplying.
	// The Volume CRD does not cap spec.sizeGiB, and a wrapped RequiredBytes
	// would ask the backend for a much smaller volume than recorded.
	const maxSizeGiB = math.MaxInt64 / bytesPerGiB
	if req.SizeGiB > maxSizeGiB {
		return VendorCreateVolumeResponse{}, fmt.Errorf(
			"volume %q requests %d GiB, exceeding the CSI capacity limit of %d GiB",
			req.Name, req.SizeGiB, int64(maxSizeGiB))
	}

	cfg, err := p.readTenantConfig(ctx, req.Tenant)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("%w: %w", ErrPureTenantConfig, err)
	}

	cli, closeConn, err := p.dial(ctx, cfg.csiControllerEndpoint)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("%w: dial vendor controller: %w", ErrPureTenantConfig, err)
	}
	defer func() {
		if closeErr := closeConn(); closeErr != nil {
			ctrllog.FromContext(ctx).Error(closeErr, "close vendor controller connection", "volume", req.Name)
		}
	}()

	// Portworx Pure CSI driver parameters for NFS file volumes
	csiReq := &csi.CreateVolumeRequest{
		Name:               req.Name,
		CapacityRange:      &csi.CapacityRange{RequiredBytes: req.SizeGiB * bytesPerGiB},
		VolumeCapabilities: []*csi.VolumeCapability{nfsVolumeCapability(req.AccessMode)},
		Parameters: map[string]string{
			"backend":                    "pure_file",
			"pure_nfs_server":            cfg.nfsServer,
			"pure_nfs_policy":            cfg.nfsPolicy,
			"pure_fb_hard_limit_enabled": "true",
		},
		// Portworx reads credentials from px-pure-secret at startup,
		// not from per-request CSI secrets. Pass empty secrets map.
		Secrets: map[string]string{},
	}

	callCtx, cancel := context.WithTimeout(ctx, pureCSIOperationTimeout)
	defer cancel()
	resp, err := cli.CreateVolume(callCtx, csiReq)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("vendor CreateVolume for %q: %w", req.Name, err)
	}
	vol := resp.GetVolume()
	if vol == nil || vol.GetVolumeId() == "" {
		// A successful response with no volume id proves the call reached the
		// array, but the operator cannot identify the filesystem for cleanup.
		// Mark it unresolved so deletion retains the finalizer instead of
		// dropping it and orphaning the filesystem.
		return VendorCreateVolumeResponse{}, fmt.Errorf(
			"%w: vendor CreateVolume for %q returned no volume id",
			ErrVendorCreateOutcomeUnknown, req.Name)
	}

	// NodeStageVolume needs the same parameters CreateVolume used, so they are
	// replayed from VendorContext. The endpoint of the controller that actually
	// created the volume is recorded with them, so deletion still finds the right
	// array after a backend or Realm move rewrites the hub Secret.
	vendorContext := make(map[string]string, len(csiReq.Parameters)+1)
	for key, value := range csiReq.Parameters {
		vendorContext[key] = value
	}
	vendorContext[pureControllerEndpointContextKey] = cfg.csiControllerEndpoint
	vendorContext[pureAllocationRealmContextKey] = cfg.realmName

	return VendorCreateVolumeResponse{
		VendorVolumeID: vol.GetVolumeId(),
		Protocol:       string(v1alpha1.VolumeProtocolNFS),
		VendorContext:  vendorContext,
	}, nil
}

// DeleteVolume deprovisions the Pure FlashBlade volume. CSI DeleteVolume is
// idempotent: a NotFound response is treated as success so a retried delete of
// an already-removed volume does not block finalizer removal.
//
// The RPC goes to the controller recorded when the volume was created, so a
// NotFound means the array holding the filesystem already removed it. The
// tenant's current endpoint is only a fallback for volumes created before that
// identity was recorded; after a backend or Realm move it names a different
// controller that has never seen this volume id.
func (p *PureVendorProvisioner) DeleteVolume(ctx context.Context, req VendorDeleteVolumeRequest) error {
	cfg, err := p.readTenantConfig(ctx, req.Tenant)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPureTenantConfig, err)
	}

	// A tenant may be re-onboarded onto another backend or Realm while its
	// volumes still exist. The replacement controller answers on the same
	// address, so confirm the allocation before trusting its NotFound.
	if recordedRealm := req.VendorContext[pureAllocationRealmContextKey]; recordedRealm != "" && recordedRealm != cfg.realmName {
		return fmt.Errorf(
			"%w: volume %q was created on Realm %q but tenant %q now resolves to Realm %q; "+
				"delete the filesystem on the original array before removing the volume",
			ErrPureTenantConfig, req.VendorVolumeID, recordedRealm, req.Tenant, cfg.realmName)
	}

	endpoint := req.VendorContext[pureControllerEndpointContextKey]
	if endpoint == "" {
		endpoint = cfg.csiControllerEndpoint
	}

	cli, closeConn, err := p.dial(ctx, endpoint)
	if err != nil {
		return fmt.Errorf("%w: dial vendor controller: %w", ErrPureTenantConfig, err)
	}
	defer func() {
		if closeErr := closeConn(); closeErr != nil {
			ctrllog.FromContext(ctx).Error(closeErr, "close vendor controller connection", "volumeID", req.VendorVolumeID)
		}
	}()

	// No per-request secrets
	callCtx, cancel := context.WithTimeout(ctx, pureCSIOperationTimeout)
	defer cancel()
	_, err = cli.DeleteVolume(callCtx, &csi.DeleteVolumeRequest{
		VolumeId: req.VendorVolumeID,
		Secrets:  map[string]string{},
	})
	if err != nil {
		if grpcstatus.Code(err) == codes.NotFound {
			return nil
		}
		return fmt.Errorf("vendor DeleteVolume for %q: %w", req.VendorVolumeID, err)
	}
	return nil
}

// readTenantConfig reads and validates the per-tenant hub Secret.
func (p *PureVendorProvisioner) readTenantConfig(ctx context.Context, tenant string) (pureTenantConfig, error) {
	if tenant == "" {
		return pureTenantConfig{}, fmt.Errorf("volume has no tenant annotation; cannot select vendor configuration")
	}
	name := fmt.Sprintf("pure-tenant-config-%s", tenant)
	secret := &corev1.Secret{}
	if err := p.reader.Get(ctx, client.ObjectKey{Namespace: p.configNamespace, Name: name}, secret); err != nil {
		return pureTenantConfig{}, fmt.Errorf("read hub secret %s/%s: %w", p.configNamespace, name, err)
	}

	cfg := pureTenantConfig{
		realmName:             string(secret.Data[pureSecretKeyRealmName]),
		nfsServer:             string(secret.Data[pureSecretKeyNFSServer]),
		nfsPolicy:             string(secret.Data[pureSecretKeyNFSPolicy]),
		csiControllerEndpoint: string(secret.Data[pureSecretKeyCSIControllerEndpoint]),
		uidHash:               string(secret.Data[pureSecretKeyTenantUIDHash]),
	}
	if cfg.realmName == "" {
		return pureTenantConfig{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, pureSecretKeyRealmName)
	}
	if cfg.nfsServer == "" {
		return pureTenantConfig{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, pureSecretKeyNFSServer)
	}
	if cfg.nfsPolicy == "" {
		return pureTenantConfig{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, pureSecretKeyNFSPolicy)
	}
	if cfg.csiControllerEndpoint == "" {
		return pureTenantConfig{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, pureSecretKeyCSIControllerEndpoint)
	}
	if cfg.uidHash == "" {
		return pureTenantConfig{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, pureSecretKeyTenantUIDHash)
	}
	return cfg, nil
}

// dialPureVendorController is the production pureVendorDialer. Per-tenant Pure
// controllers are reached over plaintext in-cluster gRPC.
//
// grpc.NewClient connects lazily, so the connection is established here, before
// any request is built. A caller that gets a client knows its request can be
// sent; a caller that gets ErrVendorControllerUnreachable knows nothing was.
func dialPureVendorController(ctx context.Context, endpoint string) (vendorCSIClient, func() error, error) {
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, vendorControllerConnectTimeout)
	defer cancel()
	conn.Connect()
	for state := conn.GetState(); state != connectivity.Ready; state = conn.GetState() {
		if state == connectivity.TransientFailure || !conn.WaitForStateChange(ctx, state) {
			closeVendorConnection(ctx, conn.Close)
			return nil, nil, ErrVendorControllerUnreachable
		}
	}
	return csi.NewControllerClient(conn), conn.Close, nil
}

// nfsVolumeCapability builds an NFS CSI volume capability from the CRD access mode.
func nfsVolumeCapability(mode v1alpha1.VolumeAccessMode) *csi.VolumeCapability {
	return &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Mount{
			Mount: &csi.VolumeCapability_MountVolume{
				FsType: "nfs",
			},
		},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: toCSIAccessMode(mode)},
	}
}
