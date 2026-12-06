#!/usr/bin/env bash
# kafka-topics.sh -- delete one run's topics from the shared outer Strimzi
# Kafka (OSAC-8709). The chart derives every run's event topics from
# global.eventTopicPrefix (<run>.events.), and the broker auto-creates
# them on first produce; nothing removed them, so a same-named rerun
# started on its predecessor's message streams. The lab validates fresh
# installations: the topics are the run's share of the shared Kafka,
# exactly like the KafkaUsers the down flow already removes.
#
# Usage:
#   REMOTE_KUBECONFIG=<outer cluster> kafka-topics.sh delete <run>
#
# create is a no-op: the broker creates the topics on first use, and the
# per-run KafkaUsers (kafka-users.sh) are the only provisioned objects.
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# The shared Strimzi Kafka on the outer cluster (the chart's
# kafka.clusterName/clusterNamespace defaults).
KAFKA_NAMESPACE="osac-kafka"
KAFKA_CLUSTER="osac-kafka"

ACTION=""
RUN=""

# One Strimzi Kafka broker pod of the shared cluster, ready to run the
# bundled admin tools against the local listener.
kafka_pod() {
    local pod
    pod="$(outer_kubectl -n "${KAFKA_NAMESPACE}" get pods \
        -l "strimzi.io/name=${KAFKA_CLUSTER}-kafka" \
        -o 'go-template={{range .items}}{{.metadata.name}}{{"\n"}}{{end}}' | head -n 1)"
    [[ -n "${pod}" ]] \
        || die "No broker pod of Kafka cluster ${KAFKA_CLUSTER} in ${KAFKA_NAMESPACE} on the outer cluster."
    echo "${pod}"
}

kafka_admin() {
    local pod tool_args
    pod="$(kafka_pod)"
    outer_kubectl -n "${KAFKA_NAMESPACE}" exec "${pod}" -- \
        bin/"$1" --bootstrap-server localhost:9092 "${@:2}"
}

# The run's topics: everything under the run's prefix. Run ids are
# validated (^[a-z0-9]{1,12}$), so the prefix cannot match another run's
# topics (a different run id never extends this one: the next character
# after a shorter id is a letter or digit, and <run>. is terminated by
# the dot).
list_run_topics() {
    kafka_admin kafka-topics.sh --list | grep "^${RUN}\." || true
}

delete_run_topics() {
    local topic topics
    topics="$(list_run_topics)"
    if [[ -z "${topics}" ]]; then
        echo "[+] Run ${RUN} has no topics in the shared Kafka."
        return 0
    fi
    while IFS= read -r topic; do
        [[ -n "${topic}" ]] || continue
        echo "Deleting Kafka topic '${topic}'..."
        kafka_admin kafka-topics.sh --delete --topic "${topic}" \
            || die "Cannot delete Kafka topic ${topic}."
    done <<<"${topics}"
}

# Fail loudly when any topic survives: a survivor is the stale-stream
# inheritance this script exists to close.
verify_run_topics_gone() {
    local survivors
    survivors="$(list_run_topics)"
    [[ -z "${survivors}" ]] \
        || die "Topics still present in the shared Kafka:${survivors//$'\n'/ }."
    echo "[+] Topics of run ${RUN} are gone from the shared Kafka."
}

main() {
    parse_create_delete "$@"
    require_remote_kubeconfig

    case "${ACTION}" in
        create)
            echo "[+] Topic creation is the broker's job on first use; nothing to do."
            ;;
        delete)
            delete_run_topics
            verify_run_topics_gone
            ;;
    esac
}

main "$@"
