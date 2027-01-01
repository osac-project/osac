# osac-operator

[Shared testing policy](../INTEGRATION-TESTING.md) defines tiers, ownership and
evidence; inspect test source for individual cases. Commands and paths are
relative to `osac-operator/` unless marked as repository-root commands.
Touched-area requirements:
[component guide](../../osac-operator/AGENTS.md#integration-testing).

Discover targets with `make help`: `make test` (Unit, Envtest, Contract) and
`make integration-tests` (pre-existing Kind cluster) are the public entry points.
The CI job runs the installer's Kind target with the operator suite
(repository-root `make -C osac-installer help`, `.github/workflows/`).

## Test tiers

| Tier | Suite | Real | Faked or omitted |
|---|---|---|---|
| Unit | Co-located Go unit tests | Helpers, validation, state logic | External APIs/providers mocked. |
| Envtest | `internal/controller/` | API, etcd, CRDs, in-process reconcile | Provider/fulfillment responses and external progression test-controlled; not a deployed worker. |
| Component integration | Deployed `test/integration/` | Installed operator, API, CRDs, console proxy, networking, worker RBAC, startup without LVMS/TopoLVM | No AAP/provider/infra; some tests remove finalizers to bypass provider boundaries. |
| Component integration (CI) | Installer Kind target, operator suite | Thin Kind install, Fulfillment client disabled | Same provider limits; installation settings need separate deployed coverage. |
| Component integration ([DEV] [OSAC-6685](https://redhat.atlassian.net/browse/OSAC-6685)) | Installer Kind target, compute-storage suite | Real Fulfillment APIs/PostgreSQL, installed storage and ComputeInstance controllers, and target StorageClass lookup | AAP is a recording double; tenant compute readiness is supplied by the fixture. No provider or VM execution; see the [fulfillment-service guide](fulfillment-service.md#computeinstance-disk-handoff-osac-6685) for the boundary. |
| Component integration ([DEV] [OSAC-7603](https://redhat.atlassian.net/browse/OSAC-7603)) | Installer Kind target, `SUITE=bmf` | Installed BMF and OSAC controllers, Kubernetes persistence, and a test-controlled AAP recorder for BMaaS handoff, DHCP discovery, and cleanup | BareMetalHost/power and Fabric outcomes are simulated; no real Metal3, Fabric, Ironic, BMC, hardware, or Fulfillment ExternalIP API. Deployed automatic ExternalIP feedback remains a gap under [OSAC-7619](https://redhat.atlassian.net/browse/OSAC-7619). |
| Contract | `test/contract/` | Helm RBAC templates vs permission contract | No deployed operator/provider. |
| E2E | `../tests/e2e/` | Cross-component fulfillment journeys | Environment/provider-dependent. |

## VM create/delete simulation

From `osac-operator/`, select the `computeinstance-dst` Ginkgo label to run
the lifecycle, scheduler, and persistence specs without Envtest. Verbose Go and Ginkgo
output includes the event trace.

```bash
go test ./internal/controller -run '^TestControllers$' -count=1 -v \
  -args -ginkgo.label-filter=computeinstance-dst -ginkgo.fail-on-empty -ginkgo.v \
  -dst-seed=17 -dst-revision="$(git rev-parse HEAD)"
```

For a single lifecycle scenario, add
`-ginkgo.focus='ComputeInstance DST create-delete$'` or
`-ginkgo.focus='ComputeInstance DST delete-before-launch$'`.
Use the recorded seed and revision and restore the same source, including
any local edits.

These unit tests drive the production ComputeInstance reconciler and AAP
task engine with virtual time. Kubernetes persistence, AAP jobs, and KubeVirt
progression are simulated. The baseline uses a ready tenant and disabled
provider networking. It requires no Envtest assets, running services, or
credentials. Envtest and deployed lifecycle suites cover their own boundaries.

### Persistence failures

The simulation injects a rejection before commit, a competing resource
version, and response loss after commit. It also drives a temporary
authoritative cleanup read failure while the target cache lags. The
scenarios check that retries recover the persisted job ID and that the
ComputeInstance finalizer remains while owned resources are present.

Run the matching real Kubernetes API and etcd checks in the existing
controller Envtest suite. Set `KUBEBUILDER_ASSETS` to the Envtest assets
prepared by `make test`, then run from `osac-operator/`:

```bash
go test ./internal/controller -run '^TestControllers$' -count=1 \
  -args -ginkgo.label-filter=computeinstance-persistence-fidelity -ginkgo.fail-on-empty
```

| Modeled behavior | Envtest evidence |
|---|---|
| Resource versions and separate status and metadata writes | A successful status write advances the version and preserves annotations. Stale status and metadata writes conflict. A metadata write preserves status. |
| Deletion timestamps, finalizers, and object identity | The API retains a terminating object with its UID and finalizer, then removes it after finalizer release. Writes from the old version cannot mutate its replacement. |
| Authoritative cleanup reads | Real API reads cover VM and VMI names and labels on owned Pods, Secrets, and DataVolumes. API observations govern cleanup while the target cache is controlled by the test. |

The modeled store guards against a fake resource-version collision across
replacements. Envtest checks stale versions from actual replacements.
The simulation injects response loss and cache lag in its adapters. Envtest
does not simulate transport failure or establish cache propagation timing.
A separate Envtest control plane serves a minimal DataVolume CRD to check
namespace and label filtering when the CDI API is present. The shared
control plane checks cleanup with the CDI API absent. These checks cover
Kubernetes API persistence and selection. CDI reconciliation, storage
provisioning, AAP, and guest progression remain outside their scope.

### Uncertain provider jobs and restarts

The standalone label also runs the deletion and restart schedules. Add
`-ginkgo.focus='ComputeInstance DST uncertain jobs and restarts'` to the
same command to replay just these schedules. The test names identify the
provider-call, reconcile, or persisted-state checkpoint under test.

The production reconciler and task engine are reconstructed from fresh
in-memory state at restart. The simulated Kubernetes store, accepted AAP
operations, and provider resources survive. The provider model separates
accepted launches from visible jobs and accepted cancellations from
terminal completion. In the immediate-cancellation model, cancellation stops
queued success transitions and resource creation. The late-provision model
keeps cancellation acknowledgement separate from eventual completion.
Its operation ledger tracks whether any accepted
launch can still create resources, including jobs temporarily hidden
from the controller. The tests also verify that a failed deprovision
job retries without changing resource ownership.

The delayed discovery case becomes visible within the production job
discovery timeout. These scenarios exercise the operator against a
deterministic AAP model. Live AAP cancellation, visibility, and retry
behavior require separate provider evidence.

### Ownership and oracle checks

Use `-ginkgo.focus='ComputeInstance DST ownership checks'` with the
standalone label to replay the replacement and oracle self-checks. The
production reconciler processes a delayed reconcile key and a stale
terminating snapshot after a VM is recreated with a new API ID and UID.

The simulated provider repeats cleanup from the old request using its
saved resource UIDs. Its UID check is a model assumption. The tests
verify that the replacement remains unchanged during that replay and
that the oracle detects a stale effect if it bypasses the UID check.
The harness compares other-tenant sentinel resources after each
scheduled event.

Separate records of accepted jobs and resource creation let the oracle
detect missing provider accounting. The self-checks also demonstrate that
the oracle rejects early finalizer removal with live resources or an
accepted job that can still create them. These are controlled simulation
checks. Live AAP ownership, tenant authorization, and guest isolation
require separate evidence.

### Run the seed corpus and replay a failure

Run from `osac-operator/` with the Go toolchain and Git. Add
`-dst-corpus` to run the fixed schedules with all 100 checked-in seeds
(1 through 100). This option uses the whole seed list. The normal
`make test` run uses a single seed.

```bash
/usr/bin/time -p go test ./internal/controller -run '^TestControllers$' -count=1 -v \
  -args -ginkgo.label-filter=computeinstance-dst -ginkgo.fail-on-empty -ginkgo.v \
  -dst-corpus -dst-revision="$(git rev-parse HEAD)"
```

The corpus replays each schedule and seed twice and compares the
normalized outcome and virtual-time trace. The trial run selected
44 specs, including 42 seeded scenarios (8,400 executions) and two
fixed persistence-model checks. It took 28.6 seconds in Ginkgo and
36.9 seconds wall time including Go invocation on the development host.
Wall time is reported outside the compared traces.

To reproduce a saved failure, restore its source revision and any local
edits. Copy the seed from the trace and select the scenario by its Ginkgo
spec description. For example:

```bash
go test ./internal/controller -run '^TestControllers$' -count=1 -v \
  -args -ginkgo.label-filter=computeinstance-dst -ginkgo.fail-on-empty -ginkgo.v \
  -ginkgo.focus='recovers a hidden accepted job' \
  -dst-seed=17 -dst-revision="$(git rev-parse HEAD)"
```

The trace records the scenario, seed, revision, simulator settings,
resource and job identities, and event order. Fault schedules are defined
by the selected spec at that revision. After the scenario stops injecting
faults, the same scheduler delivers pending work in virtual-time order.
The seed selects among equal-time events. Each simulation allows 2,000
events and one hour of virtual time across all drain calls. A run with
work remaining after reaching a bound fails. The diagnostic includes
outstanding events, faults, resources, and create-capable jobs.

Keep a failing seed and trace with a separate bug investigation. The passing
corpus covers its modeled schedules and does not establish safety for arbitrary
provider visibility delays or provide live AAP, KubeVirt, or Fulfillment evidence.

## Coverage boundaries

The standard Kind operator install disables provider networking and Fulfillment.
It exercises CRDs, admission, RBAC and controller wiring. The manager
registration phase enables networking to inspect registrations.

The installer's Kind operator suite (`SUITE=operator`) also runs two VAST NFS
TLS checks.

- The [Service transport test](../../osac-operator/test/integration/vendor_csi_tls_test.go)
  uses real HAProxy and VAST CSI to verify TLS with a CSI Identity request,
  reject TLS 1.2 and plaintext, and check serving certificate reload.
- The [installed operator test](../../osac-operator/test/integration/vendor_csi_operator_test.go)
  uses the operator chart's projected CA, synthetic Fulfillment responses and
  a direct TLS connection to a recording CSI server. It checks that create
  and delete wait for trust and resume after the CA is available.

Real-array provisioning is tracked in [OSAC-7842](https://redhat.atlassian.net/browse/OSAC-7842).

ComputeInstance Envtest coverage feeds a retryable missing-namespace error from
an in-memory AAP to the controller, then checks backoff and the next attempt.
It does not run the Ansible job or a deployed AAP server.

The networking suite and task engine use an in-memory AAP; shared wire goldens
under `../tests/contract/network-task/` bind covered producer inputs and result
parsers at Unit/Envtest tier, not the deployed AAP boundary. Physical
NetworkAttachment apply, delete and query_dhcp_lease inputs are bound with the
same fixtures as osac-aap; the DHCP lease result is parsed against the input
MAC and Subnet IPAM. NetworkAttachment overlay delete/detach, other
delete/detach tasks, SecurityGroup and FabricDomain shapes remain unbound.

NetworkAttachments of a VM's secondary interfaces are covered at Envtest tier with
a fixture NetworkAttachmentDefinition; the flow on a deployed operator, and
accepting a definition that OVN-Kubernetes created, are unresolved, with no
follow-up task yet
([OSAC-9005](https://redhat.atlassian.net/browse/OSAC-9005)).

Physical NetworkAttachment tasks run one at a time per Fabric Manager. Unit
tests cover the Lease (a restart, an abandoned Lease, a stalled holder),
Envtest the controller and two engines that contend for the Lease through the
real API server, and the Kind `SUITE=bmf` phase two applies with an operator
restart while a job runs. AAP and Fabric outcomes are simulated in all of them.
Unresolved: deletes on the deployed operator, two leader-electing replicas (no
follow-up yet), and concurrent port moves on a live Fabric Manager
([OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843),
[OSAC-7604](https://redhat.atlassian.net/browse/OSAC-7604)).

ExternalIP Envtest specs verify that allocation sends the stable Fulfillment API
ID separately from Kubernetes `metadata.uid`, and that a failed release retains
the address and finalizer until a retry succeeds. They use the in-memory AAP;
real provider behavior remains E2E coverage under
[OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843).

Local TLS/OIDC endpoints prove client handling, not deployed cross-cluster trust
or credentials
([OSAC-5939](https://redhat.atlassian.net/browse/OSAC-5939)); LVMS Envtest uses
a minimal TopoLVM CRD and fixture status, so real device provisioning and CSI
mounting remain E2E
([OSAC-3711](https://redhat.atlassian.net/browse/OSAC-3711)). Remote StorageClass coverage needs dual Envtest plus a second Kind cluster.
Remote Tenant namespace lifecycle ([OSAC-7297](https://redhat.atlassian.net/browse/OSAC-7297))
uses the same two-cluster Kind suite to verify that the operator marks new
namespaces with the Tenant UID, repairs removed or changed association labels
through the namespace watch, and leaves a same-name namespace with a different
owner untouched. It checks
that deletion waits for the owned remote namespace and that this fixture creates
no management-cluster namespace. It does not run AAP or create a VM.

ClusterOrder upgrade dispatch, observation, and deadline coverage
([DEV] OSAC-6265, OSAC-7232) uses Envtest for dispatch and feedback against the
real API, etcd, and CRDs with controlled AAP/HyperShift inputs; the deployed
Kind suite covers installed CRD/status handling and manager timeout variables.
Fulfillment persistence and the AAP workflow are not exercised.

Subnet compute eligibility is covered at Unit and Envtest tier, in the
Fulfillment servers suite (see the
[fulfillment-service guide](fulfillment-service.md)), and by the
`cudn_evpn` component-integration target in osac-aap (see the
[osac-aap guide](osac-aap.md)). These checks do not establish live OVN
readiness or packet continuity; deployed provider coverage remains
[OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843).

### ComputeInstance retry-status projection

Controller Envtest checks durable failure projection across real status-write
conflicts and restart, using in-memory AAP and a Fulfillment client double.
The combined Kind suite checks public feedback against deployed Fulfillment
and PostgreSQL with an AAP recorder and fixture-controlled VM state. See the
[suite boundary and commands](fulfillment-service.md#computeinstance-retry-status-projection)
for prerequisites, timing bounds and the real-AAP follow-up.

## Bare-metal worker coverage ([DEV])

Worker specs use the `baremetalworker` label in the `internal/controller/`
Envtest suite; there is no separate acceptance suite or external framework.
Fulfillment/ignition doubles and CR fixtures are private to that binary and
supply only the evidence the worker reads. Keep the minimal
InfraEnv/ClusterDeployment and Agent/NodePool test CRDs. No fixture runs Assisted
Service, CAP-Agent, HyperShift, BMF, AAP or hardware provisioning. Run
`make test`; see the component AGENTS.md.

## R03 unified worker cleanup implementation checkpoint

Worker cleanup exercises real Kubernetes persistence and UID preconditions with
test-controlled Fulfillment and external Agent progression. It does not prove
real provider deletion or owner-driven CAP-Agent detachment. Reservation
cancellation requires the generated CRD and draining older worker controllers;
mixed-version controllers that ignore create state are unsafe. A persisted Create
intent without a provider outcome remains ambiguous and can block deletion.

## Networking cleanup lifecycle coverage (NET-CLEAN-07)

The deployed Kind cases exercise OSAC-owned networking cleanup and restart
recovery through the real Kubernetes API; test finalizers and persisted launch
claims hold cleanup at checkpoints, and no AAP or real provider runs. Inspect the
deployed suite's fixtures.

Run this leg through the installer's Kind target with the operator suite
(repository-root `make -C osac-installer help`), on a dedicated cluster with environment configs
kept out of the repository; see
[Multi-branch test isolation](../MULTI-BRANCH-ISOLATION.md). Run NET-CLEAN-08 in
a separate cluster with its own ports when both suites run in parallel. Deployed
QE coverage is [OSAC-5750](https://redhat.atlassian.net/browse/OSAC-5750); real
provider cleanup is [OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843).

## Coverage gaps and ownership

Real private-API fixture validation, fulfillment-generated tenant-owned
ClusterOrders, Postgres scoped-name uniqueness and lost-ack recovery, actual
fulfillment deletion/name reuse, backend outage/authorization, deployed metrics
HTTP and manager Agent-watch delivery need **[DEV] Contract or component
integration** coverage under
[OSAC-4843](https://redhat.atlassian.net/browse/OSAC-4843). Neither the fixture
uniqueness model nor installed RBAC asserts those; the Kind suite has no worker
contract fixture. Do not count Unit/Envtest, compile checks or chart renders as
substitutes. Optional same-UID Agent binding-change Delete resourceVersion
coverage (R03-E6) remains proposed, not a completion gate. No owner or Jira
follow-up is identified, so this gap remains unresolved.

Real Assisted Service artifacts/selectors/binding, AAP/HyperShift/CAP-Agent,
provider/drain and hardware create/scale/delete journeys remain **[QE] E2E**
under the same follow-up. Production archived-Cluster ownership lookup needs an
approved fix and a dedicated owner/ticket (unresolved). Bound-worker cleanup
waits for owner-driven detachment; no Machine/CAP-Agent hooks or NodePool
replicas are manipulated to force cleanup. No new environment is required for
local status-projection or cleanup-policy changes.

BMaaS controller and automatic ExternalIPAttachment coverage is tracked by [OSAC-7619](https://redhat.atlassian.net/browse/OSAC-7619).
