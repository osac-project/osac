#!/usr/bin/env bash
# Read-only evidence collection; compare output against the operator runbook.
set -euo pipefail
: "${HUB_CONTEXT:?}" "${CONTEXT_A:?}" "${CONTEXT_B:?}" "${HISTORY_TIME:?}" "${MAX_LAG_SECONDS:?}"
: "${MCO_URL:?}" "${PLATFORM_URL:?}" "${PROVIDER_URL:?}" "${RAW_QUERY:?}" "${CAPACITY_QUERY:?}"
: "${EXPECTED_OWNERS:?JSON array of expected osac_tenant/osac_project label objects}"
: "${MCO_AUTH:?}" "${PLATFORM_AUTH:?}" "${PROVIDER_AUTH:?}"
[[ $CONTEXT_A != "$CONTEXT_B" && $HUB_CONTEXT != "$CONTEXT_A" && $HUB_CONTEXT != "$CONTEXT_B" ]]
for context in "$HUB_CONTEXT" "$CONTEXT_A" "$CONTEXT_B"; do
  echo "Inventory: $context"
  oc --context="$context" get clusterversion version
  oc --context="$context" get prometheus -A -o json | jq -e '[.items[] | {name:.metadata.name,writers:[.spec.remoteWrite[]?.name]}] | (. , all(.[]; (.writers | index("osac")) == null))'
done
query() {
  local base=$1 auth=$2 expr=$3
  shift 3
  printf '%s: %s\n' "$base" "$expr" >&2
  curl --proto '=https' -fsSG -H "@$auth" "${base%/}/api/v1/query" --data-urlencode "query=$expr" "$@" |
    jq -e 'select(.status == "success" and (.warnings // [] | length) == 0) | .data.result'
}
metric=osac:vm_memory_resident_bytes
totals="sum by (osac_tenant,osac_project) ($metric)"
query "$MCO_URL" "$MCO_AUTH" "$RAW_QUERY" | jq -e 'select(length > 0)'
for time in "$(date +%s)" "$HISTORY_TIME"; do
  query "$MCO_URL" "$MCO_AUTH" "$totals" --data-urlencode "time=$time" | jq -e 'select(length > 0)'
done
query "$MCO_URL" "$MCO_AUTH" "max(time() - timestamp($metric))" | jq -e --argjson limit "$MAX_LAG_SECONDS" 'select(length == 1 and (.[0].value[1]|tonumber) <= $limit)'
query "$MCO_URL" "$MCO_AUTH" "$CAPACITY_QUERY" | jq -e 'select(length > 0)'
query "$PLATFORM_URL" "$PLATFORM_AUTH" "$totals" | jq -e 'select(. == [])'
query "$PROVIDER_URL" "$PROVIDER_AUTH" "$totals" | jq -e --argjson owners "$EXPECTED_OWNERS" '
  select(($owners | length) > 0 and (map(.metric) | sort) == ($owners | sort))'
echo 'Manual comparison, identity checks and rollback still required.'
