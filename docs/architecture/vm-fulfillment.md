# VM Fulfillment

VM fulfillment delivers VM-as-a-Service (VMaaS): tenant virtual machines
provisioned on demand through the same fulfillment workflow OSAC uses for
clusters and bare-metal hosts. VMs run as OpenShift Virtualization (KubeVirt)
workloads inside an OpenShift cluster that is run by the Cloud Service Provider.

## Overview

The VM fulfillment workflow follows the general pattern described in the
[main architecture document](README.md#fulfillment):

1. A compute instance request is submitted to the Fulfillment Service API
2. The Fulfillment Service schedules the request to a Management Cluster
3. The OSAC Controller on the Management Cluster processes the request and
   launches AAP job templates
4. Ansible Automation Platform creates the VM using OpenShift Virtualization
   resources on the tenant cluster
5. Status is continuously synchronized back through the controller to the
   Fulfillment Service

### ComputeInstance

The tenant-facing request object is the `ComputeInstance`
(`proto/private/osac/private/v1/compute_instance_type.proto`). A request
combines:

- `template` or `catalog_item`: what to create
- `instance_type`: the hardware shape (see [Instance Types](#instance-types))
- `disk_image`: the boot image to import (see [Disk Images](#disk-images))
- `boot_disk` and `additional_disks`: disk sizes and storage tiers; every
  disk becomes an OSAC `Volume` and is counted against tenant quotas
- `network_attachments`: at most one attachment, referencing a tenant
  `Subnet` and the `SecurityGroups` that filter its traffic; immutable
  after creation (see [Network Isolation](#network-isolation))
- `run_strategy`: whether the VM should run continuously or start on demand;
  `restart_requested_at` requests a restart
- Optional `ssh_key` and `user_data_source` for guest access and first-boot
  configuration

ComputeInstance templates
(`proto/private/osac/private/v1/compute_instance_template_type.proto`) supply
defaults for these fields, and catalog items
(`proto/private/osac/private/v1/compute_instance_catalog_item_type.proto`)
wrap a template with locked and editable field policies. This is the same
template/catalog-item pattern used for [cluster catalog
items](cluster-fulfillment.md#cluster-catalog-items).

## How a VM Is Provisioned

The OSAC Controller reconciles a `ComputeInstance` custom resource on the
Management Cluster
(`osac-operator/internal/controller/computeinstance_controller.go`) and
launches the `osac-create-compute-instance` job template in AAP
(`osac-aap/playbook_osac_create_compute_instance.yml`). The playbook prepares
tenant storage for the requested storage tiers and then runs the selected
compute-instance template; the reference implementation is the `ocp_virt_vm`
role (`osac-aap/collections/ansible_collections/osac/templates/roles/ocp_virt_vm/`),
which:

1. Creates a Containerized Data Importer (CDI) `DataVolume` for the root
   disk, importing the referenced `DiskImage`, and blank `DataVolume`s for
   additional disks. Each DataVolume carries the OSAC Volume ID and tenant
   annotations so disk ownership survives reconciliation.
2. Creates a KubeVirt `VirtualMachine` (`kubevirt.io/v1`) sized by the
   requested `InstanceType`, with the requested disks and network
   interfaces.
3. Waits for the running `VirtualMachineInstance` and reports the guest's
   interface addresses.

Linux guests are configured through a config drive; Windows guests are
prepared with sysprep and require a user-provided container disk image. The
template also exposes optional `exposed_ports` parameters that open ingress
to the VM. Deletion runs through the `osac-delete-compute-instance` job
template, which removes the `VirtualMachine`, its `DataVolume`s and the
associated `Volume` resources.

## Instance Types

An `InstanceType` (`proto/private/osac/private/v1/instance_type_type.proto`)
is an administrator-defined hardware shape:

- `vcpus` and `memory_gib`, and an optional GPU specification
- `state` and `deprecation` fields for safe lifecycle management

Instance types are referenced by a `ComputeInstance` or by template defaults,
and drive the `compute.vcpus` and `compute.memory_gib` quota dimensions. They
are managed through the Fulfillment Service APIs at
`/api/fulfillment/v1/instance_types` (List/Get/Create/Update/Delete, with CEL
filtering on List), exposed both as a private admin API and a tenant-scoped
public API.

## Disk Images

A `DiskImage` (`proto/private/osac/private/v1/disk_image_type.proto`) is a
catalog entry for a bootable guest operating-system image. A disk image
records:

- `source_type` and `source_ref`: where the image content lives, either an
  OCI container registry artifact (`SOURCE_TYPE_REGISTRY`) or an image served
  over HTTP/HTTPS (`SOURCE_TYPE_HTTP_URL`, which requires a `sha256_digest`)
- `guest_os_family` and one or more CPU `architecture`s it supports
- `minimum_boot_volume_size_gib` and UEFI secure-boot compatibility
- `lifecycle` and `deprecation` fields for retiring images safely

To work with disk images, publish them through the Fulfillment Service APIs
at `/api/fulfillment/v1/disk_images` (the same List/Get/Create/Update/Delete
surface as instance types), then reference them from a `ComputeInstance`
request, a template default or a catalog item. At provisioning time the root
`DataVolume` imports the referenced image; consumers never copy images by
hand. Disk images count against the tenant `images.count` quota dimension.

## Storage

Every disk in a request (`boot_disk` and each entry of `additional_disks`)
specifies a size and a storage tier and becomes an OSAC `Volume`, so VM
storage follows the same quota, tiering and CSI routing as every other OSAC
volume. The provisioning playbook resolves the requested storage tiers to
tenant-specific or shared `StorageClass`es, creating them just-in-time with
the provider's native CSI drivers when needed. See the [OSAC CSI driver
architecture](csi-driver.md) for how volume data is routed to provider
integrations.

## Network Isolation

Network isolation is achieved by constraining how a VM attaches to tenant
networking:

- A `ComputeInstance` has a primary network attachment, which is
  immutable after creation. The attachment references a tenant `Subnet` and
  one or more `SecurityGroups` that govern which traffic reaches the VM's
  interface; requests without a subnet and security groups fail validation.
- With provider networking enabled, the VM is created on a dedicated tenant
  network rather than shared pod networking. The tenant VirtualNetwork and
  Subnet are realized on the cluster where the VM runs as an OVN-Kubernetes
  ClusterUserDefinedNetwork (CUDN): OSAC's Kubernetes network managers
  (`osac.templates.k8s_only`, which delegates to `osac.templates.cudn_net`,
  or `osac.templates.cudn_evpn` for EVPN) create one CUDN
  per Subnet or VirtualNetwork, giving each tenant network its own isolated
  Layer2 (or EVPN) overlay and IPAM. The VM attaches through an L2-bridge
  interface, and a guest-reported address is only accepted after it is
  validated against the subnet's overlay address range, so a guest cannot
  spoof addresses outside its assigned subnet.
- The VM is created in a tenant-scoped namespace on the target cluster,
  keeping resources separated per tenant.
- An optional automatic external IP attachment (`auto_external_ip_attachment`)
  exposes the VM outside the cluster network; see
  [PublicIP Networking](publicip-networking.md).

## Status and Feedback

The ComputeInstance status reports the guest's observable state:
`state` (`STARTING`, `RUNNING`, `STOPPING`, `STOPPED`, `PAUSED`, `FAILED`,
`DELETING`), validated interface addresses, an optional
`external_ip_address`, attached `volumes` and per-attachment network status.
The feedback controller
(`osac-operator/internal/controller/computeinstance_feedback_controller.go`)
synchronizes this state back to the Fulfillment Service, where it is visible
to tenants through the public API.
