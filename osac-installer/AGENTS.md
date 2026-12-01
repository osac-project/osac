# OSAC installer

Never edit this file except for minor corrections. Do not append new content.

Helm charts and scripts that deploy OSAC in three ordered layers: `osac-deps`,
`osac-infra`, then the `osac` platform chart.

## Required context

Read the applicable references before changing behavior:

- Deployment architecture: [`../docs/guides/installation/helm-deployment-guide.md`](../docs/guides/installation/helm-deployment-guide.md)
- Script behavior: [`README.md`](README.md) and `scripts/`
- Values and schema: `charts/osac/values.yaml` and `charts/osac/values.schema.json`
- Sibling component contracts: the relevant `../<component>/AGENTS.md`

## Invariants

- Every value in `charts/osac/values.yaml` must have a matching schema definition; use closed enums for fixed value sets.
- Preserve deployment order: `install-infra` handles `osac-deps` and `osac-infra` before `install-osac` installs the platform chart.
- Sibling component charts use source directories in this mono-repo; edit the owning component, not a copied packaged dependency.
- The umbrella chart sources `osac-ui` from the tracked `../osac-ui/charts/ui` chart; release packaging may rewrite that dependency to its OCI chart reference.
- Shell scripts use `set -euo pipefail` and shared helpers from `scripts/lib.sh`.
- Always pass an explicit namespace to `oc` and `kubectl` on shared clusters.
- Do not modify cluster-scoped prerequisites on shared clusters; coordinate with cluster administrators before changing them.
- The cluster-scoped `ca-bundle` resource is intentionally shared; do not rename it to avoid collisions.
- Review values, schema, passthrough and `values/` overlays together with
  rendered output; profile overrides can differ from umbrella defaults.

## Generated and dependency files

- After changing chart dependencies, run `make helm-deps` and review `Chart.lock`/packaged dependency diffs.
- `make sync-charts` is an alias for `make helm-deps`, not another generation step.

<a id="integration-testing"></a>

## Integration Testing

| Touched area | Required validation | Command / follow-up |
|---|---|---|
| Shared provider-networking provisioning configuration | Helm contract | `make helm-networking-test` (GATE-CONFIG-01) |
| MCE defaults, lifecycle gate, image overrides, or compatibility RBAC | Helm contract | `make mce-render-test` |
| OSAC-managed LVMS device allowlist | Helm contract | `make lvms-optional-path-render-test`; verifies the worker selector and configured optional paths without cluster access. |
| `osac-deps` CLI hook pod identity and security context | Helm contract | `make osac-deps-hook-security-render-test`; included in `make helm-validate`; real Helm render, no cluster |
| Kind runtime selection, sudo authentication, image loading, device-mapper permissions, cluster/storage lifecycle, or devstack Helm apply flags | Unit with command stubs | `make kind-runtime-test` |
| Deployed dev-full OSAC UI Gateway reachability | Component integration | `./scripts/test-ui-gateway.sh` |
| TopoLVM chart dependency download, cache reuse, build scoping, or install preparation | Unit with command stubs | `make kind-runtime-test` |
| `install-infra` readiness waits for the CA issuer, bundled PostgreSQL, or Kafka | Unit with command stubs | `make infra-ready-wait-test` |
| Fulfillment integration report opt-in and output paths | Unit with expanded Makefile commands | `make kind-runtime-test` |
| Operator-phase AAP recorder wiring for provider-disabled ComputeInstance coverage (GATE-VM-04) | Unit with expanded Makefile commands | `make kind-runtime-test` |
| Combined ComputeInstance disk handoff runner and AAP recorder | Unit and component integration | `make kind-runtime-test`; `python3 -m unittest discover -s ../fulfillment-service/it/testdata -p test_compute_storage_aap.py`; `make test PLATFORM=kind PROFILE=dev NS=osac SUITE=compute-storage`. Real Fulfillment APIs/PostgreSQL, operator and target StorageClass lookup; AAP execution is a recording double. See [coverage boundaries](../docs/INTEGRATION-TESTING.md#computeinstance-disk-handoff-osac-6685). |
| Fulfillment hook commands, CA mounts, or gate rendering | Helm contract | `make fulfillment-trust-render-test` |
| Billing provider values, Secret mount, or tuning bounds | Helm contract | `make billing-render-test` |
| Fulfillment token helper or dev-full hook credential wiring | Unit and Helm contract | `make fulfillment-auth-test` and `make dev-full-render-test` |
| Service-account IDP credential mount and Keycloak management roles | Helm contract | `make service-account-idp-render-test` |
| Keycloak read-only filesystems, writable paths, database UID preservation, or admin password upgrades | Helm contract | `make keycloak-security-context-test keycloak-admin-rotation-test` |
| Deployed dev-full hook authentication | Component integration | Coverage gap tracked by [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843); local `install-devstack` invokes the hooks but does not assert token acceptance. |
| Fulfillment Volume lifecycle | Component integration | `../fulfillment-service/it/it_volume_lifecycle_test.go` covers Volume creation and deletion, status, hub assignment, and cleanup through `make test PLATFORM=kind PROFILE=dev NS=osac SUITE=fulfillment`. |
| `global.networking` values, schema, networking validation, cudn_evpn or Netris registration (`test_cudn_evpn_registration_is_contract_format`, `test_netris_registration_is_contract_format`), admission policy, or `network-fulfillment-ig` rendering | Helm contract | `make helm-networking-test` |
| Netris manager settings, launch protection, CA ConfigMap mount, and cluster-job isolation | Helm contract | `make helm-networking-test` (`AapSettingsTest`) |
| Netris CI overlays (`values/{vmaas-ci,bmaas-ci,full-ci}/netris.yaml`) | Helm contract | `make helm-networking-test` (`NetrisOverlayTest`) |
| NetworkClass step (`files/network-class-step.py`) | Unit with a fake fulfillment API | `make network-class-step-test` |
| OpenBao security context, podSecurityContext, or Kind/OpenShift UID handling | Helm contract | `make openbao-security-context-test` |
| `evpn` values, EVPN ConfigMap, or configure-evpn hook | Helm contract | `make evpn-render-test` |
| Kafka exporter, its PodMonitor, its consumer lag rule, `kafka.exporter.*` values, or the PodMonitor labels | Unit (mocked cluster) | `make helm-infra-deps && helm unittest charts/osac-infra` (helm-unittest plugin; CI pins v1.2.1 and runs the suite in the `helm-unit` leg) renders `spec.kafkaExporter` only when `kafka.exporter.enabled` is on, renders the PodMonitor and `MeteringConsumerLag` rule, merges `kafka.exporter.podMonitor.labels`, and asserts all three are absent without Kafka, the exporter value, or the monitoring CRDs; a live exporter is not checked |
| Install preflight engine, catalog, report schema, or `preflight.*` values | Unit (mocked cluster) | `helm unittest charts/osac` (helm-unittest plugin; CI pins v1.2.1) |
| `metering.readers` values (reader name only, all tenants), schema, umbrella passthrough, or reserved names | Unit (mocked cluster) | `helm unittest -f 'tests/metering_readers*_test.yaml' charts/osac` (the suites also run in the full `helm unittest charts/osac`) |
| Upfront input-validation gate, its Makefile wiring, or `scripts/test-input-validation.sh` | Unit with command stubs + Helm contract | `make input-validation-test` |
| Install preflight rendering contract, hook log policy, or CSI hook deadlines | Helm contract | `uv run --script scripts/test-preflight-render.py` |
| Kind preflight harness readiness or fixture restoration | Unit (mocked commands) | `uv run --script scripts/test-preflight-harness.py` |
| Install preflight against a real API server, upgrade behavior, or failed-hook logs | Component integration | `uv run --script scripts/test-preflight-kind.py` against a Kind context; see [install preflight](../docs/INTEGRATION-TESTING.md#install-preflight-osac-6561) |
| Deployed hooks or cross-component startup | Component integration | `make test PLATFORM=kind PROFILE=dev NS=osac SUITE=fulfillment` with a deployed Kind environment; see [suite boundaries](../docs/INTEGRATION-TESTING.md#osac-installer) |

## Validation

### Tools and working directory

- Run the commands below from `osac-installer/` unless a different cwd is stated.
- Use Helm and Python/uv for chart contracts and script tests.
- Chart dependency targets may download archives. Review lock/archive changes
  and distinguish dependency preparation from tests.
- Read the [suite boundaries](../docs/INTEGRATION-TESTING.md#osac-installer)
  and [README.md](README.md) for profile and runtime prerequisites.

### Local chart checks

For values, schema, chart dependencies or rendered resource changes:

```bash
make helm-validate
```

`helm-validate` combines Helm lint and render contracts. For isolated changes,
select the relevant existing render check below rather than running every check.

Focused contracts, selected by the changed wiring:

| Wiring | Command |
|---|---|
| Networking values, manager settings, overlays and admission | `make helm-networking-test` |
| NetworkClass step against a fake fulfillment API | `make network-class-step-test` |
| MCE defaults and lifecycle gate | `make mce-render-test` |
| Optional LVMS worker/device allowlist | `make lvms-optional-path-render-test` |
| Fulfillment trust and CA mounts | `make fulfillment-trust-render-test` |
| Service-account IDP credentials and realm roles | `make service-account-idp-render-test` |
| Fulfillment hook token exchange and dev-full wiring | `make fulfillment-auth-test dev-full-render-test` |
| Billing provider mounts and tuning bounds | `make billing-render-test` |
| EVPN host networking | `make evpn-render-test` |
| OpenBao security context on Kind/OpenShift | `make openbao-security-context-test` |

For metering reader values, run `make -C ../osac-metering readers-render-test`.
Offline chart rendering does not prove live exporter or broker behavior.

### Local script and harness checks

- Runtime, image/dependency loading, cleanup and test-phase wiring:
  `make kind-runtime-test` uses command stubs.
- Infra readiness waits: `make infra-ready-wait-test` uses command stubs.
- Upfront input gate and schema rejection: `make input-validation-test`.
- Preflight render/hook policy: `uv run --script scripts/test-preflight-render.py`.
- Preflight harness restoration: `uv run --script scripts/test-preflight-harness.py`.
- Disk-handoff AAP recording double:
  `python3 -m unittest discover -s ../fulfillment-service/it/testdata -p test_compute_storage_aap.py`.

### Repository checks

From the repository root, run
`yamllint --strict -c .yamllint.yaml osac-installer/`; the shared config excludes
the entire `osac-installer/charts/` tree, including chart metadata and values.
Other commands here run from `osac-installer/`.

### Deployed integration checks

Select an explicitly authorized disposable environment. Deployment targets
change cluster state and require explicit platform, profile and namespace:

```bash
make install-infra PLATFORM=kind PROFILE=dev NS=osac
make install-osac PLATFORM=kind PROFILE=dev NS=osac
make test PLATFORM=kind PROFILE=dev NS=osac SUITE=fulfillment
```

- Supported suites are `all`, `fulfillment`, `compute-storage`, `operator`,
  `bmf` and the opt-in `caas` suite (`PLATFORM=kind PROFILE=dev NS=osac`).
  Select with `SUITE`; inspect profile-specific prerequisites and cleanup.
- For combined disk handoff, run
  `make test PLATFORM=kind PROFILE=dev NS=osac SUITE=compute-storage`.
  This uses real Fulfillment/PostgreSQL/operator with a recording AAP double.
- For preflight real-API, upgrade and failed-hook logs, run
  `uv run --script scripts/test-preflight-kind.py` against the selected Kind context.
- For UI Gateway reachability, run `./scripts/test-ui-gateway.sh` against
  deployed dev-full. Local rendering does not prove hook token acceptance.
- Render tests and stubs do not establish live readiness, networking traffic
  or provider provisioning. Report those boundaries separately.
