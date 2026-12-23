# osac-observability

The shared metrics store and query tier for OSAC. It deploys Thanos Receive,
Store Gateway, Compactor and Query, plus the authenticated admin query Routes.

Enable it with the single installer switch:

```bash
helm upgrade --install osac osac-installer/charts/osac \
  --set global.observability.enabled=true \
  --set global.observability.objectStorage.secretName=thanos-object-storage \
  --set global.observability.objectStorage.endpoint=https://s3.example.com \
  --set global.observability.objectStorage.bucket=thanos
```

The object-storage Secret lives in `osac-observability` and must contain
`AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. The bucket, the Secret and
cert-manager must exist before the install; a pre-install hook checks them.

`charts/osac-observability` renders the store. `cmd/remote-write-config`
keeps the platform Prometheus remote write for infrastructure metrics, enables
user workload monitoring, and configures the UWM remote write in
`user-workload-monitoring-config`; `cmd/query-allowlist` restricts the admin
Routes to five Prometheus endpoints.
Both ship in the `osac-observability` image built from `Containerfile`.

For development, see `AGENTS.md` and run `make test`.

## ACM backend assumptions (task 0 verification record)

Recorded 2026-12-23. The ACM migration plan gates all downstream work on
proving the integration assumptions against a hub with managed
virt-clusters. No such sandbox was available or approved for this record
(full2 has no ACM hub since MCO removal), so this section records what the
Red Hat documentation supports and marks every cluster-dependent item
UNVERIFIED. Per the plan, unavailable dependencies are unverified, not
passing: tasks 1 through 7 must not treat any UNVERIFIED item as
confirmed. Nothing below was observed on a cluster and no cluster output
is quoted; every cited page was read on the recorded date, except the
two known-issue pages, which are cited by title only and marked as such.

### A1. Served APIs and operator versions

What the documentation supports:

- Enabling the multicluster observability add-on (MCOA) requires the
  Cluster Observability Operator (COO) on the hub and enables the
  `platform` (required) and `userWorkloads` (optional) capabilities on
  `MultiClusterObservability`. With both enabled, the operator stops
  deploying the metrics collectors to managed clusters and the
  `multicluster-observability-addon-manager` deploys collectors from a
  hub-defined `PrometheusAgent`.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_enable_mcoa
- Custom collection is configured through `ScrapeConfig` resources in
  `open-cluster-management-observability`, labeled
  `app.kubernetes.io/component: platform-metrics-collector` or
  `user-workload-metrics-collector`, referenced from the
  `ClusterManagementAddOn` placements. The default configuration
  resources are `PrometheusAgent`, `ScrapeConfigs` and
  `PrometheusRules`; one `PrometheusAgent` exists per placement while
  the default `ScrapeConfigs` and `PrometheusRules` are common to all
  placements.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_mcoa_add_custom_metrics
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_mcoa_config_apis
- API groups are inconsistent across the ACM 5.0 pages. The
  custom-metrics and configure-APIs pages show `ScrapeConfig` as
  `monitoring.rhobs/v1alpha1`; the federate-from-COO page shows a
  `monitoring.coreos.com/v1alpha1` example. `PrometheusRule` uses the
  `monitoring.coreos.com` group per the configure-APIs page. Only the
  served CRDs settle which group and version a manifest may use.
- The COO federation path is a pull: the user-workload `ScrapeConfig`
  targets the COO `MonitoringStack` Prometheus service (the example
  uses `my-monitoring-stack.my-monitoring-ns.svc:9090`) with
  `metricsPath: /federate`; by default user workload metrics federate
  from the OpenShift Prometheus user-workload instance.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_mcoa_federate
- UWM: the federate page lists "user workload monitoring is enabled on
  your managed cluster" and "user workload monitoring is enabled in the
  `MultiClusterObservability` custom resource" as prerequisites. No page
  read describes turning UWM off, so the plan's rule stands: OSAC stops
  using UWM for its own scrapes but does not disable UWM cluster-wide.

UNVERIFIED, needs the approved sandbox. A future engineer runs:

- `oc api-resources | grep -E 'monitoring.rhobs|monitoring.coreos'` on
  the hub and one managed virt-cluster; confirm `MonitoringStack`,
  `ScrapeConfig`, `ServiceMonitor` and `PrometheusRule` are served and
  record the served groups and versions, resolving the API-group
  inconsistency above.
- `oc explain <resource>` for each served resource; record the fields
  tasks 2 through 5 rely on (selectors, `scrapeClass`, intervals).
- `oc get csv -A` filtered for `cluster-observability`,
  `advanced-cluster` and `multicluster-engine`, plus the hub image
  tags; record the installed versions. ACM 5.0 documentation is the
  reference, not a support floor.
- `oc get managedcluster local-cluster -o yaml`, then read the
  multicluster-observability-addon ClusterManagementAddOn placements
  with `oc get cma multicluster-observability-addon -o yaml`; confirm
  hub local-cluster participation in the placements OSAC will use for
  hub collection.
- `oc -n openshift-monitoring get cm cluster-monitoring-config -o yaml`
  on a managed virt-cluster; record the UWM state and whether the COO
  federation path works there without enabling UWM.

Gates: task 1 (preflight validation of required APIs) and task 2
(MonitoringStack and `monitoring.rhobs/v1` ServiceMonitors).

#### ACM role federation (UNVERIFIED, task 4)

**Before enabling ACM**, verify the installed hub, query endpoint, agent and
ruler are ready, the profile bindings below are active, and raw history is
retained for 365d or an explicitly approved equivalent. Check the CLI hook
image includes OpenSSL and the first certificate in `ca.crt` is a valid CA
for the actual endpoint. Verify discovery of the rhobs ServiceMonitor,
MonitoringStack and ScrapeConfig versions below and
`cluster.open-cluster-management.io/v1beta1/Placement`. Stage and verify
shared profile registration with the platform operator; Helm never owns it.

In `global.observability.acm`, set `federationNamespace` and `federationApp`
to the verified agent namespace and its `app.kubernetes.io/name` pod label.
Check this pair selects only the trusted agent and untrusted users cannot
create or label pods there. Verify the stack pod labels below and effective
NetworkPolicy enforcement, including any additive grants. Only that agent
may connect to the stack on TCP 9090. Check a denied request from an
unrelated pod as well as successful federation; operators use authorized
pod port-forward, not a second network allow rule. Only after those checks
set `prerequisitesVerified: true`; leave it false if any fact is unknown.
Recheck on upgrade and when identities or hub policy change.

In `global.observability.acm.collection.clusterIDs` list verified ClusterVersion
UUIDs under `virt`, `caas` (hosts only) and `bmaas`. Check the ManagedCluster
`clusterID` label matches and bind the relevant managed cluster sets to
`open-cluster-management-observability`. Only administrators may set these
labels: set `osac.openshift.io/metrics-ROLE=true` for each intended role,
including `hub` on local-cluster. Never label guests. Inspect PlacementDecisions
for exactly the intended cluster per Placement before activation.

For each OSAC Placement in that namespace reference the same-name
`monitoring.rhobs` `scrapeconfigs` resource in the corresponding shared
ClusterManagementAddOn install strategy placement configs. Never attach an
unbound profile (no matching Placement). Preserve default hub infrastructure
collection. Compare existing matchers first: exclude any overlapping families
using `global.observability.collection.dropMetricFamilies`; an empty keep
list selects the explicit role ranges, not additional ACM defaults. Keep
owner names in any allowlist. Do not expose default jobs through OSAC
unless their attribution and visibility are independently enforced.

Verify COO service, scrape class and API against the installed versions.
Compare source and hub samples for an application counter, VM, PVC, hosted
control plane and bare metal host: check one result per resource after HA
deduplication, timestamp within two collection intervals, matching workload
UUID and provider-only ownership with target UUID distinct from hub ID.
Check unrelated fleet jobs and targets remain unchanged.

#### A1 runbook: COO collection live verification (task 2)

UNVERIFIED live-verification runbook for task 2 (collect OSAC applications
with COO). No sandbox with an ACM hub was available, so the collection
change shipped with static render assertions only; a future engineer runs
this on the approved sandbox and records the results here:

1. Confirm the served group/version for `MonitoringStack` and the rhobs
   `ServiceMonitor` with
   `oc api-resources | grep -E 'monitoring.rhobs|monitoring.coreos'`
   (resolves the A1 API-group inconsistency; the chart renders
   `monitoring.rhobs/v1alpha1` for the stack and `monitoring.rhobs/v1` for
   the monitors and rejects an incomplete ACM installation).
2. After an ACM-mode install, check every expected COO target reports
   `up=1`, including the TLS endpoints: port-forward the stack Prometheus
   (`oc -n osac-observability port-forward pod/osac-applications-prometheus-0 9090`)
   and query `up` on `/api/v1/query`; the eight jobs are
   fulfillment-{grpc-server,rest-gateway,controller,event-publisher,
   console-proxy}, osac-metering (and the adapter job when the billing
   adapters are enabled), osac-operator and bmf-operator. A target stuck at
   `up=0` or absent means the stack's selector, the scrape RBAC subject or
   the service-CA ConfigMap (`osac-observability-coo-ca`) is wrong.
3. Confirm unrelated UWM targets remain healthy: the platform Prometheus and
   `prometheus-user-workload` still collect everything they did before, and
   OSAC's monitors are gone from UWM's target list (they render under
   `monitoring.rhobs/v1` only).
4. Record the actual federation cadence and lag and retune
   `global.observability.acm.collection.retention` (default 24h, a buffer
   rather than a measured value).
5. UNVERIFIED CA-resolution assumption: the TLS monitors reference the
   annotated `osac-observability-coo-ca` ConfigMap in their own namespace
   (the same convention as their authorization Secret), and the chart
   renders one copy per namespace because the service-ca operator injects
   per namespace. Confirm against COO's actual `tlsConfig` resolution
   behavior whether the per-namespace copies are what the stack
   Prometheus reads, and record the answer here.

### A2. Query endpoint contract

What the documentation supports:

- The documented external query path is the `rbac-query-proxy` route in
  `open-cluster-management-observability`, reached with an OpenShift
  OAuth bearer token for a user or service account that has permission
  to get namespaces, trusting the default ingress CA. The page shows
  `https://${PROXY_ROUTE_URL}/api/v1/query?query=<PromQL>` and states
  the expression is standard PromQL.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-use_observability
- The same page's "About this task" describes mutual TLS for the
  observability external API but gives no mTLS procedure, does not
  enumerate which of the OSAC gate's five operations
  (`/api/v1/query`, `/api/v1/query_range`, `/api/v1/series`,
  `/api/v1/labels`, `/api/v1/label/<name>/values`) the route serves,
  and does not document a tenant path, a service-identity audience, or
  partial-response and caching semantics. ACM 5.0 also lists a known
  issue titled "Limitations for custom managed cluster Observatorium
  API or Alertmanager URLs"; its body was not read.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/whats_new-acm_limits_custom_obs_urls
- Hub rules: custom recording and alerting rules are added as
  `custom_rules.yaml` data on the observability resource;
  `observability-thanos-rule` reloads on change and the default rules
  live in `observability-thanos-rule-default-rules`. The page does not
  say how OSAC-owned groups coexist with other teams' groups.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_custom_rules

UNVERIFIED, needs the approved sandbox and the platform owners:

- With the platform owners, confirm the authenticated, supported query
  endpoint, its CA, a dedicated read-only service identity, the tenant
  path and the required permissions. Record whether the boundary is
  `rbac-query-proxy` with a bearer token or the Observatorium API with
  mTLS; task 1 wires `acm.queryURL`, `queryCAConfigMap` and
  `queryTokenAudience` from this answer and must use only the confirmed
  mechanism.
- Exercise all five operations listed above through the confirmed
  endpoint with that identity; record status codes, response shapes and
  any endpoint that is not served.
- Task 6 (UNVERIFIED): only use this configuration if the hub accepts
  audience-bound bearer tokens. Grant query-only hub access to `osac-acm-query`
  and `thanos-query-admin-openshift` in the observability namespace. Supply
  `ca.crt` in `queryCAConfigMap`. Confirm the host and port of `queryURL`
  (443 unless specified) before restricting egress; retain DNS, issuer and
  API connectivity. Restart both deployments after CA changes.
- Repeat all five operations through both Routes, alternating identities.
  Check 401 without credentials and authenticated `/api/v1/targets` rejection
  (501 at the allowlist; scoped gates return 400 first).
  Include repeated selectors and verify provider-only and unclassified
  metadata never reach infrastructure admins. Verify the ACM provider gate
  returns only `visibility=~"platform|provider"`, never unclassified data.
- Verify the hub evaluates cross-cluster joins: query a join of one
  series from each of two managed clusters on the identity labels and
  confirm the result.
- Verify OSAC rules coexist: add one OSAC-prefixed rule group through
  the documented mechanism and confirm the default groups and any
  other teams' groups remain present and evaluating.

Gates: task 1 (ACM-mode prerequisite values) and task 6 (both admin
gates routed to MCO).

### A3. Placement to cluster identity and resource labels

What the documentation supports is thin:

- The pages read show federated series carry cluster identity labels:
  the custom-rules example groups by `$labels.cluster` and
  `$labels.clusterID`, and the relabel example drops labels named
  `managed_cluster` and `id`.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_mcoa_relabel
- No page read maps an OSAC `ComputeInstance` placement to the ACM
  cluster identity, documents the label names on KubeVirt VM, PVC or
  hosted-control-plane families, or mentions federation renames such
  as `exported_namespace`. Nothing may be inferred from resource names.

UNVERIFIED, needs the approved sandbox. A future engineer:

- Takes a real `ComputeInstance`, resolves its VM reference and hosting
  cluster from the placement source, and locates the corresponding hub
  series. Records the authoritative mapping from the OSAC placement to
  a stable ACM cluster ID (`cluster`, `clusterID`, `managed_cluster`
  or another label) and the actual label names on the VM, PVC and
  hosted-control-plane metric families.
- Compares source-side labels with hub-side labels for the same series
  and records any federation renames, specifically checking for
  `exported_namespace`.
- Repeats both steps for a PVC and a hosted control plane, and for two
  clusters hosting identically named VMs to prove the identity labels
  separate them.

Gates: task 3 (`ResourceKey` and exporter labels), task 4
(`workload_cluster_id` normalization and federation profiles) and
task 5 (join keys in the recording rules).

#### Inventory exporter acceptance (UNVERIFIED)

On each VM target and HyperShift host, compare
`oc get clusterversion version -o jsonpath='{.spec.clusterID}'` with the
corresponding MCO `clusterID` on an actual resource sample and with
`status.virtualMachineReference.hostingClusterID` or
`status.clusterReference.hostingClusterID` on the management CR. Never use
the guest ID or a runtime alias. The target operator credential needs `get`
on `config.openshift.io/clusterversions` named `version`. An unreadable
identity suppresses ownership; Volume has no verified PVC target and is
therefore omitted. Verify again after target replacement. In ACM mode the
operator refreshes `targetObservedAt` (Unix seconds) every 20s. Interrupt
target reads while management relists succeed: after 60s neither VM nor
hosted-cluster ownership should remain. Check both clocks are synchronized;
missing and future observations are rejected.

Before enabling joins, check the COO pods in `osac-observability` match
`app.kubernetes.io/name=prometheus,prometheus=osac-applications`. Check
`up{job="inventory-exporter"}` is 1, resource `namespace` survives without
an `exported_` prefix, and `resource_uid` matches the workload, not its CR.
Compare two identically named VMs on separate targets. Via pod port-forward
on 8080 check `/healthz` reports the oldest successful inventory refresh
before the first scrape. With inventory reads interrupted for over 30s,
expect 503 there and no `/metrics` ownership samples. Check recovery on
relist. Accept owner families only from this dedicated job and Service,
never from application jobs, including during federation.

### A4. Collection profile baseline

What the documentation supports:

- The default `PrometheusAgent` scrape interval is `300s` and can be
  overridden per `ScrapeConfig`; per-`ScrapeConfig`
  `metricRelabelings` and global `remoteWrite.writeRelabelConfigs` on
  the `PrometheusAgent` are the supported relabel points. Federation
  samples the source over time; the pages do not promise that every
  original scrape reaches the hub.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_mcoa_config_apis
- The legacy `observability-metrics-allowlist` custom resource can be
  converted to `ScrapeConfig` and `PrometheusRule` resources with the
  `allowlist-migration` tool.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/observe-obs_migrate_allowlist_mcoa
- The standalone baseline this migration must match or explicitly
  replace, from this repo's values: a 30s control-plane scrape
  interval, allow-all keep and drop lists with `visibility` stamped
  platform or provider, 365d retention at every resolution, receive
  replicationFactor 2 with the `replica` dedup label.
- Hub retention is UNVERIFIED. ACM 5.0 lists a known issue titled
  "Retention change causes data loss" (title only; its body was not
  read); the retention configuration of the target hub must be read and
  compared against the 365d default before any cutover, and a mismatch
  is a decision, not a silent reduction.
  https://docs.redhat.com/en/documentation/red_hat_advanced_cluster_management_for_kubernetes/5.0/whats_new-acm_retention_change

UNVERIFIED, needs the approved sandbox and the platform owners:

- Records the actual scrape and federation intervals, sample lag,
  dedup labels and retention: inspect the `MultiClusterObservability`
  CR and the deployed `PrometheusAgent` and `ScrapeConfig` resources,
  then measure end-to-end lag by comparing a source sample's timestamp
  with its first appearance in a hub query.
- Confirms which raw families must remain queryable by comparing the
  standalone collected families against hub series for representative
  application, VM, PVC, hosted-control-plane and bare-metal families.
- Obtains the explicit acceptances the plan requires before the
  dependent tasks start: acceptance of derived (attributed) families
  in place of raw-series parity, the visibility default for unknown
  series (proposed provider-only), and a history and rollback policy
  covering the 365d window. If raw-series parity is mandatory, the
  attribution approach must be revised before task 5.

Gates: tasks 2, 4, 5 and 7.

### ACM attribution rules

| Input | Provider-only recording | Unit |
| --- | --- | --- |
| `kubevirt_vmi_memory_resident_bytes` | `osac:vm_memory_resident_bytes` | bytes |
| `kubevirt_vmi_cpu_usage_seconds_total` | `osac:vm_cpu_usage_cores:rate5m` | cores |
| `kubelet_volume_stats_used_bytes` | `osac:volume_used_bytes` | bytes |

Each hub and workload federation profile explicitly scrapes every 15s,
not the 300s agent default. The inventory monitor also scrapes every 15s.
Check actual end-to-end ages stay below 60s at each evaluation and the
latest owner covers the raw timestamp; the default 300s would prevent
warm-up and leave too few samples for `rate` over five minutes.

Each minute, `osac:vm_owner:unique` and `osac:volume_owner:unique` require
one distinct owner (including UID when available) in the last minute per
workload cluster, namespace and name or persistentvolumeclaim. Six consecutive
observations of the same identity cover the five-minute rate window. Gaps,
conflicts and changes restart warm-up. Instant selectors honor stale markers;
the latest inventory timestamp must cover the newest raw sample. Gauges
use current samples; CPU
uses reset-aware rates before summing. PVC ownership is fixture-only until
inventory has trusted placement. No verified hosted-control-plane join or
host allocation history is available. Node samples are never distributed.

**UNVERIFIED — operator runbook.** Before registration confirm source timestamps
survive federation, inventory arrives at least once per minute, Thanos
deduplicates replica samples and the ruler can read earlier recordings.
Confirm raw names and keys against the catalog. In
`open-cluster-management-observability`, **operator merge is required**.
The OSAC-owned `osac-attribution-rules` ConfigMap is only an artifact.
Copy its `osac-attribution` group from `data["custom_rules.yaml"]` into
`groups` in `data["custom_rules.yaml"]` of `thanos-ruler-custom-rules`,
creating that ConfigMap if absent. Replace only the OSAC group on updates;
preserve every other group. Without this merge the rules do not load.
Check `observability-thanos-rule`'s rules API (`/api/v1/rules`) for the group,
all five rules healthy and advancing evaluation timestamps. After warm-up compare
`sum by (osac_tenant,osac_project) (osac:vm_memory_resident_bytes)` with known
VM totals. Stop inventory and verify new attributed samples cease while
raw samples continue; restore inventory and check warm-up again.
Run `bash osac-installer/scripts/test-observability-rules.sh` with Helm,
yq v4 and promtool for offline checks.

## Standalone-to-ACM cutover and rollback (live checks unverified)

Do not upgrade a standalone release to ACM in place, disable it as a migration
shortcut, or apply an offline render with pruning. Use a separate sandbox hub
and release. Helm live lookups reject legacy writers, standalone inventory and
PVCs in osac-observability; offline rendering cannot perform those checks.
The pre-upgrade hook also refuses an existing or unreadable Receive StatefulSet.
Neither check proves history is recoverable.

1. Freeze reconciliation. Save Helm values, revision, manifest, monitoring
   ConfigMaps, CA references, gate routes and datasource settings securely.
   Compare the old inventory with the proposed render and GitOps prune list.
   Record StatefulSet PVC retention, bound PV reclaim policies, snapshots,
   bucket lifecycle and restore owners. Require retained volumes and tested
   restores, retained bucket access and a working historical standalone gate.
   Do not prune, uninstall, delete buckets or reclaim PVCs. Reclamation requires
   a separate operator decision after the retention window and restore review.
2. With approval, exercise two managed virt-clusters with independent owners
   and known VM totals. Export HUB_CONTEXT, CONTEXT_A, CONTEXT_B, HTTPS API
   bases MCO_URL, PLATFORM_URL and PROVIDER_URL (before `/api/v1`), and
   MCO_AUTH, PLATFORM_AUTH, PROVIDER_AUTH as paths to separate protected curl
   header files for the auditor and two personas. Use trusted TLS roots.
   Set EXPECTED_OWNERS to the independently verified complete JSON array of
   provider label sets, for example
   `[{"osac_tenant":"org-a","osac_project":"one"},{"osac_tenant":"org-b"}]`
   (omit the project key when absent). Set HISTORY_TIME to a Unix timestamp
   before a known ownership transfer,
   MAX_LAG_SECONDS to the agreed bound, RAW_QUERY to the equivalent raw VM
   total scoped to the two clusters, and CAPACITY_QUERY to the deployment's
   ingestion rate expression. Run `bash osac-installer/scripts/test-observability-acm.sh`
   from the repository root; repeat with rule evaluation duration as CAPACITY_QUERY.
   Compare both to baseline and agreed limits. Inspect generated Prometheus and
   agent destinations for duplicate writes even under different names. Compare
   raw and derived totals at aligned times, check source-to-hub lag as well as
   rule freshness, and confirm old samples retain their original tenant/project.
   Check missing, stale and conflicting ownership suppress attribution.
3. In Perses use each admin's own effective identity through its gate only.
   Compare panels and direct instant/range queries, grouping, label values,
   series and metadata against the persona allowlist. Check forbidden families,
   anonymous and tenant access cannot reveal restricted data or bypass the gate
   via another datasource. Never configure a shared privileged datasource.
   Missing evidence, unexpected visibility or discontinuity blocks retirement.
4. Only after replacement collection and ownership continuity are verified,
   compare both `osac` entries with the saved release and confirm exclusive
   ownership and the exact prior stamper URL. Stop on ambiguity. In an approved
   one-off in-cluster Job with get/update on only the two monitoring ConfigMaps,
   run `/remote-write-config` with `OBSERVABILITY_ENABLED=false`,
   `OBS_RECEIVE_URL` set to that exact URL and
   `OBS_ACM_CUTOVER=replacement-and-ownership-verified`. This is an operator
   attestation, not automatic discovery. Updates are sequential; inspect both
   after any interruption. Repeating cleanup is safe. Keep old storage online.
5. Rehearse rollback: restore the original standalone values and enabled
   remote-write Job against the retained stack, reconcile the saved writer
   settings without overwriting concurrent changes, and restore the old gate
   routes and Perses datasource. Verify both fresh samples and pre-cutover
   history with each persona before resuming reconciliation. Leave shared
   ACM resources untouched. Record evidence and unresolved checks separately.
