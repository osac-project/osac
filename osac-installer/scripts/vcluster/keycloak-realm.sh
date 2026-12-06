#!/usr/bin/env bash
# keycloak-realm.sh -- create or delete one run's Keycloak realm on the
# shared outer Keycloak (OSAC-8709): a realm named after the run, imported
# from charts/osac-infra/files/realm.json with every placeholder resolved
# to a per-run value. The three client secrets the in-vcluster chart
# consumes become vcluster Secrets; the other two live only in the realm.
# No secret leaves WORK_DIR (mode 700, removed on exit). Env:
# REMOTE_KUBECONFIG, CLUSTER_DOMAIN, KUBECONFIG (create), KEYCLOAK_URL.
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

CERT_MANAGER_NAMESPACE="cert-manager"
KEYCLOAK_NAMESPACE="keycloak"
KEYCLOAK_ADMIN_CREDENTIALS_SECRET="keycloak-admin-credentials"
# The shared Keycloak's route through the outer cluster's ingress: the run's
# scripts run on a runner host, where the cluster-local service DNS does not
# resolve. KEYCLOAK_URL overrides it (for in-cluster callers).
KEYCLOAK_URL="${KEYCLOAK_URL:-https://keycloak-keycloak.${CLUSTER_DOMAIN}}"
# The same realm.json the osac-infra hooks consume.
REALM_JSON_SOURCE="${INSTALLER_DIR}/charts/osac-infra/files/realm.json"
# Destination namespace inside the vcluster (NS=osac is not configurable).
VCLUSTER_OSAC_NAMESPACE="osac"
KEYCLOAK_ADMIN_USERNAME="admin"

ACTION=""
RUN=""
KEYCLOAK_ADMIN_PASSWORD=""
KEYCLOAK_DEFAULT_USER_PASSWORD=""
RENDERED_REALM=""
# Minted once per create.
ADMIN_TOKEN=""
# The five per-run client secrets.
declare -A CLIENT_SECRETS

WORK_DIR="$(mktemp -d)"
trap 'rm -rf -- "${WORK_DIR}"' EXIT

parse_args() {
    parse_create_delete "$@"
    require_remote_kubeconfig
    if [[ "${ACTION}" == "create" ]]; then
        require_cluster_domain
        : "${KUBECONFIG:?KUBECONFIG (the vcluster kubeconfig of the run) is required}"
        [[ -f "${KUBECONFIG}" ]] \
            || die "KUBECONFIG (${KUBECONFIG}) is not a file. Point it at the kubeconfig the run's vcluster bootstrap wrote."
    fi
}

# The shared CI certificate authority, for every curl's TLS verification.
fetch_outer_ca() {
    read_outer_secret "${CERT_MANAGER_NAMESPACE}" default-ca ca.crt >"${WORK_DIR}/outer-ca.crt" \
        || die "Cannot read key ca.crt of secret default-ca in ${CERT_MANAGER_NAMESPACE}; was install-infra run there?"
    [[ -s "${WORK_DIR}/outer-ca.crt" ]] \
        || die "Key ca.crt of secret default-ca in namespace ${CERT_MANAGER_NAMESPACE} is empty."
}

read_admin_credentials() {
    KEYCLOAK_ADMIN_PASSWORD="$(read_outer_secret "${KEYCLOAK_NAMESPACE}" \
        "${KEYCLOAK_ADMIN_CREDENTIALS_SECRET}" admin-password)" \
        || die "Cannot read key admin-password of ${KEYCLOAK_ADMIN_CREDENTIALS_SECRET} in ${KEYCLOAK_NAMESPACE}; was install-infra run?"
    [[ -n "${KEYCLOAK_ADMIN_PASSWORD}" ]] \
        || die "Key admin-password of secret ${KEYCLOAK_ADMIN_CREDENTIALS_SECRET} in namespace ${KEYCLOAK_NAMESPACE} is empty."
    KEYCLOAK_DEFAULT_USER_PASSWORD="$(read_outer_secret "${KEYCLOAK_NAMESPACE}" \
        "${KEYCLOAK_ADMIN_CREDENTIALS_SECRET}" default-user-password)" \
        || die "Cannot read key default-user-password of secret ${KEYCLOAK_ADMIN_CREDENTIALS_SECRET} in namespace ${KEYCLOAK_NAMESPACE}."
    [[ -n "${KEYCLOAK_DEFAULT_USER_PASSWORD}" ]] \
        || die "Key default-user-password of secret ${KEYCLOAK_ADMIN_CREDENTIALS_SECRET} in namespace ${KEYCLOAK_NAMESPACE} is empty."
}

keycloak_curl() {
    curl -sS --cacert "${WORK_DIR}/outer-ca.crt" --connect-timeout 10 --max-time 120 "$@"
}

# The bearer token goes through a header file, never a command line or log.
keycloak_admin_curl() {
    local token="$1"
    shift
    printf 'Authorization: Bearer %s' "${token}" >"${WORK_DIR}/admin-auth.header"
    keycloak_curl -H @"${WORK_DIR}/admin-auth.header" "$@"
}

mint_admin_token() {
    local body_file="${WORK_DIR}/token-request.body"
    KC_ADMIN_USERNAME="${KEYCLOAK_ADMIN_USERNAME}" \
    KC_ADMIN_PASSWORD="${KEYCLOAK_ADMIN_PASSWORD}" \
    python3 - "${body_file}" <<'PYEOF'
import os
import sys
import urllib.parse

body = {
    "grant_type": "password",
    "client_id": "admin-cli",
    "username": os.environ["KC_ADMIN_USERNAME"],
    "password": os.environ["KC_ADMIN_PASSWORD"],
}
with open(sys.argv[1], "w") as destination:
    destination.write(urllib.parse.urlencode(body))
PYEOF
    keycloak_curl -sS --fail-with-body -X POST \
        "${KEYCLOAK_URL}/realms/master/protocol/openid-connect/token" \
        -H 'Content-Type: application/x-www-form-urlencoded' \
        --data-binary "@${body_file}" \
        | python3 -c "import json,sys; print(json.load(sys.stdin)['access_token'])"
}

# Rename to the run, strip every embedded id (an id owned by another realm
# fails the import), resolve placeholders, minting the five client secrets
# like the chart's resolve-realm-secrets hook. Stays in WORK_DIR: live secrets.
render_realm() {
    [[ -f "${REALM_JSON_SOURCE}" ]] \
        || die "Realm source ${REALM_JSON_SOURCE} is missing; the vcluster scripts import the chart's realm.json."
    local name
    for name in controller admin csi-driver ui-backend aap-secret-reader; do
        CLIENT_SECRETS["${name}"]="$(openssl rand -base64 18)"
    done
    RENDERED_REALM="${WORK_DIR}/realm-${RUN}.json"
    OSAC_RUN="${RUN}" \
    OSAC_UI_URL="https://osac-ui-${RUN}.${CLUSTER_DOMAIN}" \
    OSAC_REALM_ADMIN_USERNAME="${KEYCLOAK_ADMIN_USERNAME}" \
    OSAC_REALM_ADMIN_PASSWORD="${KEYCLOAK_ADMIN_PASSWORD}" \
    OSAC_SECRET_CONTROLLER="${CLIENT_SECRETS[controller]}" \
    OSAC_SECRET_ADMIN="${CLIENT_SECRETS[admin]}" \
    OSAC_SECRET_CSI_DRIVER="${CLIENT_SECRETS[csi-driver]}" \
    OSAC_SECRET_UI_BACKEND="${CLIENT_SECRETS[ui-backend]}" \
    OSAC_SECRET_AAP_SECRET_READER="${CLIENT_SECRETS[aap-secret-reader]}" \
    python3 - "${REALM_JSON_SOURCE}" "${RENDERED_REALM}" <<'PYEOF' \
        || die "Rendering the realm for run ${RUN} failed; check that ${REALM_JSON_SOURCE} is valid JSON."
import json
import os
import sys

source_path, destination_path = sys.argv[1], sys.argv[2]
with open(source_path) as source:
    realm = json.load(source)
# Only the realm's name changes; client ids, roles and groups stay.
realm["realm"] = os.environ["OSAC_RUN"]

def strip_ids(value):
    # Ids are globally unique across realms and the outer Keycloak already
    # imported this file; realm JSON references things by name.
    if isinstance(value, dict):
        value.pop("id", None)
        for item in value.values():
            strip_ids(item)
    elif isinstance(value, list):
        for item in value:
            strip_ids(item)

strip_ids(realm)
text = json.dumps(realm)
replacements = {key: os.environ[name] for name, key in [
    ("OSAC_REALM_ADMIN_USERNAME", "__OSAC_REALM_ADMIN_USERNAME__"),
    ("OSAC_REALM_ADMIN_PASSWORD", "__OSAC_REALM_ADMIN_PASSWORD__"),
    ("OSAC_UI_URL", "__OSAC_UI_URL__"),
    ("OSAC_SECRET_CONTROLLER", "__OSAC_CONTROLLER_CLIENT_SECRET__"),
    ("OSAC_SECRET_ADMIN", "__OSAC_ADMIN_CLIENT_SECRET__"),
    ("OSAC_SECRET_CSI_DRIVER", "__OSAC_CSI_DRIVER_CLIENT_SECRET__"),
    ("OSAC_SECRET_UI_BACKEND", "__OSAC_UI_BACKEND_CLIENT_SECRET__"),
    ("OSAC_SECRET_AAP_SECRET_READER", "__OSAC_AAP_SECRET_READER_CLIENT_SECRET__"),
]}
for placeholder, value in replacements.items():
    # JSON-string escaping without a sed round-trip.
    text = text.replace(placeholder, json.dumps(value)[1:-1])
with open(destination_path, "w") as destination:
    destination.write(text + "\n")
PYEOF

    # A leftover placeholder means realm.json and this script disagree.
    if grep -q '__OSAC_[A-Z_]*__' "${RENDERED_REALM}"; then
        die "Rendered realm still contains placeholders: ${REALM_JSON_SOURCE} defines one this script does not resolve."
    fi
    log "Rendered realm ${RUN} from ${REALM_JSON_SOURCE}."
}

import_realm() {
    local status
    # Delete-and-create: a PUT would keep a stale realm's client secrets while
    # this run writes fresh ones, and every controller then fails with 401. 404
    # (no stale realm) passes too.
    status="$(keycloak_admin_curl "${ADMIN_TOKEN}" -o /dev/null -w '%{http_code}' -X DELETE \
        "${KEYCLOAK_URL}/admin/realms/${RUN}")" \
        || die "Deleting the stale realm ${RUN} did not answer (HTTP ${status:-none})."
    case "${status}" in
        204|404) ;;
        *) die "Deleting the stale realm ${RUN} returned HTTP ${status}; refusing to import over it." ;;
    esac

    status="$(keycloak_admin_curl "${ADMIN_TOKEN}" -o /dev/null -w '%{http_code}' -X POST \
        "${KEYCLOAK_URL}/admin/realms" \
        -H 'Content-Type: application/json' \
        --data-binary "@${RENDERED_REALM}")" \
        || die "Importing realm ${RUN} did not answer (HTTP ${status:-none})."
    # 201 explicitly: a misrouted route can answer 200 with an HTML page,
    # and --fail-with-body alone would pass that off as success.
    [[ "${status}" == "201" ]] \
        || die "Importing realm ${RUN} returned HTTP ${status} (expected 201); the Keycloak rejected the render or ${KEYCLOAK_URL} is not the admin API."
    log "Imported realm ${RUN} into the outer Keycloak."
}

realm_is_ready() {
    [[ "$(keycloak_admin_curl "${ADMIN_TOKEN}" -o /dev/null -w '%{http_code}' \
        "${KEYCLOAK_URL}/admin/realms/${RUN}")" == "200" ]]
}

wait_for_realm() {
    retry_until 300 5 realm_is_ready \
        || die "Realm ${RUN} did not answer HTTP 200 within 300s; check the Keycloak logs."
    log "Realm ${RUN} is ready."
}

# The payload is built by python3 from a file, so the password can
# contain quotes/backslashes and never reaches a command line.
set_realm_user_password() {
    local username="$1" user_id
    # exact=true: without it Keycloak matches substrings (tenant1_admin
    # would answer for tenant1).
    user_id="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -G \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/users" \
        --data-urlencode "username=${username}" \
        --data-urlencode "exact=true" \
        | python3 -c "import json,sys; users=json.load(sys.stdin); print(users[0]['id'] if users else '')")"
    [[ -n "${user_id}" ]] \
        || die "User ${username} is missing from realm ${RUN}. The realm import did not bring the fixture users."
    KC_PASSWORD="${KEYCLOAK_DEFAULT_USER_PASSWORD}" \
    python3 - "${WORK_DIR}/reset-password.json" <<'PYEOF'
import json
import os
import sys

with open(sys.argv[1], "w") as destination:
    json.dump({"type": "password", "value": os.environ["KC_PASSWORD"], "temporary": False}, destination)
PYEOF
    keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -X PUT \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/users/${user_id}/reset-password" \
        -H 'Content-Type: application/json' \
        --data-binary "@${WORK_DIR}/reset-password.json" >/dev/null
}

# Every non-service-account user gets the default-user-password (the e2e
# suite logs in as them); the list is derived from the render, not hardcoded.
set_fixture_user_passwords() {
    local username
    local user_list="${WORK_DIR}/realm-users.txt"
    python3 - "${RENDERED_REALM}" "${user_list}" <<'PYEOF' \
        || die "Cannot list the fixture users of the rendered realm for run ${RUN}."
import json
import sys

with open(sys.argv[1]) as source:
    realm = json.load(source)
with open(sys.argv[2], "w") as destination:
    for user in realm.get("users", []):
        username = user.get("username", "")
        if username and not username.startswith("service-account-"):
            destination.write(username + "\n")
PYEOF
    while IFS= read -r username; do
        if [[ -z "${username}" ]]; then
            continue
        fi
        # Idempotent, so a dropped answer is retried (small, not a storm).
        retry_until 15 5 "set_realm_user_password '${username}'" \
            || die "Could not set the password of ${username} in realm ${RUN}; the admin API did not answer reliably."
        log "Set password for realm user ${username}."
    done <"${user_list}"
}

kc_client_id() {
    local client_id
    client_id="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -G \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/clients" \
        --data-urlencode "clientId=$1" \
        --data-urlencode "exact=true" \
        | python3 -c "import json,sys; print(next((x['id'] for x in json.load(sys.stdin) if x['clientId']==sys.argv[1]), ''))" "$1")"
    [[ -n "${client_id}" ]] \
        || die "Client $1 is missing from realm ${RUN}; the realm import did not bring it."
    printf '%s' "${client_id}"
}

# Grant create-client and view-clients (manage-clients revoked); mirrors the
# hook's ensure_controller_idp_roles.
grant_controller_realm_management_roles() {
    local realm_management_id controller_id user_id create_role view_role manage_role payload
    realm_management_id="$(kc_client_id realm-management)"
    controller_id="$(kc_client_id osac-controller)"
    user_id="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/clients/${controller_id}/service-account-user" \
        | python3 -c "import json,sys; print(json.load(sys.stdin)['id'])")"
    [[ -n "${user_id}" ]] \
        || die "The osac-controller client has no service-account user in realm ${RUN}."

    create_role="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/clients/${realm_management_id}/roles/create-client")"
    view_role="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/clients/${realm_management_id}/roles/view-clients")"
    manage_role="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/clients/${realm_management_id}/roles/manage-clients")"

    payload="$(python3 -c "import json,sys; print(json.dumps([json.loads(sys.argv[1]),json.loads(sys.argv[2])]))" "${create_role}" "${view_role}")"
    keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -X POST \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/users/${user_id}/role-mappings/clients/${realm_management_id}" \
        -H 'Content-Type: application/json' \
        -d "${payload}" >/dev/null
    payload="$(python3 -c "import json,sys; print(json.dumps([json.loads(sys.argv[1])]))" "${manage_role}")"
    keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -X DELETE \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/users/${user_id}/role-mappings/clients/${realm_management_id}" \
        -H 'Content-Type: application/json' \
        -d "${payload}" >/dev/null
    log "Granted create-client and view-clients to the osac-controller service account in realm ${RUN} (manage-clients revoked)."
}

# Extend the authenticated client-registration policies with the mappers and
# client scope the fulfillment service's tenant clients carry, and keep
# registration access tokens reusable across retries (a profile disables
# rotation, bound to a policy to registration-token updates).
ensure_registration_policies() {
    local components component component_id profiles policies payload provider
    components="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -G \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/components" \
        --data-urlencode "type=org.keycloak.services.clientregistration.policy.ClientRegistrationPolicy")"
    for provider in allowed-protocol-mappers allowed-client-templates; do
        component="$(python3 -c '
import json
import sys

provider, data = sys.argv[1], json.loads(sys.argv[2])
matches = [c for c in data if c.get("providerId") == provider and c.get("subType") == "authenticated"]
if len(matches) != 1:
    raise SystemExit("authenticated client registration policy missing or ambiguous")
component = matches[0]
config = component.setdefault("config", {})
key = "allowed-protocol-mapper-types" if provider == "allowed-protocol-mappers" else "allowed-client-scopes"
required = ("oidc-hardcoded-claim-mapper", "oidc-audience-mapper", "oidc-usersessionmodel-note-mapper") if provider == "allowed-protocol-mappers" else ("service_account",)
config[key] = list(dict.fromkeys(config.get(key, []) + list(required)))
print(json.dumps(component))
' "${provider}" "${components}")" \
            || die "Cannot extend the authenticated ${provider} client-registration policy of realm ${RUN}: the component is missing or ambiguous."
        component_id="$(python3 -c "import json,sys; print(json.loads(sys.argv[1])['id'])" "${component}")"
        keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -X PUT \
            "${KEYCLOAK_URL}/admin/realms/${RUN}/components/${component_id}" \
            -H 'Content-Type: application/json' \
            -d "${component}" >/dev/null
    done

    profiles="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -G \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/client-policies/profiles" \
        --data-urlencode "include-global-profiles=false")"
    payload="$(python3 -c '
import json
import sys

profile_name = "osac-service-account-registration-token-reuse"
executor_name = "registration-access-token-rotation-disabled"
response = json.loads(sys.argv[1])
profiles = response.setdefault("profiles", [])
if not isinstance(profiles, list):
    raise SystemExit("invalid Keycloak client profile response")
profile = next((item for item in profiles if item.get("name") == profile_name), None)
if profile is None:
    profile = {"name": profile_name, "executors": []}
    profiles.append(profile)
profile["description"] = "Keep OSAC service-account registration tokens reusable for retries"
executors = profile.setdefault("executors", [])
executor = next((item for item in executors if item.get("executor") == executor_name), None)
if executor is None:
    executors.append({"executor": executor_name, "configuration": {}})
else:
    executor["configuration"] = {}
print(json.dumps({"profiles": profiles}))
' "${profiles}")" \
        || die "Cannot build the client-profile payload for realm ${RUN}: the Keycloak response was invalid."
    keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -X PUT \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/client-policies/profiles" \
        -H 'Content-Type: application/json' \
        -d "${payload}" >/dev/null

    policies="$(keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -G \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/client-policies/policies" \
        --data-urlencode "include-global-profiles=false")"
    payload="$(python3 -c '
import json
import sys

profile_name = "osac-service-account-registration-token-reuse"
policy_name = "osac-service-account-registration-token-reuse"
response = json.loads(sys.argv[1])
policies = response.setdefault("policies", [])
if not isinstance(policies, list):
    raise SystemExit("invalid Keycloak client policy response")
policy = next((item for item in policies if item.get("name") == policy_name), None)
if policy is None:
    policy = {"name": policy_name}
    policies.append(policy)
policy.update({
    "description": "Keep OSAC service-account registration tokens reusable for retries",
    "enabled": True,
    "conditions": [{
        "condition": "client-updater-context",
        "configuration": {"update-client-source": ["ByRegistrationAccessToken"]},
    }],
    "profiles": [profile_name],
})
print(json.dumps({"policies": policies}))
' "${policies}")" \
        || die "Cannot build the client-policy payload for realm ${RUN}: the Keycloak response was invalid."
    keycloak_admin_curl "${ADMIN_TOKEN}" -sS --fail-with-body -X PUT \
        "${KEYCLOAK_URL}/admin/realms/${RUN}/client-policies/policies" \
        -H 'Content-Type: application/json' \
        -d "${payload}" >/dev/null
    log "Extended the client-registration policies of realm ${RUN} for service-account clients."
}

# The AAP secret reader name is unprefixed on purpose: the AAP bootstrap
# Job reads the literal name from the chart.
write_vcluster_credentials() {
    printf '%s' "osac-controller" >"${WORK_DIR}/client-id.controller"
    printf '%s' "osac-ui-backend" >"${WORK_DIR}/client-id.ui-backend"
    printf '%s' "${CLIENT_SECRETS[controller]}" >"${WORK_DIR}/client-secret.controller"
    printf '%s' "${CLIENT_SECRETS[ui-backend]}" >"${WORK_DIR}/client-secret.ui-backend"
    printf '%s' "${CLIENT_SECRETS[aap-secret-reader]}" >"${WORK_DIR}/client-secret.aap-secret-reader"
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "${RUN}-fulfillment-controller-credentials" \
        "client-id=${WORK_DIR}/client-id.controller" \
        "client-secret=${WORK_DIR}/client-secret.controller"
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "${RUN}-osac-ui-backend-credentials" \
        "client-id=${WORK_DIR}/client-id.ui-backend" \
        "client-secret=${WORK_DIR}/client-secret.ui-backend"
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" "aap-fulfillment-secret-reader" \
        "client-secret=${WORK_DIR}/client-secret.aap-secret-reader"
}

create_realm() {
    ADMIN_TOKEN="$(mint_admin_token)" \
        || die "Cannot obtain an admin token from ${KEYCLOAK_URL}; check secret ${KEYCLOAK_ADMIN_CREDENTIALS_SECRET} in ${KEYCLOAK_NAMESPACE}."
    render_realm
    import_realm
    wait_for_realm
    set_fixture_user_passwords
    grant_controller_realm_management_roles
    ensure_registration_policies
    write_vcluster_credentials
    log "Keycloak share for run ${RUN} is ready (realm ${RUN})."
}

delete_realm() {
    local token status
    token="$(mint_admin_token)" \
        || die "Cannot obtain an admin token from ${KEYCLOAK_URL}; cannot delete realm ${RUN}."
    # 204: deleted. 404: already gone. Anything else is an error.
    status="$(keycloak_admin_curl "${token}" -o /dev/null -w '%{http_code}' -X DELETE \
        "${KEYCLOAK_URL}/admin/realms/${RUN}")" \
        || die "Deleting realm ${RUN} did not answer (HTTP ${status:-none}); check the outer Keycloak at ${KEYCLOAK_URL}."
    case "${status}" in
        204|404) log "Keycloak realm ${RUN} is deleted (HTTP ${status})." ;;
        *) die "Deleting Keycloak realm ${RUN} returned HTTP ${status}." ;;
    esac
}

main() {
    parse_args "$@"
    fetch_outer_ca
    read_admin_credentials
    case "${ACTION}" in
        create) create_realm ;;
        delete) delete_realm ;;
    esac
}

main "$@"
