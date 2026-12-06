#!/usr/bin/env bash
# kafka-topics.sh -- delete one run's topics from the shared outer Strimzi
# Kafka (OSAC-8709). The chart derives every run's event topics from
# global.eventTopicPrefix (<run>.events.), and the broker auto-creates
# them on first produce; nothing removed them, so a same-named rerun
# started on its predecessor's message streams. The lab validates fresh
# installations: the topics are the run's share of the shared Kafka,
# exactly like the KafkaUsers the down flow already removes.
#
# The shared Kafka's single listener is TLS (9093) with SCRAM-SHA-512:
# the admin tools need credentials and a truststore. A temporary
# per-run KafkaUser provides the credentials; the broker pod's own
# cluster CA provides the truststore. Every command's exit is checked:
# an unreachable broker or a failed deletion fails the phase loudly --
# a first version piped the listing through `|| true` and reported a
# successful no-op while the broker was unreachable (live-verified:
# two runs "completed" their teardown with every topic intact).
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
# kafka.clusterName/clusterNamespace defaults) and its TLS listener.
KAFKA_NAMESPACE="osac-kafka"
KAFKA_CLUSTER="osac-kafka"
KAFKA_BOOTSTRAP="localhost:9093"
SWEEPER_USER_SUFFIX="-topic-sweeper"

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

# A temporary SCRAM KafkaUser for this teardown: the run's own users are
# deleted by the kafka-users phase, which may already have run. The
# sweeper is removed again at the end of the delete.
ensure_sweeper_user() {
    local user="${RUN}${SWEEPER_USER_SUFFIX}" attempt
    outer_kubectl -n "${KAFKA_NAMESPACE}" apply -f - >/dev/null <<EOF
apiVersion: kafka.strimzi.io/v1beta2
kind: KafkaUser
metadata:
  name: ${user}
  namespace: ${KAFKA_NAMESPACE}
  labels:
    strimzi.io/cluster: ${KAFKA_CLUSTER}
spec:
  authentication:
    type: scram-sha-512
EOF
    for attempt in $(seq 1 30); do
        outer_kubectl -n "${KAFKA_NAMESPACE}" get secret "${user}" >/dev/null 2>&1 && return 0
        sleep 5
    done
    die "The temporary KafkaUser ${user} did not materialize within 150s."
}

remove_sweeper_user() {
    outer_kubectl -n "${KAFKA_NAMESPACE}" delete kafkauser "${RUN}${SWEEPER_USER_SUFFIX}" --ignore-not-found >/dev/null
}

# Run a kafka-topics.sh invocation inside a broker pod, authenticated
# through the temporary user and the pod's own cluster CA. The client
# config is written by a first exec; the admin calls run as direct
# execs so every step is observable and exit-checked.
write_client_config() {
    local pod user password ca_password
    pod="$(kafka_pod)"
    user="${RUN}${SWEEPER_USER_SUFFIX}"
    password="$(outer_kubectl -n "${KAFKA_NAMESPACE}" get secret "${user}" \
        -o jsonpath='{.data.password}' | base64 -d)"
    [[ -n "${password}" ]] \
        || die "The secret of KafkaUser ${user} has an empty password."
    ca_password="$(outer_kubectl -n "${KAFKA_NAMESPACE}" exec "${pod}" -- \
        cat /opt/kafka/cluster-ca-certs/ca.password)"
    [[ -n "${ca_password}" ]] \
        || die "The broker pod exposes an empty cluster CA password."
    outer_kubectl -n "${KAFKA_NAMESPACE}" exec -i "${pod}" -- \
        bash -s "${RUN}" "${user}" "${password}" "${ca_password}" <<'PODEOF'
set -euo pipefail
run="$1"; user="$2"; password="$3"; ca_password="$4"
props="/tmp/topic-sweeper-${run}.properties"
{
    echo "security.protocol=SSL"
    echo "sasl.mechanism=SCRAM-SHA-512"
    printf 'sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="%s" password="%s";\n' "${user}" "${password}"
    echo "ssl.truststore.location=/opt/kafka/cluster-ca-certs/ca.p12"
    echo "ssl.truststore.password=${ca_password}"
} >"${props}"
PODEOF
}

kafka_admin() {
    local pod
    pod="$(kafka_pod)"
    outer_kubectl -n "${KAFKA_NAMESPACE}" exec "${pod}" -- \
        bin/kafka-topics.sh \
        --command-config "/tmp/topic-sweeper-${RUN}.properties" \
        --bootstrap-server "${KAFKA_BOOTSTRAP}" "$@"
}

# The run's topics: everything under the run's prefix. Run ids are
# validated (^[a-z0-9]{1,12}$), so the prefix cannot match another run's
# topics (the dot terminates the id).
list_run_topics() {
    local listing
    listing="$(kafka_admin --list)" \
        || die "Cannot list the topics of the shared Kafka: the broker is unreachable or the sweeper credentials are rejected."
    grep "^${RUN}\." <<<"${listing}" || true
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
        kafka_admin --delete --topic "${topic}" \
            || die "Cannot delete Kafka topic ${topic}."
    done <<<"${topics}"
}

# Fail loudly when any topic survives: a survivor is the stale-stream
# inheritance this script exists to close. The listing itself must
# succeed here too -- an unreachable broker must not read as "clean".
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
            ensure_sweeper_user
            # The sweeper must not survive a failed deletion: every exit
            # path below removes it.
            write_client_config
            delete_run_topics
            verify_run_topics_gone
            remove_sweeper_user
            ;;
    esac
}

main "$@"
