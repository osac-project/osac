# OSAC-managed storage

> **Status: GA.** This is the default ownership model. Omitting `cspManaged`
> (or setting it to `false`) selects it.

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
  [tenancy/dedicated.md](../tenancy/dedicated.md).
- Tears down these resources when the tenant is deleted.

Provisioning runs through OSAC's automation provider integration; the
operator dispatches the backend and tier definitions to provider roles.

## Requirements

- Every OSAC-managed backend requires a management `endpoint`. For VAST
  CLaaS NFS, the endpoint alone is sufficient for catalog registration.
  See the [StorageBackend registration rules](../concepts/storagebackend.md).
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
  vendor controller.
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
