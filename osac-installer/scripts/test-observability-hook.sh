#!/usr/bin/env bash

# Exercises the observability pre-install prerequisite gate without a cluster.
# ACM Multicluster Observability is the only backend, so the gate validates the
# MCO query URL, its serving CA ConfigMap, the mTLS client-certificate Secret,
# that UWM is enabled and that the Prometheus Operator API is served. The gate
# script is run from the chart's files/ directory; oc and getent are stubbed in a
# temporary PATH so every abort path and the success path are covered locally.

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
    # The gate greps the rendered config for enableUserWorkload: true.
    if [ "${STUB_UWM:-enabled}" = "enabled" ]; then
      printf 'enableUserWorkload: true\n'
    fi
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

# The MCOA forwarder ships only series present in UWM, so the gate requires UWM.
expect_exit uwm-disabled 1 \
  'User Workload Monitoring must be enabled (enableUserWorkload: true in cluster-monitoring-config) before enabling observability' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present STUB_UWM=disabled

expect_exit missing-monitoring-api 1 \
  'the monitoring.coreos.com/v1 API is not served; enable the OpenShift monitoring stack before enabling observability' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present STUB_UWM=enabled \
  STUB_MONITORING_API=missing

expect_exit validated 0 'observability prerequisites validated' \
  STUB_NAMESPACE=present STUB_CA=present STUB_SECRET=present \
  STUB_SECRET_KEYS=tls.crt,tls.key STUB_UWM=enabled STUB_MONITORING_API=served

expect_exit disabled 0 'observability is disabled; skipping prerequisites' \
  OBSERVABILITY_ENABLED=false

echo 'Observability prerequisite gate checks passed.'
