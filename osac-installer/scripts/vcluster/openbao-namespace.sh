#!/usr/bin/env bash
# openbao-namespace.sh -- create or delete one vcluster E2E run's
# namespace in the shared outer OpenBao (OSAC-8709).
#
# A run's slice of the shared OpenBao is a namespace named after the run,
# holding the JWT auth mount, the lifecycle policy and the JWT auth
# config/role that trust the run's Keycloak realm -- without them the
# fulfillment service cannot provision a tenant's OpenBao namespace. An
# OpenBao namespace is internal state of the shared pod, not a Kubernetes
# object, so every command runs inside the pod (osac-infra, container
# server) through the `bao` CLI, and the root token is parsed from the
# bootstrap file entirely within the exec: it never reaches this runner, a
# command line or a log. Env: REMOTE_KUBECONFIG, CLUSTER_DOMAIN (create).
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# The shared OpenBao from make install-infra: pods carry app=openbao, the
# `bao` CLI runs in `server`, and the CA bundle signing the Keycloak route
# is mounted in the pod.
OPENBAO_NAMESPACE="osac-infra"
OPENBAO_POD_SELECTOR="app=openbao"
OPENBAO_CONTAINER="server"
OPENBAO_BOOTSTRAP_FILE="/vault/data/bootstrap.json"
OPENBAO_CA_BUNDLE_FILE="/vault/ca/bundle.pem"
# What the fulfillment service's OpenBao client expects (internal/vault).
OPENBAO_AUTH_PATH="jwt"
OPENBAO_POLICY="lifecycle"
OPENBAO_ROLE="lifecycle"
OPENBAO_BOUND_AUDIENCE="osac-api"
OPENBAO_TOKEN_TTL="1h"

ACTION=""
RUN=""
OPENBAO_POD=""

parse_args() {
    parse_create_delete "$@"
    require_remote_kubeconfig
    if [[ "${ACTION}" == "create" ]]; then
        require_cluster_domain
    fi
}

# The running pod: a not-yet-ready one cannot serve `bao`.
find_openbao_pod() {
    OPENBAO_POD="$(outer_kubectl -n "${OPENBAO_NAMESPACE}" get pods \
        --selector "${OPENBAO_POD_SELECTOR}" --field-selector status.phase=Running \
        -o go-template='{{range .items}}{{.metadata.name}}{{"\n"}}{{end}}' \
        | sed '/^$/d' | head -n 1)" \
        || die "Cannot list OpenBao pods (${OPENBAO_POD_SELECTOR}) in namespace ${OPENBAO_NAMESPACE}."
    [[ -n "${OPENBAO_POD}" ]] \
        || die "No running pod matches ${OPENBAO_POD_SELECTOR} in ${OPENBAO_NAMESPACE}."
    log "Using OpenBao pod ${OPENBAO_POD} in namespace ${OPENBAO_NAMESPACE}."
}

# Run a shell script inside the pod; stdin is the script (kubectl exec
# -i), the arguments after it are its positional parameters.
openbao_exec() {
    kubectl --kubeconfig "${REMOTE_KUBECONFIG}" -n "${OPENBAO_NAMESPACE}" \
        exec -i "${OPENBAO_POD}" --container "${OPENBAO_CONTAINER}" -- sh -s "$@"
}

# Shared prologue for the in-pod scripts: BAO_ADDR plus the root token,
# which stays inside the pod. $1 is always the bootstrap file path; every
# script starts with `shift`.
BAO_PROLOGUE='set -e
export BAO_ADDR=https://127.0.0.1:8200
export BAO_SKIP_VERIFY=true
[ -r "$1" ] || { echo "missing $1 in the OpenBao pod" >&2; exit 1; }
BAO_TOKEN="$(sed -n "s/.*\"root_token\": *\"\([^\"]*\)\".*/\1/p" "$1")"
[ -n "${BAO_TOKEN}" ] || { echo "no root_token in $1" >&2; exit 1; }
export BAO_TOKEN'

# Wire the run's namespace: create when absent, enable JWT auth at path jwt
# verified by type ("already exists" tolerated only for the namespace and
# the auth mount, a re-run's own output), write the lifecycle policy, and
# point the JWT auth at the run's realm with the role the fulfillment
# service logs in through.
create_namespace() {
    { printf '%s\n' "${BAO_PROLOGUE}"; cat <<'BAOEOF'
shift
RUN="$1"
ISSUER="$2"
CA_BUNDLE_FILE="$3"
AUTH_PATH="$4"
POLICY_NAME="$5"
ROLE_NAME="$6"
AUDIENCE="$7"
TOKEN_TTL="$8"

# The list output includes a header and trailing slashes; match the bare name.
# 2>/dev/null: expected-NotFound existence check; the create below fails loudly.
if bao namespace list 2>/dev/null | sed 's:/$::' | grep -qx "${RUN}"; then
    echo "OpenBao namespace ${RUN} already exists."
else
    bao namespace create "${RUN}"
    bao namespace list | sed 's:/$::' | grep -qx "${RUN}" \
        || { echo "namespace ${RUN} did not appear after creation" >&2; exit 1; }
fi

# JWT auth at path jwt, verified by type. 2>/dev/null: expected-NotFound
# existence check; the type read below is the loud backstop.
if bao auth list -namespace="${RUN}" 2>/dev/null | grep -q "^${AUTH_PATH}/"; then
    echo "JWT auth already enabled at ${AUTH_PATH} in namespace ${RUN}."
else
    bao auth enable -namespace="${RUN}" -path="${AUTH_PATH}" jwt
fi
bao read -namespace="${RUN}" -format=json "sys/auth/${AUTH_PATH}" \
    | grep -Eq '"type"[[:space:]]*:[[:space:]]*"jwt"' \
    || { echo "auth mount ${AUTH_PATH} in namespace ${RUN} is not of type jwt" >&2; exit 1; }

# Runs wire their namespaces in parallel against the same OpenBao pod: the
# policy file must be run-unique or one run's write and delete races
# another's (live-verified with three parallel creations).
POLICY_FILE=/tmp/lifecycle-policy-${RUN}.hcl
cat > "${POLICY_FILE}" <<'POLICY'
path "sys/namespaces/*" { capabilities = ["create", "read", "update", "delete", "list", "sudo"] }
path "sys/namespaces" { capabilities = ["list"] }
path "+/sys/mounts/*" { capabilities = ["create", "read", "update", "delete", "sudo"] }
path "+/sys/mounts" { capabilities = ["read", "list"] }
path "+/sys/policies/*" { capabilities = ["create", "read", "update", "delete", "list", "sudo"] }
path "+/sys/auth/*" { capabilities = ["create", "read", "update", "delete", "list", "sudo"] }
# The auth table itself: fulfillment's ListAuthWithContext (inside
# enableJWTAuth) lists it to reuse an existing jwt/ mount on re-reconcile,
# like +/sys/mounts for mountEngine. The rule matches bundled-openbao.yaml's
# lifecycle policy exactly; without it every tenant reconcile 403s where the
# jwt mount pre-exists.
path "+/sys/auth" { capabilities = ["read"] }
path "+/auth/*" { capabilities = ["create", "read", "update", "delete", "list", "sudo"] }
POLICY
bao policy write -namespace="${RUN}" "${POLICY_NAME}" "${POLICY_FILE}" >/dev/null
rm -f "${POLICY_FILE}"

bao write -namespace="${RUN}" "auth/${AUTH_PATH}/config" \
    oidc_discovery_url="${ISSUER}" \
    oidc_discovery_ca_pem=@"${CA_BUNDLE_FILE}" \
    default_role="${POLICY_NAME}" >/dev/null
bao write -namespace="${RUN}" "auth/${AUTH_PATH}/role/${ROLE_NAME}" \
    role_type=jwt \
    bound_audiences="${AUDIENCE}" \
    user_claim=sub \
    policies="${POLICY_NAME}" \
    token_ttl="${TOKEN_TTL}" >/dev/null
echo "Configured JWT auth for issuer ${ISSUER} with role ${ROLE_NAME} in namespace ${RUN}."
BAOEOF
    } | openbao_exec \
        "${OPENBAO_BOOTSTRAP_FILE}" \
        "${RUN}" \
        "https://keycloak-keycloak.${CLUSTER_DOMAIN}/realms/${RUN}" \
        "${OPENBAO_CA_BUNDLE_FILE}" \
        "${OPENBAO_AUTH_PATH}" \
        "${OPENBAO_POLICY}" \
        "${OPENBAO_ROLE}" \
        "${OPENBAO_BOUND_AUDIENCE}" \
        "${OPENBAO_TOKEN_TTL}" >&2 \
        || die "OpenBao wiring for ${RUN} failed inside pod ${OPENBAO_POD}; see the error above."
    log "OpenBao share for run ${RUN} is ready (namespace ${RUN})."
}

# Exit 0 when the namespace is absent, 1 when still listed. Any other
# failure fails the delete: a namespace left behind keeps the run's
# secrets and auth mounts in the shared store.
openbao_namespace_absent() {
    local rc=0
    { printf '%s\n' "${BAO_PROLOGUE}"; cat <<'BAOEOF'
shift
RUN="$1"
rc=0
out="$(bao namespace list 2>&1)" || rc=$?
if [ "${rc}" -ne 0 ]; then
    # bao exits 2 on errors and when no namespace exists; only the latter means absent.
    case "${out}" in *"No namespaces found"*) exit 0 ;; esac
    printf '%s\n' "${out}" >&2
    echo "cannot list OpenBao namespaces" >&2
    exit 1
fi
if printf '%s\n' "${out}" | sed 's:/$::' | grep -qx "${RUN}"; then
    exit 1
fi
exit 0
BAOEOF
    } | openbao_exec "${OPENBAO_BOOTSTRAP_FILE}" "${RUN}" >&2 || rc=$?
    return "${rc}"
}

delete_namespace() {
    # A run that never reached its OpenBao wiring has nothing to delete.
    if openbao_namespace_absent; then
        log "OpenBao namespace ${RUN} does not exist; nothing to delete."
        return 0
    fi
    # The fulfillment service creates per-tenant child namespaces under
    # the run's namespace; OpenBao refuses to delete a parent that still
    # has children (live-verified). Delete the children first. The pod has
    # no python3 or jq, and the list prints a plain JSON array of names
    # with trailing slashes: plain shell extracts them.
    { printf '%s\n' "${BAO_PROLOGUE}"; cat <<'BAOEOF'
shift
RUN="$1"
children="$(bao namespace list -namespace="${RUN}" -format=json \
    | sed -n 's/.*"\([^"]*\)\/".*/\1/p')"
for child in ${children}; do
    [ -n "$child" ] || continue
    echo "Deleting child namespace ${RUN}/${child}"
    bao namespace delete -namespace="${RUN}" "$child"
done
# Child deletions are SCHEDULED, not synchronous: OpenBao keeps listing
# a child until its background deletion completes, and the parent delete
# fails with "unable to delete namespace containing child namespaces"
# while any child still lists (live-verified on labrun3). Bounded wait:
# a stuck child must surface, not hang the delete.
i=0
while [ -n "$(bao namespace list -namespace="${RUN}" -format=json \
        | sed -n 's/.*"\([^"]*\)\/".*/\1/p' | tr -d '[:space:]')" ]; do
    i=$((i+1))
    if [ "$i" -ge 60 ]; then
        echo "Child namespaces of ${RUN} are still listed 60s after their delete" >&2
        exit 1
    fi
    sleep 1
done
bao namespace delete "${RUN}"
BAOEOF
    } | openbao_exec "${OPENBAO_BOOTSTRAP_FILE}" "${RUN}" >&2 \
        || die "Deleting OpenBao namespace ${RUN} (and its children) failed inside pod ${OPENBAO_POD}; see the error above."
    # OpenBao deletes in the background and keeps listing the namespace
    # until the deletion ends: wait for it. Env-tunable (like vcluster-
    # runtime's UID poll) so the self-test can exercise the timeout.
    retry_until "${VCLUSTER_OPENBAO_DELETE_WAIT:-120}" 5 openbao_namespace_absent \
        || die "OpenBao namespace ${RUN} is still listed ${VCLUSTER_OPENBAO_DELETE_WAIT:-120}s after the delete."
    log "Deleted OpenBao namespace ${RUN}."
}

main() {
    parse_args "$@"
    find_openbao_pod
    case "${ACTION}" in
        create) create_namespace ;;
        delete) delete_namespace ;;
    esac
}

main "$@"
