# Responsibility matrix

Who creates, reads, updates, and deletes each storage resource, side by side
for the two ownership models. "CSP" is the Cloud Provider Admin; "OSAC" is
the platform (Fulfillment API, operator, automation provider).

## Resource ownership

| Resource | OSAC-managed | CSP-managed |
|---|---|---|
| Storage system (array, SVMs, pools) | CSP-owned; OSAC provisions tenants on it via API | CSP-owned; OSAC never touches it |
| Vendor CSI driver | Provider-dependent: installed by the provider automation for VAST, otherwise prepared externally | Installed and operated by the CSP |
| CSI backend config (e.g., TBC) | Per-tenant, provisioned by OSAC | Shared, configured by the CSP |
| StorageBackend record | CSP admin sets the provider and endpoint, plus credentials where required | CSP admin sets `spec.provider` to `csp-managed` and omits endpoint and credentials |
| Management credentials | Used and rotated through OSAC; backend-wide login is optional for VAST NFS | Managed and rotated outside OSAC |
| Hub Secret (tenant storage credentials) | Created by OSAC | Not required |
| StorageClasses on target | Created and deleted by OSAC, per tenant | Created and managed by the CSP; read-only for OSAC |
| StorageTier records | Created by CSP admin | Created by CSP admin |
| Tenant resources (namespace, CRs) | Created by OSAC | Created by OSAC |

### OSAC-managed with CSP-prepared tenant resources (VAST file storage on CaaS)

An OSAC-managed VAST backend whose tenant-level resources the CSP
prepares, for NFS tiers on CaaS tenant clusters (CLaaS). See the
[CSP prerequisites guide](../guides/claas-vast-file-prerequisites.md).

| Resource | Created and deleted by |
|---|---|
| VAST tenant | CSP |
| VIP pool and its DNS | CSP |
| NFS view policy | CSP |
| Tenant-admin account | CSP |
| Per-volume directory, view and quota | OSAC, through the VAST CSI controller for NFS on the hub, as the tenant admin |
| StorageClasses on the tenant cluster | OSAC, through AAP |
| OSAC CSI driver on the tenant cluster | OSAC, through a separate install job per cluster. The job is off by default |

## Actions by lifecycle phase

| Phase | OSAC-managed | CSP-managed |
|---|---|---|
| **Setup** | CSP prepares the array and registers the backend and tiers | CSP prepares the array, CSI driver, backend config, and labeled classes, then registers the backend with `csp-managed` and adds tiers |
| **Tenant onboarding** | OSAC provisions tenant credentials (Secret), creates tenant classes, verifies classes | OSAC lists the shared classes, verifies one per tier, sets `StorageReady` |
| **Workload provisioning** | OSAC resolves the requested tier's class; JIT provisioning may run through provider automation | OSAC resolves the requested tier's class from the CSP-provided classes; no provider dispatch |
| **Credential rotation** | Update the backend or Secret through OSAC; next reconciliation uses the new value | Entirely outside OSAC |
| **Tenant teardown** | OSAC deletes tenant classes and credentials | OSAC removes its own records only; CSP-owned classes and CSI config are preserved |
| **Class changes** | OSAC reconciles its own classes | CSP applies changes; OSAC re-resolves on its next reconciliation |

For the CSP-prepared VAST file profile on CaaS:

| Phase | Who does what |
|---|---|
| **Setup** | CSP prepares the VAST tenant, tenant-admin account, VIP pool and DNS, view policy and trash folder access, and supplies the values to OSAC in one Secret per tenant and backend. See [what to hand over](../guides/claas-vast-file-prerequisites.md#what-to-hand-over-to-osac) |
| **Cluster storage** | AAP creates the tier StorageClasses on the tenant cluster. VAST block tiers are refused and get no StorageClass |
| **Volume provisioning and deletion** | OSAC creates and deletes each volume's directory, view and quota through the VAST CSI controller for NFS on the hub, as the tenant admin |
| **Credential rotation** | CSP changes the tenant-admin account on VAST and updates the tenant's Secret in OSAC. The next volume create or delete reads the new value |
| **Tenant teardown** | OSAC deletes its StorageClasses; the CSP-prepared VAST resources are preserved |

## Guarantees

- In CSP-managed mode, OSAC never creates, updates, or deletes CSP-owned
  resources (StorageClasses, CSI configuration, the shared backend, or the
  storage system), including during tenant teardown.
- CSP-managed readiness never depends on hub Secrets, backend credentials, or
  storage-provider automation jobs.
- The operator checks its explicitly configured target cluster and fails
  closed on access problems; it never falls back to the local cluster.
- In the CSP-prepared VAST file profile on CaaS, AAP never calls the VAST
  backend and places no VAST credential on the tenant cluster. This adds to
  the guarantees above and does not change the OSAC-managed or CSP-managed
  profiles.

## See also

- [Ownership models](../ownership/osac-managed.md)
- [Storage control plane](control-plane.md)
