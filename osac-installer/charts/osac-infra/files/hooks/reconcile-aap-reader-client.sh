#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=ensure-keycloak-client-secret.sh
source "$(dirname "${BASH_SOURCE[0]}")/ensure-keycloak-client-secret.sh"

KEYCLOAK_URL=https://keycloak:443
KEYCLOAK_CA_FILE=/etc/keycloak/ca/ca.crt
KEYCLOAK_ADMIN_DIR=/etc/keycloak/admin
REALM_ADMIN_URL="${KEYCLOAK_URL}/admin/realms/osac"
CLIENTS_URL="${REALM_ADMIN_URL}/clients"
REALM_RAW_PATH="${REALM_RAW_PATH:-/realm-raw/realm.json}"

keycloak_curl() {
    curl --fail --silent --show-error --cacert "${KEYCLOAK_CA_FILE}" \
        --connect-timeout 10 --max-time 30 "$@"
}

AAP_READER_SECRET=$(ensure_aap_reader_secret keycloak)
admin_token=$(
    keycloak_curl "${KEYCLOAK_URL}/realms/master/protocol/openid-connect/token" \
        --data 'grant_type=password' --data 'client_id=admin-cli' \
        --data-urlencode "username@${KEYCLOAK_ADMIN_DIR}/admin-username" \
        --data-urlencode "password@${KEYCLOAK_ADMIN_DIR}/admin-password" \
        | jq -er '.access_token'
)
keycloak_admin() {
    keycloak_curl --header @<(printf 'Authorization: Bearer %s\n' "${admin_token}") "$@"
}

reconcile_client() {
    local client_id="$1"
    local client_secret="$2"
    local client_definition client_uuid method url

    client_definition=$(jq -ce --arg client_id "${client_id}" \
        'first(.clients[] | select(.clientId == $client_id))' "${REALM_RAW_PATH}")

    client_uuid=$(
        keycloak_admin --get "${CLIENTS_URL}" \
            --data-urlencode "clientId=${client_id}" --data 'exact=true' \
            | jq -r --arg client_id "${client_id}" \
                '[.[] | select(.clientId == $client_id) | .id][0] // ""'
    )
    method=POST
    url="${CLIENTS_URL}"
    if [[ -n "${client_uuid}" ]]; then
        method=PUT
        url="${CLIENTS_URL}/${client_uuid}"
    fi

    echo "Reconciling Keycloak client ${client_id}..."
    printf '%s' "${client_definition}" \
        | jq -c --arg secret "${client_secret}" '.secret = $secret' \
        | keycloak_admin --request "${method}" "${url}" \
            --header 'Content-Type: application/json' --data-binary @- >/dev/null

    # Creation applies the scope lists from the representation. Keycloak's
    # client update API ignores those lists, so reconcile existing associations separately.
    if [[ -n "${client_uuid}" ]]; then
        local realm_scopes default_scopes optional_scopes scope_changes
        realm_scopes=$(keycloak_admin "${REALM_ADMIN_URL}/client-scopes")
        default_scopes=$(keycloak_admin "${url}/default-client-scopes")
        optional_scopes=$(keycloak_admin "${url}/optional-client-scopes")
        scope_changes=$(jq -nr \
            --argjson client "${client_definition}" \
            --argjson realm "${realm_scopes}" \
            --argjson defaults "${default_scopes}" \
            --argjson optional "${optional_scopes}" '
                def changes($kind; $desired; $current):
                    ($desired | sort) as $desired_sorted
                    | ($current | map(.name)) as $current_names
                    | (
                        $current
                        | map(. as $scope | select(($desired_sorted | index($scope.name)) == null))
                        | sort_by(.name)[]
                        | "DELETE \($kind) \(.id)"
                    ),
                    (
                        $desired_sorted[]
                        | . as $name
                        | select(($current_names | index($name)) == null)
                        | ([$realm[] | select(.name == $name) | .id][0]
                            // error("Required client scope \($name) is missing from the realm.")) as $scope_id
                        | "PUT \($kind) \($scope_id)"
                    );
                changes("default"; $client.defaultClientScopes; $defaults),
                changes("optional"; $client.optionalClientScopes; $optional)
            ')
        if [[ -n "${scope_changes}" ]]; then
            while read -r change_method kind scope_id; do
                keycloak_admin --request "${change_method}" "${url}/${kind}-client-scopes/${scope_id}"
            done <<<"${scope_changes}"
        fi
    fi
}

reconcile_client osac-aap-secret-reader "${AAP_READER_SECRET}"
