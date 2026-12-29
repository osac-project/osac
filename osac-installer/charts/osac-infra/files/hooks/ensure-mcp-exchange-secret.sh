#!/usr/bin/env bash

ensure_mcp_exchange_secret() {
    local namespace="$1"
    local secret_name="$2"
    local secret_state resource_version existing_value
    local new_secret encoded_secret patch_payload
    local _attempt

    for _attempt in 1 2 3 4 5; do
        secret_state="$(
            oc get secret "${secret_name}" -n "${namespace}" \
                -o jsonpath='resourceVersion={.metadata.resourceVersion} osac-mcp-exchange={.data.osac-mcp-exchange}'
        )" || return 1
        resource_version="${secret_state#resourceVersion=}"
        resource_version="${resource_version%% *}"
        existing_value="${secret_state##* osac-mcp-exchange=}"
        if [[ -n "${existing_value}" ]]; then
            return 0
        fi

        new_secret="$(openssl rand -base64 18)"
        encoded_secret="$(printf '%s' "${new_secret}" | base64 -w0)"
        patch_payload="$(
            printf '{"metadata":{"resourceVersion":"%s"},"data":{"osac-mcp-exchange":"%s"}}' \
                "${resource_version}" "${encoded_secret}"
        )"
        if oc patch secret "${secret_name}" -n "${namespace}" --type=merge -p "${patch_payload}"; then
            return 0
        fi
        sleep 1
    done

    return 1
}
