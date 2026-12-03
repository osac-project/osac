#!/usr/bin/env bash
set -euo pipefail

CERT_DIR="${KEYCLOAK_DATABASE_CERT_DIR:-/cert}"
KEY_FILE=/tmp/keycloak-database-client.key
cp "${CERT_DIR}/tls.key" "${KEY_FILE}"
chmod 0600 "${KEY_FILE}"

connection="host=keycloak-database port=5432 dbname=keycloak user=keycloak sslmode=verify-full sslrootcert=${CERT_DIR}/ca.crt sslcert=${CERT_DIR}/tls.crt sslkey=${KEY_FILE} connect_timeout=5"
query() {
    psql "${connection}" --no-psqlrc --no-align --tuples-only --set=ON_ERROR_STOP=1 --command "$1"
}

realm_table_exists=""
MAX_ATTEMPTS=24
for attempt in $(seq 1 "${MAX_ATTEMPTS}"); do
    if realm_table_exists=$(query "SELECT to_regclass('public.realm') IS NOT NULL" 2>/dev/null); then
        break
    fi
    if [[ "${attempt}" -eq "${MAX_ATTEMPTS}" ]]; then
        echo "ERROR: could not inspect the Keycloak database; refusing to publish a new admin credential" >&2
        exit 1
    fi
    sleep 5
done

if [[ "${realm_table_exists}" != t ]]; then
    echo "Keycloak realm table is absent; allowing first-install retry"
    exit 0
fi

master_realm_exists=$(query "SELECT EXISTS (SELECT 1 FROM realm WHERE name = 'master')") || {
    echo "ERROR: could not determine whether the Keycloak master realm exists; refusing to publish a new admin credential" >&2
    exit 1
}
if [[ "${master_realm_exists}" == t ]]; then
    echo "ERROR: the Keycloak master realm exists but keycloak-admin-credentials is missing. Restore the known admin credential Secret or complete Keycloak admin recovery before retrying." >&2
    exit 1
fi

echo "Keycloak master realm is absent; allowing first-install retry"
