#!/usr/bin/env bash

# Verifies the OSAC metrics wiring renders as designed for the single ACM
# Multicluster Observability mode: platform monitoring labels and scrape RBAC,
# the six plain-HTTP ServiceMonitors with their eight targets, the two HTTPS
# operator ServiceMonitors, the two admin query gates that point at MCO, and the
# disabled path producing none of them. ACM is the only backend, so no standalone
# Thanos store (Receive/Query/Store/Compactor/stamper/hashring/object-storage)
# and no remote-write Job may render, and missing ACM prerequisites must fail the
# render.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
CHART_DIR=$(cd -- "${SCRIPT_DIR}/../charts/osac" && pwd)
REPO_ROOT=$(cd -- "${SCRIPT_DIR}/../.." && pwd)
FULFILLMENT_CHART="${REPO_ROOT}/fulfillment-service/charts/service"
METERING_CHART="${REPO_ROOT}/osac-metering/charts/osac-metering"
OPERATOR_CHART="${REPO_ROOT}/osac-operator/charts/operator"
BMF_CHART="${REPO_ROOT}/bare-metal-fulfillment-operator/charts/operator"
HELM_BIN=${HELM_BIN:-helm}
TMP_DIR=$(mktemp -d)
trap 'rm -rf "${TMP_DIR}"' EXIT

COMMON_ARGS=(
  template osac "${CHART_DIR}"
  # Pin the release namespace so the assertions do not depend on the local
  # kubeconfig context.
  --namespace osac
  --values "${CHART_DIR}/ci/default-values.yaml"
  # Required once metering is enabled, which the scrape checks need.
  --set global.osacDeploymentId=observability-render
)
CRD_ARGS=(
  --api-versions monitoring.coreos.com/v1
  --api-versions monitoring.coreos.com/v1/ServiceMonitor
)
# One switch: global.observability reaches both the umbrella templates and the
# subcharts. Enabling it must not require a second --set.
OBS_ARGS=(
  --set global.observability.enabled=true
  # ACM Multicluster Observability is the only backend: the admin gates query
  # MCO. These are the names the render needs; the mTLS client-cert transport is
  # wired by a later task.
  --set global.observability.acm.queryURL=https://mco.example.com/api/metrics/v1/default
  --set global.observability.acm.queryCAConfigMap=mco-query-ca
  --set global.observability.acm.clientCertSecret.name=mco-client-cert
  # The chart refuses an empty image tag; these renders never pull.
  --set global.observability.services.metricsAuth.tag=test-metrics-auth
  # The OpenShift install shape: the service-ca controller creates the operator
  # metrics Secrets, so the operators serve HTTPS and their monitors render.
  --set operator.metrics.tls.enabled=true
  --set bmf.metrics.tls.enabled=true
  # The gate refuses an empty issuer; the render never reaches Keycloak.
  --set global.observability.keycloak.issuerUrl=https://keycloak.example.com/realms/osac
)
# Metering is always deployed (billing is not optional), so the scrape checks
# only switch its billing adapters on.
METERING_ARGS=(
  --set metering.echoAdapter.enabled=true
  --set metering.echoAdapter.image.repository=example/echo
  --set metering.echoAdapter.image.tag=v1
  --set metering.m360Adapter.enabled=true
  --set metering.m360Adapter.m360.apiUrl=https://m360.example.com
  --set metering.m360Adapter.m360.apiKeySecret=m360-key
)

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

require() {
  local file=$1
  local pattern=$2
  if ! grep -Fq -- "${pattern}" "${file}"; then
    echo "ERROR: expected ${pattern@Q} in ${file}" >&2
    exit 1
  fi
}

refuse() {
  local file=$1
  local pattern=$2
  if grep -Fq -- "${pattern}" "${file}"; then
    echo "ERROR: did not expect ${pattern@Q} in ${file}" >&2
    exit 1
  fi
}

expect_count() {
  local file=$1
  local pattern=$2
  local expected=$3
  local actual
  actual=$(grep -c -- "${pattern}" "${file}" || true)
  if [ "${actual}" != "${expected}" ]; then
    echo "ERROR: expected ${expected} occurrences of ${pattern@Q} in ${file}, found ${actual}" >&2
    exit 1
  fi
}

# Extract the documents of one kind so endpoint assertions cannot accidentally
# match unrelated objects in the umbrella render.
extract_kind() {
  local file=$1
  local kind=$2
  awk -v kind="${kind}" '
    /^---[[:space:]]*$/ {
      if (isKind) printf "%s", doc
      doc = ""
      isKind = 0
      next
    }
    { doc = doc $0 "\n" }
    /^kind: / { if ($0 == "kind: " kind) isKind = 1 }
    END { if (isKind) printf "%s", doc }
  ' "${file}"
}

# Extract one kind that also carries a namespace, so the checks cannot match a
# same-kind object owned by another component.
extract_kind_ns() {
  local file=$1
  local kind=$2
  local namespace=$3
  awk -v kind="${kind}" -v ns="${namespace}" '
    /^---[[:space:]]*$/ {
      if (isKind && isNs) printf "%s", doc
      doc = ""
      isKind = 0
      isNs = 0
      next
    }
    { doc = doc $0 "\n" }
    /^kind: / { if ($0 == "kind: " kind) isKind = 1 }
    /^  namespace: / { if ($0 == "  namespace: " ns) isNs = 1 }
    END { if (isKind && isNs) printf "%s", doc }
  ' "${file}"
}

# Extract one kind with one metadata name, so per-route and per-proxy
# assertions cannot match a sibling object of the same kind.
extract_kind_name() {
  local file=$1
  local kind=$2
  local name=$3
  awk -v kind="${kind}" -v name="${name}" '
    /^---[[:space:]]*$/ {
      if (isKind && isName) printf "%s", doc
      doc = ""
      isKind = 0
      isName = 0
      next
    }
    { doc = doc $0 "\n" }
    /^kind: / { if ($0 == "kind: " kind) isKind = 1 }
    /^  name: / { if ($0 == "  name: " name) isName = 1 }
    END { if (isKind && isName) printf "%s", doc }
  ' "${file}"
}

expect_render_failure() {
  local name=$1
  local expected=$2
  shift 2

  local error="${TMP_DIR}/${name}.stderr"
  echo "checking ${name} (expected failure)"
  if "${HELM_BIN}" "${COMMON_ARGS[@]}" "$@" >/dev/null 2>"${error}"; then
    fail "${name} unexpectedly rendered successfully"
  fi
  if ! grep -Fq -- "${expected}" "${error}"; then
    echo "ERROR: ${name} failed without the expected message ${expected@Q}" >&2
    cat "${error}" >&2
    exit 1
  fi
}

enabled="${TMP_DIR}/enabled.yaml"
echo "checking acm render"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" >"${enabled}"

enabled_sms="${TMP_DIR}/enabled-servicemonitors.yaml"
extract_kind "${enabled}" ServiceMonitor >"${enabled_sms}"
# Eight component monitors plus the inventory exporter's own.
expect_count "${enabled_sms}" '^kind: ServiceMonitor' 9
# UWM is the only collector: every ServiceMonitor must stay on the coreos
# API group, never the rhobs one a COO MonitoringStack would need; the count
# mirrors the kind count so one converted monitor fails the check.
expect_count "${enabled_sms}" 'apiVersion: monitoring.coreos.com/v1' \
  "$(grep -c '^kind: ServiceMonitor' "${enabled_sms}")"
refuse "${enabled_sms}" 'monitoring.rhobs'
for job in \
  fulfillment-grpc-server \
  fulfillment-rest-gateway \
  fulfillment-controller \
  fulfillment-event-publisher \
  fulfillment-console-proxy \
  osac-metering \
  osac-operator \
  bmf-operator \
  inventory-exporter; do
  require "${enabled_sms}" "replacement: ${job}"
done
require "${enabled_sms}" 'targetLabel: job'
require "${enabled_sms}" 'port: metrics'
require "${enabled_sms}" 'port: http'
require "${enabled_sms}" 'scheme: http'
require "${enabled_sms}" 'scheme: https'
require "${enabled_sms}" 'port: https'
require "${enabled_sms}" 'authorization:'
require "${enabled_sms}" 'name: osac-operator-metrics-scraper-token'
require "${enabled_sms}" 'name: bmf-operator-metrics-scraper-token'
require "${enabled_sms}" 'name: osac-observability-uwm-ca'
require "${enabled_sms}" 'key: service-ca.crt'
require "${enabled_sms}" 'path: /metrics'
# Helm rewrites .Chart.Name to the subchart alias, so the metering selector is
# "metering" here even though the chart's own name is osac-metering.
require "${enabled_sms}" 'app.kubernetes.io/name: metering'
expect_count "${enabled_sms}" 'interval: "30s"' 10
expect_count "${enabled_sms}" '^    - osac$' 8
for forbidden in insecureSkipVerify bearerTokenSecret basicAuth oauth2; do
  refuse "${enabled_sms}" "${forbidden}"
done

echo "checking the visibility stamp on every OSAC ServiceMonitor"
# Every scraped sample must carry a visibility label so the admin query gates
# can split platform from provider data. The default is platform; the
# provider-class families (global.observability.collection.providerOnlyMetrics,
# osac_metering_.*) are overridden to provider. A monitor missing the stamp would
# leak provider series to the infrastructure admin, so require both relabelings
# on every one of the ten scrape endpoints (the interval count above).
require "${enabled_sms}" 'targetLabel: visibility'
require "${enabled_sms}" 'replacement: platform'
require "${enabled_sms}" 'replacement: provider'
require "${enabled_sms}" 'sourceLabels: [__name__]'
require "${enabled_sms}" 'regex: "(osac_metering_.*)"'
# The platform default plus the provider override per endpoint: eight
# component endpoints with the metering override, the exporter's endpoint with
# the owner-info override.
expect_count "${enabled_sms}" 'targetLabel: visibility' 20
expect_count "${enabled_sms}" 'replacement: platform' 10
expect_count "${enabled_sms}" 'replacement: provider' 10
expect_count "${enabled_sms}" 'regex: "(osac_metering_.*)"' 9
expect_count "${enabled_sms}" 'regex: "(osac_(vm|volume|hosted_cluster)_owner_info)"' 1
# Only the inventory exporter may publish the owner-info families; every
# application endpoint drops them at scrape time so a spoofed application
# series can never reach MCO as ownership.
expect_count "${enabled_sms}" 'action: drop' 9
expect_count "${enabled_sms}" 'regex: osac_(vm|volume|hosted_cluster)_owner_info' 9
# The exporter's join key must survive the scrape, or the hub rules cannot
# attribute anything to a tenant.
require "${enabled_sms}" 'honorLabels: true'

echo "checking the MCOA user-workload allowlist"
# The MCOA user-workload collector forwards only the families listed in the
# custom allowlist ConfigMap in open-cluster-management-observability; ACM
# merges that ConfigMap over its built-in default list, so the entries OSAC
# adds extend the forward set without dropping ACM's existing matches. The
# ConfigMap name and key are parameterized (the exact live shape is deferred),
# so the assertions target the values, not one hardcoded shape.
allowlist_cm="${TMP_DIR}/mcoa-allowlist.yaml"
extract_kind_name "${enabled}" ConfigMap observability-metrics-custom-allowlist >"${allowlist_cm}"
require "${allowlist_cm}" 'name: observability-metrics-custom-allowlist'
require "${allowlist_cm}" 'namespace: open-cluster-management-observability'
require "${allowlist_cm}" 'uwl_metrics_list.yaml: |'
# The data key is a value (mcoa.allowlistKey), not a template literal: a
# sandbox-time shape fix changes values only.
allowlist_key_override="${TMP_DIR}/mcoa-allowlist-key.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" \
  --set global.observability.mcoa.allowlistKey=metrics_list.yaml \
  >"${allowlist_key_override}"
allowlist_key_cm="${TMP_DIR}/mcoa-allowlist-key-only.yaml"
extract_kind_name "${allowlist_key_override}" ConfigMap observability-metrics-custom-allowlist >"${allowlist_key_cm}"
require "${allowlist_key_cm}" 'metrics_list.yaml: |'
if grep -Fq 'uwl_metrics_list.yaml' "${allowlist_key_cm}"; then
  fail "mcoa.allowlistKey must control the allowlist data key"
fi
# Entries must render under "matches" with full __name__=~ selectors, never
# under "names": the MCOA operator wraps a names entry as an exact
# {__name__="<entry>"} selector, so wildcards match nothing and the family
# never forwards (found live on the sandbox cluster: only exact names
# forwarded). A matches entry is passed through verbatim, so a full selector
# forwards every matching series.
require "${allowlist_cm}" 'matches:'
refuse "${allowlist_cm}" '^names:'
# Every family the OSAC ServiceMonitors expose must be forwarded or the MCO
# side never sees it: the providers' own osac_ families...
for entry in \
  'osac_bcm_.*' \
  'osac_caas_.*' \
  'osac_fabric_.*' \
  'osac_metering_.*' \
  'osac_reference_.*'; do
  require "${allowlist_cm}" "- \"__name__=~\\\"${entry}\\\"\""
done
# ...the event publisher's and gRPC interceptor families, the console
# WebSocket and quota enforcement series, the generic DAO duration, the
# process_ series every /metrics endpoint serves, the controller runtime
# go_* series, and the owner-info attribution series Task 3 exports.
for entry in \
  'event_.*' \
  'inbound_.*' \
  'go_.*' \
  'process_.*' \
  'quota_.*' \
  'console_websocket_.*' \
  'db_operation_duration_seconds.*' \
  'rest_client_.*' \
  'controller_runtime_.*' \
  'workqueue_.*' \
  'osac_(vm|volume|hosted_cluster)_owner_info'; do
  require "${allowlist_cm}" "- \"__name__=~\\\"${entry}\\\"\""
done
# Additive: OSAC must never render ACM's built-in default allowlist name, which
# would replace ACM's existing matches instead of extending them.
refuse "${enabled}" 'name: observability-metrics-allowlist'

echo "checking user workload monitoring discovery"
require "${enabled}" 'name: osac-prometheus-scrape'
require "${enabled}" 'name: prometheus-user-workload'
require "${enabled}" 'namespace: openshift-user-workload-monitoring'
# The operators serve the service-CA certificate on 8443 and authenticate UWM
# with a dedicated token Secret.
require "${enabled}" 'serving-cert-secret-name: osac-operator-metrics-tls'
require "${enabled}" 'serving-cert-secret-name: bmf-operator-metrics-tls'
require "${enabled}" 'name: osac-operator-metrics-scraper'
require "${enabled}" 'name: bmf-operator-metrics-scraper'
require "${enabled}" 'osac-observability-uwm-ca'

echo "checking metering scrape target"
require "${enabled}" 'targetPort: health'
# The adapter ServiceMonitors derive their Prometheus job from the Service
# label, so assert the Services carry the component labels the relabel reads.
enabled_services="${TMP_DIR}/enabled-services.yaml"
extract_kind "${enabled}" Service >"${enabled_services}"
require "${enabled_services}" 'app.kubernetes.io/component: echo-adapter'
require "${enabled_services}" 'app.kubernetes.io/component: m360-adapter'
require "${enabled_sms}" '__meta_kubernetes_service_label_app_kubernetes_io_component'

echo "checking observability-only render keeps the billing adapters off"
default_render="${TMP_DIR}/default.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" "${OBS_ARGS[@]}" >"${default_render}"
default_sms="${TMP_DIR}/default-servicemonitors.yaml"
extract_kind "${default_render}" ServiceMonitor >"${default_sms}"
# Metering is deployed unconditionally, so its own target is present; only the
# adapter endpoint (derived from the Service component label) is absent. The
# inventory exporter renders in the observability namespace either way.
expect_count "${default_sms}" '^kind: ServiceMonitor' 9
require "${default_sms}" 'replacement: osac-metering'
require "${default_sms}" 'replacement: inventory-exporter'
refuse "${default_sms}" '__meta_kubernetes_service_label_app_kubernetes_io_component'
# The visibility stamp is present on every monitor regardless of the adapters.
require "${default_sms}" 'targetLabel: visibility'
expect_count "${default_sms}" 'replacement: platform' 9

echo "checking custom scrape interval"
interval="${TMP_DIR}/interval.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" \
  --set global.observability.collection.osacControlPlane=45s >"${interval}"
interval_sms="${TMP_DIR}/interval-servicemonitors.yaml"
extract_kind "${interval}" ServiceMonitor >"${interval_sms}"
expect_count "${interval_sms}" 'interval: "45s"' 10
expect_count "${interval_sms}" 'interval: "30s"' 0

echo "checking no standalone Thanos stack renders"
# ACM MCO is the only backend. None of the parent PRs' Thanos workloads,
# Services, object storage or remote-write Job may render; the admin gates are
# the only observability workloads left in the component namespace.
for name in thanos-receive thanos-compactor; do
  doc="${TMP_DIR}/absent-sts-${name}.yaml"
  extract_kind_name "${enabled}" StatefulSet "${name}" >"${doc}"
  if [ -s "${doc}" ]; then
    fail "standalone StatefulSet ${name} still renders"
  fi
done
for name in thanos-query thanos-store; do
  doc="${TMP_DIR}/absent-deploy-${name}.yaml"
  extract_kind_name "${enabled}" Deployment "${name}" >"${doc}"
  if [ -s "${doc}" ]; then
    fail "standalone Deployment ${name} still renders"
  fi
done
obs_services="${TMP_DIR}/obs-services.yaml"
extract_kind_ns "${enabled}" Service osac-observability >"${obs_services}"
for name in thanos-receive thanos-receive-headless thanos-store-headless \
  thanos-compactor-headless; do
  refuse "${obs_services}" "name: ${name}"
done
# The standalone Receive Service (remote write on 19291) is gone; the gate
# Services stay.
refuse "${obs_services}" 'port: 19291'
refuse "${obs_services}" 'name: remote-write'
svc_query="${TMP_DIR}/absent-service-thanos-query.yaml"
extract_kind_name "${enabled}" Service thanos-query >"${svc_query}"
if [ -s "${svc_query}" ]; then
  fail "standalone Service thanos-query still renders"
fi
require "${obs_services}" 'name: thanos-query-admin'
require "${obs_services}" 'name: thanos-query-admin-openshift'
# No object storage ConfigMap or Secret, and no remote-write Job.
objstore="${TMP_DIR}/object-storage-configmap.yaml"
extract_kind_name "${enabled}" ConfigMap thanos-object-storage >"${objstore}"
if [ -s "${objstore}" ]; then
  fail "the object-storage ConfigMap still renders"
fi
obs_secrets="${TMP_DIR}/obs-secrets.yaml"
extract_kind_ns "${enabled}" Secret osac-observability >"${obs_secrets}"
if [ -s "${obs_secrets}" ]; then
  fail "the observability render must not create a Secret"
fi
refuse "${enabled}" 'name: osac-observability-remote-write'
refuse "${enabled}" 'name: metrics-stamper'
refuse "${enabled}" 'bucket: "thanos"'

echo "checking the gate and exporter network policies"
obs_policies="${TMP_DIR}/obs-networkpolicies.yaml"
extract_kind_ns "${enabled}" NetworkPolicy osac-observability >"${obs_policies}"
# Two policies: the admin query gates and the inventory exporter.
expect_count "${obs_policies}" '^kind: NetworkPolicy' 2
require "${obs_policies}" 'name: thanos-query-auth-proxy'
require "${obs_policies}" 'network.openshift.io/policy-group: ingress'
require "${obs_policies}" 'port: 9092'
# Only the user workload Prometheus may scrape ownership off the exporter.
require "${obs_policies}" 'name: inventory-exporter'
require "${obs_policies}" 'kubernetes.io/metadata.name: openshift-user-workload-monitoring'
expect_count "${obs_policies}" 'port: 8080' 1
# The allowlist (9091) must not be admitted from anywhere else, or a pod can
# skip the gate by connecting to the pod IP.
refuse "${obs_policies}" 'port: 9091'
for policy in thanos-authorizer thanos-store thanos-receive \
  thanos-compactor metrics-stamper; do
  refuse "${obs_policies}" "name: ${policy}"
done

echo "checking the inventory exporter"
# The exporter is the only writer of ownership series: a Deployment in the
# observability namespace, scraped by its own UWM ServiceMonitor, with
# read-only inventory RBAC and its own ServiceAccount.
exporter="${TMP_DIR}/inventory-exporter.yaml"
extract_kind_name "${enabled}" Deployment inventory-exporter >"${exporter}"
require "${exporter}" 'name: inventory-exporter'
require "${exporter}" 'namespace: osac-observability'
require "${exporter}" '- /inventory-exporter'
require "${exporter}" 'serviceAccountName: inventory-exporter'
require "${exporter}" 'containerPort: 8080'
require "${exporter}" 'path: /healthz'
# One replica only: two exporters would publish identical ownership series
# that the hub join must still collapse, but a single writer keeps the lease
# renewal unambiguous.
expect_count "${exporter}" 'replicas: 1' 1
# The exporter never receives tenant credentials and never writes: its whole
# grant is get/list/watch on the three inventory kinds.
exporter_role="${TMP_DIR}/inventory-exporter-role.yaml"
extract_kind_name "${enabled}" ClusterRole osac-inventory-exporter >"${exporter_role}"
require "${exporter_role}" 'resources: ["clusterorders", "computeinstances", "volumes"]'
require "${exporter_role}" 'verbs: ["get", "list", "watch"]'
expect_count "${exporter_role}" 'verbs:' 1
require "${enabled}" 'name: inventory-exporter'

echo "checking the UWM enablement hook renders after install"
# The hook merges enableUserWorkload into the shared cluster-monitoring-config
# after the release objects exist. It must render when observability is
# enabled, and its RBAC must be exactly the one ConfigMap: get plus patch.
require "${enabled}" 'name: osac-observability-enable-uwm'
enable_uwm_jobs="${TMP_DIR}/enable-uwm-jobs.yaml"
extract_kind_name "${enabled}" Job osac-observability-enable-uwm >"${enable_uwm_jobs}"
require "${enable_uwm_jobs}" 'post-install,post-upgrade'
require "${enable_uwm_jobs}" 'enableUserWorkload'
# The shared ConfigMap is patched with a merge patch naming only config.yaml;
# no standalone remote-write entry or object-storage key may be written: the
# hook script carries no remoteWrite, no OSAC writer name and no bucket.
refuse "${enable_uwm_jobs}" 'remoteWrite'
refuse "${enable_uwm_jobs}" 'thanos'
refuse "${enable_uwm_jobs}" 'objectStorage'
enable_uwm_role="${TMP_DIR}/enable-uwm-role.yaml"
extract_kind_name "${enabled}" Role osac-observability-enable-uwm >"${enable_uwm_role}"
require "${enable_uwm_role}" 'resourceNames: ["cluster-monitoring-config"]'
require "${enable_uwm_role}" 'verbs: ["get", "patch"]'
# The grant is namespaced to openshift-monitoring and limited to the two
# ConfigMaps the hook reads or patches there: the shared UWM config and the
# scrape-CA source bundle, which lives in this namespace — a grant in the
# release namespace could never authorize that read.
require "${enable_uwm_role}" 'namespace: openshift-monitoring'
require "${enable_uwm_role}" 'resourceNames: ["serving-certs-ca-bundle"]'
require "${enable_uwm_role}" 'verbs: ["get"]'
refuse "${enable_uwm_role}" 'verbs: ["create"]'
# Helm must not own the RBAC after the run: the delete policy removes it with
# the hook whether it succeeded or failed.
require "${enable_uwm_role}" 'before-hook-creation,hook-succeeded,hook-failed'
# The hook also owns the scrape-CA ConfigMap both operator ServiceMonitors
# reference: a second Role in the release namespace reads the platform
# service-CA bundle and creates/patches the target, and the Job carries the
# source and target names.
scrape_ca_role="${TMP_DIR}/enable-uwm-scrape-ca-role.yaml"
extract_kind_name "${enabled}" Role osac-observability-enable-uwm-scrape-ca >"${scrape_ca_role}"
require "${scrape_ca_role}" 'namespace: osac'
# Only the release-namespace actions live here: the target ConfigMap and the
# unrestricted-by-name create. The source bundle is read in
# openshift-monitoring, so its get must not appear in this Role.
require "${scrape_ca_role}" 'resourceNames: ["osac-observability-uwm-ca"]'
require "${scrape_ca_role}" 'verbs: ["get", "patch"]'
refuse "${scrape_ca_role}" 'resourceNames: ["serving-certs-ca-bundle"]'
require "${enable_uwm_jobs}" 'name: OBS_CA_CONFIGMAP_NAME'
require "${enable_uwm_jobs}" 'value: serving-certs-ca-bundle'
require "${enable_uwm_jobs}" 'name: OBS_SM_CA_NAMESPACE'
require "${enable_uwm_jobs}" 'value: osac'
require "${enable_uwm_jobs}" 'value: osac-observability-uwm-ca'
# The hook certifies the document without a YAML parser: the script must not
# import one, or the Job fails on the cli image.
refuse "${enable_uwm_jobs}" 'import yaml'

echo "checking the observability gate renders before install"
require "${enabled}" 'name: osac-observability-preflight'
enabled_jobs="${TMP_DIR}/enabled-jobs.yaml"
extract_kind "${enabled}" Job >"${enabled_jobs}"
require "${enabled_jobs}" 'name: osac-observability-preflight'
require "${enabled_jobs}" 'pre-install,pre-upgrade'
# The gate validates the ACM query contract: the MCO query URL, its serving CA
# ConfigMap and the mTLS client-certificate Secret.
require "${enabled_jobs}" 'name: OBS_ACM_QUERY_URL'
require "${enabled_jobs}" 'value: "https://mco.example.com/api/metrics/v1/default"'
require "${enabled_jobs}" 'name: OBS_ACM_CA_CONFIGMAP'
require "${enabled_jobs}" 'value: "mco-query-ca"'
require "${enabled_jobs}" 'name: OBS_ACM_CERT_SECRET'
require "${enabled_jobs}" 'value: "mco-client-cert"'
# Helm must not own the component namespace: a rendered Namespace object makes
# the upgrade that disables observability delete the namespace and the admin's
# Secret. The gate creates it instead, then requires the ACM prerequisites on
# every install, including the first one.
enabled_namespaces="${TMP_DIR}/enabled-namespaces.yaml"
extract_kind "${enabled}" Namespace >"${enabled_namespaces}"
refuse "${enabled_namespaces}" 'name: osac-observability'
require "${enabled_jobs}" 'oc create namespace "${namespace}"'
require "${enabled_jobs}" 'oc get configmap "${ca_configmap}"'
require "${enabled_jobs}" 'oc get secret "${cert_secret}"'
preflight_role="${TMP_DIR}/preflight-clusterrole.yaml"
extract_kind_name "${enabled}" ClusterRole osac-observability-preflight >"${preflight_role}"
require "${preflight_role}" 'resourceNames: ["osac-observability"]'
require "${preflight_role}" 'verbs: ["get"]'
require "${preflight_role}" 'resourceNames: ["mco-query-ca"]'
# The gate no longer reads cluster-monitoring-config (the enable-uwm hook owns
# that ConfigMap), so the preflight grant must not carry it.
refuse "${preflight_role}" 'cluster-monitoring-config'
require "${preflight_role}" 'resourceNames: ["mco-client-cert"]'
# create cannot be restricted by resourceNames, so the grant is a hook-only
# ClusterRole that Helm deletes whether the gate succeeds or fails.
require "${preflight_role}" 'verbs: ["create"]'
require "${preflight_role}" 'before-hook-creation,hook-succeeded,hook-failed'

echo "checking the admin query routes and proxies"
# The Routes take their hosts from global.clusterDomain, which the baseline
# render deliberately leaves empty, so render one revision with the domain set.
admin="${TMP_DIR}/admin.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" "${OBS_ARGS[@]}" \
  --set global.clusterDomain=apps.example.com >"${admin}"
admin_routes="${TMP_DIR}/admin-routes.yaml"
extract_kind_ns "${admin}" Route osac-observability >"${admin_routes}"
# Exactly one Route per admin path: a second Route to the query tier would
# expose the unrestricted API beside the allowlisted one.
expect_count "${admin_routes}" '^kind: Route' 2
for route in thanos-query-admin thanos-query-admin-openshift; do
  route_doc="${TMP_DIR}/route-${route}.yaml"
  extract_kind_name "${admin}" Route "${route}" >"${route_doc}"
  require "${route_doc}" "name: ${route}"
  require "${route_doc}" 'host: '"${route}"'-osac-observability.apps.example.com'
  # Each Route reaches its own proxy Service.
  expect_count "${route_doc}" '^    name: '"${route}"'$' 1
done
expect_count "${admin_routes}" '^    name: thanos-query$' 0

# The proxies listen behind their Service, and the Service exposes 9091 while
# the container port stays the proxy's own.
for route in thanos-query-admin thanos-query-admin-openshift; do
  service_doc="${TMP_DIR}/service-${route}.yaml"
  extract_kind_name "${admin}" Service "${route}" >"${service_doc}"
  require "${service_doc}" "name: ${route}"
  require "${service_doc}" 'port: 9091'
  require "${service_doc}" 'targetPort: gate'
  require "${service_doc}" 'app.kubernetes.io/component: query-auth-proxy'
done

# Both proxies serve the same five-endpoint allowlist through one shared
# implementation, so both must mount the same ConfigMap.
for proxy in thanos-query-admin thanos-query-admin-openshift; do
  proxy_doc="${TMP_DIR}/deployment-${proxy}.yaml"
  extract_kind_name "${enabled}" Deployment "${proxy}" >"${proxy_doc}"
  require "${proxy_doc}" "name: ${proxy}"
  require "${proxy_doc}" 'osac.openshift.io/observability-role: query-auth-proxy'
  require "${proxy_doc}" '- name: query-auth-gate'
  require "${proxy_doc}" '- /query-auth-gate'
  require "${proxy_doc}" '- name: query-allowlist'
  require "${proxy_doc}" '- /query-allowlist'
  require "${proxy_doc}" 'name: osac-observability-query-allowlist'
  # The allowlist sidecar forwards the authorised request to the MCO query
  # endpoint, not to an in-cluster Thanos Query.
  require "${proxy_doc}" 'value: https://mco.example.com/api/metrics/v1/default'
  # The MCO hop is mTLS: the CA and the client key pair are mounted read-only,
  # the environment names all three files, and no token projection remains.
  require "${proxy_doc}" 'name: UPSTREAM_CA_FILE'
  require "${proxy_doc}" 'value: /etc/mco/ca.crt'
  require "${proxy_doc}" 'name: UPSTREAM_CERT_FILE'
  require "${proxy_doc}" 'value: /etc/mco/tls.crt'
  require "${proxy_doc}" 'name: UPSTREAM_KEY_FILE'
  require "${proxy_doc}" 'value: /etc/mco/tls.key'
  require "${proxy_doc}" 'mountPath: /etc/mco'
  require "${proxy_doc}" 'name: "mco-query-ca"'
  require "${proxy_doc}" 'name: "mco-client-cert"'
  require "${proxy_doc}" 'path: ca.crt'
  require "${proxy_doc}" 'key: "tls.crt"'
  require "${proxy_doc}" 'key: "tls.key"'
  refuse "${proxy_doc}" 'serviceAccountToken'
  refuse "${proxy_doc}" 'thanos-query.osac-observability.svc.cluster.local'
  refuse "${proxy_doc}" 'oauth2-proxy'
  refuse "${proxy_doc}" 'ose-oauth-proxy'
done
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: "cloud-provider-admin"'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" \
  'value: "osac-cloud-infrastructure-admins"'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: keycloak'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" \
  'value: "https://keycloak.example.com/realms/osac"'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: openshift'
# Every arm is scoped: the infrastructure admin sees the platform visibility
# class alone, the provider admin both classified classes and never an
# unclassified series.
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'name: SCOPE_LABEL'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: visibility'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: platform'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'name: SCOPE_LABEL'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: visibility'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: "platform|provider"'

# The allowlist is the whole admin API surface: one entry per documented
# endpoint and nothing else.
allowlist="${TMP_DIR}/allowlist-configmap.yaml"
extract_kind_name "${enabled}" ConfigMap osac-observability-query-allowlist >"${allowlist}"
expect_count "${allowlist}" '^    /api/v1/' 5
for endpoint in \
  '/api/v1/query' \
  '/api/v1/query_range' \
  '/api/v1/series' \
  '/api/v1/labels' \
  '/api/v1/label/<name>/values'; do
  require "${allowlist}" "${endpoint}"
done
# A directory mount of /etc/query-allowlist yields one file per key, so the key
# must be exactly the name ALLOWLIST_FILE reads. A rename on either side would
# leave the sidecar reading a missing file, which is now a startup error.
require "${allowlist}" '  endpoints.txt: |'
refuse "${allowlist}" '  endpoints: |'
for proxy in thanos-query-admin thanos-query-admin-openshift; do
  require "${TMP_DIR}/deployment-${proxy}.yaml" \
    'value: /etc/query-allowlist/endpoints.txt'
  require "${TMP_DIR}/deployment-${proxy}.yaml" \
    'mountPath: /etc/query-allowlist'
done

echo "checking disabled render"
disabled="${TMP_DIR}/disabled.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" >"${disabled}"
disabled_sms="${TMP_DIR}/disabled-servicemonitors.yaml"
extract_kind "${disabled}" ServiceMonitor >"${disabled_sms}"
expect_count "${disabled_sms}" '^kind: ServiceMonitor' 0
# The namespace check must look only at Namespace documents because other
# components' resources may carry the same string.
disabled_ns="${TMP_DIR}/disabled-namespace.yaml"
extract_kind "${disabled}" Namespace >"${disabled_ns}"
refuse "${disabled_ns}" 'name: osac-observability'
refuse "${disabled}" 'name: osac-prometheus-scrape'
# Disabling observability removes the scrapes and their Prometheus RBAC, but the
# operators keep serving HTTPS metrics on 8443 whenever the platform provides
# the service-ca Secret. That flag is independent of the observability switch,
# so render the disabled shape with it on and check both operators.
disabled_tls="${TMP_DIR}/disabled-tls.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" \
  --set operator.metrics.tls.enabled=true \
  --set bmf.metrics.tls.enabled=true >"${disabled_tls}"
require "${disabled_tls}" '--metrics-bind-address=:8443'
require "${disabled_tls}" 'serving-cert-secret-name: osac-operator-metrics-tls'
require "${disabled_tls}" 'serving-cert-secret-name: bmf-operator-metrics-tls'
# Without it the operators start over plain HTTP rather than waiting forever
# for a Secret a cluster without the service-ca controller never creates.
require "${disabled}" '--metrics-bind-address=:8080'
refuse "${disabled}" 'serving-cert-secret-name: osac-operator-metrics-tls'
refuse "${disabled}" 'serving-cert-secret-name: bmf-operator-metrics-tls'
refuse "${disabled}" 'name: osac-operator-metrics-scraper'
refuse "${disabled}" 'name: bmf-operator-metrics-scraper'

echo "checking the disabled render keeps no observability resource"
for name in thanos-receive thanos-store thanos-compactor \
  osac-observability-preflight osac-observability-enable-uwm \
  thanos-query-admin thanos-query-admin-openshift \
  osac-observability-query-allowlist osac-observability-admin-credentials \
  inventory-exporter; do
  refuse "${disabled}" "name: ${name}"
done
refuse "${disabled}" 'namespace: osac-observability'
# A fresh disabled install must not touch openshift-monitoring.
refuse "${disabled}" 'name: osac-observability-remote-write'
refuse "${disabled}" 'namespace: openshift-monitoring'
# No forward allowlist when the feature is off.
refuse "${disabled}" 'name: observability-metrics-custom-allowlist'

echo "checking monitoring CRD guard"
no_crd="${TMP_DIR}/no-crd.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" >"${no_crd}"
no_crd_sms="${TMP_DIR}/no-crd-servicemonitors.yaml"
extract_kind "${no_crd}" ServiceMonitor >"${no_crd_sms}"
expect_count "${no_crd_sms}" '^kind: ServiceMonitor' 0
require "${no_crd}" 'name: osac-observability'
require "${no_crd}" 'name: osac-prometheus-scrape'

echo "checking the top-level observability key is rejected"
# global.observability is the only switch; a second top-level object would give
# the wizard a control that does nothing. The schema accepts the key only as the
# internal dependency alias, so Helm 4 reports "at '/observability': additional
# properties 'enabled' not allowed" while Helm 3 says "Additional property
# observability is not allowed"; match either phrasing.
top_level="${TMP_DIR}/top-level.stderr"
if "${HELM_BIN}" "${COMMON_ARGS[@]}" --set observability.enabled=true >/dev/null 2>"${top_level}"; then
  fail "a top-level observability key unexpectedly rendered"
fi
if ! grep -Eq "([Aa]dditional propert(y|ies).*['\"]?observability['\"]?.*not allowed|at '/observability'.*[Aa]dditional propert)" "${top_level}"; then
  echo "ERROR: top-level observability was not rejected by the schema" >&2
  cat "${top_level}" >&2
  exit 1
fi

echo "checking component serviceMonitor defaults stay off"
for chart in "${FULFILLMENT_CHART}" "${METERING_CHART}"; do
  values="${TMP_DIR}/$(basename "${chart}")-values.yaml"
  "${HELM_BIN}" show values "${chart}" >"${values}"
  block=$(awk '/^serviceMonitor:/{f=1} f && /^[^[:space:]#]/ && !/^serviceMonitor:/{exit} f' "${values}")
  if [ -z "${block}" ]; then
    fail "no serviceMonitor block in the values of ${chart}"
  fi
  if ! printf '%s\n' "${block}" | grep -Eq '^  enabled: false$'; then
    echo "ERROR: serviceMonitor.enabled must default to false in ${chart}:" >&2
    printf '%s\n' "${block}" >&2
    exit 1
  fi
done

echo "checking operator ServiceMonitor overrides are gone"
for chart in "${OPERATOR_CHART}" "${BMF_CHART}"; do
  values="${TMP_DIR}/$(basename "${chart}")-values.yaml"
  "${HELM_BIN}" show values "${chart}" >"${values}"
  block=$(awk '/^serviceMonitor:/{f=1} f && /^[^[:space:]#]/ && !/^serviceMonitor:/{exit} f' "${values}")
  if [ -z "${block}" ]; then
    fail "no serviceMonitor block in the values of ${chart}"
  fi
  if printf '%s\n' "${block}" | grep -Eq '^  enabled:'; then
    echo "ERROR: serviceMonitor.enabled must not exist in ${chart}; UWM is the only supported scrape path:" >&2
    printf '%s\n' "${block}" >&2
    exit 1
  fi
done

echo "checking invalid scrape interval rejection"
# Skip schema validation here: the schema pattern rejects an empty string first,
# so this exercises osac.validateValues and proves an empty interval is not
# silently rewritten to the 30s default.
expect_render_failure empty-interval \
  'global.observability.collection.osacControlPlane must be a positive Prometheus duration' \
  --skip-schema-validation \
  "${OBS_ARGS[@]}" \
  --set global.observability.collection.osacControlPlane=
expect_render_failure zero-interval \
  'must be a positive Prometheus duration' \
  "${OBS_ARGS[@]}" \
  --set global.observability.collection.osacControlPlane=0s
expect_render_failure malformed-interval \
  'does not match pattern' \
  "${OBS_ARGS[@]}" \
  --set global.observability.collection.osacControlPlane=30x

echo "checking missing ACM prerequisites fail the render"
echo "checking spoke platform collection (acm-platform-collection)"
# Spoke platform metrics are the non-UWM path: the MCOA platform collector
# federates each managed cluster's platform Prometheus through per-role
# ScrapeConfigs, which ACM 5.0 wires when the ScrapeConfig carries the
# platform-metrics-collector component label. An unbound role renders nothing:
# an empty clusterIDs profile selects no cluster, and an empty family filter
# must not be readable as "collect everything".
SPOKE_CRD_ARGS=(
  --api-versions cluster.open-cluster-management.io/v1beta1/Placement
  --api-versions monitoring.rhobs/v1alpha1/ScrapeConfig
)
spoke="${TMP_DIR}/spoke.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${SPOKE_CRD_ARGS[@]}" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" \
  --set 'global.observability.acm.collection.clusterIDs.virt={11111111-1111-1111-1111-111111111111,22222222-2222-2222-2222-222222222222}' \
  --set 'global.observability.acm.collection.clusterIDs.caas={33333333-3333-3333-3333-333333333333}' \
  --set 'global.observability.acm.collection.platformProfiles.virt={kubevirt_vmi_.*,kubelet_volume_stats_.*,kube_persistentvolumeclaim_.*}' \
  >"${spoke}"
# No profile is bound by default, so the baseline render keeps the fleet
# collection untouched: no ScrapeConfig, no Placement.
refuse "${enabled}" 'kind: ScrapeConfig'
refuse "${enabled}" 'kind: Placement'
refuse "${disabled}" 'kind: ScrapeConfig'
refuse "${disabled}" 'kind: Placement'
refuse "${spoke}" 'name: osac-bmaas'
python3 - "${spoke}" <<'PY'
import re
import sys
import yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]


def fail(message):
    print(f"ERROR: {message}", file=sys.stderr)
    sys.exit(1)


placements = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "Placement"}
scrapes = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "ScrapeConfig"}
if set(placements) != {
    "osac-virt-11111111-1111-1111-1111-111111111111",
    "osac-virt-22222222-2222-2222-2222-222222222222",
    "osac-caas-33333333-3333-3333-3333-333333333333",
}:
    fail(f"unexpected placement names: {sorted(placements)}")
if set(scrapes) != set(placements):
    fail(f"ScrapeConfig and Placement names must match, got {sorted(scrapes)}")

for name, placement in placements.items():
    labels = placement["spec"]["predicates"][0]["requiredClusterSelector"]["labelSelector"]["matchLabels"]
    role = "virt" if "virt" in name else "caas"
    expected = {
        "clusterID": name.split("-", 2)[2],
        f"osac.openshift.io/metrics-{role}": "true",
    }
    if labels != expected:
        fail(f"{name}: selector {labels} != {expected}")
    # A tenant cluster is never a collection target: local-cluster must not
    # be an alternative selector on any spoke placement.
    if "local-cluster" in labels:
        fail(f"{name}: spoke placement selects local-cluster")
    spec = scrapes[name]["spec"]
    if spec.get("metricsPath") != "/federate":
        fail(f"{name}: metricsPath {spec.get('metricsPath')} != /federate")
    if "staticConfigs" in spec or "scrapeClass" in spec:
        fail(f"{name}: OSAC must not override the platform collector's "
             "scrapeClass/targets (ACM default jobs stay untouched)")
    if "jobName" not in spec:
        fail(f"{name}: jobName is required by the MCOA platform collector")
    matches = spec["params"]["match[]"]
    if not matches:
        fail(f"{name}: an empty match[] must never render")
    component = scrapes[name]["metadata"]["labels"]["app.kubernetes.io/component"]
    if component != "platform-metrics-collector":
        fail(f"{name}: component label {component} != platform-metrics-collector")
    # The MCOA bridge: without this annotation the addon never binds the
    # ScrapeConfig to the placement in the ClusterManagementAddOn
    # installStrategy and no spoke collector renders for it.
    ann = scrapes[name]["metadata"].get("annotations", {}).get(
        "observability.open-cluster-management.io/placements")
    expected_ann = f"open-cluster-management-observability/{name}"
    if ann != expected_ann:
        fail(f"{name}: placements annotation {ann!r} != {expected_ann!r}")

# One explicit POC selection per role: the families come from values, not a
# hidden default, and the default render selected nothing.
virt_match = scrapes["osac-virt-11111111-1111-1111-1111-111111111111"]["spec"]["params"]["match[]"][0]
if "kubevirt_vmi_" not in virt_match:
    fail(f"virt profile lost its families: {virt_match}")
if "hypershift" in virt_match:
    fail("virt profile must not collect the CaaS profile's families")
caas_match = scrapes["osac-caas-33333333-3333-3333-3333-333333333333"]["spec"]["params"]["match[]"][0]
if "hypershift" not in caas_match:
    fail(f"caas profile lost its families: {caas_match}")


# The COO authz stopgap: a hub-bound ClusterRole granting the addon-manager
# the authorization.observability.openshift.io permissions COO 1.5+ enforces,
# bound to the addon-manager SA. Released MCOA builds predate the policy.
authz_roles = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "ClusterRole"
               if d["metadata"]["name"] == "multicluster-observability-addon-manager-coo-authz"}
authz_bindings = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "ClusterRoleBinding"
                  if d["metadata"]["name"] == "multicluster-observability-addon-manager-coo-authz"}
if not authz_roles:
    fail("COO authz ClusterRole missing from the spoke render")
rule = authz_roles["multicluster-observability-addon-manager-coo-authz"]["rules"][0]
if rule["apiGroups"] != ["authorization.observability.openshift.io"] or \
   sorted(rule["resources"]) != ["prometheusagents", "prometheusagents/crossnamespace"] or \
   sorted(rule["verbs"]) != ["create", "delete", "update"]:
    fail(f"COO authz ClusterRole rules diverge from the upstream backport: {rule}")
if not authz_bindings:
    fail("COO authz ClusterRoleBinding missing from the spoke render")
subj = authz_bindings["multicluster-observability-addon-manager-coo-authz"]["subjects"][0]
if subj != {"kind": "ServiceAccount", "name": "multicluster-observability-addon-manager",
            "namespace": "open-cluster-management-observability"}:
    fail(f"COO authz binding subject wrong: {subj}")


# Apply one profile's metricRelabelings to a spoofed sample the way Prometheus
# does, proving the spoke cannot smuggle attribution or visibility through.
def apply(spec, name):
    labels = {
        "__name__": name,
        "visibility": "provider",
        "osac_tenant": "attacker",
        "osac_project": "attacker",
        "osac_has_project": "true",
        "resource_uid": "spoofed",
        "workload_cluster_id": "spoofed",
        "clusterID": "spoofed",
        "cluster": "spoofed",
    }
    for rule in spec["metricRelabelings"]:
        action = rule.get("action", "replace")
        if action == "labeldrop":
            labels = {k: v for k, v in labels.items() if not re.fullmatch(rule["regex"], k)}
            continue
        source = ";".join(labels.get(k, "") for k in rule.get("sourceLabels", []))
        match = re.fullmatch(rule.get("regex", "(.*)"), source)
        if action == "drop" and match:
            return None
        if action == "keep" and not match:
            return None
        if match and action == "replace":
            labels[rule["targetLabel"]] = match.expand(
                rule.get("replacement", "$1").replace("$", "\\")
            )
    return labels


virt_spec = scrapes["osac-virt-11111111-1111-1111-1111-111111111111"]["spec"]
sample = apply(virt_spec, "kubevirt_vmi_memory_resident")
if sample is None:
    fail("virt platform family was dropped")
if sample.get("visibility") != "platform":
    fail(f"spoke-supplied visibility survived: {sample.get('visibility')}")
if sample.get("workload_cluster_id") != "11111111-1111-1111-1111-111111111111":
    fail(f"workload_cluster_id not normalized to the trusted UUID: {sample.get('workload_cluster_id')}")
for untrusted in ("osac_tenant", "osac_project", "osac_has_project", "resource_uid", "clusterID", "cluster"):
    if sample.get(untrusted):
        fail(f"spoke-supplied {untrusted} survived: {sample.get(untrusted)}")
if apply(virt_spec, "osac_vm_owner_info") is not None:
    fail("owner-info must never be collected from a spoke")
if apply(virt_spec, "osac_metering_some_total") is not None:
    fail("a hub/UWM family must not also be collected from a spoke")
if apply(virt_spec, "up") is None:
    fail("the spoke's own up family is platform data and must survive")
PY

# A tenant-cluster role key is rejected by the schema outright.
expect_render_failure tenant-role-not-selectable \
  "additional properties 'tenant' not allowed" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" \
  --set 'global.observability.acm.collection.clusterIDs.tenant={44444444-4444-4444-4444-444444444444}'
# An unbound role keeps rendering: only the bound roles' profiles deploy.
spoke_unbound="${TMP_DIR}/spoke-unbound.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${SPOKE_CRD_ARGS[@]}" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" \
  --set 'global.observability.acm.collection.clusterIDs.bmaas={55555555-5555-5555-5555-555555555555}' \
  >"${spoke_unbound}"
expect_count "${spoke_unbound}" '^kind: ScrapeConfig' 1
# An explicitly empty family list is not an "everything" selector: the spoke
# profile must not render at all, because an empty federate regex would match
# every series on the cluster.
spoke_empty="${TMP_DIR}/spoke-empty.yaml"
cat >"${TMP_DIR}/spoke-empty-values.yaml" <<'EOF'
global:
  observability:
    acm:
      collection:
        platformProfiles:
          bmaas: []
EOF
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${SPOKE_CRD_ARGS[@]}" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" \
  -f "${TMP_DIR}/spoke-empty-values.yaml" \
  --set 'global.observability.acm.collection.clusterIDs.bmaas={55555555-5555-5555-5555-555555555555}' \
  >"${spoke_empty}"
if grep -q 'kind: ScrapeConfig' "${spoke_empty}"; then
  fail "an empty platformProfiles role must render no ScrapeConfig"
fi
if grep -q 'kind: Placement' "${spoke_empty}"; then
  fail "an empty platformProfiles role must render no Placement"
fi
refuse "${spoke_unbound}" 'name: osac-virt'
refuse "${spoke_unbound}" 'name: osac-caas'
# The disabled render keeps no spoke collection resource.
refuse "${disabled}" 'kind: ScrapeConfig'

# ACM is the only backend, so the admin gates have no upstream without the MCO
# query URL, no trust without its CA, and no identity without the client cert.
# Each missing value fails the render with its own key named.
expect_render_failure missing-query-url \
  'global.observability.acm.queryURL' \
  "${OBS_ARGS[@]}" \
  --set global.observability.acm.queryURL=
expect_render_failure missing-query-ca \
  'global.observability.acm.queryCAConfigMap' \
  "${OBS_ARGS[@]}" \
  --set global.observability.acm.queryCAConfigMap=
expect_render_failure missing-client-cert \
  'global.observability.acm.clientCertSecret.name' \
  "${OBS_ARGS[@]}" \
  --set global.observability.acm.clientCertSecret.name=

echo "checking the schema carries only the ACM contract"
python3 - "${CHART_DIR}/values.schema.json" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    schema = json.load(handle)
props = schema["properties"]["global"]["properties"]["observability"]["properties"]


def fail(message):
    print(f"ERROR: {message}", file=sys.stderr)
    sys.exit(1)


# ACM is the only backend: the standalone subtrees must be gone.
for removed in ("thanos", "objectStorage", "stamper", "clusterRemoteWrite", "tenant"):
    if removed in props:
        fail(f"standalone schema subtree {removed!r} is still present")
acm = props.get("acm")
if not acm:
    fail("the acm schema subtree is missing")
for key in ("queryURL", "queryCAConfigMap", "clientCertSecret"):
    if key not in acm["properties"]:
        fail(f"acm.{key} is missing from the schema")
cert = acm["properties"]["clientCertSecret"]["properties"]
for key in ("name", "certKey", "keyKey"):
    if key not in cert:
        fail(f"acm.clientCertSecret.{key} is missing from the schema")
PY

echo 'Observability render checks passed.'
