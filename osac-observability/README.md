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
- UWM must be enabled on the management cluster. OSAC enables it today by
  setting `enableUserWorkload` in `cluster-monitoring-config`
  (`openshift-monitoring`) and writing UWM config into
  `user-workload-monitoring-config` (`openshift-user-workload-monitoring`); see
  `cmd/remote-write-config`.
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
  and OSAC's own `osac_metering_*` provider families. The planned
  `osac_*_owner_info` attribution/exporter series does not yet exist in this
  repo; its name and allowlist entry are **DEFERRED (live)**.

### 2. mTLS query contract for the admin gate

- MCO tenant auth is **mTLS, not a bearer token**. The query path authenticates
  with a client certificate (MCO read-only-metrics identity, subject
  `grafana`) verified against the MCO serving CA. There is no projected
  service-account-token path; the gate must present a rotating client cert.
- Current state in this module: `internal/authgate` authenticates the
  *inbound* admin Routes with a bearer token and proxies to the in-cluster
  allowlist sidecar/Thanos Query; `internal/authgate/httpclient.go` configures
  only `RootCAs` (no client certificate). Pointing the gate's upstream at MCO
  and adding the rotating client-cert transport (key/cert mount, MCO serving CA
  as `RootCAs`) is new work for a later task. Wiring and cert rotation against
  the live MCO endpoint are **DEFERRED (live)**.
- The gate's query surface stays the five allowlisted Prometheus endpoints
  (`internal/allowlist` `DefaultSpecifiers`): `/api/v1/query`,
  `/api/v1/query_range`, `/api/v1/series`, `/api/v1/labels`, and
  `/api/v1/label/<name>/values`. The exact MCO tenant base path these map onto
  is **DEFERRED (live)**.

### 3. Placement → ACM cluster ID mapping and attribution labels

- Attribution is decided from series labels by `internal/stamper` against the
  `internal/inventory` snapshot. The labels keyed on are, in order:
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
- The stamper writes `osac_tenant` and `osac_project` (it strips any
  writer-supplied copies first). The **stable ACM cluster ID** that MCO uses to
  attribute a series to a managed cluster (ACM's `cluster`/`clusterID` label vs
  the OSAC hosted-cluster name in `status.clusterReference.hostedClusterName`,
  and any join through a ManagedCluster/placement) is **DEFERRED (live)**:
  confirm the authoritative mapping against a real `ComputeInstance`, its VM
  reference, and the corresponding hub metric.

### 4. Visibility stamp, baseline families, retention and dedup

- Every stored series carries a `visibility` label, stamped on the remote-write
  path by `internal/remotewrite`: default `platform`, overridden to `provider`
  for families matching the provider list (default `osac_metering_.*`). The
  query gate enforces it by injecting a `visibility="platform"` matcher for the
  infrastructure admin (`SCOPE_LABEL`/`SCOPE_VALUE` in `admin-proxies.yaml`);
  the cloud-provider-admin runs with scope unset and sees both classes.
- **Visibility-stamp-survival expectation:** a `visibility` label applied by a
  UWM ServiceMonitor `metricRelabelings` must survive forwarding into MCO
  unchanged, so the same provider/platform split holds on the MCO side.
  Confirming survival end to end, and recording any forward-path label renames
  (e.g. `exported_namespace`, `exported_job`), is **DEFERRED (live)**.
- First-stage collection policy keeps every scraped series (empty keep/drop
  lists in `cmd/remote-write-config`); per-family allow/drop lists arrive once
  the collection policy is decided.
- MCO scrape/forward intervals, ingestion lag, retention window, and the dedup
  replica labels MCO Thanos collapses on (e.g. dropping a `prometheus_replica`
  / `replica` label, as the UWM relabeling already does for
  `prometheus_replica`) are **DEFERRED (live)**.
