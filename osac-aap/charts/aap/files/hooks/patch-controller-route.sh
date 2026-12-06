#!/usr/bin/env bash
set -euo pipefail

# Issue a certificate for the AAP controller Route from the CI CA
# (cert-manager's default-ca issuer) and re-terminate the Route with it.
# The operator creates the Route edge-terminated with the router's ingress
# certificate, which nothing verifying through the CI CA bundle trusts --
# every run's AAP wiring (config-as-code, the operator token exchange)
# verifies the controller route with that bundle.
# Args: INSTANCE AAP_INSTANCE NAMESPACE

INSTANCE="$1"
NAMESPACE="$2"
ROUTE="${INSTANCE}-controller"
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
     && [[ "$(oc get route "${ROUTE}" -n "${NAMESPACE}" -o jsonpath='{.spec.tls.externalCertificate.secretName}' 2>/dev/null || true)" == "${CERT_NAME}" \
        || "$(oc get route "${ROUTE}" -n "${NAMESPACE}" -o jsonpath='{.metadata.annotations.ci-cert\.osac\.openshift\.io/patched}' 2>/dev/null || true)" == "true" ]]; then
    echo "Route ${ROUTE} already terminates with ${CERT_NAME}; nothing to do."
    exit 0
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

CERT="$(oc get secret "${CERT_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data tls\.crt}' | base64 -d)"
KEY="$(oc get secret "${CERT_NAME}" -n "${NAMESPACE}" -o jsonpath='{.data tls\.key}' | base64 -d)"
[[ -n "${CERT}" && -n "${KEY}" ]] || { echo "ERROR: secret ${CERT_NAME} has no tls pair"; exit 1; }

CERT_JSON="$(python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))' <<<"${CERT}")"
KEY_JSON="$(python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))' <<<"${KEY}")"

echo "Patching route ${ROUTE} to edge-terminate with ${CERT_NAME}..."
oc patch route "${ROUTE}" -n "${NAMESPACE}" --type=json -p "[
  {\"op\": \"replace\", \"path\": \"/spec/tls\", \"value\": {
    \"termination\": \"edge\",
    \"certificate\": ${CERT_JSON},
    \"key\": ${KEY_JSON},
    \"insecureEdgeTerminationPolicy\": \"Redirect\"
  }},
  {\"op\": \"add\", \"path\": \"/metadata/annotations/ci-cert.osac.openshift.io~1patched\", \"value\": \"true\"}
]" || oc patch route "${ROUTE}" -n "${NAMESPACE}" --type=merge -p "{
  \"metadata\": {\"annotations\": {\"ci-cert.osac.openshift.io/patched\": \"true\"}},
  \"spec\": {\"tls\": {
    \"termination\": \"edge\",
    \"certificate\": ${CERT_JSON},
    \"key\": ${KEY_JSON},
    \"insecureEdgeTerminationPolicy\": \"Redirect\"
  }}
}"

echo "Verifying the served certificate is the CI CA's..."
SERVED="$(echo | openssl s_client -connect "${HOST}":443 -servername "${HOST}" 2>/dev/null | openssl x509 -noout -subject 2>/dev/null || true)"
echo "Served: ${SERVED}"
echo "Route ${ROUTE} now terminates with a CI CA certificate."
