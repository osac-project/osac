# tests/e2e

[Shared testing policy](../INTEGRATION-TESTING.md) defines tiers, ownership and
evidence. Suite commands, environment gates and per-area requirements live in
the [touched-area map](../../tests/e2e/AGENTS.md#touched-area-map); fixtures
and skip conditions live in `tests/e2e/conftest.py` and the suite directories.
Read both before extending or claiming coverage. Pytest collection proves
import/selection readiness only, not deployed helper or lifecycle correctness.

## Suite boundaries

| Suite (by directory/role) | Real | Faked or omitted |
|---|---|---|
| Deployed MCP Secret wizard and reference resume (`mcp/test_secret_resume.py`, [QE] [OSAC-5861](https://redhat.atlassian.net/browse/OSAC-5861)) | Real Chromium `/secrets/create` journey, Keycloak, UI proxy, Fulfillment Secrets API and MCP: reference-only discovery and cross-tenant isolation with no Secret value in browser output or saved evidence | Run `uv run pytest -n 0 tests/e2e/mcp/test_secret_resume.py` from the repository root with the MCP prerequisites. The hosted MCP suite always runs API-created Secret reference discovery; set `OSAC_ENABLE_MCP_BROWSER=1` only on a runner with the UI checkout, pnpm and installed Playwright browsers, plus `OSAC_UI_BASE_URL` (or the default OpenShift UI Route) and the tenant identity. The browser and Cluster-resume cases skip until that opt-in and OSAC-5862 registers `create_cluster`; provider readiness belongs to OSAC-5863 |
| Deployed MCP Project/catalog administration (`mcp/test_admin_prerequisites.py`, [QE] [OSAC-5860](https://redhat.atlassian.net/browse/OSAC-5860)) | Deployed MCP, Keycloak, Fulfillment, PostgreSQL and KubeVirt: tenant/provider administrator Project and offering writes, ordinary-member and cross-tenant denial, separate publication, catalog visibility, stale/missing-prerequisite errors, and a dependent VM using the created Project and offering | Run `uv run pytest -n 0 tests/e2e/mcp/` from the repository root with `OSAC_MCP_URL` or the default OpenShift MCP Route and the VMaaS prerequisites; non-OpenShift deployments also need `OSAC_FULFILLMENT_ADDRESS`, `OSAC_FULFILLMENT_PRIVATE_ADDRESS`, and `OSAC_KEYCLOAK_URL`. Set `REQUESTS_CA_BUNDLE` when the MCP/Keycloak CA is outside the default trust store. Does not prove released-host confirmation; OSAC-5839 owns that evidence |
| CaaS sanity (`caas/sanity`) | Fulfillment/database, Kubernetes, operators, AAP, HyperShift/CAPI/CAP-Agent, Assisted Service, Kafka/metering | Virtual BMHs prove no physical hardware, guest LVMS, CSI mount or application I/O |
| VMaaS/BMaaS/storage/reference | Deployed orchestration through Fulfillment, operators, AAP, providers | Need compatible templates, images, providers, credentials; storage E2Es prove orchestration/StorageClass setup, not a CSI PVC-to-mounted-workload path |
| Tenant-onboarding CSI driver install (`vmaas/sanity/test_csi_driver_install.py`, [OSAC-9188](https://redhat.atlassian.net/browse/OSAC-9188)) | Onboards a tenant and asserts the hub csi-driver Helm install: CSIDriver, Available controller, ready node DaemonSet, real fulfillment args (no stub), copied credential Secret | Requires the vmaas-ci profile (`operator.vmaasCsiDriverInstall.enabled=true`); a source install takes the csi-driver chart from the checkout (`values/vmaas-ci/source-csi-driver.yaml`), a published chart its own stamped one; the driver lands idle — tenant StorageClasses keep the direct TopoLVM provisioner, and volume provisioning through the driver remains [OSAC-8958](https://redhat.atlassian.net/browse/OSAC-8958) |
| Deployed MCP VM lifecycle (`mcp/test_vm_lifecycle.py`, [QE] [OSAC-5852](https://redhat.atlassian.net/browse/OSAC-5852)) | Deployed MCP, Keycloak, Fulfillment, PostgreSQL, operators, AAP and KubeVirt: prerequisite discovery, real authorization denial, create/update/power/restart/delete, exactly one provider VMI, and a fresh-session normalized outcome | Run `uv run pytest -n 0 tests/e2e/mcp/` from the repository root with `OSAC_MCP_URL` or the default OpenShift MCP Route and the VMaaS prerequisites. The OpenShift `vmaas-ci` profile enables MCP and configures its route/audience; CI can select the `mcp` VMaaS suite. For another deployment, enable MCP with `service.mcp.enabled` and `service.mcp.externalHostname`; set `keycloak.devFixtures.mcpResourceURL` to the same URL used by `OSAC_MCP_URL` (the audience mapper is fixed), and register the `osac-mcp-client` redirect URI `http://localhost:8091/callback`. The suite proves direct authorization denial, not a write-enabled caller's stop decision before dependent VM creation after a prerequisite denial; prove that journey in [OSAC-9016](https://redhat.atlassian.net/browse/OSAC-9016). Released-host prompts and sequential stop behavior remain with [OSAC-5874](https://redhat.atlassian.net/browse/OSAC-5874), [OSAC-5876](https://redhat.atlassian.net/browse/OSAC-5876), and [OSAC-5878](https://redhat.atlassian.net/browse/OSAC-5878). Broader transport-fault coverage remains [OSAC-5852](https://redhat.atlassian.net/browse/OSAC-5852). |
| [ComputeInstance first boot](../../tests/e2e/vmaas/sanity/test_compute_instance_user_data.py) | DiskImage and user-data Secret → ComputeInstance → guest: a per-instance `/etc/issue` banner appears on the guest serial console. Ubuntu, Debian, AlmaLinux and openSUSE use cloud-init; Fedora CoreOS uses Ignition. | Requires pullable amd64 disk images, VM storage and a working OSAC WebSocket serial console. Set `OSAC_E2E_RHCOS_IMAGE` to an importable RHCOS registry disk image to include it. With provider networking on, the HTTP image case gives the test network a NATGateway, because CDI downloads from a pod in the VM namespace; it skips without `OSAC_EXTERNAL_IP_POOL_CIDR`. Does not test a particular delivery mechanism or SSH login. |
| ExternalIP ownership (`networking/bmaas/test_external_ip_ownership.py`, [QE] [OSAC-6001](https://redhat.atlassian.net/browse/OSAC-6001)) | Deployed BMaaS/Netris E2E checks canonical eligible `ExternalIP.status.address`, matching Fulfillment API status, stored `status.taskInput.resource.id`, pool capacity change, same-resource retry with stable address/capacity, tenant metadata, and safe cleanup. It triggers another task attempt by changing the completed `status.jobs` entry to `Cancelled` with JSON Patch preconditions; the operator reuses the stored input. UID/generation only identify the unchanged Kubernetes snapshot; the Fabric ownership key is the Fulfillment API ID. JUnit records source-declared AAP collection versions, not deployed runtime versions. | Requires [OSAC-5977](https://redhat.atlassian.net/browse/OSAC-5977) deployed, compatible Fulfillment/operator/AAP/Netris, private API and hub access, and a free IPv4 `/30`; the E2E uses no mocks. It verifies OSAC pool accounting and status but cannot read Netris IPAM reservations; provider-side reservation visibility remains under [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843). Exact AAP task-envelope/result validation and provider release/idempotency cases belong to OSAC-5977 contract/component coverage. See the [touched-area map](../../tests/e2e/AGENTS.md#touched-area-map). |
| Service-account regression (`regression`, [QE] [OSAC-6557](https://redhat.atlassian.net/browse/OSAC-6557)) | Deployed Fulfillment and Keycloak: service-account journeys through the real APIs, rotation included | Requires the `full-ci` profile and Keycloak admin credentials; no provider-backed workloads are created |
| Deployed disk identity (storage regression, [QE] [OSAC-6614](https://redhat.atlassian.net/browse/OSAC-6614)) | Deployed provisioning through Fulfillment, operator, AAP, and CDI/KubeVirt, and eventual absence of the saved disk records after deletion | Needs compatible storage, tenant networking and private API auth. Does not establish AAP-pending record retention, an exact per-ID Delete request/response order, or pre-feature compatibility; those criteria remain gaps |
| Quota enforcement (`vmaas/regression/test_quota_enforcement.py`, `caas/sanity/test_cluster_create.py`, [QE] [OSAC-7614](https://redhat.atlassian.net/browse/OSAC-7614)) | Deployed over-limit order journey: an admin caps a fresh project's `storage.volumes` and `storage.local.gib`, the first volume create succeeds and the second is refused with `FailedPrecondition`, a message naming the project and the dimension, and no second resource. Deployed cluster-hosts-counted-once journey: the tenant's `bare_metal.instances.<type>` limit leaves room for exactly one cluster's node-set ask, the usage report shows the full ask before any host exists and exactly the ask after the cluster is Ready with all its hosts, and a second cluster of the same size is refused upfront | Run from the repository root: `uv run pytest -n 0 tests/e2e/vmaas/regression/test_quota_enforcement.py` and `uv run pytest -n 0 tests/e2e/caas/sanity/test_cluster_create.py`. Needs the deployed Fulfillment private API, PostgreSQL, and the configured storage tier with node topology; the hosts journey also needs the full CaaS bare-metal environment (template, release, pull secret, SSH key, virtual BMHs). The suite sets generous default limits at session start (`tests/e2e/conftest.py`) because a dimension with no default has limit 0; the deployment must set `global.quota.enabled=true` (the CI profiles do). The quota publisher does not exist ([OSAC-75](https://redhat.atlassian.net/browse/OSAC-75)); outbox warnings accumulate by design. The host-retry journey is not covered: the retrying count is not implemented ([OSAC-7791](https://redhat.atlassian.net/browse/OSAC-7791)) |
| VMaaS native CSI operator installation ([QE] OSAC-6219) | Stage 2 through deployed AAP and OLM installs absent NetApp/VAST drivers and leaves existing drivers and Subscriptions unchanged on rerun | Requires the full-install VMaaS profile and a clean disposable OpenShift cluster; verifies operator/CSI registration, not array provisioning, StorageClasses, or volume I/O |
| VMaaS interface feedback (`vmaas/sanity/test_compute_instance_interfaces.py`, OSAC-8323) | Compares the selected NIC's IPv4 and MAC in a live VMI against public and private `ComputeInstances/Get` on an instance created through the CLI | Requires VM provisioning, hub and VM-cluster access, and both API endpoints. Each run checks its installed networking mode; the stopped-VM template MAC fallback is covered in operator envtest, not by this E2E. |
| Metering (VMaaS sanity billing) | Deployed event-to-heartbeat path via API/Kafka/metering and the echo adapter (`METERING_ADAPTER_URL`) | ExternalIP billing lives in the networking billing suite |
| Netris VMaaS (`networking/vmaas` connectivity) | Fulfillment, operator, AAP, KubeVirt, CUDN EVPN, Netris | Needs Netris CI values, VM kubeconfig, `kubectl`, pullable SSH helper image, routed external pool (see fixtures). Serial numbered tests; not sliceable |
| Networking billing (`networking/vmaas` billing) | ExternalIP/reattach/NATGateway billing through deployed metering and the echo adapter | Ordered cases inside the connectivity module, before the final cases: under `-x` an earlier failure hides billing and a billing failure hides them. Needs provider networking, a routed pool and the adapter; the module also needs the SSH helper, and cases that skip for a missing adapter carry no signal |
| Netris BMaaS (`networking/bmaas`) | BMI networking on the deployed fabric | Needs BMH SSH and the BMI network interface. PR job omits slow cross-tenant cases; Netris `full` excludes the directory (`cudn_evpn` rejects its ICMP rules) |
| Netris CaaS (`networking/caas`) | One cluster with a bare metal worker on a tenant network: Fulfillment, operators, AAP, HyperShift, Assisted Service, CUDN EVPN, Netris | The worker is a virtual BMH, so no physical hardware is proven; no workload runs in the cluster. Needs the Netris CI values, the lab's BMI instance type and host label, and the routed ExternalIPPool. Run `uv run pytest -n 0 tests/e2e/networking/caas/bmaas` |
| Stretched (`networking/stretched`) | BMI/VM connectivity on one Subnet | Needs the stretched deploy suite, BMaaS SSH, VM template/helper, EVPN underlay; not in standard runs |
| Provider networking disabled (`vmaas/sanity`, plus assertions in the VM, CaaS, and BMaaS journeys; [QE] [OSAC-6000](https://redhat.atlassian.net/browse/OSAC-6000)) | Deployed Fulfillment, operators, and hub CRs on a deployment whose stored mode is disabled: tenant defaults, networking resources, ExternalIP rejection, and the workload journeys | Skips when the installed mode is enabled; `status.jobs` is the absence evidence, so no AAP or provider work is claimed. No real hardware or power claim, and BMF condition reasons stay at the DEV tiers |

The Netris VMaaS suite intentionally requires a specific route from the runner
to the ExternalIP pool; a default route alone fails setup before Phase C. The
conformance image installs `iproute` for the same preflight, and the NAT and
ExternalIP tests still validate the actual data path.

- Networking references ([OSAC-6744](https://github.com/osac-project/osac/pull/2323)) distinguish disabled-mode rejection without storage/allocation/accounting changes from enabled-provider allocation and traffic. The disabled fixture requires private pool management and Kubernetes observation; enabled ID/name selectors run serially in the full ordered VMaaS module, retaining the final allocation for detach, automatic allocation, billing and teardown. Registration/default rendering and disabled component tests do not establish live Netris allocation, connectivity or release; missing deployed evidence remains unresolved.

## Provider networking mode gate

The provider networking mode is installation state, not a profile name, so the
suites read it from Fulfillment's stored `InstallationSettings` through the
private API (`networking_provisioning_enabled` session fixture) instead of
guessing from the deployment. `provider_networking_disabled` skips tests that
only exist for the disabled contract; assertions inside shared journeys are
gated on the same value. The read uses `grpcurl -emit-defaults` because proto3
omits a false boolean, which is exactly the disabled case, and it fails setup
rather than skipping when the response is missing, malformed, or unreadable.
Provider-work absence is limited to what the operator records: the tests
require an empty `status.jobs` (and no `NetworkAttachment`), which shows that
the operator launched no task. They do not read AAP job state, so they do not
independently establish that no provider work occurred. The disabled reference
fixture (`tests/e2e/references/test_networking_references.py`) uses the same
two fixtures instead of reading the setting itself.

## Coverage gaps

The disabled reference fixture owns its shared pool; private API auth must allow
pool create/read/delete and child ExternalIP List/delete, with Kubernetes
observation for readiness and natural cleanup. No pre-existing pool is needed.
Read failures remain failures; tenant-only credentials are insufficient.
Its admin identity must also read private `InstallationSettings/Get` through
the shared `networking_provisioning_enabled` fixture, which reads the stored
mode with `grpcurl -emit-defaults`, skips only boolean enabled mode, and fails
setup for missing/nonboolean mode or RPC errors. Disabled mode retains the full rejection contract; this guard does not
apply to enabled-provider suites. Hermetic diagnostic tests use synthetic
subprocess failures, not live provider execution or evidence of real exposure.

- Inter-subnet VM-to-VM routing across CUDNs is Phase 2, tracked by
  [OSAC-3667](https://redhat.atlassian.net/browse/OSAC-3667).
- The [OSAC-4291](https://redhat.atlassian.net/browse/OSAC-4291) Netris VMaaS
  suite does not cover the ICMP-capable AAP path or the second-tenant automatic
  ExternalIP ingress plus garbage-collection journey; no owner or ticket
  identified, both unresolved.
- With provider networking on, the catalog VM lifecycle test (OSAC-6110) and the
  guest SSH checks of `tests/e2e/vmaas` skip: the first is written for the
  disabled mode, and `virtctl` cannot reach a VM on a primary tenant network.
  No owner or ticket identified, unresolved.
- Pool capacity, attachment validation and name-reference cases have
  lower-tier Fulfillment tests; they do not replace provider release or
  cross-component billing evidence. Provider-enabled Fulfillment specs skip in
  the standard provider-disabled deployment — read their skip conditions
  before citing them.
- The AgentlessNet DHCP lab ([OSAC-5530](https://redhat.atlassian.net/browse/OSAC-5530),
  [OSAC-1562](https://redhat.atlassian.net/browse/OSAC-1562)) is separately
  source-pinned; it proves no physical hardware, full BMI
  provisioning/status, NAT or full-install CI.
- Multi-node live hot-plug remains
  [OSAC-5335](https://redhat.atlassian.net/browse/OSAC-5335).

## CaaS CI selection boundary

The CaaS tests also run with provider networking on (Netris lab). They then need
`OSAC_BMI_NETWORK_INTERFACE` and at least two hosts labeled `default`.

They run serially, unless pytest gets `--dist loadgroup`. Then the cluster
lifecycle, the two-node-set and the short tests run at once (`-n 3`). That needs
five hosts, or three for the sanity tier alone (`-n 2`). A new test that creates a
cluster needs an `xdist_group` and, outside an existing group, its own instance type.

Full-install callers in osac and osac-test-infra select `caas/sanity` for PRs
and merge queue; `pr-number` dispatches keep that policy regardless of tier
labels or suite/marker overrides. Periodics select all of `caas` (sanity +
regression) plus reference tests marked `requires_caas` or `reference_common`.
Manual dispatches default to sanity and keep overrides. The reusable runner
never adds references to sanity; an empty requested tier fails rather than
falling back. Inspect the caller YAML when changing selection; static inspection
does not prove deployed CaaS success.

## Focused CaaS natural-teardown boundary

Sanity uses a published ClusterCatalogItem; the two-node-set regression needs
BMHs for both sets, and BMIT sharing across sets stays unit coverage. Natural
teardown verifies worker ownership, waits for the exact BMIs, then
ClusterOrder, then independent InfraEnv absence — API errors, terminating
objects and empty status are not absence. No lifecycle hooks or finalizers are
removed; legacy cleanup-enabled waits do not prove natural teardown. Retry
sleep budgets are not production SLAs. Preserve JUnit, lifecycle and cleanup
evidence before teardown.

`tests/e2e/conftest.py` fixtures supply hub, API, CLI, image/template,
pull-secret/SSH, virtual BMH and Kafka/metering inputs. Pin compatible
OSAC/operator/installer/AAP revisions and image digests; AAP must resolve the
tested revision, not mutable `main`/`latest`. Guest LVMS disk prerequisites
are an unresolved infrastructure follow-up (no revision, owner or Jira URL).
Do not wipe/reuse the guest OS disk.

## CaaS ACM registration

The deployed single- and two-NodeSet lifecycles check the
[hub import policy](../guides/installation/helm-deployment-guide.md#caas-acm-registration-policy)
and the effective agent rollout when an agent is present. An agent that has not
rolled out is rechecked up to 25 times, five seconds apart, with a five-second
limit per read. The lifecycle tests observe ManagedCluster absence for regular
templates (25 observations at five-second intervals) or wait for Joined and
Available on the opted-in AI MaaS template.
Default CI does not deploy AI MaaS; that coverage gap remains
[OSAC-6488](https://redhat.atlassian.net/browse/OSAC-6488).

## Fulfillment trust enablement

Use the [release trust prerequisites](osac-installer.md#osac-5343-deployed-enablement-coverage)
and enable `OSAC_FULFILLMENT_TRUST_E2E=true` only in that trust-enabled
environment. Trust assertions extend CaaS, CSI storage, VMaaS and BMaaS journeys.
CaaS/CSI checks pass the HostedControlPlane kubeconfig Secret to `kubectl` via
stdin, never disk. It grants tenant-admin access to compare tenant ConfigMap
and CSI Deployment hashes with the management bundle; per-ClusterOrder
observer credentials are not required.

- Run `tests/e2e/enablement/test_installer_trust.py` against a full OSAC Helm
  release, not an isolated component.
- From the repository root, run `osac-installer/scripts/test-ui-gateway.sh`
  against deployed dev-full. Set `OSAC_UI_URL` for a non-default listener host/port.
- Run `tests/e2e/enablement/test_ca_rotation_gate.py` with
  `OSAC_TRUST_ROTATION_PHASE=overlap` and candidate
  `OSAC_TRUST_ROTATION_EXPECTED_HASH` before switching the leaf certificate.
  Run `OSAC_TRUST_ROTATION_PHASE=post-switch` before removing the retired root,
  then `OSAC_TRUST_ROTATION_PHASE=final` after removal. Each run requires deployed
  operator/metering metrics and these leaf-check inputs:
  - `OSAC_TRUST_OLD_ROOT_PEM_PATH`: path to the old root PEM file.
  - `OSAC_TRUST_NEW_ROOT_PEM_PATH`: path to the new root PEM file.
  - `OSAC_TRUST_LEAF_ENDPOINT`: leaf listener as `host:port`, without a URL scheme.

Operator metrics collection runs `kubectl create token` before port-forwarding.
The caller needs `create` permission on `serviceaccounts/token` for the
operator deployment's service account in its namespace, in addition to the
resource-read and port-forward permissions. This TokenRequest is distinct from
certificate rotation: the gate never mutates CA or leaf certificates. An
operator or administrator performs rotation between passing gates, following
the linked release prerequisites.
