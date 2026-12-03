#!/usr/bin/env bash
set -euo pipefail

: "${RUNNER_TEMP:?RUNNER_TEMP must be set by GitHub Actions}"

keycloak_credentials_dir=$(mktemp -d "${RUNNER_TEMP}/osac-keycloak-ci.XXXXXX")
chmod 700 "${keycloak_credentials_dir}"
umask 077
trap 'rm -rf -- "${keycloak_credentials_dir}"' EXIT

python3 -c 'import secrets,sys; sys.stdout.write(secrets.token_urlsafe(32))' \
    >"${keycloak_credentials_dir}/admin-password"
python3 -c 'import secrets,sys; sys.stdout.write(secrets.token_urlsafe(32))' \
    >"${keycloak_credentials_dir}/default-user-password"

KEYCLOAK_HELM_ARGS="--set-file keycloak.adminPassword=${keycloak_credentials_dir}/admin-password"
KEYCLOAK_HELM_ARGS+=" --set-file keycloak.defaultUserPassword=${keycloak_credentials_dir}/default-user-password"
export KEYCLOAK_HELM_ARGS
