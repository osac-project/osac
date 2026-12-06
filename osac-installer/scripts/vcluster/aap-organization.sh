#!/usr/bin/env bash
# aap-organization.sh -- delete one run's entire footprint from the
# shared AAP (OSAC-8709). The chart's config-as-code creates the
# organization <run> and everything in it (job templates, schedules,
# projects, inventories, credentials, credential types, execution
# environments) plus the cluster-scoped <run>-* instance groups and a
# matching gateway organization; nothing removed them. The lab validates
# fresh installations, and inherited AAP state is not fresh:
# live-verified, a surviving organization's orphaned job templates kept
# their schedules firing after the organization was deleted, resurrected
# a deleted organization, and piled up pending jobs on the shared AAP.
#
# Usage:
#   REMOTE_KUBECONFIG=<outer cluster> [CLUSTER_DOMAIN=]
#   [AAP_INSTANCE=osac-aap] [AAP_NAMESPACE=osac] aap-organization.sh delete <run>
#
# create is a no-op: the config-as-code inside the install creates and
# converges the organization and its objects idempotently.
#
# Deleting the organization does NOT cascade in AAP (live-verified: job
# templates survived an organization deletion as orphans with their
# schedules still enabled), so the sweep deletes children explicitly:
# everything named <run>-* across the object types config-as-code
# creates, then the controller and gateway organizations. Run ids are
# validated (^[a-z0-9]{1,12}$); the <run>- prefix cannot match another
# run's objects (the dash terminates the id).
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# The object types config-as-code creates per run, in a deletion order
# that removes children and referencing objects before what they
# reference (schedules before job templates; instance groups before the
# credentials they reference; credentials before their types).
CONTROLLER_SWEEP_TYPES=(
    schedules
    job_templates
    workflow_job_templates
    inventories
    instance_groups
    execution_environments
    projects
    credentials
    credential_types
)

ACTION=""
RUN=""

# The AAP API client: admin credentials from the outer cluster's secret,
# TLS verified against the shared CI certificate authority.
AAP_CA_FILE=""
setup_aap_client() {
    resolve_aap_gateway_url
    local aap_instance="${AAP_INSTANCE:-osac-aap}"
    AAP_PASSWORD="$(read_outer_secret "${AAP_NAMESPACE:-osac}" \
        "${aap_instance}-admin-password" password)" \
        || die "Cannot read key password of secret ${aap_instance}-admin-password in ${AAP_NAMESPACE:-osac} on the outer cluster."
    [[ -n "${AAP_PASSWORD}" ]] \
        || die "Key password of secret ${aap_instance}-admin-password is empty."
    AAP_CA_FILE="$(mktemp)"
    read_outer_secret cert-manager default-ca ca.crt >"${AAP_CA_FILE}" \
        || die "Cannot read the CI certificate authority (secret default-ca in cert-manager)."
    [[ -s "${AAP_CA_FILE}" ]] \
        || die "The CI certificate authority is empty."
}

aap_curl() {
    curl -sS --cacert "${AAP_CA_FILE}" --connect-timeout 10 --max-time 60 \
        -u "admin:${AAP_PASSWORD}" "$@"
}

# The ids of one object type belonging to this run: everything named
# <run>- (the config-as-code prefix) plus everything named exactly <run>
# (the project and the organization carry the bare run id). Run ids are
# validated (^[a-z0-9]{1,12}$); the dash-terminated prefix cannot match
# another run's objects, and the exact match names only this run's.
aap_list_ids() {
    local type="$1"
    for query in "name=${RUN}" "name__startswith=${RUN}-"; do
        aap_curl -f "${AAP_GATEWAY_URL}/api/controller/v2/${type}/?${query}&page_size=200" \
            | python3 -c '
import json, sys
for r in json.load(sys.stdin).get("results", []):
    print(r["id"])
'
    done | sort -u
}

# Delete every object of one type belonging to this run, by id. Returns
# the number deleted.
aap_sweep_type() {
    local type="$1" ids count=0 id
    ids="$(aap_list_ids "${type}")" \
        || die "Cannot list ${type} from the AAP."
    while IFS= read -r id; do
        [[ -n "${id}" ]] || continue
        aap_curl -f -X DELETE "${AAP_GATEWAY_URL}/api/controller/v2/${type}/${id}/" >/dev/null \
            || die "Cannot delete ${type} ${id} of run ${RUN} from the AAP."
        count=$((count + 1))
    done <<<"${ids}"
    echo "${count}"
}

delete_gateway_organization() {
    local id
    id="$(aap_curl -f "${AAP_GATEWAY_URL}/api/gateway/v1/organizations/?name=${RUN}" \
        | python3 -c 'import json, sys; d = json.load(sys.stdin); print(d["results"][0]["id"] if d.get("count") else "")' \
        || die "Cannot query the AAP gateway for organization ${RUN}.")"
    if [[ -n "${id}" ]]; then
        aap_curl -f -X DELETE "${AAP_GATEWAY_URL}/api/gateway/v1/organizations/${id}/" >/dev/null \
            || die "Cannot delete the gateway organization of run ${RUN}."
        echo "Gateway organization ${RUN} deleted."
    fi
}

delete_controller_organization() {
    local id
    id="$(aap_curl -f "${AAP_GATEWAY_URL}/api/controller/v2/organizations/?name=${RUN}" \
        | python3 -c 'import json, sys; d = json.load(sys.stdin); print(d["results"][0]["id"] if d.get("count") else "")' \
        || die "Cannot query the AAP for organization ${RUN}.")"
    if [[ -n "${id}" ]]; then
        aap_curl -f -X DELETE "${AAP_GATEWAY_URL}/api/controller/v2/organizations/${id}/" >/dev/null \
            || die "Cannot delete the organization of run ${RUN}."
        echo "Organization ${RUN} deleted."
    fi
}

# Fail loudly when anything of the run survives the sweep.
verify_run_footprint_gone() {
    local type ids count survivors=""
    for type in "${CONTROLLER_SWEEP_TYPES[@]}"; do
        # The listing is exit-checked on its own: an unreachable AAP must
        # fail the verification, not read as "no objects" (the fallback
        # class this script exists to eliminate). Only grep's no-match
        # exit is tolerated, and it means a count of zero.
        ids="$(aap_list_ids "${type}")" \
            || die "Cannot verify the ${type} sweep for run ${RUN}."
        count="$(grep -c . <<<"${ids}")" || true
        [[ "${count}" -eq 0 ]] || survivors="${survivors} ${type}(${count})"
    done
    local org_count
    org_count="$(aap_curl -f "${AAP_GATEWAY_URL}/api/controller/v2/organizations/?name=${RUN}" \
        | python3 -c 'import json, sys; print(json.load(sys.stdin).get("count", 0))')"
    [[ "${org_count}" -eq 0 ]] || survivors="${survivors} organization"
    [[ -z "${survivors}" ]] \
        || die "AAP objects of run ${RUN} still present:${survivors}."
    echo "[+] The AAP holds nothing of run ${RUN}."
}

main() {
    parse_create_delete "$@"
    require_remote_kubeconfig
    setup_aap_client

    case "${ACTION}" in
        create)
            echo "[+] The install's config-as-code creates the organization; nothing to do."
            ;;
        delete)
            local type count total=0
            for type in "${CONTROLLER_SWEEP_TYPES[@]}"; do
                count="$(aap_sweep_type "${type}")"
                total=$((total + count))
            done
            echo "Deleted ${total} ${RUN}-prefixed AAP objects."
            delete_controller_organization
            delete_gateway_organization
            verify_run_footprint_gone
            ;;
    esac
}

main "$@"
