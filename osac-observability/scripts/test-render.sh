#!/usr/bin/env bash

# Renders the observability chart through the umbrella installer chart and
# asserts the single ACM Multicluster Observability mode: the admin query gates
# point at MCO, no standalone Thanos store renders, and the disabled path removes
# the whole admin surface. Run from the repo root or from this component; the
# script resolves both paths.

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
  # ACM Multicluster Observability is the only backend: the admin gates query
  # MCO over mTLS with the mounted client certificate.
  --set global.observability.acm.queryURL=https://mco.example.com/api/metrics/v1/default
  --set global.observability.acm.queryCAConfigMap=mco-query-ca
  --set global.observability.acm.clientCertSecret.name=mco-client-cert
  --set global.observability.collection.osacControlPlane=30s
  # The chart refuses an empty image tag; these renders never pull.
  --set global.observability.services.metricsAuth.tag=test-metrics-auth
  # The gate refuses an empty issuer; the render never reaches Keycloak.
  --set global.observability.keycloak.issuerUrl=https://keycloak.example.com/realms/osac
)

enabled="${TMP_DIR}/enabled.yaml"
disabled="${TMP_DIR}/disabled.yaml"

"${HELM_BIN}" "${COMMON_ARGS[@]}" "${OBS_ARGS[@]}" >"${enabled}"
"${HELM_BIN}" "${COMMON_ARGS[@]}" >"${disabled}"

echo "checking the observability namespace is not owned by Helm"
# A rendered Namespace object is deleted by the upgrade that disables
# observability, which would also delete the admin's Secret. The pre-install gate
# creates the namespace instead.
extract_kind "${enabled}" Namespace >"${TMP_DIR}/enabled-namespace.yaml"
extract_kind "${disabled}" Namespace >"${TMP_DIR}/disabled-namespace.yaml"
reject "${TMP_DIR}/enabled-namespace.yaml" 'name: osac-observability'
if [ -s "${TMP_DIR}/disabled-namespace.yaml" ]; then
  fail "the observability namespace rendered while disabled"
fi
extract_kind "${enabled}" Job >"${TMP_DIR}/enabled-hook-jobs.yaml"
require "${TMP_DIR}/enabled-hook-jobs.yaml" 'oc create namespace "${namespace}"'

echo "checking no standalone Thanos stack renders"
# ACM MCO is the only backend, so none of the parent PRs' Thanos workloads,
# Services, object storage or remote-write Job may render.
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
svc_query="${TMP_DIR}/absent-service-thanos-query.yaml"
extract_kind_name "${enabled}" Service thanos-query >"${svc_query}"
if [ -s "${svc_query}" ]; then
  fail "standalone Service thanos-query still renders"
fi
obs_services="${TMP_DIR}/obs-services.yaml"
extract_kind_ns "${enabled}" Service osac-observability >"${obs_services}"
for name in thanos-receive thanos-receive-headless thanos-store-headless \
  thanos-compactor-headless; do
  reject "${obs_services}" "name: ${name}"
done
reject "${obs_services}" 'port: 19291'
reject "${obs_services}" 'name: remote-write'
reject "${enabled}" 'service.beta.openshift.io/serving-cert-secret-name: thanos-receive-tls'
reject "${enabled}" 'name: osac-observability-remote-write'
reject "${enabled}" 'name: metrics-stamper'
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

echo "checking the inventory exporter"
# The exporter owns the osac_*_owner_info families: one Deployment, one UWM
# ServiceMonitor, read-only inventory RBAC, and its own ServiceAccount.
exporter="${TMP_DIR}/inventory-exporter-deployment.yaml"
extract_kind_name "${enabled}" Deployment inventory-exporter >"${exporter}"
require "${exporter}" 'name: inventory-exporter'
require "${exporter}" '- /inventory-exporter'
require "${exporter}" 'serviceAccountName: inventory-exporter'
expect_count "${exporter}" 'replicas: 1' 1
exporter_monitor="${TMP_DIR}/inventory-exporter-monitor.yaml"
extract_kind_name "${enabled}" ServiceMonitor inventory-exporter >"${exporter_monitor}"
require "${exporter_monitor}" 'apiVersion: monitoring.coreos.com/v1'
require "${exporter_monitor}" 'honorLabels: true'
require "${exporter_monitor}" 'replacement: inventory-exporter'
# Ownership is provider-class: the platform scope must not enumerate it.
require "${exporter_monitor}" 'regex: "(osac_(vm|volume|hosted_cluster)_owner_info)"'
require "${exporter_monitor}" 'replacement: provider'
exporter_role="${TMP_DIR}/inventory-exporter-role.yaml"
extract_kind_name "${enabled}" ClusterRole osac-inventory-exporter >"${exporter_role}"
require "${exporter_role}" 'resources: ["clusterorders", "computeinstances", "volumes"]'
require "${exporter_role}" 'verbs: ["get", "list", "watch"]'
reject "${disabled}" 'name: inventory-exporter'

echo "checking the network policies front the admin gates and the exporter"
policies="${TMP_DIR}/networkpolicies.yaml"
extract_kind_ns "${enabled}" NetworkPolicy osac-observability >"${policies}"
# Two policies: the admin query gates and the inventory exporter, whose only
# admitted client is the user workload Prometheus.
expect_count "${policies}" '^kind: NetworkPolicy' 2
require "${policies}" 'name: thanos-query-auth-proxy'
require "${policies}" 'name: inventory-exporter'
require "${policies}" 'kubernetes.io/metadata.name: openshift-user-workload-monitoring'
expect_count "${policies}" 'port: 8080' 1
# Only the gate port is admitted from the router. The allowlist (9091) and any
# OAuth proxy ports must stay unreachable from other pods, or the token check can
# be skipped by connecting to the proxy pod IP.
require "${policies}" 'network.openshift.io/policy-group: ingress'
require "${policies}" 'port: 9092'
reject "${policies}" 'port: 9091'
reject "${policies}" 'port: 4180'
reject "${policies}" 'port: 4181'
for policy in thanos-authorizer thanos-store thanos-receive \
  thanos-compactor metrics-stamper; do
  reject "${policies}" "name: ${policy}"
done
reject "${policies}" 'podSelector: {}'
reject "${policies}" 'osac.openshift.io/tenant'
reject "${policies}" 'egress:'

echo "checking the admin query routes and proxies"
# The Routes take their hosts from global.clusterDomain, which the enabled
# render leaves empty, so render one revision with the domain set.
admin="${TMP_DIR}/admin.yaml"
"${HELM_BIN}" "${COMMON_ARGS[@]}" "${OBS_ARGS[@]}" \
  --set global.clusterDomain=apps.example.com >"${admin}"
admin_routes="${TMP_DIR}/admin-routes.yaml"
extract_kind_ns "${admin}" Route osac-observability >"${admin_routes}"
# Exactly one Route per admin path.
expect_count "${admin_routes}" '^kind: Route' 2
for route in thanos-query-admin thanos-query-admin-openshift; do
  route_doc="${TMP_DIR}/route-${route}.yaml"
  extract_kind_name "${admin}" Route "${route}" >"${route_doc}"
  require "${route_doc}" "name: ${route}"
  require "${route_doc}" "host: ${route}-osac-observability.apps.example.com"
  # Each Route reaches its own proxy Service.
  expect_count "${route_doc}" "^    name: ${route}\$" 1
  service_doc="${TMP_DIR}/service-${route}.yaml"
  extract_kind_name "${admin}" Service "${route}" >"${service_doc}"
  require "${service_doc}" 'port: 9091'
  require "${service_doc}" 'targetPort: gate'
  require "${service_doc}" 'app.kubernetes.io/component: query-auth-proxy'
done
expect_count "${admin_routes}" '^    name: thanos-query$' 0

# Both admin Routes serve the same five-endpoint allowlist through one shared
# implementation, so both must mount the same ConfigMap, forward to MCO, and
# carry no browser sign-in container.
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
  # The allowlist sidecar forwards to the MCO query endpoint, not to an
  # in-cluster Thanos Query.
  require "${proxy_doc}" 'value: https://mco.example.com/api/metrics/v1/default'
  # The MCO hop is mTLS: the CA and the client key pair are mounted, the
  # environment names all three files, and no token projection remains.
  require "${proxy_doc}" 'name: UPSTREAM_CA_FILE'
  require "${proxy_doc}" 'value: /etc/mco/ca.crt'
  require "${proxy_doc}" 'name: UPSTREAM_CERT_FILE'
  require "${proxy_doc}" 'value: /etc/mco/tls.crt'
  require "${proxy_doc}" 'name: UPSTREAM_KEY_FILE'
  require "${proxy_doc}" 'value: /etc/mco/tls.key'
  require "${proxy_doc}" 'mountPath: /etc/mco'
  require "${proxy_doc}" 'name: "mco-query-ca"'
  require "${proxy_doc}" 'name: "mco-client-cert"'
  require "${proxy_doc}" 'key: "tls.crt"'
  require "${proxy_doc}" 'key: "tls.key"'
  require "${proxy_doc}" 'path: ca.crt'
  reject "${proxy_doc}" 'serviceAccountToken'
  reject "${proxy_doc}" 'thanos-query.osac-observability.svc.cluster.local'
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
# Every arm is scoped: the infrastructure admin sees the platform visibility
# class alone, the provider admin both classified classes and never an
# unclassified series.
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'name: SCOPE_LABEL'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: visibility'
require "${TMP_DIR}/deployment-thanos-query-admin-openshift.yaml" 'value: platform'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'name: SCOPE_LABEL'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: visibility'
require "${TMP_DIR}/deployment-thanos-query-admin.yaml" 'value: "platform|provider"'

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
reject "${disabled}" 'namespace: osac-observability'

echo "Observability component render checks passed."
