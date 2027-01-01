# osac-aap

[Shared testing policy](../INTEGRATION-TESTING.md) defines tiers, ownership and
evidence. Paths are relative to `osac-aap/` unless noted. Touched-area
requirements: [component guide](../../osac-aap/AGENTS.md#integration-testing).
Read the [integration harness README](../../osac-aap/tests/integration/README.md)
for target selection and setup. Run the component integration suite from the
repository root with `make -C osac-aap test`; the remaining targets are listed
in `osac-aap/Makefile`.

## Test tiers

| Tier | Suite (by directory/role) | Real | Faked or omitted |
|---|---|---|---|
| Unit | `tests/unit/` | Filter and isolated plugin behavior | Kubernetes, AAP, cloud and storage services are mocked or fixture-driven |
| Component integration | `make -C osac-aap test` (creates Kind, runs playbooks, tears it down) | Ansible roles/playbooks against real Kind APIs, a second isolated API for storage target routing, CRDs, leases, finalizers, test-runner pod | AAP, OpenStack, KubeVirt/RHACM and other providers are not generally real; the VMS storage target uses a mock server |
| Component integration (focused) | Targets under `tests/integration/targets/` | The role workflow and its documented fixtures | Only the dependencies that target declares; inspect its setup before claiming a real boundary |
| Contract | No dedicated suite; use the qualifying [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) task | Nothing | Kind API, mock VMS server and fixture-driven providers prove no AAP or provider contract |
| E2E | Cross-component OSAC E2E suites | Complete fulfillment and provisioning flows | Depends on the deployed AAP and provider environment |

## Focused harness boundaries

- HostedCluster creation without MCE addon APIs, opt-in ACM registration,
  ownership validation and teardown attribution: run `uv run --group development pytest tests/unit/test_hosted_cluster_acm_workflow.py tests/unit/test_hosted_cluster_acm_registration.py tests/unit/test_hosted_cluster_delete_order.py`.
  The tests run Ansible with recording Kubernetes modules and check task wiring;
  they do not exercise a Kubernetes API or a live import controller. See the
  [CaaS validation boundary](e2e.md#caas-acm-registration).
- `compute_instance_create` (see its
  [README](../../osac-aap/tests/integration/targets/compute_instance_create/README.md)):
  real Kind StorageClasses, Secrets, VM and DataVolume task execution. The VM
  tenant annotation and VMI template metadata are checked, but VMI creation
  is not exercised. VM readiness may be overridden; synthetic Volume IDs prove no Volume
  API recovery, CDI/KubeVirt, PVC binding or guest I/O; minimal CRDs prove no
  provider admission.
- `compute_instance_create:missing_target_namespace` ([OSAC-7297](https://redhat.atlassian.net/browse/OSAC-7297))
  checks the selected namespace against the real Kind API. A missing namespace
  stops VM creation and publishes a retryable `osac_error`; an existing namespace
  publishes no error. The test reads Ansible's custom stats, not a deployed AAP
  job; it runs no operator or KubeVirt.
- Storage target-routing scenarios: separate management/workload Kind APIs;
  placement and kubeconfig use are real. Tenant status resolution, VM boot and
  deployed AAP/provider lifecycle are outside the fixture.
- VAST backend job without admin credentials
  ([OSAC-7904](https://redhat.atlassian.net/browse/OSAC-7904)): "makes no VAST
  calls" is proven against the mock VMS server's call log, not a VAST cluster,
  and the payload shape that selects the mode is not final
  ([OSAC-7839](https://redhat.atlassian.net/browse/OSAC-7839)).
- `netapp_storage` ([OSAC-5813](https://redhat.atlassian.net/browse/OSAC-5813);
  `tests/unit/test_netapp_storage_role.py` and
  `tests/integration/targets/netapp_storage_provider/`, also in
  `STORAGE_TESTS_ENABLED=true make test`): Dedicated-SVM and Shared-TBC
  validation, virtual-pool merging and StorageClass rendering are evaluated with
  `Templar`. Real Kind API objects cover the TridentBackendConfig, Secret,
  StorageClass and PVC lifecycle, the teardown dependency guard, repeated
  `ensure_storage_class` calls that name some of a tenant's tiers, and the API
  server's rejection of a write that would replace an unread pool list. The
  write's re-read and retry runs against stand-in `kubernetes.core` modules.
  The TridentBackendConfig CRD is a test schema with a stub status binder; no
  Trident operator, ONTAP cluster, FC/iSCSI data plane or osac-operator payload
  is run ([OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) /
  [OSAC-4845](https://redhat.atlassian.net/browse/OSAC-4845)).
- `pure_storage` ([OSAC-5016](https://redhat.atlassian.net/browse/OSAC-5016);
  `tests/unit/test_pure_storage_role.py`,
  `tests/unit/test_pure_storage_realm_claim.py` and the `pure_storage_setup`,
  `pure_storage_ensure_sc` and `pure_storage_multi_tenant` targets, also in
  `STORAGE_TESTS_ENABLED=true make test`): Realm checkout and its atomic claim
  Lease, the tenant config Secret, the CSI Secret and per-tier StorageClass
  rendering run against a mock FlashBlade REST API (`127.0.0.1:18444`, TLS) and
  a real Kind API. No FlashBlade array, Portworx CSI driver or filesystem
  creation is exercised; Realm array-side calls (`osac.service.pure_realm`) are
  covered only by the mock.
- `storage_provider_csi_namespace_defaults` runs without Kubernetes access and
  verifies that `NETAPP_CSI_OPERATOR_NAMESPACE` selects the Trident operand
  namespace while `VAST_CSI_OPERATOR_NAMESPACE` selects the VAST operator
  namespace. The default values are `trident` and `vast-csi-system`.
- The local integration harness sets `OSAC_AAP_ENABLE_TEST_INSTALL_OVERRIDES`
  to substitute test installers for external OLM operations. The playbooks
  default this gate to false, so extra vars alone cannot select roles.
- `osac_csi_storage` ([OSAC-7904](https://redhat.atlassian.net/browse/OSAC-7904);
  `tests/integration/targets/osac_csi_storage_class/`, also in `make test`):
  StorageClass creation and deletion run against real Kind StorageClass,
  CSIDriver and Namespace objects. The CSIDriver and the VAST NFS node plugin
  DaemonSet (no pods) are fixtures, and the "guest" cluster is the same Kind API
  reached through a kubeconfig path. The refusal when that plugin is missing is
  covered by `tests/unit/test_osac_csi_storage_vast_nfs_plugin.py` with stub
  Kubernetes modules. No OSAC CSI
  driver, PVC provisioning or HCP guest cluster runs; installing the driver on a
  guest is [OSAC-7841](https://redhat.atlassian.net/browse/OSAC-7841).
 - `csi_driver_install` (`tests/integration/targets/csi_driver_install/`,
   also in `make test` under `STORAGE_TESTS_ENABLED`): Helm installs against
   the real Kind cluster are real — including ownership-adoption rejection,
   idempotent re-dispatch, cross-dispatch vendor accumulation, version-bump
   upgrades and the install lock — but the fulfillment wiring is
   fixture-based: a fake endpoint/issuer, a fixture credential Secret copied
   from a fixture platform namespace, and a ca-bundle ConfigMap fixture. No
   fulfillment service, Keycloak or real OAuth runs, and the driver pods are
   never asserted (the scenarios pin chart versions 0.1.0/0.1.1, which exist
   only in the local TLS OCI registry the harness provisions on Linux; the
   target cannot run without it). The two
   playbook wiring targets (`tenant_storage_backend_csi_driver_install_wiring`,
   `tenant_cluster_storage_csi_driver_install_gate`) stub the Helm install and
   verify only the playbook mapping and the Tenant-vs-ClusterOrder gate.
- `network_task_playbook`, `netris_fabric`, `cudn_evpn` (also in `make test`):
  Netris is a stateful in-process fake; CUDN/VTEP CRDs are minimal schemas
  with fixture-supplied readiness — no OVN, real CRD validation, data plane or
  AAP server. The CUDN target refuses pre-existing CUDN/VTEP/MultiNetworkPolicy
  CRDs. It checks that a foreign namespace label and MultiNetworkPolicy survive
  every task except the namespace delete; no secondary-role manager runs there.
  The Netris fake covers EVPN physical-range DHCP creation and repair, and no
  DHCP with `vm_services.default_route: false`; live
  DHCP leases and port behavior remain [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843).
- `openperouter_evpn` (also in `make test`): the role's input, credential and
  prerequisite checks and its VirtualNetwork, Subnet, SecurityGroup and
  NetworkAttachment tasks (objects, re-runs, drift, foreign objects, readiness
  failures, interrupted runs, write and delete order) through the generic
  playbook. Ten attachments of one namespace run at once, and a proxy holds a
  request of one job while others run, for the races of an attachment with a rule
  update and with the delete of the last VM. One case runs `cudn_evpn` and this
  role in the same namespace. No traffic checks the policies. Fixture CRDs, statuses and webhooks without rules
  stand in for OpenPERouter, NMState and KubeVirt. One small controller creates
  NetworkAttachmentDefinitions from namespace labels, another writes network and
  policy conditions, node bridges and NMState enactments, which a case can hold back. The
  proxy's request log proves that a refused task changes nothing and in which
  order it writes. It proves no
  provider behavior. The target refuses a cluster that already has these
  fixtures, except the ClusterUserDefinedNetwork, VTEP, MultiNetworkPolicy and
  NetworkAttachmentDefinition CRDs, which it uses and leaves in place.
- `config_as_code_job_templates`, `config_as_code_pod_specs`: rendered AAP
  template/pod configuration only; no controller, Kubernetes objects or live
  provider.
- `cluster_upgrade_workflow`
  ([OSAC-7232](https://redhat.atlassian.net/browse/OSAC-7232)): runs the
  existing cluster workflow through its same-type Lease against real Kind and
  minimal HyperShift CRDs, covering the control-plane and NodePool image batch,
  shared attempt annotations, later image preservation, and malformed
  NodePool-hook rejection. No deployed AAP, HyperShift controller, operator
  dispatch loop, or provider/data-plane upgrade runs.
- Netris transport unit tests: real HTTP transport and module subprocesses
  against a synthetic loopback provider; no live Netris login, so cookie
  refresh and live-provider compatibility remain unverified.
- `dns.rfc2136.dns` driver tests (`tests/unit/test_dns_rfc2136.py` with the
  in-memory RFC 2136 endpoint `tests/unit/rfc2136_fake_server.py`; run
  `uv run --group development pytest tests/unit/test_dns_rfc2136.py` from
  `osac-aap/`): the real role and `dns.rfc2136.endpoint_dns` module run in
  child Ansible processes over TCP and UDP, covering the signed marker
  lifecycle (initialize, publish, revoke-and-remove, replacement
  activation), same-transaction prerequisites, stale-write rejection,
  fail-closed server errors and output redaction. No real DNS server, AAP,
  Kubernetes or deployed CaaS journey runs, and BIND behavior is not
  established by the double.
- `cluster_endpoints` BIND contract tests
  (`tests/unit/test_cluster_endpoints_contract.py`): generation-aware
  ClusterOrder job inputs, the base-domain guard before marker writes,
  first-init pre-write rejection versus unknown attempts, markerless
  caller rejection (including NICo/CI paths) and result correlation. The
  dispatch double proves no markerless BIND path sends DNS I/O; Route 53
  and noop behavior is checked for preservation, not against real
  backends.
- Wire-contract unit tests: shared operator/AAP goldens against doubles and
  the CUDN planner; no deployed AAP, Kubernetes objects or provider execution.

The shared goldens bind physical NetworkAttachment apply, delete and
query_dhcp_lease inputs plus the DHCP lease result; both the operator producer
and this AAP consumer read the same files. The AAP contract runs the generic
playbook against a fake Netris endpoint, with no deployed AAP or provider.
NetworkAttachment overlay delete/detach, other unbound delete/detach tasks,
SecurityGroup and FabricDomain shapes remain unbound.
The `secondary` and `static` input variants are the operator's Fabric launches
for a secondary-role VirtualNetwork and its DHCP and static Subnets. The
`secondary` variants of `apply_network_attachment` bind a VM's secondary
interface: the Kubernetes input to the `openperouter_evpn` input check, with its
`vm_attachment` result, and the Fabric input to the Netris playbook. No golden
binds the other `openperouter_evpn` inputs.
AgentlessNet Fabric and switch-VLAN targets ([OSAC-7156](https://redhat.atlassian.net/browse/OSAC-7156))
run generic-playbook child jobs with real SQLite against one stateful fake SSH
switch endpoint: physical NetworkAttachment apply, partial-retry, delete-wins
guards, port restoration, VLAN discovery and creation on declared trunks, and
shared ExternalIPPool and ExternalIP lifecycle. ExternalIP cases distinguish
the stable `resource.id` from Kubernetes `metadata.uid`, inspect reservation
ownership by API ID, and verify release tombstoning. DHCP leases, Linux and
provider commands, Kind, an AAP server, a live switch, BGP convergence and
packet delivery are not run.

The `netris_fabric` target runs all 19 current contract Fabric tasks. CaaS
guest ingress allocation is Fulfillment-owned, so the Fabric role has no
ingress reservation or release task.

## Network role coverage gate

`make test` measures `roles/netris`, `roles/cudn_evpn`,
`roles/openperouter_evpn` and their five plugins.
`make role-coverage` runs the focused Unit/Kind targets on its own cluster.
CI runs it next to `make test-unit` and `make test-integration` (everything
else); together they are the tests of `make test`.
`make role-coverage-report` prints the report. The callback and reporter in
`tests/coverage/` check task execution, both outcomes of each `when`, entered
`rescue` blocks, and asserted fail classification/message; plugins require
full line/branch coverage, and a combined boolean expression counts as one
condition. Justified exclusions go in `tests/coverage/exclusions.yaml`; stale
entries fail. `netris.controller` roles are reported, not gated. The gate
proves no live-provider behavior.

## Build/package validation

Run `make execution-environment-build` when the execution-environment
definition or dependencies change; it validates image assembly and packaging
only. Run the applicable integration tests separately for workflow behavior.

## Coverage gaps

- Stale SecurityGroup ACL pruning: [OSAC-4888](https://redhat.atlassian.net/browse/OSAC-4888);
  see the [Netris operation inventory](../../osac-aap/docs/netris-idempotency-inventory.md).
  Fixture coverage does not close this live-provider gap.
- Subnet lifecycle, real DHCP client leases, same-Subnet L2 traffic, service
  restart, retry recovery, `/30` addressing, peer-preserving cleanup,
  BMI-shaped access-port attachment and AAP DHCP lease discovery need the
  deployed lab tracked by [DEV OSAC-5530](https://redhat.atlassian.net/browse/OSAC-5530)
  and [Feature OSAC-1562](https://redhat.atlassian.net/browse/OSAC-1562). It
  proves no physical hardware, BMI provisioning/reboot/status feedback,
  ExternalIPAttachment DNAT, NAT or full-install CI; unit and contract tests
  cover lease lookup and inventory validation only. ExternalIPAttachment and
  broader fabric-manager coverage: [OSAC-3664](https://redhat.atlassian.net/browse/OSAC-3664),
  [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) /
  [OSAC-4850](https://redhat.atlassian.net/browse/OSAC-4850).
- Pure Storage provisioning is exercised against the mock FlashBlade only. A
  real array, the `osac.service.pure_realm` array-side effects, the Portworx
  Pure CSI driver and PVC-bound filesystem creation remain manual; the
  playbooks under `osac-aap/tests/manual/pure/` document those runs
  ([OSAC-5016](https://redhat.atlassian.net/browse/OSAC-5016)).
- Provider-dependent integration scenarios cannot run without AAP or extra
  infrastructure. Provisioning changes must state the real or contract
  boundary and link missing coverage to [OSAC-4850](https://redhat.atlassian.net/browse/OSAC-4850)
  or the relevant [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843)
  follow-up.
- VM provisioning when the target namespace is missing on the remote workload
  cluster ([OSAC-7297](https://redhat.atlassian.net/browse/OSAC-7297)):
  the AAP namespace check and operator retry are tested separately. No deployed
  end-to-end test verifies that AAP delivers the retryable `osac_error` to the
  operator and that the operator retries after the namespace becomes available.
  Follow-up: [OSAC-4850](https://redhat.atlassian.net/browse/OSAC-4850).
- Template publishing OAuth has unit and local mock-server coverage only; no
  deployed test proves AAP worker secret delivery or connectivity across
  Keycloak, AAP and Fulfillment. Track under
  [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843).
- The RFC 2136 DNS driver and ClusterOrder BIND dispatcher have
  fake-server and contract-double coverage only. No automated test runs
  them against real BIND, a deployed CaaS journey or live AAP secret
  delivery. The manual authorized BIND lab (OSAC-2281 M5–M8) is tracked by
  [OSAC-8249](https://redhat.atlassian.net/browse/OSAC-8249) /
  [OSAC-8250](https://redhat.atlassian.net/browse/OSAC-8250), with the
  automated follow-up under
  [OSAC-7938](https://redhat.atlassian.net/browse/OSAC-7938).
