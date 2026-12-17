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
	"strconv"
	"strings"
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

// bytesPerGiB converts the Volume spec's GiB size to the CSI capacity in bytes.
const bytesPerGiB = 1024 * 1024 * 1024

// maxCapacityGiB is the largest requested capacity that can be converted to
// bytes without overflowing the signed CSI capacity field.
const maxCapacityGiB = (1<<63 - 1) / bytesPerGiB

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
	secretKeyVASTTenantID    = "vast_tenant_id"
)

const vendorContextBackendIDKey = "osac.backend-id"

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

// errVASTBlockDialUnreachable identifies a failure of the actual pre-create
// dial, before VMS preparation, the checkpoint, or the CSI request.
var errVASTBlockDialUnreachable = errors.New("VAST block controller dial failed")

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
type vendorDialer func(ctx context.Context, endpoint string) (vendorCSIClient, func() error, error)

// VastVendorProvisioner is the production VendorProvisioner. It provisions
// volumes by calling a vendor CSI controller (deployed per backend, e.g. the
// VAST CSI controller) directly over gRPC, passing per-tenant credentials in
// the CSI secrets field. Block volumes select the backend's labeled hub
// Secret. Legacy NFS still uses "vast-tenant-config-<tenant>". OSAC-managed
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
	// reader reads the per-tenant hub Secret. The operator already has
	// cluster-wide secret read via its manager ClusterRole, so no extra RBAC is
	// required.
	reader client.Reader
	// configNamespace contains the backend Secrets and legacy NFS aliases
	// (OSAC_STORAGE_CONFIG_NAMESPACE).
	configNamespace string
	// endpoints maps a routing key to a vendor CSI controller gRPC endpoint.
	// Keys are "<provider>/<protocol>" (e.g. "vast/nfs"); a bare "<provider>"
	// key is accepted for block volumes.
	endpoints     map[string]string
	dial          vendorDialer
	blockRecovery *vastBlockVMS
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
	backendID    string
	secretUID    string
	tenantID     int64
}

// CreateVolume provisions a block or NFS volume on the vendor array. It reads
// the per-tenant credentials from the hub Secret, resolves the vendor controller
// endpoint for the provider and protocol, and issues a CSI CreateVolume with the
// credentials in the secrets field. CSI CreateVolume is idempotent, so a retried
// call for an existing volume returns that volume rather than erroring.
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
	creds, err := p.readBlockCreds(ctx, req.Tenant, req.VendorContext[vendorContextBackendIDKey], "")
	if err != nil {
		return VendorCreateVolumeResponse{}, err
	}

	cli, closeConn, err := p.dial(ctx, endpoint)
	if err != nil {
		if errors.Is(err, ErrVendorControllerUnreachable) {
			return VendorCreateVolumeResponse{}, fmt.Errorf("%w: %w", errVASTBlockDialUnreachable, err)
		}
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
	if req.checkpointVASTBlock != nil {
		identity := v1alpha1.VASTBlockCreateIdentity{
			BackendID: creds.backendID, SecretUID: creds.secretUID, EndpointKey: vastEndpointKey(creds.vastEndpoint),
			Tenant: csiReq.Parameters["tenant_name"], TenantID: creds.tenantID,
			Subsystem: csiReq.Parameters["subsystem"], Name: csiReq.Name,
			// OSAC sends no volume_group or PVC metadata. The pinned
			// EmptyBlockVolumeBuilder uses the request name as-is in VMS.
			ProviderName: csiReq.Name,
			SizeBytes:    csiReq.CapacityRange.RequiredBytes,
		}
		if p.blockRecovery.configured(identity.BackendID) {
			if err := p.blockRecovery.prepare(ctx, &identity, creds); err != nil {
				return VendorCreateVolumeResponse{}, fmt.Errorf("%w: %s", errVASTBlockPrepare, err)
			}
		}
		if err := req.checkpointVASTBlock(identity); err != nil {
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

	vendorContext := maps.Clone(csiReq.Parameters)
	if creds.backendID != "" {
		vendorContext[vendorContextBackendIDKey] = creds.backendID
	}
	return VendorCreateVolumeResponse{
		VendorVolumeID: vol.GetVolumeId(),
		Protocol:       string(v1alpha1.VolumeProtocolBlock),
		// Preserve the original attach parameters without sending the OSAC
		// backend label as a vendor CSI create parameter.
		VendorContext: vendorContext,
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

	cli, closeConn, err := p.dial(ctx, endpoint)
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

	resp, err := cli.CreateVolume(ctx, &csi.CreateVolumeRequest{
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
		creds, err := p.boundBlockCreds(ctx, req.Tenant, req.VASTBlockCreate)
		if err != nil {
			return err
		}
		if req.VASTBlockCreate.TLSKey != "" {
			if err := p.blockRecovery.verifyTarget(ctx, req.VASTBlockCreate, creds); err != nil {
				return err
			}
		}
		csiSecrets = creds.csiSecrets(req.Tenant)
	} else {
		creds, err := p.readTenantCreds(ctx, req.Tenant, protocol)
		if err != nil {
			return err
		}
		csiSecrets = creds.csiSecrets(req.Tenant)
	}

	cli, closeConn, err := p.dial(ctx, endpoint)
	if err != nil {
		return fmt.Errorf("dial vendor controller %q: %w", endpoint, err)
	}
	defer closeVendorConnection(ctx, closeConn)

	_, err = cli.DeleteVolume(ctx, &csi.DeleteVolumeRequest{
		VolumeId: req.VendorVolumeID,
		Secrets:  csiSecrets,
	})
	if err != nil {
		if grpcstatus.Code(err) == codes.NotFound {
			return nil
		}
		if protocol == v1alpha1.VolumeProtocolBlock {
			return fmt.Errorf("VAST block CSI delete failed with code %s", grpcstatus.Code(err))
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

// ValidateRoute checks that a provider/protocol route is configured without
// opening a connection to the vendor controller.
func (p *VastVendorProvisioner) ValidateRoute(provider string, protocol v1alpha1.VolumeProtocol) error {
	_, err := p.endpointFor(provider, protocol)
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
	_, closeConn, err := p.dial(ctx, endpoint)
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
	return readVASTSecret(secret, protocol)
}

func readVASTSecret(secret *corev1.Secret, protocol v1alpha1.VolumeProtocol) (tenantCreds, error) {
	name := client.ObjectKeyFromObject(secret)
	creds := tenantCreds{
		username:     string(secret.Data[secretKeyManagerUsername]),
		password:     string(secret.Data[secretKeyManagerPassword]),
		vastEndpoint: string(secret.Data[secretKeyVastEndpoint]),
		vipPoolName:  string(secret.Data[secretKeyVipPoolName]),
		vipPoolFQDN:  string(secret.Data[secretKeyVipPoolFQDN]),
		uidHash:      string(secret.Data[secretKeyTenantUIDHash]),
		backendID:    secret.Labels[osacStorageBackendIDLabel],
		secretUID:    string(secret.UID),
	}
	if creds.username == "" || creds.password == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s missing manager credentials", name)
	}
	if creds.vastEndpoint == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s missing %s", name, secretKeyVastEndpoint)
	}
	if protocol == v1alpha1.VolumeProtocolNFS {
		return creds, nil
	}
	if creds.vipPoolName == "" && creds.vipPoolFQDN == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s missing a VIP pool (%s or %s)", name, secretKeyVipPoolName, secretKeyVipPoolFQDN)
	}
	if creds.uidHash == "" {
		return tenantCreds{}, fmt.Errorf("hub secret %s missing %s", name, secretKeyTenantUIDHash)
	}
	// Older block Secrets may omit the tenant ID, leaving it unknown.
	if raw, present := secret.Data[secretKeyVASTTenantID]; present {
		tenantID, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || tenantID <= 0 {
			return tenantCreds{}, fmt.Errorf("VAST block hub Secret key %s must be a positive 64-bit integer", secretKeyVASTTenantID)
		}
		creds.tenantID = tenantID
	}
	return creds, nil
}

// Block accepts the legacy and new backend Secret prefixes by labels. The
// tenant-wide alias is never evidence of a backend, including transitional
// aliases that still carry tenant/provider labels.
func (p *VastVendorProvisioner) readBlockCreds(ctx context.Context, tenant, backendID, secretUID string) (tenantCreds, error) {
	if tenant == "" {
		return tenantCreds{}, errors.New("volume has no tenant annotation; cannot select VAST block credentials")
	}
	selector := client.MatchingLabels{osacTenantKey: tenant, osacStorageProviderLabel: storageProviderVAST}
	if backendID != "" {
		selector[osacStorageBackendIDLabel] = backendID
	}
	secrets := &corev1.SecretList{}
	if err := p.reader.List(ctx, secrets, client.InNamespace(p.configNamespace), selector, client.Limit(100)); err != nil {
		return tenantCreds{}, errors.New("could not list VAST block backend Secrets")
	}
	if secrets.Continue != "" || len(secrets.Items) > 100 {
		return tenantCreds{}, errors.New("VAST block backend Secret selection exceeded its lookup limit")
	}
	var match *corev1.Secret
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if secret.Name == "vast-tenant-config-"+tenant || secret.Labels[osacPrefix+"/storage-config-alias"] == "true" ||
			(secretUID != "" && (string(secret.UID) != secretUID || secret.Labels[osacStorageBackendIDLabel] != "")) {
			continue
		}
		if match != nil {
			return tenantCreds{}, errors.New("multiple VAST block backend Secrets match the volume")
		}
		match = secret
	}
	if match == nil {
		return tenantCreds{}, errVASTBlockSecretMissing
	}
	creds, err := readVASTSecret(match, v1alpha1.VolumeProtocolBlock)
	if err != nil {
		return tenantCreds{}, err
	}
	if creds.backendID == "" && creds.secretUID == "" {
		return tenantCreds{}, errors.New("VAST block backend Secret has no backend label or UID")
	}
	creds.vastEndpoint, err = vastVMSAuthority(creds.vastEndpoint)
	return creds, err
}

func (p *VastVendorProvisioner) boundBlockCreds(ctx context.Context, tenant string, identity *v1alpha1.VASTBlockCreateIdentity) (tenantCreds, error) {
	if identity == nil || identity.Tenant != tenant || (identity.BackendID == "" && identity.SecretUID == "") {
		return tenantCreds{}, errVASTRecoveryUnbound
	}
	secretUID := ""
	if identity.BackendID == "" {
		secretUID = identity.SecretUID
	}
	creds, err := p.readBlockCreds(ctx, tenant, identity.BackendID, secretUID)
	if err != nil {
		return tenantCreds{}, err
	}
	if vastEndpointKey(creds.vastEndpoint) != identity.EndpointKey || creds.tenantID != identity.TenantID {
		return tenantCreds{}, errors.New("VAST block backend Secret no longer points to the original endpoint and tenant")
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

// dialVendorController is the production vendorDialer. The vendor CSI controllers
// are reached over plaintext in-cluster gRPC (same trust model as the CSI
// driver's node-plugin proxy).
//
// grpc.NewClient connects lazily, so the connection is established here, before
// any request is built. A caller that gets a client knows its request can be
// sent; a caller that gets ErrVendorControllerUnreachable knows nothing was.
func dialVendorController(ctx context.Context, endpoint string) (vendorCSIClient, func() error, error) {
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
