#!/usr/bin/env bash
# Verify that the notifications pod securityContext renders correctly for
# each platform target:
#   - The Kind profile must set fsGroup matching the image GID (65532): the
#     client-secret volume mounts group-readable (defaultMode: 0440) and
#     Kind assigns no group, so without fsGroup the process cannot open the
#     secret and the pod crash-loops.
#   - OpenShift CI profiles must omit fsGroup so the restricted SCC assigns
#     one from the namespace range.
#   - Both must include seccompProfile.type RuntimeDefault.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
OSAC_CHART=$(cd -- "${SCRIPT_DIR}/../charts/osac" && pwd)
HELM_BIN=${HELM_BIN:-helm}
TMP_DIR=$(mktemp -d)
trap 'rm -rf "${TMP_DIR}"' EXIT

# Render the osac chart and extract the notifications Deployment's pod-level
# securityContext block. Match the Deployment by its component label: in the
# umbrella render the bare name "osac-notifications" is the KafkaUser, while
# the Deployment is "osac-osac-notifications". Anchor on the six-space
# securityContext key so only the pod-level block under spec.template.spec is
# captured, never a container's securityContext.
render_notifications_security_context() {
  local values_file=$1
  shift
  "${HELM_BIN}" template osac "${OSAC_CHART}" --values "${values_file}" "$@" \
    | awk '
      /^kind:/{found=0; deployment=0}
      /^kind: Deployment$/{deployment=1}
      deployment && /app.kubernetes.io\/component: notifications/{found=1}
      found && /^      securityContext:$/{sc=1; indent=0; next}
      sc{
        match($0, /^[[:space:]]*/)
        if(indent==0){indent=RLENGTH}
        if(RLENGTH<indent && !/^[[:space:]]*$/){sc=0; next}
        print
      }'
}

errors=0

# --- Kind profile ---
echo "Checking Kind profile (values/dev/kind-instance.yaml)..."
kind_sc=$(render_notifications_security_context \
  "${SCRIPT_DIR}/../values/dev/kind-instance.yaml" \
  --set-string global.osacDeploymentId=ci/osac)

if ! grep -Fq 'fsGroup: 65532' <<<"${kind_sc}"; then
  echo "ERROR: Kind profile must set fsGroup: 65532 so the service can read its client secret" >&2
  echo "Rendered securityContext:" >&2
  echo "${kind_sc}" >&2
  errors=$((errors + 1))
fi

if ! grep -Fq 'RuntimeDefault' <<<"${kind_sc}"; then
  echo "ERROR: Kind profile must include seccompProfile type RuntimeDefault" >&2
  echo "Rendered securityContext:" >&2
  echo "${kind_sc}" >&2
  errors=$((errors + 1))
fi

# --- OpenShift CI profile (vmaas-ci as representative) ---
echo "Checking OpenShift CI profile (values/vmaas-ci/instance.yaml)..."
ocp_sc=$(render_notifications_security_context \
  "${SCRIPT_DIR}/../values/vmaas-ci/instance.yaml" \
  --set service.externalHostname=fulfillment-api.example.com \
  --set service.internalHostname=fulfillment-internal-api.example.com \
  --set global.clusterDomain=example.com \
  --set-string global.osacDeploymentId=ci/osac \
  --set ui.auth.oidcIssuerURL=https://keycloak-keycloak.example.com/realms/osac)

if grep -Fq 'fsGroup:' <<<"${ocp_sc}"; then
  echo "ERROR: OpenShift CI profile must NOT set fsGroup (the restricted SCC assigns one)" >&2
  echo "Rendered securityContext:" >&2
  echo "${ocp_sc}" >&2
  errors=$((errors + 1))
fi

if ! grep -Fq 'RuntimeDefault' <<<"${ocp_sc}"; then
  echo "ERROR: OpenShift CI profile must include seccompProfile type RuntimeDefault" >&2
  echo "Rendered securityContext:" >&2
  echo "${ocp_sc}" >&2
  errors=$((errors + 1))
fi

if [[ ${errors} -gt 0 ]]; then
  echo "FAILED: ${errors} error(s) in notifications securityContext render checks" >&2
  exit 1
fi

echo "Notifications securityContext render checks passed."
