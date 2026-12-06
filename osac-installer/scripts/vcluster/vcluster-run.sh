#!/usr/bin/env bash
# vcluster-run.sh -- orchestrate one OSAC E2E run's vcluster lifecycle
# (OSAC-8709). `up <run>` sequences every step that must happen before `make
# install-osac` can run against the run's vcluster -- check, create-cluster,
# overlay render, bootstrap, keycloak realm, kafka users, openbao namespace --
# then prints the install command and the route follow-up. A phase failure
# aborts with the phase name; no cleanup runs on failure: `down <run>` is the
# remedy. `down <run>` tears down in a load-bearing order: the outer service
# objects first (Kafka users, OpenBao, the Keycloak realm, the AAP
# organization), then the OSAC release uninstall while the vcluster still
# exists (its db-drop post-delete hook removes the run's databases from the
# shared outer PostgreSQL), then the in-vcluster RBAC (bootstrap delete runs
# BEFORE delete-cluster, so its deletions can actually reach the API), then
# the vcluster itself, the output directory, and finally a verification scan
# that fails loudly when anything named after the run survived.
# Env: RUN (or the argument), REMOTE_KUBECONFIG, CLUSTER_DOMAIN, SUITE
# (default vmaas), KUBECONFIG (default $VCLUSTER_OUT_DIR/kubeconfig),
# VCLUSTER_OUT_DIR (default <osac-installer>/.vcluster-runs/<run>; removed by
# down, and only under that tree unless VCLUSTER_OUT_DIR_CONFIRM=yes),
# AAP_CONTROLLER_URL (default: resolved by overlay.sh).
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"
# overlay.sh is sourced so the install command printed here is the one it
# renders, never a drifting copy; its guard keeps it inert when sourced.
# shellcheck source=overlay.sh
source "${SCRIPT_DIR}/overlay.sh"

RUN=""
COMMAND=""
# Leftovers collected by the verification scan.
declare -a LEFTOVERS=()

usage() {
    cat >&2 <<EOF
Usage:
  REMOTE_KUBECONFIG=<outer kubeconfig> CLUSTER_DOMAIN=<domain> [SUITE=<suite>] \
      $0 up <run>
  REMOTE_KUBECONFIG=<outer kubeconfig> CLUSTER_DOMAIN=<domain> \
      $0 down <run>

SUITE is vmaas (default), bmaas or caas. The run name must be 1-12
lowercase letters and digits, with no '-', and must not name a shared
Keycloak realm (osac, master, default). down removes VCLUSTER_OUT_DIR
(default <osac-installer>/.vcluster-runs/<run>); removing a directory
outside that tree requires VCLUSTER_OUT_DIR_CONFIRM=yes.
EOF
}

parse_args() {
    [[ "${1:-}" == "up" || "${1:-}" == "down" ]] || { usage; exit 2; }
    COMMAND="$1"
    shift
    [[ $# -eq 1 ]] || { usage; exit 2; }
    RUN="$1"
    validate_run_name "${RUN}"
    VCLUSTER_OUT_DIR="${VCLUSTER_OUT_DIR:-${INSTALLER_DIR}/.vcluster-runs/${RUN}}"
    # The run's kubeconfig is not a choice: create-cluster wrote it, every
    # phase reads it. An ambient KUBECONFIG pointing elsewhere (an outer
    # cluster!) would silently redirect the in-vcluster phases at the wrong
    # API server -- live-verified failure mode. Refuse it.
    if [[ -n "${KUBECONFIG:-}" && "${KUBECONFIG}" != "${VCLUSTER_OUT_DIR}/kubeconfig" ]]; then
        die "KUBECONFIG (${KUBECONFIG}) does not name this run's kubeconfig (${VCLUSTER_OUT_DIR}/kubeconfig). Unset it: the run determines its own."
    fi
    KUBECONFIG="${VCLUSTER_OUT_DIR}/kubeconfig"
}

validate_env() {
    require_remote_kubeconfig
    require_cluster_domain
    SUITE="${SUITE:-vmaas}"
    require_suite
    # Export the env contract every sibling and phase below reads.
    export RUN SUITE CLUSTER_DOMAIN REMOTE_KUBECONFIG KUBECONFIG VCLUSTER_OUT_DIR
}

# Run one phase; abort with the phase name on failure.
run_phase() {
    local phase="$1"
    shift
    log "=== run ${RUN}: phase '${phase}' (start) ==="
    if ! "$@"; then
        err "=== run ${RUN}: phase '${phase}' FAILED ==="
        err "No cleanup was performed. Tear the partial run down with:"
        err "  ${SCRIPT_DIR}/vcluster-run.sh down ${RUN}"
        exit 1
    fi
    log "=== run ${RUN}: phase '${phase}' (done) ==="
}

cmd_up() {
    validate_env
    log "Bringing run ${RUN} up (suite: ${SUITE}, outer: ${REMOTE_KUBECONFIG})."

    # A pre-existing database is a predecessor's residue this up must not
    # inherit: db-init recreates idempotently (WHERE NOT EXISTS), so the
    # install would silently connect to the old incarnation's state --
    # tenants whose Keycloak organizations the freshly imported realm
    # lacks, and the e2e fixtures' tenant bootstrap answers AlreadyExists
    # and never creates the IdP side (live-verified: a from-scratch rerun
    # failed every suite fixture on exactly this). The down flow drops
    # the databases; refusing here closes the loop for a predecessor
    # whose down never ran. The check is exact, not name-scoped: it names
    # this run's own database.
    if outer_kubectl -n osac-infra exec deployment/postgres -- \
        psql -U postgres -tAc "SELECT 1 FROM pg_database WHERE datname='${RUN}_service'" 2>/dev/null \
        | grep -q 1; then
        die "Database '${RUN}_service' already exists in the shared PostgreSQL: a previous incarnation of run ${RUN} left it behind. Run 'make vcluster-down RUN=${RUN}' first -- its uninstall-osac phase fires the chart's db-drop hook, which drops it -- or drop the database manually. Refusing to inherit stale state."
    fi

    run_phase "vcluster-check" "${SCRIPT_DIR}/vcluster-runtime.sh" check
    run_phase "create-cluster" "${SCRIPT_DIR}/vcluster-runtime.sh" create-cluster "${RUN}"
    run_phase "overlay" overlay_render "${RUN}"
    run_phase "bootstrap" "${SCRIPT_DIR}/bootstrap-vcluster.sh" create "${RUN}"
    run_phase "keycloak-realm" "${SCRIPT_DIR}/keycloak-realm.sh" create "${RUN}"
    run_phase "kafka-users" "${SCRIPT_DIR}/kafka-users.sh" create "${RUN}"
    run_phase "openbao-namespace" "${SCRIPT_DIR}/openbao-namespace.sh" create "${RUN}"
    # BEFORE install-osac: the console-proxy fetches its JWKS through the
    # run's external hostname and helm --wait blocks on it, so a fresh
    # install without routes deadlocks (live-verified). The predicted
    # syncer backend names suffice pre-install; vcluster-publish-routes
    # re-runs with discovery and admission waits after the install.
    run_phase "publish-routes" "${SCRIPT_DIR}/publish-routes.sh" create "${RUN}" --pre-install

    log "=== run ${RUN}: up complete ==="
    log "vcluster kubeconfig: ${KUBECONFIG}"
    log "per-run values overlay: ${VCLUSTER_OUT_DIR}/instance-values.yaml"
    log ""
    log "Install OSAC into the vcluster with:"
    overlay_print_install_command "${RUN}"
    log ""
    log "Pre-install routes are already published (predicted backends). After"
    log "install-osac finishes, re-publish to discover the live backends and"
    log "wait for admission:"
    log "  make -C ${INSTALLER_DIR} vcluster-publish-routes RUN=${RUN}"
    log ""
    log "Tear the run down with: ${SCRIPT_DIR}/vcluster-run.sh down ${RUN}"
}

# The guard keeps rm -rf inside the installer's own .vcluster-runs/ tree
# (the default location): a caller-controlled VCLUSTER_OUT_DIR pointing
# anywhere else -- an accidental $HOME, "." or a shared workspace parent
# -- is refused. Removing an out-of-tree directory is an explicit
# two-step: the caller must export VCLUSTER_OUT_DIR_CONFIRM=yes.
remove_out_dir() {
    # parse_args substitutes an empty VCLUSTER_OUT_DIR with the default,
    # so a non-default value here is always a deliberate caller choice.
    if [[ "${VCLUSTER_OUT_DIR}" != "${INSTALLER_DIR}/.vcluster-runs"/* \
          && "${VCLUSTER_OUT_DIR_CONFIRM:-}" != "yes" ]]; then
        die "Refusing to remove VCLUSTER_OUT_DIR '${VCLUSTER_OUT_DIR}': it is not under ${INSTALLER_DIR}/.vcluster-runs/. Export VCLUSTER_OUT_DIR_CONFIRM=yes to remove an out-of-tree directory deliberately."
    fi
    if [[ -d "${VCLUSTER_OUT_DIR}" ]]; then
        rm -rf -- "${VCLUSTER_OUT_DIR}"
        log "Removed ${VCLUSTER_OUT_DIR}."
    else
        log "Output directory ${VCLUSTER_OUT_DIR} does not exist."
    fi
}

# (^|/)(vc-)?RUN(-|$) against namespace/name: run1 matches vc-run1,
# run1-hosts and osac-kafka/run1-fulfillment-service, never run10 or pr-run1.
matches_run() {
    local pattern="(^|/)(vc-)?${RUN}(-|$)"
    [[ "$1" =~ ${pattern} ]]
}

# Record every run-anchored entry as a leftover; the listing runs in a
# command substitution first so an API failure dies here.
scan_list() {
    local description="$1"
    shift
    local output line
    output="$(outer_kubectl "$@")" \
        || die "Cannot run 'kubectl $*' against the outer cluster for the verification scan."
    while IFS= read -r line; do
        if [[ -n "${line}" ]] && matches_run "${line}"; then
            LEFTOVERS+=("${description} ${line}")
        fi
    done <<<"${output}"
}

# The leftover line when the realm still answers, nothing when gone (404).
# Subshell so its CA temp file is removed on every path; the discovery
# endpoint needs no admin token.
realm_leftover_line() (
    local ca_file code
    ca_file="$(mktemp)"
    trap 'rm -f -- "${ca_file}"' EXIT
    read_outer_secret cert-manager default-ca ca.crt >"${ca_file}" \
        || { err "Cannot read the CI certificate authority (secret default-ca in cert-manager) for the realm check."; exit 1; }
    [[ -s "${ca_file}" ]] \
        || { err "The CI certificate authority for the realm check is empty."; exit 1; }
    code="$(curl -s -o /dev/null -w '%{http_code}' --cacert "${ca_file}" \
        --connect-timeout 10 --max-time 30 \
        "https://keycloak-keycloak.${CLUSTER_DOMAIN}/realms/${RUN}")" \
        || { err "Cannot reach the shared Keycloak at https://keycloak-keycloak.${CLUSTER_DOMAIN}/realms/${RUN} for the realm check."; exit 1; }
    [[ "${code}" == "404" ]] || echo "keycloak realm ${RUN} (HTTP ${code})"
)

# Fail loudly when anything named after the run survived on the outer cluster.
verify_cleanup() {
    LEFTOVERS=()

    # The run's databases in the shared outer PostgreSQL: db-init creates
    # them idempotently (WHERE NOT EXISTS), so a survivor is silently
    # inherited by the next same-named run -- stale tenants whose Keycloak
    # organizations the fresh realm lacks (live-verified: a from-scratch
    # rerun failed every e2e fixture on the missing organization).
    if outer_kubectl -n osac-infra exec deployment/postgres -- \
        psql -U postgres -tAc "SELECT 1 FROM pg_database WHERE datname='${RUN}_service'" 2>/dev/null \
        | grep -q 1; then
        LEFTOVERS+=("database ${RUN}_service on the shared PostgreSQL")
    fi

    # BareMetalHosts are NOT handled here: the CI workflow owns them
    # (setup-virtual-bmh.sh), including the outer <run>-hosts namespace this
    # only names, never touches.
    if outer_kubectl get namespace "${RUN}-hosts" >/dev/null 2>&1; then
        warn "Outer namespace ${RUN}-hosts still exists: its BareMetalHosts belong to the CI workflow (setup-virtual-bmh.sh), which owns and removes them. This tool does not touch that namespace."
    fi

    # -o and the template must reach kubectl as separate arguments: a
    # single "-o go-template=..." word is not a printer kubectl accepts.
    local -a ns_name_template=(-o 'go-template={{range .items}}{{.metadata.namespace}}/{{.metadata.name}}{{"\n"}}{{end}}')
    local -a name_template=(-o 'go-template={{range .items}}{{.metadata.name}}{{"\n"}}{{end}}')
    scan_list "kafkauser" get kafkausers.kafka.strimzi.io -A "${ns_name_template[@]}"
    scan_list "secret" get secrets -A "${ns_name_template[@]}"
    scan_list "namespace" get namespaces "${name_template[@]}"
    scan_list "clusterrole" get clusterroles "${name_template[@]}"
    scan_list "clusterrolebinding" get clusterrolebindings "${name_template[@]}"

    local releases release_lines line realm_leftover
    releases="$(helm list --kubeconfig "${REMOTE_KUBECONFIG}" -A --all -o json)" \
        || die "Cannot list the Helm releases on the outer cluster."
    release_lines="$(printf '%s' "${releases}" | python3 -c '
import json, sys
for release in json.load(sys.stdin):
    print(release["namespace"] + "/" + release["name"])
')" || die "Cannot parse the Helm release list of the outer cluster."
    while IFS= read -r line; do
        if [[ -n "${line}" ]] && matches_run "${line}"; then
            LEFTOVERS+=("helm release ${line}")
        fi
    done <<<"${release_lines}"

    if ! realm_leftover="$(realm_leftover_line)"; then
        die "The Keycloak realm check for run ${RUN} failed; see the errors above."
    fi
    if [[ -n "${realm_leftover}" ]]; then
        LEFTOVERS+=("${realm_leftover}")
    fi

    # The scan above is blind to the run's AAP footprint, so "found
    # nothing" would overstate the teardown -- but only until the
    # aap-organization phase runs: it replays the run's own config-as-code
    # declarations with platform_state: absent (the same source the
    # install provisioned from), and fails loudly when the playbook
    # fails. The same holds for the run's Kafka share (the kafka-users
    # phase deletes the pre-created topic CRs with the users) and its
    # PostgreSQL databases (the db-drop post-delete hook the
    # uninstall-osac phase fires drops them). The lab validates
    # fresh installations: nothing of the run survives the teardown on
    # the outer cluster.
    warn "The AAP, Kafka and PostgreSQL footprints were removed by their phases; the scan below covers the rest."

    if (( ${#LEFTOVERS[@]} > 0 )); then
        err "Run ${RUN} left objects behind on the outer cluster:"
        local leftover
        for leftover in "${LEFTOVERS[@]}"; do
            err "  - ${leftover}"
        done
        err "Remove them (or rerun ${SCRIPT_DIR}/vcluster-run.sh down ${RUN} after fixing the cause) and try again."
        exit 1
    fi
    log "Verification scan found nothing named after run ${RUN} on the outer cluster."
}

cmd_down() {
    validate_env
    log "Tearing run ${RUN} down."

    run_phase "kafka-users" "${SCRIPT_DIR}/kafka-users.sh" delete "${RUN}"
    run_phase "openbao-namespace" "${SCRIPT_DIR}/openbao-namespace.sh" delete "${RUN}"
    run_phase "keycloak-realm" "${SCRIPT_DIR}/keycloak-realm.sh" delete "${RUN}"
    run_phase "aap-organization" "${SCRIPT_DIR}/aap-organization.sh" delete "${RUN}"
    # The chart's own teardown of the run's databases: uninstalling the
    # release fires the db-drop post-delete hook (db-init's inverse,
    # colocated with it in the chart, so the two cannot drift). It must
    # run after aap-organization, which reads the chart-owned
    # config-as-code secret the uninstall deletes, and before bootstrap
    # and delete-cluster: post-delete hooks do NOT fire on bare
    # namespace deletion, so the release must be uninstalled while the
    # vcluster still lives. The exported KUBECONFIG points the target's
    # helm at the run's vcluster; a failed hook fails the uninstall, and
    # a failed uninstall fails this phase.
    run_phase "uninstall-osac" make -C "${INSTALLER_DIR}" uninstall-osac NS=osac
    run_phase "bootstrap" "${SCRIPT_DIR}/bootstrap-vcluster.sh" delete "${RUN}"
    run_phase "delete-cluster" "${SCRIPT_DIR}/vcluster-runtime.sh" delete-cluster "${RUN}"
    run_phase "output-dir" remove_out_dir
    verify_cleanup
    log "=== run ${RUN}: down complete ==="
}

parse_args "$@"
case "${COMMAND}" in
    up) cmd_up ;;
    down) cmd_down ;;
esac
