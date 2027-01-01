# OSAC-managed storage

> **Status: GA.** Select an OSAC-managed backend with `spec.provider` set to
> `vast` or `pure`. The `lvms` key is reserved for deployment-managed local
> storage.

In the OSAC-managed model, OSAC provisions and manages the storage resources
that tenants consume. The Cloud Provider Admin registers the storage system
in the storage catalog. A VAST backend can be registered with its endpoint
alone. OSAC checks the protocol when a tier selects that backend.

## What OSAC manages

For each tenant using an OSAC-managed backend, OSAC:

- Provisions the tenant's storage credentials on the storage system and
  stores them as a Secret in the management cluster (the
  `StorageBackendReady` signal).
- Creates tenant-specific StorageClasses on the target cluster, labeled with
  the tenant's name (the `ClusterStorageReady` signal). See
  [tenancy/dedicated.md](../tenancy/dedicated.md). On a CaaS guest cluster,
  classes for tiers served by the OSAC CSI driver carry
  `osac.openshift.io/managed-by: osac-csi-driver` instead; see
  [CaaS guest-cluster StorageClasses](../concepts/storageclass.md#caas-guest-cluster-storageclasses).
- Tears down these resources when the tenant is deleted. On a CaaS guest
  cluster, the StorageClasses are deleted when OSAC tears down that cluster's
  storage.

Provisioning runs through OSAC's automation provider integration; the
operator dispatches the backend and tier definitions to provider roles.

## Requirements

- Every OSAC-managed backend requires a management `endpoint`. For VAST
  CLaaS NFS, the endpoint alone is sufficient for catalog registration.
  See the [StorageBackend registration rules](../concepts/storagebackend.md).
- Pure and deployment-managed LVMS require backend-wide credentials at
  registration. VAST block tiers require backend-wide credentials when
  they reference a VAST backend.
- The management endpoint must be reachable from the management cluster's
  automation infrastructure.
- The credentials must have sufficient rights on the storage system to
  create per-tenant resources.
- CSI driver installation depends on the provider integration. The VAST
  provider automation installs and operates the VAST CSI operator on the
  target cluster as part of tenant provisioning; other provider
  integrations may require the CSI driver to be prepared externally.

## Credentials

When provisioning uses a backend-wide login, OSAC resolves those credentials
for tenant storage. Rotation happens by updating the backend or its
referenced Secret; the next reconciliation uses the new value. See
[concepts/storagebackend.md](../concepts/storagebackend.md#rotation).

## CSP-prepared tenant resources (VAST file storage on CaaS)

Scope is VAST NFS tiers on CaaS tenant clusters (CLaaS). See the
[CSP prerequisites guide](../guides/claas-vast-file-prerequisites.md) and
the [end-to-end guide](../guides/claas-vast-nfs.md).

In this profile the backend is still OSAC-managed, but the CSP prepares the
tenant-level resources on VAST and supplies a tenant-admin account scoped to
one VAST tenant, instead of OSAC creating them with a management account.

The CSP prepares and owns, per tenant: the VAST tenant, the tenant-admin
account, the VIP pool and its DNS, one NFS view policy, and trash folder
access on the VAST cluster.

OSAC manages:

- One directory, view and quota per volume, created and deleted as the
  tenant admin through the VAST CSI controller for NFS on the hub.
- The tier StorageClasses on the tenant cluster, created and deleted by
  AAP. AAP makes no VAST calls on this path, and no VAST credential is placed
  on the tenant cluster.

OSAC does not create, change or delete the CSP-prepared resources, and does
not install the vendor VAST CSI operator on a CLaaS cluster. VAST block
tiers are refused on CLaaS clusters.

Register the backend with its endpoint alone. With an endpoint and no admin
credentials, the per-tenant backend job makes no VAST calls. The CSP supplies
the tenant-admin account and the NFS values in one Secret per tenant and
backend. Clusters provisioned earlier with the vendor VAST CSI driver are not
migrated.

## Readiness

OSAC-managed readiness is reported through the `StorageBackendReady` and
`ClusterStorageReady` conditions. See
[concepts/readiness.md](../concepts/readiness.md).

## VAST specifics

The VAST provider automation (`osac.templates.vast_storage` in `osac-aap`)
installs and drives the VAST CSI operator for each tenant. A few settings and
behaviours are VAST-specific:

- **Endpoint form.** The API accepts a management endpoint with or without a
  scheme (the examples use `https://...`). Every consumer in the role — the VMS
  URL builders, the CSI Secret and the vendor CSI driver — prepends `https://`,
  so the role normalizes the stored value to a bare `host[:port]` at read time.
  A stored scheme would otherwise produce `https://https://host`.
- **Self-signed appliance TLS.** Set the storage-operations instance-group value
  `VAST_VALIDATE_CERTS=false` for an appliance whose management certificate is
  not trusted by the cluster. The role then patches
  `VastCSIDriver.spec.verifySsl=false` and passes the matching option to the
  vendor controller and the node plugins.
- **Per-tenant VIP pools.** `VAST_VIP_POOL_SUPERNET`, `VAST_VIP_POOL_SLICE_SIZE`
  and `VAST_VIP_POOL_GW_IP` make OSAC carve one VIP pool per tenant from a
  supernet instead of requiring a pre-created pool. Every tenant VIP needs a
  route on the appliance's data network, which is a lab/fabric concern, not an
  OSAC one.
- **View policy.** The role sets `nfs_no_squash: ["*"]` on the tenant view
  policy; KubeVirt's `chown` of a mounted volume fails with root squash on.
- **Tenant config Secret.** The suffixed Secret keeps per-backend data distinct,
  and an unsuffixed `vast-tenant-config-<tenant>` alias is published because the
  vendor Volume provisioner reads that name.
- **BLOCK volumes.** The product does not yet deploy the `osac-csi-backends`
  vendor controller for a standalone BLOCK Volume (OSAC-4252); until then only
  the NFS path is fully hands-off. A BLOCK tier does work for a VM disk: the
  VMaaS role requests the DataVolume with `volumeMode: Block`, so the size
  stays sector-aligned instead of carrying CDI's filesystem overhead.

## See also

- [Responsibility matrix](../architecture/responsibility-matrix.md): a
  side-by-side comparison with CSP-managed storage
- [Storage control plane](../architecture/control-plane.md)
