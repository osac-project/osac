#!/usr/bin/env bash
# vcluster runtime wrapper for per-run vclusters on a shared OpenShift
# "outer" cluster (OSAC-8709): one vcluster per run in namespace vc-<run>,
# the run's kubeconfig minted for the vcluster API through a passthrough
# route -- the role kind-runtime.sh plays for its Kind cluster. BOTH
# sourceable (check_prerequisites / create_cluster / delete_cluster) and an
# executable: vcluster-runtime.sh {check|create-cluster|delete-cluster} <run>
# Environment: RUN, REMOTE_KUBECONFIG, CLUSTER_DOMAIN (the API route
#   publishes vcluster-api-<run>.<domain>), VCLUSTER_OUT_DIR (default
#   <installer>/.vcluster-runs/<run>), VCLUSTER_CHART_VERSION (default
#   0.36.1, the POC-verified chart; bump it with the vcluster CLI, which
#   talks to the chart's syncer).
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# One year: the 8760h token duration the POC validated.
VCLUSTER_TOKEN_EXPIRATION_SECONDS=31536000
# The UID-range annotation appears right after namespace creation; poll
# briefly (tunable so tests can exercise the timeout quickly).
VCLUSTER_UID_POLL_TIMEOUT="${VCLUSTER_UID_POLL_TIMEOUT:-60}"
VCLUSTER_UID_POLL_INTERVAL="${VCLUSTER_UID_POLL_INTERVAL:-2}"
OUTER_DNS_NAMESPACE="openshift-dns"
OUTER_DNS_SERVICE="dns-default"
# The ClusterOrder namespace on the outer cluster (OSAC-8054). Created
# only when absent and labelled with the run; a pre-existing shared `osac`
# namespace (shared AAP, CA bundle) is never labelled or deleted.
ORDERS_NAMESPACE="osac"
INSTANCE_LABEL_KEY="osac.openshift.io/instance"
VCLUSTER_VALUES_TEMPLATE="${SCRIPT_DIR}/values.yaml.template"

# 0 exists, 1 NotFound; any other lookup error aborts, so a blind create
# can never follow an unreachable or unauthorized API server.
outer_resource_exists() {
    local kind="$1" name="$2" namespace="${3:-}"
    local -a ns_args=()
    local output
    if [[ -n "${namespace}" ]]; then
        ns_args=(-n "${namespace}")
    fi
    if output="$(outer_kubectl "${ns_args[@]+"${ns_args[@]}"}" get "${kind}" "${name}" -o name 2>&1)"; then
        return 0
    fi
    case "${output}" in
        *"NotFound"*) return 1 ;;
    esac
    die "Cannot read ${kind} ${name} on the outer cluster: ${output}"
}

check_prerequisites() {
    local missing=() cmd
    for cmd in helm kubectl oc vcluster jq curl openssl python3; do
        command -v "${cmd}" >/dev/null || missing+=("${cmd}")
    done
    if (( ${#missing[@]} > 0 )); then
        die "Missing required tools: ${missing[*]}"
    fi
    require_remote_kubeconfig
    require_cluster_domain
    log "All vcluster prerequisites met"
}

namespace_uid_annotation() {
    outer_kubectl get namespace "$1" \
        -o jsonpath='{.metadata.annotations.openshift\.io/sa\.scc\.uid-range}'
}

create_cluster() {
    local run="${1:-${RUN:-}}"
    [[ -n "${run}" ]] || die "No run name given. Pass it as an argument (create-cluster <run>) or set RUN."
    validate_run_name "${run}"
    require_remote_kubeconfig
    require_cluster_domain

    local host_namespace="vc-${run}"
    local out_dir="${VCLUSTER_OUT_DIR:-${INSTALLER_DIR}/.vcluster-runs/${run}}"

    # Get-then-create (never a blind create); deletion is name-anchored anyway.
    if outer_resource_exists namespace "${host_namespace}"; then
        log "Namespace ${host_namespace} already exists on the outer cluster"
    else
        outer_kubectl create namespace "${host_namespace}"
        outer_kubectl label namespace "${host_namespace}" "${INSTANCE_LABEL_KEY}=${run}" --overwrite
    fi

    # The chart's hook Jobs run with a fixed non-root UID; nonroot-v2 admits
    # them. Idempotent through the dry-run apply pipe.
    outer_kubectl -n "${host_namespace}" \
        create rolebinding "${run}-nonroot-v2" \
        --clusterrole=system:openshift:scc:nonroot-v2 \
        --group="system:serviceaccounts:${host_namespace}" \
        --dry-run=client -o yaml \
        | outer_kubectl -n "${host_namespace}" apply -f - \
        || die "Could not create RoleBinding ${run}-nonroot-v2 in namespace ${host_namespace}."

    # The AAP CSI driver's node plugin syncs to the host as a privileged,
    # hostPath-mounting, root-running node agent; OpenShift's admission
    # rejects it without the privileged SCC (live-verified: the synced
    # pod stuck Pending forever, "unable to validate against any
    # security context constraint"). CI's outer cluster has no SCCs at
    # all, so only OpenShift outers need this. The syncer's service
    # account is the chart's vc-<run>, the one synced pods run as.
    outer_kubectl -n "${host_namespace}" \
        create rolebinding "${run}-privileged" \
        --clusterrole=system:openshift:scc:privileged \
        --serviceaccount="${host_namespace}:vc-${run}" \
        --dry-run=client -o yaml \
        | outer_kubectl -n "${host_namespace}" apply -f - \
        || die "Could not create RoleBinding ${run}-privileged in namespace ${host_namespace}."

    local uid_annotation=""
    retry_until "${VCLUSTER_UID_POLL_TIMEOUT}" "${VCLUSTER_UID_POLL_INTERVAL}" \
        "uid_annotation=\"\$(namespace_uid_annotation '${host_namespace}')\" && [[ -n \"\${uid_annotation}\" ]]" \
        || die "Namespace ${host_namespace} has no openshift.io/sa.scc.uid-range annotation; the outer cluster must be OpenShift."
    local vcluster_uid="${uid_annotation%%/*}"
    [[ "${vcluster_uid}" =~ ^[0-9]+$ ]] \
        || die "Cannot parse a numeric UID from namespace ${host_namespace} annotation '${uid_annotation}'."

    # The outer DNS service ClusterIP, for the values template's zones.
    local outer_dns_ip
    outer_dns_ip="$(outer_kubectl -n "${OUTER_DNS_NAMESPACE}" get service "${OUTER_DNS_SERVICE}" \
        -o jsonpath='{.spec.clusterIP}')" \
        || die "Cannot read service ${OUTER_DNS_SERVICE} in ${OUTER_DNS_NAMESPACE}; is the outer cluster OpenShift?"
    [[ -n "${outer_dns_ip}" ]] \
        || die "Service ${OUTER_DNS_SERVICE} in namespace ${OUTER_DNS_NAMESPACE} has no ClusterIP."

    local api_san="${run}.${host_namespace}.svc.cluster.local"
    local api_route_host="vcluster-api-${run}.${CLUSTER_DOMAIN}"
    local host_zone="${host_namespace}.svc.cluster.local"
    mkdir -p "${out_dir}"
    local values_file="${out_dir}/vcluster-values.yaml"
    sed \
        -e "s|__VCLUSTER_UID__|${vcluster_uid}|g" \
        -e "s|__VCLUSTER_API_SAN__|${api_san}|g" \
        -e "s|__VCLUSTER_API_ROUTE_HOST__|${api_route_host}|g" \
        -e "s|__VCLUSTER_HOST_ZONE__|${host_zone}|g" \
        -e "s|__OUTER_DNS_IP__|${outer_dns_ip}|g" \
        "${VCLUSTER_VALUES_TEMPLATE}" > "${values_file}"
    if grep -q '__[A-Z_]*__' "${values_file}"; then
        die "Rendered values still contain placeholders; see ${values_file}."
    fi
    log "Rendered vcluster values to ${values_file}"

    # No pod wait after helm: --wait already waits for the statefulset.
    helm upgrade --install "${run}" vcluster \
        --repo https://charts.loft.sh \
        --version "${VCLUSTER_CHART_VERSION:-0.36.1}" \
        --repository-config='' \
        --namespace "${host_namespace}" \
        --values "${values_file}" \
        --wait --timeout 10m \
        --kubeconfig "${REMOTE_KUBECONFIG}" \
        || die "Helm could not install the vcluster release ${run} in namespace ${host_namespace}."

    # A passthrough route; the template's extraSANs carry the route host, so the
    # minted kubeconfig's CA verification holds through the SNI passthrough.
    # --port https (the NAMED port) is load-bearing: a numeric targetPort
    # leaves the passthrough backend empty and every connection EOFs.
    if outer_resource_exists route vcluster-api "${host_namespace}"; then
        log "Route vcluster-api already exists in namespace ${host_namespace}"
    else
        oc --kubeconfig "${REMOTE_KUBECONFIG}" -n "${host_namespace}" \
            create route passthrough vcluster-api \
            --service "${run}" --port https \
            --hostname "${api_route_host}" \
            || die "Could not create the vcluster API route in namespace ${host_namespace}."
    fi
    log "Published vcluster API route https://${api_route_host}"

    # Mint a long-lived admin kubeconfig. --print writes it to stdout while the
    # CLI logs to stderr (-s silences them); with --server given, the CLI stops
    # its port-forward and exits once the token is minted.
    local kubeconfig="${out_dir}/kubeconfig"
    if ! KUBECONFIG="${REMOTE_KUBECONFIG}" vcluster connect "${run}" \
        --namespace "${host_namespace}" \
        --service-account vcluster-admin \
        --cluster-role cluster-admin \
        --token-expiration "${VCLUSTER_TOKEN_EXPIRATION_SECONDS}" \
        --server "https://${api_route_host}" \
        --print -s > "${kubeconfig}"; then
        rm -f "${kubeconfig}"
        die "Could not mint the vcluster kubeconfig for run ${run}."
    fi
    if [[ ! -s "${kubeconfig}" ]]; then
        rm -f "${kubeconfig}"
        die "vcluster connect wrote an empty kubeconfig for run ${run}."
    fi
    chmod 600 "${kubeconfig}"

    kubectl --kubeconfig "${kubeconfig}" get namespace -o name >/dev/null \
        || die "The minted kubeconfig ${kubeconfig} cannot list namespaces; check the API route and DNS."

    # The orders namespace is install-outer's shared namespace (OSAC-8054:
    # the operator's baremetalworker reconciler creates InfraEnvs and lists
    # Agents there): the run REQUIRES it and never creates, labels or
    # deletes it. A run labelling it would let its teardown delete the
    # shared AAP, CA bundle and remote-access identity under every live
    # run (live-verified hazard).
    outer_resource_exists namespace "${ORDERS_NAMESPACE}" \
        || die "Namespace ${ORDERS_NAMESPACE} does not exist on the outer cluster. Run make install-outer first: it creates the shared namespace."

    log "vcluster run '${run}' is ready"
    log "  outer namespace: ${host_namespace}"
    log "  vcluster API:    https://${api_route_host}"
    log "  kubeconfig:      ${kubeconfig}"
}

delete_cluster() {
    local run="${1:-${RUN:-}}"
    [[ -n "${run}" ]] || die "No run name given. Pass it as an argument (delete-cluster <run>) or set RUN."
    validate_run_name "${run}"
    require_remote_kubeconfig

    local host_namespace="vc-${run}"

    # The Helm release BEFORE the namespace deletion: helm removes the chart's
    # cluster-scoped RBAC. --all, not the status filter: a pending-install
    # release is invisible to the default filter and still owns the name; the
    # name is matched exactly in the shell.
    local releases
    releases="$(helm list --all --short --namespace "${host_namespace}" \
        --kubeconfig "${REMOTE_KUBECONFIG}")" \
        || die "Cannot list Helm releases in namespace ${host_namespace}."
    if grep -qx -- "${run}" <<<"${releases}"; then
        helm uninstall "${run}" --namespace "${host_namespace}" --wait --timeout 10m \
            --kubeconfig "${REMOTE_KUBECONFIG}" \
            || die "Could not uninstall the vcluster release ${run} from namespace ${host_namespace}."
    else
        log "No vcluster Helm release ${run} in namespace ${host_namespace}; nothing to uninstall"
    fi

    # Then wait for the namespace cleanup: termination is asynchronous.
    outer_kubectl delete namespace "${host_namespace}" --ignore-not-found
    KUBECONFIG="${REMOTE_KUBECONFIG}" wait_for_namespace_cleanup "${host_namespace}"

    # The orders namespace is install-outer's shared namespace: a run never
    # deletes it (see create-cluster -- a run labelling it would let its
    # teardown delete the shared AAP under every live run).
    log "Namespace ${ORDERS_NAMESPACE} is the shared orders namespace; left in place."
}

# Subcommand dispatch (only when executed, not sourced).
if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    case "${1:-}" in
        check)          check_prerequisites ;;
        create-cluster) shift; create_cluster "$@" ;;
        delete-cluster) shift; delete_cluster "$@" ;;
        "")
            err "usage: vcluster-runtime.sh {check|create-cluster <run>|delete-cluster <run>}"
            exit 2
            ;;
        *)
            err "unknown subcommand: ${1}"
            err "usage: vcluster-runtime.sh {check|create-cluster <run>|delete-cluster <run>}"
            exit 2
            ;;
    esac
fi
