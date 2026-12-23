# The ACM hook runs this after the namespace and CA ConfigMap checks.
if ! bundle=$(oc get configmap "${acm_query_ca_config_map}" -n "${namespace}" -o 'jsonpath={.data.ca\.crt}'); then
  fail "could not read ca.crt from observability query CA ConfigMap"
fi
if ! details=$(printf '%s\n' "${bundle}" | openssl x509 -noout -text -checkend 0) ||
    [[ $details != *CA:TRUE* ]]; then
  fail "invalid or empty ca.crt in observability query CA ConfigMap"
fi
