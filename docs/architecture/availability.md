# Availability

## Terms

**Region**: A distinct, broad geographic area where the provider operates data center infrastructure. A region operates with near-total independence from other regions. Latency between infrastructure within a region is low enough to facilitate standard high-availability software patterns.

**Availability Zone** (AZ): One or more physically separate data centers within a single region, engineered with independent power, cooling, and networking so that a localized facility failure does not impact other zones in the same region.

**Zonal Resource**: a resource that is always associated with one AZ. Example: bare metal servers may exist in all AZs, but each one exists in only one AZ, thus they are a zonal resource.

## Footprints

### Regions

OSAC is a single-region solution. A running instance of OSAC constitutes at most
one region.

### Single Availability Zone

OSAC can run entirely within one AZ. Doing so avoids the complexities of
connecting infrastructure across AZs into a coherent cloud experience.

Obviously when there is only one AZ, a severe operational issue could impact the
availability of the entire deployment.

### 3 Availability Zones

OSAC is built on OpenShift, which defaults to three control plane nodes in order
to maintain quorum and high availability, especially for etcd. That is why a
multi-AZ OSAC deployment requires three AZs. If any one AZ becomes unavailable,
replicated components (such as etcd) in the remaining two will retain quorum.

The clusters that run OSAC's own components (including the fulfillment-API,
controllers, Ansible Automation Platform, etc.) will span all three AZs by
default. Each supporting service (database, message bus, identity provider,
etc.) should be deployed across AZs in a manner that aligns with best practices
for that component.

VMaaS: Tenants will be able to choose an AZ for each VM that they create.

BMaaS: Tenants will be able to choose an AZ for each bare metal server that they
provision.

CLaaS: Tenants will be able to choose an AZ for each NodeSet. The control plane
for each tenant cluster will automatically be spread across all three AZs, by
virtue of running on a Hosted Control Plane Workload Cluster that spans AZs.

### 2.1 Availability Zones

Many providers have two primary datacenters where they expect to host workloads
for their customers. For those scenarios, OSAC can be deployed with two AZs
that host the majority of customer workloads, and a third minimal AZ that only
hosts a third replica of essential control plane components.

Components that would run a replica in AZ3 include:

* OSAC Hub Cluster Control Plane
* OSAC Workload Cluster Control Planes
* Tenant Hosted Control Planes
* Kafka Controller Node

## Storage

Block storage is a zonal resource. Each AZ is expected to have a local storage
solution, and clusters (both tenant clusters and provider clusters) will use
standard CSI capabilities to ensure that volumes are created in the correct AZs
based on where their pods have been scheduled. Workloads that use block storage
typically expect low latency, which is best achieved by keeping the storage
in-AZ.

Filesystem storage is regional, and thus spans AZs. Commercial storage solutions
offer the ability to replicate multi-tenant filesystem storage across AZs.

Object Storage will also be regional.
