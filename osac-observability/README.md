# osac-observability

The OSAC admin query tier for ACM Multicluster Observability (MCO). ACM MCO is
the only metrics backend: OSAC services are collected by OpenShift User Workload
Monitoring (UWM) and forwarded to MCO Thanos by the MCOA user-workload
collector, and this component's authenticated admin gates query MCO over mTLS.
There is no standalone Thanos store.

Enable it with the single installer switch:

```bash
helm upgrade --install osac osac-installer/charts/osac \
  --set global.observability.enabled=true \
  --set global.observability.acm.queryURL=https://<mco-query-host>/api/metrics/v1/default \
  --set global.observability.acm.queryCAConfigMap=mco-query-ca \
  --set global.observability.acm.clientCertSecret.name=mco-client-cert
```

The MCO serving-CA ConfigMap and the mTLS client-certificate Secret live in
`osac-observability` and must exist before the install; a pre-install hook
checks them and verifies the MCO query endpoint resolves. The install's
post-install hook then enables User Workload Monitoring (see the runbook
below for the lifecycle).

`charts/osac-observability` renders the admin query gates. `cmd/query-auth-gate`
authenticates admin callers and `cmd/query-allowlist` restricts the admin Routes
to five Prometheus endpoints. Both ship in the `osac-observability` image built
from `Containerfile`.

For development, see `AGENTS.md` and run `make test`.

## ACM/MCO/MCOA integration contract

This records the collection and query contract for the reversed design in
which ACM Multicluster Observability (MCO) is the single metrics backend and
OSAC services are collected by OpenShift User Workload Monitoring (UWM) and
forwarded to MCO Thanos by the MCOA user-workload collector. Items that can
only be confirmed against a live cluster are marked **DEFERRED (live)**; they
were not re-tested here because the sandbox is mid-redeploy. Metric and label
names below are grounded in this module's code; the MCOA/MCO side is grounded
in prior sandbox findings.

### 1. UWM → MCOA → MCO forward mechanism and allowlist

- Collection goes through UWM, not through a ScrapeConfig. The MCOA
  user-workload collector is a forwarder whose source is hardwired to
  `prometheus-user-workload:9092`; it ignores a ScrapeConfig's `staticConfigs`.
  OSAC metrics reach MCO only if they are both scraped into UWM **and**
  allowlisted for forwarding.
- UWM must be enabled on the management cluster. The post-install
  `osac-observability-enable-uwm` hook Job
  (`osac-installer/charts/osac/templates/hooks/observability-enable-uwm.yaml`,
  script `osac-installer/charts/osac/files/enable-uwm.sh`) merges exactly one
  key, `enableUserWorkload: true`, into `cluster-monitoring-config`
  (`openshift-monitoring`): an idempotent, fail-closed merge that preserves
  every other key, adds no remote-write entry, and never disables UWM. The
  hook's cli image ships no YAML parser, so it certifies the document with
  shell-level checks and refuses anything that is not a plain block-style
  mapping, naming the offending construct; the patch is preconditioned on the
  `resourceVersion` it read. The hook also publishes the
  `osac-observability-uwm-ca` ConfigMap (below). The pre-install gate
  deliberately does not check UWM — it runs before the hook could satisfy the
  check, so requiring it would deadlock a fresh
  install; the gate still verifies the Prometheus Operator API is served.
- Which UWM families are forwarded is controlled by the MCOA user-workload
  metrics allowlist: a custom allowlist ConfigMap in namespace
  `open-cluster-management-observability`. Its entries are `match[]` metric
  selectors (one per forwarded family/selector). Exact ConfigMap name and the
  precise key shape (`metrics_list.yaml` vs inline `data` key) are
  **DEFERRED (live)**.
- Baseline families OSAC must get allowlisted for forwarding, grounded in this
  module: `kubevirt_vmi_*` (VM series keyed by the `name` label),
  `container_*` (launcher pod, keyed by the `pod` label), per-PVC series
  carrying `persistentvolumeclaim`, hosted-control-plane series by namespace,
  and OSAC's own `osac_metering_*` provider families. The
  `osac_{vm,volume,hosted_cluster}_owner_info` attribution series are exported
  by the inventory exporter (Task 3) and forwarded with this allowlist entry;
  live confirmation of the forwarded shape is **DEFERRED (live)**.

### 2. mTLS query contract for the admin gate

- MCO tenant auth is **mTLS, not a bearer token**. The query path authenticates
  with a client certificate (MCO read-only-metrics identity, subject
  `grafana`) verified against the MCO serving CA. There is no projected
  service-account-token path; the gate must present a rotating client cert.
- Implemented in this module: `internal/authgate` authenticates the *inbound*
  admin Routes with a bearer token and forwards to the in-cluster allowlist
  sidecar; `NewMCOProxy` in `internal/authgate/httpclient.go` builds the
  outbound hop with the MCO serving CA as `RootCAs` and a
  `GetClientCertificate` callback that re-reads the mounted key pair on every
  handshake, so a kubelet-rotated Secret takes effect without a restart. No
  inbound header, cookie or bearer token is relayed: the outbound request
  carries only the rewritten query. Cert rotation and the live endpoint
  behaviour are **DEFERRED (live)**.
- The gate's query surface stays the five allowlisted Prometheus endpoints
  (`internal/allowlist` `DefaultSpecifiers`): `/api/v1/query`,
  `/api/v1/query_range`, `/api/v1/series`, `/api/v1/labels`, and
  `/api/v1/label/<name>/values`. The exact MCO tenant base path these map onto
  is **DEFERRED (live)**.
- The OpenShift gate (Cloud Infrastructure Admin persona) authenticates the
  bearer token with a TokenReview and checks membership in the group named by
  `global.observability.admin.openshiftGroup`. OSAC never creates or edits
  that group; whoever provisions it must know the Group API stores a username
  containing `:` (every service account,
  `system:serviceaccount:<namespace>:<name>`) as the literal string
  `b64:<base64 of the username>` — not `b64<base64>` and not the raw name. The
  gate decodes exactly that form (`internal/authgate/openshift.go`
  `decodeB64GroupUser`). `oc adm groups add-users` writes the correct form
  automatically; hand-crafted `oc patch`/`oc apply` entries without the colon
  fail closed (403) even though the entry looks similar.

### 3. Placement → ACM cluster ID mapping and attribution labels

- The removed `internal/stamper` write path decided attribution from series
  labels against the `internal/inventory` snapshot; its keying is recorded here
  as the design basis for the Task 3/5 hub-side attribution that replaces it.
  The labels keyed on are, in order:
  - `name` on `kubevirt_vmi_*` series → VM name
  - `pod` → VM launcher pod / tenant pod
  - `persistentvolumeclaim` (+ `namespace`) → volume
  - `cluster` → hosted-cluster name
  - `namespace` → project scope, else organization fallback
- The inventory is built from OSAC CRs (`osac.openshift.io/v1alpha1`),
  attributed via annotations `osac.openshift.io/tenant` and
  `osac.openshift.io/project`:
  - `computeinstances`: `status.virtualMachineReference.kubeVirtVirtualMachineName`
    (VM name) and `.namespace`, plus `status.tenantReference.namespace`.
  - `volumes`: object namespace/name.
  - `clusterorders`: `status.clusterReference.hostedClusterName` and
    `.namespace` (hosted-control-plane namespace).
- Placement is taken from these status references, never inferred from names. A
  `clusterorders` claiming the reserved `management` cluster identity is dropped
  from every scope.
- Attribution writes `osac_tenant` and `osac_project` (stripping any
  writer-supplied copies first). The **stable ACM cluster ID** that MCO uses to
  attribute a series to a managed cluster (ACM's `cluster`/`clusterID` label vs
  the OSAC hosted-cluster name in `status.clusterReference.hostedClusterName`,
  and any join through a ManagedCluster/placement) is **DEFERRED (live)**:
  confirm the authoritative mapping against a real `ComputeInstance`, its VM
  reference, and the corresponding hub metric.

### 4. Visibility stamp, baseline families, retention and dedup

- Every forwarded series carries a `visibility` label, default `platform`,
  overridden to `provider` for the provider-class families. The query gate
  enforces it by injecting a `visibility="platform"` matcher for the
  infrastructure admin (`SCOPE_LABEL`/`SCOPE_VALUE` in `admin-proxies.yaml`)
  and a `visibility=~"platform|provider"` matcher for the cloud-provider-admin,
  so both personas see their classified classes and neither can enumerate an
  unclassified series.
- **Provider-class family list (verbatim).** These families are stamped
  `visibility=provider`; everything else stays `visibility=platform`. This is the
  `defaultProviderMetrics` list the deleted `internal/remotewrite`/
  `cmd/remote-write-config` write path carried, preserved here so the UWM
  ServiceMonitor `metricRelabelings` stamping (Task 2) can reuse it unchanged.
  It is also the default of `global.observability.collection.providerOnlyMetrics`.
  Regexes are matched against the metric name:

  ```
  osac_metering_.*
  ```
- **Visibility-stamp-survival expectation:** a `visibility` label applied by a
  UWM ServiceMonitor `metricRelabelings` must survive forwarding into MCO
  unchanged, so the same provider/platform split holds on the MCO side.
  Confirming survival end to end, and recording any forward-path label renames
  (e.g. `exported_namespace`, `exported_job`), is **DEFERRED (live)**.
- First-stage collection policy keeps every scraped series; per-family
  allow/drop lists arrive once the collection policy is decided.
- MCO scrape/forward intervals, ingestion lag, retention window, and the dedup
  replica labels MCO Thanos collapses on (e.g. dropping a `prometheus_replica`
  / `replica` label, as the UWM relabeling already does for
  `prometheus_replica`) are **DEFERRED (live)**.

## Hub attribution recording rules

The `osac-attribution` rule group lives in the umbrella chart
(`osac-installer/charts/osac/templates/observability/acm-rules.yaml`) and is
rendered into the `osac-attribution-rules` ConfigMap in
`open-cluster-management-observability` as a `custom_rules.yaml` artifact. The
MCO Thanos Ruler does **not** read that ConfigMap directly: an operator must
merge the `osac-attribution` group into `thanos-ruler-custom-rules` (the
ConfigMap MCO's ruler reads, key `custom_rules.yaml`), preserving every other
team's group and replacing only the OSAC group on updates. Without that merge
the rules never load. Verify via the ruler's rules API (`/api/v1/rules`) that
the group appears with all five rules healthy and advancing evaluation
timestamps; live loading is **DEFERRED (live)**.

### Raw → derived catalog

| Raw input | Derived recording | Unit |
| --- | --- | --- |
| `kubevirt_vmi_memory_resident_bytes` | `osac:vm_memory_resident_bytes` | bytes |
| `kubevirt_vmi_cpu_usage_seconds_total` | `osac:vm_cpu_usage_cores:rate5m` | cores |
| `kubelet_volume_stats_used_bytes` | `osac:volume_used_bytes` | bytes |

`osac:vm_cpu_usage_cores:rate5m` is the OSAC-8004-planned family name; its
window is ten minutes (`rate(...[10m])`), widened from five so a 300s spoke
cadence keeps at least two counter samples in the window. The `:rate5m`
suffix is retained for plan compatibility; the ten-minute window is the
operative semantics.

Intermediate `osac:{vm,volume}_owner:unique` series carry the latest fresh
claim timestamp per `(workload_cluster_id, namespace, name|persistentvolumeclaim)`
plus `resource_uid`, `osac_tenant`, `osac_project` and `osac_has_project`.
The three derived families above are stamped `visibility: provider` by the
rule labels: ownership-bearing output stays provider-only.

### Fail-closed join semantics

The group evaluates every minute and joins raw workload samples to
`osac:*_owner_info` on `(workload_cluster_id, namespace, name)` with
`group_left(osac_tenant, osac_project, osac_has_project)`. A workload is
attributed only when every gate passes; otherwise it produces **no** sample
(never a wrong-owner one):

- **Fresh owner claim.** The owner-info sample must be no older than 60s at
  evaluation time (the exporter already stops serving claims whose target
  observation is older than 60s, and instant selectors respect Prometheus
  stale markers, so a disappeared exporter series drops out at its next
  expected tick).
- **Unique owner.** Exactly one distinct owner identity — including
  `resource_uid` when present — per key; two conflicting owners suppress the
  key entirely, and identical duplicate exporter replicas collapse to one.
- **Stable ownership warm-up.** The unique-owner recording must exist in each
  of the last eleven evaluations (`count_over_time(...[11m]) == 11`): the
  ten-minute rate window plus one guard tick, so every raw sample inside the
  window was taken while the recorded owner held the key. Gaps, conflicts and
  owner changes restart warm-up, so no raw sample inside or overlapping an
  owner transition is attributed.
- **Raw sample covered by a claim.** The newest raw sample must not be newer
  than the latest confirmed claim: `osac:*_owner:unique >= max(timestamp(raw))`
  within the freshness bound, so a workload that exists but was never claimed
  (or whose claim lags behind its samples) yields nothing.
- **Fresh raw sample.** Gauges and the rate input filter individual series by
  `timestamp(...) > time() - 360`, which tolerates the 300s ACM
  `ScrapeConfig` default scrape interval (Task 4's spoke profiles set no
  `scrapeInterval`) plus forwarding lag, while still dropping dead scraper
  replicas. The stale higher `instance` sample cannot win `max`.
- **Per-series rates.** `rate(kubevirt_vmi_cpu_usage_seconds_total[10m])` is
  computed per series before `sum by` aggregation, so counter resets are
  handled by `rate` and dead replica series drop out through staleness rather
  than adding to the tenant total.

**Never attributed:** a shared node's memory (or any host-level family) is
never distributed across its VMs; no hosted-control-plane family is included
because no verified join exists (Task 0 found no authoritative label mapping);
bare-metal host families lack a trustworthy allocation history. Node and host
families stay raw and unattributed.

The warm-up means attributed series appear no sooner than eleven minutes after
a workload's owner first becomes unique, and disappear at the first evaluation
whose gates fail. Disappearing inventory stops new attributed records without
interrupting raw ingestion.

Offline checks: `bash osac-installer/scripts/test-observability-rules.sh`
(renders the group, `promtool check rules` + `promtool test rules` against
`osac-installer/scripts/testdata/observability/ownership.test.yaml`); needs
helm, yq v4 and promtool. Sandbox acceptance — `sum by (osac_tenant,
osac_project)(osac:vm_memory_resident_bytes)` matching known VM totals, and
inventory-outage behavior — is **DEFERRED (live)**.

## Lifecycle and rollback runbook

The install lifecycle leaves exactly two pieces of state outside the release
namespace's release-owned objects: the `osac-observability` namespace (created
by the pre-install gate so Helm never deletes it or the admin's mTLS Secret on
the upgrade that sets `enabled: false`) and the single `enableUserWorkload:
true` key in `cluster-monitoring-config`. Inside the release namespace the
enable-uwm hook also owns the `osac-observability-uwm-ca` ConfigMap (the
service-CA bundle both operator ServiceMonitors verify TLS with), created from
the platform's `serving-certs-ca-bundle` and annotated for service-ca
injection. Disabling observability removes the scrapes, the gates and the
ServiceMonitors through Helm, but **never disables UWM** and never touches any
other key of the shared ConfigMap: UWM is a cluster-wide feature other
workloads may rely on, and the hook has no disable path. The merge itself is
preconditioned on the `resourceVersion` it read and refuses — failing the Job
with the offending construct named — any document that is not a plain
block-style mapping (flow indicators, document markers, anchors or aliases),
so a concurrent edit or an unusual config never corrupts the shared ConfigMap;
the operator merges the key manually in that case.

Rollback of the UWM key, when an operator decides it, is a manual,
non-destructive step. Record the pre-change state first:

```bash
oc get configmap cluster-monitoring-config -n openshift-monitoring \
  -o jsonpath='{.data.config\.yaml}' | tee cluster-monitoring-config.pre.yaml
```

Then remove only the `enableUserWorkload` line (an operator edit, or
`oc patch` with the saved document minus that line), leaving every other key
— retention, other teams' settings, other workloads' monitoring — intact.
Nothing in this rollback deletes the MCO/MCOA installation, its storage, any
bucket, any PVC, or any shared ACM resource; the MCOA forward allowlist
ConfigMap (`observability-metrics-custom-allowlist`), the attribution-rules
artifact and the ServiceMonitors are release-owned Helm objects that
`helm uninstall`/rollback removes on its own, and shared objects are never
owned by the release.

Restoring the prior query path is a values change, not a data migration: the
admin gates read `global.observability.acm.queryURL` and the mounted CA/cert,
so a rollback reinstates the previous `helm` values revision. MCO history and
the UWM-scraped series are untouched by an OSAC uninstall; a rollback to the
parent PRs' standalone stack is a separate, operator-owned migration that
this PR does not automate. Historical continuity across a backend switch is
**DEFERRED (live)** and must be verified per the spec's validation matrix
before any writer retirement.

Live acceptance: `bash osac-installer/scripts/test-observability-acm.sh`
(read-only; every endpoint, context, persona identity and threshold is
caller-provided, and unavailable dependencies are recorded UNVERIFIED, never
passing). Sandbox results are **DEFERRED (live)** per the ledger ruling.
