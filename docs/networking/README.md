# Networking

OSAC gives every tenant private, isolated networks for its virtual machines
(VMaaS), bare-metal servers (BMaaS), and clusters (CaaS), and controlled
access to and from the outside world. Tenants work with one simple set of
networking resources; the cloud provider decides, once at installation, which
networking technology implements them.

This page is a plain-language overview for product and project managers. It
describes the accepted target design (the
[enhancement proposals](#further-reading)), not what a particular release
delivers. For what a given release supports, see
[Supported configurations](../guides/installation/customer-install-guide.md#9-supported-configurations)
in the installation guide. Terms are explained in the [glossary](#glossary).

## How to read this page

A networking setup is described by three choices the provider makes at
installation:

```
A networking setup = FABRIC MANAGER   x  KUBERNETES MANAGER  x  ENABLED SERVICES
                     (netris)            (cudn_evpn)            (VMaaS)
                     (agentless_net)     (k8s_only)             (BMaaS)
                     (provider's own)    (none)                 (CaaS)
                     (none)
```

- **Fabric Manager**: the plug-in that configures the provider's physical
  network: switches, routing, NAT, external addresses, and bare-metal switch
  ports. Required, except in the VM-only
  [Kubernetes-only profile](#kubernetes-only-no-fabric-manager).
- **Kubernetes Manager**: the OSAC plug-in that connects VMs on the
  OpenShift cluster that hosts them to the tenant networks. Needed only for
  VMs.
- **Enabled services**: which of VMaaS, BMaaS, and CaaS the deployment offers.

The tenant never sees these choices. The same tenant resources work the same
way on every supported combination.

## What a tenant gets

| Resource | What it is | Cloud analogy |
|---|---|---|
| VirtualNetwork | A private, isolated IPv4 network; VMs, servers, and cluster nodes can share one | VPC |
| Subnet | An address range inside a VirtualNetwork; VMs, servers, and cluster nodes can share one | Subnet |
| SecurityGroup | Firewall rules: which traffic may enter and leave a workload | Security group |
| ExternalIP | An address from a provider-owned pool, outside the tenant network | Elastic / floating IP |
| ExternalIPAttachment | Inbound access: maps an ExternalIP to one workload | Floating IP association |
| NATGateway | Outbound access: lets a whole VirtualNetwork reach outside through one ExternalIP | NAT gateway |

Key behaviors:

- **Ready on day one.** When a tenant is created, OSAC automatically creates a
  default VirtualNetwork, Subnet, SecurityGroup, and NATGateway. A tenant can
  start workloads without any networking setup. The provider chooses the
  default firewall rules once, for all tenants (the shipped default allows
  all outbound traffic and no inbound traffic).
- **Isolation.** Different VirtualNetworks, even of the same tenant, cannot
  reach each other privately, and may reuse the same address ranges.
- **Addresses are automatic.** Workloads get their address by DHCP; tenants
  never assign IP addresses by hand.
- **Inbound and outbound are separate.** A NATGateway gives outbound access
  only; inbound access needs an ExternalIP attached to the workload. A tenant
  can also ask OSAC to create and clean up that ExternalIP automatically when
  creating a workload.
- **"External" does not mean "internet".** An ExternalIP is reachable wherever
  the provider routes its pool: the internet, a corporate network, or a
  private backbone.
- **Create and delete, not edit.** Networking resources are fixed once created
  and are replaced by deleting and recreating them. The one exception is
  SecurityGroup rules, which can be replaced in place; the new rules reach
  every workload that uses the group without recreating it.
- **Firewall rules depend on the workload.** SecurityGroups are always
  enforced on VMs. On bare-metal servers and cluster workers they are
  enforced only if the Fabric Manager supports it; with Netris and
  AgentlessNet they are not, so those servers are isolated by their network
  but not filtered.
- **Safe ordering.** OSAC refuses to create something before what it depends
  on is ready, and refuses to delete something still in use, with a clear
  message.

## How it works

```
 Tenant (UI / CLI / API)
          |
          v
 +---------------------+     stores resources, checks rules,
 | Fulfillment service |     creates one object per resource
 +---------------------+
          |
          v
 +---------------------+     runs each step as an automation job
 |    OSAC operator    |---------------------------------+
 +---------------------+                                 |
          |                                              |
          v                                              v
 +----------------------------+          +-------------------------------+
 | Kubernetes Manager         |          | Fabric Manager                |
 | (OSAC: cudn_evpn)          |          | (Netris, AgentlessNet, or the |
 | VM networking on the       |          |  provider's own)              |
 | VM cluster                 |          | switches, routing, NAT,       |
 +----------------------------+          | external IPs, server ports    |
                                         +-------------------------------+
```

- **One contract, many backends.** OSAC defines a fixed set of tasks a Fabric
  Manager must implement (create a network, attach a server, allocate an
  external address, and so on). Any backend that implements them plugs in
  without changes to OSAC. A provider can
  [bring its own network orchestration](#the-providers-own-fabric-manager)
  by writing a Fabric Manager for equipment OSAC does not ship.
- **Defined by tests.** The
  [conformance suite design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7068-conformance-suite/design.md)
  has one test profile per service (VMs, bare metal, clusters). The provider
  runs it in its own lab against its Fabric Manager and reports the result;
  a service's networking is supported on a backend only with a passing
  report for that service. OSAC does not enforce the report, and tests of
  traffic behavior itself (isolation, firewall enforcement) are a planned
  follow-up.
- **Chosen once.** The provider sets these at installation, and they do not
  change while tenants exist:
  - the managers, the default network ranges and firewall rules, and how
    each Subnet's addresses are shared between VMs, servers, and cluster
    ingress. To change any of them, the provider deletes every tenant and
    workload, then applies the new values;
  - adding BMaaS or CaaS later, which also needs every tenant deleted first;
  - whether OSAC configures the provider's network at all
    ([provider networking](#provider-networking-disabled) on or off). This
    one cannot change without reinstalling OSAC.

## The backends

### Netris (Fabric Manager, shipped with OSAC)

For data centers whose switches are managed by a
[Netris](https://www.netris.io/) controller. Netris builds the tenant
networks on the switches using EVPN-VXLAN, a standard way to run many
isolated networks over one physical fabric. Dedicated Netris gateway servers
(SoftGates) at the edge of the fabric handle NAT and external addresses.

- Works for VMs (together with `cudn_evpn`), bare-metal servers, and clusters.
- Lets VMs and bare-metal servers share one Subnet.
- The only OSAC-shipped backend that supports Ethernet east-west domains
  ([FabricDomain](#high-performance-east-west-networking)).
- Firewall rules are not applied to bare-metal servers or cluster workers;
  they are applied to VMs by the Kubernetes Manager.
- The provider prepares the Netris controller, switches, gateways, and
  upstream routing before installing OSAC.

### AgentlessNet (Fabric Manager)

For providers with standard managed switches and no SDN controller. OSAC
configures the switches directly (Cumulus Linux is the validated platform)
and uses a Linux "net node" server for routing, DHCP, and NAT. Each Subnet
becomes a VLAN, and each VirtualNetwork becomes an isolated routing domain on
the net node. Nothing extra runs on the switches, hence "agentless".

- Designed for bare-metal servers.
- No VMs yet: no Kubernetes Manager can pair with it today.
- Clusters and east-west domains are not covered by its design yet.
- Firewall rules are not enforced yet; traffic within a VirtualNetwork is
  allowed.
- Limited to a single Layer 2 switching domain, and by the VLAN range in it:
  at most about 4,000 Subnets.

### The provider's own Fabric Manager

A provider that already runs its own network orchestration (another SDN
controller, its own automation) can keep it and connect it to OSAC by
writing a Fabric Manager:

1. Implement the contract's tasks as an Ansible role that calls the
   provider's own network API.
2. Package it in an automation image built on OSAC's image, rebuilt for each
   OSAC release.
3. Register it with OSAC at installation (a small configuration object that
   names the role and what it supports).
4. Run the conformance suite in a lab for each service it will support.

It supports whatever services it passes the conformance suite for. To run VMs
it must support EVPN-VXLAN so it can pair with `cudn_evpn`. The
[Fabric Manager guide](../guides/networking/customer-fabric-manager-guide.md)
walks through every step.

### cudn_evpn (Kubernetes Manager, shipped with OSAC)

Connects VMs to the tenant's networks on the OpenShift cluster that hosts
them: the management cluster or a [dedicated VM cluster](#vms-on-dedicated-vm-clusters). It uses the OVN-Kubernetes networking built into OpenShift to
extend each tenant Subnet from the switches onto the cluster nodes over
EVPN-VXLAN, so VMs, bare-metal servers, and the outside world see one
network.

- Required to run VMs on a provider fabric (the
  [Kubernetes-only profile](#kubernetes-only-no-fabric-manager) runs VMs
  without one).
- Applies SecurityGroups to VMs as Kubernetes network policies.
- One Subnet per VirtualNetwork can host VMs (in a tenant's default network,
  the default Subnet); bare-metal servers can use any Subnet.
- Requires BGP peering between the cluster nodes and the fabric, and an
  OSAC release whose management cluster runs OpenShift 4.22 or later.
- Requires a Fabric Manager that supports EVPN-VXLAN (today, Netris or the
  provider's own).
- Once it is selected, no SecurityGroup in the deployment can have an
  ICMP-only rule (Kubernetes network policies cannot express one); tenants
  use the "all protocols" rule, which includes ICMP.

### Kubernetes-only (no Fabric Manager)

For providers that offer only VMs and want to keep full control of their
existing network. OSAC does not touch the switches: tenant networks exist
only inside the OpenShift cluster, and the provider's network carries the
traffic as it does today.

- VMs only, on the management cluster only (not on dedicated VM clusters);
  bare metal and clusters cannot be enabled with this profile.
- Tenants keep the same resources: VirtualNetworks, Subnets, SecurityGroups
  (enforced on the VMs), ExternalIPs, and NATGateways.
- Each VirtualNetwork is its own OpenShift network (a CUDN) inside the
  cluster, which isolates it from other VirtualNetworks.
- The provider supplies a range of external addresses reachable on the
  cluster nodes' network.
- Inbound access through an ExternalIP is limited to one list of ports set by
  the provider for the whole installation (default: SSH, TCP 22).
- One Subnet per VirtualNetwork can host VMs.
- Requires OpenShift 4.22 or later; new installations only.

See the
[Kubernetes-only networking design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7436-kubernetes-only-k8s-manager-networking/design.md).

### Provider networking disabled

A provider can install OSAC without any provider networking. Tenants can
still create networking resources (so their tooling works), but OSAC
configures nothing on the network: there are no ExternalIPs, no NAT, and no
isolation guarantees. VMs use the cluster's default network, bare-metal
servers stay on the provider's provisioning network, and the provider makes
cluster endpoints reachable by its own means. This choice is made at
installation and cannot change later, and such a deployment cannot obtain a
networking conformance report. See
[Choosing the networking settings](../guides/installation/customer-install-guide.md#441-choosing-the-networking-settings)
for how to disable it (`global.networking.provisioningEnabled: false`).

## What works with what

| | Netris | AgentlessNet | Provider's own | Kubernetes-only | Networking disabled |
|---|---|---|---|---|---|
| VMs (VMaaS) | Yes, with cudn_evpn | Not yet | If EVPN, with cudn_evpn | Yes, management cluster only | Yes, without tenant networking |
| VMs on dedicated VM clusters | Yes, with cudn_evpn | Not yet | If EVPN, with cudn_evpn | No | Yes, without tenant networking |
| Bare-metal servers (BMaaS) | Yes | Yes | If conformant | No | Yes, provisioning network only |
| Clusters (CaaS) | Yes | Not designed yet | If conformant | No | Yes, endpoints by provider |
| VMs and servers on one Subnet | Yes | n/a | If EVPN, with cudn_evpn | n/a | No |
| ExternalIPs and NAT | Yes | Yes | If conformant | Yes, fixed inbound ports | No |
| Firewall rules on VMs | Yes (cudn_evpn) | n/a | Yes (cudn_evpn) | Yes | No |
| Firewall rules on bare metal and cluster workers | No | Not yet | Provider-specific | n/a | No |
| East-west domains (FabricDomain) | Ethernet | No | If it declares it | No | No |

The Kubernetes Manager (`cudn_evpn`) matters only for VMs; bare metal and
clusters work the same with or without it. The AgentlessNet column reflects
its design; its implementation is still under review.

Two rules apply to every setup:

- CaaS requires BMaaS, because in the networking design cluster workers are
  bare-metal servers. Clusters with VM workers are a separate requirement
  that the networking design does not cover yet.
- Enable every service the provider will offer, and select `cudn_evpn` if it
  may ever offer VMs, before the first tenant is created. Every tenant gets
  a default network, so adding BMaaS, CaaS, or VMs later is not supported
  without deleting all tenants. (The general per-service enablement design
  allows adding services later; for networking this conflict is still
  open.)

## Networking per service

**Virtual machines.** A VM connects to one Subnet and gets an address from
the VM part of that Subnet's range. It keeps the same address across restarts
and live migration. Its SecurityGroups are enforced on the cluster. Inbound
access is through an ExternalIP, outbound through the VirtualNetwork's
NATGateway. With `cudn_evpn`, VMs can use only one Subnet of each
VirtualNetwork (in a tenant's default network, the default Subnet);
bare-metal servers can use any Subnet.

### VMs on dedicated VM clusters

By default, VMs run on the management cluster, next to OSAC itself. The
provider can instead run VMs on one or more dedicated VM clusters, so tenant
traffic and failures stay off the cluster that runs OSAC:

- The provider registers each VM cluster with OSAC and prepares it for
  tenant networking once, together with its network team. No per-tenant or
  per-VM network setup is needed.
- When a tenant is created, the provider assigns it one VM cluster (or the
  management cluster). All the tenant's VMs run there, and its networks work
  there the same way. Tenants do not see or choose the cluster, and the
  assignment cannot change later.
- A cluster that is not prepared for networking cannot be assigned, and a
  cluster can be removed only when no tenant uses it.
- OSAC itself still runs on one management cluster.

See the
[per-tenant VM clusters design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7305-remote-vm-cluster-networking/design.md).

**Bare-metal servers.** OSAC installs the server on the provider's
provisioning network, then moves the server's chosen network port onto the
tenant Subnet and reboots it so it picks up its tenant address. On deletion,
OSAC first powers the server off while it is still on the tenant Subnet, then
returns its ports to the provisioning network, where the server is cleaned
and released. Cleaning never boots the tenant's operating system, so tenant
software never runs on the provisioning network. The tenant can choose which
data port to use. Only data ports move; the server's out-of-band management
(BMC) connection and its other ports are never touched.

**Clusters.** Cluster workers are bare-metal servers on the tenant Subnet; the
control plane runs on the provider's management cluster. With provider
networking enabled, every cluster from a standard template automatically
gets two ExternalIPs, one for its API and one for its applications
(ingress), plus DNS names in the provider's configured zone
(`api.<cluster>.<domain>`, `api-int.<cluster>.<domain>`, and
`*.apps.<cluster>.<domain>`). The records go to AWS Route 53, to the
provider's own DNS server (BIND, through standard dynamic DNS updates), or
are created by hand. A cluster's VirtualNetwork needs a NATGateway
so the workers can reach the control plane; the default VirtualNetwork
already has one. OSAC also adds a cluster SecurityGroup that allows traffic
from the cluster's Subnet, all outbound traffic, and web traffic (ports 80
and 443) to the applications; like other rules, it is not enforced on
bare-metal workers with Netris.

## External connectivity

- The provider creates one or more **ExternalIP pools** from address ranges it
  owns and routes to its fabric. Pools are shared by all tenants; tenants see
  only how many addresses are left.
- A tenant picks a pool, never a specific address.
- **Inbound** = ExternalIP + ExternalIPAttachment to a VM, server, or cluster
  endpoint. All ports pass through; the workload's SecurityGroups decide what
  is allowed. On bare metal with Netris or AgentlessNet nothing filters it,
  so every port of the server is reachable wherever the pool is routed.
- **Outbound** = one NATGateway per VirtualNetwork, using one ExternalIP.
- ExternalIPs and NATGateways are the networking resources that are metered
  for billing.
- When the pools run out, new ExternalIPs, new tenants (with provider
  networking enabled, every tenant's default NATGateway uses one ExternalIP),
  new clusters, and VMs or servers that ask for
  automatic external access fail until the provider adds a pool. A tenant
  whose setup failed this way is deleted and recreated by the provider; it
  does not recover on its own.

## What the provider prepares

Before installing OSAC, the provider's platform and network teams prepare:

- **Platform:** OpenShift 4.22 or later for the management cluster, with
  access to the internet (image registries and, for clusters, operator
  catalogs).
- **Address plan:** the ranges the infrastructure already uses (management,
  provisioning, node, storage networks), which tenants may not use, and the
  ranges for ExternalIP pools, routed to the fabric edge.
- **Fabric, depending on the backend:**
  - Netris or the provider's own Fabric Manager: its network controller and
    switches, ready for OSAC to configure.
  - AgentlessNet: managed switches (Cumulus Linux) and a Linux net node
    server.
  - VMs on a provider fabric (`cudn_evpn`), in addition: EVPN-VXLAN on the
    fabric, BGP peering between the VM cluster nodes and the switches, and an
    underlay that carries slightly larger frames (at least 1,550 bytes).
  - Kubernetes-only: no fabric work; a range of external addresses reachable
    on the cluster nodes' network.
  - Provider networking disabled: nothing.
- **Bare metal and clusters:** a provisioning network and an isolated
  management (BMC) network for the servers, and a record of which switch
  port each server port connects to.
- **Clusters:** a free address range on the management network for cluster
  API addresses, and a DNS zone for cluster names.

See [Installing with provider networking](../guides/installation/customer-install-guide.md#44-installing-with-provider-networking)
for the exact settings.

## High-performance east-west networking

AI workloads need fast server-to-server links in addition to the normal
network. A **FabricDomain** groups a tenant's bare-metal servers into an
isolated domain on a high-performance fabric.

- **Ethernet (for example RoCE / Spectrum-X):** designed, using Netris.
- **InfiniBand and NVLink:** the API leaves room for them; not designed yet.
- Bare-metal servers only; not VMs and not cluster workers.
- The tenant lists the servers explicitly; changing the list means deleting
  and recreating the domain.

See [Ethernet FabricDomains](../guides/admin/fabric-domains.md).

## Out of scope

The following are outside the accepted networking design:

- IPv6 and dual-stack.
- Disconnected (air-gapped) deployments with provider networking enabled.
- Static IP addresses for workloads; addresses always come from DHCP.
- Stateless network ACLs; OSAC firewall rules are stateful SecurityGroups.
- More than one network interface per VM, server, or cluster; NIC bonding and
  VLAN trunking for tenants. Several multi-NIC designs for VMs are in
  review.
- Connecting two VirtualNetworks to each other (peering).
- Tenant-managed DNS zones, load balancers, and internet gateways.
- Networking quotas and bandwidth metering.
- Using DPUs / SmartNICs for OSAC tenant isolation, firewalling, or offload.
- DNS names for individual VMs and bare-metal servers (only clusters get
  names).
- Per-tenant default networks or firewall rules; defaults are the same for
  every tenant.
- Network technologies other than EVPN-VXLAN for VMs on a provider fabric,
  and Kubernetes Managers written by providers.
- More than one management cluster (hub). Dedicated VM clusters are
  supported ([above](#vms-on-dedicated-vm-clusters)); OSAC itself runs on one
  management cluster.
- Changing the managers, enabled services, or defaults while tenants exist.

## Glossary

- **BGP:** the routing protocol networks use to tell each other which
  addresses they can reach.
- **DHCP:** the standard way a machine receives its IP address
  automatically.
- **EVPN-VXLAN:** a standard way to run many isolated tenant networks over
  one shared physical network.
- **Hub (management cluster):** the provider's OpenShift cluster that runs
  OSAC itself and, by default, the tenants' VMs.
- **VM cluster:** an OpenShift cluster registered with OSAC to host tenant
  VMs instead of the management cluster.
- **Kubernetes network policy:** a firewall rule applied by OpenShift to
  traffic of the workloads it runs.
- **NAT:** translating private addresses to an external one; outbound NAT
  lets private workloads reach outside, inbound NAT maps an external address
  to one workload.
- **SDN controller:** software that configures a whole fleet of network
  switches centrally (for example Netris).
- **VLAN:** a simple way to split one physical network into separate
  segments, limited to about 4,000 segments.

## Further reading

Designs (enhancement proposals):

- [Unified networking](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-unified-networking/design.md)
- [Default networking](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-default-networking/design.md)
- [Network manager integration contract](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-network-manager-integration-contract-networking/design.md)
- [VMaaS networking](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1435-vmaas-networking/design.md),
  [CaaS networking](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1436-caas-networking/design.md),
  [BMaaS networking](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md)
- [Netris Fabric Manager](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-2434-netris-fabric-manager-networking/design.md),
  [AgentlessNet Fabric Manager](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-3664-agentless-vlan-fabric-manager/design.md),
  [CUDN EVPN Kubernetes Manager](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-4291-cudn-evpn-k8s-manager-phase-1-networking/design.md),
  [Kubernetes-only networking](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7436-kubernetes-only-k8s-manager-networking/design.md)
- [Per-tenant VM clusters](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7305-remote-vm-cluster-networking/design.md)
- [Conformance suite](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-7068-conformance-suite/design.md)
- [Multi-fabric east-west networking](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1382-multi-fabric-east-west-networking/design.md)

In this repository:

- [Fabric Manager guide](../guides/networking/customer-fabric-manager-guide.md):
  building your own Fabric Manager
- [Installing with provider networking](../guides/installation/customer-install-guide.md#44-installing-with-provider-networking)
- [Tenant networking guide](../guides/developer/networking-guide.md)
- [Ethernet FabricDomains](../guides/admin/fabric-domains.md)
- [Networking architecture decisions](../agent-context/networking-decisions.md)
