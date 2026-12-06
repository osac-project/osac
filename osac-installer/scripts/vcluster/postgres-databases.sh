#!/usr/bin/env bash
# postgres-databases.sh -- drop one run's databases from the shared outer
# PostgreSQL (OSAC-8709). The chart's db-init hook creates <run>_service
# and <run>_metering idempotently (WHERE NOT EXISTS) in the shared
# postgres, and nothing else ever removes them: a same-named rerun on the
# shared outer cluster inherits the previous incarnation's database --
# stale tenants whose Keycloak organizations the fresh realm lacks. The
# e2e fixtures' tenant bootstrap then answers AlreadyExists and never
# creates the IdP side, and every suite fixture times out on the missing
# organization (live-verified: run b02 inherited tenant1/tenant2 from an
# afternoon suite; a fresh-from-scratch run failed 100% of its tests on
# exactly this). The databases are the run's share of the shared service,
# exactly like the Keycloak realm and the KafkaUsers the down flow
# already removes.
#
# The shared PostgreSQL's namespace and deployment on the outer cluster
# (the installer's infra profile owns them; the chart's dbInit.host
# default points at the same instance).
#
# Usage:
#   REMOTE_KUBECONFIG=<outer cluster> postgres-databases.sh delete <run>
#
# create is a no-op: the chart's db-init hook owns database creation
# inside the install, idempotently and with the chart's TLS credentials.
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# The shared PostgreSQL on the outer cluster.
POSTGRES_NAMESPACE="osac-infra"
POSTGRES_RESOURCE="deployment/postgres"

ACTION=""
RUN=""

# Run ids are validated (^[a-z0-9]{1,12}$), so interpolation into the SQL
# below cannot break out of the identifier.
drop_run_databases() {
    local db rc=0
    for db in "${RUN}_service" "${RUN}_metering"; do
        echo "Dropping database and role '${db}' from the shared PostgreSQL..."
        # WITH (FORCE): a live connection from a not-yet-deleted workload
        # must not wedge the drop; the down flow deletes the workloads
        # first, but teardown order is not a guarantee worth depending on.
        outer_kubectl -n "${POSTGRES_NAMESPACE}" exec "${POSTGRES_RESOURCE}" -- \
            psql -U postgres -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS ${db} WITH (FORCE)" \
            || { echo "[x] Cannot drop database ${db}." >&2; rc=1; continue; }
        outer_kubectl -n "${POSTGRES_NAMESPACE}" exec "${POSTGRES_RESOURCE}" -- \
            psql -U postgres -v ON_ERROR_STOP=1 -c "DROP ROLE IF EXISTS ${db}" \
            || { echo "[x] Cannot drop role ${db}." >&2; rc=1; }
    done
    return "${rc}"
}

# Fail loudly when either database survives: a silent survivor is exactly
# the stale-inheritance bug this script exists to close.
verify_run_databases_gone() {
    local db survivors=""
    for db in "${RUN}_service" "${RUN}_metering"; do
        if outer_kubectl -n "${POSTGRES_NAMESPACE}" exec "${POSTGRES_RESOURCE}" -- \
            psql -U postgres -tAc "SELECT 1 FROM pg_database WHERE datname='${db}'" \
            | grep -q 1; then
            survivors="${survivors} ${db}"
        fi
    done
    [[ -z "${survivors}" ]] \
        || die "Databases still present in the shared PostgreSQL:${survivors}."
    echo "[+] Databases of run ${RUN} are gone from the shared PostgreSQL."
}

main() {
    parse_create_delete "$@"
    require_remote_kubeconfig

    case "${ACTION}" in
        create)
            # The chart's db-init hook creates the databases inside the
            # install; nothing to do here, and doing it here would
            # duplicate the chart's TLS-authenticated path.
            echo "[+] Database creation is the chart's db-init hook's job; nothing to do."
            ;;
        delete)
            drop_run_databases
            verify_run_databases_gone
            ;;
    esac
}

main "$@"
