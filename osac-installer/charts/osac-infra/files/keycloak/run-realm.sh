#!/bin/bash
set -euo pipefail

# run-realm.sh -- create or delete one vcluster run's realm on the shared
# Keycloak (OSAC-8709). This is the in-cluster replacement for the runner's
# keycloak-realm.sh: it talks to https://keycloak:443 with the admin
# credentials and CA the shared install already put in ns keycloak, so no
# route, token staging or CA fetch ever reaches the runner.
#
# ACTION=create: finalize the helm-rendered realm.json (strip the ids owned
# by the shared realm's import, resolve the admin-credential placeholders
# helm cannot), DELETE any stale realm then POST the render (a PUT would
# keep a stale realm's client secrets and every controller then fails with
# 401), wait for the realm, write the three mirrored client secrets to the
# outer Secret <run>-realm-secrets (the runner stages that Secret into the
# vcluster as <run>-fulfillment-controller-credentials,
# <run>-osac-ui-backend-credentials and aap-fulfillment-secret-reader), and
# run the shared set-passwords.sh against the run realm.
#
# ACTION=delete: DELETE /admin/realms/<run>, tolerating 404, and remove
# the <run>-realm-secrets Secret the create half wrote.
#
# Env: ACTION (create|delete), REALM, ADMIN_USERNAME, ADMIN_PASSWORD,
# DEFAULT_USER_PASSWORD (create), KEYCLOAK_REALM_JSON (default
# /realm/realm.json, the mounted helm render).
KEYCLOAK_URL=https://keycloak:443
KEYCLOAK_CA_FILE=/etc/keycloak/ca/ca.crt
KEYCLOAK_REALM_JSON="${KEYCLOAK_REALM_JSON:-/realm/realm.json}"
REALM_SECRETS_DIR=/tmp/realm-secrets

# Belt and suspenders behind the runner's RESERVED_RUN_NAMES guard: the
# shared realm, the admin realm and Keycloak's builtin default must never
# be touched by a per-run release.
case "${REALM}" in
  osac|master|default)
    echo "ERROR: REALM '${REALM}' is reserved for the shared Keycloak; refusing to ${ACTION} it." >&2
    exit 1
    ;;
esac

keycloak_curl() {
  curl --cacert "${KEYCLOAK_CA_FILE}" "$@"
}

mint_admin_token() {
  keycloak_curl -sf -X POST "${KEYCLOAK_URL}/realms/master/protocol/openid-connect/token" \
    -H 'Content-Type: application/x-www-form-urlencoded' \
    -d 'grant_type=password' -d 'client_id=admin-cli' \
    --data-urlencode "username=${ADMIN_USERNAME}" \
    --data-urlencode "password=${ADMIN_PASSWORD}" \
    | python3 -c "import sys,json; print(json.load(sys.stdin)['access_token'])"
}

wait_for_keycloak() {
  echo "Waiting for the shared Keycloak..."
  for i in $(seq 1 120); do
    if keycloak_curl -sf "${KEYCLOAK_URL}/realms/master" >/dev/null; then
      echo "Keycloak is ready."
      return 0
    fi
    [[ $i -eq 120 ]] && { echo "ERROR: Keycloak not ready after 600s" >&2; exit 1; }
    sleep 5
  done
}

finalize_realm_render() {
  # Strip the ids and resolve the admin-credential placeholders. Ids are
  # globally unique across realms and the shared Keycloak imported this
  # same file for its own realm; realm JSON references everything else by
  # name. The admin credentials come from the mounted Secret, not from
  # helm, so they are substituted here.
  python3 - "${KEYCLOAK_REALM_JSON}" /tmp/realm-final.json <<'PYEOF'
import json
import os
import sys

credentials = {
    "__OSAC_REALM_ADMIN_USERNAME__": os.environ["ADMIN_USERNAME"],
    "__OSAC_REALM_ADMIN_PASSWORD__": os.environ["ADMIN_PASSWORD"],
}

def walk(node):
    if isinstance(node, dict):
        node.pop("id", None)
        return {key: walk(value) for key, value in node.items()}
    if isinstance(node, list):
        return [walk(item) for item in node]
    if isinstance(node, str):
        return credentials.get(node, node)
    return node

json.dump(walk(json.load(open(sys.argv[1]))), open(sys.argv[2], "w"))
PYEOF
  # A leftover placeholder means realm.json and the chart's substitution
  # disagree.
  if grep -q '__OSAC_[A-Z_]*__' /tmp/realm-final.json; then
    echo "ERROR: the rendered realm still contains placeholders; realm.json defines one the chart does not resolve." >&2
    exit 1
  fi
}

create_realm() {
  local token status realm_status
  wait_for_keycloak
  finalize_realm_render
  token="$(mint_admin_token)"

  # Delete-and-create: 404 (no stale realm) passes too.
  status="$(keycloak_curl -sS -o /dev/null -w '%{http_code}' -X DELETE \
    -H "Authorization: Bearer ${token}" \
    "${KEYCLOAK_URL}/admin/realms/${REALM}")"
  case "${status}" in
    204|404) ;;
    *) echo "ERROR: deleting the stale realm ${REALM} returned HTTP ${status}." >&2; exit 1 ;;
  esac

  status="$(keycloak_curl -sS -o /dev/null -w '%{http_code}' -X POST \
    -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' \
    --data-binary @/tmp/realm-final.json \
    "${KEYCLOAK_URL}/admin/realms")"
  # 201 explicitly: anything else means Keycloak rejected the render.
  [[ "${status}" == "201" ]] \
    || { echo "ERROR: importing realm ${REALM} returned HTTP ${status} (expected 201)." >&2; exit 1; }

  realm_status=""
  for i in $(seq 1 60); do
    realm_status="$(keycloak_curl -sS -o /dev/null -w '%{http_code}' \
      "${KEYCLOAK_URL}/realms/${REALM}")"
    [[ "${realm_status}" == "200" ]] && break
    [[ $i -eq 60 ]] \
      && { echo "ERROR: realm ${REALM} did not answer HTTP 200 within 300s (last HTTP ${realm_status})." >&2; exit 1; }
    sleep 5
  done
  echo "Imported realm ${REALM}."

  # The three client secrets the in-vcluster chart consumes; the admin and
  # CSI driver secrets live only in the realm. Staged through files so the
  # values never reach a command line or a log.
  mkdir -p "${REALM_SECRETS_DIR}"
  python3 - /tmp/realm-final.json "${REALM_SECRETS_DIR}" <<'PYEOF'
import json
import sys

clients = {c["clientId"]: c.get("secret", "") for c in json.load(open(sys.argv[1]))["clients"]}
for key, client_id in (
    ("controller-client-secret", "osac-controller"),
    ("ui-backend-client-secret", "osac-ui-backend"),
    ("aap-secret-reader-client-secret", "osac-aap-secret-reader"),
):
    value = clients.get(client_id)
    if not value:
        raise SystemExit(f"client {client_id} carries no secret in the rendered realm")
    with open(sys.argv[2] + "/" + key, "w") as destination:
        destination.write(value)
PYEOF
  oc delete secret "${REALM}-realm-secrets" -n keycloak --ignore-not-found >/dev/null
  oc create secret generic "${REALM}-realm-secrets" -n keycloak \
    --from-literal=controller-client-id=osac-controller \
    --from-literal=ui-backend-client-id=osac-ui-backend \
    --from-file="controller-client-secret=${REALM_SECRETS_DIR}/controller-client-secret" \
    --from-file="ui-backend-client-secret=${REALM_SECRETS_DIR}/ui-backend-client-secret" \
    --from-file="aap-secret-reader-client-secret=${REALM_SECRETS_DIR}/aap-secret-reader-client-secret" \
    >/dev/null

  # The shared post-import machinery (fixture passwords, controller
  # realm-management roles, client-registration policies): ONE source with
  # the shared hook, parametrized by REALM.
  /bin/bash /scripts/set-passwords.sh
  echo "Keycloak share for run realm ${REALM} is ready."
}

delete_realm() {
  local token status
  token="$(mint_admin_token)"
  # 204: deleted. 404: already gone. Anything else is an error.
  status="$(keycloak_curl -sS -o /dev/null -w '%{http_code}' -X DELETE \
    -H "Authorization: Bearer ${token}" \
    "${KEYCLOAK_URL}/admin/realms/${REALM}")"
  case "${status}" in
    204|404) echo "Keycloak realm ${REALM} is deleted (HTTP ${status})." ;;
    *) echo "ERROR: deleting realm ${REALM} returned HTTP ${status}." >&2; exit 1 ;;
  esac
  # The create half's output Secret is not a release resource (the Job
  # wrote it through the API), so the uninstall does not remove it: clean
  # it up here, or it outlives the run (the runner's verification scan
  # names it a leftover).
  oc delete secret "${REALM}-realm-secrets" -n keycloak --ignore-not-found >/dev/null
}

case "${ACTION}" in
  create) create_realm ;;
  delete) delete_realm ;;
  *) echo "ERROR: ACTION must be create or delete (got '${ACTION}')." >&2; exit 1 ;;
esac
