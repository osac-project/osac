#!/usr/bin/env bash
# kafka-topics.sh -- delete one run's topics from the shared outer Strimzi
# Kafka (OSAC-8709). Thin wrapper: the sweep itself is kafka_topics.py, a
# typed PEP 723 script (uv run --script resolves its pinned dependency)
# that authenticates against the TLS+SCRAM listener through a port-forward,
# the cluster CA and a temporary KafkaUser -- the broker pods expose no
# truststore files, so in-pod admin tooling cannot be authenticated.
#
# Usage:
#   REMOTE_KUBECONFIG=<outer cluster> kafka-topics.sh delete <run>
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

parse_create_delete "$@"
require_remote_kubeconfig
command -v uv >/dev/null 2>&1 \
    || die "uv is not installed or not in PATH; it runs the typed topic sweep (uv run --script resolves its pinned dependency)."

exec uv run --script "${SCRIPT_DIR}/kafka_topics.py" "${ACTION}" "${RUN}"
