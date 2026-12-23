#!/usr/bin/env bash

# Exercises the observability pre-install prerequisite gate without a cluster.
# The gate script is run from the chart's files/ directory; oc and getent are
# stubbed in a temporary PATH so every abort path and the success path are
# covered locally.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "${SCRIPT_DIR}/../.." && pwd)
GATE="${REPO_ROOT}/osac-installer/charts/osac/files/validate-observability.sh"
TMP_DIR=$(mktemp -d)
trap 'rm -rf "${TMP_DIR}"' EXIT
STUB_DIR="${TMP_DIR}/bin"
mkdir -p "${STUB_DIR}"

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

# The stubs answer from environment variables so each case states only what it
# changes. Every invocation is appended to STUB_CALLS so a case can prove that
# the gate created and labeled the namespace before it checked the Secret.
cat >"${STUB_DIR}/oc" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${STUB_CALLS:-/dev/null}"
case "$*" in
  "get namespace osac-observability -o name")
    case "${STUB_NAMESPACE:-absent}" in
      present)
        echo "namespace/osac-observability"
        ;;
      forbidden)
        echo 'Error from server (Forbidden): namespaces "osac-observability" is forbidden' >&2
        exit 1
        ;;
      *)
        echo 'Error from server (NotFound): namespaces "osac-observability" not found' >&2
        exit 1
        ;;
    esac
    ;;
  "create namespace osac-observability")
    echo "namespace/osac-observability created"
    ;;
  "get secret "*" -n osac-observability -o jsonpath="*)
    if [ "${STUB_SECRET:-missing}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): secrets \"${name}\" not found" >&2
      exit 1
    fi
    # STUB_SECRET_KEYS lists the keys the Secret carries. An omitted key makes
    # jsonpath print nothing, like a real Secret without that key.
    key=$(printf '%s' "$*" | sed -n 's/.*jsonpath={\.data\.\([A-Za-z0-9_]*\)}.*/\1/p')
    case ",${STUB_SECRET_KEYS:-AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY}," in
      *",${key},"*) echo "c2VjcmV0" ;;
    esac
    ;;
  "get secret "*" -n osac-observability")
    if [ "${STUB_SECRET:-missing}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): secrets \"${name}\" not found" >&2
      exit 1
    fi
    ;;
  "get configmap "*" -n osac-observability"*)
    if [ "${STUB_CA_CONFIGMAP:-missing}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): configmaps \"${name}\" not found" >&2
      exit 1
    fi
    if [[ $* == *jsonpath=* ]]; then cat "${STUB_CA_FILE}"; fi
    ;;
  "get statefulset thanos-receive -n osac-observability --ignore-not-found -o name")
    case "${STUB_STANDALONE_RECEIVE:-absent}" in
      deployed) echo statefulset.apps/thanos-receive ;;
      forbidden|timeout) echo 'NotFound proxy error' >&2; exit 1 ;;
    esac
    ;;
  "get --raw /apis/cert-manager.io/v1")
    if [ "${STUB_CERTMANAGER:-missing}" != "served" ]; then
      echo 'Error from server (NotFound): the server could not find the requested resource' >&2
      exit 1
    fi
    ;;
  *)
    echo "unexpected oc invocation: $*" >&2
    exit 2
    ;;
esac
STUB
chmod +x "${STUB_DIR}/oc"

cat >"${STUB_DIR}/getent" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
if [ "$2" = "no-such-host" ]; then
  exit 2
fi
echo "$2"
STUB
chmod +x "${STUB_DIR}/getent"

export PATH="${STUB_DIR}:${PATH}"
export OBS_SECRET_NAME=thanos-object-storage
export OBS_SECRET_NAMESPACE=osac-observability
export OBS_ENDPOINT=https://s3.example.com
export OBSERVABILITY_ENABLED=true

# expect_exit <name> <expected-status> <expected-message> <env assignments...>
expect_exit() {
  local name=$1
  local expected_status=$2
  local expected_message=$3
  shift 3

  local output="${TMP_DIR}/${name}.log"
  local status=0
  # shellcheck disable=SC2086 # the extra arguments are KEY=VALUE assignments
  env "$@" bash -c 'source "$1"; if [[ $backend == acm ]]; then source "$2"; fi' _ \
    "${GATE}" "${GATE%/*}/validate-acm-ca.sh" >"${output}" 2>&1 || status=$?
  if [ "${status}" != "${expected_status}" ]; then
    echo "ERROR: ${name} exited ${status}, expected ${expected_status}" >&2
    cat "${output}" >&2
    exit 1
  fi
  if ! grep -Fq -- "${expected_message}" "${output}"; then
    echo "ERROR: ${name} did not report ${expected_message@Q}" >&2
    cat "${output}" >&2
    exit 1
  fi
  echo "ok: ${name}"
}

# expect_calls <calls-file> <exact oc invocation...>: asserts that every listed
# invocation was made, in no particular order.
expect_calls() {
  local calls=$1
  local call
  shift
  for call in "$@"; do
    if ! grep -Fxq -- "${call}" "${calls}"; then
      echo "ERROR: expected oc invocation ${call@Q} was not made" >&2
      cat "${calls}" >&2 || true
      exit 1
    fi
  done
}

echo "checking the observability prerequisite gate"

expect_exit empty-secret 1 \
  'global.observability.objectStorage.secretName must name an existing Secret when observability is enabled' \
  OBS_SECRET_NAME=

expect_exit empty-endpoint 1 \
  'global.observability.objectStorage.endpoint must be set when observability is enabled' \
  OBS_ENDPOINT=

expect_exit missing-secret 1 \
  'observability object-storage Secret "thanos-object-storage" was not found in namespace "osac-observability"' \
  STUB_NAMESPACE=present STUB_SECRET=missing

# aws_sdk_auth needs both keys. A Secret with only one would fail every
# Receive, Store and Compactor bucket call.
expect_exit missing-secret-key 1 \
  'observability object-storage Secret "thanos-object-storage" has no AWS_SECRET_ACCESS_KEY key in namespace "osac-observability"' \
  STUB_NAMESPACE=present STUB_SECRET=present STUB_SECRET_KEYS=AWS_ACCESS_KEY_ID \
  STUB_CERTMANAGER=served

expect_exit forbidden-namespace 1 \
  'could not read namespace "osac-observability"' \
  STUB_NAMESPACE=forbidden

# On a first install no chart resource exists yet, so the gate itself creates
# osac-observability. The Secret must then exist: skipping the check because the
# namespace was new let an enabled install come up without object storage.
first_install_calls="${TMP_DIR}/first-install.calls"
expect_exit first-install-missing-secret 1 \
  'observability object-storage Secret "thanos-object-storage" was not found in namespace "osac-observability"' \
  STUB_NAMESPACE=absent STUB_SECRET=missing STUB_CERTMANAGER=served \
  STUB_CALLS="${first_install_calls}"
expect_calls "${first_install_calls}" \
  'get namespace osac-observability -o name' \
  'create namespace osac-observability'

first_install_ok_calls="${TMP_DIR}/first-install-ok.calls"
expect_exit first-install-creates-namespace 0 \
  'observability prerequisites validated' \
  STUB_NAMESPACE=absent STUB_SECRET=present STUB_CERTMANAGER=served \
  STUB_SECRET_KEYS=AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY \
  STUB_CALLS="${first_install_ok_calls}"
expect_calls "${first_install_ok_calls}" \
  'create namespace osac-observability'

# An upgrade reuses the existing namespace and must not create or relabel it.
upgrade_calls="${TMP_DIR}/upgrade.calls"
expect_exit upgrade-validates 0 'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_SECRET=present STUB_CERTMANAGER=served \
  STUB_CALLS="${upgrade_calls}"
if grep -Fxq -- 'create namespace osac-observability' "${upgrade_calls}"; then
  fail "an existing namespace must not be created again"
fi
if grep -Fq -- 'label namespace' "${upgrade_calls}"; then
  fail "the gate must not label the namespace"
fi

expect_exit unresolvable-endpoint 1 \
  'observability object-storage endpoint host "no-such-host" does not resolve' \
  STUB_NAMESPACE=present STUB_SECRET=present OBS_ENDPOINT=https://no-such-host/

expect_exit missing-cert-manager 1 \
  'the cert-manager.io/v1 API is not served; install cert-manager before enabling observability' \
  STUB_NAMESPACE=present STUB_SECRET=present STUB_CERTMANAGER=missing

expect_exit validated 0 'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_SECRET=present STUB_CERTMANAGER=served \
  STUB_SECRET_KEYS=AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY

expect_exit disabled 0 'observability is disabled; skipping prerequisites' \
  OBSERVABILITY_ENABLED=false

# ---- ACM backend branches ----
export STUB_CA_FILE="${TMP_DIR}/ca.crt"
openssl req -x509 -newkey rsa:2048 -nodes -subj /CN=test -days 1 \
  -keyout "${TMP_DIR}/key" -out "${STUB_CA_FILE}" 2>/dev/null
# backend=acm must not require the standalone bucket settings: no Secret with
# AWS keys, no endpoint DNS check. It must create the namespace (the gates run
# there) and require the query CA ConfigMap.

expect_exit acm-disabled 0 'observability is disabled; skipping prerequisites' \
  OBSERVABILITY_ENABLED=false OBS_BACKEND=acm

expect_exit acm-missing-query-url 1 \
  'global.observability.acm.queryURL must be set when global.observability.backend is "acm"' \
  OBS_BACKEND=acm OBS_ACM_QUERY_URL=

expect_exit acm-missing-ca-config-map 1 \
  'global.observability.acm.queryCAConfigMap must be set when global.observability.backend is "acm"' \
  OBS_BACKEND=acm \
  OBS_ACM_QUERY_URL=https://observability.example.com/api/metrics \
  OBS_ACM_QUERY_CA_CONFIG_MAP=

expect_exit acm-missing-token-audience 1 \
  'global.observability.acm.queryTokenAudience must be set when global.observability.backend is "acm"' \
  OBS_BACKEND=acm \
  OBS_ACM_QUERY_URL=https://observability.example.com/api/metrics \
  OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca \
  OBS_ACM_QUERY_TOKEN_AUDIENCE=

# The CA ConfigMap must exist in osac-observability; the backend identity
# reads it to trust the hub route.
expect_exit acm-missing-ca-config-map-object 1 \
  'observability query CA ConfigMap "acm-query-ca" was not found in namespace "osac-observability"' \
  OBS_BACKEND=acm \
  OBS_ACM_QUERY_URL=https://observability.example.com/api/metrics \
  OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca \
  OBS_ACM_QUERY_TOKEN_AUDIENCE=osac-observability \
  STUB_NAMESPACE=present STUB_SECRET=missing STUB_CA_CONFIGMAP=missing

acm_first_install_calls="${TMP_DIR}/acm-first-install.calls"
expect_exit acm-first-install-creates-namespace 0 \
  'observability prerequisites validated' \
  OBS_BACKEND=acm \
  OBS_ACM_QUERY_URL=https://observability.example.com/api/metrics \
  OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca \
  OBS_ACM_QUERY_TOKEN_AUDIENCE=osac-observability \
  STUB_NAMESPACE=absent STUB_SECRET=missing STUB_CA_CONFIGMAP=present \
  STUB_CERTMANAGER=served \
  STUB_CALLS="${acm_first_install_calls}"
expect_calls "${acm_first_install_calls}" \
  'create namespace osac-observability'

# A live switch is rejected: silently retiring Receive while it holds the only
# copy of the history would strand the platform write path. The probe uses
# the standalone Receive StatefulSet, which no ACM-mode render creates.
expect_exit acm-live-switch-rejected 1 \
  'refusing the unsafe live switch to the ACM backend' \
  OBS_BACKEND=acm \
  OBS_ACM_QUERY_URL=https://observability.example.com/api/metrics \
  OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca \
  OBS_ACM_QUERY_TOKEN_AUDIENCE=osac-observability \
  STUB_NAMESPACE=present STUB_SECRET=missing STUB_CA_CONFIGMAP=present \
  STUB_STANDALONE_RECEIVE=deployed

# When the probe cannot tell whether the standalone stack is deployed (any
# error other than NotFound), the gate fails closed with the cutover
# procedure named instead of guessing.
expect_exit acm-live-switch-unknown-state 1 \
  'run the documented standalone-to-ACM cutover procedure' \
  OBS_BACKEND=acm \
  OBS_ACM_QUERY_URL=https://observability.example.com/api/metrics \
  OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca \
  OBS_ACM_QUERY_TOKEN_AUDIENCE=osac-observability \
  STUB_NAMESPACE=present STUB_SECRET=missing STUB_CA_CONFIGMAP=present \
  STUB_STANDALONE_RECEIVE=forbidden

# The gate's ACM happy path: prerequisites set, namespace present, CA
# ConfigMap found, no standalone stack deployed. The remote-write cleanup
# itself is not exercised here: the Job renders only through an in-cluster
# lookup that `helm template` cannot reach, so the render test covers it.
expect_exit acm-validated 0 \
  'observability prerequisites validated' \
  OBS_BACKEND=acm \
  OBS_ACM_QUERY_URL=https://observability.example.com/api/metrics \
  OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca \
  OBS_ACM_QUERY_TOKEN_AUDIENCE=osac-observability \
  STUB_NAMESPACE=present STUB_SECRET=missing STUB_CA_CONFIGMAP=present \
  STUB_CERTMANAGER=served

expect_exit acm-inconclusive-inventory 1 'could not determine' \
  OBS_BACKEND=acm OBS_ACM_QUERY_URL=https://hub.example \
  OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca OBS_ACM_QUERY_TOKEN_AUDIENCE=osac \
  STUB_NAMESPACE=present STUB_CA_CONFIGMAP=present STUB_STANDALONE_RECEIVE=timeout
# Render the real hook with lookup calls bound to a local object inventory.
chart="${TMP_DIR}/lookup"
mkdir -p "${chart}/templates"
printf 'apiVersion: v2\nname: lookup\nversion: 0.1.0\n' >"${chart}/Chart.yaml"
cat >"${chart}/templates/_helpers.tpl" <<'EOF'
{{- define "osac.fullname" -}}osac{{- end -}}
{{- define "fixture.lookup" -}}
{{- $key := printf "%s/%s/%s/%s" (index . 1) (index . 2) (index . 3) (index . 4) -}}
{{- index (index . 0) $key | default dict | toJson -}}
{{- end -}}
EOF
sed -E 's/lookup ("[^"]*" "[^"]*" "[^"]*" "[^"]*")/(include "fixture.lookup" (list $.Values.inventory \1) | fromJson)/g' \
  "${REPO_ROOT}/osac-installer/charts/osac/templates/hooks/observability-remote-write.yaml" >"${chart}/templates/hook.yaml"
lookup_case() {
  local expected=$1 key=$2 object=$3 output
  printf 'global: {observability: {enabled: true, backend: acm}}\ninventory:\n  "%s": %s\n' \
    "$key" "$object" >"${chart}/values.yaml"
  if output=$(helm template fixture "${chart}" 2>&1); then
    [[ -z $expected && -z $output ]] || fail "unexpected acceptance or Job for $key $object: $output"
  else
    [[ -n $expected && $output == *"$expected"* ]] || fail "unexpected lookup failure: $output"
  fi
}
platform=v1/ConfigMap/openshift-monitoring/cluster-monitoring-config
uwm=v1/ConfigMap/openshift-user-workload-monitoring/user-workload-monitoring-config
lookup_case '' "$platform" '{data: {config.yaml: "prometheusK8s: {remoteWrite: [{name: other, url: https://team}]}"}}'
lookup_case 'legacy osac' "$platform" '{data: {config.yaml: "prometheusK8s: {remoteWrite: [{name: osac}]}"}}'
lookup_case 'legacy osac' "$uwm" '{data: {config.yaml: "prometheus: {remoteWrite: [{name: osac}]}"}}'
for malformed in '[' 'prometheusK8s: scalar' 'prometheusK8s: {remoteWrite: {}}' 'prometheusK8s: {remoteWrite: [scalar]}'; do
  lookup_case 'cannot verify' "$platform" "{data: {config.yaml: \"$malformed\"}}"
done
lookup_case 'standalone inventory' apps/v1/Deployment/osac-observability/thanos-store '{kind: Deployment}'
lookup_case 'standalone inventory' apps/v1/StatefulSet/osac-observability/thanos-compactor '{kind: StatefulSet}'
lookup_case 'standalone inventory' apps/v1/Deployment/osac-observability/metrics-stamper '{kind: Deployment}'
lookup_case 'standalone inventory' apps/v1/StatefulSet/osac-observability/thanos-receive '{kind: StatefulSet}'
lookup_case 'standalone inventory' apps/v1/Deployment/osac-observability/thanos-query '{kind: Deployment}'
lookup_case 'standalone inventory' v1/PersistentVolumeClaim/osac-observability/ '{items: [{kind: PersistentVolumeClaim}]}'
echo invalid >"${TMP_DIR}/invalid"
for file in /dev/null "${TMP_DIR}/invalid"; do
  expect_exit acm-bad-ca 1 'invalid or empty ca.crt' OBS_BACKEND=acm \
    OBS_ACM_QUERY_URL=https://hub.example OBS_ACM_QUERY_CA_CONFIG_MAP=acm-query-ca \
    OBS_ACM_QUERY_TOKEN_AUDIENCE=osac STUB_CA_CONFIGMAP=present STUB_CA_FILE="$file"
done
echo 'Observability prerequisite gate checks passed.'
