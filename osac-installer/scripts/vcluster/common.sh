#!/usr/bin/env bash
# Shared helpers for the vcluster run scripts (OSAC-8709). Every script in
# scripts/vcluster/ sources this SCRIPT_DIR-relative; lib.sh is sourced
# separately by the scripts using its functions (it declares readonly
# variables, so a second sourcing in one shell would fail). All diagnostics
# go to stderr so stdout stays clean.

INSTALLER_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." >/dev/null && pwd)"

# 1-12 lowercase letters and digits, no '-': generated names add prefixes
# to the run and must stay within the 63-character DNS label limit.
RUN_NAME_REGEX='^[a-z0-9]{1,12}$'

# Realm names a run must never take: the shared install imports the
# "osac" realm (charts/osac-infra/files/realm.json) into the shared
# Keycloak, Keycloak always carries its "master" realm, and "default" is
# reserved by Keycloak's realm naming. keycloak-realm.sh's create DELETEs
# the run's realm before re-importing it, so a run named like one of
# these would destroy shared state (RUN=osac wipes the shared realm's
# clients and secrets; RUN=master aims a DELETE at the master realm).
RESERVED_RUN_NAMES='osac master default'

log()  { echo -e "\033[0;32m[+]\033[0m $*" >&2; }
warn() { echo -e "\033[1;33m[!]\033[0m $*" >&2; }
err()  { echo -e "\033[0;31m[x]\033[0m $*" >&2; }
die()  { err "$*"; exit 1; }

validate_run_name() {
    [[ "$1" =~ ${RUN_NAME_REGEX} ]] \
        || die "Run name '$1' must be 1-12 lowercase letters and digits, with no '-'."
    local reserved
    for reserved in ${RESERVED_RUN_NAMES}; do
        [[ "$1" != "${reserved}" ]] \
            || die "Run name '$1' is reserved: it names a shared Keycloak realm (${RESERVED_RUN_NAMES}); keycloak-realm.sh would delete and re-import that realm. Pick another run name."
    done
}

require_remote_kubeconfig() {
    [[ -n "${REMOTE_KUBECONFIG:-}" ]] \
        || die "REMOTE_KUBECONFIG is required: point it at the outer cluster's kubeconfig."
    [[ -f "${REMOTE_KUBECONFIG}" ]] \
        || die "REMOTE_KUBECONFIG (${REMOTE_KUBECONFIG}) is not a file."
}

require_cluster_domain() {
    [[ -n "${CLUSTER_DOMAIN:-}" ]] \
        || die "CLUSTER_DOMAIN is required: the outer cluster's ingress domain (the domain its routes publish)."
}

# SUITE selects the values overlays of a render.
require_suite() {
    case "${SUITE:-}" in
        vmaas|bmaas|caas) ;;
        *) die "SUITE must be vmaas, bmaas or caas (got '${SUITE:-unset}')." ;;
    esac
}

# Parse "<create|delete> <run>" for the sourcing script (SC2034: its reads
# of ACTION are invisible to shellcheck).
# shellcheck disable=SC2034
parse_create_delete() {
    [[ $# -eq 2 ]] || die "Usage: $(basename "$0") <create|delete> <run>."
    case "$1" in
        create|delete) ACTION="$1" ;;
        *) die "Unknown action '$1': use create or delete." ;;
    esac
    RUN="$2"
    validate_run_name "${RUN}"
}

# Both kubeconfigs passed explicitly, so the outer cluster (reads) and the
# run's vcluster (writes) can never be confused.
outer_kubectl()    { kubectl --kubeconfig "${REMOTE_KUBECONFIG}" "$@"; }
vcluster_kubectl() { kubectl --kubeconfig "${KUBECONFIG}" "$@"; }

# One base64-decoded key of an outer-cluster secret, to stdout.
read_outer_secret() {
    local namespace="$1" secret="$2" key="$3"
    outer_kubectl -n "${namespace}" get secret "${secret}" \
        -o jsonpath="{.data.${key//./\\.}}" | base64 -d
}

# kubectl/oc apply fetch /openapi/v2 for validation, and a seconds-old
# vcluster API server answers 401 for it while its openapi aggregator warms
# up -- a plain get or create needs no openapi (live-verified: the first
# apply after create-cluster died with "failed to download openapi: the
# server has asked for the client to provide credentials"). The run's
# vcluster is fresh per run, so idempotence here means replace: drop what a
# failed earlier attempt left, then create.

# Whether a vcluster namespace is absent. A real API error dies; only
# NotFound counts as absent, mirroring the outer-cluster lookups.
vc_namespace_absent() {
    local namespace="$1" output
    if output="$(vcluster_kubectl get namespace "${namespace}" -o name 2>&1)"; then
        return 1
    fi
    case "${output}" in
        *"NotFound"*) return 0 ;;
    esac
    die "Cannot read namespace ${namespace} in the vcluster: ${output}"
}

# A freshly created vcluster API can answer one authenticated call and
# reject the next for a window while its discovery and openapi handlers
# warm up -- under six parallel creations on one node the window ran past
# five minutes of 401s before the API stabilized; serially it is seconds
# (live-verified both ways; the token itself was valid throughout). The
# same treatment kind-runtime gives a Kind cluster (wait_for_kind_api):
# probe a trivial call, bounded generously for the parallel case, loud on
# timeout. The first success also primes kubectl's discovery cache, which
# every later call in the bootstrap reuses.
vc_wait_api() {
    retry_until "${VCLUSTER_API_WAIT:-600}" 5 \
        'vcluster_kubectl get namespace default -o name >/dev/null 2>&1' \
        || die "The vcluster API did not accept authenticated calls within ${VCLUSTER_API_WAIT:-600}s of the run's creation."
    log "The vcluster API accepts authenticated calls."
}

# Create a vcluster namespace if absent (never delete: namespace deletion
# is destructive and slow).
vc_ensure_namespace() {
    local namespace="$1"
    if vc_namespace_absent "${namespace}"; then
        vcluster_kubectl create namespace "${namespace}" \
            || die "Cannot create namespace ${namespace} in the vcluster."
    fi
}

# Delete a vcluster object if a failed earlier attempt left it, so the
# plain create that follows can run. Not for namespaces.
vc_drop_for_recreate() {
    local kind="$1" name="$2" namespace="${3:-}"
    if [[ -n "${namespace}" ]]; then
        vcluster_kubectl -n "${namespace}" delete "${kind}" "${name}" --ignore-not-found >/dev/null
    else
        vcluster_kubectl delete "${kind}" "${name}" --ignore-not-found >/dev/null
    fi
}

# Create or update a Secret in the vcluster from KEY=FILE pairs; the
# caller's file staging keeps values off command lines and out of logs.
vc_secret_from_files() {
    local namespace="$1" name="$2"
    shift 2
    local pair
    local -a create_args=()
    for pair in "$@"; do
        create_args+=(--from-file="${pair%%=*}=${pair#*=}")
    done
    vc_drop_for_recreate secret "${name}" "${namespace}"
    vcluster_kubectl -n "${namespace}" create secret generic "${name}" "${create_args[@]}" >/dev/null \
        || die "Cannot create secret ${name} in vcluster namespace ${namespace}."
    log "Created secret ${name} in vcluster namespace ${namespace}."
}

# Copy every data key of an outer secret into the vcluster, key for key
# (chart-defined consumers read the secrets by name and key). Requires
# WORK_DIR (with an EXIT cleanup trap) for staging values off command lines.
copy_secret_verbatim() {
    local source_namespace="$1" source_secret="$2" destination_namespace="$3"
    local destination_secret="${4:-${2}}"
    local keys key key_file
    local -a key_list=()
    local -a create_args=()
    : "${WORK_DIR:?copy_secret_verbatim requires WORK_DIR}"
    # The go-template must reach kubectl unexpanded, hence the single quotes.
    # shellcheck disable=SC2016
    keys="$(outer_kubectl -n "${source_namespace}" get secret "${source_secret}" \
        -o go-template='{{range $key, $value := .data}}{{$key}} {{end}}')" \
        || die "Secret ${source_secret} is missing in namespace ${source_namespace} of the outer cluster."
    [[ -n "${keys}" ]] || die "Secret ${source_secret} in ${source_namespace} has no data keys."
    read -r -a key_list <<<"${keys}"
    for key in "${key_list[@]}"; do
        key_file="${WORK_DIR}/${source_secret}.${key}"
        read_outer_secret "${source_namespace}" "${source_secret}" "${key}" >"${key_file}" \
            || die "Cannot read key '${key}' of secret ${source_secret} in ${source_namespace}."
        [[ -s "${key_file}" ]] \
            || die "Key '${key}' of secret ${source_secret} in ${source_namespace} is empty."
        create_args+=(--from-file="${key}=${key_file}")
    done
    vc_drop_for_recreate secret "${destination_secret}" "${destination_namespace}"
    vcluster_kubectl -n "${destination_namespace}" create secret generic "${destination_secret}" \
        "${create_args[@]}" >/dev/null \
        || die "Cannot create secret ${destination_secret} in vcluster namespace ${destination_namespace}."
    log "Created secret ${destination_secret} in vcluster namespace ${destination_namespace}."
}

# Resolve the shared AAP's controller URL from its OpenShift route unless
# the caller passed one. The AAP operator exposes the controller API on the
# <instance>-controller route; the <instance> route is the platform gateway
# (the chart's own controllerUrl contract appends /api/controller/v2 to
# this base). Idempotent.
resolve_aap_controller_url() {
    if [[ -n "${AAP_CONTROLLER_URL:-}" ]]; then
        return 0
    fi
    local aap_instance="${AAP_INSTANCE:-osac-aap}"
    local route_host
    route_host="$(outer_kubectl -n "${AAP_NAMESPACE:-osac}" \
        get route "${aap_instance}-controller" -o jsonpath='{.spec.host}')" \
        || die "Cannot read route ${aap_instance}-controller in namespace ${AAP_NAMESPACE:-osac} of the outer cluster. Set AAP_CONTROLLER_URL."
    [[ -n "${route_host}" ]] \
        || die "Route ${aap_instance}-controller in namespace ${AAP_NAMESPACE:-osac} has no host. Set AAP_CONTROLLER_URL."
    AAP_CONTROLLER_URL="https://${route_host}"
}

# Keep the whole YAML documents of one kind from a multi-document render,
# joined by --- so the result stays one valid apply input; prints the kept
# count. With a fourth argument, also writes each kept document's
# metadata.name one per line: the first two-space-indented name: line is
# metadata.name (deeper name: keys belong to spec entries).
extract_docs() {
    local kind="$1" render_file="$2" out_file="$3" names_file="${4:-}"
    python3 - "${kind}" "${render_file}" "${out_file}" "${names_file}" <<'PYEOF'
import sys

kind, render_path, out_path, names_path = sys.argv[1:5]
docs, current = [], []
with open(render_path) as source:
    for line in source.read().splitlines():
        if line == "---":
            docs.append(current)
            current = []
        else:
            current.append(line)
docs.append(current)

kept, names = [], []
for doc in docs:
    if not any(line == "kind: " + kind for line in doc):
        continue
    kept.append(doc)
    for line in doc:
        if line.startswith("  name: "):
            names.append(line[len("  name: "):].strip().strip('"'))
            break

with open(out_path, "w") as out:
    for doc in kept:
        out.write("---\n" + "\n".join(doc).strip() + "\n")
if names_path:
    with open(names_path, "w") as out:
        out.writelines(name + "\n" for name in names)
print(len(kept))
PYEOF
}

# helm template of the osac chart with the values layering every
# vcluster-run render shares, plus the caller's extra helm arguments; the
# render goes to stdout. Requires RUN, SUITE, CLUSTER_DOMAIN,
# VCLUSTER_OUT_DIR. The issuer URL is set here because the ui subchart
# requires it and only the run knows the realm. The run's extra-values.yaml
# (the image pins overlay.sh copied from VCLUSTER_EXTRA_VALUES) layers
# after instance-values.yaml exactly as in the install command, so this
# extraction render produces the same manifest install-osac applied.
render_osac_suite() {
    local -a extra_values_args=()
    if [[ -f "${VCLUSTER_OUT_DIR}/extra-values.yaml" ]]; then
        extra_values_args=(-f "${VCLUSTER_OUT_DIR}/extra-values.yaml")
    fi
    # The suite's run delta: vmaas has none (vmaas-ci is the base profile
    # the run layer already sits on); bmaas and caas carry the run's
    # tpl-strings on top of their suite profile.
    local -a suite_delta_args=()
    if [[ "${SUITE}" != "vmaas" ]]; then
        suite_delta_args=(-f "values/vcluster-ci/${SUITE}.yaml")
    fi
    (
        cd "${INSTALLER_DIR}"
        helm template osac charts/osac \
            -f "values/${SUITE}-ci/instance.yaml" \
            -f values/vcluster-ci/instance.yaml \
            ${suite_delta_args[@]+"${suite_delta_args[@]}"} \
            -f "${VCLUSTER_OUT_DIR}/instance-values.yaml" \
            ${extra_values_args[@]+"${extra_values_args[@]}"} \
            --set-string "global.instanceId=${RUN}" \
            --set-string "global.clusterDomain=${CLUSTER_DOMAIN}" \
            --set "service.externalHostname=fulfillment-api-${RUN}.${CLUSTER_DOMAIN}" \
            --set "service.internalHostname=fulfillment-internal-api-${RUN}.${CLUSTER_DOMAIN}" \
            --set "ui.externalHostname=osac-ui-${RUN}.${CLUSTER_DOMAIN}" \
            --set "ui.auth.oidcIssuerURL=https://keycloak-keycloak.${CLUSTER_DOMAIN}/realms/${RUN}" \
            "$@"
    ) || die "Rendering the osac chart for run ${RUN} failed; helm's diagnostics are above."
}

# The shared AAP's platform-gateway URL from its OpenShift route. AAP 2.6
# splits the gateway (/api/gateway/v1) from the controller API
# (/api/controller/v2) onto separate routes; the bootstrap job pings both.
# Idempotent.
resolve_aap_gateway_url() {
    if [[ -n "${AAP_GATEWAY_URL:-}" ]]; then
        return 0
    fi
    local aap_instance="${AAP_INSTANCE:-osac-aap}"
    local route_host
    route_host="$(outer_kubectl -n "${AAP_NAMESPACE:-osac}" \
        get route "${aap_instance}" -o jsonpath='{.spec.host}')" \
        || die "Cannot read route ${aap_instance} in namespace ${AAP_NAMESPACE:-osac} of the outer cluster. Set AAP_GATEWAY_URL."
    [[ -n "${route_host}" ]] \
        || die "Route ${aap_instance} in namespace ${AAP_NAMESPACE:-osac} has no host. Set AAP_GATEWAY_URL."
    AAP_GATEWAY_URL="https://${route_host}"
}
