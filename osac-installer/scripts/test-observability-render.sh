#!/usr/bin/env bash

# Verifies the OSAC metrics scrape wiring renders as designed: platform
# monitoring labels and scrape RBAC, the six plain-HTTP ServiceMonitors with
# their eight targets, the two HTTPS operator ServiceMonitors, the
# label-removal hooks, and the disabled path producing none of the scrapes.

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
  # Object storage is referenced by Secret name; the render only needs the
  # names, never key material.
  --set global.observability.objectStorage.secretName=thanos-object-storage
  --set global.observability.objectStorage.endpoint=https://s3.example.com
  --set global.observability.objectStorage.bucket=thanos
  --set global.observability.objectStorage.region=us-east-1
  # The chart refuses an empty image tag; these renders never pull.
  --set global.observability.services.metricsAuth.tag=test-metrics-auth
  --set global.observability.thanos.image.tag=test-thanos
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

reject() {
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
echo "checking enabled render"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" >"${enabled}"

# First-stage collection policy: the keep and drop lists render empty, which
# the remote-write hook reads as allow-all.
require "${enabled}" 'name: OBS_KEEP_METRIC_FAMILIES'
require "${enabled}" 'value: "[]"'
require "${enabled}" 'name: OBS_DROP_METRIC_FAMILIES'

enabled_sms="${TMP_DIR}/enabled-servicemonitors.yaml"
extract_kind "${enabled}" ServiceMonitor >"${enabled_sms}"
expect_count "${enabled_sms}" '^kind: ServiceMonitor' 8
for job in \
  fulfillment-grpc-server \
  fulfillment-rest-gateway \
  fulfillment-controller \
  fulfillment-event-publisher \
  fulfillment-console-proxy \
  osac-metering \
  osac-operator \
  bmf-operator; do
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
expect_count "${enabled_sms}" 'interval: "30s"' 9
expect_count "${enabled_sms}" '^    - osac$' 8
for forbidden in insecureSkipVerify bearerTokenSecret basicAuth oauth2; do
  reject "${enabled_sms}" "${forbidden}"
done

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
require "${enabled}" 'value: user-workload-monitoring-config'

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
# adapter endpoint (derived from the Service component label) is absent.
expect_count "${default_sms}" '^kind: ServiceMonitor' 8
require "${default_sms}" 'replacement: osac-metering'
reject "${default_sms}" '__meta_kubernetes_service_label_app_kubernetes_io_component'

echo "checking custom scrape interval"
interval="${TMP_DIR}/interval.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" \
  "${OBS_ARGS[@]}" "${METERING_ARGS[@]}" \
  --set global.observability.collection.osacControlPlane=45s >"${interval}"
interval_sms="${TMP_DIR}/interval-servicemonitors.yaml"
extract_kind "${interval}" ServiceMonitor >"${interval_sms}"
expect_count "${interval_sms}" 'interval: "45s"' 9
expect_count "${interval_sms}" 'interval: "30s"' 0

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

echo "checking the four Thanos workloads render with their replica counts"
for kind_name in \
  'StatefulSet:thanos-receive' \
  'Deployment:thanos-store' \
  'Deployment:thanos-query' \
  'StatefulSet:thanos-compactor'; do
  kind=${kind_name%%:*}
  name=${kind_name##*:}
  workload="${TMP_DIR}/${name}.yaml"
  extract_kind_ns "${enabled}" "${kind}" osac-observability >"${workload}"
  require "${workload}" "kind: ${kind}"
  require "${workload}" "name: ${name}"
done
require "${TMP_DIR}/thanos-receive.yaml" 'replicas: 2'
require "${TMP_DIR}/thanos-store.yaml" 'replicas: 2'
require "${TMP_DIR}/thanos-query.yaml" 'replicas: 2'
require "${TMP_DIR}/thanos-compactor.yaml" 'replicas: 1'

echo "checking remote write is served over TLS on the service-CA certificate"
thanos_services="${TMP_DIR}/thanos-services.yaml"
extract_kind_ns "${enabled}" Service osac-observability >"${thanos_services}"
require "${thanos_services}" 'name: thanos-receive'
require "${thanos_services}" 'service.beta.openshift.io/serving-cert-secret-name: thanos-receive-tls'
require "${thanos_services}" 'name: remote-write'
require "${thanos_services}" 'port: 19291'
require "${TMP_DIR}/thanos-receive.yaml" '--remote-write.server-tls-cert=/etc/thanos/tls/tls.crt'
require "${TMP_DIR}/thanos-receive.yaml" '--remote-write.server-tls-key=/etc/thanos/tls/tls.key'

echo "checking object storage is referenced by Secret name only"
require "${TMP_DIR}/thanos-receive.yaml" 'name: thanos-object-storage'
require "${TMP_DIR}/thanos-store.yaml" 'name: thanos-object-storage'
require "${TMP_DIR}/thanos-compactor.yaml" 'name: thanos-object-storage'
require "${enabled}" 'bucket: "thanos"'
# Thanos rejects an endpoint that carries a scheme or a path; the chart keeps the
# scheme in values and renders host:port.
require "${enabled}" 'endpoint: "s3.example.com"'
for forbidden in MINIO_ROOT_PASSWORD secret_key: access_key:; do
  reject "${enabled}" "${forbidden}"
done
# The prerequisite gate's embedded script names the two AWS variables it
# requires in the Secret; that is a check, not credential material. The three
# workloads that read the Secret must not carry either name at all.
for forbidden in AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY; do
  for workload in thanos-receive thanos-store thanos-compactor; do
    reject "${TMP_DIR}/${workload}.yaml" "${forbidden}"
  done
done
objstore="${TMP_DIR}/object-storage-configmap.yaml"
extract_kind_name "${enabled}" ConfigMap thanos-object-storage >"${objstore}"
# Without aws_sdk_auth Thanos ignores the pod credentials and falls back to
# anonymous access, so the bucket reads fail even though the Secret exists.
require "${objstore}" 'aws_sdk_auth: true'
reject "${objstore}" 'access_key'
reject "${objstore}" 'secret_key'
enabled_secrets="${TMP_DIR}/thanos-secrets.yaml"
extract_kind_ns "${enabled}" Secret osac-observability >"${enabled_secrets}"
if [ -s "${enabled_secrets}" ]; then
  fail "the observability render must not create a Secret"
fi

echo "checking replication, retention and downsampling flags"
require "${TMP_DIR}/thanos-receive.yaml" '--receive.replication-factor=2'
# Receive unquotes the value of --label, so the rendered argument carries the
# quotes; only $(POD_NAME) is expanded by the kubelet.
require "${TMP_DIR}/thanos-receive.yaml" '--label=replica="$(POD_NAME)"'
require "${TMP_DIR}/thanos-query.yaml" '--query.replica-label=replica'
require "${TMP_DIR}/thanos-compactor.yaml" '--retention.resolution-raw=365d'
require "${TMP_DIR}/thanos-compactor.yaml" '--downsampling.disable'
reject "${TMP_DIR}/thanos-compactor.yaml" '--retention.resolution-5m'
reject "${TMP_DIR}/thanos-compactor.yaml" '--retention.resolution-1h'

echo "checking seven network policies gate the store pods and the stamper"
enabled_policies="${TMP_DIR}/thanos-networkpolicies.yaml"
extract_kind_ns "${enabled}" NetworkPolicy osac-observability >"${enabled_policies}"
expect_count "${enabled_policies}" '^kind: NetworkPolicy' 7
for policy in thanos-query thanos-authorizer thanos-store thanos-receive \
  thanos-compactor thanos-query-auth-proxy metrics-stamper; do
  require "${enabled_policies}" "name: ${policy}"
done
# The admin Route reaches the gate on 9092. The allowlist (9091) must not be
# admitted from anywhere else, or a pod can skip the gate by connecting to the
# pod IP.
require "${enabled_policies}" 'network.openshift.io/policy-group: ingress'
require "${enabled_policies}" 'port: 9092'
reject "${enabled_policies}" 'port: 9091'
require "${enabled_policies}" 'app.kubernetes.io/component: receive'
require "${enabled_policies}" 'app.kubernetes.io/component: store'
require "${enabled_policies}" 'app.kubernetes.io/component: query'
require "${enabled_policies}" 'app.kubernetes.io/component: compactor'
require "${enabled_policies}" 'ingress: []'
reject "${enabled_policies}" 'podSelector: {}'
reject "${enabled_policies}" 'osac.openshift.io/tenant'
reject "${enabled_policies}" 'egress:'

echo "checking the observability gate renders before install"
require "${enabled}" 'name: osac-observability-preflight'
enabled_jobs="${TMP_DIR}/enabled-jobs.yaml"
extract_kind "${enabled}" Job >"${enabled_jobs}"
require "${enabled_jobs}" 'name: osac-observability-preflight'
require "${enabled_jobs}" 'pre-install,pre-upgrade'
# Helm must not own the component namespace: a rendered Namespace object makes
# the upgrade that disables observability delete the namespace, the admin's
# Secret and the Receive and Compactor PVCs. The gate creates it instead, then
# requires the object-storage Secret on every install, including the first one.
enabled_namespaces="${TMP_DIR}/enabled-namespaces.yaml"
extract_kind "${enabled}" Namespace >"${enabled_namespaces}"
reject "${enabled_namespaces}" 'name: osac-observability'
require "${enabled_jobs}" 'oc create namespace "${namespace}"'
require "${enabled_jobs}" 'oc get secret "${secret_name}" -n "${namespace}"'
preflight_role="${TMP_DIR}/preflight-clusterrole.yaml"
extract_kind_name "${enabled}" ClusterRole osac-observability-preflight >"${preflight_role}"
require "${preflight_role}" 'resourceNames: ["osac-observability"]'
require "${preflight_role}" 'verbs: ["get"]'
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
# Exactly one Route per admin path: a second Route to Thanos Query would expose
# the unrestricted API beside the allowlisted one.
expect_count "${admin_routes}" '^kind: Route' 2
for route in thanos-query-admin thanos-query-admin-openshift; do
  route_doc="${TMP_DIR}/route-${route}.yaml"
  extract_kind_name "${admin}" Route "${route}" >"${route_doc}"
  require "${route_doc}" "name: ${route}"
  require "${route_doc}" 'host: '"${route}"'-osac-observability.apps.example.com'
  # Each Route reaches its own proxy Service, never thanos-query directly.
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
  reject "${proxy_doc}" 'oauth2-proxy'
  reject "${proxy_doc}" 'ose-oauth-proxy'
done
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: "cloud-provider-admin"'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" \
  'value: "osac-cloud-infrastructure-admins"'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: keycloak'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" \
  'value: "https://keycloak.example.com/realms/osac"'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: openshift'
# The infrastructure admin's arm is scoped to the platform visibility class;
# the provider admin's arm is not.
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'name: SCOPE_LABEL'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: visibility'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: platform'
reject "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'name: SCOPE_LABEL'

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
reject "${allowlist}" '  endpoints: |'
for proxy in thanos-query-admin thanos-query-admin-openshift; do
  require "${TMP_DIR}/deployment-${proxy}.yaml" \
    'value: /etc/query-allowlist/endpoints.txt'
  require "${TMP_DIR}/deployment-${proxy}.yaml" \
    'mountPath: /etc/query-allowlist'
done
# Only the allowlist sidecar may reach Thanos Query: the authentication proxy's
# upstream is the sidecar on loopback, checked above.
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" \
  'value: http://thanos-query.osac-observability.svc.cluster.local:9090'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" \
  'value: http://thanos-query.osac-observability.svc.cluster.local:9090'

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
reject "${disabled_ns}" 'name: osac-observability'
reject "${disabled}" 'name: osac-prometheus-scrape'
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
reject "${disabled}" 'serving-cert-secret-name: osac-operator-metrics-tls'
reject "${disabled}" 'serving-cert-secret-name: bmf-operator-metrics-tls'
reject "${disabled}" 'name: osac-operator-metrics-scraper'
reject "${disabled}" 'name: bmf-operator-metrics-scraper'

echo "checking the disabled render keeps no Thanos resource"
for name in thanos-receive thanos-store thanos-query thanos-compactor \
  thanos-authorizer osac-observability-preflight \
  thanos-query-admin thanos-query-admin-openshift \
  osac-observability-query-allowlist osac-observability-admin-credentials; do
  reject "${disabled}" "name: ${name}"
done
reject "${disabled}" 'namespace: osac-observability'
# A fresh disabled install must not touch openshift-monitoring. The Job that
# removes a leftover osac remote-write entry only renders when an in-cluster
# lookup finds one, and helm template has no cluster to look at.
reject "${disabled}" 'name: osac-observability-remote-write'
reject "${disabled}" 'namespace: openshift-monitoring'

echo "checking the ACM backend keeps no local write path"
# backend=acm must leave the standalone stack untouched: no Receive, Query,
# Store, Compactor, stamper, hashring, object-storage ConfigMap and no
# remote-write Job pointing platform Prometheus at a local store that no
# longer exists. The admin gates survive: they are the query surface both
# backends share. Names are checked per extracted kind with end-anchored
# patterns: thanos-query-admin contains the string thanos-query, so a plain
# reject on the full render would match the gate that must stay.
ACM_CRD_ARGS=(
  --api-versions monitoring.rhobs/v1/ServiceMonitor
  --api-versions monitoring.rhobs/v1alpha1/MonitoringStack
  --api-versions monitoring.rhobs/v1alpha1/ScrapeConfig
  --api-versions cluster.open-cluster-management.io/v1beta1/Placement
  --set global.observability.acm.prerequisitesVerified=true
  --set global.observability.acm.federationNamespace=verified-agent-ns
  --set global.observability.acm.federationApp=verified-agent
)
ACM_ARGS=(
  "${OBS_ARGS[@]}"
  --set global.observability.backend=acm
  --set global.observability.acm.queryURL=https://observability.example.com/api/metrics
  --set global.observability.acm.queryCAConfigMap=acm-query-ca
  --set global.observability.acm.queryTokenAudience=osac-observability
)
acm="${TMP_DIR}/acm.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" \
  "${ACM_CRD_ARGS[@]}" "${ACM_ARGS[@]}" >"${acm}"
acm_sts="${TMP_DIR}/acm-statefulsets.yaml"
extract_kind "${acm}" StatefulSet >"${acm_sts}"
expect_count "${acm_sts}" '^  name: thanos-receive$' 0
expect_count "${acm_sts}" '^  name: thanos-compactor$' 0
acm_dep="${TMP_DIR}/acm-deployments.yaml"
extract_kind "${acm}" Deployment >"${acm_dep}"
expect_count "${acm_dep}" '^  name: thanos-store$' 0
expect_count "${acm_dep}" '^  name: thanos-query$' 0
expect_count "${acm_dep}" '^  name: metrics-stamper$' 0
acm_cm="${TMP_DIR}/acm-configmaps.yaml"
extract_kind "${acm}" ConfigMap >"${acm_cm}"
expect_count "${acm_cm}" '^  name: thanos-receive-hashring$' 0
expect_count "${acm_cm}" '^  name: thanos-object-storage$' 0
acm_jobs="${TMP_DIR}/acm-jobs.yaml"
extract_kind "${acm}" Job >"${acm_jobs}"
expect_count "${acm_jobs}" '^  name: osac-observability-remote-write$' 0
reject "${acm}" 'namespace: openshift-monitoring'
reject "${acm_jobs}" \
  'value: https://metrics-stamper.osac-observability.svc.cluster.local:19291/api/v1/receive'
# The admin gates target MCO and remain the authorization boundary.
for name in thanos-query-admin thanos-query-admin-openshift \
  osac-observability-query-allowlist osac-observability-admin-credentials \
  osac-observability-preflight; do
  require "${acm}" "name: ${name}"
done
require "${acm_jobs}" 'name: osac-observability-preflight'

echo "checking ACM keeps the shared Services and NetworkPolicies"
acm_services="${TMP_DIR}/acm-services.yaml"
extract_kind_ns "${acm}" Service osac-observability >"${acm_services}"
expect_count "${acm_services}" '^kind: Service' 3
require "${acm_services}" 'name: inventory-exporter'
require "${acm_dep}" '- /inventory-exporter'
reject "${enabled}" 'name: inventory-exporter'
reject "${disabled}" 'name: inventory-exporter'
for name in thanos-query-admin thanos-query-admin-openshift; do
  require "${acm_services}" "name: ${name}"
done
acm_policies="${TMP_DIR}/acm-networkpolicies.yaml"
extract_kind_ns "${acm}" NetworkPolicy osac-observability >"${acm_policies}"
expect_count "${acm_policies}" '^kind: NetworkPolicy' 3
extract_kind_name "${acm}" NetworkPolicy osac-coo-federation >"${TMP_DIR}/coo-policy"
require "${TMP_DIR}/coo-policy" 'prometheus: osac-applications'
require "${TMP_DIR}/coo-policy" 'kubernetes.io/metadata.name: "verified-agent-ns"'
require "${TMP_DIR}/coo-policy" 'app.kubernetes.io/name: "verified-agent"'
require "${TMP_DIR}/coo-policy" 'port: 9090'
require "${acm_dep}" 'name: OSAC_OBSERVABILITY_BACKEND'
expect_count "${acm}" '^                  targetObservedAt:' 2
reject "${enabled}" 'targetObservedAt:'
reject "${disabled}" 'name: OSAC_OBSERVABILITY_BACKEND'
reject "${disabled}" 'resources: ["clusterversions"]'
require "${acm}" 'resources: ["clusterversions"]'
reject "${enabled}" 'name: OSAC_OBSERVABILITY_BACKEND'
reject "${enabled}" 'resources: ["clusterversions"]'
require "${acm_policies}" 'prometheus: osac-applications'
require "${acm_policies}" 'port: 8080'
require "${acm_policies}" 'name: thanos-query-auth-proxy'
require "${acm_policies}" 'port: 9092'
require "${acm_policies}" 'network.openshift.io/policy-group: ingress'
reject "${acm_policies}" 'port: 9091'
for component in receive store compactor stamper; do
  reject "${acm_policies}" "app.kubernetes.io/component: ${component}"
done

echo "checking ACM mode passes the query prerequisites to the gate"
# The pre-install gate reads its checks from these env entries; task 0 left
# the MCO API surface UNVERIFIED, so the render only wires names, never a
# hard-coded API version as truth.
require "${acm_jobs}" 'name: OBS_BACKEND'
require "${acm_jobs}" 'value: "acm"'
require "${acm_jobs}" 'invalid or empty ca.crt'
require "${acm_jobs}" 'name: OBS_ACM_QUERY_URL'
require "${acm_jobs}" 'value: "https://observability.example.com/api/metrics"'
require "${acm_jobs}" 'name: OBS_ACM_QUERY_CA_CONFIG_MAP'
require "${acm_jobs}" 'value: "acm-query-ca"'
require "${acm_jobs}" 'name: OBS_ACM_QUERY_TOKEN_AUDIENCE'
require "${acm_jobs}" 'value: "osac-observability"'
# The gate's RBAC follows the backend: ACM mode swaps the object-storage
# Secret read for the one-StatefulSet live-switch probe.
acm_preflight_role="${TMP_DIR}/acm-preflight-clusterrole.yaml"
extract_kind_name "${acm}" ClusterRole osac-observability-preflight >"${acm_preflight_role}"
require "${acm_preflight_role}" 'resources: ["statefulsets"]'
require "${acm_preflight_role}" 'resourceNames: ["thanos-receive"]'
# The gate reads the query CA ConfigMap under this ServiceAccount; without
# the grant the read is Forbidden and misreported as a missing ConfigMap.
require "${acm_preflight_role}" 'resources: ["configmaps"]'
require "${acm_preflight_role}" 'resourceNames: ["acm-query-ca"]'
reject "${acm_preflight_role}" 'resources: ["secrets"]'
# Standalone keeps its Secret grant and no probe grant.
extract_kind_name "${enabled}" ClusterRole osac-observability-preflight >"${preflight_role}"
require "${preflight_role}" 'resourceNames: ["thanos-object-storage"]'
reject "${preflight_role}" 'resources: ["statefulsets"]'
echo "checking ACM COO collection (acm-coo-selection)"
# In ACM mode a COO MonitoringStack named osac-applications owns OSAC
# application scraping, selected only by the osac.openshift.io/monitoring
# label, and the component ServiceMonitors move to monitoring.rhobs/v1 so
# only the COO Prometheus can select them. The task-0 record marks the served
# rhobs APIs UNVERIFIED, so the test render supplies them through
# --api-versions exactly like CRD_ARGS does for the coreos group: a cluster
# that does not serve the group must fail the enabled install.
acm_coo="${TMP_DIR}/acm-coo.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${ACM_CRD_ARGS[@]}" \
  "${ACM_ARGS[@]}" "${METERING_ARGS[@]}" >"${acm_coo}"

# The MonitoringStack exists only in ACM mode, selects monitors by the OSAC
# label only, and scopes discovery to the explicitly selected OSAC namespaces
# through the kubernetes.io/metadata.name label every namespace carries.
echo "checking acm-federation-policy"
expect_count "${acm_coo}" '^kind: ScrapeConfig$' 4
for mode in standalone disabled; do
  args=("${OBS_ARGS[@]}")
  if [[ "${mode}" == disabled ]]; then
    args=("${ACM_ARGS[@]}" --set global.observability.enabled=false)
  fi
  fixture="${TMP_DIR}/federation-${mode}.yaml"
  "${HELM_BIN}" "${COMMON_ARGS[@]}" "${ACM_CRD_ARGS[@]}" "${args[@]}" >"${fixture}"
  reject "${fixture}" 'kind: ScrapeConfig'
  reject "${fixture}" 'kind: Placement'
done
filtered="${TMP_DIR}/filtered.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${ACM_CRD_ARGS[@]}" "${ACM_ARGS[@]}" \
  --set 'global.observability.acm.collection.clusterIDs.virt={11111111-1111-1111-1111-111111111111,11111111-1111-1111-1111-111111111111}' \
  --set 'global.observability.collection.providerOnlyMetrics[0]=kubevirt_vm_info' \
  --set 'global.observability.collection.keepMetricFamilies[0]=kubevirt_.*' \
  --set 'global.observability.collection.dropMetricFamilies[0]=kubevirt_bad' >"${filtered}"
python3 - "${acm_coo}" "${filtered}" <<'PY'
import sys, re, yaml
def profiles(path):
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    assert not any(d['kind'] in ('ClusterManagementAddOn','PrometheusAgent') for d in docs)
    assert all(d["spec"]["scrapeInterval"] == "15s" for d in docs if d["kind"] == "ScrapeConfig")
    placements = [d for d in docs if d['kind']=='Placement']
    assert len(placements)==(1 if path==sys.argv[1] else 2)
    tenant = {'clusterID':'22222222-2222-2222-2222-222222222222', 'local-cluster':'false'}
    for d in placements:
        labels = d['spec']['predicates'][0]['requiredClusterSelector']['labelSelector']['matchLabels']
        assert not labels.items() <= tenant.items()
        assert labels in [{'local-cluster':'true','osac.openshift.io/metrics-hub':'true'},
                          {'clusterID':'11111111-1111-1111-1111-111111111111','osac.openshift.io/metrics-virt':'true'}]
    return {d['metadata']['name']:d['spec'] for d in docs if d['kind']=='ScrapeConfig'}

def apply(spec, name):
    labels = dict(__name__=name, visibility='platform', osac_tenant='abc', osac_project='prod',
                  workload_cluster_id='target', clusterID='fake')
    for rule in spec['metricRelabelings']:
        action = rule.get('action','replace')
        # Operator omits empty fields; Prometheus supplies its own defaults.
        pattern = rule.get('regex') or '(.*)'
        if action == 'labeldrop':
            labels = {k:v for k,v in labels.items() if not re.fullmatch(pattern,k)}
            continue
        match = re.fullmatch(pattern, ';'.join(labels.get(k,'') for k in rule.get('sourceLabels',[])))
        if (action=='drop' and match) or (action=='keep' and not match):
            return None
        if match and action=='replace':
            replacement = rule.get('replacement') or '$1'
            value = re.sub(r'\$(\d+)', lambda m: match.group(int(m[1])) or '', replacement)
            if value:
                labels[rule['targetLabel']] = value
            else:
                labels.pop(rule['targetLabel'],None)
    return labels

p = profiles(sys.argv[1])
assert set(p)=={'osac-hub','osac-virt','osac-caas','osac-bmaas'}
hub = p.pop('osac-hub')
assert hub['staticConfigs']==[{'targets':['osac-applications.osac-observability.svc:9090']}]
for resource in ('vm','volume','hosted_cluster'):
    name = 'osac_'+resource+'_owner_info'
    owner = apply(hub,name)
    assert owner['visibility']=='provider' and owner['osac_tenant']=='abc'
    assert owner['osac_project']=='prod' and owner['workload_cluster_id']=='target'
    assert all(apply(s,name) is None for s in p.values())
unknown = apply(hub,'unknown')
assert 'osac_project' not in unknown
for prefix in ('kubevirt','kubelet_volume_stats','kube_persistentvolumeclaim','hypershift','hostedcluster','hosted_control_plane','metal3','baremetalhost','ironic','bmo'):
    name = prefix+'_new_private_metric'
    spec, = [s for s in p.values() if re.fullmatch(s['params']['match[]'][0].split('"')[1],name)]
    sample = apply(spec,name)
    assert sample['visibility']=='provider' and 'osac_project' not in sample, name
assert unknown['visibility']=='provider' and not unknown.get('osac_tenant') and not unknown.get('workload_cluster_id')
for spec in p.values():
    assert 'staticConfigs' not in spec and apply(spec,'osac_vm_owner_info') is None
    assert not apply(spec,'kubevirt_vm_info').get('clusterID')
for name in ('kubevirt_vm_info','kubelet_volume_stats_used_bytes','hypershift_hostedcluster_available','metal3_baremetalhost_status'):
    matches = [s for s in p.values() if re.fullmatch(s['params']['match[]'][0].split('"')[1],name)]
    assert len(matches)==1
    sample = apply(matches[0],name)
    assert sample['visibility']=='platform' and not sample.get('osac_tenant')
profiles_filtered = profiles(sys.argv[2])
assert len(profiles_filtered)==4
uuid = '11111111-1111-1111-1111-111111111111'
filtered = profiles_filtered['osac-virt-'+uuid]
assert apply(filtered,'kubevirt_vm_info')['workload_cluster_id']==uuid
assert apply(filtered,'kubevirt_vm_info')['visibility']=='provider'
assert apply(filtered,'kubevirt_vm_info') and not apply(filtered,'kubevirt_bad') and not apply(filtered,'other')
PY
acm_stacks="${TMP_DIR}/acm-monitoringstacks.yaml"
extract_kind "${acm_coo}" MonitoringStack >"${acm_stacks}"
expect_count "${acm_stacks}" '^kind: MonitoringStack' 1
require "${acm_stacks}" '  name: osac-applications'
require "${acm_stacks}" 'namespace: osac-observability'
require "${acm_stacks}" 'osac.openshift.io/monitoring: applications'
require "${acm_stacks}" 'retention: "24h"'
require "${acm_stacks}" 'replicas: 2'
require "${acm_stacks}" 'kubernetes.io/metadata.name'
require "${acm_stacks}" 'NoClusterRoleBindings'
require "${acm_stacks}" 'disabled: true'
# A non-OSAC monitor must not be selected: the resourceSelector admits only
# the OSAC-owned osac.openshift.io/monitoring key, and the namespace selector
# admits only OSAC namespaces, so a monitor in any other namespace or without
# the label is invisible to this stack. The selectors carry exactly one
# matchLabels key and one matchExpressions entry; anything else would widen
# the selection to other teams' monitors.
expect_count "${acm_stacks}" 'matchLabels:' 1
expect_count "${acm_stacks}" 'matchExpressions:' 1
reject "${acm_stacks}" 'createClusterRoleBindings: CreateClusterRoleBindings'
# Standalone and disabled renders must keep no MonitoringStack at all.
enabled_stacks="${TMP_DIR}/enabled-monitoringstacks.yaml"
extract_kind "${enabled}" MonitoringStack >"${enabled_stacks}"
expect_count "${enabled_stacks}" '^kind: MonitoringStack' 0
disabled_stacks="${TMP_DIR}/disabled-monitoringstacks.yaml"
extract_kind "${disabled}" MonitoringStack >"${disabled_stacks}"
expect_count "${disabled_stacks}" '^kind: MonitoringStack' 0

# Every enabled component endpoint keeps its standalone shape: the same
# eight targets, ports, intervals, TLS and services, one collection owner
# per endpoint. Only the apiVersion group differs, so the monitors cannot be
# selected by the platform Prometheus or UWM anymore.
acm_coo_sms="${TMP_DIR}/acm-coo-servicemonitors.yaml"
extract_kind "${acm_coo}" ServiceMonitor >"${acm_coo_sms}"
expect_count "${acm_coo_sms}" '^kind: ServiceMonitor' 9
expect_count "${acm_coo_sms}" '^apiVersion: monitoring.rhobs/v1$' 9
expect_count "${acm_coo_sms}" 'interval: "30s"' 9
expect_count "${acm_coo_sms}" 'interval: "15s"' 1
extract_kind_name "${acm_coo}" ServiceMonitor inventory-exporter >"${TMP_DIR}/exporter-monitor"
require "${TMP_DIR}/exporter-monitor" 'honorLabels: true'
require "${TMP_DIR}/exporter-monitor" 'replacement: inventory-exporter'
# All nine application endpoints must reject impersonated inventory samples.
expect_count "${acm_coo_sms}" 'regex: osac_(vm|volume|hosted_cluster)_owner_info' 9
reject "${TMP_DIR}/exporter-monitor" 'action: drop'
require "${acm_coo_sms}" 'port: metrics'
require "${acm_coo_sms}" 'port: http'
require "${acm_coo_sms}" 'scheme: http'
require "${acm_coo_sms}" 'scheme: https'
require "${acm_coo_sms}" 'port: https'
require "${acm_coo_sms}" 'path: /metrics'
require "${acm_coo_sms}" 'authorization:'
require "${acm_coo_sms}" 'name: osac-operator-metrics-scraper-token'
require "${acm_coo_sms}" 'name: bmf-operator-metrics-scraper-token'
require "${acm_coo_sms}" 'name: osac-observability-coo-ca'
require "${acm_coo_sms}" 'key: service-ca.crt'
require "${acm_coo_sms}" 'app.kubernetes.io/name: metering'
# Every monitor carries the OSAC selection label so the MonitoringStack's
# resourceSelector finds all nine; without the label a monitor is
# silently dropped by the stack and its series never reach the hub.
expect_count "${acm_coo_sms}" 'osac.openshift.io/monitoring: applications' 9
# The relabel jobs are preserved per endpoint, including the adapter job
# derived from the Service label.
for job in \
  fulfillment-grpc-server \
  fulfillment-rest-gateway \
  fulfillment-controller \
  fulfillment-event-publisher \
  fulfillment-console-proxy \
  osac-metering \
  osac-operator \
  bmf-operator; do
  require "${acm_coo_sms}" "replacement: ${job}"
done
require "${acm_coo_sms}" '__meta_kubernetes_service_label_app_kubernetes_io_component'
# Target namespaces match standalone: the release namespace for every
# umbrella-rendered component, asserted through the namespaceSelector.
expect_count "${acm_coo_sms}" '^    - osac$' 8
# One collection owner per endpoint: the standalone monitors keep the
# coreos group byte-identically and no rhobs copy appears beside them, and
# the ACM render carries no coreos monitor at all.
reject "${enabled_sms}" 'monitoring.rhobs'
reject "${acm_coo_sms}" 'monitoring.coreos.com'

# The scrape RBAC follows the backend: the same two namespaced Roles, with
# the subject swapped from the UWM Prometheus to the COO stack Prometheus.
# Extracted per name so other components' RBAC in the umbrella render cannot
# satisfy the assertions.
acm_coo_rbac="${TMP_DIR}/acm-coo-roles.yaml"
extract_kind_name "${acm_coo}" Role osac-prometheus-scrape >"${acm_coo_rbac}"
expect_count "${acm_coo_rbac}" '^kind: Role' 2
require "${acm_coo_rbac}" 'resources: ["services", "endpoints", "pods"]'
require "${acm_coo_rbac}" 'verbs: ["get", "list", "watch"]'
acm_coo_bindings="${TMP_DIR}/acm-coo-rolebindings.yaml"
extract_kind_name "${acm_coo}" RoleBinding osac-prometheus-scrape >"${acm_coo_bindings}"
expect_count "${acm_coo_bindings}" '^kind: RoleBinding' 2
# The COO Prometheus ServiceAccount follows the <stack name>-prometheus
# naming the operator's federation guide documents, bound in both selected
# namespaces, in the stack namespace.
expect_count "${acm_coo_bindings}" 'name: osac-applications-prometheus' 2
require "${acm_coo_bindings}" 'namespace: osac-observability'
# Standalone keeps the UWM subject; ACM mode must not carry it. Scoped to
# the extracted binding so an unrelated namespace string elsewhere in the
# render cannot satisfy the reject.
enabled_bindings="${TMP_DIR}/enabled-rolebindings.yaml"
extract_kind_name "${enabled}" RoleBinding osac-prometheus-scrape >"${enabled_bindings}"
require "${enabled_bindings}" 'name: prometheus-user-workload'
require "${enabled_bindings}" 'namespace: openshift-user-workload-monitoring'
reject "${acm_coo_bindings}" 'prometheus-user-workload'
reject "${acm_coo_bindings}" 'openshift-user-workload-monitoring'

# The TLS monitors resolve their CA ConfigMap in their own namespace (the
# same convention as their authorization.credentials Secret), so the
# annotated ConfigMap must exist in the release namespace; a second copy
# serves the stack namespace. The service-ca operator injects the
# service-ca.crt key into an annotated ConfigMap per namespace. No Secret
# with key material exists.
acm_coo_cms="${TMP_DIR}/acm-coo-configmaps.yaml"
extract_kind_ns "${acm_coo}" ConfigMap osac-observability >"${acm_coo_cms}"
require "${acm_coo_cms}" 'name: osac-observability-coo-ca'
require "${acm_coo_cms}" 'service.beta.openshift.io/inject-cabundle: "true"'
reject "${acm_coo_cms}" '  service-ca.crt: |'
acm_coo_release_cms="${TMP_DIR}/acm-coo-release-configmaps.yaml"
extract_kind_ns "${acm_coo}" ConfigMap osac >"${acm_coo_release_cms}"
require "${acm_coo_release_cms}" 'name: osac-observability-coo-ca'
require "${acm_coo_release_cms}" 'service.beta.openshift.io/inject-cabundle: "true"'
reject "${acm_coo_release_cms}" '  service-ca.crt: |'
acm_coo_secrets="${TMP_DIR}/acm-coo-secrets.yaml"
extract_kind_ns "${acm_coo}" Secret osac-observability >"${acm_coo_secrets}"
if [ -s "${acm_coo_secrets}" ]; then
  fail "the ACM observability render must not create a Secret"
fi

for ((i=0; i<8; i+=2)); do
  expect_render_failure "acm-missing-$i" "ACM requires ${ACM_CRD_ARGS[i+1]}" \
    "${ACM_ARGS[@]}" "${ACM_CRD_ARGS[@]:0:i}" "${ACM_CRD_ARGS[@]:i+2}"
done
expect_render_failure acm-unverified 'prerequisitesVerified' "${ACM_ARGS[@]}" "${ACM_CRD_ARGS[@]}" \
  --set global.observability.acm.prerequisitesVerified=false
expect_render_failure acm-no-agent 'federationApp' "${ACM_ARGS[@]}" "${ACM_CRD_ARGS[@]}" \
  --set global.observability.acm.federationApp=

echo "checking ACM mode does not require the standalone bucket settings"
# The bucket settings and the Thanos image tag belong to the standalone store;
# ACM mode must render without them and must not fail on their absence.
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${CRD_ARGS[@]}" \
  "${ACM_CRD_ARGS[@]}" --set global.observability.enabled=true \
  --set global.observability.backend=acm \
  --set global.observability.acm.queryURL=https://observability.example.com/api/metrics \
  --set global.observability.acm.queryCAConfigMap=acm-query-ca \
  --set global.observability.acm.queryTokenAudience=osac-observability \
  --set global.observability.services.metricsAuth.tag=test-metrics-auth \
  --set global.observability.keycloak.issuerUrl=https://keycloak.example.com/realms/osac >"${TMP_DIR}/acm-no-bucket.yaml"

echo "checking the backend selector is limited to its two values"
# The schema rejects the value first; --skip-schema-validation proves the
# umbrella's osac.validateValues rejects it too, so a bypass of the schema
# still gets the same named error.
expect_render_failure acm-unsupported-backend-schema \
  "value must be one of 'standalone', 'acm'" \
  "${OBS_ARGS[@]}" \
  --set global.observability.backend=minio
expect_render_failure acm-unsupported-backend \
  'global.observability.backend must be "standalone" or "acm"' \
  --skip-schema-validation \
  "${OBS_ARGS[@]}" \
  --set global.observability.backend=minio

echo "checking ACM mode requires its prerequisites at render time"
# The three ACM values are the query contract task 0 confirmed as the only
# supported auth mechanism: an HTTPS query URL, a CA ConfigMap and a token
# audience for the projected service-account token. Missing one fails the
# render instead of deploying gates that cannot reach the backend.
expect_render_failure acm-missing-query-url \
  'global.observability.acm.queryURL must be set to an HTTPS URL when global.observability.backend is "acm"' \
  "${OBS_ARGS[@]}" \
  --set global.observability.backend=acm
expect_render_failure acm-missing-ca-config-map \
  'global.observability.acm.queryCAConfigMap must name an existing ConfigMap when global.observability.backend is "acm"' \
  "${OBS_ARGS[@]}" \
  --set global.observability.backend=acm \
  --set global.observability.acm.queryURL=https://observability.example.com/api/metrics
expect_render_failure acm-missing-token-audience \
  'global.observability.acm.queryTokenAudience must name the audience bound to the backend identity when global.observability.backend is "acm"' \
  "${OBS_ARGS[@]}" \
  --set global.observability.backend=acm \
  --set global.observability.acm.queryURL=https://observability.example.com/api/metrics \
  --set global.observability.acm.queryCAConfigMap=acm-query-ca
# The schema pattern rejects the plaintext URL first; --skip-schema-validation
# reaches the umbrella's own check.
expect_render_failure acm-plain-http-query-url \
  'must be set to an HTTPS URL' \
  --skip-schema-validation \
  "${OBS_ARGS[@]}" \
  --set global.observability.backend=acm \
  --set global.observability.acm.queryURL=http://observability.example.com/api/metrics \
  --set global.observability.acm.queryCAConfigMap=acm-query-ca \
  --set global.observability.acm.queryTokenAudience=osac-observability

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

echo "checking thanos retention and resolution validation"
expect_render_failure zero-retention \
  'global.observability.thanos.retention must be a positive Prometheus duration' \
  "${OBS_ARGS[@]}" \
  --set global.observability.thanos.retention=0d
expect_render_failure retention-resolution-mismatch \
  'global.observability.thanos.resolution.5m must equal global.observability.thanos.retention' \
  "${OBS_ARGS[@]}" \
  --set global.observability.thanos.retention=30d \
  --set global.observability.thanos.resolution.raw=30d \
  --set global.observability.thanos.resolution.5m=365d \
  --set global.observability.thanos.resolution.1h=30d

echo "checking the receive replication factor fits the replica count"
# Receive rejects every write it cannot replicate, so one replica with the
# default factor of two would silently drop all remote write.
expect_render_failure replication-factor-exceeds-replicas \
  'global.observability.thanos.receive.replicationFactor (2) must not exceed global.observability.thanos.receive.replicas (1)' \
  "${OBS_ARGS[@]}" \
  --set global.observability.thanos.receive.replicas=1

retention_ok="${TMP_DIR}/retention-ok.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" \
  "${OBS_ARGS[@]}" \
  --set global.observability.thanos.retention=30d \
  --set global.observability.thanos.resolution.raw=30d \
  --set global.observability.thanos.resolution.5m=30d \
  --set global.observability.thanos.resolution.1h=30d >"${retention_ok}"
require "${retention_ok}" 'name: osac-observability'

echo "checking the values nothing enforces yet do not look active"
# clusterRemoteWrite and tenant.limits have no consumer in this release, so
# their defaults must not claim tenant clusters already write or that limits
# are applied. The downsampling description must match the Compactor template,
# which passes explicit resolution flags rather than Thanos's defaults.
if grep -Fq -- 'does not deploy storage or querying' "${CHART_DIR}/values.yaml"; then
  fail "values.yaml still says the observability switch does not deploy the store"
fi
if grep -A2 '^    clusterRemoteWrite:$' "${CHART_DIR}/values.yaml" | grep -Fq -- '      enabled: true'; then
  fail "clusterRemoteWrite.enabled defaults to true although nothing writes from tenant clusters"
fi
python3 - "${CHART_DIR}/values.schema.json" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    schema = json.load(handle)
props = schema["properties"]["global"]["properties"]["observability"]["properties"]


def fail(message):
    print(f"ERROR: {message}", file=sys.stderr)
    sys.exit(1)


remote = props["clusterRemoteWrite"]
if remote["properties"]["enabled"]["default"] is not False:
    fail("clusterRemoteWrite.enabled schema default is not false")
for name in ("clusterRemoteWrite", "tenant"):
    description = props[name]["description"]
    if "no controller enforces" not in description.lower():
        fail(f"{name} description does not say no controller enforces it: {description!r}")
    if "epic" in description.lower():
        fail(f"{name} description still points at a later epic: {description!r}")
down = props["thanos"]["properties"]["downsampling"]["properties"]["enabled"]["description"]
if "--retention.resolution-5m" not in down or "thanos.retention" not in down:
    fail(f"downsampling description does not match the Compactor flags: {down!r}")
PY

echo 'Observability render checks passed.'
