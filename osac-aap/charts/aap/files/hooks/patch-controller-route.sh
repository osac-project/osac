#!/usr/bin/env bash
set -euo pipefail

# Issue certificates for the AAP operator's Routes from the CI CA
# (cert-manager's default-ca issuer) and re-terminate the Routes with them.
# The operator creates both Routes edge-terminated with the router's ingress
# certificate, which nothing verifying through the CI CA bundle trusts --
# every run's AAP wiring (config-as-code, the operator token exchange)
# verifies both the controller API route and the platform gateway route
# with that bundle.
# Args: INSTANCE AAP_INSTANCE NAMESPACE

INSTANCE="$1"
NAMESPACE="$2"
ROUTES=("${INSTANCE}-controller" "${INSTANCE}")

for ROUTE in "${ROUTES[@]}"; do
  CERT_NAME="${ROUTE}-ci-cert"

  echo "Waiting for route ${ROUTE} in namespace ${NAMESPACE}..."
  for i in $(seq 1 60); do
    if oc get route "${ROUTE}" -n "${NAMESPACE}" >/dev/null 2>&1; then
      break
    fi
    [[ $i -eq 60 ]] && { echo "ERROR: route ${ROUTE} never appeared"; exit 1; }
    sleep 5
  done

  HOST="$(oc get route "${ROUTE}" -n "${NAMESPACE}" -o jsonpath='{.spec.host}')"
  [[ -n "${HOST}" ]] || { echo "ERROR: route ${ROUTE} has no host"; exit 1; }
  echo "Route ${ROUTE} serves host ${HOST}."

  # Idempotency: the route already terminates with this certificate's pair.
  CURRENT="$(oc get route "${ROUTE}" -n "${NAMESPACE}" -o jsonpath='{.spec.tls.termination}' 2>/dev/null || true)"
  if [[ "${CURRENT}" == "edge" ]]; then
    if oc get certificate "${CERT_NAME}" -n "${NAMESPACE}" >/dev/null 2>&1 \
       && [[ "$(oc get certificate "${CERT_NAME}" -n "${NAMESPACE}" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" == "True" ]] \
       && [[ "$(oc get route "${ROUTE}" -n "${NAMESPACE}" -o jsonpath='{.metadata.annotations.ci-cert\.osac\.openshift\.io/patched}' 2>/dev/null || true)" == "true" ]]; then
      echo "Route ${ROUTE} already terminates with ${CERT_NAME}; nothing to do."
      continue
    fi
  fi

  echo "Creating certificate ${CERT_NAME} for ${HOST} from the default-ca issuer..."
  cat <<EOF | oc apply -f -
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: ${CERT_NAME}
  namespace: ${NAMESPACE}
  labels:
    app.kubernetes.io/instance: ${INSTANCE}
    app.kubernetes.io/managed-by: helm
spec:
  secretName: ${CERT_NAME}
  dnsNames:
    - ${HOST}
  issuerRef:
    name: default-ca
    kind: ClusterIssuer
EOF

  echo "Waiting for certificate ${CERT_NAME} to be Ready..."
  for i in $(seq 1 60); do
    if [[ "$(oc get certificate "${CERT_NAME}" -n "${NAMESPACE}" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" == "True" ]]; then
      break
    fi
    [[ $i -eq 60 ]] && { echo "ERROR: certificate ${CERT_NAME} never became Ready"; exit 1; }
    sleep 5
  done

  CERT="$(oc get secret "${CERT_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.tls\.crt}' | base64 -d)"
  KEY="$(oc get secret "${CERT_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data.tls\.key}' | base64 -d)"
  [[ -n "${CERT}" && -n "${KEY}" ]] || { echo "ERROR: secret ${CERT_NAME} has no tls pair"; exit 1; }

  # JSON-string-escape the PEM with awk: origin-cli ships neither python3 nor
  # jq, and a PEM body contains no quotes or backslashes, so escaping the
  # newlines is the whole job.
  json_escape() { awk 'BEGIN{printf "\""} {printf "%s\\n", $0} END{printf "\""}'; }
  CERT_JSON="$(json_escape <<<"${CERT}")"
  KEY_JSON="$(json_escape <<<"${KEY}")"

  echo "Patching route ${ROUTE} to edge-terminate with ${CERT_NAME}..."
  # The TLS key never rides the command line: oc reads the patch from a
  # file. The merge form sets both the annotation and the TLS block.
  PATCH_FILE="$(mktemp)"
  trap 'rm -f "${PATCH_FILE}"' EXIT
  cat > "${PATCH_FILE}" <<PATCH
{
  "metadata": {"annotations": {"ci-cert.osac.openshift.io/patched": "true"}},
  "spec": {"tls": {
    "termination": "edge",
    "certificate": ${CERT_JSON},
    "key": ${KEY_JSON},
    "insecureEdgeTerminationPolicy": "Redirect"
  }}
}
PATCH
  oc patch route "${ROUTE}" -n "${NAMESPACE}" --type=merge --patch-file "${PATCH_FILE}" \
    || { echo "ERROR: patching route ${ROUTE} failed" >&2; exit 1; }

  echo "Verifying the served certificate is the one just issued..."
  SERVED="$(echo | openssl s_client -connect "${HOST}":443 -servername "${HOST}" 2>/dev/null \
    | openssl x509 -noout -subject 2>&1)"
  if ! echo "${SERVED}" | grep -q "subject="; then
    echo "ERROR: cannot read the certificate ${HOST} serves (${SERVED})" >&2
    exit 1
  fi
  ISSUER="$(echo | openssl s_client -connect "${HOST}":443 -servername "${HOST}" 2>/dev/null \
    | openssl x509 -noout -issuer 2>&1)"
  CA_SUBJECT="$(oc get secret default-ca -n cert-manager -o jsonpath='{.data.ca\.crt}' | base64 -d \
    | openssl x509 -noout -subject 2>&1)"
  if [[ -z "${ISSUER}" || -z "${CA_SUBJECT}" \
    || "$(echo "${ISSUER}" | sed 's/^issuer=//')" != "$(echo "${CA_SUBJECT}" | sed 's/^subject=//')" ]]; then
    echo "ERROR: ${HOST} serves a certificate from '${ISSUER}', not the CI CA ('${CA_SUBJECT}')" >&2
    exit 1
  fi
  echo "Verified: ${HOST} serves a CI CA certificate (${SERVED})."
done
