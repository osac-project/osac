#!/usr/bin/env bash
set -euo pipefail

# Reconciles the osac-aap-secret-reader Keycloak client on realms that
# already exist: upserts the client definition from realm.json with the
# stored secret, through the machinery shared with
# reconcile-notifications-client.sh in ensure-keycloak-client-secret.sh.

# shellcheck source=ensure-keycloak-client-secret.sh
source "$(dirname "${BASH_SOURCE[0]}")/ensure-keycloak-client-secret.sh"

KEYCLOAK_URL=https://keycloak:443
KEYCLOAK_CA_FILE=/etc/keycloak/ca/ca.crt
KEYCLOAK_ADMIN_DIR=/etc/keycloak/admin
REALM_ADMIN_URL="${KEYCLOAK_URL}/admin/realms/osac"
CLIENTS_URL="${REALM_ADMIN_URL}/clients"
REALM_RAW_PATH="${REALM_RAW_PATH:-/realm-raw/realm.json}"
JSON_HELPER="$(dirname "${BASH_SOURCE[0]}")/keycloak-json.py"

AAP_READER_SECRET=$(ensure_aap_reader_secret keycloak)
admin_token=$(fetch_keycloak_admin_token)

reconcile_client osac-aap-secret-reader "${AAP_READER_SECRET}"
