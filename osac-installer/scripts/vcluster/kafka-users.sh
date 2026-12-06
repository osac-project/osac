#!/usr/bin/env bash
# kafka-users.sh -- create or delete one run's KafkaUsers on the shared
# outer Strimzi Kafka and mirror their secrets into the run's vcluster
# (OSAC-8709). The users are rendered by the osac chart itself
# (kafka.remoteUsers.enabled, global.instanceId=<run>), so the ACL shapes
# stay the chart's, and applied to the outer osac-kafka namespace, where
# Strimzi turns each user into a SASL secret named after the user. This
# script waits for it, copies the fulfillment connection secret into the
# vcluster's osac namespace (service.kafka.connection shape) and the metering
# secrets verbatim into osac-kafka (the pods' initContainers read them by
# local API). Every object carries the run-identity label, so delete removes
# exactly this run's users. Env: REMOTE_KUBECONFIG, CLUSTER_DOMAIN, SUITE
# and KUBECONFIG (create), VCLUSTER_OUT_DIR (reads instance-values.yaml),
# AAP_CONTROLLER_URL (optional; the render falls back to
# https://osac-aap.<CLUSTER_DOMAIN>).
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# The shared Strimzi Kafka's namespace on the outer cluster.
KAFKA_NAMESPACE="osac-kafka"
# osac holds the connection secret, osac-kafka the metering secrets.
VCLUSTER_OSAC_NAMESPACE="osac"
VCLUSTER_KAFKA_NAMESPACE="osac-kafka"
# Not run-prefixed: the shared Strimzi cluster is not per-run (the chart
# contract, osac.fulfillmentKafkaBrokers).
KAFKA_BROKERS="osac-kafka-kafka-bootstrap.osac-kafka.svc:9093"
# The chart's instanceId-derived fulfillment user name shape the
# connection secret build relies on.
FULFILLMENT_USER_SUFFIX="-fulfillment-service"
INSTANCE_LABEL_KEY="osac.openshift.io/instance"

ACTION=""
RUN=""
FULFILLMENT_USER=""
# The object the wait conditions probe, set before each retry_until.
WAITING_KIND=""
WAITING_NAME=""
NAMES_FILE=""

# Render output and secret payloads, decoded into files rather than command lines.
WORK_DIR="$(mktemp -d)"
trap 'rm -rf -- "${WORK_DIR}"' EXIT

parse_args() {
    parse_create_delete "$@"
    if [[ "${ACTION}" == "create" ]]; then
        require_suite
        require_cluster_domain
        : "${KUBECONFIG:?KUBECONFIG (the vcluster kubeconfig of the run) is required}"
        [[ -f "${KUBECONFIG}" ]] \
            || die "KUBECONFIG (${KUBECONFIG}) is not a file. Point it at the kubeconfig the run's vcluster bootstrap wrote."
    fi
}

create_users() {
    local values_file="${VCLUSTER_OUT_DIR}/instance-values.yaml"
    local render_file="${WORK_DIR}/render.yaml"
    local count name
    [[ -f "${values_file}" ]] \
        || die "The run's values overlay ${values_file} is missing; the bootstrap writes it first."

    # The chart requires a controller URL with the AAP instance disabled;
    # unset means the shared AAP's route URL.
    local aap_url="${AAP_CONTROLLER_URL:-https://osac-aap.${CLUSTER_DOMAIN}}"
    render_osac_suite \
        --set kafka.remoteUsers.enabled=true \
        --set kafka.remoteTopics.enabled=true \
        --set "aap.controllerUrl=${aap_url}" \
        >"${render_file}"
    NAMES_FILE="${WORK_DIR}/kafka-user-names.txt"
    count="$(extract_docs KafkaUser "${render_file}" \
        "${WORK_DIR}/kafka-users.yaml" "${NAMES_FILE}")" \
        || die "Splitting the chart render into KafkaUser documents failed."
    [[ "${count}" -gt 0 ]] \
        || die "The chart render produced no KafkaUser documents; check the chart's remote-user templates."
    FULFILLMENT_USER="${RUN}${FULFILLMENT_USER_SUFFIX}"
    grep -qx "${FULFILLMENT_USER}" "${NAMES_FILE}" \
        || die "The chart render did not produce the KafkaUser ${FULFILLMENT_USER}; the connection secret build relies on it."
    log "Extracted ${count} KafkaUser document(s) from the render."

    # The run's event topics, pre-created as CRs: the publisher's
    # auto-creation never runs and the teardown deletes them by the
    # instance label the template bakes in.
    local topic_count
    topic_count="$(extract_docs KafkaTopic "${render_file}" \
        "${WORK_DIR}/kafka-topics.yaml" "")" \
        || die "Splitting the chart render into KafkaTopic documents failed."
    [[ "${topic_count}" -gt 0 ]] \
        || die "The chart render produced no KafkaTopic documents; check kafka.remoteTopics.tenants and the chart's remote-topic template."

    outer_kubectl -n "${KAFKA_NAMESPACE}" apply -f - <"${WORK_DIR}/kafka-users.yaml" \
        || die "Applying the run's KafkaUsers to ${KAFKA_NAMESPACE} failed; check the Strimzi CRDs."
    while IFS= read -r name; do
        if [[ -z "${name}" ]]; then
            continue
        fi
        outer_kubectl -n "${KAFKA_NAMESPACE}" label kafkauser "${name}" \
            "${INSTANCE_LABEL_KEY}=${RUN}" --overwrite \
            || die "Cannot label KafkaUser ${name}; the delete phase relies on the label."
    done <"${NAMES_FILE}"
    log "Applied the run's KafkaUsers to namespace ${KAFKA_NAMESPACE} of the outer cluster."

    outer_kubectl -n "${KAFKA_NAMESPACE}" apply -f - <"${WORK_DIR}/kafka-topics.yaml" \
        || die "Applying the run's KafkaTopics to ${KAFKA_NAMESPACE} failed; check the Strimzi CRDs."
    log "Applied ${topic_count} KafkaTopic(s) (the run's pre-created event topics) to namespace ${KAFKA_NAMESPACE} of the outer cluster."

    wait_for_strimzi_secrets
    create_fulfillment_connection_secret
    copy_metering_secrets
    log "Kafka share for run ${RUN} is ready."
}

strimzi_secret_ready() {
    # Expected-NotFound poll: quieted on purpose; retry_until's timeout is the
    # loud failure.
    [[ -n "$(outer_kubectl -n "${KAFKA_NAMESPACE}" get secret "${WAITING_NAME}" \
        -o jsonpath='{.data.password}' 2>/dev/null)" ]]
}

# Wait until Strimzi has generated each user's secret and password key.
wait_for_strimzi_secrets() {
    local name
    while IFS= read -r name; do
        if [[ -z "${name}" ]]; then
            continue
        fi
        WAITING_KIND=secret
        WAITING_NAME="${name}"
        # Env-tunable (like vcluster-runtime's UID poll) so the self-test can
        # exercise the loud-timeout die path without waiting 300s.
        retry_until "${VCLUSTER_STRIMZI_WAIT:-300}" 5 strimzi_secret_ready \
            || die "Strimzi did not generate secret ${name} in ${KAFKA_NAMESPACE} within ${VCLUSTER_STRIMZI_WAIT:-300}s."
        log "Strimzi secret ${name} is ready."
    done <"${NAMES_FILE}"
}

# The chart's service.kafka.connection shape: brokers, user, password.
create_fulfillment_connection_secret() {
    local password_file="${WORK_DIR}/${FULFILLMENT_USER}.password"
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
}

copy_metering_secrets() {
    local name
    while IFS= read -r name; do
        if [[ -z "${name}" ]]; then
            continue
        fi
        # The fulfillment user's secret becomes the connection secret
        # above; every other user is copied verbatim.
        if [[ "${name}" == "${FULFILLMENT_USER}" ]]; then
            continue
        fi
        copy_secret_verbatim "${KAFKA_NAMESPACE}" "${name}" "${VCLUSTER_KAFKA_NAMESPACE}"
    done <"${NAMES_FILE}"
}

# Discover the run's KafkaUsers by the run-identity label applied at create time.
run_kafka_users() {
    outer_kubectl -n "${KAFKA_NAMESPACE}" get kafkauser \
        -l "${INSTANCE_LABEL_KEY}=${RUN}" -o name \
        || die "Cannot list KafkaUsers labelled ${INSTANCE_LABEL_KEY}=${RUN} in ${KAFKA_NAMESPACE}."
}

# Exit 0 when WAITING_KIND/WAITING_NAME is gone from the Kafka namespace;
# a probe failure other than NotFound fails the delete rather than passing
# for successful deletion.
outer_resource_absent() {
    local output
    if output="$(outer_kubectl -n "${KAFKA_NAMESPACE}" get "${WAITING_KIND}" "${WAITING_NAME}" -o name 2>&1)"; then
        return 1
    fi
    [[ "${output}" == *"NotFound"* ]] \
        || die "Cannot read ${WAITING_KIND}/${WAITING_NAME} in namespace ${KAFKA_NAMESPACE}: ${output}"
}

delete_users() {
    local users name
    users="$(run_kafka_users | sed '/^$/d')"
    if [[ -z "${users}" ]]; then
        log "No KafkaUsers labelled ${INSTANCE_LABEL_KEY}=${RUN} in namespace ${KAFKA_NAMESPACE}; nothing to delete."
        return 0
    fi
    local -a names=()
    while IFS= read -r name; do
        if [[ -n "${name}" ]]; then
            names+=("${name##*/}")
        fi
    done <<<"${users}"

    # Users first: while one exists, the Strimzi operator recreates its secret.
    for name in "${names[@]}"; do
        outer_kubectl -n "${KAFKA_NAMESPACE}" delete kafkauser "${name}" --ignore-not-found \
            || die "Cannot delete KafkaUser ${name} from namespace ${KAFKA_NAMESPACE}."
    done
    for name in "${names[@]}"; do
        WAITING_KIND=kafkauser
        WAITING_NAME="${name}"
        retry_until 300 5 outer_resource_absent \
            || die "KafkaUser ${name} did not disappear from ${KAFKA_NAMESPACE} within 300s."
    done
    # Strimzi removes each secret with its user; this catches one left behind
    # by a broken operator.
    for name in "${names[@]}"; do
        outer_kubectl -n "${KAFKA_NAMESPACE}" delete secret "${name}" --ignore-not-found \
            || die "Cannot delete the leftover secret ${name} from namespace ${KAFKA_NAMESPACE}."
    done
    log "Deleted the KafkaUsers and Strimzi secrets of run ${RUN} from namespace ${KAFKA_NAMESPACE}."
}

delete_topics() {
    # The run's pre-created event topics, deleted through their CRs: the
    # operator deprovisions each topic. This replaces the hand-written
    # admin sweep against the TLS+SCRAM listener (three drifted facts in
    # two attempts: the listener port, the protocol, the certificate
    # authority -- live-verified).
    local topics count
    topics="$(outer_kubectl -n "${KAFKA_NAMESPACE}" get kafkatopics \
        -l "${INSTANCE_LABEL_KEY}=${RUN}" --no-headers 2>/dev/null)" \
        || die "Cannot list the KafkaTopics labelled ${INSTANCE_LABEL_KEY}=${RUN} in ${KAFKA_NAMESPACE}."
    if [[ -z "${topics}" ]]; then
        log "No KafkaTopics labelled ${INSTANCE_LABEL_KEY}=${RUN} in namespace ${KAFKA_NAMESPACE}; nothing to delete."
        return 0
    fi
    count="$(grep -c . <<<"${topics}")"
    outer_kubectl -n "${KAFKA_NAMESPACE}" delete kafkatopic \
        -l "${INSTANCE_LABEL_KEY}=${RUN}" \
        || die "Cannot delete the KafkaTopics labelled ${INSTANCE_LABEL_KEY}=${RUN} from ${KAFKA_NAMESPACE}."
    # Fail loudly on a survivor: the topic CRs are the run's share, and
    # a survivor is the stale-stream inheritance the deletion exists to
    # close. Auto-created topics of undeclared tenants carry no CR and
    # are not visible here; the declared set covers the suites' tenants.
    local survivors
    survivors="$(outer_kubectl -n "${KAFKA_NAMESPACE}" get kafkatopics \
        -l "${INSTANCE_LABEL_KEY}=${RUN}" --no-headers 2>/dev/null)" \
        || die "Cannot verify the KafkaTopic deletion for run ${RUN}."
    [[ -z "${survivors}" ]] \
        || die "KafkaTopics of run ${RUN} still present in ${KAFKA_NAMESPACE} after deletion."
    log "Deleted ${count} KafkaTopic(s) of run ${RUN} from namespace ${KAFKA_NAMESPACE} of the outer cluster."
}

main() {
    parse_args "$@"
    VCLUSTER_OUT_DIR="${VCLUSTER_OUT_DIR:-${INSTALLER_DIR}/.vcluster-runs/${RUN}}"
    case "${ACTION}" in
        # Topics first: their deletion goes through the operator, but a
        # consistent order keeps the phases' failure modes separable.
        create) create_users ;;
        delete) delete_topics; delete_users ;;
    esac
}

main "$@"
