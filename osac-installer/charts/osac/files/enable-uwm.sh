#!/usr/bin/env bash

# Post-install hook for the observability feature: enable User Workload
# Monitoring on the management cluster and publish the service-CA bundle the
# operator ServiceMonitors verify TLS with. The MCOA user-workload collector
# forwards only series scraped into UWM, so UWM is a hard dependency of the
# feature.
#
# UWM enablement merges exactly one key, enableUserWorkload: true, into the
# config.yaml data key of the shared cluster-monitoring-config ConfigMap in
# openshift-monitoring. The hook's image (cliImage, origin-cli) ships bash, oc
# and a stdlib-only python3 but no YAML parser, so the merge is certified with
# shell-level checks instead: only a clean block-style mapping is spliced, and
# anything the checks cannot certify — flow indicators, document markers,
# anchor/alias tokens, a non-mapping top level, a duplicate or block-valued
# enableUserWorkload key — fails the Job with the offending construct named so
# an operator merges manually. The shared ConfigMap never receives a document
# the hook could not verify. No prometheusK8s section is created, no standalone
# writer entry is added, UWM is never disabled, and a second run patches
# nothing. The patch carries the resourceVersion the read observed, so an edit
# landing between read and patch is rejected with a conflict instead of
# silently overwritten; the Job's backoff then re-runs against fresh state.
#
# The scrape-CA copy creates osac-observability-uwm-ca — the ConfigMap both
# operator ServiceMonitors name in tlsConfig.ca — in the release namespace
# from the platform's serving-certs-ca-bundle, and annotates it with
# service.beta.openshift.io/inject-cabundle so the service-ca controller keeps
# the bundle fresh. Where the source bundle is absent (a cluster without the
# OpenShift service CA) the hook logs a notice and continues, because the TLS
# ServiceMonitors that reference the ConfigMap do not render there.

set -euo pipefail

configmap="${OBS_UWM_CONFIGMAP:-cluster-monitoring-config}"
namespace="${OBS_UWM_NAMESPACE:-openshift-monitoring}"
data_key="${OBS_UWM_DATA_KEY:-config.yaml}"
key="${OBS_UWM_KEY:-enableUserWorkload}"

ca_source_namespace="${OBS_CA_CONFIGMAP_NAMESPACE:-openshift-monitoring}"
ca_source_name="${OBS_CA_CONFIGMAP_NAME:-serving-certs-ca-bundle}"
ca_source_key="${OBS_CA_CONFIGMAP_KEY:-service-ca.crt}"
ca_target_name="${OBS_SM_CA_CONFIGMAP:-osac-observability-uwm-ca}"
ca_target_key="${OBS_SM_CA_KEY:-service-ca.crt}"
ca_target_namespace="${OBS_SM_CA_NAMESPACE:-}"

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

# jsonpath splits field names on '.', so a data key's dot must be escaped or
# the read looks up nested fields and returns nothing.
escape_jsonpath_key() {
  printf '%s' "${1//./\\.}"
}

refuse_uncertified() {
  local construct=$1 detail=$2
  fail "refusing to merge ${namespace}/${configmap}/${data_key}: ${construct} (${detail}); merge ${key} manually"
}

# --- read the current state with its resourceVersion ------------------------

escaped_data_key=$(escape_jsonpath_key "${data_key}")

# A failed read must fail the hook before any merge: splicing into an unread
# (empty) document would patch config.yaml down to the single key and wipe
# every other key of the shared ConfigMap.
if ! combined=$(oc get configmap "${configmap}" -n "${namespace}" \
  -o "jsonpath={.metadata.resourceVersion}{\"__OSAC_RV_SEP__\"}{.data.${escaped_data_key}}" 2>&1); then
  printf '%s\n' "${combined}" >&2
  fail "could not read ${namespace}/${configmap}; refusing to merge into an unread document"
fi
resource_version=${combined%%__OSAC_RV_SEP__*}
current=${combined#*__OSAC_RV_SEP__}
if [ -z "${resource_version}" ]; then
  fail "could not read the resourceVersion of ${namespace}/${configmap}; refusing an unconditional patch"
fi

# --- certify the current document -------------------------------------------

# The splice only prepends one scalar key line and removes one top-level
# scalar key line, so a document that passes these checks stays a clean
# block-style mapping afterwards: the output inherits the input's certified
# shape. Each check names the construct that failed, and no patch is issued.
if [ -n "${current}" ]; then
  if offender=$(printf '%s\n' "${current}" | grep -nE -- '^---|^\.\.\.'); then
    refuse_uncertified "a YAML document marker" "line ${offender%%:*}"
  fi
  # Flow indicators on indented lines belong to values the splice preserves
  # verbatim (empty collections like `key: {}` are inert); only a flow
  # indicator on a top-level line can change the document shape, because
  # the splice edits top-level lines only.
  if offender=$(printf '%s\n' "${current}" | grep -nE -- '^[^[:space:]#-].*[][{}]'); then
    refuse_uncertified "a YAML flow indicator" "line ${offender%%:*}"
  fi
  if offender=$(printf '%s\n' "${current}" | grep -nE -- '[&*][A-Za-z0-9_-]'); then
    refuse_uncertified "a YAML anchor or alias" "line ${offender%%:*}"
  fi
  # Indented lines (sub-keys, list items, block scalars) are preserved
  # verbatim by the splice, so anything indented passes; a top-level line
  # must be a blank, a comment or a block-style key — a top-level sequence
  # item is not a mapping — or the document is not a plain mapping.
  if offender=$(printf '%s\n' "${current}" | grep -nEv \
    '^[[:space:]]+|^[[:space:]]*(#.*)?$|^[^-[:space:]#][^:]*:( |$)'); then
    refuse_uncertified "a top-level line that is not a block-style key" \
      "line ${offender%%:*}"
  fi
fi

# --- read the authoritative value of the one key ----------------------------

key_count=$(printf '%s\n' "${current}" | grep -cE "^${key}:" || true)
if [ "${key_count}" -gt 1 ]; then
  refuse_uncertified "duplicate ${key} keys" "${key_count} top-level lines"
fi

value=""
if [ "${key_count}" -eq 1 ]; then
  line=$(printf '%s\n' "${current}" | grep -E "^${key}:")
  value=${line#*:}
  value=${value#"${value%%[![:space:]]*}"}
  value=${value%"${value##*[![:space:]]}"}
  value=${value#\"}; value=${value%\"}
  value=${value#\'}; value=${value%\'}
  value=$(printf '%s' "${value}" | tr '[:upper:]' '[:lower:]')
  if [ -z "${value}" ]; then
    refuse_uncertified "a block or empty ${key} value" "no inline scalar"
  fi
fi

# --- merge ------------------------------------------------------------------

if [ "${value}" = "true" ]; then
  echo "User Workload Monitoring is already enabled in ${namespace}/${configmap}"
elif [ "${value}" = "false" ]; then
  fail "enableUserWorkload is set to false in ${namespace}/${configmap}; enabling observability requires an operator decision to enable UWM"
else
  # Splice the key in without reformatting the document: drop the top-level
  # key line if one exists and prepend the key, so the merged document has
  # exactly one and every other line keeps its bytes.
  merged="${key}: true"
  if [ -n "${current}" ]; then
    while IFS= read -r line || [ -n "${line}" ]; do
      case "${line}" in
        "${key}:" | "${key}: "*) continue ;;
      esac
      merged="${merged}"$'\n'"${line}"
    done < <(printf '%s\n' "${current}")
  fi
  merged="${merged}"$'\n'

  # A merge patch naming only the config.yaml data key, preconditioned on the
  # resourceVersion the read observed: the ConfigMap's other data keys,
  # annotations and labels are merged, not replaced, and a concurrent edit is
  # rejected with a conflict instead of silently overwritten.
  patch=$(python3 -c '
import json
import sys

data_key, merged, rv = sys.argv[1], sys.argv[2], sys.argv[3]
sys.stdout.write(json.dumps(
    {"metadata": {"resourceVersion": rv}, "data": {data_key: merged}}))
' "${data_key}" "${merged}" "${resource_version}")

  oc patch configmap "${configmap}" -n "${namespace}" --type=merge -p "${patch}"
  echo "enabled User Workload Monitoring in ${namespace}/${configmap}"
fi

# --- publish the scrape-CA bundle -------------------------------------------

copy_service_ca_bundle() {
  if [ -z "${ca_target_namespace}" ]; then
    return 0
  fi
  local escaped_source_key escaped_target_key ca_bundle existing
  escaped_source_key=$(escape_jsonpath_key "${ca_source_key}")
  escaped_target_key=$(escape_jsonpath_key "${ca_target_key}")

  # A forbidden or otherwise failed read is a hard failure, not an absent
  # bundle: the TLS ServiceMonitors that consume the target ConfigMap render
  # on this cluster, so a silently-missing CA breaks their scrapes. Only a
  # successful read with no bundle key (a platform without the service CA)
  # takes the NOTICE path.
  if ! ca_bundle=$(oc get configmap "${ca_source_name}" -n "${ca_source_namespace}" \
      -o "jsonpath={.data.${escaped_source_key}}" 2>&1); then
    printf '%s\n' "${ca_bundle}" >&2
    fail "could not read ${ca_source_namespace}/${ca_source_name}; refusing to publish an unverified scrape-CA ConfigMap"
  fi
  if [ -z "${ca_bundle}" ]; then
    echo "NOTICE: no ${ca_source_key} in ${ca_source_namespace}/${ca_source_name}; leaving ${ca_target_namespace}/${ca_target_name} untouched" >&2
    return 0
  fi

  existing=$(oc get configmap "${ca_target_name}" -n "${ca_target_namespace}" \
    -o "jsonpath={.data.${escaped_target_key}}" 2>/dev/null || true)
  if [ "${existing}" = "${ca_bundle}" ]; then
    echo "scrape-CA ConfigMap ${ca_target_namespace}/${ca_target_name} is up to date"
    return 0
  fi

  if oc get configmap "${ca_target_name}" -n "${ca_target_namespace}" >/dev/null 2>&1; then
    oc patch configmap "${ca_target_name}" -n "${ca_target_namespace}" --type=merge \
      -p "$(python3 -c '
import json
import sys

key, bundle = sys.argv[1], sys.argv[2]
sys.stdout.write(json.dumps({"data": {key: bundle}}))
' "${ca_target_key}" "${ca_bundle}")"
    echo "updated scrape-CA ConfigMap ${ca_target_namespace}/${ca_target_name}"
    return 0
  fi

  python3 -c '
import json
import sys

name, namespace, key, bundle = sys.argv[1:5]
sys.stdout.write(json.dumps({
    "apiVersion": "v1",
    "kind": "ConfigMap",
    "metadata": {
        "name": name,
        "namespace": namespace,
        "annotations": {
            "service.beta.openshift.io/inject-cabundle": "true",
        },
    },
    "data": {key: bundle},
}))
' "${ca_target_name}" "${ca_target_namespace}" "${ca_target_key}" "${ca_bundle}" |
    oc create -f -
  echo "created scrape-CA ConfigMap ${ca_target_namespace}/${ca_target_name}"
}

copy_service_ca_bundle
