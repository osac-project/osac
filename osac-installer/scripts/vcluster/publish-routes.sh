#!/usr/bin/env bash
# publish-routes.sh -- publish the run's four component routes on the OUTER
# cluster, in namespace vc-<run> (OSAC-8709). The osac chart renders them
# (values/vcluster-ci, service.remoteRoutes); this script keeps the Route
# documents, applies them and reconciles each backend with the service the
# vcluster syncer created. The syncer names a synced service
# <service>-x-<vcluster namespace>-x-<vcluster name>, so before the install
# the backend is that predicted name, after it the discovered -x- suffixed
# match. Both modes are idempotent: every step applies or patches.
# Run with --pre-install BEFORE `make install-osac`: the console-proxy fetches
# its JWKS through the run's external hostname and blocks helm --wait until
# the route answers, so a route-less fresh install deadlocks. A route to a
# not-yet-existing service is fine there, and no Admitted wait runs (routes
# cannot admit before their backends exist). Run again without --pre-install
# after the install to reconcile backends and wait for admission.
# Usage: REMOTE_KUBECONFIG=<outer kubeconfig> CLUSTER_DOMAIN=<domain>
#   [SUITE=<vmaas|bmaas|caas>] publish-routes.sh create <run> [--pre-install]
# Env: RUN (or the argument), REMOTE_KUBECONFIG, CLUSTER_DOMAIN, SUITE
#   (default vmaas), VCLUSTER_OUT_DIR (holds instance-values.yaml).
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

INSTANCE_LABEL_KEY="osac.openshift.io/instance"

# The chart's services sync into the host namespace as
# <service>-x-osac-x-<run>; the install uses NS=osac, not configurable.
VCLUSTER_OSAC_NAMESPACE="osac"

# Route name (== chart service stem == hostname stem), service port, TLS
# termination and, for edge routes, the insecure policy. The fulfillment
# APIs are gRPC passthrough; the UI and metering echo adapter are edge
# routes. These shapes are the pinned chart interface verified below.
ROUTE_SPECS=(
    "fulfillment-api|external-api|passthrough|"
    "fulfillment-internal-api|internal-api|passthrough|"
    "osac-ui|http|edge|Redirect"
    "osac-metering-echo-adapter|http|edge|Redirect"
)

# How long to wait for the router to admit a route (60 attempts, 2s apart).
ROUTE_ADMIT_TIMEOUT=120
ROUTE_ADMIT_INTERVAL=2

RUN=""
PRE_INSTALL="false"
HOST_NAMESPACE=""
ROUTES_FILE=""
# The route the admit-wait condition probes.
WAITING_ROUTE=""

parse_args() {
    [[ "${1:-}" == "create" ]] || { err "usage: publish-routes.sh create <run> [--pre-install]"; exit 2; }
    shift
    while [[ $# -gt 0 ]]; do
        case "$1" in
            --pre-install)
                PRE_INSTALL="true"
                shift
                ;;
            *)
                [[ -z "${RUN}" ]] || die "Exactly one run name is required."
                RUN="$1"
                shift
                ;;
        esac
    done
    [[ -n "${RUN}" ]] || { err "usage: publish-routes.sh create <run> [--pre-install]"; exit 2; }
}

require_env() {
    validate_run_name "${RUN}"
    SUITE="${SUITE:-vmaas}"
    require_suite
    require_remote_kubeconfig
    require_cluster_domain
    VCLUSTER_OUT_DIR="${VCLUSTER_OUT_DIR:-${INSTALLER_DIR}/.vcluster-runs/${RUN}}"
    [[ -f "${VCLUSTER_OUT_DIR}/instance-values.yaml" ]] \
        || die "The per-run overlay ${VCLUSTER_OUT_DIR}/instance-values.yaml is missing. Run overlay.sh render ${RUN} first."
    # helm template runs from osac-installer, so a relative output
    # directory must be made absolute first.
    case "${VCLUSTER_OUT_DIR}" in
        /*) ;;
        *) VCLUSTER_OUT_DIR="${PWD}/${VCLUSTER_OUT_DIR}" ;;
    esac
    HOST_NAMESPACE="vc-${RUN}"
}

route_jsonpath() {
    local route="$1" jsonpath="$2"
    outer_kubectl -n "${HOST_NAMESPACE}" get route "${route}" -o jsonpath="${jsonpath}"
}

# The syncer's name for a chart service, used pre-install.
syncer_service_name() {
    echo "$1-x-${VCLUSTER_OSAC_NAMESPACE}-x-${RUN}"
}

# Prefer the syncer's -x- suffixed match over the bare chart name. Fails
# loudly when no service exists (post-install) or the match is ambiguous.
resolve_service() {
    local component="$1"
    local names name match=""
    names="$(outer_kubectl -n "${HOST_NAMESPACE}" get services \
        -o go-template='{{range .items}}{{.metadata.name}}{{"\n"}}{{end}}')" \
        || die "Cannot list services in namespace ${HOST_NAMESPACE} of the outer cluster."
    for name in ${names}; do
        if [[ "${name}" == "${component}-x-"* ]]; then
            [[ -z "${match}" ]] \
                || die "Services in ${HOST_NAMESPACE} match ${component} ambiguously (${match}, ${name})."
            match="${name}"
        fi
    done
    if [[ -n "${match}" ]]; then
        RESOLVED_SERVICE="${match}"
        return 0
    fi
    for name in ${names}; do
        if [[ "${name}" == "${component}" ]]; then
            RESOLVED_SERVICE="${name}"
            return 0
        fi
    done
    return 1
}

# Verify one applied route against the pinned chart shape.
verify_route_shape() {
    local route="$1" port="$2" termination="$3" insecure_policy="$4"
    local spec label jsonpath expected value
    local -a checks=(
        "host|{.spec.host}|${route}-${RUN}.${CLUSTER_DOMAIN}"
        "TLS termination|{.spec.tls.termination}|${termination}"
        "target port|{.spec.port.targetPort}|${port}"
    )
    if [[ -n "${insecure_policy}" ]]; then
        checks+=("insecure policy|{.spec.tls.insecureEdgeTerminationPolicy}|${insecure_policy}")
    fi
    for spec in "${checks[@]}"; do
        IFS='|' read -r label jsonpath expected <<<"${spec}"
        value="$(route_jsonpath "${route}" "${jsonpath}")" \
            || die "Cannot read the ${label} of route ${route} in namespace ${HOST_NAMESPACE}."
        [[ "${value}" == "${expected}" ]] \
            || die "Route ${route} has ${label} '${value}', expected '${expected}'."
    done
}

# Patch the route's backend only when it differs.
reconcile_route_backend() {
    local route="$1" service="$2"
    local current
    current="$(route_jsonpath "${route}" '{.spec.to.name}')" \
        || die "Cannot read the backend of route ${route}."
    if [[ "${current}" == "${service}" ]]; then
        return 0
    fi
    outer_kubectl -n "${HOST_NAMESPACE}" patch route "${route}" --type merge \
        -p "{\"spec\":{\"to\":{\"name\":\"${service}\"}}}" >/dev/null \
        || die "Cannot point route ${route} at service ${service}."
    log "Route ${route} now targets service ${service}."
}

# Admit-wait condition. A NotFound read re-applies the rendered manifest
# and keeps waiting; any other read failure is fatal.
route_admitted_or_reapply() {
    local admitted
    if admitted="$(route_jsonpath "${WAITING_ROUTE}" \
        '{.status.ingress[0].conditions[?(@.type=="Admitted")].status}' 2>&1)"; then
        [[ "${admitted}" == "True" ]]
    elif [[ "${admitted}" == *"NotFound"* ]]; then
        log "Route ${WAITING_ROUTE} disappeared; re-applying the rendered manifest."
        outer_kubectl apply -f - <"${ROUTES_FILE}" >/dev/null \
            || die "Cannot re-apply the routes for run ${RUN}."
        return 1
    else
        die "Cannot read route ${WAITING_ROUTE} in namespace ${HOST_NAMESPACE}: ${admitted}"
    fi
}

# An unadmitted route answers nothing; the console-proxy depends on this gate.
wait_for_route_admitted() {
    WAITING_ROUTE="$1"
    retry_until "${ROUTE_ADMIT_TIMEOUT}" "${ROUTE_ADMIT_INTERVAL}" route_admitted_or_reapply \
        || die "Route ${WAITING_ROUTE} did not report Admitted=True within ${ROUTE_ADMIT_TIMEOUT}s."
    log "Route ${WAITING_ROUTE} is admitted."
}

main() {
    parse_args "$@"
    require_env

    WORK_DIR="$(mktemp -d)"
    trap 'rm -rf -- "${WORK_DIR}"' EXIT
    ROUTES_FILE="${WORK_DIR}/routes.yaml"

    render_osac_suite \
        --set service.remoteRoutes.enabled=true \
        --set-string "service.remoteRoutes.namespace=${HOST_NAMESPACE}" \
        >"${WORK_DIR}/render.yaml"
    local route_count
    route_count="$(extract_docs Route "${WORK_DIR}/render.yaml" "${ROUTES_FILE}")" \
        || die "Splitting the chart render into Route documents failed."
    [[ "${route_count}" -gt 0 ]] \
        || die "The chart rendered no Route documents; is service.remoteRoutes.enabled set?"
    log "Rendered ${route_count} Route document(s) for run ${RUN}."

    outer_kubectl apply -f - <"${ROUTES_FILE}" >/dev/null \
        || die "Cannot apply the routes for run ${RUN} to namespace ${HOST_NAMESPACE}."

    local route port termination insecure_policy
    while IFS='|' read -r route port termination insecure_policy; do
        if [[ -z "${route}" ]]; then
            continue
        fi
        # Run-owned marker: findable by label as well as by namespace.
        outer_kubectl -n "${HOST_NAMESPACE}" label route "${route}" \
            "${INSTANCE_LABEL_KEY}=${RUN}" --overwrite >/dev/null \
            || die "Cannot label route ${route} with ${INSTANCE_LABEL_KEY}=${RUN}."
        verify_route_shape "${route}" "${port}" "${termination}" "${insecure_policy}"
        if [[ "${PRE_INSTALL}" == "true" ]]; then
            # The services do not exist yet; the syncer's documented naming
            # is the best available backend at this stage.
            reconcile_route_backend "${route}" "$(syncer_service_name "${route}")"
        else
            if ! resolve_service "${route}"; then
                die "No service for ${route} in ${HOST_NAMESPACE}; publish with --pre-install before the install."
            fi
            reconcile_route_backend "${route}" "${RESOLVED_SERVICE}"
        fi
    done < <(printf '%s\n' "${ROUTE_SPECS[@]}")

    if [[ "${PRE_INSTALL}" == "true" ]]; then
        log "Routes for run ${RUN} published pre-install in namespace ${HOST_NAMESPACE} (predicted backends, no admission wait)."
        log "Run this command again without --pre-install after install-osac to reconcile the backends and wait for admission."
    else
        while IFS='|' read -r route _; do
            if [[ -n "${route}" ]]; then
                wait_for_route_admitted "${route}"
            fi
        done < <(printf '%s\n' "${ROUTE_SPECS[@]}")
        log "Routes for run ${RUN} are published and admitted in namespace ${HOST_NAMESPACE}."
    fi
}

main "$@"
