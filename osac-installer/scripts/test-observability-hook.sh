#!/usr/bin/env bash

# Exercises the observability pre-install prerequisite gate and the UWM
# enablement hook without a cluster. ACM Multicluster Observability is the only
# backend: the gate validates the MCO query URL, its serving CA ConfigMap and
# the mTLS client-certificate Secret, and the post-install enable-uwm hook
# merges enableUserWorkload into the shared cluster-monitoring-config so the
# install no longer deadlocks waiting for a manual UWM step. The stubbed oc
# serves the current config.yaml from a file and captures the patched body, so
# the merge fixtures prove the other keys survive, no standalone remote-write
# entry is written, a re-run is a no-op and a disabled feature changes nothing.
# Both scripts are run from the chart's files/ directory.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "${SCRIPT_DIR}/../.." && pwd)
GATE="${REPO_ROOT}/osac-installer/charts/osac/files/validate-observability.sh"
ENABLE_UWM="${REPO_ROOT}/osac-installer/charts/osac/files/enable-uwm.sh"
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
# the gate created the namespace before it checked the CA and certificate.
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
  "get configmap cluster-monitoring-config -n openshift-monitoring -o jsonpath="*)
    # The gate and the hook both read the live config. jsonpath splits field
    # names on '.', so the invocation must escape the data key's dot; an
    # unescaped read returns nothing and would let the merge wipe the shared
    # config down to the single key. STUB_CM_CONFIG, when set, holds the
    # config.yaml the stub serves; without it the legacy STUB_UWM answer keeps
    # the gate cases readable. STUB_CM_READ_ERROR makes the read itself fail,
    # the way a transient API error does. The hook's read also requests the
    # resourceVersion and joins it to the data with __OSAC_RV_SEP__, so the
    # stub answers that shape with STUB_CM_RESOURCE_VERSION prepended.
    case "$*" in
      *__OSAC_RV_SEP__*) hook_read=yes ;;
      *) hook_read=no ;;
    esac
    case "$*" in
      *'{.data.config\.yaml}'*) ;;
      *"jsonpath="*)
        echo 'unescaped data key in jsonpath' >&2
        exit 2
        ;;
    esac
    if [ "${STUB_CM_READ_ERROR:-}" = "yes" ]; then
      echo 'Error from server (Timeout): request timed out' >&2
      exit 1
    fi
    if [ "${hook_read}" = "yes" ]; then
      printf '%s__OSAC_RV_SEP__' "${STUB_CM_RESOURCE_VERSION:-42}"
    fi
    if [ -n "${STUB_CM_CONFIG:-}" ]; then
      cat "${STUB_CM_CONFIG}"
    elif [ "${STUB_UWM:-enabled}" = "enabled" ]; then
      printf 'enableUserWorkload: true\n'
    fi
    ;;
  # The enable-uwm hook patches the shared ConfigMap with a JSON merge body.
  # The stub records the whole invocation and captures the body so the
  # fixtures can assert on the exact patched config.yaml.
  "patch configmap cluster-monitoring-config -n openshift-monitoring "*)
    printf '%s\n' "$*" >>"${STUB_PATCH_CALLS:-/dev/null}"
    printf '%s\n' "${@: -1}" >"${STUB_PATCHED_BODY:?STUB_PATCHED_BODY not set}"
    echo 'configmap/cluster-monitoring-config patched'
    ;;
  # The scrape-CA copy reads the platform service-CA bundle. STUB_CA_BUNDLE
  # holds the bundle the stub serves; empty means the bundle is absent and
  # the hook logs a notice without failing. STUB_CA_SOURCE=forbidden makes
  # the read itself fail the way an RBAC-denied read does.
  # The MCO platform-metrics gate reads the MultiClusterObservability CR.
  # STUB_MCO_API=missing simulates a hub without MCO installed;
  # STUB_MCO_ENABLED controls the capabilities value the stub serves, and
  # STUB_MCO_ENABLED=unset simulates the legacy CR (nil field) that traps
  # the inverted enableMetrics defaulting.
  "get --raw /apis/observability.open-cluster-management.io/v1beta2")
    if [ "${STUB_MCO_API:-served}" = "missing" ]; then
      echo 'Error from server (NotFound): the server could not find the requested resource' >&2
      exit 1
    fi
    echo 'api resources served'
    ;;
  "get multiclusterobservability "*)
    case "${STUB_MCO_READ:-ok}" in
      missing)
        echo 'Error from server (NotFound): multiclusterobservabilities.observability.open-cluster-management.io "observability" not found' >&2
        exit 1
        ;;
    esac
    case "${STUB_MCO_ENABLED:-true}" in
      true) printf 'true\n' ;;
      false) printf 'false\n' ;;
      unset) : ;;
    esac
    ;;
  "get configmap serving-certs-ca-bundle -n openshift-monitoring -o jsonpath="*)
    if [ "${STUB_CA_SOURCE:-readable}" = "forbidden" ]; then
      echo 'Error from server (Forbidden): configmaps "serving-certs-ca-bundle" is forbidden' >&2
      exit 1
    fi
    if [ -n "${STUB_CA_BUNDLE:-}" ]; then
      printf '%s' "${STUB_CA_BUNDLE}"
    fi
    ;;
  # The scrape-CA target lookup and update in the release namespace.
  "get configmap osac-observability-uwm-ca -n osac -o jsonpath="*)
    [ -n "${STUB_TARGET_CA_BUNDLE:-}" ] && printf '%s' "${STUB_TARGET_CA_BUNDLE}"
    ;;
  "get configmap osac-observability-uwm-ca -n osac")
    if [ "${STUB_TARGET_CA_EXISTS:-absent}" != "present" ]; then
      echo 'Error from server (NotFound): configmaps "osac-observability-uwm-ca" not found' >&2
      exit 1
    fi
    ;;
  "patch configmap osac-observability-uwm-ca -n osac "*)
    printf '%s\n' "$*" >>"${STUB_TARGET_PATCH_CALLS:-/dev/null}"
    printf '%s\n' "${@: -1}" >"${STUB_TARGET_PATCHED_BODY:?STUB_TARGET_PATCHED_BODY not set}"
    echo 'configmap/osac-observability-uwm-ca patched'
    ;;
  "create -f -" | "create -f "*)
    printf '%s\n' "$*" >>"${STUB_CREATE_CALLS:-/dev/null}"
    cat >"${STUB_CREATED_MANIFEST:?STUB_CREATED_MANIFEST not set}"
    echo 'configmap/osac-observability-uwm-ca created'
    ;;
  "get configmap "*" -n osac-observability")
    if [ "${STUB_CA:-present}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): configmaps \"${name}\" not found" >&2
      exit 1
    fi
    ;;
  # The gate reads the configured CA key the way it reads the Secret keys: a
  # missing ConfigMap fails before this case, an omitted key prints nothing.
  # jsonpath splits field names on '.', so the invocation must escape the
  # data key's dot (the sed captures the escaped form and the expansion below
  # unescapes it); an unescaped dotted read is rejected the way the
  # config.yaml case is, because a real oc returns nothing for it and the
  # gate would fail an install whose keys exist.
  "get configmap "*" -n osac-observability -o jsonpath="*)
    if [ "${STUB_CA:-present}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): configmaps \"${name}\" not found" >&2
      exit 1
    fi
    key=$(printf '%s' "$*" | sed -n 's/.*jsonpath={\.data\.\([A-Za-z0-9._\\-]*\)}.*/\1/p')
    case "${key}" in
      *\\*) key=${key//\\./.} ;;
      *.*)
        echo 'unescaped data key in jsonpath' >&2
        exit 2
        ;;
    esac
    case ",${STUB_CA_KEYS:-ca.crt}," in
      *",${key},"*) echo "Y2VydA==" ;;
    esac
    ;;
  "get secret "*" -n osac-observability -o jsonpath="*)
    if [ "${STUB_SECRET:-present}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): secrets \"${name}\" not found" >&2
      exit 1
    fi
    # STUB_SECRET_KEYS lists the keys the Secret carries. An omitted key makes
    # jsonpath print nothing, like a real Secret without that key. The dot
    # escaping is enforced exactly as for the CA ConfigMap read above.
    key=$(printf '%s' "$*" | sed -n 's/.*jsonpath={\.data\.\([A-Za-z0-9._\\-]*\)}.*/\1/p')
    case "${key}" in
      *\\*) key=${key//\\./.} ;;
      *.*)
        echo 'unescaped data key in jsonpath' >&2
        exit 2
        ;;
    esac
    case ",${STUB_SECRET_KEYS:-tls.crt,tls.key}," in
      *",${key},"*) echo "c2VjcmV0" ;;
    esac
    ;;
  "get secret "*" -n osac-observability")
    if [ "${STUB_SECRET:-present}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): secrets \"${name}\" not found" >&2
      exit 1
    fi
    ;;
  "get --raw /apis/monitoring.coreos.com/v1")
    if [ "${STUB_MONITORING_API:-served}" != "served" ]; then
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
export OBS_ACM_QUERY_URL=https://mco.example.com/api/metrics/v1/default
export OBS_ACM_CA_CONFIGMAP=mco-query-ca
export OBS_ACM_CERT_SECRET=mco-client-cert
export OBS_ACM_CERT_KEY=tls.crt
export OBS_ACM_KEY_KEY=tls.key
export OBSERVABILITY_ENABLED=true
# The scrape-CA copy targets the release namespace the hook Job receives.
export OBS_SM_CA_NAMESPACE=osac

# expect_exit <name> <expected-status> <expected-message> <env assignments...>
expect_exit() {
  local name=$1 expected_status=$2 expected_message=$3
  shift 3
  local out status
  echo "checking ${name}"
  if out=$(env "$@" bash "${GATE}" 2>&1); then
    status=0
  else
    status=$?
  fi
  if [ "${status}" != "${expected_status}" ]; then
    echo "ERROR: ${name} exited ${status}, expected ${expected_status}" >&2
    printf '%s\n' "${out}" >&2
    exit 1
  fi
  if ! printf '%s\n' "${out}" | grep -Fq -- "${expected_message}"; then
    echo "ERROR: ${name} did not report '${expected_message}'" >&2
    printf '%s\n' "${out}" >&2
    exit 1
  fi
}

# expect_calls <calls-file> <exact oc invocation...>: asserts that every listed
# invocation was made, in no particular order.
expect_calls() {
  local calls=$1
  shift
  local wanted
  for wanted in "$@"; do
    if ! grep -Fxq -- "${wanted}" "${calls}"; then
      echo "ERROR: expected oc invocation '${wanted}'" >&2
      printf '%s\n' "--- calls ---" >&2
      cat "${calls}" >&2
      exit 1
    fi
  done
}

echo "checking the observability prerequisite gate"

expect_exit empty-query-url 1 \
  'global.observability.acm.queryURL must be set when observability is enabled' \
  OBS_ACM_QUERY_URL=

expect_exit empty-ca-configmap 1 \
  'global.observability.acm.queryCAConfigMap must name an existing ConfigMap when observability is enabled' \
  OBS_ACM_CA_CONFIGMAP=

expect_exit empty-client-cert 1 \
  'global.observability.acm.clientCertSecret.name must name an existing Secret when observability is enabled' \
  OBS_ACM_CERT_SECRET=

expect_exit unresolvable-endpoint 1 \
  'observability MCO query endpoint host "no-such-host" does not resolve' \
  OBS_ACM_QUERY_URL=https://no-such-host/

expect_exit forbidden-namespace 1 \
  'could not read namespace "osac-observability"' \
  STUB_NAMESPACE=forbidden

expect_exit missing-ca-configmap 1 \
  'observability MCO CA ConfigMap "mco-query-ca" was not found in namespace "osac-observability"' \
  STUB_NAMESPACE=present STUB_CA=missing

expect_exit missing-ca-configmap-key 1 \
  'observability MCO CA ConfigMap "mco-query-ca" has no ca.crt key in namespace "osac-observability"' \
  STUB_NAMESPACE=present STUB_CA=present STUB_CA_KEYS=service-ca.crt STUB_SECRET=present

expect_exit missing-client-cert-secret 1 \
  'observability MCO client-certificate Secret "mco-client-cert" was not found in namespace "osac-observability"' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=missing

# mTLS needs both keys. A Secret with only the certificate would fail every
# query to MCO.
expect_exit missing-client-cert-key 1 \
  'observability MCO client-certificate Secret "mco-client-cert" has no tls.key key in namespace "osac-observability"' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present STUB_SECRET_KEYS=tls.crt

# On a first install no chart resource exists yet, so the gate itself creates
# osac-observability. The CA and certificate must then exist: skipping the check
# because the namespace was new let an enabled install come up without a query
# path to MCO.
first_install_calls="${TMP_DIR}/first-install.calls"
expect_exit first-install-missing-ca 1 \
  'observability MCO CA ConfigMap "mco-query-ca" was not found in namespace "osac-observability"' \
  STUB_NAMESPACE=absent STUB_CA=missing \
  STUB_CALLS="${first_install_calls}"
expect_calls "${first_install_calls}" \
  'get namespace osac-observability -o name' \
  'create namespace osac-observability'

first_install_ok_calls="${TMP_DIR}/first-install-ok.calls"
expect_exit first-install-creates-namespace 0 \
  'observability prerequisites validated' \
  STUB_NAMESPACE=absent STUB_CA=present STUB_SECRET=present \
  STUB_SECRET_KEYS=tls.crt,tls.key STUB_UWM=enabled STUB_MONITORING_API=served \
  STUB_MCO_ENABLED=true STUB_CALLS="${first_install_ok_calls}"
expect_calls "${first_install_ok_calls}" \
  'create namespace osac-observability'

# An upgrade reuses the existing namespace and must not create or relabel it.
upgrade_calls="${TMP_DIR}/upgrade.calls"
expect_exit upgrade-validates 0 'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_MCO_ENABLED=true STUB_CALLS="${upgrade_calls}"
if grep -Fxq -- 'create namespace osac-observability' "${upgrade_calls}"; then
  fail "an existing namespace must not be created again"
fi
if grep -Fq -- 'label namespace' "${upgrade_calls}"; then
  fail "the gate must not label the namespace"
fi

# UWM enablement belongs to the post-install hook, not the gate: requiring it
# before the hook can run deadlocked every fresh install. A config without the
# key yet must pass the gate; the hook merges the key afterwards.
gate_fresh_calls="${TMP_DIR}/gate-fresh.calls"
expect_exit gate-accepts-uwmenabled-absent 0 \
  'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_SECRET_KEYS=tls.crt,tls.key STUB_CM_CONFIG=/dev/null \
  STUB_MONITORING_API=served STUB_MCO_ENABLED=true STUB_CALLS="${gate_fresh_calls}"
if grep -Fq -- 'label namespace' "${gate_fresh_calls}"; then
  fail "the gate must not label the namespace"
fi

expect_exit missing-monitoring-api 1 \
  'the monitoring.coreos.com/v1 API is not served; enable the OpenShift monitoring stack before enabling observability' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present STUB_UWM=enabled \
  STUB_MONITORING_API=missing

expect_exit validated 0 'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_SECRET_KEYS=tls.crt,tls.key STUB_UWM=enabled STUB_MONITORING_API=served \
  STUB_MCO_ENABLED=true

# The MCO platform-metrics trap: a hub without the MCO API, a missing CR,
# and the legacy inverted-default state must all fail closed with the fix
# named, because none of them produces a signal anywhere else in the stack.
expect_exit mco-api-missing 1 \
  'the observability.open-cluster-management.io/v1beta2 API is not served; install ACM Multicluster Observability before enabling observability' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_UWM=enabled STUB_MONITORING_API=served STUB_MCO_API=missing

expect_exit mco-cr-missing 1 \
  'could not read the MultiClusterObservability CR "observability"; install ACM Multicluster Observability and set spec.capabilities.platform.metrics.default.enabled=true before enabling observability' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_UWM=enabled STUB_MONITORING_API=served STUB_MCO_READ=missing

expect_exit mco-enabled-legacy-unset 1 \
  'MCO 5.0 defaults spoke collection from the legacy enableMetrics field inverted, so a legacy CR silently disables MCOA. Set capabilities.platform.metrics.default.enabled=true explicitly' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_UWM=enabled STUB_MONITORING_API=served STUB_MCO_ENABLED=unset

expect_exit mco-enabled-false 1 \
  'MCO 5.0 defaults spoke collection from the legacy enableMetrics field inverted, so a legacy CR silently disables MCOA. Set capabilities.platform.metrics.default.enabled=true explicitly' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_UWM=enabled STUB_MONITORING_API=served STUB_MCO_ENABLED=false

# A correctly-keyed ConfigMap and Secret pass only because the gate escapes
# the dotted keys in its jsonpath reads. The stub rejects the unescaped form
# the way a real oc answers it with nothing (exit 0, empty output — the bug
# this suite must never permit again), so a regression that drops the
# escaping fails these checks instead of passing vacuously.
for unescaped in \
  'get configmap mco-query-ca -n osac-observability -o jsonpath={.data.ca.crt}' \
  'get secret mco-client-cert -n osac-observability -o jsonpath={.data.tls.key}'; do
  if out=$("${STUB_DIR}/oc" ${unescaped} 2>&1); then
    fail "the stub must reject an unescaped dotted jsonpath key: ${unescaped}"
  fi
  printf '%s\n' "${out}" | grep -Fq 'unescaped data key in jsonpath' ||
    fail "the unescaped jsonpath rejection must name the problem: ${out}"
done

expect_exit disabled 0 'observability is disabled; skipping prerequisites' \
  OBSERVABILITY_ENABLED=false

# ---- UWM enablement hook ----
# run_merge <name> <current-config-file> <extra env...>: runs enable-uwm.sh
# against the stubbed oc with the stub serving <current-config-file> as the
# live config.yaml, and echoes the file holding the patched config.yaml
# (extracted from the JSON patch body; empty when the hook patched nothing).
run_merge() {
  local name=$1 current=$2
  shift 2
  local body="${TMP_DIR}/${name}.body" merged="${TMP_DIR}/${name}.merged"
  echo "checking ${name}" >&2
  rm -f "${body}" "${merged}"
  env "$@" \
    STUB_CM_CONFIG="${current}" \
    STUB_PATCHED_BODY="${body}" \
    bash "${ENABLE_UWM}" >"${TMP_DIR}/${name}.log" 2>&1 || true
  # The body is the JSON patch document; extract the config.yaml value. A
  # missing body means the hook patched nothing (already enabled).
  python3 -c '
import json
import os
import sys

body, merged = sys.argv[1], sys.argv[2]
with open(merged, "w", encoding="utf-8") as handle:
    if os.path.exists(body):
        with open(body, encoding="utf-8") as source:
            raw = source.read()
        if raw.strip():
            handle.write(json.loads(raw)["data"]["config.yaml"])
' "${body}" "${merged}"
  printf '%s' "${merged}"
}

# require_merged <merged-file> <pattern>: asserts the patched config.yaml
# contains the pattern.
require_merged() {
  local merged=$1 pattern=$2
  if ! grep -Fq -- "${pattern}" "${merged}"; then
    echo "ERROR: expected ${pattern@Q} in the patched config.yaml" >&2
    cat "${merged}" >&2
    exit 1
  fi
}

reject_merged() {
  local merged=$1 pattern=$2
  if grep -Fq -- "${pattern}" "${merged}"; then
    echo "ERROR: did not expect ${pattern@Q} in the patched config.yaml" >&2
    cat "${merged}" >&2
    exit 1
  fi
}

echo "checking the UWM enablement hook"

# Feature enabled, UWM config absent: the hook creates the config.yaml with the
# single enableUserWorkload key and patches the ConfigMap.
empty_config="${TMP_DIR}/empty.yaml"
: >"${empty_config}"
merged=$(run_merge uwm-config-absent "${empty_config}")
require_merged "${merged}" 'enableUserWorkload: true'

# UWM already enabled: the hook reports it and patches nothing.
already="${TMP_DIR}/already.yaml"
cat >"${already}" <<'EOF'
enableUserWorkload: true
prometheusK8s:
  retention: 24h
EOF
already_calls="${TMP_DIR}/already.calls"
: >"${already_calls}"
merged=$(run_merge uwm-already-enabled "${already}" STUB_PATCH_CALLS="${already_calls}")
if grep -Fq -- 'patch configmap' "${already_calls}"; then
  fail "an already-enabled UWM config must not be patched"
fi

# UWM config with other keys present: the merge preserves every other key and
# adds exactly the one key. Other workloads' settings are untouched.
shared="${TMP_DIR}/shared.yaml"
cat >"${shared}" <<'EOF'
prometheusK8s:
  retention: 24h
  remoteWrite:
  - name: other-team
    url: https://other-team.example.com/api/v1/write
telemetryManagement: keep
EOF
shared_calls="${TMP_DIR}/shared.calls"
: >"${shared_calls}"
merged=$(run_merge uwm-merge-preserves-keys "${shared}" STUB_PATCH_CALLS="${shared_calls}")
require_merged "${merged}" 'enableUserWorkload: true'
require_merged "${merged}" 'retention: 24h'
require_merged "${merged}" 'name: other-team'
require_merged "${merged}" 'url: https://other-team.example.com/api/v1/write'
require_merged "${merged}" 'telemetryManagement: keep'
# No standalone remote-write entry is ever written by the hook.
reject_merged "${merged}" 'name: osac'
reject_merged "${merged}" 'thanos-receive'
# Exactly one patch: the merge is a single write, not a read-modify-write cycle
# per key.
if [ "$(grep -c -- 'patch configmap' "${shared_calls}")" != "1" ]; then
  fail "expected exactly one patch of cluster-monitoring-config"
fi
# The patch is preconditioned on the resourceVersion the read observed, so a
# concurrent edit is rejected with a conflict instead of silently overwritten.
if ! grep -Fq '"resourceVersion"' "${TMP_DIR}/uwm-merge-preserves-keys.body"; then
  fail "the merge patch must carry the observed resourceVersion"
fi

# Re-run idempotency: running the hook on its own output patches nothing. The
# input is the hook's own output from the previous case.
rerun_calls="${TMP_DIR}/rerun.calls"
: >"${rerun_calls}"
merged=$(run_merge uwm-rerun-noop "${TMP_DIR}/uwm-merge-preserves-keys.merged" \
  STUB_PATCH_CALLS="${rerun_calls}")
if grep -Fq -- 'patch configmap' "${rerun_calls}"; then
  fail "a re-run against the hook's own output must not patch again"
fi

# The feature disabled: the hook is never rendered by the chart (the render
# test rejects osac-observability-enable-uwm in the disabled render), and the
# merge itself carries no enable/disable switch — nothing in its environment
# turns a merge into a removal, so UWM stays untouched on the disable path.

# A failed read must fail the hook: splicing into an unread (empty) document
# would patch config.yaml down to the single key and wipe every other key of
# the shared ConfigMap.
read_error_calls="${TMP_DIR}/read-error.calls"
: >"${read_error_calls}"
echo "checking uwm-read-error"
if env STUB_CM_READ_ERROR=yes STUB_PATCH_CALLS="${read_error_calls}" \
     bash "${ENABLE_UWM}" >"${TMP_DIR}/read-error.log" 2>&1; then
  fail "a failed cluster-monitoring-config read must fail the hook"
fi
grep -Fq 'could not read' "${TMP_DIR}/read-error.log" || {
  echo "ERROR: read-error failure did not name the read error" >&2
  cat "${TMP_DIR}/read-error.log" >&2
  exit 1
}
if grep -Fq -- 'patch configmap' "${read_error_calls}"; then
  fail "a failed read must never be patched"
fi

# refuser <name> <expected-message> (config on stdin): asserts the hook exits
# 1 with the named refusal and patches nothing.
refuser() {
  local name=$1 expected=$2
  local config="${TMP_DIR}/${name}.config.yaml"
  local calls="${TMP_DIR}/${name}.calls"
  cat >"${config}"
  : >"${calls}"
  echo "checking ${name}" >&2
  if env STUB_CM_CONFIG="${config}" STUB_PATCH_CALLS="${calls}" \
       STUB_PATCHED_BODY="${TMP_DIR}/${name}.body" \
       bash "${ENABLE_UWM}" >"${TMP_DIR}/${name}.log" 2>&1; then
    fail "${name} must fail the hook"
  fi
  grep -Fq -- "${expected}" "${TMP_DIR}/${name}.log" || {
    echo "ERROR: ${name} did not report '${expected}'" >&2
    cat "${TMP_DIR}/${name}.log" >&2
    exit 1
  }
  if grep -Fq -- 'patch configmap' "${calls}"; then
    fail "${name} must never patch the shared ConfigMap"
  fi
}

# The image has no YAML parser, so the hook certifies the document with
# shell-level checks and fails loudly — naming the construct — on anything it
# cannot certify. Each case proves no patch is issued: the shared CMO-owned
# ConfigMap never receives a document the hook could not verify.

# Top-level flow-style mappings change the document shape the splice assumes;
# refuse instead. Indented flow indicators (`key: {}` inside a nested value)
# are preserved verbatim by the splice and are certified as safe.
refuser uwm-flow-style 'a YAML flow indicator' <<'EOF'
{prometheusK8s: {retention: 24h}}
EOF

# Indented empty flow maps (cluster-monitoring-operator's default collector
# entries on SNO) are inert under the splice and must not block the merge:
# the hook must patch, and the merged document must keep every input line
# verbatim with enableUserWorkload spliced to true.
cat >"${TMP_DIR}/uwm-indented-flow-map.config.yaml" <<'EOF'
prometheusK8s:
nodeExporter:
  collectors:
    buddyinfo: {}
EOF
merged_file=$(run_merge uwm-indented-flow-map "${TMP_DIR}/uwm-indented-flow-map.config.yaml")
require_merged "${merged_file}" 'enableUserWorkload: true'
require_merged "${merged_file}" 'buddyinfo: {}'

# Document markers: prepending a key above --- turns one document into two.
refuser uwm-document-marker 'a YAML document marker' <<'EOF'
---
prometheusK8s:
  retention: 24h
EOF

# Anchors and aliases: dropping an anchored key line while preserving the
# alias elsewhere leaves an undefined alias; the task constraints call this
# case out explicitly.
refuser uwm-anchor-alias 'a YAML anchor or alias' <<'EOF'
retention: &uwm 24h
other: *uwm
EOF

# A top-level sequence item is not a mapping: refuse rather than splice.
refuser uwm-top-level-sequence 'not a block-style key' <<'EOF'
prometheusK8s:
  retention: 24h
extra:
- a
- b
EOF

# A block-valued or duplicate enableUserWorkload key cannot be read as a
# scalar inline; refuse rather than guess.
refuser uwm-block-valued-key 'a block or empty enableUserWorkload value' <<'EOF'
enableUserWorkload:
  deep: true
EOF

refuser uwm-duplicate-key 'duplicate enableUserWorkload keys' <<'EOF'
enableUserWorkload: true
enableUserWorkload: true
EOF

# The hook also owns the scrape-CA ConfigMap both operator ServiceMonitors
# reference: it copies the platform service-CA bundle into
# osac-observability-uwm-ca in the release namespace, creating the ConfigMap
# when absent and patching only the one key when present.
echo "checking uwm-scrape-ca-creates" >&2
create_calls="${TMP_DIR}/create.calls"
: >"${create_calls}"
rm -f "${TMP_DIR}/created.json"
env STUB_CM_CONFIG="${shared}" STUB_PATCHED_BODY="${TMP_DIR}/scrape-ca.body" STUB_CA_BUNDLE="BUNDLE-ONE" \
  STUB_TARGET_CA_EXISTS=absent \
  STUB_CREATE_CALLS="${create_calls}" \
  STUB_CREATED_MANIFEST="${TMP_DIR}/created.json" \
  bash "${ENABLE_UWM}" >"${TMP_DIR}/scrape-ca-create.log" 2>&1 ||
  {
    cat "${TMP_DIR}/scrape-ca-create.log" >&2
    fail "the scrape-CA create path failed"
  }
python3 - "${TMP_DIR}/created.json" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as handle:
    manifest = json.load(handle)
metadata = manifest["metadata"]
if metadata["name"] != "osac-observability-uwm-ca":
    raise SystemExit("created manifest has the wrong name")
if metadata["annotations"].get("service.beta.openshift.io/inject-cabundle") != "true":
    raise SystemExit("the created ConfigMap must request service-ca injection")
if manifest["data"].get("service-ca.crt") != "BUNDLE-ONE":
    raise SystemExit("the created ConfigMap lost the bundle")
PY

echo "checking uwm-scrape-ca-patches" >&2
target_patch_calls="${TMP_DIR}/target-patch.calls"
: >"${target_patch_calls}"
env STUB_CM_CONFIG="${shared}" STUB_PATCHED_BODY="${TMP_DIR}/scrape-ca.body" STUB_CA_BUNDLE="BUNDLE-TWO" \
  STUB_TARGET_CA_EXISTS=present STUB_TARGET_CA_BUNDLE="BUNDLE-ONE" \
  STUB_TARGET_PATCH_CALLS="${target_patch_calls}" \
  STUB_TARGET_PATCHED_BODY="${TMP_DIR}/target-patched.json" \
  bash "${ENABLE_UWM}" >"${TMP_DIR}/scrape-ca-patch.log" 2>&1 ||
  {
    cat "${TMP_DIR}/scrape-ca-patch.log" >&2
    fail "the scrape-CA patch path failed"
  }
if [ "$(grep -c -- 'patch configmap osac-observability-uwm-ca' "${target_patch_calls}")" != "1" ]; then
  fail "a changed bundle must be patched exactly once"
fi

echo "checking uwm-scrape-ca-skips-unchanged" >&2
skip_calls="${TMP_DIR}/skip.calls"
: >"${skip_calls}"
env STUB_CM_CONFIG="${shared}" STUB_PATCHED_BODY="${TMP_DIR}/scrape-ca.body" STUB_CA_BUNDLE="BUNDLE-ONE" \
  STUB_TARGET_CA_EXISTS=present STUB_TARGET_CA_BUNDLE="BUNDLE-ONE" \
  STUB_TARGET_PATCH_CALLS="${skip_calls}" \
  STUB_TARGET_PATCHED_BODY="${TMP_DIR}/skip-patched.json" \
  bash "${ENABLE_UWM}" >"${TMP_DIR}/scrape-ca-skip.log" 2>&1 ||
  {
    cat "${TMP_DIR}/scrape-ca-skip.log" >&2
    fail "the scrape-CA up-to-date path failed"
  }
if grep -Fq -- 'patch configmap osac-observability-uwm-ca' "${skip_calls}"; then
  fail "an unchanged bundle must not be patched"
fi
if grep -Fq -- 'NOTICE' "${TMP_DIR}/scrape-ca-skip.log"; then
  fail "an existing bundle must not log an absence notice"
fi

# Where the platform serves no service-CA bundle the hook logs a notice and
# succeeds: the TLS ServiceMonitors referencing the ConfigMap do not render
# there, and a missing bundle must not fail every non-OpenShift install.
echo "checking uwm-scrape-ca-absent-source" >&2
absent_calls="${TMP_DIR}/absent.calls"
: >"${absent_calls}"
env STUB_CM_CONFIG="${shared}" STUB_PATCHED_BODY="${TMP_DIR}/scrape-ca.body" STUB_CA_BUNDLE="" \
  STUB_CREATE_CALLS="${absent_calls}" \
  bash "${ENABLE_UWM}" >"${TMP_DIR}/scrape-ca-absent.log" 2>&1 ||
  {
    cat "${TMP_DIR}/scrape-ca-absent.log" >&2
    fail "an absent service-CA bundle must not fail the hook"
  }
grep -Fq 'NOTICE' "${TMP_DIR}/scrape-ca-absent.log" ||
  fail "an absent service-CA bundle must log a notice"

# A forbidden source read (an RBAC gap like the wrong-namespace grant) is a
# hard failure, not the absent-bundle notice: the TLS ServiceMonitors that
# consume the ConfigMap render on this cluster, so a silently-missing CA
# breaks their scrapes.
echo "checking uwm-scrape-ca-forbidden-source" >&2
if env STUB_CM_CONFIG="${shared}" \
     STUB_PATCHED_BODY="${TMP_DIR}/scrape-ca.body" \
     STUB_CA_SOURCE=forbidden \
     bash "${ENABLE_UWM}" >"${TMP_DIR}/scrape-ca-forbidden.log" 2>&1; then
  fail "a forbidden service-CA read must fail the hook"
fi
grep -Fq 'could not read openshift-monitoring/serving-certs-ca-bundle' \
  "${TMP_DIR}/scrape-ca-forbidden.log" ||
  {
    echo "ERROR: forbidden-source failure did not name the read" >&2
    cat "${TMP_DIR}/scrape-ca-forbidden.log" >&2
    exit 1
  }
if grep -Fq 'NOTICE' "${TMP_DIR}/scrape-ca-forbidden.log"; then
  fail "a forbidden read must not be reported as an absent bundle"
fi

echo 'Observability hook checks passed.'
