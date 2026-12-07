# bare-metal-fulfillment-operator

[Shared testing policy](../INTEGRATION-TESTING.md) defines tiers and evidence;
inspect test source for individual cases. Paths are relative to
`bare-metal-fulfillment-operator/`; touched-area requirements are in the
[guide](../../bare-metal-fulfillment-operator/AGENTS.md#integration-testing).

Discover targets with `make help`; `make test` and `make integration-tests` are
the public entry points. The CI job runs the installer's Kind target with the BMF
suite (repository-root `make -C osac-installer help`, `.github/workflows/`).

## Test tiers

| Tier | Suite | Real | Faked or omitted |
|---|---|---|---|
| Unit | Co-located Go unit tests | Allocation, lifecycle, client and provider logic in isolation | Kubernetes and provider APIs mocked. |
| Envtest | `internal/controller/` | Kubernetes API, etcd, OSAC and static Metal3 CRDs | Metal3 controller, Ironic/BMC, hardware and some provider clients faked. |
| Component integration | Deployed `test/integration/` | Deployed operator, CRDs, API, pool/instance flows, status | Static `BareMetalHost` state and simulated transitions; no real Metal3 operator, Ironic, BMC or hardware. |
| Component integration (CI) | Installer Kind target, `SUITE=bmf` | BMF-only suite, then deployed BMF and OSAC controllers against a capture-only AAP service | Static Metal3 state and Fabric outcomes; no real Metal3, Fabric, Ironic, BMC or hardware. Deployed automatic ExternalIP feedback remains a gap under [OSAC-7619](https://redhat.atlassian.net/browse/OSAC-7619). |
| Contract | None dedicated | No real provider boundary | Static Metal3 CRDs, patched status and simulated transitions do not exercise a real contract; follow [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) for qualifying coverage. |
| E2E | Cross-component suites | Fulfillment-to-operator journeys where available | Real hardware and providers remain environment-dependent. |

The chart ships a ServiceMonitor for the controller-runtime secure metrics
endpoint. The only automated coverage is the installer's input-validation
gate (`osac-installer/scripts/test-input-validation.sh`, run by the Helm lint
workflow), which renders it through the umbrella chart with the ServiceMonitor
CRD present and asserts the scrape interval's value, quoting and omission. Its
HTTPS scheme, scraper ServiceAccount token, TLS config, selector agreement and
the `.Capabilities.APIVersions.Has` guard that keeps a cluster without the
Prometheus operator CRDs installable are all unasserted. Verify by hand when
changing the metrics Service's labels or ports, the ServiceMonitor, or
`serviceMonitor.*` values. Scrape coverage on a deployed cluster with
user-workload monitoring is tracked by
[OSAC-6132](https://redhat.atlassian.net/browse/OSAC-6132).

## Coverage notes

Cover success, no-match and provider-error paths for inventory, selection,
validation and client logic; drive reconciliation, finalizers, allocation and
status through public reconciler behavior and CRD fixtures. Envtest alone does
not prove the deployed path, and static CRDs or HTTP doubles do not satisfy
Metal3/Ironic/BMC/power/hardware boundaries. Keep generated and Helm CRDs
synchronized.

## Selected-port MAC and DHCP discovery

The installer Kind target enables BMF networking for the deployed controller
test. It reads a logical-port MAC from the fake BareMetalHost annotation,
checks that BMF persists the normalized MAC and creates a tenant
NetworkAttachment, and exercises the BareMetalInstance status MAC pattern
through the installed CRD. The test then patches accepted NetworkAttachment
readiness, DHCP lease, and fake Metal3 power state to verify BMF mirrors the
lease and query-job status. This covers the deployed BMF/API wiring; it does not
run the Fabric Manager or AAP DHCP task, and it does not cover reusing a legacy
NetworkAttachment. Unit and Envtest cases cover selection, reuse, diagnostics,
and lease handling in isolation. The same test deletes the instance with a
simulated network-controller finalizer,
checks that BMF powers off the fake host and retains its assignment until cleanup,
then checks that BMF returns the host to inventory. This test covers this
change's BMI deletion path. It does not exercise the real network controller,
Fabric Manager, or provider power behavior, which remains under
[OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843).

## Networking cleanup ownership (NET-CLEAN-08)

The deployed `test/integration/` suite exercises the installed BMF manager and
Kubernetes persistence. Metal3 status and OSAC cleanup completion are simulated;
it does not exercise a real provider or the OSAC operator's cleanup. Run it via
the installer's Kind target with the BMF suite on its own cluster and ports
([Multi-branch test isolation](../MULTI-BRANCH-ISOLATION.md)).

## Coverage gaps

The Kind suite stops at static Metal3 resources and simulated provider status.
Changes to the real Metal3/Ironic/BMC/provider boundary must add qualifying
coverage under [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843) or its
contract-test follow-up; extending the static-fixture suite alone is insufficient.

BMaaS handoff and cleanup coverage is tracked by [OSAC-7619](https://redhat.atlassian.net/browse/OSAC-7619).
