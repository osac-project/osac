#!/usr/bin/env bash

# Pre-install gate for the observability feature. ACM Multicluster Observability
# (MCO) is the only metrics backend: OSAC metrics reach MCO through User Workload
# Monitoring and the MCOA forwarder, and the admin gates query MCO over mTLS.
# The hook Job runs this before Helm creates any chart resource, so a failure
# aborts the install with the missing prerequisite named and nothing deployed.
# User Workload Monitoring is deliberately not checked here: the post-install
# enable-uwm hook merges enableUserWorkload into cluster-monitoring-config, and
# requiring it before that hook can run would deadlock every fresh install.
#
# The gate owns the osac-observability namespace: the chart renders no Namespace
# object, because Helm would delete it and the admin's Secret on the upgrade
# that sets enabled: false. This script creates the namespace when it does not
# exist and then requires the MCO CA ConfigMap and the mTLS client-certificate
# Secret to already be in it.

set -euo pipefail

namespace="${OBS_NAMESPACE:-osac-observability}"
enabled="${OBSERVABILITY_ENABLED:-true}"
query_url="${OBS_ACM_QUERY_URL:-}"
ca_configmap="${OBS_ACM_CA_CONFIGMAP:-}"
ca_key="${OBS_ACM_CA_KEY:-ca.crt}"
cert_secret="${OBS_ACM_CERT_SECRET:-}"
cert_key="${OBS_ACM_CERT_KEY:-tls.crt}"
key_key="${OBS_ACM_KEY_KEY:-tls.key}"

fail() {
  echo "ERROR: $*" >&2
  exit 1
}
# jsonpath splits field names on '.', so a data key's dot must be escaped or
# the read looks up nested fields and returns nothing.
escape_jsonpath_key() {
  printf '%s' "${1//./\\.}"
}

if [ "${enabled}" != "true" ]; then
  echo "observability is disabled; skipping prerequisites"
  exit 0
fi

if [ -z "${query_url}" ]; then
  fail "global.observability.acm.queryURL must be set when observability is enabled"
fi

if [ -z "${ca_configmap}" ]; then
  fail "global.observability.acm.queryCAConfigMap must name an existing ConfigMap when observability is enabled"
fi

if [ -z "${cert_secret}" ]; then
  fail "global.observability.acm.clientCertSecret.name must name an existing Secret when observability is enabled"
fi

# The MCO query endpoint must resolve: the admin gates forward every allowlisted
# query to it.
host="${query_url#*://}"
host="${host%%/*}"
host="${host%%:*}"
if [ -z "${host}" ]; then
  fail "global.observability.acm.queryURL must include a host when observability is enabled"
fi
if ! getent hosts "${host}" >/dev/null 2>&1; then
  fail "observability MCO query endpoint host \"${host}\" does not resolve"
fi

if namespace_output=$(oc get namespace "${namespace}" -o name 2>&1); then
  :
elif printf '%s\n' "${namespace_output}" | grep -q "NotFound"; then
  if ! create_output=$(oc create namespace "${namespace}" 2>&1); then
    # A concurrent create can win the race; only a real failure aborts.
    if ! printf '%s\n' "${create_output}" | grep -q "AlreadyExists"; then
      printf '%s\n' "${create_output}" >&2
      fail "could not create namespace \"${namespace}\""
    fi
  else
    echo "created namespace \"${namespace}\""
  fi
else
  # Any other error is unexpected; fail closed rather than skipping the check.
  printf '%s\n' "${namespace_output}" >&2
  fail "could not read namespace \"${namespace}\""
fi

# The admin gates verify the MCO query endpoint against this serving CA. A
# ConfigMap that exists but omits the configured key would fail every query at
# the sidecar, so name the key here instead of crash-looping after install.
# Only the key name is reported; the value is never printed.
if ! oc get configmap "${ca_configmap}" -n "${namespace}" >/dev/null 2>&1; then
  fail "observability MCO CA ConfigMap \"${ca_configmap}\" was not found in namespace \"${namespace}\""
fi
if ! key_output=$(oc get configmap "${ca_configmap}" -n "${namespace}" \
    -o "jsonpath={.data.$(escape_jsonpath_key "${ca_key}")}" 2>&1); then
  printf '%s\n' "${key_output}" >&2
  fail "could not read key ${ca_key} from observability MCO CA ConfigMap \"${ca_configmap}\" in namespace \"${namespace}\""
fi
if [ -z "${key_output}" ]; then
  fail "observability MCO CA ConfigMap \"${ca_configmap}\" has no ${ca_key} key in namespace \"${namespace}\""
fi

# The admin gates present this client certificate to MCO (mTLS). A Secret that
# exists but omits a key would fail every query, so require both keys here. Only
# the key name is reported; the value is never printed.
if ! oc get secret "${cert_secret}" -n "${namespace}" >/dev/null 2>&1; then
  fail "observability MCO client-certificate Secret \"${cert_secret}\" was not found in namespace \"${namespace}\""
fi
for key in "${cert_key}" "${key_key}"; do
  if ! key_output=$(oc get secret "${cert_secret}" -n "${namespace}" \
      -o "jsonpath={.data.$(escape_jsonpath_key "${key}")}" 2>&1); then
    printf '%s\n' "${key_output}" >&2
    fail "could not read key ${key} from observability MCO client-certificate Secret \"${cert_secret}\" in namespace \"${namespace}\""
  fi
  if [ -z "${key_output}" ]; then
    fail "observability MCO client-certificate Secret \"${cert_secret}\" has no ${key} key in namespace \"${namespace}\""
  fi
done

# The UWM scrape path needs the Prometheus Operator API that serves
# ServiceMonitor. This is the last platform prerequisite the gate checks: the
# enableUserWorkload key itself belongs to the post-install enable-uwm hook.
if ! oc get --raw /apis/monitoring.coreos.com/v1 >/dev/null 2>&1; then
  fail "the monitoring.coreos.com/v1 API is not served; enable the OpenShift monitoring stack before enabling observability"
fi

# The MCO CR must serve the API the platform-metrics gate reads. A hub
# without MCO installed cannot accept OSAC metrics at all.
if ! oc get --raw /apis/observability.open-cluster-management.io/v1beta2 >/dev/null 2>&1; then
  fail "the observability.open-cluster-management.io/v1beta2 API is not served; install ACM Multicluster Observability before enabling observability"
fi

# The platform-metrics trap: MCO 5.0 defaults MCOA spoke collection from
# the legacy observabilityAddonSpec.enableMetrics field INVERTED —
# enableMetrics=true (a legacy CR) leaves MCOA disabled with no condition,
# event or log on the MCO CR. Refuse to install against the trap: require
# the authoritative capabilities.platform.metrics.default.enabled value
# to be explicitly true before OSAC wiring depends on spoke collection.
# The CR name is configurable because MCO installs name it differently
# across deployment modes.
mco_name="${OBS_MCO_CR_NAME:-observability}"
if ! cr_output=$(oc get multiclusterobservability "${mco_name}" \
    -o "jsonpath={.spec.capabilities.platform.metrics.default.enabled}" 2>&1); then
  printf '%s\n' "${cr_output}" >&2
  fail "could not read the MultiClusterObservability CR \"${mco_name}\"; install ACM Multicluster Observability and set spec.capabilities.platform.metrics.default.enabled=true before enabling observability"
fi
if [ "${cr_output}" != "true" ]; then
  fail "MultiClusterObservability CR \"${mco_name}\" has capabilities.platform.metrics.default.enabled="${cr_output:-<unset>}"; MCO 5.0 defaults spoke collection from the legacy enableMetrics field inverted, so a legacy CR silently disables MCOA. Set capabilities.platform.metrics.default.enabled=true explicitly"
fi

echo "observability prerequisites validated"
