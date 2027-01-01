# Storage control plane

How OSAC's components implement storage, from registration to a tenant's
disk.

## Components

| Component | Role in storage |
|---|---|
| Fulfillment API | Stores StorageBackends, StorageTiers, and tenant records; serves them to the operator and CLI. |
| osac-operator | Reconciles per-tenant storage: resolves tiers to StorageClasses, computes readiness conditions, and dispatches provisioning. |
| Automation provider (AAP) | Executes provider integrations for OSAC-managed storage: backend provisioning, tenant credentials, StorageClass creation and teardown. |
| Target cluster | Where tenant workloads run; hosts the StorageClasses and CSI driver, and provisions the actual volumes. |

## Data flow

```
              management cluster                         target cluster
  ┌──────────────────────────────────────────┐    ┌───────────────────────────┐
  │                                          │    │                           │
  │  Cloud Provider Admin                    │    │  Vendor CSI driver        │
  │    │                                     │    │  (e.g., Trident)          │
  │    v                                     │    │    │                      │
  │  Fulfillment API                         │    │    v                      │
  │    StorageBackend, StorageTier           │    │  StorageClasses           │
  │         │                                │    │  (labeled per tenancy)    │
  │         v                                │    │        ▲                  │
  │  Tenant CR ──► osac-operator ◄───────────┼────┼────────┘                  │
  │  (conditions,   StorageReconciler        │    │  (read-only listing;      │
  │   resolved       lists classes,          │    │   OSAC-managed also       │
  │   classes)       computes readiness)     │    │   creates/deletes)        │
  │                     │                    │    │                           │
  │                     v                    │    │                           │
  │  AAP (OSAC-managed only):                │    │  ComputeInstance disks    │
  │  backend + class provisioning/teardown   │    │  provisioned from the     │
  │                                          │    │  resolved classes         │
  └──────────────────────────────────────────┘    └───────────────────────────┘
```

## Reconciliation

The operator's storage reconciler runs for each tenant:

1. **Collect tier definitions.** All configured StorageTiers are listed and
   partitioned by their backend's ownership mode into OSAC-managed and
   CSP-managed sets. Backend management credentials are resolved only for
   OSAC-managed backends.
2. **Resolve StorageClasses.** The reconciler lists StorageClasses on the
   operator's explicitly configured target cluster (with no
   local-cluster fallback) and matches them against the tier sets using the
   [label contract](../concepts/storageclass.md). CSP-managed tiers match
   classes labeled `osac.openshift.io/tenant=csp-managed`; OSAC-managed tiers
   match classes labeled with the tenant's name.
3. **Update status.** Resolved `{name, tier}` pairs are stored on the Tenant
   status, and the mode-appropriate conditions are set (see
   [readiness](../concepts/readiness.md)).
4. **Dispatch provisioning (OSAC-managed only).** OSAC-managed tiers and
   backend connections are sent to the automation provider. CSP-managed
   tiers are excluded from provider dispatch and from credential forwarding.

StorageClass changes on the target cluster re-trigger reconciliation for the
affected tenants.

## Status projection

The operator's Tenant conditions are projected into the Fulfillment API's
private tenant status. Readiness is computed once, by the operator; the
Fulfillment projection does not recalculate it. There is no public
tenant-status API for storage readiness today.

## Volume creation

When a ComputeInstance is created, each disk's selected tier is resolved
against the current StorageClass mapping and the resulting class is used for
the disk's volume. See [guides/volume-lifecycle.md](../guides/volume-lifecycle.md).

For VAST NFS, the operator sends account credentials in the CSI `secrets` field
and sends `root_export`, `view_policy`, and the mount address in CSI
`parameters` as `vip_pool_fqdn`. The address can be a VIP-pool FQDN or IP,
depending on the customer configuration.
The pinned VAST CSI driver omits `secrets` from request logs but logs
`parameters` at INFO ([driver logging code](https://github.com/vast-data/vast-csi/blob/v2.6.8/vast_csi/plugins/base.py#L64-L103)).
Those configuration values are not passwords, but they are visible in VAST
controller logs.

### VAST Block backend selection

For new VAST Block Volumes, Fulfillment records the backend selected for the
tier at creation. The operator uses only the backend-specific preparation
Secret in its configured storage namespace. It records the verified Secret
identity alongside the successful CSI handle. Credentials remain in the Secret
and the internal routing entries are excluded from CSI attach parameters.

Deletion requires a matching recorded binding. Changing which backend a tier
or compatibility alias points to does not change the Volume's binding. If the
recorded backend is unavailable, its endpoint has been reassigned, or the
preparation Secret has been replaced or points to a different target, the
operator stops before issuing a backend delete. A credential rotation that
updates the same Secret and preserves its target can still be used.

This applies to Volumes provisioned with both updated Fulfillment and operator
components. Before using this change, verify there are no pre-existing unbound
VAST Block Volumes that must be carried forward. The operator cannot verify
ownership of such a Volume from its handle, its current tier, or the alias and
will retain it without issuing a backend delete. There is no migration for
those records. The binding records a successful create result and does not
recover a result that was lost before the handle could be saved.

### Follow-up: backend and configuration changes during a Volume lifecycle

The initial VAST NFS wiring resolves the tier's current backend and its
tenant/backend preparation on each create or delete operation. It does not
persist a selected backend or a configuration version on the Volume. Changing
a tier's backend association while its Volumes exist can therefore change where
a later retry or cleanup is sent. Updates to the preparation bundle or backend
endpoint also need an explicit lifecycle rule; credentials may need a safe
rotation path even if routing and storage identity must remain stable.

If a VAST NFS create may have succeeded but returned no volume ID, the operator
retains the Volume finalizer and reports `CleanupBlocked`. It does not retry the
create during deletion: without a pinned backend/configuration, that retry
could target a different array. Verify the VAST-side state before taking any
manual cleanup action. OSAC-8271 tracks the decision needed for automated
recovery.

The operator connects to the VAST NFS controller before it records or sends a
create. When that first connection fails, no request was sent: the Volume
reports `VendorControllerUnreachable`, keeps retrying, and can be deleted. A
controller that becomes unreachable after a create was recorded does not change
the Volume's condition: the earlier attempt may have reached VAST, so the
operator keeps retrying and deletion stays blocked as described above.

Follow-up design options:

1. Store the selected backend ID on each Volume as a generic field, and prevent
   deleting that backend until its Volumes are cleaned up.
2. Reject tier/backend association changes while active Volumes use the tier.
3. Store an immutable, versioned configuration reference per Volume, with a
   separate policy for rotating credentials.

No option is selected here. The follow-up should compare enforcement cost,
cleanup behavior, and credential rotation before choosing a contract.

## See also

- [Responsibility matrix](responsibility-matrix.md)
- [Tenant storage onboarding](../guides/tenant-onboarding.md)
