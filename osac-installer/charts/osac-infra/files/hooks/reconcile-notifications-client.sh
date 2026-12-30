#!/usr/bin/env bash
set -euo pipefail

# Reconciles the osac-notifications Keycloak client on realms that already
# exist. Keycloak's --import-realm skips existing realms, so a realm created
# before this client was added to the bundled realm.json never imports it
# (the import-strategy env vars do not change this on Keycloak 26). Fresh
# installs import the client with the realm; this hook covers upgrades,
# sharing the reconcile machinery (keycloak_curl, the admin-token fetch,
# reconcile_client) with reconcile-aap-reader-client.sh through
# ensure-keycloak-client-secret.sh:
#   1. upsert the client definition from realm.json with the stored secret.
# The client's authorization is bound to its verified token identity
# (issuer, client and audience claims) by the fulfillment-service evaluator,
# so no Keycloak realm role or role mapping is provisioned here.
# Idempotent: on a fresh install every step reconciles to the imported state.

# shellcheck source=ensure-keycloak-client-secret.sh
source "$(dirname "${BASH_SOURCE[0]}")/ensure-keycloak-client-secret.sh"

KEYCLOAK_URL=https://keycloak:443
KEYCLOAK_CA_FILE=/etc/keycloak/ca/ca.crt
KEYCLOAK_ADMIN_DIR=/etc/keycloak/admin
REALM_ADMIN_URL="${KEYCLOAK_URL}/admin/realms/osac"
CLIENTS_URL="${REALM_ADMIN_URL}/clients"
REALM_RAW_PATH="${REALM_RAW_PATH:-/realm-raw/realm.json}"
CLIENT_ID=osac-notifications
JSON_HELPER="$(dirname "${BASH_SOURCE[0]}")/keycloak-json.py"

echo "Waiting for Keycloak to be ready..."
for i in $(seq 1 60); do
    if keycloak_curl "${KEYCLOAK_URL}/realms/osac" >/dev/null; then
        echo "Keycloak is ready"
        break
    fi
    [[ $i -eq 60 ]] && { echo "ERROR: Keycloak not ready after 300s" >&2; exit 1; }
    sleep 5
done

NOTIFICATIONS_SECRET=$(ensure_notifications_secret keycloak)
[[ -n "${NOTIFICATIONS_SECRET}" ]] || { echo "ERROR: keycloak-client-secrets is missing the ${CLIENT_ID} key" >&2; exit 1; }

admin_token=$(fetch_keycloak_admin_token)

reconcile_client "${CLIENT_ID}" "${NOTIFICATIONS_SECRET}"

echo "${CLIENT_ID} Keycloak client reconciled"
