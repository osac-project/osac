#!/usr/bin/env bash
# Hermetic stand-in for the registration-pause fixture CLI, used by
# registration-hold.helper.spec.ts. It never touches a cluster: it records
# each invocation's argv as one JSON line appended to $OSAC_MOCK_HOLD_LOG and
# controls its behavior through the environment:
#   OSAC_MOCK_HOLD_FAIL_ACTION=<a[,b...]>  exit 1 with a stderr message for
#                                          every listed action
#   OSAC_MOCK_HOLD_READY_AFTER=<n>         ready fails the first n-1 attempts
#   OSAC_MOCK_HOLD_BIND_AFTER=<n>          bind fails the first n-1 attempts
#   OSAC_MOCK_HOLD_CLEANUP_AFTER=<n>       cleanup fails the first n-1 attempts
# The scripted retry counters live in files under $OSAC_MOCK_HOLD_STATE so
# they persist across this script's short-lived invocations. Successful calls
# print the fixture's documented {"action":"<action>","result":"ok"} line.
set -euo pipefail

# The harness always passes --action=<name>; anything else is a harness bug
# and must fail loudly instead of pretending the fixture ran.
action=''
for arg in "$@"; do
  case "$arg" in
    --action=*) action="${arg#--action=}" ;;
  esac
done
[[ -n "$action" ]] || { echo 'mock registration-hold: --action is required' >&2; exit 1; }

# Record the exact argv so the helper tests can assert the harness's command
# construction; backslashes and quotes are escaped for the JSON line, which
# is enough for flag values (fixture arguments never contain control
# characters).
if [[ -n "${OSAC_MOCK_HOLD_LOG:-}" ]]; then
  json='['
  first=true
  for arg in "$@"; do
    escaped="${arg//\\/\\\\}"
    escaped="${escaped//\"/\\\"}"
    if [[ "$first" == true ]]; then first=false; else json+=','; fi
    json+="\"$escaped\""
  done
  json+=']'
  printf '%s\n' "$json" >>"$OSAC_MOCK_HOLD_LOG"
fi

# Unconditional failure for any listed action, for example a failed install
# or a rollout that never becomes ready. A comma-separated list fails several
# actions at once, which is how the tests exercise a failed arm whose
# rollback also fails.
if [[ -n "${OSAC_MOCK_HOLD_FAIL_ACTION:-}" && ",${OSAC_MOCK_HOLD_FAIL_ACTION}," == *",${action},"* ]]; then
  echo 'simulated fixture failure' >&2
  exit 1
fi

# Scripted success counters: fail the first n-1 attempts of the retried
# actions so the tests exercise the harness's bounded retry without real
# waits.
succeed_after=''
case "$action" in
  ready) succeed_after="${OSAC_MOCK_HOLD_READY_AFTER:-}" ;;
  bind) succeed_after="${OSAC_MOCK_HOLD_BIND_AFTER:-}" ;;
  cleanup) succeed_after="${OSAC_MOCK_HOLD_CLEANUP_AFTER:-}" ;;
esac
if [[ -n "$succeed_after" ]]; then
  [[ "$succeed_after" =~ ^[0-9]+$ ]] || {
    echo 'mock registration-hold: OSAC_MOCK_HOLD_*_AFTER must be a number' >&2
    exit 1
  }
  # The counter directory is required only when a counter is requested; the
  # test creates it, and an empty value would silently share state.
  : "${OSAC_MOCK_HOLD_STATE:?OSAC_MOCK_HOLD_STATE must name a private directory}"
  counter_file="$OSAC_MOCK_HOLD_STATE/$action-count"
  count=0
  if [[ -f "$counter_file" ]]; then
    count=$(<"$counter_file")
    [[ "$count" =~ ^[0-9]+$ ]] || count=0
  fi
  count=$((count + 1))
  printf '%s' "$count" >"$counter_file"
  if (( count < succeed_after )); then
    echo "fixture '$action' not observed yet (attempt $count of $succeed_after)" >&2
    exit 1
  fi
fi

printf '{"action":"%s","result":"ok"}\n' "$action"
