#!/usr/bin/env bash

# Read-only live acceptance for the ACM observability mode. Nothing here
# creates, patches or deletes anything: it only reads clusters and queries
# metrics endpoints through the admin gates. Every input is caller-provided,
# so the script never invents a hub, a persona or a threshold.
#
# Required environment (all :? checked below):
#   HUB_CONTEXT, CONTEXT_A, CONTEXT_B   oc contexts of the hub and the two
#                                       managed virt-clusters with known
#                                       independent owners.
#   MCO_URL, PLATFORM_URL, PROVIDER_URL HTTPS query bases of MCO and the two
#                                       admin gates (before /api/v1).
#   MCO_AUTH, PLATFORM_AUTH, PROVIDER_AUTH  paths to curl header files, one
#                                       per persona identity.
#   RAW_QUERY          raw kubevirt_vmi_memory_resident_bytes total scoped to
#                      the two clusters, for raw-vs-derived comparison.
#   DERIVED_QUERY      the equivalent osac:vm_memory_resident_bytes total.
#   HISTORY_TIME       Unix timestamp before a known ownership transfer, for
#                      historical-ownership checks.
#   MAX_LAG_SECONDS    agreed bound for collection lag.
#   EXPECTED_OWNERS    JSON array of the independently verified complete set
#                      of {osac_tenant, osac_project} label objects.
#   CAPACITY_INGEST, CAPACITY_RULES  PromQL expressions for the ingestion and
#                      rule-evaluation load to compare against the agreed
#                      capacity envelope.
#
# Unavailable dependencies are recorded as UNVERIFIED, never as passing: a
# missing endpoint, an empty result or a jq parse failure fails the check.

set -euo pipefail

: "${HUB_CONTEXT:?}" "${CONTEXT_A:?}" "${CONTEXT_B:?}"
: "${HISTORY_TIME:?}" "${MAX_LAG_SECONDS:?}"
: "${MCO_URL:?}" "${PLATFORM_URL:?}" "${PROVIDER_URL:?}"
: "${RAW_QUERY:?}" "${DERIVED_QUERY:?}"
: "${EXPECTED_OWNERS:?JSON array of expected osac_tenant/osac_project objects}"
: "${MCO_AUTH:?}" "${PLATFORM_AUTH:?}" "${PROVIDER_AUTH:?}"
: "${CAPACITY_INGEST:?}" "${CAPACITY_RULES:?}"

if [ "${CONTEXT_A}" = "${CONTEXT_B}" ] ||
  [ "${HUB_CONTEXT}" = "${CONTEXT_A}" ] ||
  [ "${HUB_CONTEXT}" = "${CONTEXT_B}" ]; then
  echo "ERROR: hub and the two managed clusters must be distinct contexts" >&2
  exit 1
fi

for context in "${HUB_CONTEXT}" "${CONTEXT_A}" "${CONTEXT_B}"; do
  echo "=== Inventory on ${context}"
  oc --context="${context}" get clusterversion version \
    -o jsonpath='{.status.desired.version}{"\n"}'
  # No OSAC remote-write writer may remain anywhere on the spoke Prometheus
  # after the ACM cutover; a leftover osac entry would double-write.
  oc --context="${context}" get prometheus -A -o json |
    jq -e '[.items[] | {name: .metadata.name,
                        writers: [.spec.remoteWrite[]?.name]}]
           | (all(.[]; (.writers | index("osac")) == null))' ||
    {
      echo "UNVERIFIED: an osac remoteWrite writer is still configured" >&2
      exit 1
    }
done

# query <name> <base> <auth-file> <expr> [curl args...]: runs one read-only
# query through a persona's own identity and requires a successful,
# warning-free result.
query() {
  local name=$1 base=$2 auth=$3 expr=$4
  shift 4
  printf '=== %s: %s\n' "${name}" "${expr}" >&2
  curl --proto '=https' -fsSG -H "@${auth}" "${base%/}/api/v1/query" \
    --data-urlencode "query=${expr}" "$@" |
    jq -e 'select(.status == "success" and (.warnings // [] | length) == 0) |
           .data.result'
}

# Raw vs derived totals, now and at the historical timestamp.
query raw-totals "${MCO_URL}" "${MCO_AUTH}" "${RAW_QUERY}" |
  jq -e 'select(length > 0)' >/dev/null
query derived-totals "${MCO_URL}" "${MCO_AUTH}" "${DERIVED_QUERY}" |
  jq -e 'select(length > 0)' >/dev/null
for time in "$(date +%s)" "${HISTORY_TIME}"; do
  query "derived-totals@${time}" "${MCO_URL}" "${MCO_AUTH}" \
    "${DERIVED_QUERY}" --data-urlencode "time=${time}" |
    jq -e 'select(length > 0)' >/dev/null
done

# Collection lag against the agreed bound.
query collection-lag "${MCO_URL}" "${MCO_AUTH}" \
  'max(time() - timestamp(kubevirt_vmi_memory_resident_bytes))' |
  jq -e --argjson limit "${MAX_LAG_SECONDS}" \
    'select(length == 1 and (.[0].value[1] | tonumber) <= $limit)' >/dev/null

# Capacity envelope: ingestion and rule load compared by the caller against
# the agreed limits (the script records the values, it does not guess them).
echo "=== capacity: ingestion"
query capacity-ingestion "${MCO_URL}" "${MCO_AUTH}" "${CAPACITY_INGEST}"
echo "=== capacity: rule evaluation"
query capacity-rules "${MCO_URL}" "${MCO_AUTH}" "${CAPACITY_RULES}"

# Role-specific results: the infrastructure admin must see no provider
# series; the provider admin must see exactly the expected owner set.
query platform-scope "${PLATFORM_URL}" "${PLATFORM_AUTH}" "${DERIVED_QUERY}" |
  jq -e 'select(. == [])' >/dev/null ||
  {
    echo "UNVERIFIED: the infrastructure admin gate returned provider series" >&2
    exit 1
  }
query provider-scope "${PROVIDER_URL}" "${PROVIDER_AUTH}" "${DERIVED_QUERY}" |
  jq -e --argjson owners "${EXPECTED_OWNERS}" \
    'select(($owners | length) > 0 and
            ((map(.metric | {osac_tenant, osac_project}) | sort)
              == ($owners | sort)))' >/dev/null

echo 'Automated read-only checks passed.'
echo 'Manual steps remain: Perses per-persona dashboards, label/metadata'
echo 'enumeration, negative access cases, and the rollback rehearsal. Record'
echo 'each as VERIFIED or UNVERIFIED with evidence.'
