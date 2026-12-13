# OSAC CSI Driver Architecture

The Container Storage Interface (CSI) connects Kubernetes to storage software.
OSAC's CSI driver lets Kubernetes request storage through OSAC, so OSAC can
record and manage the request while the workload uses the storage directly.
Here, a **volume** means persistent storage requested through CSI. Depending on
the selected tier, it can be a block volume (a disk) or a file share (a shared
filesystem).

## What CSI does

CSI is a standard API between Kubernetes and a storage driver. Kubernetes uses
it to create or delete storage and, when needed, attach it to a worker node
and make it available to a pod or VM. A **PersistentVolumeClaim (PVC)** is a
Kubernetes request for persistent storage. A **StorageClass** selects how that
storage is provided. An OSAC **storage tier** is the named storage offering
selected by the user; OSAC maps it to a provider and storage type, such as a
block volume or file share.

CSI has two main parts. The **controller plugin** handles volume-level actions
such as create and delete, and attach or detach when needed. The **node
plugin** runs on worker nodes and stages (prepares) and publishes (makes
available) a volume for a pod or VM. CSI calls set up storage access; they do
not carry the workload's read and write traffic.

## Why OSAC uses CSI

Without OSAC CSI, tenant-cluster operations to create, resize, or delete block
volumes and file shares bypass OSAC's control plane. A vendor CSI driver can
perform those operations directly with the provider. OSAC then has no reliable
way to apply policy and quota before each change, record it in the audit trail,
or keep storage records and allocated-capacity metering accurate. Recovering
this state afterward would require custom code for every storage provider to
poll for, or consume events about, volume and file-share changes. That work is
provider-specific and sees changes only after they happen, so it cannot enforce
OSAC policy before an operation.

CSI is Kubernetes' standard interface for storage. Cloud platforms commonly
use it to hide provider-specific operations behind Kubernetes resources such as
StorageClasses and PVCs. Tenants request block volumes and file shares with
their usual cluster identity while provider-side components handle vendor
operations and credentials. OSAC CSI is a thin shim: it keeps requests in OSAC's
control plane and delegates storage work to vendor CSI plugins.

Storage administrator credentials stay in OSAC's management environment;
tenant clusters do not receive them. Worker nodes still need network access
and may use limited credentials for a storage protocol.

OSAC keeps tenant identity, and any project scope, with each storage request.
It can apply policy and quota at the appropriate scope and ask the vendor CSI
controller to use the matching storage-side tenant or project, even on a
shared array. The provider's CSI integration creates those resources, and the
storage system enforces data isolation.

The diagram shows how the control path and datapath fit together:

```mermaid
flowchart LR
  subgraph tenant["Tenant cluster"]
    workload["Pod or VM"]
    claim["PVC and StorageClass"]
    osacController["OSAC CSI controller"]
    osacNode["OSAC CSI node plugin"]
    vendorNode["Vendor CSI node plugin"]
  end

  subgraph control["OSAC control plane"]
    fulfillment["Fulfillment<br/>tenant/project scope<br/>policy, quota, audit, records"]
    operator["OSAC operator"]
    credentials["Storage credentials<br/>kept in OSAC management"]
  end

  subgraph provider["Storage provider"]
    vendorController["Vendor CSI controller"]
    boundary["Tenant or project storage boundary"]
    array[("Shared storage array")]
  end

  workload --> claim --> osacController
  osacController -->|tenant/project-scoped request| fulfillment --> operator
  credentials -.-> operator
  operator -->|CSI control operations| vendorController
  vendorController -->|Provision or delete| boundary --> array
  osacNode --> vendorNode -->|Establish data access| boundary
  workload -->|Read and write directly| array
```

## CaaS components and flow

**Cluster as a Service (CaaS)** gives a tenant an OpenShift cluster. The cloud
provider exposes StorageClasses that map to OSAC storage tiers. A tenant
creates a PVC to request a block volume or file share for a pod.

The OSAC CSI driver gives the cluster one OSAC-managed storage entry point. The
**Fulfillment Service** records each request and resolves its storage tier.
The **OSAC operator** calls the vendor's CSI controller plugin to create or
delete storage on the array. The OSAC CSI controller forwards attach and detach
operations to that vendor controller. On each worker, the OSAC CSI node plugin
calls the vendor's CSI node plugin to prepare storage and establish the
required datapath connection.

1. Kubernetes sends the PVC request to the OSAC CSI controller. It includes the
   requested size, storage tier, and whether the workload needs single-node or
   shared access.
2. The CSI controller sends the create request to the Fulfillment Service.
   Fulfillment records the tenant's request, checks policy and quota, and
   resolves the tier to a storage provider.
3. The OSAC operator calls the vendor CSI controller to create the block
   volume or file share on the storage array. Fulfillment updates the OSAC
   volume record with its status.
4. When a pod uses the PVC, Kubernetes asks the OSAC CSI controller to attach
   the volume if needed. The kubelet (the agent on each worker node) asks the
   OSAC node plugin to prepare and mount or present it. The OSAC node plugin
   calls the vendor's node plugin, which establishes the required storage
   connection from the worker to the array.
5. The pod's reads and writes go from the worker node directly to the storage
   system. OSAC does not proxy workload data.

## VMaaS components and flow

**Virtual Machines as a Service (VMaaS)** uses KubeVirt, which runs VMs in
Kubernetes. A VM disk is backed by a PVC. A **DataVolume**, provided by the
Containerized Data Importer (CDI), prepares disk data in a PVC.

1. The VM workflow creates a KubeVirt VM and its PVC or DataVolume disk.
2. Kubernetes sends the disk's storage request to the OSAC CSI controller.
   The controller sends it to the Fulfillment Service, which records the
   request and resolves its storage tier. The OSAC operator calls the vendor's
   CSI controller to create the backend volume on the array.
3. The kubelet asks the OSAC node plugin to prepare the disk on the worker.
   The OSAC node plugin calls the vendor's node plugin to establish the
   required datapath connection. VM disk I/O then goes directly from that node
   to the storage system.
4. VM snapshots, restores, and clones follow the same OSAC control path. OSAC
   applies policy and quota and records the operations; the OSAC operator
   delegates the storage work to the vendor CSI controller. When a VM uses a
   restored or cloned disk, the OSAC node plugin calls the vendor node plugin
   to prepare it. VM I/O still flows directly from the worker to storage.

For more on the general OSAC control plane, see the [OSAC
architecture](README.md). For implementation details, see the [OSAC CSI
driver component](https://github.com/osac-project/osac/tree/main/osac-csi-driver).
