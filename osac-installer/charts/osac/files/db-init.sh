#!/bin/bash
set -euo pipefail

echo "Creating per-instance databases for prefix '${INSTANCE_PREFIX}'..."

SERVICE_DB="${INSTANCE_PREFIX}_service"
METERING_DB="${INSTANCE_PREFIX}_metering"
AUDIT_CONSUMER_ROLE="${INSTANCE_PREFIX}_audit_consumer"
AUDIT_API_READER_ROLE="${INSTANCE_PREFIX}_audit_api_reader"

for db in "$SERVICE_DB" "$METERING_DB"; do
    echo "Ensuring role and database: ${db}"
    psql -v ON_ERROR_STOP=1 -d postgres <<SQL
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='${db}') THEN
    CREATE ROLE ${db} LOGIN;
    RAISE NOTICE 'Created role ${db}';
  ELSE
    RAISE NOTICE 'Role ${db} already exists';
  END IF;
END \$\$;

SELECT 'CREATE DATABASE ${db} OWNER ${db}'
  WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname='${db}')
\gexec
SQL
done

psql -v ON_ERROR_STOP=1 -d postgres <<SQL
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='${AUDIT_CONSUMER_ROLE}') THEN
    CREATE ROLE ${AUDIT_CONSUMER_ROLE} LOGIN;
    RAISE NOTICE 'Created role ${AUDIT_CONSUMER_ROLE}';
  ELSE
    RAISE NOTICE 'Role ${AUDIT_CONSUMER_ROLE} already exists';
  END IF;
END \$\$;

GRANT CONNECT ON DATABASE ${SERVICE_DB} TO ${AUDIT_CONSUMER_ROLE};

-- Migrations grant audit SELECT to this role, so it must exist before the
-- service starts. This hook runs on both install and upgrade.
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='${AUDIT_API_READER_ROLE}') THEN
    CREATE ROLE ${AUDIT_API_READER_ROLE} NOLOGIN;
    RAISE NOTICE 'Created role ${AUDIT_API_READER_ROLE}';
  ELSE
    RAISE NOTICE 'Role ${AUDIT_API_READER_ROLE} already exists';
  END IF;
END \$\$;

GRANT ${AUDIT_API_READER_ROLE} TO ${SERVICE_DB};

-- The fulfillment-service migrations (20261220161535,
-- 20261223161055, baked into the image) grant to the FIXED role names
-- osac_audit_consumer / osac_audit_api_reader; with a run instanceId the
-- prefixed names above do not match and every migration aborts. Roles are
-- cluster-wide on the shared PostgreSQL, so runs share these two names;
-- the grants themselves are per-database and stay run-scoped. Isolation
-- hardening for these two roles is a follow-up.
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='osac_audit_consumer') THEN
    CREATE ROLE osac_audit_consumer LOGIN;
    RAISE NOTICE 'Created role osac_audit_consumer';
  END IF;
END \$\$;

GRANT CONNECT ON DATABASE ${SERVICE_DB} TO osac_audit_consumer;

DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='osac_audit_api_reader') THEN
    CREATE ROLE osac_audit_api_reader NOLOGIN;
    RAISE NOTICE 'Created role osac_audit_api_reader';
  END IF;
END \$\$;

GRANT osac_audit_api_reader TO ${SERVICE_DB};
SQL

echo "Database initialization complete."
