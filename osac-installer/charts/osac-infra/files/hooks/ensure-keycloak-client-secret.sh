#!/usr/bin/env bash

ensure_keycloak_client_secret() {
    local namespace="$1"
    local key="$2"
    local state resource_version encoded generated patch

    case "${key}" in
        osac-aap-secret-reader | osac-tenant-project-provisioner) ;;
        *) echo "ERROR: unsupported Keycloak client secret key: ${key}" >&2; return 1 ;;
    esac

    state=$(oc get secret keycloak-client-secrets -n "${namespace}" \
        -o "jsonpath={.metadata.resourceVersion}{\"|\"}{.data.${key}}") || return 1
    resource_version=${state%%|*}
    encoded=${state#*|}
    if [[ -z "${encoded}" ]]; then
        generated=$(openssl rand -base64 18) || return 1
        encoded=$(printf '%s' "${generated}" | base64 | tr -d '\n') || return 1
        patch=$(printf '%s' "${encoded}" | python3 -c '
import json
import sys

resource_version, key = sys.argv[1:]
encoded = sys.stdin.read()
print(json.dumps({
    "metadata": {"resourceVersion": resource_version},
    "data": {key: encoded},
}))
' "${resource_version}" "${key}") || return 1
        # A resourceVersion conflict makes the loser retry with the stored key.
        printf '%s' "${patch}" \
            | oc patch secret keycloak-client-secrets -n "${namespace}" \
                --type=merge --patch-file /dev/stdin >/dev/null || return 1
    fi
    printf '%s' "${encoded}" | base64 -d
}

ensure_aap_reader_secret() {
    ensure_keycloak_client_secret "$1" osac-aap-secret-reader
}

ensure_system_project_provisioner_secret() {
    ensure_keycloak_client_secret "$1" osac-tenant-project-provisioner
}
