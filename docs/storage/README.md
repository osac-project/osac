# Storage

OSAC lets cloud providers offer persistent storage to their tenants for virtual
machines (VMaaS) and clusters (CaaS). Tenants select a storage offering by
name when they create workloads; the provider decides how the underlying
storage is operated.

This area explains the storage concepts, the models that shape a deployment,
and the guides for administering and consuming storage.

> **Note:** The `osac` instance chart does not itself deploy the OSAC CSI
> routing driver. During tenant onboarding, the operator's storage controller
> passes `csi_driver_install_enabled` to the tenant storage-dispatch AAP jobs
> (enabled with `operator.vmaasCsiDriverInstall.enabled` in the installer profile),
> and their `csi_driver_install` role Helm-installs the driver for every
> provider it serves — `vast`, `netapp`, `pure` and `lvms`. An LVMS-only
> dispatch installs the bare driver core: the `lvms=none` attach no-op, the
> platform's TopoLVM node socket through the chart defaults, real fulfillment
> wiring, and no vendor plugins. Creating the local `csi.osac.openshift.io`
> StorageClasses stays a separate opt-in
> (`csi_driver_install_lvms_storage_class_enabled`) described
> in [Local LVMS CSI StorageClasses](../../osac-aap/README.md#local-lvms-csi-storageclasses).
> Vendor CSI drivers (for example, Trident for NetApp) are prepared and
> operated according to the [ownership model](#how-to-read-these-documents)
> selected for the deployment.

## How to read these documents

A storage profile describes the storage vendor, ownership, and tenancy:

```text
Storage vendor   Ownership      Tenancy
NetApp           CSP-managed    Shared
VAST Data        OSAC-managed   Dedicated
```

- **Storage vendor**: which storage system and CSI integration is used
  ([providers/](providers/))
- **Ownership**: who operates the storage: the cloud provider or OSAC
  ([ownership/](ownership/))
- **Tenancy**: how OSAC tenants map to storage-side tenancy
  ([tenancy/](tenancy/))

The [StorageBackend](concepts/storagebackend.md) `spec.provider` field selects
how OSAC routes the backend. For the shared NetApp profile, use `csp-managed`.

The concepts underneath (backend, tier, StorageClass, volume, file) are the
same regardless of these choices ([concepts/](concepts/)). A concrete
deployment is a *profile* that combines one choice from each dimension; the
[guides/](guides/) directory contains the profile walkthroughs.

## Status

| Area | Status |
|---|---|
| OSAC-managed storage (backends, tiers, provisioning) | GA |
| CSP-managed NetApp with a shared storage tenant (VMaaS) | Dev Preview |
| ComputeInstance volume lifecycle | Dev Preview |
| CSP-managed storage for providers other than NetApp | Planned |
| Dedicated-SVM CSP-managed profiles | Planned |
| CaaS tenant-cluster storage tiers | Dev Preview |
| OSAC CSI routing meta-driver (VAST, NetApp/Trident, Pure) | GA in practice — de facto CSI driver for VMaaS and CaaS ([driver overview](../../osac-csi-driver/README.md)) |
| Local LVMS StorageClasses through OSAC CSI | Dev/CI: [SNO VMaaS](../../osac-aap/README.md#local-lvms-csi-storageclasses) |
| File API | Planned |

## Reading paths

**New to OSAC storage**

1. [StorageBackend](concepts/storagebackend.md)
2. [StorageTier](concepts/storagetier.md)
3. [StorageClasses and labels](concepts/storageclass.md)
4. [Ownership models](ownership/osac-managed.md): start with
   [OSAC-managed](ownership/osac-managed.md), then
   [CSP-managed](ownership/csp-managed.md)
5. [Tenant storage onboarding](guides/tenant-onboarding.md)

**Cloud Provider Admin (configuring storage)**

1. [Ownership models](ownership/) and [tenancy models](tenancy/)
2. The provider page for your platform (today: [NetApp](providers/netapp.md))
3. The profile guide for your combination (today:
   [CSP-managed NetApp, shared](guides/csp-managed-netapp-shared.md))
4. For VAST NFS tiers on CaaS tenant clusters: the
   [CSP prerequisites on VAST](guides/claas-vast-file-prerequisites.md), then
   the [end-to-end guide](guides/claas-vast-nfs.md)

**Tenant user (consuming storage)**

1. [StorageTier](concepts/storagetier.md): what a tier is
2. [Storage tier selection](../guides/developer/computeinstance-guide.md#storage-tier-selection):
   choosing a tier per disk when creating a VM
3. [Readiness and conditions](concepts/readiness.md): how to tell when
   storage is available

## Contents

- [concepts/](concepts/): the storage vocabulary: backend, tier,
  StorageClass, volume, file, readiness
- [ownership/](ownership/): OSAC-managed and CSP-managed ownership models
- [tenancy/](tenancy/): dedicated and shared tenant mapping
- [providers/](providers/): vendor integration requirements
- [architecture/](architecture/): how the OSAC storage control plane works
- [guides/](guides/): lifecycle guides and deployment profiles, including
  [VAST NFS storage on CLaaS clusters](guides/claas-vast-nfs.md) and
  [onboarding a storage provider to the CSI meta-driver](guides/csi-provider-onboarding.md)
