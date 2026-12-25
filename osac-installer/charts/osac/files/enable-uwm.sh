#!/usr/bin/env bash

# Post-install hook for the observability feature: enable User Workload
# Monitoring on the management cluster. The MCOA user-workload collector
# forwards only series scraped into UWM, so UWM is a hard dependency of the
# feature.
#
# The hook merges exactly one key, enableUserWorkload: true, into the
# config.yaml data key of the shared cluster-monitoring-config ConfigMap in
# openshift-monitoring. The merge is minimal and fail-closed: the current
# document is parsed to validate it is a YAML mapping and to read the
# authoritative key value, then the key is spliced in while every other line is
# preserved verbatim. No prometheusK8s section is created, no standalone writer
# entry is added, UWM is never disabled, and a second run patches nothing. A
# document that cannot be parsed fails the Job with the error named instead of
# being rewritten blindly.

set -euo pipefail

configmap="${OBS_UWM_CONFIGMAP:-cluster-monitoring-config}"
namespace="${OBS_UWM_NAMESPACE:-openshift-monitoring}"
data_key="${OBS_UWM_DATA_KEY:-config.yaml}"
key="${OBS_UWM_KEY:-enableUserWorkload}"

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

# jsonpath splits field names on '.', so the data key's dot must be escaped or
# the read looks up nested fields and returns nothing.
escaped_key="${data_key//./\\.}"

# A failed read must fail the hook before any merge: splicing into an unread
# (empty) document would patch config.yaml down to the single key and wipe
# every other key of the shared ConfigMap.
if ! current=$(oc get configmap "${configmap}" -n "${namespace}" \
  -o "jsonpath={.data.${escaped_key}}" 2>&1); then
  printf '%s\n' "${current}" >&2
  fail "could not read ${namespace}/${configmap}; refusing to merge into an unread document"
fi

# Validate the current document and read the authoritative key value. An
# unparseable or non-mapping document fails the hook with the error named so
# an ambiguous config is never overwritten; an explicit false is a human
# decision that a hook must not silently flip.
value=$(printf '%s' "${current}" | python3 -c '
import sys
import yaml

key = sys.argv[1]
current = sys.stdin.read()
if current.strip():
    try:
        doc = yaml.safe_load(current)
    except yaml.YAMLError as exc:
        sys.exit(f"could not parse the {key} document: {exc}")
    if not isinstance(doc, dict):
        sys.exit(f"could not parse the {key} document: not a mapping")
    value = doc.get(key)
    if isinstance(value, bool):
        print("true" if value else "false")
' "${key}") || fail "cluster-monitoring-config/${data_key} is not a readable YAML mapping"

if [ "${value}" = "true" ]; then
  echo "User Workload Monitoring is already enabled in ${namespace}/${configmap}"
  exit 0
fi

if [ "${value}" = "false" ]; then
  fail "enableUserWorkload is set to false in ${namespace}/${configmap}; enabling observability requires an operator decision to enable UWM"
fi

# Splice the key into the existing document without reformatting it: drop a
# top-level enableUserWorkload line if one exists and prepend the key, so the
# merged document has exactly one and every other line keeps its bytes.
# Indented lines (sub-keys, list items, continuation lines) are never touched,
# which also preserves anchors and aliases verbatim.
merged=$(printf '%s\n' "${current}" | python3 -c '
import sys

key = sys.argv[1]
lines = sys.stdin.read().splitlines()
out = [f"{key}: true"]
for line in lines:
    stripped = line.lstrip()
    if stripped and not line[: len(line) - len(stripped)]:
        head = stripped.split(":", 1)[0].strip().strip("\"").strip("\x27")
        if head == key:
            continue
    out.append(line)
sys.stdout.write("\n".join(out) + "\n")
' "${key}")

# A merge patch naming only the config.yaml data key: the ConfigMap's other
# data keys, annotations and labels are merged, not replaced.
patch=$(python3 -c '
import json
import sys

data_key, merged = sys.argv[1], sys.argv[2]
sys.stdout.write(json.dumps({"data": {data_key: merged}}))
' "${data_key}" "${merged}")

oc patch configmap "${configmap}" -n "${namespace}" --type=merge -p "${patch}"
echo "enabled User Workload Monitoring in ${namespace}/${configmap}"
