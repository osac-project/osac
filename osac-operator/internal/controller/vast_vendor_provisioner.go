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
	"maps"
	"strings"
	"time"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	grpcstatus "google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/api/volumecontext"
)

// bytesPerGiB converts the Volume spec's GiB size to the CSI capacity in bytes.
const bytesPerGiB = 1024 * 1024 * 1024

// maxCapacityGiB is the largest requested capacity that can be converted to
// bytes without overflowing the signed CSI capacity field.
const maxCapacityGiB = (1<<63 - 1) / bytesPerGiB

// vastNFSCSIRPCTimeout bounds NFS controller RPCs so a stalled backend cannot
// hold a reconcile worker until the proxy's connection idle timeout.
const vastNFSCSIRPCTimeout = 2 * time.Minute

// Hub Secret keys (Secret "vast-tenant-config-<tenant>"), populated during VAST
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

// vastNFSDeletionFallbackConfigMessage is the fixed text reported when the
// VAST driver's local deletion fallback has an invalid deletionViewPolicy
// configuration. It carries no vendor text, so it is safe to surface outside
// the operator.
const vastNFSDeletionFallbackConfigMessage = "VAST NFS deletion fallback is not configured correctly; check deletionViewPolicy and the VAST controller logs"

// ErrVendorNFSDeletionFallbackConfig reports that the VAST driver's local
// deletion fallback could not use its configured deletionViewPolicy.
var ErrVendorNFSDeletionFallbackConfig = errors.New(vastNFSDeletionFallbackConfigMessage)

// ErrVendorControllerEndpointNotConfigured means the operator has no route for
// the requested provider/protocol. The route may be added in configuration and
// should therefore be retried rather than making the Volume terminally Failed.
var ErrVendorControllerEndpointNotConfigured = errors.New("vendor controller endpoint is not configured")

// ErrVendorControllerUnreachable means no connection to the vendor controller
// could be established, so no request was sent to it and the backend is
// unchanged. The controller may come back and the call should be retried.
var ErrVendorControllerUnreachable = errors.New("vendor controller is unreachable")

// vendorControllerConnectTimeout bounds the wait for a vendor controller
// connection to become ready.
const vendorControllerConnectTimeout = 5 * time.Second

// ErrVendorCreateOutcomeUnknown means the CSI controller returned success but
// did not provide the identifier required for later cleanup. A retry can recover
// it through CSI name-based idempotency only while the request configuration is
// unchanged; deletion remains blocked because the Volume does not pin that
// configuration yet.
var ErrVendorCreateOutcomeUnknown = errors.New("vendor CreateVolume outcome is unknown")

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
type vendorDialer func(ctx context.Context, endpoint string, protocol v1alpha1.VolumeProtocol) (vendorCSIClient, func() error, error)

// VastVendorProvisioner is the production VendorProvisioner. It provisions
// volumes by calling a vendor CSI controller (deployed per backend, e.g. the
// VAST CSI controller) directly over gRPC, passing per-tenant credentials in
// the CSI secrets field. Block volumes and the legacy NFS path read credentials
// from the hub Secret "vast-tenant-config-<tenant>". Endpoint-only OSAC-managed
// NFS receives validated preparation resolved by VolumeReconciler and keeps it
// in memory through the vendor request.
//
// VAST runs one plugin type per controller process, so block and NFS volumes go
// to separate controller instances. The CSI CreateVolume contract is verified
// against the upstream VAST CSI driver at the tag this deployment pins
// (docker.io/vastdataorg/csi:v2.6.8):
//
//	https://github.com/vast-data/vast-csi/blob/v2.6.8/vast_csi/builders/block.py
//	https://github.com/vast-data/vast-csi/blob/v2.6.8/vast_csi/builders/nfs.py
//
// The block builder requires the "subsystem" parameter (the VAST view, created
// during onboarding and named "view-<tenant>-<uid_hash>-<tier>"), a VIP pool,
// and username/password/endpoint in secrets. The NFS builder requires
// root_export and view_policy plus a VIP pool, which the caller supplies in
// VendorCreateVolumeRequest.NFS.
type VastVendorProvisioner struct {
	// reader reads hub preparation Secrets in configNamespace.
	reader client.Reader
	// configNamespace is the hub storage config namespace
	// (OSAC_STORAGE_CONFIG_NAMESPACE).
	configNamespace string
	// endpoints maps a routing key to a vendor CSI controller gRPC endpoint.
	// Keys are "<provider>/<protocol>" (e.g. "vast/nfs"); a bare "<provider>"
	// key is accepted for block volumes.
	endpoints map[string]string
	nfsCAFile string
	dial      vendorDialer
}

// nfsVendorContextKeys lists the vendor volume_context keys the guest node
// plugin needs to mount an NFS volume without calling VMS. Everything else the
// vendor returns (view, quota and tenant identifiers, the view policy) stays on
// the hub.
var nfsVendorContextKeys = []string{
	"root_export",
	"vip_pool_fqdn",
	"vip_pool_fqdn_random_prefix",
	"mount_options",
	"snapshot_base_path",
}

// NewVastVendorProvisioner constructs a VastVendorProvisioner and fails fast on
// invalid configuration: at least one provider->endpoint mapping is required so
// the operator errors loudly at startup rather than running degraded and
// leaving volumes stuck in Progressing.
func NewVastVendorProvisioner(reader client.Reader, configNamespace string, endpoints map[string]string, nfsCAFile string) (*VastVendorProvisioner, error) {
	if reader == nil {
		return nil, fmt.Errorf("client reader is required")
	}
	if configNamespace == "" {
		return nil, fmt.Errorf("storage config namespace is required")
	}
	if len(endpoints) == 0 {
		return nil, fmt.Errorf("at least one vendor controller endpoint (provider=endpoint) must be configured")
	}
	provisioner := &VastVendorProvisioner{
		reader:          reader,
		configNamespace: configNamespace,
		endpoints:       endpoints,
		nfsCAFile:       nfsCAFile,
	}
	provisioner.dial = provisioner.dialVendorController
	return provisioner, nil
}

// tenantCreds holds the per-tenant values read from the hub Secret.
type tenantCreds struct {
	username     string
	password     string
	vastEndpoint string
	vipPoolName  string
	vipPoolFQDN  string
	uidHash      string
}

// CreateVolume provisions a block or NFS volume on the vendor array. The
// protocol path resolves credentials and the CSI controller before sending
// a request.
func (p *VastVendorProvisioner) CreateVolume(ctx context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error) {
	if req.SizeGiB <= 0 || req.SizeGiB > maxCapacityGiB {
		return VendorCreateVolumeResponse{}, fmt.Errorf("requested capacity %d GiB is outside the supported range", req.SizeGiB)
	}
	switch req.Protocol {
	case v1alpha1.VolumeProtocolBlock:
		return p.createBlockVolume(ctx, req)
	case v1alpha1.VolumeProtocolNFS:
		return p.createNFSVolume(ctx, req)
	default:
		return VendorCreateVolumeResponse{}, fmt.Errorf("unsupported volume protocol %q", req.Protocol)
	}
}

// createBlockVolume provisions a block volume in the tenant's NVMe subsystem view.
func (p *VastVendorProvisioner) createBlockVolume(ctx context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error) {
	endpoint, err := p.endpointFor(req.Provider, req.Protocol)
	if err != nil {
		return VendorCreateVolumeResponse{}, err
	}
	selection := req.VendorContext[volumecontext.BackendSelection]
	creds, binding, err := p.readBlockTenantCreds(ctx, req.storageBackends, req.Tenant, selection)
	if err != nil {
		return VendorCreateVolumeResponse{}, err
	}

	cli, closeConn, err := p.dial(ctx, endpoint, req.Protocol)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("dial vendor controller %q: %w", endpoint, err)
	}
	defer closeVendorConnection(ctx, closeConn)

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
		Secrets: creds.csiSecrets(req.Tenant),
	}
	creds.applyVipPool(csiReq.Parameters)

	resp, err := cli.CreateVolume(ctx, csiReq)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("vendor CreateVolume for %q: %w", req.Name, err)
	}
	vol := resp.GetVolume()
	if vol == nil || vol.GetVolumeId() == "" {
		return VendorCreateVolumeResponse{}, fmt.Errorf("vendor CreateVolume for %q returned no volume id", req.Name)
	}

	// Keep the attach parameters used for CreateVolume. Add the internal
	// routing entries only after the RPC and persist them with the handle.
	vendorContext := maps.Clone(csiReq.Parameters)
	vendorContext[volumecontext.BackendSelection] = selection
	vendorContext[volumecontext.BackendBinding] = volumecontext.Fingerprint(binding, endpoint, vol.GetVolumeId())
	return VendorCreateVolumeResponse{
		VendorVolumeID: vol.GetVolumeId(),
		Protocol:       string(v1alpha1.VolumeProtocolBlock),
		VendorContext:  vendorContext,
	}, nil
}

// createNFSVolume provisions an NFS volume: a directory with its own view and
// quota under the tier's root export. The returned VendorContext carries only
// what the guest node plugin needs to mount the share.
func (p *VastVendorProvisioner) createNFSVolume(ctx context.Context, req VendorCreateVolumeRequest) (VendorCreateVolumeResponse, error) {
	nfsParams := req.NFS
	var csiSecrets map[string]string
	if req.VASTNFSConfig != nil {
		if err := validateVASTNFSConfigForCreate(req.VASTNFSConfig); err != nil {
			return VendorCreateVolumeResponse{}, fmt.Errorf("NFS volume %q: %w", req.Name, err)
		}
		nfsParams = &VendorNFSParams{
			RootExport:  req.VASTNFSConfig.RootExport,
			ViewPolicy:  req.VASTNFSConfig.ViewPolicy,
			VipPoolFQDN: req.VASTNFSConfig.NFSAddress,
		}
		csiSecrets = vastNFSCSISecrets(req.VASTNFSConfig)
	} else {
		if err := validateNFSParams(nfsParams); err != nil {
			return VendorCreateVolumeResponse{}, fmt.Errorf("NFS volume %q: %w", req.Name, err)
		}
		creds, err := p.readTenantCreds(ctx, req.Tenant, req.Protocol)
		if err != nil {
			return VendorCreateVolumeResponse{}, err
		}
		csiSecrets = creds.csiSecrets(req.Tenant)
	}
	endpoint, err := p.endpointFor(req.Provider, req.Protocol)
	if err != nil {
		return VendorCreateVolumeResponse{}, err
	}

	cli, closeConn, err := p.dial(ctx, endpoint, req.Protocol)
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("dial vendor controller %q: %w", endpoint, err)
	}
	defer closeVendorConnection(ctx, closeConn)

	params := map[string]string{
		"root_export":                 nfsParams.RootExport,
		"view_policy":                 nfsParams.ViewPolicy,
		"vip_pool_fqdn":               nfsParams.VipPoolFQDN,
		"vip_pool_fqdn_random_prefix": "false",
	}
	if nfsParams.QoSPolicy != "" {
		params["qos_policy"] = nfsParams.QoSPolicy
	}

	nfsCtx, cancel := context.WithTimeout(ctx, vastNFSCSIRPCTimeout)
	defer cancel()
	resp, err := cli.CreateVolume(nfsCtx, &csi.CreateVolumeRequest{
		Name:               req.Name,
		CapacityRange:      &csi.CapacityRange{RequiredBytes: req.SizeGiB * bytesPerGiB},
		VolumeCapabilities: []*csi.VolumeCapability{mountVolumeCapability(req.AccessMode)},
		Parameters:         params,
		Secrets:            csiSecrets,
	})
	if err != nil {
		return VendorCreateVolumeResponse{}, fmt.Errorf("vendor CreateVolume for %q: %w", req.Name, err)
	}
	vol := resp.GetVolume()
	if vol == nil || vol.GetVolumeId() == "" {
		return VendorCreateVolumeResponse{}, fmt.Errorf("%w: vendor CreateVolume for %q returned no volume id", ErrVendorCreateOutcomeUnknown, req.Name)
	}

	vendorContext := make(map[string]string, len(nfsVendorContextKeys))
	for _, key := range nfsVendorContextKeys {
		if value, ok := vol.GetVolumeContext()[key]; ok {
			vendorContext[key] = value
		}
	}
	return VendorCreateVolumeResponse{
		VendorVolumeID: vol.GetVolumeId(),
		Protocol:       string(v1alpha1.VolumeProtocolNFS),
		VendorContext:  vendorContext,
	}, nil
}

// validateNFSParams checks that every required NFS input is present.
func validateNFSParams(params *VendorNFSParams) error {
	switch {
	case params == nil:
		return fmt.Errorf("NFS parameters are required")
	case params.RootExport == "":
		return fmt.Errorf("root_export is required")
	case params.ViewPolicy == "":
		return fmt.Errorf("view_policy is required")
	case params.VipPoolFQDN == "":
		return fmt.Errorf("vip_pool_fqdn is required")
	}
	return nil
}

func validateVASTNFSConfigForCreate(config *VASTNFSConfig) error {
	if err := validateVASTNFSConfigCredentials(config); err != nil {
		return err
	}
	if config.RootExport == "" {
		return fmt.Errorf("root_export is required")
	}
	if config.ViewPolicy == "" {
		return fmt.Errorf("view_policy is required")
	}
	if config.NFSAddress == "" {
		return fmt.Errorf("endpoints.data FQDN is required; VIP pool names are not supported")
	}
	return nil
}

func validateVASTNFSConfigCredentials(config *VASTNFSConfig) error {
	if config == nil {
		return fmt.Errorf("VAST NFS configuration is required")
	}
	switch {
	case config.ManagementEndpoint == "":
		return fmt.Errorf("management endpoint is required")
	case config.StorageTenant == "":
		return fmt.Errorf("storage_tenant is required")
	case config.Username == "":
		return fmt.Errorf("credentials.username is required")
	case config.Password == "":
		return fmt.Errorf("credentials.password is required")
	}
	return nil
}

func vastNFSCSISecrets(config *VASTNFSConfig) map[string]string {
	return map[string]string{
		"username": config.Username,
		"password": config.Password,
		"endpoint": config.ManagementEndpoint,
		"tenant":   config.StorageTenant,
	}
}

// DeleteVolume deprovisions the vendor volume. CSI DeleteVolume is idempotent:
// a NotFound response is treated as success so a retried delete of an
// already-removed volume does not block finalizer removal. An empty Protocol is
// treated as block, for volumes recorded before the protocol was passed.
func (p *VastVendorProvisioner) DeleteVolume(ctx context.Context, req VendorDeleteVolumeRequest) error {
	protocol := req.Protocol
	if protocol == "" {
		protocol = v1alpha1.VolumeProtocolBlock
	}
	endpoint, err := p.endpointFor(req.Provider, protocol)
	if err != nil {
		return err
	}
	var csiSecrets map[string]string
	if req.VASTNFSConfig != nil {
		if protocol != v1alpha1.VolumeProtocolNFS {
			return fmt.Errorf("VAST NFS configuration cannot be used to delete protocol %q", protocol)
		}
		if err := validateVASTNFSConfigCredentials(req.VASTNFSConfig); err != nil {
			return err
		}
		csiSecrets = vastNFSCSISecrets(req.VASTNFSConfig)
	} else if protocol == v1alpha1.VolumeProtocolBlock {
		binding := req.VendorContext[volumecontext.BackendBinding]
		if req.VendorVolumeID == "" || binding == "" {
			return errVASTBlockBinding
		}
		creds, target, err := p.readBlockTenantCreds(ctx, req.storageBackends, req.Tenant,
			req.VendorContext[volumecontext.BackendSelection])
		if err != nil {
			return err
		}
		if volumecontext.Fingerprint(target, endpoint, req.VendorVolumeID) != binding {
			return errVASTBlockBinding
		}
		csiSecrets = creds.csiSecrets(req.Tenant)
	} else {
		creds, err := p.readTenantCreds(ctx, req.Tenant, protocol)
		if err != nil {
			return err
		}
		csiSecrets = creds.csiSecrets(req.Tenant)
	}

	cli, closeConn, err := p.dial(ctx, endpoint, protocol)
	if err != nil {
		return fmt.Errorf("dial vendor controller %q: %w", endpoint, err)
	}
	defer closeVendorConnection(ctx, closeConn)

	deleteCtx := ctx
	if protocol == v1alpha1.VolumeProtocolNFS {
		var cancel context.CancelFunc
		deleteCtx, cancel = context.WithTimeout(ctx, vastNFSCSIRPCTimeout)
		defer cancel()
	}
	_, err = cli.DeleteVolume(deleteCtx, &csi.DeleteVolumeRequest{
		VolumeId: req.VendorVolumeID,
		Secrets:  csiSecrets,
	})
	if err != nil {
		if grpcstatus.Code(err) == codes.NotFound {
			return nil
		}
		if protocol == v1alpha1.VolumeProtocolNFS && isVastNFSDeletionFallbackConfigFailure(err) {
			// Keep the driver detail in operator logs, but report the local
			// deletion-fallback configuration issue rather than claiming trash
			// access is disabled.
			ctrllog.FromContext(ctx).Error(err, "VAST refused NFS volume deletion",
				"vendorVolumeID", req.VendorVolumeID)
			return ErrVendorNFSDeletionFallbackConfig
		}
		return fmt.Errorf("vendor DeleteVolume for %q: %w", req.VendorVolumeID, err)
	}
	return nil
}

// isVastNFSDeletionFallbackConfigFailure reports whether DeleteVolume failed
// in the pinned VAST driver's local deletion fallback because its
// deletionViewPolicy is missing or belongs to a different tenant.
func isVastNFSDeletionFallbackConfigFailure(err error) bool {
	st, ok := grpcstatus.FromError(err)
	return ok && st.Code() == codes.Unknown && strings.Contains(st.Message(), "deletionViewPolicy")
}

func closeVendorConnection(ctx context.Context, closeConn func() error) {
	if closeConn == nil {
		return
	}
	if err := closeConn(); err != nil {
		ctrllog.FromContext(ctx).Error(err, "failed to close vendor controller connection")
	}
}

// endpointFor resolves the vendor controller endpoint for a provider and
// protocol. Block volumes fall back to the bare provider key.
func (p *VastVendorProvisioner) endpointFor(provider string, protocol v1alpha1.VolumeProtocol) (string, error) {
	if provider == "" {
		return "", fmt.Errorf("volume has no resolved provider; cannot select a vendor controller")
	}
	key := provider + "/" + strings.ToLower(string(protocol))
	if endpoint, ok := p.endpoints[key]; ok {
		return endpoint, nil
	}
	if protocol == v1alpha1.VolumeProtocolBlock {
		if endpoint, ok := p.endpoints[provider]; ok {
			return endpoint, nil
		}
		return "", fmt.Errorf("%w for %q or %q", ErrVendorControllerEndpointNotConfigured, key, provider)
	}
	return "", fmt.Errorf("%w for %q", ErrVendorControllerEndpointNotConfigured, key)
}

// ValidateRoute checks local route configuration and NFS trust without making a network request.
func (p *VastVendorProvisioner) ValidateRoute(provider string, protocol v1alpha1.VolumeProtocol) error {
	endpoint, err := p.endpointFor(provider, protocol)
	if err == nil && protocol == v1alpha1.VolumeProtocolNFS {
		_, err = p.transportCredentials(endpoint, protocol)
	}
	return err
}

// CheckReachable connects to the vendor controller for a provider/protocol
// route without sending a request. It returns ErrVendorControllerUnreachable
// when the controller cannot be reached.
func (p *VastVendorProvisioner) CheckReachable(ctx context.Context, provider string, protocol v1alpha1.VolumeProtocol) error {
	endpoint, err := p.endpointFor(provider, protocol)
	if err != nil {
		return err
	}
	_, closeConn, err := p.dial(ctx, endpoint, protocol)
	if err != nil {
		return fmt.Errorf("dial vendor controller %q: %w", endpoint, err)
	}
	closeVendorConnection(ctx, closeConn)
	return nil
}

// readTenantCreds reads and validates the per-tenant hub Secret. The tenant
// UID hash and VIP pool are required for block volumes only: NFS volumes take
// their VIP pool from the request.
func (p *VastVendorProvisioner) readTenantCreds(ctx context.Context, tenant string, protocol v1alpha1.VolumeProtocol) (tenantCreds, error) {
	if tenant == "" {
		return tenantCreds{}, fmt.Errorf("volume has no tenant annotation; cannot select vendor credentials")
	}
	name := fmt.Sprintf("vast-tenant-config-%s", tenant)
	secret := &corev1.Secret{}
	if err := p.reader.Get(ctx, client.ObjectKey{Namespace: p.configNamespace, Name: name}, secret); err != nil {
		return tenantCreds{}, fmt.Errorf("read hub secret %s/%s: %w", p.configNamespace, name, err)
	}

	creds := tenantCredsFromSecret(secret)
	if creds.username == "" || creds.password == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s/%s missing manager credentials", p.configNamespace, name)
	}
	if creds.vastEndpoint == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s/%s missing %s", p.configNamespace, name, secretKeyVastEndpoint)
	}
	if protocol == v1alpha1.VolumeProtocolNFS {
		return creds, nil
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

func tenantCredsFromSecret(secret *corev1.Secret) tenantCreds {
	return tenantCreds{
		username:     string(secret.Data[secretKeyManagerUsername]),
		password:     string(secret.Data[secretKeyManagerPassword]),
		vastEndpoint: string(secret.Data[secretKeyVastEndpoint]),
		vipPoolName:  string(secret.Data[secretKeyVipPoolName]),
		vipPoolFQDN:  string(secret.Data[secretKeyVipPoolFQDN]),
		uidHash:      string(secret.Data[secretKeyTenantUIDHash]),
	}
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

// csiSecrets returns the per-request credentials the vendor driver
// authenticates with. tenant is sent as the X-Tenant-Name header.
func (c tenantCreds) csiSecrets(tenant string) map[string]string {
	return map[string]string{
		"username": c.username,
		"password": c.password,
		"endpoint": c.vastEndpoint,
		"tenant":   tenant,
	}
}

// mountVolumeCapability builds a filesystem (mount) CSI volume capability from
// the CRD access mode.
func mountVolumeCapability(mode v1alpha1.VolumeAccessMode) *csi.VolumeCapability {
	return &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: toCSIAccessMode(mode)},
	}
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

// dialVendorController is the production vendorDialer. It applies protocol-
// specific transport credentials, then waits until the connection is ready
// before returning so callers know whether a request could have been sent.
func (p *VastVendorProvisioner) dialVendorController(ctx context.Context, endpoint string, protocol v1alpha1.VolumeProtocol) (vendorCSIClient, func() error, error) {
	creds, err := p.transportCredentials(endpoint, protocol)
	if err != nil {
		return nil, nil, err
	}
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(creds))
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
