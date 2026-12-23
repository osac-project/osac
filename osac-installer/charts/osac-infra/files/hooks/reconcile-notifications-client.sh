#!/usr/bin/env bash
set -euo pipefail

# Reconciles the osac-notifications Keycloak client on realms that already
# exist. Keycloak's --import-realm skips existing realms, so a realm created
# before this client was added to the bundled realm.json never imports it
# (the import-strategy env vars do not change this on Keycloak 26). Fresh
# installs import the client with the realm; this hook covers upgrades, and
# mirrors reconcile-aap-reader-client.sh:
#   1. upsert the client definition from realm.json with the stored secret,
#   2. create the osac-notifications realm role if it is missing,
#   3. grant that role to the client's service-account user.
# Idempotent: on a fresh install every step reconciles to the imported state.

# shellcheck source=ensure-keycloak-client-secret.sh
source "$(dirname "${BASH_SOURCE[0]}")/ensure-keycloak-client-secret.sh"

KEYCLOAK_URL=https://keycloak:443
KEYCLOAK_CA_FILE=/etc/keycloak/ca/ca.crt
KEYCLOAK_ADMIN_DIR=/etc/keycloak/admin
REALM_ADMIN_URL="${KEYCLOAK_URL}/admin/realms/osac"
CLIENTS_URL="${REALM_ADMIN_URL}/clients"
ROLES_URL="${REALM_ADMIN_URL}/roles"
REALM_RAW_PATH="${REALM_RAW_PATH:-/realm-raw/realm.json}"
CLIENT_ID=osac-notifications
ROLE_NAME=osac-notifications
JSON_HELPER="$(dirname "${BASH_SOURCE[0]}")/keycloak-json.py"

keycloak_json() {
    python3 "${JSON_HELPER}" "$@"
}

keycloak_curl() {
    curl --fail --silent --show-error --cacert "${KEYCLOAK_CA_FILE}" \
        --connect-timeout 10 --max-time 30 "$@"
}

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

admin_token=$(
    keycloak_curl "${KEYCLOAK_URL}/realms/master/protocol/openid-connect/token" \
        --data 'grant_type=password' --data 'client_id=admin-cli' \
        --data-urlencode "username@${KEYCLOAK_ADMIN_DIR}/admin-username" \
        --data-urlencode "password@${KEYCLOAK_ADMIN_DIR}/admin-password" \
        | keycloak_json access-token
)
keycloak_admin() {
    keycloak_curl --header @<(printf 'Authorization: Bearer %s\n' "${admin_token}") "$@"
}

reconcile_client() {
    local client_id="$1"
    local client_secret="$2"
    local client_definition client_uuid method url

    client_definition=$(keycloak_json client-definition "${REALM_RAW_PATH}" "${client_id}")

    client_uuid=$(
        keycloak_admin --get "${CLIENTS_URL}" \
            --data-urlencode "clientId=${client_id}" --data 'exact=true' \
            | keycloak_json client-id "${client_id}"
    )
    method=POST
    url="${CLIENTS_URL}"
    if [[ -n "${client_uuid}" ]]; then
        method=PUT
        url="${CLIENTS_URL}/${client_uuid}"
    fi

    echo "Reconciling Keycloak client ${client_id}..."
    printf '%s' "${client_secret}" \
        | keycloak_json set-secret "${client_definition}" \
        | keycloak_admin --request "${method}" "${url}" \
            --header 'Content-Type: application/json' --data-binary @- >/dev/null

    # Creation applies the scope lists from the representation. Keycloak's
    # client update API ignores those lists, so reconcile existing associations separately.
    if [[ -n "${client_uuid}" ]]; then
        local realm_scopes default_scopes optional_scopes scope_changes
        realm_scopes=$(keycloak_admin "${REALM_ADMIN_URL}/client-scopes")
        default_scopes=$(keycloak_admin "${url}/default-client-scopes")
        optional_scopes=$(keycloak_admin "${url}/optional-client-scopes")
        scope_changes=$(keycloak_json scope-changes \
            "${client_definition}" "${realm_scopes}" "${default_scopes}" "${optional_scopes}")
        if [[ -n "${scope_changes}" ]]; then
            while read -r change_method kind scope_id; do
                keycloak_admin --request "${change_method}" "${url}/${kind}-client-scopes/${scope_id}"
            done <<<"${scope_changes}"
        fi
    fi
}

ensure_realm_role() {
    local role_name="$1"
    local role_definition
    if keycloak_admin --get "${ROLES_URL}/${role_name}" >/dev/null; then
        echo "Realm role ${role_name} already exists"
        return 0
    fi
    role_definition=$(keycloak_json role-definition "${REALM_RAW_PATH}" "${role_name}")
    keycloak_admin --request POST "${ROLES_URL}" \
        --header 'Content-Type: application/json' --data-binary @- <<<"${role_definition}" >/dev/null
    echo "Realm role ${role_name} created"
}

grant_service_account_role() {
    local client_uuid="$1"
    local role_name="$2"
    local user_id current_mappings role
    user_id=$(keycloak_admin --get "${CLIENTS_URL}/${client_uuid}/service-account-user" | keycloak_json user-id)
    current_mappings=$(keycloak_admin --get "${REALM_ADMIN_URL}/users/${user_id}/role-mappings/realm")
    if printf '%s' "${current_mappings}" | keycloak_json has-realm-role "${role_name}"; then
        echo "The ${CLIENT_ID} service account already has the ${role_name} role"
        return 0
    fi
    role=$(keycloak_admin --get "${ROLES_URL}/${role_name}")
    printf '[%s]' "${role}" | keycloak_admin --request POST \
        "${REALM_ADMIN_URL}/users/${user_id}/role-mappings/realm" \
        --header 'Content-Type: application/json' --data-binary @- >/dev/null
    echo "Granted the ${role_name} role to the ${CLIENT_ID} service account"
}

reconcile_client "${CLIENT_ID}" "${NOTIFICATIONS_SECRET}"

client_uuid=$(
    keycloak_admin --get "${CLIENTS_URL}" \
        --data-urlencode "clientId=${CLIENT_ID}" --data 'exact=true' \
        | keycloak_json client-id "${CLIENT_ID}"
)
[[ -n "${client_uuid}" ]] || { echo "ERROR: ${CLIENT_ID} client not found after reconcile" >&2; exit 1; }

ensure_realm_role "${ROLE_NAME}"
grant_service_account_role "${client_uuid}" "${ROLE_NAME}"

echo "${CLIENT_ID} Keycloak client reconciled"
