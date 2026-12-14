#!/usr/bin/env bash
# Create a Kind cluster with retries, keeping the failed node's evidence
# before every cleanup (OSAC-9013).
#
# helm/kind-action's one-shot `kind create cluster` deletes the node when the
# cluster does not come up, so an intermittent `etcdserver: request timed out`
# also destroys the logs needed to explain it. This script retries the
# creation, captures evidence from the retained node while it still exists,
# and only then deletes it.
#
# Where the evidence actually lives: etcd and the API server run as static
# pods INSIDE the node container, so their logs land in the node's journal
# and /var/log/pods. `kind export logs` (positional output dir) is the
# capture that carries them. `docker logs` on the node container only holds
# the node's own boot output, and `docker inspect` shows restarts and OOM
# state. Runner telemetry (df/iostat/vmstat/free) covers the usual suspect:
# a saturated disk or a starved CPU.
#
# Budgets: every external call is timeout-bounded so a wedged dockerd cannot
# hang the sweep. Worst case per attempt is 180s create + ~150s sweep, three
# attempts plus 30s/60s backoffs stay under ~18 minutes, which fits the
# preflight legs' 30-minute timeout with room for the preflight test.
#
# Defaults are overridable through the environment so the script can be
# exercised without arguments.
set -euo pipefail

NAME="${KIND_CLUSTER_NAME:-chart-testing}"
WAIT="${KIND_WAIT:-60s}"
ATTEMPTS="${KIND_CREATE_ATTEMPTS:-3}"
EVIDENCE_DIR="${KIND_EVIDENCE_DIR:-${RUNNER_TEMP:-/tmp}/kind-create-evidence}"
CREATE_BOUND=180s
DELETE_BOUND=60s

usage() {
  cat <<EOF
Usage: $(basename "$0") [--name NAME] [--wait WAIT] [--attempts N] [--evidence-dir DIR]

Creates a Kind cluster, retrying on failure. A failed attempt keeps the
node's evidence (kind export logs, docker inspect/logs, runner telemetry)
under the evidence directory before the node is cleaned up.

Defaults (the environment sets them, the arguments override):
  --name         KIND_CLUSTER_NAME     ${NAME}
  --wait         KIND_WAIT             ${WAIT}
  --attempts     KIND_CREATE_ATTEMPTS  ${ATTEMPTS}
  --evidence-dir KIND_EVIDENCE_DIR     ${EVIDENCE_DIR}
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --name)
      [ "$#" -lt 2 ] && { echo "::error::--name needs a value" >&2; exit 2; }
      NAME="$2"; shift 2 ;;
    --wait)
      [ "$#" -lt 2 ] && { echo "::error::--wait needs a value" >&2; exit 2; }
      WAIT="$2"; shift 2 ;;
    --attempts)
      [ "$#" -lt 2 ] && { echo "::error::--attempts needs a value" >&2; exit 2; }
      ATTEMPTS="$2"; shift 2 ;;
    --evidence-dir)
      [ "$#" -lt 2 ] && { echo "::error::--evidence-dir needs a value" >&2; exit 2; }
      EVIDENCE_DIR="$2"; shift 2 ;;
    -h|--help)
      usage; exit 0 ;;
    *)
      echo "::error::unknown argument: $1" >&2
      usage >&2
      exit 2 ;;
  esac
done

if ! [[ "$ATTEMPTS" =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::--attempts must be a positive integer, got '${ATTEMPTS}'" >&2
  exit 2
fi
if [[ -z "$NAME" || -z "$WAIT" || -z "$EVIDENCE_DIR" ]]; then
  echo "::error::--name, --wait and --evidence-dir must not be empty" >&2
  exit 2
fi

CONTROL_PLANE="${NAME}-control-plane"

# Best-effort evidence capture: run one command under a timeout, write its
# output to a file, and keep sweeping even when the capture itself fails. A
# failed capture is never silent -- it prints the command, the exit status
# and the missing file path, and the sweep continues.
capture() {
  local bound="$1" outfile="$2"
  shift 2
  if timeout "$bound" "$@" >"$outfile" 2>&1; then
    echo "evidence: wrote ${outfile}"
  else
    local rc=$?
    echo "EVIDENCE CAPTURE FAILED: $* rc=${rc} (no output at ${outfile}); continuing"
  fi
}

# capture_note FILE TEXT...: a capture that only writes a fixed note, for
# "skipped" markers. Best effort like capture(); a broken evidence directory
# must not abort the sweep.
capture_note() {
  local outfile="$1"
  shift
  capture 5 "${outfile}" echo "$@"
}

capture_attempt_evidence() {
  local attempt="$1"
  local dir="${EVIDENCE_DIR}/attempt-${attempt}"
  if ! mkdir -p "$dir"; then
    echo "::warning::could not create evidence directory ${dir}; the captures below will fail"
  fi
  echo "::group::Kind failure evidence (attempt ${attempt})"
  capture 10 "${dir}/docker-ps-a.txt" docker ps -a
  if timeout 10 docker container inspect "$CONTROL_PLANE" >/dev/null 2>&1; then
    capture 10 "${dir}/docker-inspect-control-plane.txt" docker inspect "$CONTROL_PLANE"
    # The node container's own output: boot messages, kubelet and containerd.
    capture 30 "${dir}/docker-logs-control-plane.txt" docker logs --tail 5000 "$CONTROL_PLANE"
  else
    capture_note "${dir}/docker-inspect-control-plane.txt" \
      "control-plane container '${CONTROL_PLANE}' is not available; inspect and logs skipped"
  fi
  # The etcd and api-server evidence: kind export logs takes the output
  # directory as a POSITIONAL argument and dumps the node's journal and
  # /var/log, which is where static-pod etcd writes land.
  capture 60 "${dir}/kind-export-logs.txt" kind export logs --name "$NAME" "${dir}/kind-export"
  # Runner telemetry: a saturated disk or a starved CPU is the usual suspect
  # behind an etcd timeout.
  capture 10 "${dir}/df-h.txt" df -h
  capture 10 "${dir}/df-i.txt" df -i
  if command -v iostat >/dev/null 2>&1; then
    capture 10 "${dir}/iostat.txt" iostat -x 5 3
  else
    capture_note "${dir}/iostat.txt" "iostat is not installed on this runner; no disk statistics captured"
  fi
  capture 10 "${dir}/vmstat.txt" vmstat 1 5
  capture 10 "${dir}/uptime.txt" uptime
  capture 10 "${dir}/free-m.txt" free -m
  echo "::endgroup::"
}

attempt=1
summary=""
while [ "$attempt" -le "$ATTEMPTS" ]; do
  echo "::group::kind create cluster '${NAME}' (attempt ${attempt}/${ATTEMPTS})"
  if timeout "$CREATE_BOUND" kind create cluster --name "$NAME" --wait "$WAIT" --retain; then
    echo "::endgroup::"
    # kind writes the kubeconfig to $HOME/.kube/config; publish it to the job
    # the way helm/kind-action's create step used to. A failed append (disk
    # full) must not fail a healthy cluster: it warns and the default
    # kubeconfig still resolves for the preflight test.
    export KUBECONFIG="${HOME}/.kube/config"
    if [ -n "${GITHUB_ENV:-}" ]; then
      if ! echo "KUBECONFIG=${KUBECONFIG}" >>"$GITHUB_ENV"; then
        echo "::warning::could not write KUBECONFIG to GITHUB_ENV; the job may need it exported"
      fi
    fi
    # Sanity print only: the cluster is up and --wait already gated readiness,
    # so a flaky get must not fail the step.
    if ! kubectl get nodes; then
      echo "::warning::kubectl get nodes failed after a successful create; continuing"
    fi
    exit 0
  else
    rc=$?
  fi
  echo "::endgroup::"
  summary="${summary}Attempt ${attempt}/${ATTEMPTS} failed with rc=${rc}. "
  capture_attempt_evidence "$attempt"
  # --retain kept the failed node alive for the captures above; remove it so
  # the next attempt starts clean. If the delete fails, further attempts
  # would only burn their whole evidence sweep on a stale container and fail
  # with "node already exists" -- so fail fast instead.
  if ! timeout "$DELETE_BOUND" kind delete cluster --name "$NAME"; then
    echo "::error::kind delete cluster '${NAME}' failed after attempt ${attempt}; stopping retries because the next create would hit the stale node. ${summary}Evidence is under ${EVIDENCE_DIR}."
    exit 1
  fi
  attempt=$((attempt + 1))
  if [ "$attempt" -le "$ATTEMPTS" ]; then
    backoff=$((30 * (attempt - 1)))
    echo "retrying in ${backoff}s"
    sleep "$backoff"
  fi
done

echo "::error::kind create cluster '${NAME}' failed after ${ATTEMPTS} attempt(s). ${summary}Evidence for every attempt is uploaded as the kind-create-failure-evidence artifact (and kept under ${EVIDENCE_DIR} on the runner)."
exit 1
