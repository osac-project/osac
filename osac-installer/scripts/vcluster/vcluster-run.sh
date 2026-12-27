#!/usr/bin/env bash
# vcluster-run.sh -- orchestrate one OSAC E2E run's vcluster lifecycle
# (OSAC-8709). `up <run>` sequences every step that must happen before
# `make install-osac` can run against the run's vcluster -- check,
# create-cluster, overlay render, the run's realm release (<run>-infra:
# a per-run osac-infra release whose Jobs create the run's realm on the
# shared Keycloak), bootstrap, the realm secret mirror, the run's AAP
# release (<run>-aap: a per-run osac release rendering only the osac-aap
# subchart, BACKGROUNDED so its 3m42s config-as-code bootstrap overlaps
# the phases after it and install-osac's rollout instead of running after
# them as install-osac's post-install hook), the run's share release
# (<run>-share: a per-run osac release rendering the run's Strimzi
# KafkaUsers/KafkaTopics and its four Routes), the Kafka secret mirror and
# the OpenBao namespace -- then prints the install command and the share
# re-run that reconciles the routes' backends after the install. A phase
# failure aborts with the phase name; no cleanup runs on failure: `down
# <run>` is the remedy. `down <run>` tears down in a load-bearing order:
# the OSAC release uninstall while the vcluster still exists (its db-drop
# post-delete hook drops the run's databases from the shared outer
# PostgreSQL), then the AAP release uninstall (its aap pre-delete hook
# deprovisions the run's AAP footprint), then the share release uninstall
# (the run's KafkaUsers, KafkaTopics and Routes), then the infra release
# uninstall (its pre-delete Job deletes the realm), then the OpenBao
# namespace, the in-vcluster RBAC (bootstrap delete runs BEFORE
# delete-cluster, so its deletions can actually reach the API), the
# vcluster itself, the output directory, and finally a verification scan
# that fails loudly when anything named after the run survived.
# Env: RUN (or the argument), REMOTE_KUBECONFIG, CLUSTER_DOMAIN, SUITE
# (default vmaas), KUBECONFIG (default $VCLUSTER_OUT_DIR/kubeconfig),
# VCLUSTER_OUT_DIR (default <osac-installer>/.vcluster-runs/<run>;
# removed by down, and only under that tree unless
# VCLUSTER_OUT_DIR_CONFIRM=yes), AAP_CONTROLLER_URL (default: resolved
# by overlay.sh).
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"
# lib.sh declares retry_until (the Strimzi secret wait polls through
# it); it is sourced separately from common.sh, which stays inert about
# it (lib.sh declares readonly variables, so a second sourcing in one
# shell would fail).
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# overlay.sh is sourced so the install command printed here is the one it
# renders, never a drifting copy; its guard keeps it inert when sourced.
# shellcheck source=overlay.sh
source "${SCRIPT_DIR}/overlay.sh"

# Outer-cluster namespaces and names fixed by the shared install
# (`make install-outer`): the shared Keycloak holds the run's realm,
# the shared Strimzi Kafka (osac-kafka) holds the run's users and
# topics, and the share release installs into that namespace.
KEYCLOAK_NAMESPACE="keycloak"
KAFKA_NAMESPACE="osac-kafka"
# osac holds the connection and credential secrets, osac-kafka the
# metering secrets (the pods' initContainers read them by local API).
VCLUSTER_OSAC_NAMESPACE="osac"
VCLUSTER_KAFKA_NAMESPACE="osac-kafka"
# Not run-prefixed: the shared Strimzi cluster is not per-run (the
# chart contract, osac.fulfillmentKafkaBrokers).
KAFKA_BROKERS="osac-kafka-kafka-bootstrap.osac-kafka.svc:9093"
# The chart's instanceId-derived fulfillment user name shape the
# connection secret build relies on.
FULFILLMENT_USER_SUFFIX="-fulfillment-service"
INSTANCE_LABEL_KEY="osac.openshift.io/instance"

RUN=""
COMMAND=""
# Leftovers collected by the verification scan.
declare -a LEFTOVERS=()
# The up flow's secret-mirror state: WORK_DIR stages every mirrored
# value through files (never command lines); the rest are set by the
# phases that use them.
WORK_DIR=""
FULFILLMENT_USER=""
KAFKA_USER_NAMES=""
# The Strimzi secret the kafka mirror's wait condition probes.
WAITING_NAME=""
# The share release's helm command: one source for the phase that runs
# it and the follow-up the summary prints.
declare -a SHARE_RELEASE_COMMAND=()
# The AAP release's helm command: one source for the phase that launches
# it in the background and the log line that names it.
declare -a AAP_RELEASE_COMMAND=()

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

# The run's Keycloak realm, as a per-run release of charts/osac-infra
# (the layering values/vcluster-ci/inframode.yaml documents): every
# shared component off, only the realm create/delete Jobs render, and
# the release name carries the run id the realm derives from. The
# realm-create post-install hook imports the realm (delete-then-create,
# the SAME realm.json the shared install imports) and writes the three
# mirrored client secrets to the outer Secret <run>-realm-secrets. The
# timeout must exceed the hook's own 1800s deadline: helm waits for
# hooks regardless of --wait, and its default 5m would orphan a slow
# realm import mid-flight.
install_infra_release() {
    # Returns nonzero on failure (never dies): run_phase reports the
    # phase name and the remediation, and helm's own diagnostics have
    # already reached stderr.
    (cd "${INSTALLER_DIR}" && helm upgrade --install "${RUN}-infra" charts/osac-infra \
        -n "${KEYCLOAK_NAMESPACE}" \
        --kubeconfig "${REMOTE_KUBECONFIG}" \
        -f values/vcluster-ci/inframode.yaml \
        --set-string "runRealmClusterDomain=${CLUSTER_DOMAIN}" \
        --wait --wait-for-jobs --timeout 35m) \
        || return 1
    log "Realm release ${RUN}-infra installed (realm ${RUN} on the shared Keycloak)."
}

# Mirror the realm Job's output Secret into the vcluster Secret set
# keycloak-realm.sh used to write, names and keys verbatim: the run's
# controller and UI backend credentials, plus the unprefixed AAP secret
# reader (the AAP bootstrap Job reads that literal name). The admin and
# csi-driver secrets live only in the realm.
mirror_realm_secrets() {
    : "${WORK_DIR:?mirror_realm_secrets requires WORK_DIR}"
    local secret="${RUN}-realm-secrets" key
    for key in controller-client-id ui-backend-client-id \
        controller-client-secret ui-backend-client-secret \
        aap-secret-reader-client-secret; do
        read_outer_secret "${KEYCLOAK_NAMESPACE}" "${secret}" "${key}" \
            >"${WORK_DIR}/realm.${key}" \
            || die "Cannot read key ${key} of secret ${secret} in namespace ${KEYCLOAK_NAMESPACE}; did the ${RUN}-infra release's realm Job run?"
        [[ -s "${WORK_DIR}/realm.${key}" ]] \
            || die "Key ${key} of secret ${secret} in namespace ${KEYCLOAK_NAMESPACE} is empty."
    done
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "${RUN}-fulfillment-controller-credentials" \
        "client-id=${WORK_DIR}/realm.controller-client-id" \
        "client-secret=${WORK_DIR}/realm.controller-client-secret"
    # The unprefixed twin: the AAP CSI-driver install role reads
    # fulfillment-controller-credentials by its standalone name
    # (osac-infra's create-controller-credentials hook provisions it
    # there on standalone installs; inside a vcluster the name can only
    # mean this run's credentials). Without it the tenant storage
    # dispatch dies at "Secret ... not found" and onboarding never
    # reaches ClusterStorageReady (live-verified: the csi-driver e2e
    # failed on every incarnation until this line existed).
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "fulfillment-controller-credentials" \
        "client-id=${WORK_DIR}/realm.controller-client-id" \
        "client-secret=${WORK_DIR}/realm.controller-client-secret"
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "${RUN}-osac-ui-backend-credentials" \
        "client-id=${WORK_DIR}/realm.ui-backend-client-id" \
        "client-secret=${WORK_DIR}/realm.ui-backend-client-secret"
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "aap-fulfillment-secret-reader" \
        "client-secret=${WORK_DIR}/realm.aap-secret-reader-client-secret"
}

# The share release's helm command, ONE source: the install phase runs
# it and the printed follow-up repeats it, so the two cannot drift. It
# mirrors the command values/vcluster-ci/share.yaml documents in its
# header (and test-vcluster-render.py's render_share() pins): the run
# layer, the per-run overlay and the share mode, against the outer
# cluster's Kafka namespace under the <run>-share release name. The
# timeout must exceed the route-reconcile hook's 900s deadline (helm's
# default 5m would orphan it mid-admission-wait on the re-run).
build_share_release_command() {
    SHARE_RELEASE_COMMAND=(
        upgrade --install "${RUN}-share" charts/osac
        -n "${KAFKA_NAMESPACE}"
        --kubeconfig "${REMOTE_KUBECONFIG}"
        -f values/vcluster-ci/instance.yaml
        -f "${VCLUSTER_OUT_DIR}/instance-values.yaml"
        -f values/vcluster-ci/share.yaml
        --set-string "global.clusterDomain=${CLUSTER_DOMAIN}"
        --set "service.externalHostname=fulfillment-api-${RUN}.${CLUSTER_DOMAIN}"
        --set "service.internalHostname=fulfillment-internal-api-${RUN}.${CLUSTER_DOMAIN}"
        --set "ui.externalHostname=osac-ui-${RUN}.${CLUSTER_DOMAIN}"
        --set-string "service.remoteRoutes.namespace=vc-${RUN}"
        --wait --wait-for-jobs --timeout 20m
    )
}

install_share_release() {
    # Returns nonzero on failure (never dies): run_phase reports the
    # phase name and the remediation.
    build_share_release_command
    (cd "${INSTALLER_DIR}" && helm "${SHARE_RELEASE_COMMAND[@]}") \
        || return 1
    log "Share release ${RUN}-share installed (KafkaUsers, KafkaTopics, Routes and the route-reconcile hook)."
}

# The follow-up the up summary prints: after install-osac, the same
# release re-run makes its post-upgrade reconcile hook discover the
# synced services, re-point the routes' backends and wait for admission.
print_share_release_command() {
    build_share_release_command
    local quoted
    printf -v quoted '%q ' helm "${SHARE_RELEASE_COMMAND[@]}"
    log "  cd ${INSTALLER_DIR} && ${quoted}"
}

# The run's AAP release command, ONE source, mirroring the install
# command's value layering (the suite profile, the run layer, the suite's
# run delta, the per-run overlay and the run's extra values -- the pinned
# bootstrap image rides the extra values, and the aap chart's
# floating-image guard refuses the render without it) with the aap mode
# (values/vcluster-ci/aap.yaml) layered LAST so its component switches
# win. It renders only the osac-aap subchart, into the vcluster's osac
# namespace through the run's kubeconfig: the same namespace the
# bootstrap's inputs (the admin password, the vcluster token, the realm's
# secret reader) were staged into, so no additional mirroring is needed.
# The timeout bounds helm's wait on the two post-install hook Jobs (the
# bootstrap's own deadline is 8400s, but a bootstrap that outgrows 20m
# has failed in every way that matters; the poll in install-osac's
# publish-templates hook fails loudly long before).
build_aap_release_command() {
    local -a layers=(values/vcluster-ci/instance.yaml)
    if [[ "${SUITE}" != "vmaas" ]]; then
        layers=("values/${SUITE}-ci/instance.yaml" "${layers[@]}"
            "values/vcluster-ci/${SUITE}.yaml")
    else
        layers=("values/vmaas-ci/instance.yaml" "${layers[@]}")
    fi
    local -a values_args=()
    local layer
    for layer in "${layers[@]}" "${VCLUSTER_OUT_DIR}/instance-values.yaml"; do
        values_args+=(-f "${layer}")
    done
    if [[ -f "${VCLUSTER_OUT_DIR}/extra-values.yaml" ]]; then
        values_args+=(-f "${VCLUSTER_OUT_DIR}/extra-values.yaml")
    fi
    AAP_RELEASE_COMMAND=(
        upgrade --install "${RUN}-aap" charts/osac
        -n "${VCLUSTER_OSAC_NAMESPACE}"
        --kubeconfig "${KUBECONFIG}"
        "${values_args[@]}"
        -f values/vcluster-ci/aap.yaml
        --set-string "global.clusterDomain=${CLUSTER_DOMAIN}"
        --set "service.externalHostname=fulfillment-api-${RUN}.${CLUSTER_DOMAIN}"
        --set "service.internalHostname=fulfillment-internal-api-${RUN}.${CLUSTER_DOMAIN}"
        --set "ui.externalHostname=osac-ui-${RUN}.${CLUSTER_DOMAIN}"
        --set "aap.aap.instance.name=${AAP_INSTANCE}"
        # The remote-cluster kubeconfig wiring install-osac passes to the
        # osac release is inert there in vcluster mode (the AAP subchart
        # is OFF in that release): THIS release renders the config-as-code
        # Secret the bootstrap job reads, so the wiring must ride here.
        # Without it the AAP instance groups run in-vcluster and every
        # provisioning job's DataVolume discovery fails against the
        # vcluster (no CDI). Only the Secret NAME rides here; install-osac
        # stages the Secret itself before any provisioning job runs. The
        # defaults mirror scripts/stage-remote-cluster-secret.sh.
        --set-string "aap.configAsCode.remoteClusterKubeconfigSecretName=${REMOTE_KUBECONFIG_SECRET_NAME:-osac-remote-kubeconfig}"
        --set-string "aap.configAsCode.remoteClusterKubeconfigSecretKey=${REMOTE_KUBECONFIG_SECRET_KEY:-kubeconfig}"
        --wait --wait-for-jobs --timeout 20m
    )
}

# Launch the AAP release in the BACKGROUND and return immediately: helm
# waits for post-install hooks regardless of --wait (the infra release's
# comment documents it), and this release's post-install hooks ARE the
# work -- a foreground install would hold the up flow for the bootstrap's
# whole runtime (3m42s against a shared AAP) and defeat the overlap with
# install-osac's rollout that is the point of the split. The failure
# paths stay loud without blocking here: the release's own diagnostics
# land in the log file below, install-osac's publish-templates hook
# polls (bounded) for the bootstrap's outputs and fails loudly when they
# never arrive, and `down` uninstalls the release whatever state it is
# in, firing the deprovision pre-delete hook.
install_aap_release() {
    build_aap_release_command
    local log_file="${VCLUSTER_OUT_DIR}/aap-install.log"
    (cd "${INSTALLER_DIR}" && helm "${AAP_RELEASE_COMMAND[@]}") \
        >"${log_file}" 2>&1 &
    log "AAP release ${RUN}-aap is configuring the shared AAP in the background (its output: ${log_file})."
}

# The run's KafkaUsers, discovered by the run-identity label the share
# release bakes into its KafkaUser templates (kafka-users.sh's label
# scope, unchanged: it is also the uninstall's ownership boundary).
share_kafka_users() {
    outer_kubectl -n "${KAFKA_NAMESPACE}" get kafkauser \
        -l "${INSTANCE_LABEL_KEY}=${RUN}" -o name \
        || die "Cannot list KafkaUsers labelled ${INSTANCE_LABEL_KEY}=${RUN} in namespace ${KAFKA_NAMESPACE}."
}

strimzi_secret_ready() {
    # Expected-NotFound poll: quieted on purpose; retry_until's timeout
    # is the loud failure.
    [[ -n "$(outer_kubectl -n "${KAFKA_NAMESPACE}" get secret "${WAITING_NAME}" \
        -o jsonpath='{.data.password}' 2>/dev/null)" ]]
}

# Mirror the Strimzi secrets of the run's KafkaUsers into the vcluster,
# kafka-users.sh's create half with names and keys verbatim: wait for
# each user's SASL secret, build the fulfillment connection secret (the
# chart's service.kafka.connection shape: brokers/user/password) into
# osac, and copy every other user's secret verbatim into osac-kafka.
# Create-only: the share release's uninstall is the delete.
mirror_kafka_secrets() {
    : "${WORK_DIR:?mirror_kafka_secrets requires WORK_DIR}"
    local listing name user password_file
    listing="$(share_kafka_users)"
    [[ -n "${listing}" ]] \
        || die "No KafkaUsers labelled ${INSTANCE_LABEL_KEY}=${RUN} in namespace ${KAFKA_NAMESPACE}; the ${RUN}-share release renders and applies them."
    KAFKA_USER_NAMES="${WORK_DIR}/kafka-user-names.txt"
    while IFS= read -r name; do
        [[ -z "${name}" ]] && continue
        printf '%s\n' "${name##*/}"
    done <<<"${listing}" >"${KAFKA_USER_NAMES}"

    FULFILLMENT_USER="${RUN}${FULFILLMENT_USER_SUFFIX}"
    grep -qx "${FULFILLMENT_USER}" "${KAFKA_USER_NAMES}" \
        || die "The KafkaUser ${FULFILLMENT_USER} is missing from namespace ${KAFKA_NAMESPACE}; the connection secret build relies on it."

    while IFS= read -r user; do
        [[ -z "${user}" ]] && continue
        WAITING_NAME="${user}"
        # Env-tunable for debugging a slow lab (no test steers it: the
        # loud-timeout semantics are retry_until's, covered elsewhere).
        retry_until "${VCLUSTER_STRIMZI_WAIT:-300}" 5 strimzi_secret_ready \
            || die "Strimzi did not generate secret ${user} in namespace ${KAFKA_NAMESPACE} within ${VCLUSTER_STRIMZI_WAIT:-300}s."
        log "Strimzi secret ${user} is ready."
    done <"${KAFKA_USER_NAMES}"

    password_file="${WORK_DIR}/${FULFILLMENT_USER}.password"
    read_outer_secret "${KAFKA_NAMESPACE}" "${FULFILLMENT_USER}" password >"${password_file}" \
        || die "Cannot read the password of Strimzi secret ${FULFILLMENT_USER} in namespace ${KAFKA_NAMESPACE}."
    [[ -s "${password_file}" ]] \
        || die "Strimzi secret ${FULFILLMENT_USER} in namespace ${KAFKA_NAMESPACE} has an empty password key."
    printf '%s' "${KAFKA_BROKERS}" >"${WORK_DIR}/${FULFILLMENT_USER}.brokers"
    printf '%s' "${FULFILLMENT_USER}" >"${WORK_DIR}/${FULFILLMENT_USER}.user"
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "${FULFILLMENT_USER}-kafka" \
        "brokers=${WORK_DIR}/${FULFILLMENT_USER}.brokers" \
        "user=${WORK_DIR}/${FULFILLMENT_USER}.user" \
        "password=${password_file}"

    # The fulfillment user's secret became the connection secret above;
    # every other user is copied verbatim.
    while IFS= read -r user; do
        [[ -z "${user}" ]] && continue
        [[ "${user}" == "${FULFILLMENT_USER}" ]] && continue
        copy_secret_verbatim "${KAFKA_NAMESPACE}" "${user}" "${VCLUSTER_KAFKA_NAMESPACE}"
    done <"${KAFKA_USER_NAMES}"
    log "Kafka share for run ${RUN} is ready."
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

    # The secret mirrors below stage every value through files in this
    # directory (removed on exit), never on command lines.
    WORK_DIR="$(mktemp -d)"
    trap 'rm -rf -- "${WORK_DIR}"' EXIT

    run_phase "vcluster-check" "${SCRIPT_DIR}/vcluster-runtime.sh" check
    run_phase "create-cluster" "${SCRIPT_DIR}/vcluster-runtime.sh" create-cluster "${RUN}"
    run_phase "overlay" overlay_render "${RUN}"
    run_phase "install-infra" install_infra_release
    run_phase "bootstrap" "${SCRIPT_DIR}/bootstrap-vcluster.sh" create "${RUN}"
    # After the bootstrap: the mirror writes into the vcluster's osac
    # namespace, which the bootstrap phase creates.
    run_phase "realm-secrets" mirror_realm_secrets
    # The AAP release comes AFTER the two phases that stage its inputs
    # (bootstrap: the admin password Secret, the vcluster token Secret;
    # realm-secrets: the AAP secret reader's client Secret) and BEFORE
    # install-share so its bootstrap overlaps every remaining phase and
    # install-osac's rollout: the AAP config-as-code has no dependency on
    # the run's OSAC workloads, but as install-osac's post-install hook
    # it could not start before they were Ready. The phase returns
    # immediately (the helm command runs in the background); the overlap
    # is what install-osac's publish-templates hook's bounded poll is for.
    run_phase "install-aap" install_aap_release
    # BEFORE install-osac: the console-proxy fetches its JWKS through the
    # run's external hostname and helm --wait blocks on it, so a fresh
    # install without routes deadlocks (live-verified). The share
    # release's Routes publish with the syncer's predicted backends; the
    # printed follow-up re-runs the release after the install so its
    # reconcile hook discovers the live services and waits for admission.
    run_phase "install-share" install_share_release
    run_phase "kafka-secrets" mirror_kafka_secrets
    run_phase "openbao-namespace" "${SCRIPT_DIR}/openbao-namespace.sh" create "${RUN}"

    log "=== run ${RUN}: up complete ==="
    log "vcluster kubeconfig: ${KUBECONFIG}"
    log "per-run values overlay: ${VCLUSTER_OUT_DIR}/instance-values.yaml"
    log ""
    log "The ${RUN}-aap release is configuring the shared AAP in the background"
    log "(the config-as-code bootstrap, overlapping the install below; its output:"
    log "${VCLUSTER_OUT_DIR}/aap-install.log). install-osac's publish-templates"
    log "hook polls for the bootstrap's job credential, so the install can start"
    log "right away."
    log ""
    log "Install OSAC into the vcluster with:"
    overlay_print_install_command "${RUN}"
    log ""
    log "The ${RUN}-share release published the run's routes with the syncer's"
    log "predicted backends. After install-osac finishes, re-run the same"
    log "release: its post-upgrade reconcile hook then discovers the synced"
    log "services, re-points the routes' backends and waits for admission:"
    print_share_release_command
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

# The leftover line when the realm still answers, nothing when gone (404):
# the independent gate behind the infra release's pre-delete realm Job.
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

    # The run's databases in the shared outer PostgreSQL: the osac
    # release's db-drop post-delete hook (fired by the uninstall-osac
    # phase) owns the drop -- db-init creates them idempotently (WHERE
    # NOT EXISTS), so a survivor is silently inherited by the next
    # same-named run: stale tenants whose Keycloak organizations the
    # fresh realm lacks (live-verified: a from-scratch rerun failed
    # every e2e fixture on the missing organization). This check is the
    # independent last-line gate that catches a silently no-op'd hook.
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
    # The event topics are named <run>.events.<tenant> (dots, which the
    # name-anchored pattern cannot match) but carry the run-identity
    # label, so a label-scoped listing is their survivor gate: the share
    # release's uninstall deletes them through their CRs, and a wedged
    # Strimzi finalizer must fail the teardown loudly, not leak the
    # stream to the next same-named run (the deleted kafka-users.sh's
    # delete-phase contract, kept).
    local topic_survivors
    topic_survivors="$(outer_kubectl -n "${KAFKA_NAMESPACE}" get kafkatopics.kafka.strimzi.io \
        -l "${INSTANCE_LABEL_KEY}=${RUN}" -o name)" \
        || die "Cannot list the KafkaTopics labelled ${INSTANCE_LABEL_KEY}=${RUN} in namespace ${KAFKA_NAMESPACE}."
    while IFS= read -r line; do
        [[ -n "${line}" ]] && LEFTOVERS+=("KafkaTopic ${line}")
    done <<<"${topic_survivors}"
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
    # release uninstalls run: the <run>-aap release's pre-delete hook
    # deprovisions the run's AAP objects (it replays the run's
    # config-as-code declarations with platform_state: absent) and the
    # osac release's db-drop post-delete hook drops its databases; the
    # <run>-share release's uninstall removes its KafkaUsers, KafkaTopics
    # and Routes; the <run>-infra release's pre-delete Job deletes its
    # realm. Each fails loudly when its part fails. The lab validates
    # fresh installations: nothing of the run survives the teardown on
    # the outer cluster.
    warn "The AAP, Kafka, realm and PostgreSQL footprints were removed by their releases; the scan below covers the rest."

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

    # The chart's own teardown of the run's OSAC footprint: uninstalling
    # the release fires the db-drop post-delete hook (db-init's inverse,
    # colocated with it in the chart, so the two cannot drift). It must
    # run before bootstrap and delete-cluster: the hooks talk to the
    # vcluster's API and secrets, and hooks do NOT fire on bare namespace
    # deletion, so the release must be uninstalled while the vcluster
    # still lives. The exported KUBECONFIG points the target's helm at
    # the run's vcluster; a failed hook fails the uninstall, and a failed
    # uninstall fails this phase. PLATFORM and PROFILE only feed the
    # Makefile's parse-time validation (the target itself needs just NS).
    run_phase "uninstall-osac" make -C "${INSTALLER_DIR}" uninstall-osac \
        PLATFORM=openshift PROFILE=vcluster-ci NS=osac
    # The run's AAP release owns the run's AAP footprint: uninstalling it
    # fires the aap pre-delete deprovision hook (it replays the run's
    # config-as-code declarations with platform_state: absent, reading
    # the chart-owned config-as-code secret the uninstall then deletes --
    # hence pre-delete, not post-delete) while the vcluster's Secrets it
    # reads (the config-as-code secret, the admin password, the vcluster
    # token) still exist, so like uninstall-osac it must run BEFORE
    # bootstrap and delete-cluster. --ignore-not-found, like
    # uninstall-share: a run whose up failed before the aap install still
    # tears down. The timeout must exceed the deprovision hook's own
    # 1800s deadline (helm waits for hooks regardless of --wait).
    run_phase "uninstall-aap" helm uninstall "${RUN}-aap" \
        -n "${VCLUSTER_OSAC_NAMESPACE}" --kubeconfig "${KUBECONFIG}" \
        --ignore-not-found --wait --timeout 35m
    # The share release owns the run's KafkaUsers, KafkaTopics and
    # Routes; its uninstall is their delete. --ignore-not-found, like
    # uninstall-osac: a run whose up failed before the share install
    # still tears down. --wait is load-bearing: helm uninstall's
    # --timeout alone covers only hooks -- without --wait, helm returns
    # once the delete requests are issued, and a Strimzi finalizer
    # wedged on a KafkaTopic would leak the topic silently (the topic
    # survivor gate in verify_cleanup is the second line of defense).
    run_phase "uninstall-share" helm uninstall "${RUN}-share" \
        -n "${KAFKA_NAMESPACE}" --kubeconfig "${REMOTE_KUBECONFIG}" \
        --ignore-not-found --wait --timeout 10m
    # The infra release's pre-delete Job deletes the run's realm (and
    # the realm-secrets Secret its create Job wrote); the same
    # ignore-not-found applies, and the timeout must exceed the Job's
    # own 600s deadline.
    run_phase "uninstall-infra" helm uninstall "${RUN}-infra" \
        -n "${KEYCLOAK_NAMESPACE}" --kubeconfig "${REMOTE_KUBECONFIG}" \
        --ignore-not-found --timeout 15m
    run_phase "openbao-namespace" "${SCRIPT_DIR}/openbao-namespace.sh" delete "${RUN}"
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
