#!/usr/bin/env bash
# bootstrap-vcluster.sh -- prepare the inside of one run's vcluster for the
# OSAC install (OSAC-8709): the osac/osac-kafka namespaces, the system:admin
# ClusterRoleBinding the E2E suites act through, cert-manager at the version
# the installer pins, the shared CI certificate authority (default-ca secret
# + ClusterIssuer), the CA bundle and openshift-service-ca.crt ConfigMaps,
# the AAP admin password, and the <run>-aap ServiceAccount with its one-year
# token (vcluster Secret aap-vcluster-token plus $VCLUSTER_OUT_DIR/aap-token)
# the shared AAP launches the run's job pods with and config-as-code reads.
# Env: KUBECONFIG (defaults to $VCLUSTER_OUT_DIR/kubeconfig),
# REMOTE_KUBECONFIG (create), VCLUSTER_OUT_DIR, AAP_INSTANCE (default
# osac-aap), AAP_NAMESPACE (default osac). `create` fails loudly on the
# first missing input. `delete` removes only the cluster-scoped RBAC, the
# ServiceAccount and the token Secret; down calls it BEFORE delete-cluster,
# so the vcluster API is alive here and every failure other than an
# already-deleted object is fatal.
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# Outer-cluster namespaces fixed by `make install-infra PLATFORM=openshift
# PROFILE=vmaas-ci NS=osac`.
OUTER_CERT_MANAGER_NAMESPACE="cert-manager"
OUTER_OSAC_NAMESPACE="osac"
AAP_INSTANCE="${AAP_INSTANCE:-osac-aap}"
AAP_NAMESPACE="${AAP_NAMESPACE:-osac}"

# osac is the release namespace; osac-kafka holds the metering Kafka
# secrets the pods' initContainers read by local API.
VCLUSTER_OSAC_NAMESPACE="osac"
VCLUSTER_KAFKA_NAMESPACE="osac-kafka"

# One year, the duration the verified lab artifact validated.
AAP_TOKEN_DURATION="8760h"

ACTION=""
RUN=""

parse_args() {
    parse_create_delete "$@"
    VCLUSTER_OUT_DIR="${VCLUSTER_OUT_DIR:-${INSTALLER_DIR}/.vcluster-runs/${RUN}}"
    # Defaults to the file vcluster-runtime.sh writes for this run.
    KUBECONFIG="${KUBECONFIG:-${VCLUSTER_OUT_DIR}/kubeconfig}"
    # The cert-manager target reads the ambient KUBECONFIG.
    export KUBECONFIG
}

require_create_env() {
    [[ -n "${REMOTE_KUBECONFIG:-}" ]] \
        || die "REMOTE_KUBECONFIG is required: point it at the outer cluster's kubeconfig."
    [[ -f "${REMOTE_KUBECONFIG}" ]] \
        || die "REMOTE_KUBECONFIG (${REMOTE_KUBECONFIG}) is not a file."
    [[ -f "${KUBECONFIG}" ]] \
        || die "The vcluster kubeconfig ${KUBECONFIG} is not a file; did create-cluster run?"
}

copy_configmap_key() {
    local source_namespace="$1" source_configmap="$2" key="$3"
    local destination_namespace="$4" destination_configmap="$5"
    local value_file="${WORK_DIR}/${source_configmap}.${key}"
    outer_kubectl -n "${source_namespace}" get configmap "${source_configmap}" \
        -o jsonpath="{.data.${key//./\\.}}" >"${value_file}" \
        || die "ConfigMap ${source_configmap} is missing in namespace ${source_namespace} of the outer cluster."
    [[ -s "${value_file}" ]] \
        || die "Key ${key} of ConfigMap ${source_configmap} in ${source_namespace} is empty."
    vcluster_kubectl -n "${destination_namespace}" create configmap "${destination_configmap}" \
        --from-file="${key}=${value_file}" --dry-run=client -o yaml \
        | vcluster_kubectl -n "${destination_namespace}" apply -f - \
        || die "Cannot create configmap ${destination_configmap} in vcluster namespace ${destination_namespace}."
    log "Created configmap ${destination_configmap} in vcluster namespace ${destination_namespace}."
}

create_namespaces() {
    local namespace
    for namespace in "${VCLUSTER_OSAC_NAMESPACE}" "${VCLUSTER_KAFKA_NAMESPACE}"; do
        vcluster_kubectl create namespace "${namespace}" --dry-run=client -o yaml \
            | vcluster_kubectl -n "${namespace}" apply -f - \
            || die "Cannot create namespace ${namespace} in the vcluster."
    done
    log "Namespaces ${VCLUSTER_OSAC_NAMESPACE} and ${VCLUSTER_KAFKA_NAMESPACE} exist in the vcluster."
}

bind_system_admin() {
    # The E2E suites act as system:admin, OpenShift's admin user, which a
    # vcluster has no such user for: bind it to cluster-admin there.
    vcluster_kubectl create clusterrolebinding osac-e2e-system-admin \
        --clusterrole=cluster-admin --user=system:admin \
        --dry-run=client -o yaml \
        | vcluster_kubectl apply -f - \
        || die "Cannot bind system:admin to cluster-admin in the vcluster."
    log "Bound system:admin to cluster-admin in the vcluster."
}

install_cert_manager() {
    # The installer's target pins the chart and version; the exported
    # KUBECONFIG points it at the vcluster.
    make -C "${INSTALLER_DIR}" cert-manager \
        || die "The installer's cert-manager target failed for the vcluster."
    log "cert-manager is installed in the vcluster."
}

copy_certificate_authority() {
    # The CA the osac chart issues the database client certificates from.
    # The copy lands in the vcluster's cert-manager namespace, the one
    # cert-manager reads ClusterIssuer CA secrets from (POC-verified; a
    # copy into the release namespace leaves the issuer NotReady).
    copy_secret_verbatim "${OUTER_CERT_MANAGER_NAMESPACE}" default-ca \
        cert-manager default-ca

    vcluster_kubectl apply -f - <<'EOF' || die "Cannot create the default-ca ClusterIssuer in the vcluster."
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: default-ca
spec:
  ca:
    secretName: default-ca
EOF

    # Prove the issuer can sign with the copied CA before OSAC depends on it.
    vcluster_kubectl wait --for=condition=Ready clusterissuer/default-ca \
        --timeout=120s \
        || die "ClusterIssuer default-ca did not become Ready in the vcluster."
    log "ClusterIssuer default-ca is Ready in the vcluster."
}

create_aap_service_account() {
    # Staged as Secret aap-vcluster-token (key token) for the chart's
    # config-as-code, which registers the run's AAP job credential from it;
    # the file copy serves out-of-band consumers.
    vcluster_kubectl -n "${VCLUSTER_OSAC_NAMESPACE}" create serviceaccount "${RUN}-aap" \
        --dry-run=client -o yaml \
        | vcluster_kubectl -n "${VCLUSTER_OSAC_NAMESPACE}" apply -f - \
        || die "Cannot create ServiceAccount ${RUN}-aap in the vcluster."
    vcluster_kubectl create clusterrolebinding "${RUN}-aap" \
        --clusterrole=cluster-admin \
        --serviceaccount="${VCLUSTER_OSAC_NAMESPACE}:${RUN}-aap" \
        --dry-run=client -o yaml \
        | vcluster_kubectl apply -f - \
        || die "Cannot bind ServiceAccount ${RUN}-aap to cluster-admin in the vcluster."

    local aap_token token_file="${WORK_DIR}/aap-token"
    aap_token="$(vcluster_kubectl -n "${VCLUSTER_OSAC_NAMESPACE}" create token "${RUN}-aap" \
        --duration "${AAP_TOKEN_DURATION}")" \
        || die "Could not mint a ${AAP_TOKEN_DURATION} token for ${RUN}-aap in the vcluster."
    [[ -n "${aap_token}" ]] \
        || die "kubectl create token for ${RUN}-aap returned an empty token."
    printf '%s' "${aap_token}" >"${token_file}"
    vc_secret_from_files "${VCLUSTER_OSAC_NAMESPACE}" aap-vcluster-token "token=${token_file}"

    mkdir -p "${VCLUSTER_OUT_DIR}"
    # Secret-bearing file: mode 600, and the token is never echoed.
    (umask 077 && printf '%s' "${aap_token}" >"${VCLUSTER_OUT_DIR}/aap-token")
    log "ServiceAccount ${RUN}-aap and its token are ready (token file: ${VCLUSTER_OUT_DIR}/aap-token)."
}

cmd_create() {
    require_create_env
    WORK_DIR="$(mktemp -d)"
    trap 'rm -rf -- "${WORK_DIR}"' EXIT

    create_namespaces
    bind_system_admin
    install_cert_manager
    copy_certificate_authority
    copy_configmap_key "${OUTER_OSAC_NAMESPACE}" ca-bundle bundle.pem \
        "${VCLUSTER_OSAC_NAMESPACE}" ca-bundle
    # OpenShift injects an openshift-service-ca.crt projection into every pod's
    # service-account volume; the syncer rewrites the referenced ConfigMap name
    # on the host copy, so the vcluster must have the same ConfigMap or every
    # AAP job pod stays in ContainerCreating -- BEFORE the install, whose hooks
    # are the first pods that need it.
    copy_configmap_key "${OUTER_OSAC_NAMESPACE}" openshift-service-ca.crt service-ca.crt \
        "${VCLUSTER_OSAC_NAMESPACE}" openshift-service-ca.crt
    copy_secret_verbatim "${AAP_NAMESPACE}" "${AAP_INSTANCE}-admin-password" \
        "${VCLUSTER_OSAC_NAMESPACE}" "${AAP_INSTANCE}-admin-password"
    create_aap_service_account
    log "vcluster bootstrap for run ${RUN} is complete."
}

# NotFound counts as success; every other failure is fatal, because down
# calls this while the vcluster is alive.
vc_delete() {
    local resource="$1" name="$2" namespace="${3:-}"
    local -a ns_args=()
    local output
    if [[ -n "${namespace}" ]]; then
        ns_args=(-n "${namespace}")
    fi
    if output="$(vcluster_kubectl "${ns_args[@]+"${ns_args[@]}"}" delete "${resource}" "${name}" 2>&1)"; then
        log "Deleted ${resource} ${name} from the vcluster."
    else
        case "${output}" in
            *"NotFound"*)
                log "${resource} ${name} is already gone."
                ;;
            *)
                die "Could not delete ${resource} ${name} from the vcluster: ${output}"
                ;;
        esac
    fi
}

cmd_delete() {
    if [[ ! -f "${KUBECONFIG:-}" ]]; then
        warn "The vcluster kubeconfig ${KUBECONFIG:-<unset>} is not a file; the run never bootstrapped, nothing to delete inside the vcluster."
        return 0
    fi
    vc_delete clusterrolebinding osac-e2e-system-admin
    vc_delete clusterrolebinding "${RUN}-aap"
    vc_delete serviceaccount "${RUN}-aap" "${VCLUSTER_OSAC_NAMESPACE}"
    vc_delete secret aap-vcluster-token "${VCLUSTER_OSAC_NAMESPACE}"
    log "vcluster bootstrap cleanup for run ${RUN} is complete."
}

parse_args "$@"
case "${ACTION}" in
    create) cmd_create ;;
    delete) cmd_delete ;;
esac
