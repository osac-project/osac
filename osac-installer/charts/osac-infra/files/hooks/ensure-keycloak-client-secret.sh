#!/usr/bin/env bash
# Shared Keycloak client machinery, sourced (never executed) by
# resolve-realm-secrets.sh and the reconcile-*-client.sh hooks. Sourcing has
# no side effects: everything below is a function definition. The reconcile
# functions read the KEYCLOAK_URL, KEYCLOAK_CA_FILE, KEYCLOAK_ADMIN_DIR,
# REALM_ADMIN_URL, CLIENTS_URL, REALM_RAW_PATH and JSON_HELPER globals the
# sourcing hook defines, plus the admin_token global captured from
# fetch_keycloak_admin_token.

ensure_keycloak_client_secret() {
    local namespace="$1"
    local key="$2"
    local state resource_version encoded generated patch

    case "${key}" in
        osac-aap-secret-reader | osac-notifications) ;;
        *) echo "ERROR: unsupported Keycloak client secret key: ${key}" >&2; return 1 ;;
    esac

    state=$(oc get secret keycloak-client-secrets -n "${namespace}" \
        -o "jsonpath={.metadata.resourceVersion}{\"|\"}{.data.${key}}") || return 1
    resource_version=${state%%|*}
    encoded=${state#*|}
    if [[ -z "${encoded}" ]]; then
        generated=$(openssl rand -base64 18) || return 1
        encoded=$(printf '%s' "${generated}" | base64 | tr -d '\n') || return 1
        patch=$(printf '{"metadata":{"resourceVersion":"%s"},"data":{"%s":"%s"}}' \
            "${resource_version}" "${key}" "${encoded}") || return 1
        # A resourceVersion conflict makes the loser retry with the stored key.
        printf '%s' "${patch}" \
            | oc patch secret keycloak-client-secrets -n "${namespace}" \
                --type=merge --patch-file /dev/stdin >&2 || return 1
    fi
    printf '%s' "${encoded}" | base64 -d
}

ensure_aap_reader_secret() {
    ensure_keycloak_client_secret "$1" osac-aap-secret-reader
}

ensure_notifications_secret() {
    ensure_keycloak_client_secret "$1" osac-notifications
}

keycloak_json() {
    python3 "${JSON_HELPER}" "$@"
}

keycloak_curl() {
    curl --fail --silent --show-error --cacert "${KEYCLOAK_CA_FILE}" \
        --connect-timeout 10 --max-time 30 "$@"
}

# Exchanges the mounted admin credentials for a master-realm admin token.
# Capture the output: admin_token=$(fetch_keycloak_admin_token).
fetch_keycloak_admin_token() {
    keycloak_curl "${KEYCLOAK_URL}/realms/master/protocol/openid-connect/token" \
        --data 'grant_type=password' --data 'client_id=admin-cli' \
        --data-urlencode "username@${KEYCLOAK_ADMIN_DIR}/admin-username" \
        --data-urlencode "password@${KEYCLOAK_ADMIN_DIR}/admin-password" \
        | keycloak_json access-token
}

# Authenticated Keycloak admin API call; reads the admin_token global.
keycloak_admin() {
    keycloak_curl --header @<(printf 'Authorization: Bearer %s\n' "${admin_token}") "$@"
}

# Upserts a client definition read from the raw realm.json (parameterized
# over the client ID) with the given secret, then reconciles the
# client-scope associations Keycloak's client update API ignores.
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
