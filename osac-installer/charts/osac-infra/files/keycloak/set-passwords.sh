#!/bin/bash
set -euo pipefail

# The realm this script configures. The shared osac-infra hook runs it
# against the "osac" realm (the default); a vcluster run's per-run realm
# Job exports REALM=<run> before invoking it. The reserved realm names are
# guarded by the caller, which refuses them before anything runs.
REALM="${REALM:-osac}"

KEYCLOAK_CA_FILE=/etc/keycloak/ca/ca.crt
keycloak_curl() {
  curl --cacert "${KEYCLOAK_CA_FILE}" "$@"
}

echo "Waiting for Keycloak to be ready..."
for i in $(seq 1 120); do
  if keycloak_curl -sf https://keycloak:443/realms/"${REALM}" >/dev/null; then
    echo "Keycloak is ready!"
    break
  fi
  [[ $i -eq 120 ]] && { echo "ERROR: Keycloak not ready after 600s"; exit 1; }
  sleep 5
done

ensure_mcp_client() {
  local token client_uuid payload scope_uuid
  token="$(keycloak_curl -sf -X POST https://keycloak:443/realms/master/protocol/openid-connect/token \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    -d 'grant_type=password' -d 'client_id=admin-cli' \
    --data-urlencode "username=${ADMIN_USERNAME}" \
    --data-urlencode "password=${ADMIN_PASSWORD}" | python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])")"
  client_uuid="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients?clientId=osac-mcp-client" \
    -H "Authorization: Bearer ${token}" | \
    python3 -c "import sys,json; print(next((x['id'] for x in json.load(sys.stdin) if x['clientId']=='osac-mcp-client'), ''))")"
  payload="$(python3 -c 'import json,os; p=json.load(open("/mcp-client/client.json")); p["protocolMappers"]=[{"name":"mcp-resource-audience","protocol":"openid-connect","protocolMapper":"oidc-audience-mapper","consentRequired":False,"config":{"included.client.audience":os.environ["MCP_RESOURCE_URL"],"id.token.claim":"false","access.token.claim":"true"}}]; print(json.dumps(p))')"
  if [[ -n "${client_uuid}" ]]; then
    keycloak_curl -sf -X PUT "https://keycloak:443/admin/realms/${REALM}/clients/${client_uuid}" \
      -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' -d "${payload}"
  else
    keycloak_curl -sf -X POST https://keycloak:443/admin/realms/"${REALM}"/clients \
      -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' -d "${payload}"
    client_uuid="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients?clientId=osac-mcp-client" \
      -H "Authorization: Bearer ${token}" | \
      python3 -c "import sys,json; print(next((x['id'] for x in json.load(sys.stdin) if x['clientId']=='osac-mcp-client'), ''))")"
  fi
  [[ -n "${client_uuid}" ]] || { echo "MCP client registration failed"; return 1; }
  scope_uuid="$(keycloak_curl -sf https://keycloak:443/admin/realms/"${REALM}"/client-scopes \
    -H "Authorization: Bearer ${token}" | \
    python3 -c "import sys,json; print(next((x['id'] for x in json.load(sys.stdin) if x['name']=='offline_access'), ''))")"
  [[ -n "${scope_uuid}" ]] || { echo "offline_access scope missing"; return 1; }
  keycloak_curl -sf -X PUT \
    "https://keycloak:443/admin/realms/${REALM}/clients/${client_uuid}/optional-client-scopes/${scope_uuid}" \
    -H "Authorization: Bearer ${token}"
}

ensure_mcp_exchange_client() {
  local token client_uuid payload
  token="$(keycloak_curl -sf -X POST https://keycloak:443/realms/master/protocol/openid-connect/token \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    -d 'grant_type=password' -d 'client_id=admin-cli' \
    --data-urlencode "username=${ADMIN_USERNAME}" \
    --data-urlencode "password=${ADMIN_PASSWORD}" | python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])")"
  client_uuid="$(keycloak_curl -sfG "https://keycloak:443/admin/realms/${REALM}/clients" \
    --data-urlencode "clientId=${MCP_RESOURCE_URL}" \
    -H "Authorization: Bearer ${token}" | \
    python3 -c 'import sys,json,os; print(next((x["id"] for x in json.load(sys.stdin) if x["clientId"]==os.environ["MCP_RESOURCE_URL"]), ""))')"
  payload="$(python3 -c 'import json,os; print(json.dumps({"clientId":os.environ["MCP_RESOURCE_URL"],"name":"OSAC MCP resource and exchange client","enabled":True,"protocol":"openid-connect","publicClient":False,"secret":os.environ["MCP_EXCHANGE_SECRET"],"standardFlowEnabled":False,"directAccessGrantsEnabled":False,"serviceAccountsEnabled":False,"fullScopeAllowed":True,"defaultClientScopes":["groups","basic","username","organization","roles","osac-api"],"attributes":{"standard.token.exchange.enabled":"true","resource_url":os.environ["MCP_RESOURCE_URL"]}}))')"
  if [[ -n "${client_uuid}" ]]; then
    printf '%s' "${payload}" | keycloak_curl -sf -X PUT "https://keycloak:443/admin/realms/${REALM}/clients/${client_uuid}" \
      -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' --data-binary @-
  else
    printf '%s' "${payload}" | keycloak_curl -sf -X POST https://keycloak:443/admin/realms/"${REALM}"/clients \
      -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' --data-binary @-
  fi
}

ensure_controller_idp_roles() {
  local token realm_management_id controller_id user_id create_role view_role manage_role payload
  token="$(keycloak_curl -sf -X POST https://keycloak:443/realms/master/protocol/openid-connect/token \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    -d 'grant_type=password' -d 'client_id=admin-cli' \
    --data-urlencode "username=${ADMIN_USERNAME}" \
    --data-urlencode "password=${ADMIN_PASSWORD}" | python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])")"
  realm_management_id="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients?clientId=realm-management&exact=true" \
    -H "Authorization: Bearer ${token}" | \
    python3 -c "import sys,json; print(next((x['id'] for x in json.load(sys.stdin) if x['clientId']=='realm-management'), ''))")"
  controller_id="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients?clientId=osac-controller&exact=true" \
    -H "Authorization: Bearer ${token}" | \
    python3 -c "import sys,json; print(next((x['id'] for x in json.load(sys.stdin) if x['clientId']=='osac-controller'), ''))")"
  [[ -n "${realm_management_id}" && -n "${controller_id}" ]] || { echo "Controller role assignment clients missing"; return 1; }
  user_id="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients/${controller_id}/service-account-user" \
    -H "Authorization: Bearer ${token}" | python3 -c "import sys,json; print(json.load(sys.stdin)['id'])")"
  create_role="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients/${realm_management_id}/roles/create-client" \
    -H "Authorization: Bearer ${token}")"
  view_role="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients/${realm_management_id}/roles/view-clients" \
    -H "Authorization: Bearer ${token}")"
  manage_role="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/clients/${realm_management_id}/roles/manage-clients" \
    -H "Authorization: Bearer ${token}")"
  payload="$(python3 -c 'import json,sys; print(json.dumps([json.loads(sys.argv[1]),json.loads(sys.argv[2])]))' "${create_role}" "${view_role}")"
  keycloak_curl -sf -X POST \
    "https://keycloak:443/admin/realms/${REALM}/users/${user_id}/role-mappings/clients/${realm_management_id}" \
    -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' -d "${payload}"
  payload="$(python3 -c 'import json,sys; print(json.dumps([json.loads(sys.argv[1])]))' "${manage_role}")"
  keycloak_curl -sf -X DELETE \
    "https://keycloak:443/admin/realms/${REALM}/users/${user_id}/role-mappings/clients/${realm_management_id}" \
    -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' -d "${payload}"
  echo "Ensured controller Keycloak client roles and revoked manage-clients"
}

# Registration policies are realm-wide; only the controller service account has create-client.
ensure_service_account_registration_policies() {
  local token components provider component component_id
  token="$(keycloak_curl -sf -X POST https://keycloak:443/realms/master/protocol/openid-connect/token \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    -d 'grant_type=password' -d 'client_id=admin-cli' \
    --data-urlencode "username=${ADMIN_USERNAME}" \
    --data-urlencode "password=${ADMIN_PASSWORD}" | python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])")"
  components="$(keycloak_curl -sfG "https://keycloak:443/admin/realms/${REALM}/components" \
    --data-urlencode 'type=org.keycloak.services.clientregistration.policy.ClientRegistrationPolicy' \
    -H "Authorization: Bearer ${token}")"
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
' "${provider}" "${components}")"
    component_id="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["id"])' "${component}")"
    keycloak_curl -sf -X PUT "https://keycloak:443/admin/realms/${REALM}/components/${component_id}" \
      -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' -d "${component}"
  done
  echo "Ensured authenticated client-registration policies for service accounts"
}

ensure_service_account_registration_token_policy() {
  local token profiles profile_payload policies policy_payload
  token="$(keycloak_curl -sf -X POST https://keycloak:443/realms/master/protocol/openid-connect/token \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    -d 'grant_type=password' -d 'client_id=admin-cli' \
    --data-urlencode "username=${ADMIN_USERNAME}" \
    --data-urlencode "password=${ADMIN_PASSWORD}" | python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])")"
  profiles="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/client-policies/profiles?include-global-profiles=false" \
    -H "Authorization: Bearer ${token}")"
  profile_payload="$(python3 -c '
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
' "${profiles}")"
  keycloak_curl -sf -X PUT "https://keycloak:443/admin/realms/${REALM}/client-policies/profiles" \
    -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' -d "${profile_payload}"

  policies="$(keycloak_curl -sf "https://keycloak:443/admin/realms/${REALM}/client-policies/policies?include-global-policies=false" \
    -H "Authorization: Bearer ${token}")"
  policy_payload="$(python3 -c '
import json
import sys

policy_name = "osac-service-account-registration-token-reuse"
profile_name = "osac-service-account-registration-token-reuse"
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
' "${policies}")"
  keycloak_curl -sf -X PUT "https://keycloak:443/admin/realms/${REALM}/client-policies/policies" \
    -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' -d "${policy_payload}"
  echo "Ensured reusable registration tokens for OSAC service-account clients"
}

set_password() {
  local username=$1
  local password=$2

  TOKEN=$(keycloak_curl -sf -X POST https://keycloak:443/realms/master/protocol/openid-connect/token \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    -d 'grant_type=password' \
    -d 'client_id=admin-cli' \
    --data-urlencode "username=${ADMIN_USERNAME}" \
    --data-urlencode "password=${ADMIN_PASSWORD}" | python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])")
  [[ -n "${TOKEN}" ]] || { echo "ERROR: Could not get admin token"; return 1; }

  USER_ID=$(keycloak_curl -sf -X GET "https://keycloak:443/admin/realms/${REALM}/users?username=$username" \
    -H "Authorization: Bearer $TOKEN" | python3 -c "import sys,json; print(json.load(sys.stdin)[0]['id'])")
  [[ -n "${USER_ID}" ]] || { echo "ERROR: Could not find user: $username"; return 1; }

  # Build the JSON body with python3 (already used above for parsing)
  # rather than hand-rolled bash string interpolation, so $password can
  # safely contain quotes, backslashes, or other JSON-significant chars.
  PAYLOAD=$(python3 -c "import json,sys; print(json.dumps({'type': 'password', 'value': sys.argv[1], 'temporary': False}))" "$password")

  keycloak_curl -sf -X PUT "https://keycloak:443/admin/realms/${REALM}/users/$USER_ID/reset-password" \
    -H "Authorization: Bearer $TOKEN" \
    -H "Content-Type: application/json" \
    -d "$PAYLOAD"

  echo "Set password for $username"
}

# Set all passwords
echo "Setting passwords for all tenant users..."
set_password "admin" "${DEFAULT_USER_PASSWORD}"
set_password "user" "${DEFAULT_USER_PASSWORD}"
set_password "tenant1_admin" "${DEFAULT_USER_PASSWORD}"
set_password "tenant1_user" "${DEFAULT_USER_PASSWORD}"
set_password "tenant2_admin" "${DEFAULT_USER_PASSWORD}"
set_password "tenant2_user" "${DEFAULT_USER_PASSWORD}"
set_password "twotenant" "${DEFAULT_USER_PASSWORD}"
set_password "my_user" "${DEFAULT_USER_PASSWORD}"
set_password "your_user" "${DEFAULT_USER_PASSWORD}"

echo "All demo-user passwords set"
# The MCP dev-fixture clients exist only in the shared dev realm: a run's
# realm Job never sets MCP_RESOURCE_URL, so a run realm gets exactly the
# runner script's create semantics (fixture passwords, controller roles,
# registration policies) and no MCP clients.
if [[ -n "${MCP_RESOURCE_URL:-}" ]]; then
  ensure_mcp_exchange_client
  ensure_mcp_client
fi
ensure_controller_idp_roles
ensure_service_account_registration_policies
ensure_service_account_registration_token_policy
