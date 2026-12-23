#!/usr/bin/env bash

# Renders the observability chart through the umbrella installer chart and
# asserts the store, query and admin-route contract. Run from the repo root or
# from this component; the script resolves both paths.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
COMPONENT_DIR=$(cd -- "${SCRIPT_DIR}/.." && pwd)
REPO_ROOT=$(cd -- "${COMPONENT_DIR}/.." && pwd)
CHART_DIR="${REPO_ROOT}/osac-installer/charts/osac"
HELM_BIN=${HELM_BIN:-helm}
TMP_DIR=$(mktemp -d)
trap 'rm -rf "${TMP_DIR}"' EXIT

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

require() {
  local file=$1 pattern=$2
  if ! grep -Fq -- "${pattern}" "${file}"; then
    fail "expected ${pattern@Q} in ${file}"
  fi
}

reject() {
  local file=$1 pattern=$2
  if grep -Fq -- "${pattern}" "${file}"; then
    fail "did not expect ${pattern@Q} in ${file}"
  fi
}

expect_count() {
  local file=$1 pattern=$2 expected=$3 actual
  actual=$(grep -c -- "${pattern}" "${file}" || true)
  if [ "${actual}" != "${expected}" ]; then
    fail "expected ${expected} occurrences of ${pattern@Q} in ${file}, found ${actual}"
  fi
}

# Extract the documents of one kind so workload assertions cannot match an
# unrelated object in the umbrella render.
extract_kind() {
  local file=$1 kind=$2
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

# Extract one kind with one metadata name, so per-route and per-proxy
# assertions cannot match a sibling object of the same kind.
extract_kind_name() {
  local file=$1 kind=$2 name=$3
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

# Extract one kind that also carries a namespace, so the checks cannot match a
# same-kind object owned by another component of the umbrella chart.
extract_kind_ns() {
  local file=$1 kind=$2 namespace=$3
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

COMMON_ARGS=(
  template osac "${CHART_DIR}"
  --namespace osac
  --values "${CHART_DIR}/ci/default-values.yaml"
  --set global.osacDeploymentId=observability-render
  --api-versions monitoring.coreos.com/v1
  --api-versions monitoring.coreos.com/v1/ServiceMonitor
  --api-versions route.openshift.io/v1
  --api-versions oauth.openshift.io/v1
)
OBS_ARGS=(
  --set global.observability.enabled=true
  --set global.observability.objectStorage.secretName=thanos-object-storage
  --set global.observability.objectStorage.endpoint=https://s3.example.com
  --set global.observability.objectStorage.bucket=thanos
  --set global.observability.objectStorage.region=us-east-1
  --set global.observability.collection.osacControlPlane=30s
  # The chart refuses an empty image tag; these renders never pull.
  --set global.observability.services.metricsAuth.tag=test-metrics-auth
  --set global.observability.thanos.image.tag=test-thanos
  # The gate refuses an empty issuer; the render never reaches Keycloak.
  --set global.observability.keycloak.issuerUrl=https://keycloak.example.com/realms/osac
)

enabled="${TMP_DIR}/enabled.yaml"
disabled="${TMP_DIR}/disabled.yaml"

"${HELM_BIN}" "${COMMON_ARGS[@]}" "${OBS_ARGS[@]}" >"${enabled}"
"${HELM_BIN}" "${COMMON_ARGS[@]}" >"${disabled}"

echo "checking the observability namespace is not owned by Helm"
# A rendered Namespace object is deleted by the upgrade that disables
# observability, which would also delete the admin's Secret and the Receive and
# Compactor PVCs. The pre-install gate creates the namespace instead.
extract_kind "${enabled}" Namespace >"${TMP_DIR}/enabled-namespace.yaml"
extract_kind "${disabled}" Namespace >"${TMP_DIR}/disabled-namespace.yaml"
reject "${TMP_DIR}/enabled-namespace.yaml" 'name: osac-observability'
if [ -s "${TMP_DIR}/disabled-namespace.yaml" ]; then
  fail "the observability namespace rendered while disabled"
fi
extract_kind "${enabled}" Job >"${TMP_DIR}/enabled-hook-jobs.yaml"
require "${TMP_DIR}/enabled-hook-jobs.yaml" 'oc create namespace "${namespace}"'

echo "checking the four Thanos workloads render in the component namespace"
for kind_name in \
  'StatefulSet:thanos-receive' \
  'Deployment:thanos-store' \
  'Deployment:thanos-query' \
  'StatefulSet:thanos-compactor'; do
  kind=${kind_name%%:*}
  name=${kind_name##*:}
  extract_kind "${enabled}" "${kind}" >"${TMP_DIR}/${name}.yaml"
  require "${TMP_DIR}/${name}.yaml" "name: ${name}"
  require "${TMP_DIR}/${name}.yaml" 'namespace: osac-observability'
done

echo "checking remote write is served over TLS on the service-CA certificate"
require "${enabled}" 'service.beta.openshift.io/serving-cert-secret-name: thanos-receive-tls'
require "${enabled}" 'name: remote-write'
require "${enabled}" 'port: 19291'
require "${TMP_DIR}/thanos-receive.yaml" '--remote-write.server-tls-cert=/etc/thanos/tls/tls.crt'
require "${TMP_DIR}/thanos-receive.yaml" '--remote-write.server-tls-key=/etc/thanos/tls/tls.key'

echo "checking the Compactor keeps downsampling off by default"
require "${TMP_DIR}/thanos-compactor.yaml" '--retention.resolution-raw=365d'
require "${TMP_DIR}/thanos-compactor.yaml" '--downsampling.disable'
reject "${TMP_DIR}/thanos-compactor.yaml" '--retention.resolution-5m'
reject "${TMP_DIR}/thanos-compactor.yaml" '--retention.resolution-1h'

echo "checking seven network policies gate the store pods and the stamper"
policies="${TMP_DIR}/networkpolicies.yaml"
extract_kind "${enabled}" NetworkPolicy >"${policies}"
expect_count "${policies}" '^kind: NetworkPolicy' 7
for policy in thanos-query thanos-authorizer thanos-store thanos-receive \
  thanos-compactor thanos-query-auth-proxy metrics-stamper; do
  require "${policies}" "name: ${policy}"
done
# Only the gate port is admitted from the router. The allowlist (9091) and the
# OAuth proxies (4180, 4181) must stay unreachable from other pods, or the
# token check can be skipped by connecting to the proxy pod IP.
require "${policies}" 'network.openshift.io/policy-group: ingress'
require "${policies}" 'port: 9092'
reject "${policies}" 'port: 9091'
reject "${policies}" 'port: 4180'
reject "${policies}" 'port: 4181'
require "${policies}" 'app.kubernetes.io/component: compactor'
# The Compactor is not a serving endpoint; an explicit empty ingress list keeps
# every source out of it.
require "${policies}" 'ingress: []'
reject "${policies}" 'podSelector: {}'
reject "${policies}" 'osac.openshift.io/tenant'
reject "${policies}" 'egress:'
# Cluster monitoring may scrape Store and write to Receive, but must not reach
# the unrestricted Query API on 9090; only the authorizer and the admin proxies
# may connect there.
query_policy="${TMP_DIR}/networkpolicy-query.yaml"
extract_kind_name "${enabled}" NetworkPolicy thanos-query >"${query_policy}"
require "${query_policy}" 'port: 9090'
expect_count "${query_policy}" 'port: 9090' 2
reject "${query_policy}" 'namespaceSelector'
reject "${query_policy}" 'openshift-monitoring'

echo "checking the remote-write Job follows the switch"
extract_kind "${enabled}" Job >"${TMP_DIR}/enabled-jobs.yaml"
extract_kind "${disabled}" Job >"${TMP_DIR}/disabled-jobs.yaml"
require "${TMP_DIR}/enabled-jobs.yaml" 'name: osac-observability-remote-write'
require "${TMP_DIR}/enabled-jobs.yaml" 'value: "true"'
# A fresh disabled render has no in-cluster ConfigMap to inspect, so it must
# not create anything in openshift-monitoring.
reject "${TMP_DIR}/disabled-jobs.yaml" 'name: osac-observability-remote-write'
reject "${disabled}" 'namespace: openshift-monitoring'
# The write path hops through the stamper, which stamps tenant attribution
# labels before the series reach Receive.
require "${TMP_DIR}/enabled-jobs.yaml" \
  'value: https://metrics-stamper.osac-observability.svc.cluster.local:19291/api/v1/receive'
# The provider-only families are handed to the job, which stamps every series
# with the visibility label the admin gates enforce.
require "${TMP_DIR}/enabled-jobs.yaml" 'name: OBS_PROVIDER_METRICS'
require "${TMP_DIR}/enabled-jobs.yaml" 'osac_metering_.*'

echo "checking the admin query routes and proxies"
# The Routes take their hosts from global.clusterDomain, which the enabled
# render leaves empty, so render one revision with the domain set.
admin="${TMP_DIR}/admin.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${OBS_ARGS[@]}" \
  --set global.clusterDomain=apps.example.com >"${admin}"
admin_routes="${TMP_DIR}/admin-routes.yaml"
extract_kind_ns "${admin}" Route osac-observability >"${admin_routes}"
# Exactly one Route per admin path: a Route to Thanos Query would expose the
# unrestricted API beside the allowlisted one.
expect_count "${admin_routes}" '^kind: Route' 2
for route in thanos-query-admin thanos-query-admin-openshift; do
  route_doc="${TMP_DIR}/route-${route}.yaml"
  extract_kind_name "${admin}" Route "${route}" >"${route_doc}"
  require "${route_doc}" "name: ${route}"
  require "${route_doc}" "host: ${route}-osac-observability.apps.example.com"
  # Each Route reaches its own proxy Service, never thanos-query directly.
  expect_count "${route_doc}" "^    name: ${route}\$" 1
  service_doc="${TMP_DIR}/service-${route}.yaml"
  extract_kind_name "${admin}" Service "${route}" >"${service_doc}"
  require "${service_doc}" 'port: 9091'
  require "${service_doc}" 'targetPort: gate'
  require "${service_doc}" 'app.kubernetes.io/component: query-auth-proxy'
done
expect_count "${admin_routes}" '^    name: thanos-query$' 0

# Both admin Routes serve the same five-endpoint allowlist through one shared
# implementation, so both must mount the same ConfigMap, and neither may carry
# a browser sign-in container.
for proxy in thanos-query-admin thanos-query-admin-openshift; do
  proxy_doc="${TMP_DIR}/deployment-${proxy}.yaml"
  extract_kind_name "${enabled}" Deployment "${proxy}" >"${proxy_doc}"
  require "${proxy_doc}" "name: ${proxy}"
  require "${proxy_doc}" 'osac.openshift.io/observability-role: query-auth-proxy'
  # The gate is the only way in: it answers 401/403 itself for bearer clients
  # and forwards an authorised request to the allowlist sidecar.
  require "${proxy_doc}" '- name: query-auth-gate'
  require "${proxy_doc}" '- /query-auth-gate'
  require "${proxy_doc}" '- name: query-allowlist'
  require "${proxy_doc}" 'name: osac-observability-query-allowlist'
  require "${proxy_doc}" \
    'value: http://thanos-query.osac-observability.svc.cluster.local:9090'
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

echo "checking the disabled path removes the admin surface"
for name in thanos-query-admin thanos-query-admin-openshift \
  osac-observability-query-allowlist osac-observability-admin-credentials; do
  reject "${disabled}" "name: ${name}"
done
echo "checking the ACM backend keeps the gates without the local stack"
# backend=acm must keep the two admin gates, their Services and their RBAC
# while removing every standalone write-path resource. Names are checked per
# extracted kind with end-anchored patterns: thanos-query-admin contains the
# string thanos-query, so a plain reject on the full render would match the
# gate that must stay.
ACM_ARGS=(
  "${OBS_ARGS[@]}"
  --set global.observability.backend=acm
  --api-versions monitoring.rhobs/v1/ServiceMonitor
  --api-versions monitoring.rhobs/v1alpha1/MonitoringStack
  --api-versions monitoring.rhobs/v1alpha1/ScrapeConfig
  --api-versions cluster.open-cluster-management.io/v1beta1/Placement
  --set global.observability.acm.prerequisitesVerified=true
  --set global.observability.acm.federationNamespace=verified-agent-ns
  --set global.observability.acm.federationApp=verified-agent
  --set global.observability.acm.queryURL=https://observability.example.com/api/metrics
  --set global.observability.acm.queryCAConfigMap=acm-query-ca
  --set global.observability.acm.queryTokenAudience=osac-observability
)
acm="${TMP_DIR}/acm.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${ACM_ARGS[@]}" >"${acm}"
acm_sts="${TMP_DIR}/acm-statefulsets.yaml"
extract_kind "${acm}" StatefulSet >"${acm_sts}"
expect_count "${acm_sts}" '^  name: thanos-receive$' 0
expect_count "${acm_sts}" '^  name: thanos-compactor$' 0
acm_dep="${TMP_DIR}/acm-deployments.yaml"
extract_kind "${acm}" Deployment >"${acm_dep}"
require "${acm_dep}" 'value: "platform|provider"'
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
for name in thanos-query-admin thanos-query-admin-openshift \
  osac-observability-query-allowlist osac-observability-admin-credentials; do
  require "${acm}" "name: ${name}"
done

echo "checking object storage is referenced by Secret name only"
objstore="${TMP_DIR}/object-storage-configmap.yaml"
extract_kind_name "${enabled}" ConfigMap thanos-object-storage >"${objstore}"
require "${objstore}" 'bucket: "thanos"'
# Thanos rejects an endpoint that carries a scheme or a path, so the chart keeps
# the scheme in values and renders host:port. A TLS endpoint stays insecure:
# false; an http:// endpoint is plaintext by definition.
require "${objstore}" 'endpoint: "s3.example.com"'
require "${objstore}" 'insecure: false'
require "${TMP_DIR}/thanos-receive.yaml" 'secretRef:'
# Without aws_sdk_auth Thanos ignores the pod credentials and falls back to
# anonymous access, so the bucket reads fail even though the Secret exists.
require "${objstore}" 'aws_sdk_auth: true'
reject "${objstore}" 'access_key'
reject "${objstore}" 'secret_key'
reject "${enabled}" 'MINIO_ROOT_PASSWORD'
reject "${enabled}" 'secretKey:'
# The prerequisite gate's embedded script names the two AWS variables it
# requires in the Secret; that is a check, not credential material. The
# workloads that consume the Secret must still not carry the values.
for forbidden in AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY; do
  for workload in thanos-receive thanos-store thanos-compactor; do
    reject "${TMP_DIR}/${workload}.yaml" "${forbidden}"
  done
done
extract_kind "${enabled}" Secret >"${TMP_DIR}/secrets.yaml"
reject "${TMP_DIR}/secrets.yaml" 'namespace: osac-observability'

echo "Observability component render checks passed."
