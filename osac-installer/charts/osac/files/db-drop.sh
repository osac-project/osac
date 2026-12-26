#!/bin/bash
set -euo pipefail

echo "Dropping per-instance databases for prefix '${INSTANCE_PREFIX}'..."

SERVICE_DB="${INSTANCE_PREFIX}_service"
METERING_DB="${INSTANCE_PREFIX}_metering"
AUDIT_CONSUMER_ROLE="${INSTANCE_PREFIX}_audit_consumer"
AUDIT_API_READER_ROLE="${INSTANCE_PREFIX}_audit_api_reader"

for db in "$SERVICE_DB" "$METERING_DB"; do
    echo "Dropping database and role: ${db}"
    # WITH (FORCE): a live connection from a not-yet-deleted workload
    # must not wedge the drop; teardown order is not a guarantee worth
    # depending on.
    psql -v ON_ERROR_STOP=1 -d postgres -c "DROP DATABASE IF EXISTS ${db} WITH (FORCE)"
    psql -v ON_ERROR_STOP=1 -d postgres -c "DROP ROLE IF EXISTS ${db}"
done

# db-init creates these two roles alongside the databases; they are
# cluster-wide and would otherwise survive every uninstall. The consumer
# role is a LOGIN, so leftovers are live credentials on the shared
# PostgreSQL, not just clutter.
for role in "$AUDIT_CONSUMER_ROLE" "$AUDIT_API_READER_ROLE"; do
    echo "Dropping role: ${role}"
    psql -v ON_ERROR_STOP=1 -d postgres -c "DROP ROLE IF EXISTS ${role}"
done

# Fail loudly when either database survives: a silent survivor is
# exactly the stale-inheritance bug this hook exists to close (db-init
# recreates idempotently, so the next same-named run would inherit the
# previous incarnation's state).
survivors="$(psql -v ON_ERROR_STOP=1 -d postgres -tAc \
    "SELECT 1 FROM pg_database WHERE datname IN ('${SERVICE_DB}', '${METERING_DB}')")"
if [[ -n "${survivors}" ]]; then
    echo "ERROR: databases still present in the shared PostgreSQL: ${SERVICE_DB}, ${METERING_DB}" >&2
    exit 1
fi

# Same check for the audit roles.
role_survivors="$(psql -v ON_ERROR_STOP=1 -d postgres -tAc \
    "SELECT 1 FROM pg_roles WHERE rolname IN ('${AUDIT_CONSUMER_ROLE}', '${AUDIT_API_READER_ROLE}')")"
if [[ -n "${role_survivors}" ]]; then
    echo "ERROR: roles still present in the shared PostgreSQL: ${AUDIT_CONSUMER_ROLE}, ${AUDIT_API_READER_ROLE}" >&2
    exit 1
fi

echo "Database teardown complete."
