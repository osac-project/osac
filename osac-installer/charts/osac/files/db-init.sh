#!/bin/bash
set -euo pipefail

echo "Creating per-instance databases for prefix '${INSTANCE_PREFIX}'..."

SERVICE_DB="${INSTANCE_PREFIX}_service"
METERING_DB="${INSTANCE_PREFIX}_metering"
AUDIT_CONSUMER_ROLE="${INSTANCE_PREFIX}_audit_consumer"
AUDIT_API_READER_ROLE="${INSTANCE_PREFIX}_audit_api_reader"
NOTIFICATIONS_ROLE="${INSTANCE_PREFIX}_notifications"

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
SQL

# The notifications service shares the fulfillment service database with
# its own limited login role; the table grants live in a fulfillment
# migration, like the audit consumer's.
psql -v ON_ERROR_STOP=1 -d postgres <<SQL
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='${NOTIFICATIONS_ROLE}') THEN
    CREATE ROLE ${NOTIFICATIONS_ROLE} LOGIN;
    RAISE NOTICE 'Created role ${NOTIFICATIONS_ROLE}';
  ELSE
    RAISE NOTICE 'Role ${NOTIFICATIONS_ROLE} already exists';
  END IF;
END \$\$;

GRANT CONNECT ON DATABASE ${SERVICE_DB} TO ${NOTIFICATIONS_ROLE};
SQL

echo "Database initialization complete."
