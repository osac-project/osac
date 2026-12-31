# OSAC Ansible Project

This repository contains the Ansible automation layer for
[OSAC (Open Sovereign AI Cloud)](https://github.com/osac-project).
It provides the playbooks, roles, and collections that provision and manage
infrastructure resources — networking, compute, bare-metal hosts, and
OpenShift clusters — when triggered by the
[osac-operator](https://github.com/osac-project/osac-operator) via
Ansible Automation Platform (AAP).

## How it fits into OSAC

OSAC is composed of three main components:

```
User ─► fulfillment-service (API) ─► osac-operator (watches K8s CRs) ─► AAP ─► osac-aap (this repo)
```

1. **[fulfillment-service](https://github.com/osac-project/fulfillment-service)** —
   The backend API that users interact with. It exposes available resource types
   (NetworkClasses, ComputeClasses, ClusterTemplates) that are auto-discovered
   from this repo.
2. **[osac-operator](https://github.com/osac-project/osac-operator)** —
   A Kubernetes operator that watches Custom Resources (VirtualNetwork, Subnet,
   SecurityGroup, ComputeInstance, ClusterOrder, etc.) and triggers AAP job
   templates to provision them.
3. **osac-aap (this repo)** — The Ansible automation that actually creates
   infrastructure. Networking jobs run the generic playbook
   `playbook_osac_network_task.yml`, which includes the task file of the
   manager role the operator names in `osac_job_vars`, following the network
   manager contract. `resource.id` is the stable Fulfillment API ID used for
   backend ownership; `resource.metadata.uid` identifies the Kubernetes object
   represented by the snapshot. Other playbooks receive their CR in
   `osac_job_vars.resource`. The per-resource networking playbooks are not the
   job-template entry points.

For deployment environment variables and hosted-cluster DNS zone setup, see
the [AAP configuration guide](docs/aap-configuration.md).

## What it provisions

### Networking

Playbooks for the full VirtualNetwork → Subnet → SecurityGroup lifecycle, with
pluggable backends:

| Implementation | Role | Backend |
|----------------|------|---------|
| `cudn_net` | ClusterUserDefinedNetwork (CUDN) on OpenShift | OVN-Kubernetes |
| `cudn_evpn` | OSAC Kubernetes Manager for network type `evpn`: VirtualNetwork namespace, EVPN CUDN and SecurityGroup NetworkPolicies ([README](collections/ansible_collections/osac/templates/roles/cudn_evpn/README.md)) | OVN-Kubernetes EVPN |
| `openperouter_evpn` | OSAC Kubernetes Manager for secondary VM interfaces on network type `evpn`; no registration selects it yet ([README](collections/ansible_collections/osac/templates/roles/openperouter_evpn/README.md)) | OpenPERouter, NMState, OVN-Kubernetes |
| `netris` | Netris Controller API | Netris |
| `agentless_net` | API-ID-keyed VirtualNetwork namespace plus Subnet VLAN, gateway, and per-VirtualNetwork DHCP | AgentlessNet |
| `openstack` | OpenStack Neutron | Neutron |

The `agentless_net` Fabric Manager uses the generic network-task playbook.
Its VirtualNetwork task provisions the namespace, transit uplink, and forwarding
baseline. Subnet tasks manage VLAN, gateway, and DHCP state; Subnet VLANs are
added to configured Cumulus trunks, and the role does not move a host access
port. Task snapshots provide the Fulfillment API IDs used to own this state.

AgentlessNet registers shared ExternalIPPools and reserves ExternalIP addresses
in SQLite by Fulfillment API ID. An ExternalIP create task returns the typed
`osac_result.external_ip.address`; the operator validates it before writing
`ExternalIP.status.address`. Release removes the reservation. ExternalIP
attachments receive the controller-supplied ExternalIP and destination
snapshots without querying or patching Kubernetes. The role supports tenant
VirtualNetwork destinations and provider-management destinations. It
stores attachment state by API ID, installs whole-address DNAT and scoped host
forwarding, then announces the ExternalIP `/32` through local FRR. Detach
withdraws the route before removing forwarding, DNAT, and matching conntrack
entries. The provider reservation remains held until release succeeds and
Fulfillment removes the ExternalIP record. Provider BGP peers are configured
outside these jobs.

A provider-management destination resolves its host path before any write: the
net-node must route the management VIP through exactly one egress interface
(checked with an IPv4 fibmatch route lookup that rejects local, missing, and
multi-interface ambiguous paths), and the resolved path plus the tenant
VirtualNetwork host uplinks that existed at attach time are saved with the
attachment. Missing or ambiguous management routing is rejected before state
or address claims change. The lookup runs twice: a rejection before
reservation changes no state or claim, while the same failure under the
firewall lock after the `provisioning` row and address claim are committed is
retryable and retains both until a retry converges or the attachment is
detached. An attachment destination equal to a reserved ExternalIP address is
rejected, and ExternalIP allocation skips every attachment destination
address, because publishing a management `/32` would otherwise blackhole an
existing VIP. Attach reports success only after the DNAT, forwarding, and
installed `/32` route are verified; detach uses the saved path even when
deployment settings changed and keeps the address claim until cleanup
succeeds. Interface settings may change, but detach replays that path on the
node selected by the current inventory against the configured state file, so
the original node and state file must stay available until cleanup completes.
Only the saved per-VirtualNetwork uplinks receive hairpin
translations. A VirtualNetwork deleted after the attach is retired from the
active rule set on the next reconcile: its DNAT and hairpin rules are removed
while the saved snapshot keeps them for detach, and VirtualNetworks created
after the attach are not added until the attachment is recreated. A live
VirtualNetwork whose saved uplink is missing or not owned fails the attach
retryably.

The physical apply and DHCP lease query paths support BMaaS. AgentlessNet's
SecurityGroup tasks are documented physical-policy no-ops; they do not establish
SecurityGroup policy conformance.
For NATGateway tasks, AAP reads the controller-supplied ExternalIP and
VirtualNetwork snapshot and keeps the ExternalIP reservation until cleanup.
It translates the complete immutable VirtualNetwork CIDR, excluding the saved
transit `/31`, with a constant two-rule namespace pair. It installs explicit
SNAT, scoped host forwarding and a NAT bypass rule, and announces the ExternalIP
`/32` through local FRR. Subnet creation and deletion do not inspect or reconcile
NATGateway state. NATGateway delete withdraws the route before removing SNAT,
the transit exemption, and matching conntrack state.
SecurityGroups remain unsupported.

All AgentlessNet provider state uses schema version 1 in a SQLite database at
`AGENTLESS_NET_STATE_FILE` (default `/etc/osac/agentless_network_state.sqlite3`).
The current schema is created directly at v1 with `virtual_networks`,
`subnets`, `external_ip_pools`, `external_ips`, `attachments`, and
`nat_gateways`. Earlier schema-v1 layouts are recognized and upgraded only by
adding the missing consumer tables in one transaction; unknown layouts fail
closed. These tables
store VirtualNetwork, Subnet, immutable ExternalIPPool and ExternalIP state,
attachment-owned cleanup snapshots, and NATGateway route cleanup identity.
The stored `uid` and `fulfillment_id` values for OSAC resources come from the
snapshot's `id` field, which is the stable Fulfillment API ID; they are not the
Kubernetes `metadata.uid`. `external_ips` reserves one provider IPv4 address
per ExternalIP API ID and pool. `attachments` retains the
ExternalIP, target, Subnet, VirtualNetwork and exact route/rule inputs until
provider cleanup succeeds. `nat_gateways` retains the NATGateway, ExternalIP,
VirtualNetwork, provider interfaces, route next hop, and cleanup identity until
provider cleanup succeeds. The
`virtual_networks` table stores each VirtualNetwork's immutable CR CIDR and one
API-ID-keyed `/31` transit link allocated from the provider transit pool. The `subnets` table
stores each Subnet API ID, its parent VirtualNetwork API ID and tenant, the
global VLAN ID, and saved gateway/DHCP state.

There is no SQLite migration to a new schema version and no in-application
downgrade path. One in-place rebuild exists within schema v1: on a supported
tenant-only v1 database, the first validated management attach transactionally
rebuilds the `attachments` table so management rows can omit the VirtualNetwork
and Subnet keys, preserving the tenant rows and their data; the schema version
and its contract marker are unchanged. An existing
database with an unexpected v1 layout or a different `user_version` fails
closed without being changed; an operator must handle disposable development
state out of band before using this v1 layout. The OSAC-6306/OSAC-6307 schema-v1 rule
intentionally supersedes the schema-v2/additive-migration provision in the
[OSAC-3664 Agentless VLAN Fabric Manager design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-3664-agentless-vlan-fabric-manager/design.md).

### Disposable lab state reset

Legacy lab state is not migrated or adopted. Before switching layouts, stop
provisioning and concurrent AAP jobs and coordinate a maintenance window with
the lab owner. Preserve the old state and inventory for ownership review. When
possible, use the old version's normal delete workflow before upgrading;
otherwise manually identify and remove only the old deployment's resources.
Coordinate switch access-port restoration and trunk VLAN membership cleanup
with network-node cleanup: Subnet VLAN/gateway interfaces, per-VirtualNetwork
dnsmasq service and configuration/lease files, namespaces and transit uplinks,
and owned forwarding/NAT rules and advertised ExternalIP routes. Shared switch
VLANs and host rules require checking other users before removal.

The current cleanup path is in `agentless_net_state.py`
(`prepare_delete_subnet`, `release_subnet`, `delete_and_remove_virtual_network`)
and the `agentless_net_subnet.py` / `agentless_net_network.py` provider helpers.
It relies on saved ownership and dependency ordering; it cannot infer or adopt
legacy resources. Only after verifying provider cleanup should the lab owner
reset the persisted state and recreate resources with the new version. Deleting
the database alone loses ownership/allocation records and can orphan VLANs,
namespaces and dnsmasq processes; a fresh allocator may then reuse live IDs.
This is a manual, lab-only reset procedure, not an in-place upgrade path.

Existing labs must also plan a coordinated registration/NetworkClass replacement
or reinstall to pick up `security_group_icmp`: the AgentlessNet registration
ConfigMap is immutable, and the operator derives capabilities only until the
NetworkClass first becomes READY. A Helm upgrade alone cannot refresh this
capability on an existing READY class; respect dependency guards and the manual
cleanup above rather than deleting live resources indiscriminately.

AgentlessNet ExternalIPPool and ExternalIP jobs use the same inventory and
state-file settings as VirtualNetwork jobs. Inventory describes exactly one
network node; pool registration and address reservation do not require switch
inventory. ExternalIP create returns `osac_result.external_ip.address`, and
release is keyed by the same stable API ID. Fulfillment holds pool capacity
until the ExternalIP record is removed after successful provider cleanup.
Subnet jobs receive the parent VirtualNetwork snapshot through
`osac_job_vars.virtual_network`; AgentlessNet uses its API ID and the supplied
Subnet data, so the AAP job does not need Kubernetes credentials to look up the
parent.
Both addresses are endpoints: the host uses the base address and acts as the
namespace default gateway; the namespace uses the next address. The `/31` link
reserves no network or broadcast address and is not an OSAC Subnet, and it is
allocated from the provider-owned `AGENTLESS_NET_TRANSIT_POOL` instead of the
VirtualNetwork CIDR, so tenant Subnets cannot collide with it. This
implementation retains the SQLite store; it differs from the
[accepted AgentlessNet design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-3664-agentless-vlan-fabric-manager/design.md),
which specifies a separate `/30` transit pool and JSON state. The transit route
is intended to take precedence over the host's default route; existing
more-specific host routes that overlap the transit block are rejected.

Host uplink names use the reserved `osacvn` prefix. Two shared host `FORWARD`
rules isolate all such interfaces, keeping firewall rule count independent of
the number of VirtualNetworks.

The state-file flock protects short SQLite transactions. A bounded 256-file
lock pool serializes operations for each resource API ID while provider commands
run; Subnet operations use the parent VirtualNetwork API ID lock so siblings
cannot overwrite shared DHCP configuration. Hash collisions can serialize
unrelated IDs. A short firewall lock protects the shared host `FORWARD` rules.
Failed creates retain their allocation for retry. Deletes retain Subnet rows
until DHCP, namespace-interface, trunk-membership, and VLAN cleanup is verified.
The module rejects unsupported database versions, corrupt state, and unsafe
owner or file modes; do not delete the state database to clear an error. The
unified allocator uses its SQLite VLAN pool and does not call the legacy JSON
VLAN allocator. Deployments sharing switches with legacy CaaS workflows must
configure disjoint VLAN pools.

Each AgentlessNet VirtualNetwork and Subnet job reads serialized YAML or JSON from
`AGENTLESS_NET_VN_INVENTORY` in the existing `network-fulfillment-ig` ConfigMap,
which the networking worker imports through `envFrom`. It must describe
exactly one authoritative host under `all.children.net_nodes.hosts`, with
`ansible_host` and `ansible_user`, plus an optional port (default `22`) and
`ansible_become` boolean (default `true`). Do not put password fields anywhere
in the ConfigMap. For example:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: network-fulfillment-ig
  namespace: <aap-worker-namespace>
data:
  AGENTLESS_NET_VN_INVENTORY: |
    all:
      children:
        net_nodes:
          hosts:
            network-node:
              ansible_host: <ssh-host>
              ansible_user: <ssh-user>
              ansible_port: 22
              ansible_become: true
        switches:
          hosts:
            leaf-1:
              ansible_host: <cumulus-host>
              ansible_user: cumulus
              # Optional; omitted values default to cumulus.
              ansible_network_os: cumulus
              trunk_ports: [swp1, swp3]
```

VirtualNetwork-only jobs may omit the `switches` group. Subnet jobs require at
least one Cumulus host with a nonempty list of safe `trunk_ports`. The saved
Subnet VLAN is converged on each declared trunk; the role does not assign host
access ports. Before reserving a new Subnet, the role reads every switch's
normalized VLAN state from the `ansible_network.network_runner` collection,
which reports interface memberships together with the provider's internal and
L3-VNI reserved VLAN ranges. Switch commands stay in the collection's provider;
the role only consumes the normalized result.
The SQLite allocator chooses the lowest available VLAN from 1–4094 after
excluding those observed IDs and every saved allocation. Existing Subnet UIDs
reuse their saved VLAN, including allocations from the former 100–199 range.
The managed-node trunk defaults to `eth1`; SSH host, username, credentials,
physical switch trunks, and the optional SSH port remain infrastructure
configuration.

Configure SSH with an AAP machine credential, a mounted private-key path, or
`AGENTLESS_NET_SSH_PRIVATE_KEY` from the existing `network-fulfillment-ig`
Secret. When the Secret key is used, the role writes it to a mode-0600
temporary file on the worker and removes it after the operation, including
failures. Missing or invalid inventory fails before provider mutation.
Configure nonsecret values through the existing
[AAP instance-group configuration](../osac-installer/docs/network-backend.md#caas-on-netris).
Tenant VirtualNetwork and Subnet create commands and API inputs remain
unchanged; VLAN bounds and DHCP-manager selection are internal provider details.

The managed node must be reachable by SSH and provide Python 3, `iproute2`,
`iptables` with conntrack support, `dnsmasq`, `ss`, and privilege escalation.
The role derives its DHCP manager on that node: it reuses the manager identified
by an existing VN-owned service file, otherwise selects running systemd when
available or the dedicated Supervisor daemon when reachable. Missing or
conflicting service-manager state fails before switch changes. No DHCP manager
selector is required in the ConfigMap. The role enables IPv4 forwarding and a
permit-all `FORWARD` policy inside the namespace. It does not change the host
forwarding sysctl; interface-scoped host drops keep traffic isolated between
VirtualNetworks. NAT, SecurityGroups, and VMaaS/CaaS workload attachment remain
unsupported. The backend adds a local `/32` route but does not configure
upstream BGP peers. A VirtualNetwork without a Ready
Subnet cannot make `DefaultNetworkingReady` true. Replacing a networking
manager requires draining and replacing its resources; changing an existing
VN's backend is unsupported.

The unified SQLite allocator assumes one authoritative allocator per fabric.
Switch discovery avoids VLANs already present on configured switches, but it
does not coordinate atomically with an independently running legacy CaaS JSON
allocator. The legacy CaaS pool and transit-address settings remain in their
existing workflows and do not set unified Subnet VLAN bounds. The SQLite state
path remains available as an advanced `AGENTLESS_NET_STATE_FILE` override.

`AGENTLESS_NET_TRANSIT_POOL` is the provider-owned IPv4 pool each VirtualNetwork
`/31` transit link is allocated from. The installer sets it from
`global.networking.agentlessNet.transitPoolCidr`; it must be `/19` or shorter
and must not overlap the tenant address plan or the provider infrastructure
ranges. It cannot change while VirtualNetworks exist. The pool is shared by
every tenant and a VirtualNetwork holds its `/31` from creation even without a
Subnet, so exhaustion is a provider-wide condition.

`AGENTLESS_NET_IPAM_STATE_FILE` remains the separate legacy CaaS IPAM state
override. `AGENTLESS_NET_EXTERNAL_INTERFACE` selects the uplink for AgentlessNet
ExternalIPAttachment and embedded CaaS step workflows; it does not configure
VirtualNetwork transit links.

Plus MetalLB-based ExternalIPPool / ExternalIP management (`metallb_l2`).

### Compute

- **`ocp_virt_vm`** — Provisions virtual machines on OpenShift Virtualization
  (KubeVirt), with configurable CPU, memory, storage, and network attachments.

### Bare Metal

- **`bm_host_agent_provisioning` / `bm_host_agent_deprovisioning`** — Agent-based
  bare-metal host lifecycle.
- **`bm_host_private_network`** — Private network
  attachment for bare-metal hosts.
- Host lease management and bare-metal provisioning integrations.

### Clusters

- **`ocp_small`**, **`ocp_4_20_ai_maas`**, **`ocp_ci_small`** — OpenShift cluster
  templates with different sizes, authentication methods, and infrastructure
  backends (Netris, agentless_net).
- Multi-step workflow playbooks for hosted cluster create / delete / post-install.

### Tenant-tier OSAC CSI StorageClasses

Whenever a Tenant storage-dispatch job installs the OSAC CSI driver
(`csi_driver_install_enabled: true`, passed by the operator when
`operator.vmaasCsiDriverInstall.enabled` is set — VMaaS CI profiles enable
it), the same dispatch also creates an `osac-<tenant>-<tier>` StorageClass
with the `csi.osac.openshift.io` provisioner for every dispatched tier, so
DataVolumes provision through the driver. There is no separate opt-in: an
installed driver is never left idle. Install-disabled dispatches create no
classes and leave provisioning to the direct provider classes.

The role installs the driver for every provider it serves — `vast`,
`netapp`, `pure` and `lvms`. An LVMS-only dispatch installs the bare driver
core: the `lvms=none` attach no-op, the platform's TopoLVM node socket through
the chart defaults, real fulfillment wiring (endpoint, issuer, and the shared
`osac-controller` credential Secret and trust-manager `ca-bundle` ConfigMap
copied into `osac-csi`), and no vendor plugins. The infrastructure LVMS settings are described in the
[Helm deployment guide](../docs/guides/installation/helm-deployment-guide.md#storage-class).

Stage 1 (backend setup) defers class creation to Stage 2 through
`csi_driver_install_skip_storage_class`, so classes appear only after the
tenant's storage backend is ready. Provider dispatches that follow the CSI
step skip tiers whose class already exists — matched by the
`osac.openshift.io/tenant` and `osac.openshift.io/storage-tier` labels — and
publish the existing class name instead of creating a provider class, so each
tier keeps exactly one class.

Class creation does not migrate existing classes or volumes. If a same-name
class already exists with incompatible provisioner, parameters, reclaim policy
or binding mode, the role fails before modifying any local classes and explains
the prerequisite. Kubernetes makes these fields immutable. For an existing
development installation, check its PVC/PV dependencies and explicitly remove
and recreate the class before enabling the install, or keep the install
disabled. The role never deletes a class automatically; existing compatible
CSI classes remain idempotent.

Before enabling the install on a deployment that already has provider-created
classes (`vast-nfs-*`, `vast-block-*`, `pure-*`), remove or rename every
class that carries the `osac.openshift.io/tenant` and
`osac.openshift.io/storage-tier` labels for a dispatched tier. The installer
creates `osac-<tenant>-<tier>` without checking for other labeled classes,
and two labeled classes for one tier make it ambiguous to the operator's
StorageClass resolution.

## Architecture

```
osac-aap/
├── playbook_osac_*.yml                     # Top-level playbooks (one per AAP job template)
├── collections/ansible_collections/
│   ├── osac/
│   │   ├── service/                        # Shared utility roles (kubeconfig, finalizer, lease, wait_for, ...)
│   │   ├── templates/                      # Pluggable infrastructure roles with meta/osac.yaml
│   │   ├── workflows/                      # Multi-step orchestration (cluster, compute_instance)
│   │   └── config_as_code/                 # AAP configuration (job templates, inventories, credentials)
│   ├── massopencloud/                      # Bare-metal + MOC workflow steps
│   ├── netris/                             # Netris network backend steps
│   ├── nico/                               # NVIDIA NICo bare-metal backend steps
│   ├── dns/                                # DNS management
│   └── ci/                                 # CI-specific steps
├── vendor/                                 # Vendored Ansible collections
├── tests/                                  # Integration test suites
├── samples/                                # Example payloads
└── pyproject.toml                          # Python dependencies (uv)
```

### Key design pattern

Every template role declares its capabilities in `meta/osac.yaml`. For network
roles the file is informational; a registration ConfigMap (`ansible_role`)
selects the role:

```yaml
template_type: network
fabric_manager: <registration-name>
capabilities:
  supports_ipv4: true
  supports_ipv6: false
  supports_dual_stack: false
```

Network roles declare their dispatcher identity for the operator. The installer
owns NetworkClass creation; `agentless_net` is selected through the installer
[overlay instructions](../osac-installer/docs/network-backend.md)
and is not published as a ComputeClass. The generic
resource playbooks then include the selected role without changing the API.

## Upgrading provisioning startup checks

Roll out the OSAC operator before refreshing the AAP project to a revision
with the shared provisioning guard. Guest storage jobs require the owning
Tenant identity from the updated operator. Let queued guest storage jobs
with older inputs finish before refreshing. ClusterOrder endpoint jobs
from older operators already include the original UID in the resource
snapshot and can use the new guard.

If the hub lookup fails, the provisioning job stops before provider work
and reports a retryable error. A confirmed missing, replaced or deleting
resource still stops provisioning.

Install the AAP chart's ClusterOrder reader and refresh the add-on and hosted
cluster post-install instance groups before enabling their new playbooks.
Install the chart in the ClusterOrder namespace, as in the standard OSAC install.
The runner reads ClusterOrders on the hub with this service account and uses
the job's separate administrator kubeconfig for guest operations.

## Pre-requisites

This project uses uv to install Ansible and other Python dependencies.

Install all the necessary dependencies by running:

```
uv sync --all-groups
```

Then you can run commands like this:

```
uv run ansible-playbook ...
```

Or you can activate the virtual environment so all commands are in your `$PATH` by default:

```
source .venv/bin/activate
```

## Re-vendor Ansible collections

This repository explicitly vendors the Ansible collections that are used as
dependencies, they are located in `vendor/` directory. You'll need
to re-vendor them after an update of `collections/requirements.yaml`.

First set your environment in order to be able to pull some of the collections
available only in Red Hat Automation Hub:

```
export ANSIBLE_GALAXY_SERVER_LIST=automation_hub,default
export ANSIBLE_GALAXY_SERVER_AUTOMATION_HUB_URL=https://console.redhat.com/api/automation-hub/content/published/
export ANSIBLE_GALAXY_SERVER_AUTOMATION_HUB_AUTH_URL=https://sso.redhat.com/auth/realms/redhat-external/protocol/openid-connect/token
export ANSIBLE_GALAXY_SERVER_DEFAULT_URL=https://galaxy.ansible.com/
export ANSIBLE_GALAXY_SERVER_AUTOMATION_HUB_TOKEN=<Get your token from https://console.redhat.com/ansible/automation-hub/token>
```

Then re-vendor the collections and apply OSAC's reviewed dependency floors,
unused upstream test-dependency exclusions, targeted test/example corrections,
and credential-example sanitization:

```
make vendor-collections
```
