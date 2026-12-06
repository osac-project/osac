#!/usr/bin/env bash
# aap-organization.sh -- deprovision one run's entire AAP footprint by
# replaying its own declarations (OSAC-8709). The chart's config-as-code
# created the organization <run> and everything in it from
# roles/aap/vars/controller.yml; the deprovision playbook drives the SAME
# declarations with platform_state: absent, so the delete path cannot
# drift from the create path -- an object type added to the declarations
# is removed here without a second list to maintain (the hand-written
# REST sweep this replaces missed the bare-run-id-named project on its
# first version, and AAP's organization delete does not cascade:
# live-verified, orphaned job templates kept their schedules firing).
#
# The creation environment is replayed from the run's own
# config-as-code secret, read from the run's vcluster while it still
# exists (this phase runs before the cluster deletion in the down
# flow): the object names resolve to exactly the ones the creation
# made, by construction.
#
# Usage:
#   REMOTE_KUBECONFIG=<outer cluster> KUBECONFIG=<run's vcluster>
#   [AAP_INSTANCE=osac-aap] [AAP_NAMESPACE=osac] aap-organization.sh delete <run>
#
# create is a no-op: the chart's bootstrap hook runs the configure
# playbook inside the install.
set -euo pipefail

SCRIPT_DIR="$(CDPATH="" cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null && pwd)"
# shellcheck source=../lib.sh
source "${SCRIPT_DIR}/../lib.sh"
# shellcheck source=common.sh
source "${SCRIPT_DIR}/common.sh"

# The run's AAP share lives in the osac namespace of its vcluster.
VCLUSTER_OSAC_NAMESPACE="osac"
CONFIG_AS_CODE_SECRET="config-as-code-ig"
DEPROVISION_POD_PREFIX="osac-aap-deprovision-"
# The EE image carries the collection; the pod runs the playbook and
# exits. Real memory: ansible is not BestEffort-friendly.
DEPROVISION_POD_MEMORY_REQUEST="256Mi"
DEPROVISION_POD_MEMORY_LIMIT="1Gi"
POD_DONE_WAIT_SECONDS=600

ACTION=""
RUN=""

# The run's creation environment, verbatim. Fails loudly when the secret
# is missing: without it the object names cannot resolve, and guessing
# them is exactly the drift this script exists to eliminate.
read_creation_env() {
    local secret_data
    secret_data="$(vcluster_kubectl -n "${VCLUSTER_OSAC_NAMESPACE}" get secret \
        "${CONFIG_AS_CODE_SECRET}" -o jsonpath='{.data}')" \
        || die "Cannot read the ${CONFIG_AS_CODE_SECRET} secret from the run's vcluster (namespace ${VCLUSTER_OSAC_NAMESPACE}); the deprovision needs the creation environment while the vcluster still exists."
    CREATION_ENV="$(printf '%s' "${secret_data}" | python3 -c '
import base64, json, sys
for key, value in sorted(json.load(sys.stdin).items()):
    print(f"{key}={base64.b64decode(value).decode()}")
')"
    [[ -n "${CREATION_ENV}" ]] \
        || die "The ${CONFIG_AS_CODE_SECRET} secret of run ${RUN} is empty."
}

# The admin credentials and CA for the AAP API, from the outer cluster.
resolve_aap_access() {
    local aap_instance="${AAP_INSTANCE:-osac-aap}"
    AAP_PASSWORD="$(read_outer_secret "${AAP_NAMESPACE:-osac}" \
        "${aap_instance}-admin-password" password)" \
        || die "Cannot read key password of secret ${aap_instance}-admin-password in ${AAP_NAMESPACE:-osac} on the outer cluster."
    [[ -n "${AAP_PASSWORD}" ]] \
        || die "Key password of secret ${aap_instance}-admin-password is empty."
    resolve_aap_gateway_url
    AAP_CA_FILE="$(mktemp)"
    trap 'rm -f "${AAP_CA_FILE}"' EXIT
    read_outer_secret cert-manager default-ca ca.crt >"${AAP_CA_FILE}" \
        || die "Cannot read the CI certificate authority (secret default-ca in cert-manager)."
    [[ -s "${AAP_CA_FILE}" ]] \
        || die "The CI certificate authority is empty."
}

# Run the deprovision playbook in a pod of the EE image with the
# creation environment replayed. The pod command is the playbook
# itself; its exit status is the pod's.
run_deprovision_pod() {
    local pod="${DEPROVISION_POD_PREFIX}${RUN}" env_pair
    local -a env_args=(--env "AAP_USERNAME=admin" --env "AAP_PASSWORD=${AAP_PASSWORD}"
        --env "SSL_CERT_FILE=/etc/ca-bundle/bundle.pem"
        --env "REQUESTS_CA_BUNDLE=/etc/ca-bundle/bundle.pem")
    while IFS= read -r env_pair; do
        [[ -n "${env_pair}" ]] || continue
        env_args+=(--env "${env_pair}")
    done <<<"${CREATION_ENV}"

    # The CA bundle the AAP route's certificate verifies against,
    # mounted from the configMap the shared install stages. The
    # overrides carry the full container spec: they replace what kubectl
    # run builds from --image/--command (live-verified: the image must
    # ride inside them).
    local image
    image="$(outer_kubectl -n "${AAP_NAMESPACE:-osac}" get deployment \
        "${AAP_INSTANCE:-osac-aap}" -o jsonpath='{.spec.template.spec.containers[0].image}')" \
        || die "Cannot read the AAP deployment's image."
    [[ -n "${image}" ]] || die "The AAP deployment's image is empty."
    local overrides
    overrides="$(DEP_IMAGE="${image}" \
        DEP_MEM_REQ="${DEPROVISION_POD_MEMORY_REQUEST}" \
        DEP_MEM_LIM="${DEPROVISION_POD_MEMORY_LIMIT}" \
        python3 -c '
import json, os
overrides = {
    "spec": {
        "containers": [{
            "name": "deprovision",
            "image": os.environ["DEP_IMAGE"],
            "command": ["ansible-playbook", "osac.config_as_code.deprovision"],
            "resources": {
                "requests": {"memory": os.environ["DEP_MEM_REQ"]},
                "limits": {"memory": os.environ["DEP_MEM_LIM"]},
            },
            "volumeMounts": [
                {"name": "ca-bundle", "mountPath": "/etc/ca-bundle", "readOnly": True}
            ],
        }],
        "volumes": [{"name": "ca-bundle", "configMap": {"name": "ca-bundle"}}],
    }
}
print(json.dumps(overrides))
')"

    outer_kubectl -n "${AAP_NAMESPACE:-osac}" run "${pod}" \
        --restart=Never ${env_args[@]+"${env_args[@]}"} \
        --overrides="${overrides}" \
        || die "Cannot launch the deprovision pod ${pod}."

    # The pod's own exit is the verdict: the playbook fails loudly, and
    # so does the wait. Captured logs follow the pod's fate either way.
    local deadline=$(( $(date +%s) + POD_DONE_WAIT_SECONDS )) phase
    while (( $(date +%s) < deadline )); do
        phase="$(outer_kubectl -n "${AAP_NAMESPACE:-osac}" get pod "${pod}" \
            -o jsonpath='{.status.phase}')" \
            || die "Cannot read the phase of the deprovision pod ${pod}."
        case "${phase}" in
            Running|Pending) sleep 5 ;;
            Succeeded)
                outer_kubectl -n "${AAP_NAMESPACE:-osac}" logs "${pod}" >/dev/null \
                    || die "Cannot read the logs of the deprovision pod ${pod}."
                outer_kubectl -n "${AAP_NAMESPACE:-osac}" delete pod "${pod}" --ignore-not-found >/dev/null
                echo "[+] The deprovision playbook removed run ${RUN}'s AAP objects."
                return 0 ;;
            *)
                outer_kubectl -n "${AAP_NAMESPACE:-osac}" logs "${pod}" >&2 \
                    || echo "[x] Cannot read the logs of the failed deprovision pod ${pod}." >&2
                outer_kubectl -n "${AAP_NAMESPACE:-osac}" delete pod "${pod}" --ignore-not-found >/dev/null
                die "The deprovision pod ${pod} reached phase ${phase}; the playbook failed."
                ;;
        esac
    done
    outer_kubectl -n "${AAP_NAMESPACE:-osac}" delete pod "${pod}" --ignore-not-found >/dev/null
    die "The deprovision pod ${pod} did not finish within ${POD_DONE_WAIT_SECONDS}s."
}

main() {
    parse_create_delete "$@"
    require_remote_kubeconfig
    resolve_aap_access

    case "${ACTION}" in
        create)
            echo "[+] The install's bootstrap hook runs the configure playbook; nothing to do."
            ;;
        delete)
            read_creation_env
            run_deprovision_pod
            ;;
    esac
}

main "$@"
