#!/usr/bin/env bash
# dev-full: provision a ready-to-use tenant so the browser "create a VM" flow works.
#
# Why this exists (the chain of facts that makes it necessary):
#   - Networking resources (VirtualNetwork/Subnet/SecurityGroup) cannot live in the
#     reserved 'shared'/'system' tenants, so a real tenant is required.
#   - A regular user's tenant is derived from the Keycloak *organization* claim
#     (groups map to tenants only for service accounts). With no organization the
#     claim is empty and the API returns "failed to determine assignable tenants".
#   - JIT provisioning creates the *user record* on first authenticated call, but it
#     requires the DB tenant to already exist ("tenant '<t>' doesn't exist" otherwise).
#   - The Tenants API is gRPC-only (not exposed over REST), so the DB tenant is
#     created with a throwaway in-cluster grpcurl pod. This keeps the host
#     dependency-free: only kubectl is needed, no host grpcurl. The Pod receives
#     a short-lived Keycloak Fulfillment token through a temporary Secret.
#
# What this does (all idempotent -- safe to re-run):
#   1. Create the DB tenant via the private gRPC Tenants API. Creating the tenant
#      auto-provisions its default VirtualNetwork + Subnet + SecurityGroup (tenant
#      onboarding), so no network seeding is needed here.
#   2. Create a matching, enabled Keycloak organization.
#   3. Add the dev users (default tenant1_user, tenant1_admin) as organization
#      members so their tokens carry the organization claim and they can log in to
#      the UI and manage resources in the tenant.
#
# Requires KUBECONFIG to point at the kind cluster (set by the Makefile).
#
# Usage: provision-tenant.sh [osac-namespace]
#   Env overrides: TENANT, TENANT_USERS (comma-separated), KC_NS, KC_REALM,
#                  INTERNAL_SVC, INTERNAL_PORT, GRPCURL_IMAGE

set -euo pipefail

NS="${1:-${NS:-osac}}"
TENANT="${TENANT:-tenant1}"
TENANT_USERS="${TENANT_USERS:-tenant1_user,tenant1_admin}"
KC_NS="${KC_NS:-keycloak}"
KC_REALM="${KC_REALM:-osac}"
INTERNAL_SVC="${INTERNAL_SVC:-fulfillment-internal-api}"
INTERNAL_PORT="${INTERNAL_PORT:-8001}"
GRPCURL_IMAGE="${GRPCURL_IMAGE:-docker.io/fullstorydev/grpcurl:latest}"
CA_FILE="${CA_FILE:-}"
TEMP_CA_FILE=""
PF_PID=""
POD_NAME=""
TOKEN_SECRET_NAME=""

log()  { echo "[+] $*"; }
warn() { echo "[!] $*" >&2; }

source /scripts/fulfillment-auth.sh

cleanup() {
  if [[ -n "${POD_NAME}" ]]; then
    kubectl -n "${NS}" delete pod "${POD_NAME}" --ignore-not-found >/dev/null 2>&1 || true
  fi
  if [[ -n "${TOKEN_SECRET_NAME}" ]]; then
    kubectl -n "${NS}" delete secret "${TOKEN_SECRET_NAME}" --ignore-not-found >/dev/null 2>&1 || true
  fi
  if [[ -n "${PF_PID}" ]]; then
    kill "${PF_PID}" 2>/dev/null || true
    wait "${PF_PID}" 2>/dev/null || true
  fi
  if [[ -n "${TEMP_CA_FILE}" ]]; then
    rm -f "${TEMP_CA_FILE}"
  fi
}
trap cleanup EXIT

# The chart hook mounts this ConfigMap. The standalone dev-full script runs on
# the host, so fetch the same public CA bundle into a temporary file there.
if [[ ! -r "${CA_FILE}" ]]; then
  TEMP_CA_FILE=$(mktemp)
  CA_FILE="${TEMP_CA_FILE}"
  kubectl -n "${NS}" get configmap ca-bundle \
    -o jsonpath='{.data.bundle\.pem}' > "${CA_FILE}"
  [[ -s "${CA_FILE}" ]] || { warn "ca-bundle ConfigMap in ${NS} has no bundle.pem"; exit 1; }
fi

log "Provisioning tenant '${TENANT}' in namespace '${NS}'..."

# ── 1. Create the DB tenant via the private gRPC Tenants API ────────────────────
# Tenants is gRPC-only. Run grpcurl in-cluster so no host grpcurl is required.
# The short-lived Fulfillment token is stored in a temporary Secret and exposed
# to the Pod through an environment reference, not embedded in its spec. grpcurl
# verifies the internal service certificate against the mounted CA bundle and
# its service DNS name.
# AlreadyExists is treated as success (re-run friendly).
fulfillment_token="$(get_fulfillment_access_token)"
pod="osac-provision-tenant-$$"
POD_NAME="${pod}"
TOKEN_SECRET_NAME="osac-provision-tenant-token-$$"
kubectl -n "${NS}" delete pod "${pod}" --ignore-not-found >/dev/null 2>&1 || true
kubectl -n "${NS}" delete secret "${TOKEN_SECRET_NAME}" --ignore-not-found >/dev/null 2>&1 || true
printf '%s' "${fulfillment_token}" \
  | kubectl -n "${NS}" create secret generic "${TOKEN_SECRET_NAME}" \
      --from-file=token=/dev/stdin --dry-run=client -o yaml \
  | kubectl -n "${NS}" apply -f - >/dev/null
unset fulfillment_token
export POD_NAME="${pod}" TOKEN_SECRET_NAME GRPCURL_IMAGE NS TENANT CA_FILE
export INTERNAL_ADDRESS="${INTERNAL_ADDRESS:-${INTERNAL_SVC}.${NS}.svc.cluster.local:${INTERNAL_PORT}}"
export SERVER_NAME="${SERVER_NAME:-}"
# The admin-binding curl below follows the same routing as the grpcurl
# dial: under gatewayapi it connects to the Gateway's Service while TLS
# presents the internal hostname.
if [[ -n "${SERVER_NAME}" ]]; then
  export CONNECT_TO="${INTERNAL_ADDRESS}"
fi
pod_manifest=$(python3 - <<'PY'
import json
import os

namespace = os.environ["NS"]
pod_name = os.environ["POD_NAME"]
payload = {"object": {"metadata": {"name": os.environ["TENANT"]}}}
server_name = os.environ.get("SERVER_NAME", "")
container_args = [
    "-expand-headers",
    "-cacert", "/etc/ca-bundle/bundle.pem",
]
if server_name:
    # The dial address is the Gateway Service; the SNI selects the
    # gateway's internal listener serving the internal hostname.
    container_args += ["-servername", server_name]
container_args += [
    "-H", "authorization: Bearer ${FULFILLMENT_TOKEN}",
    "-d", json.dumps(payload),
    os.environ["INTERNAL_ADDRESS"],
    "osac.private.v1.Tenants/Create",
]
manifest = {
    "apiVersion": "v1",
    "kind": "Pod",
    "metadata": {"name": pod_name, "namespace": namespace},
    "spec": {
        "restartPolicy": "Never",
        "automountServiceAccountToken": False,
        "containers": [{
            "name": "grpcurl",
            "image": os.environ["GRPCURL_IMAGE"],
            "command": ["grpcurl"],
            "args": container_args,
            "env": [{"name": "FULFILLMENT_TOKEN", "valueFrom": {
                "secretKeyRef": {"name": os.environ["TOKEN_SECRET_NAME"], "key": "token"},
            }}],
            "volumeMounts": [{"name": "ca-bundle", "mountPath": "/etc/ca-bundle", "readOnly": True}],
        }],
        "volumes": [{"name": "ca-bundle", "configMap": {"name": "ca-bundle", "items": [{"key": "bundle.pem", "path": "bundle.pem"}]}}],
    },
}
print(json.dumps(manifest))
PY
)
printf '%s\n' "${pod_manifest}" | kubectl -n "${NS}" apply -f - >/dev/null

# Wait for the one-shot pod to finish (Succeeded or Failed), then read its output.
phase=""
for _ in $(seq 1 60); do
  phase=$(kubectl -n "${NS}" get pod "${pod}" -o jsonpath='{.status.phase}' 2>/dev/null || true)
  [[ "${phase}" == "Succeeded" || "${phase}" == "Failed" ]] && break
  sleep 2
done
out=$(kubectl -n "${NS}" logs "${pod}" 2>/dev/null || true)
kubectl -n "${NS}" delete pod "${pod}" --ignore-not-found >/dev/null 2>&1 || true
kubectl -n "${NS}" delete secret "${TOKEN_SECRET_NAME}" --ignore-not-found >/dev/null 2>&1 || true
TOKEN_SECRET_NAME=""

if [[ "${phase}" == "Succeeded" ]]; then
  log "  tenant '${TENANT}' created (default network auto-provisioned)"
elif echo "${out}" | grep -qi "AlreadyExists"; then
  log "  tenant '${TENANT}' already exists"
else
  warn "  tenant create did not succeed (phase=${phase:-unknown}):"
  echo "${out}" | sed 's/^/      /' >&2
  exit 1
fi

# Kind dev-full disables provider networking. The operator places these VMs in
# the Tenant namespace and uses the default pod network with masquerade, so this
# hook does not wait for provider-created Subnet namespaces or CUDNs.

# ── 2 & 3. Keycloak organization + membership ───────────────────────────────────
# Port-forward Keycloak and drive its admin API to create an enabled organization
# matching the tenant and add the dev users as members. Use the service DNS name
# for SNI/hostname verification while the connection is forwarded to localhost.
admin_pw=$(kubectl -n "${KC_NS}" get secret keycloak-admin-credentials \
  -o jsonpath='{.data.admin-password}' | base64 -d)

kubectl -n "${KC_NS}" port-forward svc/keycloak 18443:443 >/dev/null 2>&1 &
PF_PID=$!

KC_HOST="keycloak.${KC_NS}.svc.cluster.local"
KC="https://${KC_HOST}:18443"
CURL_RESOLVE=(--resolve "${KC_HOST}:18443:127.0.0.1" --cacert "${CA_FILE}" --noproxy "${KC_HOST}")
KC_READY=false
for _ in $(seq 1 30); do
  if ! kill -0 "${PF_PID}" 2>/dev/null; then
    echo 'Keycloak port-forward exited before becoming ready' >&2
    exit 1
  fi
  if curl -fsS --connect-timeout 1 --max-time 5 "${CURL_RESOLVE[@]}" \
    -o /dev/null "${KC}/realms/master/.well-known/openid-configuration"; then
    KC_READY=true
    break
  fi
  sleep 2
done
if [[ "${KC_READY}" != true ]]; then
  echo 'Timed out waiting for Keycloak port-forward to become ready' >&2
  exit 1
fi

kc_token=$(curl -fsS "${CURL_RESOLVE[@]}" -X POST "${KC}/realms/master/protocol/openid-connect/token" \
  -d client_id=admin-cli -d username=admin -d "password=${admin_pw}" \
  -d grant_type=password \
  | python3 -c "import json,sys; print(json.load(sys.stdin)['access_token'])")

KCURL=(curl -sS "${CURL_RESOLVE[@]}" -H "Authorization: Bearer ${kc_token}" -H "Content-Type: application/json")

# find_org_id <name> — prints the organization id, or '' if absent.
find_org_id() {
  "${KCURL[@]}" "${KC}/admin/realms/${KC_REALM}/organizations?exact=true&search=$1" \
    | python3 -c "import json,sys; print(next((o['id'] for o in json.load(sys.stdin) if o.get('name')=='$1'), ''))" 2>/dev/null || true
}

# Create the organization (idempotent: 201 created, 409 already exists both OK).
code=$("${KCURL[@]}" -o /dev/null -w "%{http_code}" \
  -X POST "${KC}/admin/realms/${KC_REALM}/organizations" \
  -d "{\"name\":\"${TENANT}\",\"alias\":\"${TENANT}\",\"enabled\":true,\"domains\":[{\"name\":\"${TENANT}.localhost\",\"verified\":true}]}")
case "${code}" in
  201) log "  organization '${TENANT}' created" ;;
  409) log "  organization '${TENANT}' already exists" ;;
  *)   warn "  organization create returned HTTP ${code}" ;;
esac

org_id=$(find_org_id "${TENANT}")
if [[ -z "${org_id}" ]]; then
  warn "  could not resolve organization id for '${TENANT}' — skipping membership"
  exit 1
fi

# Add each dev user as an organization member (idempotent).
IFS=',' read -ra users <<< "${TENANT_USERS}"
for u in "${users[@]}"; do
  u="${u// /}"
  [[ -z "${u}" ]] && continue
  uid=$("${KCURL[@]}" "${KC}/admin/realms/${KC_REALM}/users?username=${u}&exact=true" \
    | python3 -c "import json,sys; d=json.load(sys.stdin); print(d[0]['id'] if d else '')" 2>/dev/null || true)
  if [[ -z "${uid}" ]]; then
    warn "    user '${u}' not found — skipping"
    continue
  fi
  code=$("${KCURL[@]}" -o /dev/null -w "%{http_code}" \
    -X POST "${KC}/admin/realms/${KC_REALM}/organizations/${org_id}/members" -d "\"${uid}\"")
  case "${code}" in
    201) log "    member added: ${u}" ;;
    409) log "    member already present: ${u}" ;;
    *)   warn "    adding member '${u}' returned HTTP ${code}"; continue ;;
  esac
  case "${u}" in
    tenant1_admin|tenant2_admin)
      get_fulfillment_access_token | python3 "/scripts/bind-dev-tenant-admin.py" \
        "${SERVER_NAME:-${INTERNAL_SVC}.${NS}.svc.cluster.local}}" "${INTERNAL_PORT}" "${CA_FILE}" "${TENANT}" "${u}" "${uid}"
      ;;
  esac
done

log "Tenant '${TENANT}' ready — log in as one of: ${TENANT_USERS} (password: keycloak default-user-password)"
