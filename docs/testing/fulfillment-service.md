# fulfillment-service

[Shared testing policy](../INTEGRATION-TESTING.md) defines tiers, ownership and
evidence. Inspect test source for individual cases. Paths are relative to
`fulfillment-service/` unless marked as repository-root paths.

Touched-area requirements: [component guide](../../fulfillment-service/AGENTS.md#integration-tests).

## Test tiers

| Tier | Suite (by directory/role) | Exercises for real | Faked or omitted |
|---|---|---|---|
| Unit | Go suites under `internal/` | Local logic and controlled-client reconcilers | External clients are doubles where the suite declares them; some packages also start PostgreSQL. |
| Component integration (server/database) | `internal/servers` | In-process servers and a real PostgreSQL testcontainer | Not a deployed service; tenancy, attribution, and external clients may be doubles. |
| Contract (shipped machine identities) | `it/realmauth` | Seven real Keycloak client/import contracts from fresh imports, exact claims, generated public/private RPCs and v1 reflection through production JWT verification and PostgreSQL role permissions from shipped migrations | Existing realms are not migrated. Prerequisites/UI positive remains missing (OSAC-8052), with real rejection evidence. Empty resource handlers; no resource persistence, tenant filtering, Kubernetes or storage provisioning. |
| Component integration (deployed) | The deployed `it/` suite, run through the installer integration target with the fulfillment suite selected | Deployed Fulfillment Service, PostgreSQL, authenticated APIs, Kubernetes, and the CLI from this checkout | Provider networking is disabled. Only the `networking-operator` and `compute-storage` phases deploy the current operator; other cases do not establish operator/provider behavior. |
| Component integration (identity) ([DEV] [OSAC-6553](https://redhat.atlassian.net/browse/OSAC-6553), [OSAC-6554](https://redhat.atlassian.net/browse/OSAC-6554), [OSAC-6555](https://redhat.atlassian.net/browse/OSAC-6555), [OSAC-6556](https://redhat.atlassian.net/browse/OSAC-6556)) | Service-account, RoleBinding, and service-account CLI suites in `it/`, via the deployed target above | Fulfillment, PostgreSQL, Keycloak, and the configured runtime identities | Failure-injection cases run the service and reconciler in process against PostgreSQL and Keycloak; they do not exercise the deployed controller loop, and external provider provisioning is out of scope. |
| E2E | `../tests/e2e/` | Deployed cross-component user journeys | Requires the corresponding operators, AAP, and providers. |

For commands, see the
[component guide](../../fulfillment-service/AGENTS.md#integration-tests) and
run `make -C osac-installer help` from the repository root for the installer targets that drive the
deployed suite.

## ComputeInstance disk handoff (OSAC-6685)

The `compute-storage` component-integration phase runs through the installer
integration target with real Fulfillment APIs, PostgreSQL, the installed
storage and ComputeInstance controllers, and Kind StorageClass lookup. AAP is
a recording double; no provider, CSI, or VM execution. The operator-side
boundary is in the [osac-operator guide](osac-operator.md); deployed disk
identity E2E is [OSAC-6614](https://redhat.atlassian.net/browse/OSAC-6614).

The capture-only AAP recorder is written in Go. Run its protocol and race tests
from `fulfillment-service/` with
`go test -race ./it/testdata/computestorageaap`. The deployed suite builds it
for the scheduled node and stages it in an unprivileged test Pod.

### ComputeInstance retry-status projection

The combined `compute-storage` suite uses the Go AAP HTTP recorder to report a
retryable failure, hold the next job running, and then complete it.
Public Get assertions cover `RetryScheduled`, `RetryRunning`, failure retention
with the original timestamp, and explicit removal after success. The fixture
then writes VM status to exercise `ProvisioningStorage` and
`InfrastructureReady`; it does not run a VM, CSI or an AAP provisioning job.
Kind's existing infrastructure setup installs permissive VirtualMachine and
VirtualMachineInstance fixture CRDs. These schemas and fixture writes do not
establish real KubeVirt admission, controller behavior or automatic VM/storage
progression.

Run from the repository root against an explicitly selected disposable Kind
environment, with the current local images and manifests available:

```bash
make -C osac-installer test PLATFORM=kind PROFILE=dev NS=osac SUITE=compute-storage
```

The test polls public status once per second with a 60-second observation
bound for each controllable transition. Retry launch has a separate five-minute
bound to include the unchanged two-minute initial engine backoff. Jobs and
VM/storage phases remain under fixture control until their public assertions
pass. These are test bounds, not a production status-convergence SLA. Follow
[multi-branch isolation](../MULTI-BRANCH-ISOLATION.md) before concurrent runs.

Controller Envtest covers real Kubernetes write conflicts and checkpoint
recovery with in-memory AAP and a Fulfillment client double. The deployed
Fulfillment-only authorization case in
`fulfillment-service/it/it_compute_instance_update_test.go` checks authorized
Get/List, cross-tenant hiding and output-only failure ownership. Run that
boundary with `SUITE=fulfillment`. Real AAP/KubeVirt lifecycle verification
remains [OSAC-7812](https://redhat.atlassian.net/browse/OSAC-7812).

## Selecting coverage

- CLI/API-only contracts belong in `it/`; complete provisioning journeys across
  operators and providers belong in E2E. Use the suite setup and skip
  conditions to identify the actual boundary.
- Tests gated on provider networking skip in the standard fulfillment target;
  their presence is not evidence for the enabled-provider path.
- ExternalIPPool tenant placement: a pool created without a tenant is stored
  as shared, any other tenant is rejected without persisting, a shared pool
  cannot move into a tenant, and a pool stored in a tenant before this rule
  keeps it and still takes status updates. Unit specs use real PostgreSQL with
  mocked tenancy; the deployed private-API rejection does not depend on
  provider networking.
- ExternalIP finalizer retry signaling ([DEV] OSAC-5977): controller unit
  suites cover retry after a transient signal failure and stopping on `NotFound`,
  and verify deletion with provider cleanup pending schedules another signal
  while the Kubernetes finalizer remains. They use mocked gRPC clients; deployed
  provider cleanup stays covered by the OSAC-6307 operator contract tests and
  the OSAC-4843 E2E follow-up.
- Fixture-written readiness conditions prove status projection, not automatic
  watch delivery or the upstream controller's calculation of readiness.
- The networking fixture uses distinct Hub entries/namespaces on one cluster;
  it does not establish isolation between separate Kubernetes clusters.
- The MCP protocol suites in `it/` use the real MCP SDK against deployed
  Fulfillment and PostgreSQL; the network provider is omitted, so that
  coverage does not imply a provisioned VM or provider execution. Read the
  fixtures before extending those cases.
- MCP normalized outcomes ([OSAC-5844](https://redhat.atlassian.net/browse/OSAC-5844))
  are covered by unit table tests for every registered family and by a
  deployed integration test that reads the same Project outcome from an
  in-process MCP server and a separately started MCP process with fresh client
  sessions.
- MCP write safety ([OSAC-5851](https://redhat.atlassian.net/browse/OSAC-5851))
  uses typed client failure injection, a pass-through token exchanger, deployed
  Fulfillment, and PostgreSQL. Its unit suite also uses the generated public
  gRPC client and an in-process server to cover a successful Create whose
  response exceeds the client receive limit. Broader transport faults and
  host-driven stop behavior remain with
  [OSAC-5852](https://redhat.atlassian.net/browse/OSAC-5852). Provider
  provisioning is out of scope.
- MCP write diagnostics
  ([OSAC-5881](https://redhat.atlassian.net/browse/OSAC-5881)) cover per-call
  token exchange, success and error request IDs, immediate gRPC results, and
  the exact sanitized diagnostic key set through `NewHandler` and the MCP SDK.
  `it/it_mcp_write_diagnostics_test.go` adds the deployed Fulfillment and
  PostgreSQL boundary for create, update, delete, cross-tenant rejection, an
  early failure without a resource ID, and create-only creator behavior.
  Provider correlation belongs to [QE] [OSAC-5882](https://redhat.atlassian.net/browse/OSAC-5882).
- MCP network exposure ([DEV] [OSAC-5854](https://redhat.atlassian.net/browse/OSAC-5854)):
  `internal/cmd/service/start/mcpserver` covers typed exposure inputs,
  caller-token forwarding, public-client dispatch, result mapping, and safe
  dependency and authorization errors. `it/it_mcp_networking_test.go` covers
  exposure authorization, no persistence on rejection, and the MCP-to-public
  Fulfillment API path with PostgreSQL. Its ExternalIP and NATGateway
  lifecycle case requires provider networking and is skipped by the standard
  `SUITE=fulfillment` deployment, which disables that feature; this run does
  not establish provider lifecycle coverage. Its ExternalIPAttachment request
  uses missing dependencies and verifies rejection without persistence. Real
  address reachability and NAT behavior belong to
  [QE] [OSAC-5856](https://redhat.atlassian.net/browse/OSAC-5856).
- MCP network replacement is covered only at the DEV boundary in
  [OSAC-5855](https://redhat.atlassian.net/browse/OSAC-5855); provider-backed
  replacement and cleanup remain QE coverage in
  [OSAC-5856](https://redhat.atlassian.net/browse/OSAC-5856).
- VM power and restart coverage
  ([OSAC-5850](https://redhat.atlassian.net/browse/OSAC-5850)) uses
  `it_mcp_server_test.go` through the deployed Fulfillment and PostgreSQL
  boundary, including persisted run-strategy and restart-trigger state,
  an explicit optimistic-version-conflict assertion for
  `update_compute_instance`, conflict retries for the power and restart tools,
  and cross-tenant rejection. The network provider is omitted, so these cases
  do not prove VM execution; deployed lifecycle behavior belongs to
  [OSAC-5852](https://redhat.atlassian.net/browse/OSAC-5852).
- FabricDomain setup and focused execution are documented in
  [the suite README](../../fulfillment-service/it/README.fabric-domain.md).
- Deployed service-account journeys, secret rotation included, are the
  [OSAC-6557](https://redhat.atlassian.net/browse/OSAC-6557) [QE] regression
  suite in `tests/e2e/` (see the [tests/e2e guide](e2e.md)). The UI
  walkthrough remains with the separately owned UI implementation.
- Omitted network-attachment defaulting
  ([OSAC-6480](https://redhat.atlassian.net/browse/OSAC-6480), DEV) is
  covered by deployed public-API cases and unit coverage in the servers
  suites; provider provisioning remains E2E coverage.
- Default networking rejection
  ([OSAC-6601](https://redhat.atlassian.net/browse/OSAC-6601),
  [OSAC-7044](https://redhat.atlassian.net/browse/OSAC-7044), DEV): creates
  with a missing or not-ready tenant default are rejected in the private
  servers suite and the deployed public Create; provider provisioning remains
  E2E coverage.
- Quota tables and APIs ([DEV] [OSAC-7613](https://redhat.atlassian.net/browse/OSAC-7613)):
  the five quota tables are covered by
  `internal/database/migrations/154_create_quota_tables_test.go` (per-scope
  dimension uniqueness including pending deletion, identity and ownership
  immutability, tenant and project foreign keys, the one-pending-request rule,
  the changes-table audit of limit changes, the outbox's tenant and project
  references, and the active companions); the concurrent link indexes the
  usage counter nets against, the volumes name-pattern index and the
  bare-metal instances cluster-link index (migrations 155 and 156), by their
  own migration tests; the
  quota limit, default limit, threshold, limit request and usage services by
  `internal/servers/quota_servers_test.go` against real PostgreSQL; and the
  registry-driven usage counter by `internal/quotausage/counter_test.go`
  against real resource rows, including the larger-of rule for a mid-resize
  VM, created resources counting in their own kind with the parent adding
  only the excess, one parent row's reserved-but-uncreated room read per
  row, counting until archive rather than delete, children in failed states
  still counting, and a stored reference resolving its type by the scope it
  carries, so a same-name type of another scope can't replace it. The
  tenant and project reconcilers'
  quota-row cleanup, and the outbox rows the tenants and projects servers
  remove with an accepted delete, are covered by the controllers suites and
  `internal/servers`. Tenancy and attribution are suite
  doubles; the reviewed reader grant of `QuotaUsage/Get` is asserted in
  `internal/auth`, and the role grants are exercised through the server
  specs' visibility doubles, which check the servers enforce each role's
  visibility. `it/it_quota_apis_test.go` covers the deployed REST journeys: a
  tenant override, a project limit and the usage report round-trip through the
  gateway, a checked request prices an id-only tier reference, and the
  Approve path under a deployed Cloud Provider Admin identity saves the
  request and writes the tenant's override while the tenant identity is
  denied. No CLI journey covers the quota APIs.
- Quota enforcement in the request path
  ([DEV] [OSAC-7614](https://redhat.atlassian.net/browse/OSAC-7614)):
  these specs run with enforcement enabled; the CI profiles and the integration suite opt in.
  `internal/servers/quota_enforcement_test.go` covers the generic server's check against real
  PostgreSQL: a create or update over a
  project, ancestor-project or tenant limit fails with `FAILED_PRECONDITION`,
  ErrorInfo reason `QUOTA_EXCEEDED` and a `QuotaFailure` detail naming the
  scope, dimension, limit, usage, added amount and the field paths that add
  it, and writes nothing; limit resolution as the tightest of the project's
  own limit, its ancestors' and the tenant's (a project limit above the
  tenant's doesn't bypass the tenant's); the dry run of a create runs the check; a
  create that adds nothing to a dimension fits at limit 0; the check is
  skipped for the built-in `shared` and `system` tenants; an update whose
  mask names no annotated spec field is not checked; a resize down frees no
  quota until the resource runs smaller (the larger-of rule through the
  counter); two parallel creates for the last vCPU in separate transactions
  let exactly one pass (the tenant row lock before the count at READ
  COMMITTED); a checked create in one tenant finishes while another tenant's
  row is locked, and two counts of one check see a commit that lands between
  them, the statement-level window of READ COMMITTED; a cluster create and a VM
  create that lock the same subnet row in concurrent transactions both finish; crossed thresholds, a threshold set
  or lowered below the usage, and a created or lowered limit tighter than
  the usage it applies to (a project limit, a tenant override whose
  descendant projects hold the thresholds, an approved limit request, and a
  lowered default after its change commits) write their quota warnings to
  the outbox, while a raised limit, a deleted threshold and a tenant whose
  override keeps its limit warn nothing; and the four quota metrics are
  exposed through a Prometheus registry.
  `internal/servers/quota_enforcement_decisions_test.go` (plain Go table
  cases, no database) covers the arithmetic of the refusal decision: the
  project chain, the subtree sums, the limit resolution order, the scope
  walk and first crossing of the comparison, the update-mask coverage and
  the parent-id parser.
  `internal/servers/quota_enforcement_composite_test.go` (a DescribeTable)
  covers the netting of the system's creates against the
  parent's ask: the operator's create of a host linked to an admitted
  cluster adds nothing at a full tenant and passes, first host and last
  host alike, and so does the create of a VM's boot-disk volume for an
  admitted VM; a user's create, a host beyond the cluster's ask, a host of
  a missing parent, a host after the cluster's node set was removed, and a
  host of a full node set with room in another node set all add their full
  price.
  `internal/servers/private_clusters_server_test.go` covers the automatic
  endpoints of the check (its quota specs): a cluster whose two
  automatic external IPs exceed the external-IP limit is refused before any
  write (no cluster, no address, pool capacity unchanged), and a cluster
  whose two automatic addresses exactly fit the limit passes while a second
  is refused reporting the two addresses the tenant really holds. The
  suite's `BeforeEach` seeds generous default limits (including
  trigger-seeded defaults for host types, storage tiers and GPU resources as
  they appear), because the check refuses a request that adds to a dimension
  with no limit, the way an unconfigured provider does. Tenancy and
  attribution are suite doubles. Deployed coverage:
  `tests/e2e/vmaas/regression/test_quota_enforcement.py` drives the deployed private
  API: an admin caps a project, a tenant user's over-limit order is refused
  with the scope and dimension in the message, and the volume count is
  unchanged. The CaaS sanity journey in
  `tests/e2e/caas/sanity/test_cluster_create.py` drives the deployed
  cluster-hosts-counted-once check on real bare metal: the
  tenant's host-type limit leaves room for exactly one cluster's node-set
  ask, the usage report shows the full ask before any host exists and
  exactly the ask after the cluster is Ready with all its hosts, and a
  second cluster of the same size is refused upfront. The E2E suite sets
  generous default limits at session start (tests/e2e/conftest.py) and
  where it creates types, tiers and GPU resources, because a dimension
  with no default has limit 0 when enforcement is enabled. The deployment
  must set `global.quota.enabled=true`. Not exercised: the quota publisher (the
  notifications API, [OSAC-75](https://redhat.atlassian.net/browse/OSAC-75),
  does not exist; warnings accumulate in the outbox by design), and the
  host-retry journey, whose retrying count is not implemented
  ([OSAC-7791](https://redhat.atlassian.net/browse/OSAC-7791)).
- Billing account discovery, tenant billing assignments, and provider status
  ([OSAC-6871](https://redhat.atlassian.net/browse/OSAC-6871)): handler/database
  specs use `internal/testing/billingfake` and real PostgreSQL; protocol specs
  use the real M360 adapter against `internal/testing/billingstub`. Deployed
  `it/` billing specs cover disabled mode and configured discovery/assignment
  through the real adapter and a contract-shaped TLS stub, not real M360. The
  M360 adapter remains read-only under the merged design; the configured
  boundary covers provider-side correlation matching and manual remediation.
  Configured specs require `OSAC_IT_BILLING_STUB_LISTEN` and
  `OSAC_IT_BILLING_STUB_URL`, with a listener reachable from the cluster. The
  fulfillment CI leg configures both from the Kind bridge gateway; local runs
  must supply them explicitly. These specs
  serially restart and restore the grpc-server. Secret mounts are patched by
  the fixture, not rendered by the installer, so this does not verify chart
  wiring. Real-provider and cross-component E2E are outside this boundary.
- Tenant spend status ([OSAC-8095](https://redhat.atlassian.net/browse/OSAC-8095)):
  `internal/servers/spend_status_server_test.go` covers both layers against real
  PostgreSQL: the public visibility boundary (`NotFound` for an invisible
  tenant), the unknown-reason table (`NOT_CONFIGURED`,
  `NO_ACTIVE_BILLING_ASSIGNMENT`, `UNSUPPORTED`, `PROVIDER_UNAVAILABLE`,
  `PROVIDER_REPORTED`), unknown never reported as a zero balance, provider
  versus derived percentage marking, project-scope rejection,
  state-to-eligibility mapping and the outcome counter. The tenant-admin grant
  is covered by
  `internal/database/migrations/180_grant_spend_status_permissions_test.go`
  (including insert-if-absent) and the pinned decision matrix in
  `internal/auth/authorization_evaluator_test.go`. The CLI command specs in
  `internal/cmd/cli/get/spendstatus` pin table, JSON and YAML output against
  goldens. The deployed `it/it_spend_status_test.go` specs, `Label("billing")`,
  run in the dev deployment's disabled mode: a tenant admin reads their own
  tenant and gets `NotFound` for any other, platform administrators read any
  tenant, project scope is rejected with its stable reason, the public REST
  route serves the tenant admin, and the CLI prints the status. The answer there
  is `UNKNOWN` with a reason and no balance, never a synthesized value.
  `it/it_rest_gateway_test.go` pins the public route as the one public billing
  route. The M360 mapping has no provider-independent proof:
  `internal/billing/m360/wallet_test.go` exercises it against
  `internal/testing/billingstub`, and a contract test gated on
  `M360_TEST_API_URL`, `M360_TEST_API_KEY` and `M360_TEST_TENANT` skips when
  unset and is the only check of the live wallet shape.
  `internal/testing/billingfake` and `internal/testing/billingstub` cover
  funded, low, depleted, unknown and unsupported, and `cmd/billing-stub` serves
  that scenario over HTTPS. Not exercised: a funded or depleted answer from a
  real provider, and the provider-side settlement latency of the overdraft
  window.
- Catalog pricing inventory, rate resolution, and provider rate cards
  ([OSAC-6873](https://redhat.atlassian.net/browse/OSAC-6873),
  [OSAC-6889](https://redhat.atlassian.net/browse/OSAC-6889),
  [OSAC-6890](https://redhat.atlassian.net/browse/OSAC-6890),
  [OSAC-6891](https://redhat.atlassian.net/browse/OSAC-6891)): pricing and
  rate-card handlers run in process with `internal/testing/billingfake` and
  real PostgreSQL, and regular-user denials run against the deployed public
  and private APIs. The configured-provider read paths use
  `internal/testing/billingstub` over HTTPS in the existing fulfillment CI
  leg. No real M360 provider is contacted.

- **StorageTier/Volume reference guard ([OSAC-7049](https://redhat.atlassian.net/browse/OSAC-7049), DEV):** `internal/cmd/service/start/grpcserver`, `internal/servers` and `internal/database/migrations` exercise production DAOs and in-process handlers against temporary PostgreSQL, including concurrent access. Tenancy and attribution are controlled; deployed service, operator and provider behavior is not covered.

## Coverage gaps

- Provider-enabled networking and FabricDomain-to-Netris lifecycle need their
  deployed environments. The latter is owned by
  [OSAC-4786](https://redhat.atlassian.net/browse/OSAC-4786).
- Storage feedback fixtures do not prove AAP, CSI, provider cleanup, LVMS
  placement or pending LogicalVolume cleanup. The deployed storage placement
  and pending-volume cleanup coverage remains unresolved; the existing
  [OSAC-6614](https://redhat.atlassian.net/browse/OSAC-6614) /
  [OSAC-6615](https://redhat.atlassian.net/browse/OSAC-6615) work does not
  explicitly require an LVMS tier.
- ComputeInstance Volume tests currently use a placeholder `osac.io/node`;
  the accepted [OSAC-6037](https://redhat.atlassian.net/browse/OSAC-6037) design
  still specifies unset topology. Passing current tests does not resolve that
  contract difference. Cross-component completion/cleanup belongs to
  [OSAC-6040](https://redhat.atlassian.net/browse/OSAC-6040); its QE suite path
  and command remain unspecified.
- Existing-token revocation is separate from fresh-login RoleBinding checks:
  [OSAC-6375](https://redhat.atlassian.net/browse/OSAC-6375).
- Real-provider billing and cross-component E2E are outside the
  [OSAC-6871](https://redhat.atlassian.net/browse/OSAC-6871) remediation scope.
  The contract-shaped stub does not prove that boundary; no owning E2E ticket
  is assigned by this change.

## Fulfillment integration reports

The deployed fulfillment suite can emit native Ginkgo JSON reports, gated on
the `FULFILLMENT_IT_REPORT_DIR` variable in the installer Makefile (empty by
default). One report is written per phase; the fulfillment selection writes
four phase reports and the compute-storage selection runs only its own phase.
Only the selected suite's report files are cleared before the run, so a
reused local directory cannot retain stale reports for unreached phases; a
missing report does not imply a passing phase. The reports are CI
diagnostics for maintainers investigating suite runtime or fixture costs: they
include captured output and failures, not only timings. Fixtures called inside
an `It` remain part of its body, build and deployment time sit outside suite
runtime, and runtime savings require comparable deployed runs, not unit tests.

The same make targets also emit Ginkgo JUnit reports, gated on the
`JUNIT_REPORT_DIR` variable (empty by default, in both the installer and the
CaaS integration Makefiles): one `<phase>.xml` file per phase, with the same
stale-report clearing as the JSON reports. CI sets the variable and merges the
phase files into the single `junit.xml` at the root of each
`osac-logs-it-<suite>-<run_id>` log bundle. Fulfillment bundles append
`-group-<number>`; repeated runs also append their repetition suffix. The
ci-observe readers must collect all Fulfillment group bundles. The phases of
one suite share Ginkgo's suite description, so each merged `<testsuite>` name
carries the phase file's stem.

BMaaS validation and public network-status coverage is tracked by [OSAC-7619](https://redhat.atlassian.net/browse/OSAC-7619).
