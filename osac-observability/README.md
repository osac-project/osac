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
checks them, confirms UWM is enabled, and verifies the MCO query endpoint
resolves.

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
- UWM must be enabled on the management cluster. OSAC enables it by setting
  `enableUserWorkload` in `cluster-monitoring-config` (`openshift-monitoring`);
  the pre-install gate requires it, and a post-install hook merges the key
  (that hook is added in a later task — the old `cmd/remote-write-config`
  write path that performed this has been removed).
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
  infrastructure admin (`SCOPE_LABEL`/`SCOPE_VALUE` in `admin-proxies.yaml`);
  the cloud-provider-admin runs with scope unset and sees both classes.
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
