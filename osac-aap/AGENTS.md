# OSAC AAP

Never edit this file except for minor corrections. Do not append new content.

Ansible roles and playbooks used by OSAC to provision infrastructure through
Ansible Automation Platform.

## Required context

Under `collections/ansible_collections/osac/`, `workflows` orchestrates,
`templates` supplies resource roles, `service` supplies shared helpers and
`config_as_code` configures AAP.

- Component setup and playbook entry points: [`README.md`](README.md)
- Role and workflow examples: `collections/ansible_collections/osac/`
- Integration fixtures and targets: `tests/integration/`
- Deployment contracts: [`../docs/ARCHITECTURE.md`](../docs/ARCHITECTURE.md)

## Invariants

- `pyproject.toml` and `uv.lock` own development dependencies; rerun
  `uv sync --all-groups` after changing them.
- Local collections live under `collections/ansible_collections/`; third-party
  collections live under `vendor/`. `ansible.cfg` searches `vendor/` before
  local collections, so stale vendored content can hide local changes.
- Use fully qualified Ansible module names and give every task a `name:`.
- Role directories use underscores. A network template role must define at least one `fabric_manager` or `k8s_manager`, and manager names must match the corresponding role directory names.
- A template role's `meta/osac.yaml` must match its actual `template_type`; verify the real template before copying fields from another type.
- `playbook_osac_config_as_code.yml` publishes cluster, compute-instance and
  bare-metal template metadata as ComputeClass-family resources, not network roles.
- The installer creates NetworkClass resources from configured manager names;
  role capabilities are informational.
- Only one NetworkClass may exist per deployment. Adding a backend replaces
  the configured NetworkClass rather than creating another.
- Preserve tenant and owner-reference annotations on resources created by playbooks.
- Reuse service helpers for waits, leases and finalizers. Remote workflows use
  `collections/ansible_collections/osac/service/roles/common/tasks/get_remote_cluster_kubeconfig.yaml`.
- Create `cudn_evpn` VirtualNetwork namespaces with `k8s.ovn.org/primary-user-defined-network: ""`
  at creation time; adding the label later is ignored by OVN-Kubernetes. See
  `collections/ansible_collections/osac/templates/roles/cudn_evpn/tasks/create_virtual_network.yaml`.
- Keep supplied and response-derived Netris session cookies off redirect
  targets; preserve tenant-isolated API-ID ownership and retry-safe deletes.
- Manager credentials and networking CA mounts must stay out of unrelated
  cluster-fulfillment workers.

<a id="integration-testing"></a>

## Validation

See [suite boundaries and coverage gaps](../docs/INTEGRATION-TESTING.md#osac-aap).

Shared operator/AAP goldens bind physical NetworkAttachment apply/delete and
`query_dhcp_lease` (including the `dhcp_lease` result), plus ClusterOrder ingress
reservation. Update both operator Go suites, AAP's
`tests/unit/test_network_task_wire_contract.py` and
`../tests/contract/network-task` together in one PR. From `osac-aap/`, run
`uv run --all-groups python -m pytest tests/unit/test_network_task_wire_contract.py`.
DHCP validation checks the interface MAC and physical subnet range. Overlay
delete/detach, other deletes, SecurityGroup, FabricDomain and ingress release
remain unbound; see [wire boundaries](../docs/testing/osac-aap.md#coverage-gaps).

| Touched area | Required validation | Command / follow-up |
|---|---|---|
| Filters, variable transforms, and isolated plugin logic | Unit | `uv run pytest tests/unit` |
| Netris ExternalIP session transport and redirect isolation | Unit / local HTTP transport | `uv run pytest tests/unit/test_netris_external_ip_transport.py`; real Ansible HTTP and module subprocesses against a cookie-enforcing loopback fixture, including missing/incorrect-session rejection and redirects with and without response cookies. Both supplied and response-derived cookies must stay off redirect targets. No Kind, AAP, or real provider. The loopback provider is `tests/unit/netris_session_fixture.py`; it requires the exact session cookie on every request. |
| Keycloak token lookup, cache refresh, and error handling | Unit | `uv run pytest tests/unit/plugins/lookup/test_fulfillment_token.py` |
| AAP bootstrap security context and admin Secret read scope | Unit / Helm render | `uv run pytest tests/unit/test_aap_chart_security.py`; real chart render, no cluster or AAP API |
| AAP publish-templates credential and Kubernetes token wiring | Unit | `uv run pytest tests/unit/test_publish_templates_auth_config.py` |
| Template publishing certificate validation | Local protocol integration | Run the `test_cert_validation` play in `collections/ansible_collections/osac/service/roles/publish_templates/tests/test.yml` with `uv run ansible-playbook`; the mock HTTPS server tests the client transport only |
| Config-as-code networking templates and launch policy | Component contract | `tests/integration/targets/config_as_code_job_templates/tasks/baseline.yml`; renders controller templates without contacting AAP |
| Config-as-code container-group pod specs, including network-manager credentials, protected Netris transport, and the optional CA mount on networking operations | Unit plus component contract | `tests/unit/test_config_as_code_network_netris_settings.py`, `tests/unit/test_publish_templates_auth_config.py` and `tests/integration/targets/config_as_code_pod_specs/tasks/baseline.yml`; verifies that manager settings reach networking workers and stay out of cluster-fulfillment workers, without contacting AAP |
| Generic networking task playbook: task allowlists, launch input validation, task-file lookup, and typed result handling | Unit plus component integration | `tests/unit/plugins/lookup/test_launch_extra_vars.py`, `tests/unit/plugins/lookup/test_network_task_file.py`, and `tests/integration/targets/network_task_playbook/tasks/baseline.yml`; child Ansible processes without Kubernetes or AAP check the fixed task sets, input rejection that runs no manager task, missing role or task file, and one real task (the Netris SecurityGroup no-op); running every task of a set is the manager target (`netris_fabric`, `cudn_evpn`) |
| AgentlessNet API-ID state, exact SQLite schema/marker validation, tombstones, VirtualNetwork/Subnet/IPAM allocation, shared ExternalIPPool state, NetworkAttachment address and port claims, DHCP lease lookup, and parent locks | Unit | `tests/unit/test_agentless_network_state.py`, `tests/unit/test_agentless_net_network.py`, and `tests/unit/test_agentless_net_subnet.py`; run `uv run --group development pytest tests/unit` |
| AgentlessNet ExternalIPAttachment DNAT, scoped forwarding, local route, and conntrack cleanup | Unit | `tests/unit/test_agentless_net_external_ip.py`; run `uv run pytest tests/unit` |
| AgentlessNet VN and Cumulus Subnet inventory, host registration, trunk validation, and password rejection | Contract | `agentless_net_stub` baseline target runs `files/validate_vn_inventory.yml` in fresh Ansible processes; omitted switch platform defaults to Cumulus and explicit unsupported platforms fail; no SSH/provider commands |
| AgentlessNet API-ID-owned ExternalIP reservations, shared pool ownership, retries, and release | Unit | `tests/unit/test_agentless_network_state.py`; run `uv run --group development pytest tests/unit`. Temporary SQLite is real. Kubernetes, AAP, SSH, switches, and Linux provider commands are omitted. |
| AgentlessNet NATGateway v1 VN-wide SNAT, transit exemption, ExternalIP consumer exclusivity, dependency deletion guards, scoped forwarding, bypass, route and conntrack cleanup | Unit | `tests/unit/test_agentless_network_state.py` and `tests/unit/test_agentless_net_nat_gateway.py`; run `uv run --group development pytest tests/unit`. SQLite is real; Linux commands are mocked. Subnet lifecycle is independent and no active source list or revision is saved. |
| AgentlessNet NATGateway tasks through the generic network task playbook | Component integration ([DEV] OSAC-6202) | `tests/integration/targets/agentless_net_nat_gateway/tasks/baseline.yml`; runs `playbook_osac_network_task.yml` in a child process with the stored operator input, no typed output, `osac_error` retryability, temporary schema-v1 SQLite, retry and failed-cleanup retention. Provider commands are replaced by test-only fixtures; AAP server, Kubernetes API, SSH, BGP peer convergence and external traffic are omitted. |
| AgentlessNet Fabric tasks through the generic network task playbook | Component integration | `tests/integration/targets/agentless_net_contract/tasks/baseline.yml`; real child Ansible jobs and SQLite exercise physical NetworkAttachment reservation, partial switch-apply retry, DHCP lease result, delete-wins switch guards, port restoration, and shared ExternalIPPool/ExternalIP/ExternalIPAttachment create/delete results. The ExternalIP case distinguishes `resource.id` from `metadata.uid`, inspects saved ownership by API ID, and checks its tombstone after release. Switch access goes through the network-runner provider only. The shared fake SSH endpoint (`tests/integration/fixtures/agentless_switch/ssh`) models the switch; Linux, DHCP service, AAP, Kubernetes and live switches are omitted. |
| AgentlessNet Subnet VLAN discovery and trunk reconciliation | Component integration | `tests/integration/targets/agentless_net_switch/tasks/baseline.yml`; a child Ansible process runs the real `_discover_subnet_switch` and `_reconcile_subnet_switch` tasks: normalized VLAN discovery and reserved ranges from the network-runner provider, VLAN creation on declared trunks, idempotent rerun, verified deletion, and refusal when the VLAN is attached outside the declared trunks. The node, DHCP, Linux and provider sides are omitted, as are AAP, Kubernetes and live switches. |
| AgentlessNet BMI access-port inventory validation | Unit plus component contract | `tests/unit/test_agentless_network_state.py`, `tests/unit/test_agentless_net_subnet.py`, and `tests/integration/targets/agentless_net_attachment/tasks/baseline.yml`; saved-state/lease parsing uses temporary SQLite/files, and a child Ansible process exercises real host/interface inventory validation including duplicate mappings and trunk overlap. AAP, SSH, switches, and provider commands are omitted. |
| `cudn_evpn` Kubernetes Manager input checks, CUDN/namespace/NetworkPolicy manifests, owner claim, SecurityGroup rule translation and conditional patches, and `osac_result`/`osac_error` shapes | Unit plus component integration | `tests/unit/test_cudn_evpn_role.py` and `tests/unit/test_cudn_evpn_playbook.py` (the latter runs tasks through `playbook_osac_network_task.yml` in a child Ansible process against an unreachable hub API). Hub behavior against a real Kubernetes API server is covered by `tests/integration/targets/cudn_evpn/tasks/baseline.yml` (from `tests/integration/` run `uv run ansible-playbook targets/cudn_evpn/tasks/baseline.yml -e '@common_vars.yml'`; also in `make test`). The ClusterUserDefinedNetwork and VTEP CRDs are fakes (accept-anything schema, no status subresource) and the play, not OVN-Kubernetes, sets the VTEP and CUDN conditions, including conditions that stay False. API errors and dropped connections come from `tests/integration/fixtures/kube/fault_proxy.py`, which forwards everything else to Kind unchanged. Timeouts run `targets/cudn_evpn/files/short_waits.yml`, the generic playbook with the role's waits cut to seconds. Not covered: OVN-Kubernetes behavior, real CRD validation, and the EVPN/DHCP data plane. |
| Netris Fabric Manager through the generic networking playbook: all 19 current contract Fabric tasks plus the two legacy CaaS ingress task names still in the implementation, VirtualNetwork/Subnet results and reruns, EVPN physical-range DHCP at creation and on rerun, `l3Vni` mismatch, physical attachment and DHCP lease, ExternalIP/NAT names and addresses, FabricDomain, ordered absent-tolerant deletes (VNI freed last), 5xx versus 4xx errors without response bodies, tenant isolation, drift, partial-create and lost-response recovery, and every stop of the role with its message (`cases_paths.yaml`) | Component integration | `tests/integration/targets/netris_fabric/tasks/baseline.yml` (from `tests/integration/` run `uv run ansible-playbook targets/netris_fabric/tasks/baseline.yml -e '@common_vars.yml'`; also in `make test`); child Ansible processes with an unusable kubeconfig against the stateful fake `tests/integration/fixtures/netris/fake_netris.py`; no Kubernetes objects, AAP, operator, switches or live Netris. Gap: real Netris stays the lab E2E (QE); live ExternalIP coverage is [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) |
| Netris VirtualNetwork, Subnet and SecurityGroup tasks through the generic networking playbook: contract inputs, `osac_result` (`backend_id`, `l3_vni`, evpn `network_segment.l2_vni`), retryable/final errors, get-or-create reruns, V-Net gateway/DHCP plan and update, EVPN physical-range DHCP at creation and repair on rerun, and absent-object deletes | Unit plus component contract | `tests/unit/test_netris_vn_subnet.py` and `tests/unit/test_netris_playbook.py`; child Ansible processes against a stateful in-memory Netris double (`tests/unit/netris_fake.py`); no AAP, Kubernetes, switches, or live Netris. Deployed journeys: `netris_fabric`. |
| Netris NetworkAttachment tasks through the generic networking playbook: overlay no-op, physical port move from the provisioning V-Net to the Subnet V-Net (EVPN Subnets already have DHCP over the physical range; apply repairs a drifted V-Net before the move), `query_dhcp_lease` by interface MAC, tenant/VPC ownership refusals and absent-object deletes | Unit plus component contract | `tests/unit/test_netris_attachment.py`; child Ansible processes against the in-memory Netris double (`tests/unit/netris_fake.py`, with servers, ports and IPAM hosts); no AAP, Kubernetes, switches, or live Netris. Deployed journeys: `netris_fabric`. |
| Netris FabricDomain (Server Cluster `osac-fd-<id>` in the VirtualNetwork VPC), legacy ClusterOrder ingress reservation (`reserve_cluster_ingress_ip` selects a VIP from the Subnet LB range) and release (`release_cluster_ingress_ip` removes that reservation), and `create_virtual_network` (no NAT rule, leftover Netris DNS settings ignored), through the generic networking playbook: template choice, membership, foreign-VPC refusal, absent-object deletes. The ingress tasks remain in the implementation but are outside the current contract; the desired Fulfillment-owned allocator remains design only. | Unit plus component contract | `tests/unit/test_netris_fabric_domain.py`, `tests/unit/test_netris_cluster_ingress.py`, and `tests/unit/test_server_cluster_identity.py` (controller role); child Ansible processes against the stateful Netris double (`tests/unit/netris_fake.py`), with the ingress task paths covered in `tests/integration/targets/netris_fabric/tasks/cases_paths.yaml`; no AAP, Kubernetes, switches, or live Netris. Deployed journeys: `netris_fabric`. |
| MetalLB ExternalIP detach annotation cleanup under concurrent stale reads | Component integration | `tests/integration/targets/metallb_l2_detach_annotation/tasks/baseline.yml`; two independent Ansible processes patch the same annotation against real Kind; no deployed AAP or MetalLB provider |
| Task and Python coverage of `roles/netris`, `roles/cudn_evpn` and their plugins | Measured gate | `make test` measures it and fails on a gap; `make role-coverage` runs only the unit tests and the `network_task_playbook`, `cudn_evpn` and `netris_fabric` targets on a Kind cluster of its own; `make role-coverage-report` prints the report again. A new task, `when`, `rescue` or fail path needs a test or a line with its reason in `tests/coverage/exclusions.yaml`. [What is measured](../docs/INTEGRATION-TESTING.md#osac-aap). The `netris.controller` roles are reported, not gated. |
| Operator-to-AAP task inputs and results (`l3_vni`, `l2_vni`, `network_segment`, `external_ip`, `vm_attachment`, `dhcp_lease`, `nat_gateway_context`) for the networking managers | Unit plus component contract against the shared wire goldens | `tests/unit/test_network_task_wire_contract.py` reads `../tests/contract/network-task`; run `uv run --all-groups python -m pytest tests/unit/test_network_task_wire_contract.py`. The operator half is `networking_wire_golden_test.go` and `wire_golden_test.go`; change both in one PR. Bound: create/apply/attach tasks of VirtualNetwork, Subnet, ExternalIPPool, ExternalIP, ExternalIPAttachment, NetworkAttachment overlay apply and physical apply/delete/query_dhcp_lease, NATGateway, and ClusterOrder ingress reservation (`reserve_cluster_ingress_ip`). Not bound (no ticket): NetworkAttachment overlay delete/detach, other delete_*/detach_* tasks, SecurityGroup tasks, FabricDomain, and ClusterOrder ingress release (`release_cluster_ingress_ip`). The DHCP result is validated against the fixture's interface MAC and physical subnet range. |
| Netris ExternalIPPool, ExternalIP, ExternalIPAttachment and NATGateway tasks on the contract (API-ID object names, `external_ip.address` result, DNAT/SNAT in the destination VPC, final versus retryable errors, tenant-isolated get-or-create and absent-tolerant deletes), and the API-ID-owned `osac.templates.netris_external_ip` module | Unit | `tests/unit/test_netris_eip_nat.py`, `tests/unit/test_netris_external_ip.py` and `tests/unit/test_netris_external_ip_module.py`; run `uv run pytest tests/unit`. The tasks run through `playbook_osac_network_task.yml` in child Ansible processes against the in-memory Netris double `tests/unit/netris_fake.py`; no live Netris controller (OSAC-4843); the deployed journey is the `netris_fabric` target. |
| VMI stuck-finalizer recovery during ComputeInstance deletion (crashed/absent launcher, running-launcher refusal) | Component integration | `tests/integration/targets/compute_instance_delete_vmi_recovery/tasks/baseline.yml`; real Kind VMI and Pod resources with KubeVirt CRDs (operator scaled to 0); no AAP, real virt-launcher, or KubeVirt controller |
| CaaS core install/delete with provider networking at its default (OSAC-5998, GATE-CAAS-04) | Component integration | `tests/integration/targets/caas_core_lifecycle/tasks/install.yml` and `delete.yml`; registered in `make test`. Runs the real `osac.templates.ocp_small` workflows on Kind with core steps overridden; the external-access step is the template no-op and the captured roles prove the template and its core lease/finalizer steps ran while containing no `osac.service.external_access`, `netris.steps.external_access`, `cluster_infra` or Netris template role. No guest cluster, AAP controller or provider runs |
| Ansible roles, workflow tasks, hooks, leases, finalizers, or Kubernetes resources | Component integration | `make test` or the focused target command |
| Windows/Linux user-data routing and Windows base-spec regressions | Unit / isolated role transform | `ocp_virt_vm:test_windows_userdata_sysprep`, `ocp_virt_vm:test_windows_no_userdata`, and `ocp_virt_vm:test_linux_userdata_cloudinit` in `make test`; existing role Tests 15–17 run in separate Ansible processes without Kubernetes Secret operations |
| Tenant StorageClass tier resolution, DataVolume `storageClassName` wiring, and ambiguity guards | Unit + Component integration ([DEV] OSAC-6596) | `collections/ansible_collections/osac/service/roles/tenant_storage_class/tests/test.yml` and `compute_instance_create:csp_storage_tiers` in `make test` |
| Windows sysprep Secret copying and VM-spec wiring | Component integration ([DEV] OSAC-6182) | `compute_instance_create:sysprep_secret_copy` in `make test`; real Kind Secrets and `create_secrets.yaml`, including missing-tenant rejection; VM creation and readiness are overridden |
| ComputeInstance disk Volume ID validation and VM/DataVolume tenant annotations | Contract plus component integration ([DEV] OSAC-6612, OSAC-7581) | `compute_instance_create:volume_id_validation` runs the real role without Kubernetes and rejects missing boot/additional IDs, an empty additional ID, and missing/empty tenant before resource creation; `compute_instance_create:volume_id_annotations` runs real create workflow/VM/DataVolume tasks against Kind with out-of-order disk keys and checks tenant and storage-volume annotations and unchanged disk fields. Both run in `make test`. |
| ComputeInstance tier-to-StorageClass selection and disk specs | Unit / isolated role plus component integration ([DEV] OSAC-6682) | `uv run pytest tests/unit/test_tenant_storage_class.py` and `compute_instance_create:storage_tier_mapping` in `make test`; [focused setup and boundaries](tests/integration/targets/compute_instance_create/README.md). Real top-level playbook, Kind DataVolume specs, unchanged shared classes, rejected missing/ambiguous mappings, retries, and LVMS JIT class creation; no VM controllers or storage data plane. Fixed synthetic Volume IDs are fixture inputs only. Volume-ID coverage under [OSAC-6682](https://redhat.atlassian.net/browse/OSAC-6682) is deferred to the post-preview Volume API workflow. Operator CSP filtering remains [OSAC-6596](https://redhat.atlassian.net/browse/OSAC-6596). |
| Execution-environment definition or dependency inputs | Build/package validation plus applicable integration tests | `make execution-environment-build`, then `make test` |
| AAP, OpenStack, KubeVirt/RHACM, or provider provisioning | Contract or real-provider integration | Use the qualifying [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) suite |
| NetApp storage provider role (`netapp_storage`) | Unit and Component integration | `uv run pytest tests/unit/test_netapp_storage_role.py` plus `tests/integration/targets/netapp_storage_provider/tasks/main.yml` (included in `STORAGE_TESTS_ENABLED=true make test`) against Kind with the `TridentBackendConfig` CRD fixture and a stub status binder; no real Trident operator or ONTAP cluster |
| Storage-provider behavior | Component integration (focused) plus real-provider coverage when required | Tenant and compute-instance JIT target-routing run in `make test`; provider tests require `STORAGE_TESTS_ENABLED=true make test` (or the relevant storage target and provider suite) |

### Setup and local checks

Use Python/uv from `pyproject.toml`. Run from `osac-aap/`:

```bash
uv sync --all-groups
make lint
helm lint charts/aap
uv run --group development pytest tests/unit
```

Pytest is in the `development` dependency group; select it explicitly. For
isolated HostedCluster transformations, also run:

```bash
uv run --group development ansible-playbook collections/ansible_collections/osac/service/roles/hosted_cluster/tests/test.yml
```

### Component and provider checks

Commands below also run from `osac-aap/`. Read target READMEs under
`tests/integration/targets/` for fixtures, cluster/runtime prerequisites and
focused selections. `make test` creates a Kind environment and tears it down;
it is not a unit-only command.

| Touched area | Required tier and command |
|---|---|
| Ansible or Helm inputs | Static: `make lint`; `helm lint charts/aap` |
| Filters, token/auth wiring, transforms, transport and input validation | Unit: `uv run --group development pytest tests/unit` |
| Roles, workflows, hooks, leases, finalizers or Kubernetes resources | Component integration: `make test` |
| Networking manager tasks and operator wire contracts | Unit plus component contract: `make test`; keep shared `../tests/contract/network-task` goldens in sync with operator consumers |
| Netris/cudn_evpn task and Python coverage | Measured gate: `make test` fails on gaps; `make role-coverage` runs the focused unit/Kind targets and report |
| Tenant storage mappings, disk IDs, VM/DataVolume annotations and Secret copying | Unit plus Kind component integration: `make test`; see `tests/integration/targets/compute_instance_create/README.md` |
| Storage providers, including NetApp | `STORAGE_TESTS_ENABLED=true make test`, plus qualifying real-provider coverage |
| Execution-environment definition or dependencies | `make execution-environment-build`, then applicable `make test` targets |
| AAP, OpenStack, KubeVirt/RHACM or network/provider behavior | Real-provider Contract/E2E; missing boundaries remain [coverage gaps](../docs/INTEGRATION-TESTING.md#osac-aap) |

New manager tasks, `when`, `rescue` and fail paths need tests or reasoned entries
in `tests/coverage/exclusions.yaml`; `netris.controller` roles are reported, not gated.

- Run `make role-coverage-report` only after a coverage-producing run; it reads
  existing task/Python results rather than executing the suites itself.
- Kind resources and child Ansible jobs are real, but AAP/provider endpoints,
  Netris, switches and VM controllers may be doubles.
- `cudn_evpn` uses fixture CRDs and controlled conditions, not real
  OVN/EVPN/DHCP behavior. Service readiness is not data-plane proof.
- AgentlessNet units use real SQLite/allocation state with mocked Linux and
  switch commands. Inventory contracts do not establish SSH, leases or isolation.
- Deployed AgentlessNet VN retry/delete and packet isolation have no qualifying
  tracked runner. HostedCluster transforms do not prove provisioning.

For focused playbooks, run from `tests/integration/`, for example
`uv run --group development ansible-playbook targets/cudn_evpn/tasks/baseline.yml -e '@common_vars.yml'`.
Use `targets/netris_fabric/tasks/baseline.yml` for that manager. Prepare the
fixtures described in the target README first; invoking a playbook directly
does not perform the Make target's setup or cleanup.

## Generated and vendored files

- There is no source-code generator for roles. Do not hand-edit third-party content under `vendor/`.
- After dependency changes, check Automation Hub credentials and required
  environment variables, then reinstall collections as described in
  [the README](README.md#re-vendor-ansible-collections):
  `rm -rf vendor && ansible-galaxy collection install -r collections/requirements.yml`.
- Review the complete vendor diff and commit it with the requirements change
  when vendoring is required.
