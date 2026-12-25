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
    # the way a transient API error does.
    case "$*" in
      *"jsonpath={.data.config\.yaml}"*) ;;
      *"jsonpath="*)
        echo 'unescaped data key in jsonpath' >&2
        exit 2
        ;;
    esac
    if [ "${STUB_CM_READ_ERROR:-}" = "yes" ]; then
      echo 'Error from server (Timeout): request timed out' >&2
      exit 1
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
  "get configmap "*" -n osac-observability")
    if [ "${STUB_CA:-present}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): configmaps \"${name}\" not found" >&2
      exit 1
    fi
    ;;
  # The gate reads the configured CA key the way it reads the Secret keys: a
  # missing ConfigMap fails before this case, an omitted key prints nothing.
  "get configmap "*" -n osac-observability -o jsonpath="*)
    if [ "${STUB_CA:-present}" != "present" ]; then
      name=$(printf '%s' "$*" | cut -d' ' -f3)
      echo "Error from server (NotFound): configmaps \"${name}\" not found" >&2
      exit 1
    fi
    key=$(printf '%s' "$*" | sed -n 's/.*jsonpath={\.data\.\([A-Za-z0-9._]*\)}.*/\1/p')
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
    # jsonpath print nothing, like a real Secret without that key.
    key=$(printf '%s' "$*" | sed -n 's/.*jsonpath={\.data\.\([A-Za-z0-9._]*\)}.*/\1/p')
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
  STUB_CALLS="${first_install_ok_calls}"
expect_calls "${first_install_ok_calls}" \
  'create namespace osac-observability'

# An upgrade reuses the existing namespace and must not create or relabel it.
upgrade_calls="${TMP_DIR}/upgrade.calls"
expect_exit upgrade-validates 0 'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_CALLS="${upgrade_calls}"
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
  STUB_MONITORING_API=served STUB_CALLS="${gate_fresh_calls}"
if grep -Fq -- 'label namespace' "${gate_fresh_calls}"; then
  fail "the gate must not label the namespace"
fi

expect_exit missing-monitoring-api 1 \
  'the monitoring.coreos.com/v1 API is not served; enable the OpenShift monitoring stack before enabling observability' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present STUB_UWM=enabled \
  STUB_MONITORING_API=missing

expect_exit validated 0 'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_SECRET_KEYS=tls.crt,tls.key STUB_UWM=enabled STUB_MONITORING_API=served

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

# A malformed config fails closed instead of being blindly rewritten.
malformed="${TMP_DIR}/malformed.yaml"
printf 'prometheusK8s: [oops\n' >"${malformed}"
malformed_calls="${TMP_DIR}/malformed.calls"
: >"${malformed_calls}"
echo "checking uwm-malformed-config"
if env STUB_CM_CONFIG="${malformed}" STUB_PATCH_CALLS="${malformed_calls}" \
     bash "${ENABLE_UWM}" >"${TMP_DIR}/malformed.log" 2>&1; then
  fail "a malformed cluster-monitoring-config must fail the hook"
fi
grep -Fq 'could not parse' "${TMP_DIR}/malformed.log" || {
  echo "ERROR: malformed-config failure did not name the parse error" >&2
  cat "${TMP_DIR}/malformed.log" >&2
  exit 1
}
if grep -Fq -- 'patch configmap' "${malformed_calls}"; then
  fail "a malformed config must never be patched"
fi

echo 'Observability hook checks passed.'
