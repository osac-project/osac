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
	"fmt"
	"maps"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// bytesPerGiB converts the Volume spec's GiB size to the CSI capacity in bytes.
const bytesPerGiB = 1024 * 1024 * 1024

const storageProviderVAST = "vast"

// Hub Secret keys (Secret "vast-tenant-config-<tenant>-<backend_id>"), populated during VAST
// tenant onboarding. Kept in sync with the reader in osac-aap's vast_storage
// role (read_tenant_credentials.yaml).
const (
	secretKeyManagerUsername = "tenant_manager_username"
	secretKeyManagerPassword = "tenant_manager_password"
	secretKeyVastEndpoint    = "vast_endpoint"
	secretKeyVipPoolName     = "vip_pool_name"
	secretKeyVipPoolFQDN     = "vip_pool_fqdn"
	secretKeyTenantUIDHash   = "tenant_uid_hash"
)

// vendorContextBackendIDKey records, in a volume's VendorContext, the backend
// whose hub Secret created it, so later calls use the same credentials even
// after the tenant gains another VAST backend. The CSI driver forwards this
// metadata with the rest of the volume context.
const vendorContextBackendIDKey = "osac.backend-id"

// vendorCSIClient is the subset of the CSI controller service the provisioner
// uses. csi.ControllerClient (over a real gRPC connection) satisfies it, and
// tests substitute an in-memory fake.
type vendorCSIClient interface {
	CreateVolume(ctx context.Context, in *csi.CreateVolumeRequest, opts ...grpc.CallOption) (*csi.CreateVolumeResponse, error)
	DeleteVolume(ctx context.Context, in *csi.DeleteVolumeRequest, opts ...grpc.CallOption) (*csi.DeleteVolumeResponse, error)
}

// vendorDialer opens a connection to a vendor CSI controller endpoint and
// returns a client plus a close function. It is a seam for testing: production
// uses dialVendorController; tests inject a fake.
type vendorDialer func(ctx context.Context, endpoint string) (vendorCSIClient, func() error, error)

// VastVendorProvisioner is the production VendorProvisioner. It provisions
// volumes by calling a vendor CSI controller (deployed per backend, e.g. the
// VAST CSI controller) directly over gRPC, passing per-tenant credentials in
// the CSI secrets field. The per-tenant credentials and VAST-side resource
// references are read from the tenant's hub Secret
// ("vast-tenant-config-<tenant>-<backend_id>") created during tenant onboarding.
//
// Only block volumes are implemented today. The exact CSI CreateVolume contract
// is verified against the upstream VAST CSI driver at the tag this deployment
// pins (docker.io/vastdataorg/csi:v2.6.5):
//
//	https://github.com/vast-data/vast-csi/blob/v2.6.5/vast_csi/builders/block.py
//
// The block builder requires the "subsystem" parameter (the VAST view, created
// during onboarding and named "view-<tenant>-<uid_hash>-<tier>"), a VIP pool,
// and username/password/endpoint in secrets. NFS uses a different parameter set
// (root_export + view_policy) and is not implemented here yet.
type VastVendorProvisioner struct {
	// reader is the manager's uncached API reader. It lists Secrets only in
	// configNamespace using tenant and provider label selectors.
	reader client.Reader
	// configNamespace is where the hub "vast-tenant-config-<tenant>-<backend_id>" Secrets
	// live (OSAC_STORAGE_CONFIG_NAMESPACE).
	configNamespace string
	// endpoints maps a provider routing key to its vendor CSI controller gRPC
	// endpoint (e.g. "vast" -> "vast-csi-controller.osac-csi-backends.svc:50051").
	endpoints map[string]string
	dial      vendorDialer
}

// NewVastVendorProvisioner constructs a VastVendorProvisioner and fails fast on
// invalid configuration: at least one provider->endpoint mapping is required so
// the operator errors loudly at startup rather than running degraded and
// leaving volumes stuck in Progressing.
func NewVastVendorProvisioner(reader client.Reader, configNamespace string, endpoints map[string]string) (*VastVendorProvisioner, error) {
	if reader == nil {
		return nil, fmt.Errorf("client reader is required")
	}
	if configNamespace == "" {
		return nil, fmt.Errorf("storage config namespace is required")
	}
	if len(endpoints) == 0 {
		return nil, fmt.Errorf("at least one vendor controller endpoint (provider=endpoint) must be configured")
	}
	return &VastVendorProvisioner{
		reader:          reader,
		configNamespace: configNamespace,
		endpoints:       endpoints,
		dial:            dialVendorController,
	}, nil
}

// tenantCreds holds the per-tenant values read from the hub Secret.
type tenantCreds struct {
	username     string
	password     string
	vastEndpoint string
	vipPoolName  string
	vipPoolFQDN  string
	uidHash      string
	// backendID is the hub Secret's storage-backend-id label.
	backendID string
}

// CreateVolume provisions a block volume on the vendor array. It reads the
// per-tenant credentials/config from the hub Secret, resolves the vendor
// controller endpoint from the provider name, and issues a CSI CreateVolume with
// the credentials in the secrets field. CSI CreateVolume is idempotent, so a
// retried call for an existing volume returns that volume rather than erroring.
func (p *VastVendorProvisioner) CreateVolume(ctx context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error) {
	if req.Protocol != v1alpha1.VolumeProtocolBlock {
		return VendorCreateVolumeResponse{}, fmt.Errorf(
			"vendor provisioner supports only block volumes; protocol %q is not yet implemented", req.Protocol)
	}

	endpoint, err := p.endpointFor(req.Provider)
	if err != nil {
		return VendorCreateVolumeResponse{}, err
	}
	backendID := req.vastCreateBackendID
	if backendID == "" {
		backendID = req.VendorContext[vendorContextBackendIDKey]
	}
	creds, err := p.readTenantCreds(ctx, req.Tenant, backendID)
	if err != nil {
		return VendorCreateVolumeResponse{}, err
	}

	cli, closeConn, err := p.dial(ctx, endpoint)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("dial vendor controller %q: %w", endpoint, err)
	}
	defer func() { _ = closeConn() }()

	// The VAST view (NVMe subsystem) is created during onboarding and named
	// "view-<tenant>-<uid_hash>-<tier>" (see osac-aap vast_storage
	// ensure_storage_class). The operator references it by name; it does not
	// create it.
	subsystem := fmt.Sprintf("view-%s-%s-%s", req.Tenant, creds.uidHash, req.Tier)

	// Topology is not forwarded to AccessibilityRequirements because VAST is
	// network-attached storage; node-local placement is only relevant for LVMS.
	csiReq := &csi.CreateVolumeRequest{
		Name:               req.Name,
		CapacityRange:      &csi.CapacityRange{RequiredBytes: req.SizeGiB * bytesPerGiB},
		VolumeCapabilities: []*csi.VolumeCapability{blockVolumeCapability(req.AccessMode)},
		Parameters: map[string]string{
			"subsystem":   subsystem,
			"tenant_name": req.Tenant,
		},
		Secrets: map[string]string{
			"username": creds.username,
			"password": creds.password,
			"endpoint": creds.vastEndpoint,
			"tenant":   req.Tenant,
		},
	}
	creds.applyVipPool(csiReq.Parameters)

	if req.checkpointVASTCreate != nil {
		if err := req.checkpointVASTCreate(creds.backendID); err != nil {
			return VendorCreateVolumeResponse{}, err
		}
	}
	resp, err := cli.CreateVolume(ctx, csiReq)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("vendor CreateVolume for %q: %w", req.Name, err)
	}
	vol := resp.GetVolume()
	if vol == nil || vol.GetVolumeId() == "" {
		return VendorCreateVolumeResponse{}, fmt.Errorf("vendor CreateVolume for %q returned no volume id", req.Name)
	}

	// ControllerPublishVolume needs the same subsystem/tenant_name/vip_pool_* parameters
	// CreateVolume used -- csiReq.Parameters already has exactly those, so copy it rather than
	// re-deriving a second set that could drift out of sync, and add the backend ID.
	vendorContext := maps.Clone(csiReq.Parameters)
	if creds.backendID != "" {
		vendorContext[vendorContextBackendIDKey] = creds.backendID
	}
	return VendorCreateVolumeResponse{
		VendorVolumeID: vol.GetVolumeId(),
		Protocol:       string(v1alpha1.VolumeProtocolBlock),
		VendorContext:  vendorContext,
	}, nil
}

// DeleteVolume deprovisions the vendor volume. CSI DeleteVolume is idempotent:
// a NotFound response is treated as success so a retried delete of an
// already-removed volume does not block finalizer removal.
func (p *VastVendorProvisioner) DeleteVolume(ctx context.Context, req VendorDeleteVolumeRequest) error {
	endpoint, err := p.endpointFor(req.Provider)
	if err != nil {
		return err
	}
	creds, err := p.readTenantCreds(ctx, req.Tenant, req.VendorContext[vendorContextBackendIDKey])
	if err != nil {
		return err
	}

	cli, closeConn, err := p.dial(ctx, endpoint)
	if err != nil {
		return fmt.Errorf("dial vendor controller %q: %w", endpoint, err)
	}
	defer func() { _ = closeConn() }()

	_, err = cli.DeleteVolume(ctx, &csi.DeleteVolumeRequest{
		VolumeId: req.VendorVolumeID,
		Secrets: map[string]string{
			"username": creds.username,
			"password": creds.password,
			"endpoint": creds.vastEndpoint,
			"tenant":   req.Tenant,
		},
	})
	if err != nil {
		if grpcstatus.Code(err) == codes.NotFound {
			return nil
		}
		return fmt.Errorf("vendor DeleteVolume for %q: %w", req.VendorVolumeID, err)
	}
	return nil
}

// endpointFor resolves the vendor controller endpoint for a provider name.
func (p *VastVendorProvisioner) endpointFor(provider string) (string, error) {
	if provider == "" {
		return "", fmt.Errorf("volume has no resolved provider; cannot select a vendor controller")
	}
	endpoint, ok := p.endpoints[provider]
	if !ok {
		return "", fmt.Errorf("no vendor controller endpoint configured for provider %q", provider)
	}
	return endpoint, nil
}

// readTenantCreds reads and validates the tenant's VAST hub Secret. osac-aap
// writes one per backend ("vast-tenant-config-<tenant>-<backend_id>"), found
// here by its labels. A volume that recorded its backend selects that Secret;
// otherwise a tenant with more than one VAST backend is rejected.
func (p *VastVendorProvisioner) readTenantCreds(ctx context.Context, tenant, backendID string) (tenantCreds, error) {
	if tenant == "" {
		return tenantCreds{}, fmt.Errorf("volume has no tenant annotation; cannot select vendor credentials")
	}
	selector := client.MatchingLabels{
		osacTenantKey:            tenant,
		osacStorageProviderLabel: storageProviderVAST,
	}
	if backendID != "" {
		selector[osacStorageBackendIDLabel] = backendID
	}
	secrets := &corev1.SecretList{}
	if err := p.reader.List(ctx, secrets, client.InNamespace(p.configNamespace), selector); err != nil {
		return tenantCreds{}, fmt.Errorf("list VAST hub secrets for tenant %q in %s: %w", tenant, p.configNamespace, err)
	}
	switch len(secrets.Items) {
	case 0:
		if backendID != "" {
			return tenantCreds{}, fmt.Errorf("no VAST hub secret for tenant %q and backend %q in %s",
				tenant, backendID, p.configNamespace)
		}
		return tenantCreds{}, fmt.Errorf("no VAST hub secret for tenant %q in %s", tenant, p.configNamespace)
	case 1:
	default:
		if backendID != "" {
			return tenantCreds{}, fmt.Errorf("multiple VAST hub secrets for tenant %q and backend %q in %s",
				tenant, backendID, p.configNamespace)
		}
		return tenantCreds{}, fmt.Errorf("multiple VAST hub secrets for tenant %q in %s; a backend ID is required",
			tenant, p.configNamespace)
	}
	secret := &secrets.Items[0]
	name := secret.Name

	creds := tenantCreds{
		username:     string(secret.Data[secretKeyManagerUsername]),
		password:     string(secret.Data[secretKeyManagerPassword]),
		vastEndpoint: string(secret.Data[secretKeyVastEndpoint]),
		vipPoolName:  string(secret.Data[secretKeyVipPoolName]),
		vipPoolFQDN:  string(secret.Data[secretKeyVipPoolFQDN]),
		uidHash:      string(secret.Data[secretKeyTenantUIDHash]),
		backendID:    secret.Labels[osacStorageBackendIDLabel],
	}
	if creds.username == "" || creds.password == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s/%s missing manager credentials", p.configNamespace, name)
	}
	if creds.vastEndpoint == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, secretKeyVastEndpoint)
	}
	if creds.vipPoolName == "" && creds.vipPoolFQDN == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s/%s missing a VIP pool (%s or %s)",
			p.configNamespace, name, secretKeyVipPoolName, secretKeyVipPoolFQDN)
	}
	if creds.uidHash == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, secretKeyTenantUIDHash)
	}
	return creds, nil
}

// applyVipPool sets the VIP pool CSI parameter, preferring the FQDN form when
// present (matching the StorageClass parameters osac-aap emits today).
func (c tenantCreds) applyVipPool(params map[string]string) {
	if c.vipPoolFQDN != "" {
		params["vip_pool_fqdn"] = c.vipPoolFQDN
		return
	}
	params["vip_pool_name"] = c.vipPoolName
}

// blockVolumeCapability builds a block CSI volume capability from the CRD access
// mode.
func blockVolumeCapability(mode v1alpha1.VolumeAccessMode) *csi.VolumeCapability {
	return &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: toCSIAccessMode(mode)},
	}
}

// toCSIAccessMode maps the CRD access mode to the CSI access mode enum.
func toCSIAccessMode(mode v1alpha1.VolumeAccessMode) csi.VolumeCapability_AccessMode_Mode {
	switch mode {
	case v1alpha1.VolumeAccessModeReadWriteOnce:
		return csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER
	case v1alpha1.VolumeAccessModeReadWriteOncePod:
		return csi.VolumeCapability_AccessMode_SINGLE_NODE_SINGLE_WRITER
	case v1alpha1.VolumeAccessModeReadOnlyMany:
		return csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY
	case v1alpha1.VolumeAccessModeReadWriteMany:
		return csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER
	default:
		return csi.VolumeCapability_AccessMode_UNKNOWN
	}
}

// dialVendorController is the production vendorDialer. The vendor CSI controllers
// are reached over plaintext in-cluster gRPC (same trust model as the CSI
// driver's node-plugin proxy).
func dialVendorController(_ context.Context, endpoint string) (vendorCSIClient, func() error, error) {
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, err
	}
	return csi.NewControllerClient(conn), conn.Close, nil
}
