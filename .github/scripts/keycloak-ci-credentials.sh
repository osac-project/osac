#!/usr/bin/env bash
set -euo pipefail

: "${RUNNER_TEMP:?RUNNER_TEMP must be set by GitHub Actions}"
: "${GITHUB_ENV:?GITHUB_ENV must be set by GitHub Actions}"

keycloak_credentials_dir="${RUNNER_TEMP}/osac-keycloak-ci"
install -d -m 700 "${keycloak_credentials_dir}"
chmod 700 "${keycloak_credentials_dir}"

write_password_file() {
    local path="$1" temp_file
    if [[ ! -s "${path}" ]]; then
        temp_file="$(mktemp "${keycloak_credentials_dir}/.password.XXXXXX")"
        if ! python3 -c 'import secrets,sys; sys.stdout.write(secrets.token_urlsafe(32))' \
            >"${temp_file}"; then
            rm -f -- "${temp_file}"
            return 1
        fi
        chmod 600 "${temp_file}"
        mv -- "${temp_file}" "${path}"
    fi
    chmod 600 "${path}"
}

admin_password_file="${keycloak_credentials_dir}/admin-password"
default_user_password_file="${keycloak_credentials_dir}/default-user-password"
write_password_file "${admin_password_file}"
write_password_file "${default_user_password_file}"

{
    printf 'KEYCLOAK_HELM_ARGS=--set-file keycloak.adminPassword=%s --set-file keycloak.defaultUserPassword=%s\n' \
        "${admin_password_file}" "${default_user_password_file}"
    printf 'OSAC_IT_KEYCLOAK_ADMIN_PASSWORD_FILE=%s\n' "${admin_password_file}"
} >>"${GITHUB_ENV}"
