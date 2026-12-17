# osac-installer

[Shared testing policy](../INTEGRATION-TESTING.md) defines tiers, ownership and
evidence. Paths are relative to `osac-installer/` unless noted. Touched-area
requirements: [component guide](../../osac-installer/AGENTS.md#integration-testing).
Run `make help` to list the test targets.

## Test tiers

| Tier | Suite | Real | Faked or omitted |
|---|---|---|---|
| Unit | `make kind-runtime-test` | Makefile/runtime routing and shell behavior | Container engines, Helm, host privilege changes and downloads are command stubs |
| Unit | `make infra-ready-wait-test` | The readiness waits that end `make install-infra` fail the step naming a dependency that never becomes ready | Commands and time are mocked through a stub `kubectl`; no cluster is started |
| Contract (Helm render) | `make mce-render-test`, `make fulfillment-trust-render-test`, `make helm-networking-test` | Production chart templates and their configuration contracts | No Kubernetes API, running hooks, MCE catalog, deployed TLS or provider calls |
| Unit and Helm contract | `make mcp-keycloak-test` | The Keycloak reconciliation logic against a fake Admin API and the rendered hook wiring | No real Keycloak, token exchange, Kubernetes API or Fulfillment call |
| Contract (machine-client realms) | Realm authorization suite in Fulfillment | Both actual resolvers with fresh imports, seven positive client/import claim/permission contracts, known prerequisites/UI rejection | Existing realms are not migrated. Prerequisites/UI positive remains missing (OSAC-8052). Disposable local Keycloak and PostgreSQL; no shared cluster, deployed Fulfillment or storage provider |
| Component integration | `make test` (suite selection in `make help`) | Current images and chart wiring in Kind; `SUITE=bmf` also runs deployed BMF and OSAC controllers against captured AAP jobs | Depends on the selected suite; no real provider runs in the `SUITE=bmf` phase, and deployed automatic ExternalIP feedback remains a [follow-up gap](https://redhat.atlassian.net/browse/OSAC-7619) |

With `MCP_TEST_ENABLED=true`, the fulfillment component-integration suite
first confirms the configured exchange client exists, removes `osac-api` from
the existing local Kind realm, reruns `install-infra` with
`devFixtures.enabled=false`, asserts `osac-api` in the exchanged token's `aud`,
and performs an authenticated MCP `list_resources` call through Fulfillment.

The installer networking checks script under `scripts/` runs against the
deployed installer release and its idempotent upgrade: Kubernetes/API
configuration and admission with provider networking disabled. It does not
establish the enabled AAP path. Read the script and its registration in the
repository-root `.github/ci-tests.yml` for the current checks.

`helm upgrade --install --wait-for-jobs` waits for hook Jobs but not for
Deployments, so infra dependencies can still be starting when
`make install-osac` begins; the `infra-ready-wait-test` suite guards that
gap.

## MCE auto-import policy

`make mce-render-test` also runs `scripts/test-mce-auto-import.py`. The
command stubs check that the hook applies the policy after MCE becomes available,
then waits for the configured agent Deployment to roll out with automatic
import disabled. They also check bounded failure for an absent Deployment and
immediate failure on a read error. The hook does not require `jq`. To check the hook image, pull `quay.io/openshift/origin-cli:4.20.0`
and run `MCE_TEST_CONTAINER_IMAGE=quay.io/openshift/origin-cli:4.20.0 python3 scripts/test-mce-auto-import.py`
(Podman by default; `CONTAINER_TOOL` overrides it). Neither check proves API
merge semantics or live MCE rollout. See the
[deployment policy](../guides/installation/helm-deployment-guide.md#caas-acm-registration-policy).

## Input validation gate (OSAC-7050)

Every installation target (`install`, `install-infra`, `install-osac`,
`install-devstack`, `install-multicluster`) runs `make validate-inputs` first
(with `DRY_RUN=1`, `install` renders offline via `install-dry-run` instead):
an offline `helm template` of every applicable chart with the exact merged
values the installation would use — profile files, `EXTRA_HELM_ARGS`, and
read-only OpenShift lookups for the cluster domain and version. Invalid inputs
abort the install before any cluster mutation or readiness wait. The gate
validates static values only: prerequisites that must already exist are the
render-time preflight's concern, and resources the installer creates are
allowed to become ready. With `REMOTE_KUBECONFIG` set the gate also checks the
static `REMOTE_KUBECONFIG_SECRET_NAME`/`REMOTE_KUBECONFIG_SECRET_KEY`
identifiers before any cluster mutation, and the osac-chart render carries the
same remote kubeconfig `--set-string` arguments the installation applies, in
the same precedence order (after `EXTRA_HELM_ARGS`). It is covered by
`make input-validation-test`, which runs in `make helm-validate` and as a
step of the Helm lint CI job.

| Tier | Real | Faked or not covered |
|---|---|---|
| Unit with command stubs ([DEV] OSAC-7050) | The target graph and recipe expansion of every installation entry point, serial plus `make -j4` for `install`, against a throwaway copy of the installer; `INFRA_HELM_ARGS` parity across the OpenShift install's renders and upgrades; invalid remote-cluster identifiers aborting before any mutation; the shared remote kubeconfig argument construction and its precedence in the gate render and the upgrade; the gate running `netbox_seed_check` before the bridged render | Helm, `oc`, `kubectl` and `kind` are stubs: schema evaluation, chart rendering and the deployed install are not covered here |
| Helm contract ([DEV] OSAC-7050) | Offline `helm template` of the umbrella and infra charts with CI values; the exact schema-rejection messages (field and constraint) for the non-negative bounds and closed objects; valid boundary and default renders; the `bmaas-netbox-ci` profile's raw lookup failure and its bridged gate render with the offline token placeholder — taken when either `netbox_seed_check` sees the install's infra values deploy the `netbox-token-seed` hook or a read-only lookup finds the Secret the osac chart reads and its key, and refused when neither holds — and caller-supplied NetBox tokens (`--set` and values file) reaching the gate's render unmasked | No cluster; the gate's OpenShift values assembly (domain/version lookups) runs only in the stubbed section |

## Netris runtime overlay contract (OSAC-7131)

`scripts/test-networking-provisioning-overlay.py` covers the whole path from the
inventory setting `networking_provisioning_enabled` (osac-test-infra
`inventory/EXTRA_VARS`) to the runtime configuration. It runs the `prep-osac`
values tasks of an `osac-test-infra` checkout through Ansible with dummy lab
facts, for each input (omitted/default `true`, explicit `true`, JSON `false`),
and feeds the `netris-runtime.yaml` that run produced into the install-order
render; `install-osac` layers that file after `values/<profile>/instance.yaml`
and `values/<profile>/netris.yaml`.

| Tier | Real | Faked or not covered |
|---|---|---|
| Helm contract ([DEV] OSAC-7131) | The role's own overlay builder and YAML writer (`infra/netris/roles/prep-osac/tasks/generate-values.yml`), the inventory default, offline `helm template` of the platform chart layered in the installer's order for the `full-ci`, `bmaas-ci` and `vmaas-ci` profiles: the YAML boolean, the runtime overlay winning over the committed profile overlays, `--networking-provisioning-enabled` on both fulfillment deployments, `OSAC_PROVISIONING_ENABLED` on `osac-operator`, and `OSAC_ENABLE_NETWORKING_PROVISIONING` on BMF and its absence where the BMF subchart is off | The lab: Netris controller lookups, OCP release CLI image, SSH key, excluded ranges and profile selection are dummy values in `scripts/testdata/netris-runtime/produce-overlay.yml`. No cluster, AAP or provider call. Deployed behavior across services is [OSAC-6000](https://redhat.atlassian.net/browse/OSAC-6000) |

It needs an `osac-test-infra` checkout (`OSAC_TEST_INFRA`, or the sibling
`../osac-test-infra` from `tools/bootstrap.sh`) and `ansible-playbook` from
`ansible-core`; missing prerequisites fail the gate instead of skipping it. Run
it with `make helm-networking-test`, or alone with
`uv run --with ansible-core --project .. python scripts/test-networking-provisioning-overlay.py`.
The harness and its stand-in values are documented in
`scripts/testdata/netris-runtime/README.md`.

## Install preflight (OSAC-6561)

Preflight runs while Helm renders the chart. The unit/render/Kind tiers are
registered in `.github/ci-tests.yml` without a Makefile wrapper; read that
registration for how each tier is invoked.

Run the Kind tier only on a dedicated, disposable Kind cluster. The harness
changes cluster-scoped state and restores it only on success, and its cleanup
deletes the `osac-kafka` and `osac-infra` namespaces and the stub CRDs, even
after a setup failure. Refusing a non-Kind context does not protect an existing
Kind development cluster.

| Tier | Real | Faked or not covered |
|---|---|---|
| Harness unit | CRD readiness deadlines and fixture-error diagnostics, through the preflight harness script under `scripts/` | Commands and time are mocked; does not replace the Kind tier. Runs in the installer unit-test CI leg |
| Helm contract | Offline `helm template` of the umbrella and CSI charts, report schema validation, catalog consistency, the packaged archive | No cluster. Asserts the log policy on every hook Job, CSI hook deadlines, that an offline render never blocks, that `preflight.*` values are closed by the schema, and that `helm package` ships the catalog, schema and preflight templates |
| Component integration ([DEV] OSAC-6566) | Multiple Helm majors, a real API server, real `lookup`, release Secrets, hooks, failed-hook logs | A preflight-only chart copy (no workloads); stub CRDs, a Service with an EndpointSlice, Secrets; OpenShift-only checks run as `skipped: not OpenShift` |

The Kind harness uses a preflight-only chart with no OSAC workloads; its stub
prerequisites prove no OpenShift operators or deployed stack. Read the harness
scripts under `scripts/` for fault, upgrade, rollback and packaging assertions.

Coverage gaps:

- The OpenShift-only checks (`ocp-version`, `aap-operator-ready`,
  `aap-license-secret`) run against a real OpenShift API only in the deployed
  OpenShift lanes. Owner: [OSAC-6568](https://redhat.atlassian.net/browse/OSAC-6568).
- Resource shortage and image-pull failures are not detected before
  installation starts; they surface at `--wait` time. Later slices of
  [OSAC-6561](https://redhat.atlassian.net/browse/OSAC-6561) cover them.
- Helm 4 `--dry-run=server` (and `helm install --dry-run=server` on Helm 3)
  cannot print a report on a cluster lacking a CRD the chart renders, even in
  report mode, because Helm maps every rendered kind first. On Helm 3,
  `helm template --dry-run=server -s templates/preflight/report.yaml` works
  anywhere; on Helm 4 the failing render's JSON line is the portable channel.

Offline render checks do not establish a live exporter or Prometheus;
see the [osac-metering guide](osac-metering.md) for reader boundaries and gaps.

The ServiceMonitors shipped by the component charts the umbrella installs —
`fulfillment-service/charts/service`, `osac-operator/charts/operator` and
`bare-metal-fulfillment-operator/charts/operator` — are covered only by
`scripts/test-input-validation.sh`, which the Helm lint workflow runs. It
renders each monitor through the umbrella with the ServiceMonitor CRD present
and asserts the scrape interval's value and quoting, because the CRD types
`interval` as a string: a bare `0` is rejected at apply time while
`helm template` accepts it, so an exit-status check cannot see the fault. The
same reason covers the null case, where the field has to be omitted rather
than rendered as a YAML null, and where the schema cannot help — Helm drops a
nulled key while coalescing and `interval` is not required. The schema side
rejects fractional, empty and Go-only-unit intervals. 21 cases, seven per
chart.

Nothing asserts those monitors' structure — selectors, endpoint TLS or the
`.Capabilities.APIVersions.Has` guards. The helm-unit leg's offline render
checks are scoped to the preflight engine and report, so they do not exercise
component subchart output. See each component's testing guide. Scrape
coverage on a deployed cluster with user-workload monitoring is tracked by
[OSAC-6132](https://redhat.atlassian.net/browse/OSAC-6132).

## OSAC-5343 deployed enablement coverage

The release E2E path adds trust assertions to existing `tests/e2e/` journeys
(see the [tests/e2e guide](e2e.md) for prerequisites). The release E2E
environment must set `global.fulfillmentTrust.enabled=true` (standard dev and
CI profiles keep it disabled) and `OSAC_FULFILLMENT_TRUST_E2E=true` only for
the release suite, after the compatible admission image and tenant CSI trust
chart are deployed and trust identities exist. Real Fulfillment, operator,
tenant Kubernetes API, CSI and (where enabled) Kafka/metering services; no
protocol test doubles. The harness may read the hosted-cluster kubeconfig to
inspect target state; the automatic trust path never sends it to an AAP job.

Journeys, E2E owned by [OSAC-5547](https://redhat.atlassian.net/browse/OSAC-5547)
unless noted:

- CaaS trust and metering: new ClusterOrder, real tenant ConfigMap, verified
  management clients, event delivery.
- Tenant CSI rollout: real tenant CSI Deployment and storage provisioning.
- VMaaS and BMaaS feedback: deployed resource lifecycle, verified operator
  connection.
- Installer hooks and AAP publishing: deployed Helm post-install hooks,
  successful AAP template publish.
- Dev-full UI Gateway reachability (local dev-full): browser-reachable
  `osac-ui` Deployment through the shared Gateway; check script in
  `osac-installer/scripts/`.
- Overlapping-root rotation (release gate): selected target hashes and CSI
  rollouts, operator and metering verified-client metrics, leaf trust under
  the expected root before advancing rotation.

The rotation gate is read-only; the operator or administrator changes the
Bundle sources and serving leaf between runs (see the rotation-gate suite
fixtures for the required environment variables). A passing overlap run
permits the leaf switch; a passing post-switch run permits old-root removal;
the final run verifies convergence after removal. The suite needs a published
tenant admission image, a compatible tenant CSI chart, trust identities,
fulfillment trust enabled and a working external provider. Until that
environment exists, collection is execution readiness only, not a passed E2E
boundary. Deployment and execution are owned by
[OSAC-5547](https://redhat.atlassian.net/browse/OSAC-5547).
