# StorageClasses and labels

OSAC resolves each [StorageTier](storagetier.md) to a Kubernetes
StorageClass on the target cluster where tenant workloads run. StorageClasses
are the concrete provisioning handle: when a tenant selects a tier for a disk,
the workload's volume is created from the resolved StorageClass.

OSAC identifies the StorageClasses it manages or consumes with two labels:

| Label | Meaning |
|---|---|
| `osac.openshift.io/tenant` | Which tenant the class serves |
| `osac.openshift.io/storage-tier` | Which tier the class fulfills |

The `tenant` label **value** depends on the tenancy model:

- **Dedicated** (`1 OSAC tenant = 1 storage tenant`): the class serves one
  OSAC tenant, and the value is that tenant's name.
- **Shared** (`many OSAC tenants = 1 storage tenant`): the class serves all
  tenants on a shared storage system, and the value is the constant
  `csp-managed`.

See [tenancy/dedicated.md](../tenancy/dedicated.md) and
[tenancy/shared.md](../tenancy/shared.md) for what each model implies.

Example of a shared, CSP-managed class for a `gold` tier:

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: ontap-gold
  labels:
    osac.openshift.io/tenant: csp-managed
    osac.openshift.io/storage-tier: gold
provisioner: csi.trident.netapp.io
# ...driver-specific parameters
```

## Resolution rules

During tenant onboarding and workload provisioning, OSAC lists the
StorageClasses on the target cluster and resolves each configured tier:

```
 list classes on the target cluster, per tier label
              │
   ┌──────────┼───────────────┬─────────────────┐
   ▼          ▼               ▼                 ▼
 exactly    no match      more than one    tier not configured
 one match                 match             in OSAC
   │          │               │                 │
   ▼          ▼               ▼                 ▼
 resolved   unresolved    ambiguous         ignored
 (recorded   (onboarding   (onboarding       (no effect on
  on tenant   incomplete)   incomplete)       readiness)
  status)
```

- **Exactly one** matching class per tier: the tier resolves, and the class
  name is recorded on the tenant status.
- **No** matching class: the tier is unresolved; onboarding stays incomplete.
- **More than one** matching class: the tier is ambiguous; onboarding stays
  incomplete, because OSAC cannot choose between duplicates.
- Classes for **unconfigured** tiers (no matching StorageTier in OSAC) are
  ignored and do not affect readiness.

On the hub (VMaaS) target cluster, resolution is by labels only. OSAC does not
inspect provisioners, parameters, or the health of the backing storage. CaaS
guest clusters resolve differently; see the next section.

## CaaS guest-cluster StorageClasses

CaaS tenant-cluster storage tiers are not generally available yet (see the
[status table](../README.md#status)). This section describes how OSAC
identifies the StorageClasses it creates on a CaaS guest cluster through the
[OSAC CSI driver](../../../osac-csi-driver/README.md).

A guest cluster belongs to one tenant, and the OSAC CSI controller for that
cluster is started with that tenant (`--tenant`). Its StorageClasses therefore
carry no tenant label or parameter. Each class has exactly one OSAC label and
one OSAC parameter:

| Field | Value | Meaning |
|---|---|---|
| Label `osac.openshift.io/managed-by` | `osac-csi-driver` | OSAC created the class and owns its lifecycle |
| Parameter `osac.tier` | tier name | Which tier the class fulfills; the CSI driver reads it on each volume request |

Example for a `gold` tier of tenant `acme`:

```yaml
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: osac-acme-gold
  labels:
    osac.openshift.io/managed-by: osac-csi-driver
provisioner: csi.osac.openshift.io
parameters:
  osac.tier: gold
reclaimPolicy: Delete
volumeBindingMode: Immediate
allowVolumeExpansion: false
```

After the storage job on a guest cluster finishes, OSAC lists the classes on
that cluster and keeps those labeled
`osac.openshift.io/managed-by=osac-csi-driver`, plus classes labeled
`osac.openshift.io/tenant=<tenant>` that older releases created. It reads each
class's tier from the first non-empty value of:

1. the `osac.tier` parameter
2. the `tier` parameter (older releases)
3. the `osac.openshift.io/storage-tier` label (older releases)

It then applies the same exactly-one, none, and more-than-one rules as above
and reports the result in the ClusterOrder `ClusterStorageReady` condition.
A class without a valid tier is ignored.

OSAC does not change a class that already exists. A class created by an older
release keeps its original labels and parameters, and the CSI driver still
reads its `tier` parameter. Tearing down a guest cluster's storage deletes every
class on that cluster labeled `osac.openshift.io/managed-by=osac-csi-driver`
and leaves other classes alone.

## Ownership of StorageClasses

Who creates, updates, and deletes StorageClasses depends on the ownership
model:

- **OSAC-managed**: OSAC creates tenant-specific classes during tenant
  onboarding and deletes them when the tenant is removed.
- **CSP-managed**: the Cloud Provider Admin creates and manages the classes;
  OSAC only reads them. OSAC never creates, updates, or deletes CSP-owned
  classes, including during tenant teardown.

See [ownership/osac-managed.md](../ownership/osac-managed.md) and
[ownership/csp-managed.md](../ownership/csp-managed.md).

## See also

- [Readiness and conditions](readiness.md): how resolution results surface
  as tenant status
- [Tenant storage onboarding](../guides/tenant-onboarding.md): the
  end-to-end flow
