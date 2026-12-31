# Networking architecture decisions

Read this summary before planning, implementing, or reviewing networking work,
including IP, MAC, or network-attachment data on any provisioned resource.

## Authoritative sources and implementation status

This summary was checked against the accepted designs in `enhancement-proposals`
at commit [`3a23a5c`](https://github.com/osac-project/enhancement-proposals/commit/3a23a5c9ff0e80de5918e2f0b872da24c6ec0921)
on 2026-11-11. Read the applicable full designs before finalizing scope:

- [Unified networking, OSAC-1433](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-unified-networking/design.md)
- [Network Manager integration contract, OSAC-1433](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-network-manager-integration-contract-networking/design.md)
- [Agentless VLAN Fabric Manager, OSAC-3664](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-3664-agentless-vlan-fabric-manager/design.md)
- [Default networking, OSAC-1433](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-default-networking/design.md)
- [VMaaS networking, OSAC-1435](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1435-vmaas-networking/design.md)
- [CaaS networking, OSAC-1436](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1436-caas-networking/design.md)
- [BMaaS networking, OSAC-1437](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1437-bmaas-networking/design.md)

A bootstrap-created `enhancement-proposals/enhancements/` checkout can provide
these documents locally; verify its revision before relying on it. They remain
available through GitHub in a fresh OSAC clone.

These decisions describe the accepted target contract. They do not assert that
every constraint is enforced by the current code. Check [proto sources](../../proto/private/),
[operator APIs](../../osac-operator/api/), and the affected component's guidance
when assessing current behavior. Report implementation/design gaps explicitly.

When a feature exposes an IP, MAC, or attachment field, check whether an
accepted design already commits to it. For unrelated work, exclude overlapping
scope and cite that design. For an intentional revision or extension, name the
superseded or extended design explicitly.

## Accepted contract

1. **Manager responsibilities:** Each deployment selects a required Fabric
   Manager, which owns the physical fabric, external addresses, routing, and
   fabric policy. The Kubernetes Manager is optional and required for VMs; it
   owns VM hub networking. ExternalIP pools and their addresses use Fabric
   Manager tasks. The current contract has 19 Fabric tasks. CaaS guest ingress
   allocation and release are Fulfillment-owned; the Fabric carries guest
   MetalLB's L2 announcements and traffic without reservation or release tasks.
   Keep these responsibilities separate and follow the full design's deployment
   profiles.
2. **Shared networking resources:** VirtualNetwork, Subnet, SecurityGroup,
   ExternalIP, ExternalIPAttachment, and NATGateway serve VMaaS, CaaS, and BMaaS.
   A Subnet can host VMs, bare-metal servers, and cluster nodes.
3. **Provider configuration:** One provider-owned networking hub and one
   deployment NetworkClass are supported. Tenants do not configure NetworkClass.
   This networking boundary does not define hub behavior for other OSAC areas.
4. **Connected, IPv4 deployments:** Disconnected networking, IPv6, and dual-stack
   are outside the accepted support boundary. Do not infer support from legacy
   fields. Manager registrations and allocation requests must follow the IPv4
   contract in the unified design.
5. **External addressing:** ExternalIP replaces PublicIP; an address external to
   a VirtualNetwork need not be internet-routable. Check migration compatibility
   before renaming existing APIs. ExternalIPAttachment provides inbound DNAT;
   NATGateway provides outbound SNAT.
6. **Create/read/delete operations:** Networking specifications and metadata are
   immutable after creation. Read means List/Get. Replacement requires delete
   and recreate under dependency guards. Internal status/condition updates are
   permitted; they do not create a tenant Update/Patch API. The temporary
   OSAC-5679 exception exposes `SecurityGroups.Update` for replacing the full
   ingress and egress rule lists only; the public server fixes the update mask
   so the group ID, name, parent VirtualNetwork, metadata, and status remain
   unchanged. This is a scoped extension to the immutable target contract in
   the OSAC-1433 unified networking design. Provider-side rule reconciliation
   limitations remain tracked separately in OSAC-4888.
7. **Tenant attachments:** A bare-metal instance or cluster has at most one tenant
   network attachment. A VM has one on a primary-role VirtualNetwork and up to
   seven on secondary-role ones. Networking is fixed at creation. Preserve the
   resource-specific message types and compatibility rules below.
8. **DHCP and discovery:** Workloads receive tenant-network addresses through
   DHCP. Discover assigned addresses through the service-specific status and
   feedback paths. BMaaS queries fabric DHCP leases by NIC MAC; CaaS delegates
   host provisioning, port moves, and IP discovery to BMaaS. Check the per-service
   designs for timing and API/ingress VIP allocation.
9. **Pluggable managers:** Managers register type/capabilities through ConfigMaps
   and supply Ansible roles. Adding a manager for existing capabilities does not
   require API changes. Capability types are fixed by the operator; a new
   capability requires an operator change.
10. **Default networking:** Tenant onboarding provisions a VirtualNetwork, IPv4
    Subnet, SecurityGroup, and NATGateway through the normal API/reconcile path.
    `DefaultNetworkingReady` gates tenant readiness. Missing attachment fields
    resolve from ready tenant defaults without replacing supplied values.
11. **Dependency readiness:** Fulfillment validates referenced resources are
    ready at creation. Internal/default/auto-provisioning flows observe the same
    readiness gates and create dependencies in order. Delete is allowed only
    when no active resource references the target, subject to the accepted
    auto-created resource cleanup rules. For BMaaS, a BMI's assigned host name
    is carried into private Fulfillment status. A FabricDomain can list only a
    same-project BMI host that is not being deleted; BMI deletion is rejected
    while any same-project FabricDomain record lists that host, including a
    FabricDomain already being deleted. The dependency ends when the
    FabricDomain record is removed, so tenants delete the FabricDomain first.
    For a projected host, the API rejects BMI deletion before accepting it. If
    the host is not yet projected, the delete reconciler checks the live
    operator host before setting DELETING; a discovered reference leaves the
    lifecycle state unchanged until the tenant removes the FabricDomain.
    FabricDomain create locks the matching BMI rows so create and delete cannot
    both succeed; BMI delete relies on that lock plus the reconciler live-host
    check for the unprojected window. A private synchronization marker keeps
    legacy BMI records from creating FabricDomains until Fulfillment has read a
    concrete host assignment.

## EVPN handoff implementation status

The EVPN handoff amends contract design §4.8–§4.10; this implementation
follows it, and carries `l3Vni` in the stored parent snapshot (pending the
matching EP amendment):

- Fabric `create_virtual_network` with `network_type: evpn` returns
  `{l3_vni: <int>, backend_id?}`. OSAC records it in
  `VirtualNetwork.status.l3Vni` and puts it in the stored `virtual_network`
  snapshot of every Subnet and NetworkAttachment task as `status.l3Vni`. The
  Kubernetes VirtualNetwork tasks get it in their `resource` snapshot at launch.
- Fabric `create_subnet` returns `network_segment: {type: evpn, l2_vni}`,
  recorded in `Subnet.status.networkSegment {type, l2Vni}` and passed to
  Kubernetes tasks as the launch key `network_segment`.
- OSAC rejects a VNI a live resource holds ("VNI already in use") and retries
  while only a deleting resource holds it.
- OVN-Kubernetes serves the VM gateway (`defaultGatewayIPs: [gateway_ipv4]`,
  symmetric IRB into the IP-VRF). The Fabric need not serve it; the Netris
  V-Net is also configured to serve it. `cudn_evpn` sets
  `infrastructureSubnets: [gateway/32, network+2/32]`, route targets
  `0:<l2_vni>` / `0:<l3_vni>` and MTU 1500.
- A VM on a `cudn_evpn` network can ping the node that hosts it, and nothing on
  the node serves it. OVN-Kubernetes treats every EVPN network as advertised and
  SNATs traffic toward the cluster node IPs to the network's management-port
  masquerade IP, so it enters the host through the management port, inside the
  network's VRF. Measured on the single-node lab: the node answers ICMP echo;
  TCP to listening 22 gets a RST from the node kernel (6443 and 10250 are
  refused the same way), which fits `net.ipv4.tcp_l3mdev_accept=0`: sockets in
  the default VRF do not match traffic that arrives on a VRF device; anything
  beyond the node stops at the VRF's `unreachable` default. So isolation of node
  services rests on that kernel default staying 0, not on an OSAC rule. UDP
  matches: with `net.ipv4.udp_l3mdev_accept=0`, dnsmasq listening on 53 did not
  answer and the node sent port-unreachable. Not measured: another node's
  address. No E2E checks any of this; add a check when needed.

## Resource-specific attachment contracts

| Resource | Attachment field and type | Accepted cardinality and primary behavior |
|----------|---------------------------|-------------------------------------------|
| ComputeInstance | `network_attachments`, ComputeNetworkAttachment: subnet, security groups | Maximum eight entries: one on a primary-role VirtualNetwork, stored first, then the secondary-role ones in request order; the role comes from the VirtualNetwork, there is no primary field |
| Cluster | `network_attachment`, ClusterNetworkAttachment: subnet, security groups | Singular; no primary field |
| BaremetalInstance | `network_attachments`, BareMetalNetworkAttachment: subnet, security groups, interface, optional primary | Maximum one entry; primary omitted or true accepted, false rejected |

VMaaS reports per-attachment Subnet and assigned IPv4 details through
`ComputeInstanceStatus.compute_network_attachment_statuses`, with `subnet_ref`
and `ip_address`. The hub ComputeInstance CRD still accepts one attachment
(OSAC-9006 raises it), so there is at most one status entry until then; KubeVirt
feedback population is tracked by
[OSAC-2479](https://redhat.atlassian.net/browse/OSAC-2479).

An omitted attachment requests tenant defaults; a supplied attachment resolves
missing fields individually. When required defaults are unavailable, Create
returns `InvalidArgument` rather than persisting without an attachment (Cluster
`network_attachment`, BareMetalInstance/ComputeInstance `network_attachments`).
Because tenant defaults are tenant-wide, attachment resolution finds a supplied
reference to the tenant's default Subnet or SecurityGroup from any project of
the tenant; other cross-project references do not resolve. An exact ID of a
default wins over a local resource with that name, and a local resource wins
over a default with the same name. This extends the OSAC-1433 default-networking
omitted-attachment rule to supplied references (OSAC-6312). ID references always
reach this resolution. For ComputeInstance and Cluster create, a name-only
reference reaches it only when the request omits `metadata.tenant`: with the
tenant set, the request validator looks the name up only in `metadata.project`
and rejects a default of another project.
The `DefaultNetworkingReady` gate applies only to fields filled from tenant
defaults, not to a supplied reference to a default. Consult the unified/default
designs for validation of tenant ownership, subnet/security-group
VirtualNetwork alignment, readiness, and BMaaS interface selection. Do not
interchange these message types.

## Auto-created resource deletion

Use phased reconciliation with a wait between dependent removals:

1. Delete auto-created ExternalIPAttachments and wait for their finalizers.
2. Delete auto-created ExternalIPs and wait for their removal.
3. Complete parent cleanup and remove its finalizer.

Find auto-created attachments through `osac.openshift.io/auto-created` and
orphaned ExternalIPs through `osac.openshift.io/auto-created-for`, as specified
by the unified design. Manually created external resources and tenant-shared
default networking persist when a workload is deleted. Follow the full design's
reverse-reference guards when deleting shared resources or replacing NetworkClass.

## Implementation notes

The code implements the network manager integration contract
([OSAC-1433 contract](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-network-manager-integration-contract-networking/design.md))
as follows:

- **Generic network task:** every manager task (`create_subnet`,
  `apply_network_attachment`, `query_dhcp_lease`, `create_external_ip`, ...)
  runs as the AAP job template `<prefix>-<task with dashes>` (for example
  `osac-create-subnet`). All of them run
  [`playbook_osac_network_task.yml`](../../osac-aap/playbook_osac_network_task.yml),
  which calls the manager's `ansible_role` with `osac_job_vars` (`task`,
  `manager`, the resource snapshot) and returns `osac_result`/`osac_error`.
  The operator side is [`internal/networktask`](../../osac-operator/internal/networktask/doc.go).
  There is no dispatcher and no per-manager or per-kind playbook.
- **Resource ownership and ExternalIP results:** `resource.id` is the stable
  Fulfillment API ID used as the manager's backend ownership key.
  `resource.metadata.uid` and `generation` describe the Kubernetes snapshot;
  they do not own backend reservations. Fabric `create_external_ip` returns
  `osac_result.external_ip.address`. The operator accepts only a canonical,
  eligible address and writes it to `ExternalIP.status.address`. Release success
  means the address is free; pool capacity remains held until the ExternalIP
  record is removed after provider cleanup succeeds.
- **Contract versioning:** the task contract has no version field or per-manager
  version selector. The fulfillment service, operator, AAP templates, and base
  execution environment are released together; Fabric Managers must pass that
  release's conformance tests.
- **Manager registrations:** each manager registers through an immutable
  ConfigMap in the operator namespace labelled
  `osac.openshift.io/network-fabric-manager` or
  `osac.openshift.io/network-k8s-manager` (`name`, `ansible_role`, optional
  `network_types` and `capabilities`, which apply to both manager types). The
  operator discovers registrations and derives NetworkClass capabilities from
  them. Manager-specific registration content and provider behavior remain with
  the owning teams. A Kubernetes Manager registration may also set
  `interface_roles` (`primary`, `secondary` or both; default `primary`).
- **Kubernetes Manager per interface role:** `k8s_manager` must name a
  registration that lists `primary`, and the optional `secondary_k8s_manager`
  one that lists `secondary`. The secondary one needs `k8s_manager` and
  `fabric_manager`, pairs with the Fabric Manager's `network_types` like the
  primary, and cannot set `fabric_manager_required: false` or
  `egress_guard_required: true`. Only the NetworkClass records it, as
  `status.networkManagers.secondaryKubernetes`.
- **Secondary interface discovery:** the public and private Capabilities
  responses report `networking.secondary_interfaces`, true only when provider
  networking is enabled and the NetworkClass is READY with
  `secondary_k8s_manager`. It is cached for 5 seconds and is false when the
  NetworkClass lookup fails. `osac get capabilities` prints it.
- **Capability types:** the operator fixes them. `eastWestEthernet` (Fabric
  Manager only) means the manager implements the FabricDomain tasks.
  `security_group_icmp` (any manager) means its `create_security_group` accepts
  `icmp` rules. The operator records `status.securityGroupIcmp` on the
  NetworkClass, true only when every resolved manager declares it, and
  fulfillment copies it to `status.security_group_icmp`. SecurityGroup create
  and rule update reject `PROTOCOL_ICMP` with InvalidArgument when the value is
  false, or unset with provider networking enabled. The message says to remove
  the rule or use `all`, which also allows TCP and UDP. `cudn_evpn` does not declare
  it because NetworkPolicy cannot match ICMP; `all` includes ICMP. Netris
  declares it although its SecurityGroup tasks are no-ops. The value is derived,
  so it has no Helm value. A class whose default rules use `icmp` without the
  capability fails resolution. `security_group_physical_noop` (Fabric only)
  means the manager documents a no-op for physical SecurityGroup creation or
  attachment binding, so physical worker traffic is unfiltered. The operator
  records `status.securityGroupPhysicalNoop` on the NetworkClass: true when the
  resolved Fabric Manager declares it, false when it does not, and unset before
  resolution, on FAILED, or with provider networking disabled. The ClusterOrder
  then reports the informational `WorkerSecurityGroupsUnfiltered` condition,
  which the fulfillment service publishes to the tenant; it never changes
  readiness or DEGRADED state. Netris and AgentlessNet declare it in their
  installer registrations because their physical SecurityGroup tasks are
  documented no-ops.
- **Interface role and address assignment API:** VirtualNetwork
  `spec.interface_role` and Subnet `spec.ipv4_address_assignment` are stored as
  primary and DHCP when unset, also for records older than the fields.
  Fulfillment accepts a secondary role only with provider networking enabled and
  a `secondary_k8s_manager`, and static only on such a VirtualNetwork. On one it
  rejects NATGateways, FabricDomains and BareMetalInstance and Cluster
  attachments.
- **ComputeInstance attachment list:** Fulfillment resolves each entry, adds the
  tenant defaults when no entry is primary, applies the list rules (one primary,
  one entry per VirtualNetwork, no overlapping Subnet CIDRs, at most eight), and
  only then locks every Subnet and SecurityGroup by ID and checks that they are
  READY. A request that breaks several rules gets the error of the first one.
  Protobuf validation also rejects a request with more than eight entries.
- **Manager of a VirtualNetwork:** a VirtualNetwork CR records the Kubernetes
  Manager of its `spec.interfaceRole` as its own
  `status.networkManagers.kubernetes`, and its Subnets and SecurityGroups copy
  it, so every task, delete included, runs on that manager.
- **Cluster of the secondary manager:** the NetworkClass records the hub of its
  `osac.openshift.io/vm-cluster` annotation as
  `status.networkManagers.secondaryKubernetes.cluster` and is FAILED without the
  annotation. Every task of that manager gets the recorded name as `cluster.id`.
  With a Fabric Manager the primary manager records no cluster and gets no
  `cluster.id`.
- **Hub credential of the secondary manager:** with
  `global.networking.secondaryK8sManager` set, the aap chart creates the
  `osac-remote-access` service account (`cluster-admin`), its non-expiring token
  Secret, and a kubeconfig that names the token file. Networking jobs mount them
  below `/var/run/secrets/osac`, the kubeconfig as `clusters/<hub name>`. The
  file name comes from `aap.instanceGroups.networkFulfillment.hubName` and must
  equal the registered hub's name. Remote VM clusters (OSAC-7305) have no
  credential delivery yet.
- **VM services:** VirtualNetwork, Subnet, SecurityGroup and NetworkAttachment
  tasks of a resource with a Kubernetes Manager get the launch key `vm_services:
  {dhcp, default_route}`, never stored in `status.taskInput`. `default_route` is
  true only for the `primary` role. `dhcp` is `none` on a static Subnet, whose
  layout is one overlay range, and `kubernetes` otherwise. The Subnet records its
  values in `status.vmServices`, and its NetworkAttachments copy them.
- **Secondary VM interfaces:** the operator runs one NetworkAttachment CR per VM
  interface. A secondary one has `spec.interface.name` (`net<i>`), which is also
  in its AAP job labels, because all attachments of a VM share its API ID. It
  starts once the primary attachment has `status.vmAttachment`, whose namespace
  it stores in its input as `network_attachment.vm_namespace`. Its result must
  return that namespace and the name of a NetworkAttachmentDefinition there; a
  primary interface's result must not name one. An attachment on a Subnet of the
  other interface role fails before any job. On a static Subnet only the
  Kubernetes tasks run. On a DHCP Subnet the Fabric apply waits for the address
  in the ComputeInstance status entry of its Subnet. Nothing creates secondary
  attachments yet.
- **Physical attachment concurrency and capacity:** the accepted contract
  serializes physical apply and delete jobs per Fabric Manager with a Kubernetes
  Lease. Before moving a port, `apply_network_attachment` checks DHCP capacity
  and counts physical attachments without a confirmed lease as consuming an
  address. A canceled AAP job can still finish a provider request after the
  Lease is released and write stale state; revision or ETag fencing is future
  hardening, not a current conformance requirement.
- **EVPN DHCP:** `cudn_evpn` uses OVN-Kubernetes DHCP for VMs, which allocates
  from `overlay_ipv4_cidrs`. Its `reservedSubnets` covers only the Subnet
  outside the overlay. The gateway and management-port addresses lie inside
  the overlay and belong only in `infrastructureSubnets`. Netris enables DHCP
  over `physical_ipv4_cidrs` when it creates the Subnet's V-Net and that range
  is non-empty, and repairs it on every rerun. A physical attachment also
  repairs it before moving a port. The range stays enabled after the attachment
  is removed. Netris cannot filter DHCP offers by MAC, so a physical-range
  offer can reach VMs on the same segment; whether a VM accepts one remains
  an open lab check.
- **DNS:** OSAC has no per-resource DNS. VMs get the cluster DNS that
  OVN-Kubernetes DHCP gives on the primary UDN. Bare metal on Netris gets an
  installation-level resolver (default `8.8.8.8`) from the Netris default DHCP
  option set, a provider install step, not OSAC code; bare metal without
  internet needs no DNS reachability. The settings `CUDN_EVPN_DNS_RESOLVERS`,
  `NETRIS_DNS_RESOLVERS`, `NETRIS_DNS_SNAT_CIDR` and the Netris per-VN DNS SNAT
  are removed.
- **ExternalIPPool tenant:** as the unified design says, every ExternalIPPool
  is shared by all tenants and lives in the `shared` tenant. A create that
  omits the tenant gets `shared`; a create or update that names another tenant
  is rejected with `PERMISSION_DENIED`. Automatic ExternalIP pool selection
  does not check the pool's tenant, so it relies on this rule. Pools stored in
  a tenant before this rule keep it, because the tenant is immutable.
- **NetworkClass and NetworkAttachment CRDs:** the fulfillment reconciler
  creates the single NetworkClass CR, which resolves its managers from the
  registrations. BMaaS (BMF) and VMaaS create a NetworkAttachment per
  workload attachment; the operator networking controller runs its tasks.
- **Status:** networking CRs have no `status.phase`. They report the `Ready`
  condition (reasons `Progressing`, `Succeeded`, `Failed`, `Updating`,
  `ProvisioningDisabled`), one `status.jobs` entry per task run (manager,
  attempt, state, AAP job ID, message) and `status.taskInput`, the input
  captured once at the first job and reused by retries and cleanup. Feedback
  controllers map `Ready` to the private state; there is no `DELETE_FAILED`
  (cleanup tasks retry until they succeed).
- **Provider networking disabled:** with
  `global.networking.provisioningEnabled: false` no networking job runs;
  the operator does not read manager registration ConfigMaps. It marks the
  NetworkClass Ready with reason `ProvisioningDisabled` and leaves
  `status.networkManagers`, `status.networkType`, `status.securityGroupIcmp`
  and `status.securityGroupPhysicalNoop` empty, and ICMP rules are stored. The
  configured manager names remain part of the NetworkClass spec but are not resolved;
  VirtualNetwork, Subnet, SecurityGroup, ExternalIPPool and FabricDomain
  become Ready with reason `ProvisioningDisabled`; workloads create no
  NetworkAttachment. The networking APIs remain registered; registration does
  not mean that every create operation is available. ExternalIP create fails
  with `FailedPrecondition`, exact message `provider networking is disabled`,
  before persistence or pool accounting changes. ExternalIPAttachment and
  NATGateway need an ALLOCATED ExternalIP, so disabled provisioning cannot
  establish their provider-backed paths. The fulfillment service refuses to
  start when the stored value changes.
- **CaaS endpoint lifecycle:** CaaS ClusterOrders using this shared lifecycle
  discover the management API and guest ingress endpoints, request automatic
  ExternalIPAttachments after each target is ready and its ExternalIP is
  allocated, and own DNS publication/removal. The accepted CaaS design assigns
  guest ingress allocation to Fulfillment: it reserves one durable address per
  Cluster from the attached Subnet's LB VIP ranges, then passes the immutable
  address to the ClusterOrder (`spec.ingressAllocatedAddress`) for validation
  and guest MetalLB configuration. The legacy `reserve_cluster_ingress_ip` and
  `release_cluster_ingress_ip` Fabric tasks are removed; the operator contract
  is 19 tasks, and allocation lives in Fulfillment rather than a Fabric task.
  The Fabric only carries the guest MetalLB L2 announcement and traffic. The
  selected ClusterTemplate declares the `supports_automatic_caas_endpoints`
  capability; Fulfillment stores that resolved capability on the Cluster and
  projects it to the ClusterOrder, whose controller uses it to select this
  lifecycle instead of matching template IDs.
  With provider networking disabled,
  ClusterOrder creates no endpoint jobs, reservations, DNS, or automatic
  ExternalIP resources and reports `ProvisioningDisabled`. Templates that do
  not declare the capability, including CI and NICo, keep their existing
  endpoint flows. Neither flow uses a generic Fabric-Manager external-access
  dispatcher.
  DNS publication uses the HostedCluster's base domain and rejects it if it is
  not in the configured supported-domain list before contacting
  the DNS provider. DNS cleanup fails retryably when its domain is no longer
  configured as supported, so automatic endpoint IPs remain held until record
  removal succeeds for DNS backends that manage their records. `dns.noop.dns`
  does not remove manually managed records; when it is used, operators must
  remove manual endpoint records before deleting the Cluster or its automatic
  ExternalIP attachments. Operational endpoint-task failures use the retryable
  task path.
  Retry-safe persistence and orphan cleanup remain tracked by
  [OSAC-6655](https://redhat.atlassian.net/browse/OSAC-6655).
- **CaaS workers:** worker BareMetalInstances live in tenant `system` and
  record their Cluster in status. The agent registration timeout (45 minutes
  by default, configurable via `agentRegistration.timeout`) starts at the
  latest of the attempt start, the BMI network-ready time and
  the management publication, so network setup time does not count against it.

## Networking reference coverage boundaries

The [provider-networking control design](https://github.com/osac-project/enhancement-proposals/blob/main/enhancements/OSAC-1433-unified-networking/design.md#provider-networking-control)
distinguishes disabled registration/readiness from real provider operations.
The BMaaS CI values no longer contain `externalIPContractVersion: ""`
([removal in #2051](https://github.com/osac-project/osac/pull/2051)); do not
restore it to make allocation-dependent tests run in a disabled profile.

- **Disabled [QE] E2E:** `tests/e2e/references/test_networking_references.py`
  selects shared pool ID/name rejection cases with `reference_networking`.
  Each requires the exact error, no object under the unique name, unchanged
  observed private ExternalIP ID set, and unchanged pool allocated/available
  counters. It uses real APIs, database and operator readiness, not synthetic
  ALLOCATED feedback. The fixture creates and deletes its own shared pool;
  private API pool creation/read/deletion and ExternalIP observation/cleanup
  permissions are required, not an existing ready pool. Run without concurrent
  allocators; a read failure fails
  the case rather than supplying a default snapshot.
- **Enabled [QE] E2E:** the complete ordered
  `tests/e2e/networking/vmaas/test_vmaas_networking.py` module creates one
  NATGateway and one ExternalIPAttachment, with every reference by ID. Each
  requires real API and CR allocation, canonical stored IDs, consumer readiness
  and actual egress or SSH ingress with the intended guest's host key, and
  stays for the lifecycle tests that follow. The API resolves a name to its ID
  before anything is stored, so the provider path is the same for either form;
  the E2E does not exercise name references. Netris, `cudn_evpn`, AAP, a routed
  pool and real KubeVirt guests are required.
- **Name references (gap):** names for the pool, VirtualNetwork and ExternalIP
  last passed on a lab in osac-project/osac#2454 run 43740274491, with all
  eight combinations. No integration test covers the name form now; it belongs
  in fulfillment-service integration tests. A ComputeInstance attachment
  target is refused by name: the API's `compute_instance.id != ''` validation
  runs before name resolution. No ticket or owner is assigned.
- **[DEV] helper units and Helm contracts:** exact-error parsing, request
  selection and cleanup sequencing use fakes; default rendering and manager
  registration checks do not prove provider allocation, routing or traffic.

These are test contracts, not a claim of a successful deployed run. Keep
exact-head BMaaS Full Install and enabled Netris execution evidence separate
from collection/unit evidence. Service-specific BMaaS/CaaS attachment target
permutations and attaching immediately after a VM becomes Ready are not
established by the ComputeInstance reference rows. No new follow-up ticket or
individual owner is assigned here; runner authorization and evidence remain
with the responsible QE/CI operators. See
[E2E suite boundaries](../testing/e2e.md#suite-boundaries)
for selections and execution prerequisites.

## AgentlessNet current implementation status

The AgentlessNet code under review uses the generic network-task playbook.
Tasks receive controller-supplied snapshots and use `resource.id` for backend
ownership. ExternalIPPool and ExternalIP state is kept in the AgentlessNet
SQLite database; ExternalIP creation returns the typed
`osac_result.external_ip.address` output, and release removes the reservation.
ExternalIPAttachment consumes the supplied ExternalIP and destination. Its
attachment path accepts tenant VirtualNetwork destinations and
provider-management destinations; a management attach resolves the net-node
egress toward the management VIP with a route lookup before any write, saves
that path and the tenant uplink snapshot, and detach reuses the saved path
while retaining the address claim until cleanup succeeds. A deleted
VirtualNetwork is retired from the active rule set on the next reconcile;
newly created VirtualNetworks are not added to an existing attachment.
Physical apply and DHCP lease query are
BMaaS-specific paths. SecurityGroup tasks are documented physical-policy
no-ops, and the installer registration declares `security_group_physical_noop`,
so the NetworkClass status and the tenant condition report unfiltered worker
SecurityGroups.

The accepted integration design marks this implementation as under review;
these code paths do not establish released or conformance status. Conformance
requires the release test suite described by that design.

The NATGateway controller runs `create_nat_gateway` and `delete_nat_gateway`
through the generic network task for every manager. It stores the identity,
tenant and address/CIDR snapshot of the ready VirtualNetwork and allocated
ExternalIP as `nat_gateway_context`, and accepts a result only while they still
match. `osac.templates.agentless_net` reads that input without querying
Kubernetes. The release-level task contract has no per-manager version field.

AgentlessNet stores NATGateway ownership in schema-v1 SQLite. AAP translates the
immutable VirtualNetwork IPv4 CIDR with a constant namespace rule pair: a saved
transit `/31` exemption followed by explicit SNAT on the namespace uplink.
Subnet lifecycle does not inspect or reconcile NATGateway state. Scoped host
forwarding and a host SNAT-bypass rule are installed before announcing the
ExternalIP `/32` through local FRR. Delete withdraws the route before removing
SNAT, the transit exemption, forwarding, bypass and matching reply-destination
conntrack entries; ExternalIP and VirtualNetwork cleanup remain blocked until
saved NATGateway state is removed. The accepted design amendment for VN-wide
SNAT must be published through the enhancement-proposals design workflow.
Deployed BGP convergence and packet delivery remain QE coverage under OSAC-5533.

## Subnet compute eligibility

The Kubernetes `create_subnet` result additionally accepts optional
`compute_instance_supported` (boolean) and
`compute_instance_unsupported_reason` (string). The operator persists these
with the successful task and reports them through Subnet status to the API
and VM wizard. `cudn_evpn` reports true for the CUDN owner and false with a
reason for a fabric-only sibling; both Subnets remain Ready. A manager returning
no output defaults to supported. A Subnet without a Kubernetes manager is
unsupported. With provider networking disabled, VMs use the cluster default
pod network and the Subnet is supported. The `apply_network_attachment` task still validates current
ownership before VM provisioning, including after the owner is removed.
This is a local extension to the manager result contract; the matching
accepted-design amendment remains to be published.
