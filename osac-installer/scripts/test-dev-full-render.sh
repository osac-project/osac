#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

infra_render=$(helm template test charts/osac-infra --namespace osac-infra \
  --values values/dev/kind-infra.yaml \
  --values values/dev/kind-infra-devfull.yaml \
  --show-only templates/bundled-openbao.yaml)
if ! grep -Fq 'value: "https://keycloak.osac.localhost:8443/realms/osac"' <<<"$infra_render"; then
  echo "dev-full OpenBao must use the advertised Keycloak issuer" >&2
  exit 1
fi

infra_cudn_crd_render=$(helm template test charts/osac-infra --namespace osac-infra \
  --values values/dev/kind-infra.yaml \
  --values values/dev/kind-infra-devfull.yaml \
  --show-only templates/fake-crds.yaml)
if ! grep -Fq 'name: clusteruserdefinednetworks.k8s.ovn.org' <<<"$infra_cudn_crd_render" \
  || ! grep -Fq 'group: k8s.ovn.org' <<<"$infra_cudn_crd_render" \
  || ! grep -Fq 'kind: ClusterUserDefinedNetwork' <<<"$infra_cudn_crd_render" \
  || ! grep -Fq 'name: v1' <<<"$infra_cudn_crd_render" \
  || ! grep -Fq 'x-kubernetes-preserve-unknown-fields: true' <<<"$infra_cudn_crd_render" \
  || ! grep -Fq 'scope: Cluster' <<<"$infra_cudn_crd_render" \
  || grep -Fq 'finalizers:' <<<"$infra_cudn_crd_render"; then
  echo "dev-full must render the cluster-scoped, non-finalized Kind CUDN API placeholder in osac-infra" >&2
  exit 1
fi

profile_values=(
  --values values/dev/kind-instance.yaml
  --values values/dev/kind-instance-devfull.yaml
)
chart_render=$(helm template test charts/osac-devstack --namespace osac \
  "${profile_values[@]}" --set ui.enabled=true)

assert_env_value() {
  local name="$1" value="$2"
  awk -v name="$name" -v value="\"$value\"" '
    $2 == "name:" && $3 == name { getline; if ($2 == value) found = 1 }
    END { exit !found }
  '
}

awx_default_render=$(helm template test charts/osac-devstack --namespace osac \
  --show-only templates/hooks/configure-awx.yaml)
if ! assert_env_value OSAC_STORAGE_VALIDATE_CERTS true <<<"$awx_default_render" \
  || ! assert_env_value OSAC_STORAGE_VALIDATE_CERTS false <<<"$chart_render"; then
  echo "AWX storage TLS must default to verification and honor the dev-full override" >&2
  exit 1
fi

awx_settings=$(NS=fixture OSAC_STORAGE_VALIDATE_CERTS=false bash -c '
  source charts/osac-devstack/files/configure-awx.sh
  build_awx_settings_payload
' <<<'{"AWX_TASK_ENV":{"EXISTING_SETTING":"keep","OSAC_STORAGE_VALIDATE_CERTS":"true"}}')
python3 -c '
import json, sys
settings = json.load(sys.stdin)
assert settings == {
    "AWX_COLLECTIONS_ENABLED": False,
    "AWX_ROLES_ENABLED": False,
    "AWX_TASK_ENV": {
        "EXISTING_SETTING": "keep",
        "ANSIBLE_JINJA2_NATIVE": "true",
        "OSAC_STORAGE_CONFIG_NAMESPACE": "fixture",
        "OSAC_STORAGE_VALIDATE_CERTS": "false",
    },
}
' <<<"$awx_settings"

infra_default_ca=$(helm template test charts/osac-infra --namespace osac-infra \
  --set keycloak.route.publicIngress=false --show-only templates/hooks/apply-ca-bundle.yaml)
infra_kind_ca=$(helm template test charts/osac-infra --namespace osac-infra \
  --values values/dev/kind-infra.yaml --show-only templates/hooks/apply-ca-bundle.yaml)
if ! assert_env_value USE_DEFAULT_CAS true <<<"$infra_default_ca" \
  || ! assert_env_value INCLUDE_INGRESS_CA false <<<"$infra_default_ca" \
  || ! assert_env_value USE_DEFAULT_CAS false <<<"$infra_kind_ca"; then
  echo "The public roots setting must be independent of ingress CA collection and off on Kind" >&2
  exit 1
fi

virt_install_render=$(helm template test charts/osac-devstack --namespace osac \
  "${profile_values[@]}" --show-only templates/hooks/install-virt.yaml)
if ! grep -Fq 'kubectl apply --server-side -f "https://github.com/kubevirt/kubevirt/releases/download/${version}/kubevirt-operator.yaml"' <<<"$virt_install_render" \
  || ! grep -Fq 'kubectl wait --for=condition=Established --timeout=120s crd/kubevirts.kubevirt.io' <<<"$virt_install_render" \
  || ! grep -Fq 'kubectl apply --server-side -f "https://github.com/kubevirt/kubevirt/releases/download/${version}/kubevirt-cr.yaml"' <<<"$virt_install_render"; then
  echo "KubeVirt installation must use server-side apply for large CRDs and wait for the API before creating its CR" >&2
  exit 1
fi
cdi_rbac_render=$(helm template test charts/osac-devstack --namespace osac \
  "${profile_values[@]}" --show-only templates/cdi-rbac.yaml)
cdi_route_rules=$(awk '/^rules:/ { in_rules = 1; next }
  in_rules && /^---$/ { exit }
  in_rules { print }' <<<"$cdi_rbac_render")
expected_cdi_route_rules='- apiGroups: ["route.openshift.io"]
  resources: ["routes"]
  verbs: ["get", "list", "watch"]'
if [[ "$cdi_route_rules" != "$expected_cdi_route_rules" ]]; then
  echo "dev-full CDI must have only read access to the placeholder Route API" >&2
  exit 1
fi
cdi_route_binding=$(sed -n '/^roleRef:/,$p' <<<"$cdi_rbac_render")
expected_cdi_route_binding='roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: test-osac-devstack-cdi-route-reader
subjects:
- kind: ServiceAccount
  name: cdi-sa
  namespace: cdi'
if [[ "$cdi_route_binding" != "$expected_cdi_route_binding" ]]; then
  echo "dev-full must grant Route read access only to the CDI controller account" >&2
  exit 1
fi
for disabled_value in virt.enabled rbac.create; do
  disabled_render=$(helm template test charts/osac-devstack --namespace osac \
    "${profile_values[@]}" --set "$disabled_value=false")
  if grep -Fq 'cdi-route-reader' <<<"$disabled_render"; then
    echo "CDI Route permissions must be absent when $disabled_value is false" >&2
    exit 1
  fi
done
osac_render=$(helm template osac charts/osac --namespace osac \
  --values values/dev/kind-instance.yaml \
  --values values/dev/kind-instance-devfull.yaml \
  --set-string global.osacDeploymentId=osac/osac)
aap_default_render=$(helm template osac charts/osac --namespace osac \
  --values charts/osac/ci/default-values.yaml --show-only charts/aap/templates/instance-groups.yaml)
assert_aap_storage_tls() {
  awk -v value="\"$1\"" '
    BEGIN { RS = "---" }
    /kind: ConfigMap/ && /name: storage-operations-ig/ &&
      $0 ~ "OSAC_STORAGE_VALIDATE_CERTS: " value { found = 1 }
    END { exit !found }
  '
}
if ! assert_aap_storage_tls true <<<"$aap_default_render" \
  || ! assert_aap_storage_tls false <<<"$osac_render"; then
  echo "AAP storage TLS must default to verification and honor the dev-full override" >&2
  exit 1
fi
if ! awk 'BEGIN { RS = "---" } /metering-service:latest/ && /imagePullPolicy: IfNotPresent/ { found = 1 } END { exit !found }' \
  <<<"$osac_render"; then
  echo "Kind dev-full must use the locally loaded metering image without pulling it" >&2
  exit 1
fi
if ! awk '/name: OSAC_AAP_ORGANIZATION/ { getline; if ($0 ~ /value: "Default"/) found = 1 } END { exit !found }' \
  <<<"$osac_render"; then
  echo "dev-full must use the AWX Default organization that configure-awx.sh assigns OSAC resources to" >&2
  exit 1
fi
if ! awk '/name: OSAC_ENABLE_NETWORKING_PROVISIONING/ { getline; if ($0 ~ /value: "false"/) found = 1 } END { exit !found }' \
  <<<"$osac_render"; then
  echo "Kind dev-full must disable provider networking so it does not require Netris" >&2
  exit 1
fi
if awk 'BEGIN { RS = "---" } /kind: Deployment/ && /name: osac-ui/ { found = 1 } END { exit found ? 0 : 1 }' \
  <<<"$osac_render"; then
  echo "dev-full must keep the umbrella chart's UI disabled to avoid a second release owner" >&2
  exit 1
fi

if grep -Eq '^kind: MutatingAdmissionPolicy(Binding)?$' <<<"$chart_render"; then
  echo "the ARM64 VM compatibility policy must be disabled by default and for Linux dev-full" >&2
  exit 1
fi

arm64_compat_render=$(helm template test charts/osac-devstack --namespace osac \
  --set arm64VmCompatibility.enabled=true)
policy_count=$(grep -c '^kind: MutatingAdmissionPolicy$' <<<"$arm64_compat_render" || true)
binding_count=$(grep -c '^kind: MutatingAdmissionPolicyBinding$' <<<"$arm64_compat_render" || true)
if [[ "$policy_count" != 1 || "$binding_count" != 1 ]]; then
  echo "Apple Silicon dev-full must render exactly one VM compatibility policy and binding" >&2
  exit 1
fi
if ! grep -Fq 'apiVersion: admissionregistration.k8s.io/v1' <<<"$arm64_compat_render" \
  || ! grep -Fq 'operations: ["CREATE", "UPDATE"]' <<<"$arm64_compat_render" \
  || ! grep -Fq 'resources: ["virtualmachines"]' <<<"$arm64_compat_render" \
  || ! grep -Fq 'failurePolicy: Fail' <<<"$arm64_compat_render" \
  || ! grep -Fq 'operator: Exists' <<<"$arm64_compat_render" \
  || ! grep -Fq 'key: osac.openshift.io/tenant-ref' <<<"$arm64_compat_render" \
  || ! grep -Fq '/spec/template/spec/domain/features/smm' <<<"$arm64_compat_render" \
  || ! grep -Fq '/spec/template/spec/domain/features/hyperv' <<<"$arm64_compat_render" \
  || ! grep -Fq '/spec/template/spec/domain/clock/timer/hyperv' <<<"$arm64_compat_render"; then
  echo "the ARM64 VM compatibility resources must scope and remove only the planned KubeVirt fields" >&2
  exit 1
fi

mac_arm_make_output=$(make --no-print-directory --dry-run install-devstack \
  PLATFORM=kind PROFILE=dev-full NS=osac HOST_IS_MAC_ARM=true)
if ! grep -Fq -- '--set arm64VmCompatibility.enabled=true' <<<"$mac_arm_make_output" \
  || ! grep -Fq 'scripts/dev-full/check-cluster-compatibility.sh --kubeconfig "$KIND_KUBECONFIG" --context "kind-osac-dev"' \
    <<<"$mac_arm_make_output"; then
  echo "Apple Silicon dev-full must check node architecture and enable the compatibility policy" >&2
  exit 1
fi
if ! grep -Fq 'build-fedora-image.sh osac-dev localhost/osac-dev/fedora-arm64:pci-nomsi-v1' <<<"$mac_arm_make_output" \
  || ! grep -Fq 'catalog.diskImages[0].name=fedora-mac-arm64' <<<"$mac_arm_make_output" \
  || ! grep -Fq 'catalog.diskImages[0].sourceRef=localhost/osac-dev/fedora-arm64:pci-nomsi-v1' <<<"$mac_arm_make_output"; then
  echo "Mac dev-full must prepare the Fedora disk and select it in the development catalog" >&2
  exit 1
fi
mac_seed_render=$(helm template test charts/osac-devstack --namespace osac \
  --set-string 'catalog.diskImages[0].name=fedora-mac-arm64' \
  --set-string 'catalog.diskImages[0].sourceRef=localhost/osac-dev/fedora-arm64:pci-nomsi-v1' \
  --set-json 'catalog.diskImages[0].architecture=["ARCHITECTURE_ARM64"]' \
  --show-only templates/hooks/seed-catalog.yaml)
if ! grep -Fq 'value: "fedora-mac-arm64"' <<<"$mac_seed_render" \
  || ! grep -Fq 'value: "localhost/osac-dev/fedora-arm64:pci-nomsi-v1"' <<<"$mac_seed_render" \
  || ! grep -Fq 'value: "[\"ARCHITECTURE_ARM64\"]"' <<<"$mac_seed_render" \
  || ! grep -Fq 'value: "quay.io/containerdisks/fedora:latest"' <<<"$chart_render"; then
  echo "catalog seeding must receive the selected disk source and truthful architectures" >&2
  exit 1
fi

linux_make_output=$(make --no-print-directory --dry-run install-devstack \
  PLATFORM=kind PROFILE=dev-full NS=osac HOST_IS_MAC_ARM=false)
if grep -Fq 'arm64VmCompatibility.enabled=true' <<<"$linux_make_output" \
  || grep -Eq 'check-cluster-compatibility\.sh|--context "kind-osac-dev"' <<<"$linux_make_output" \
  || grep -Fq 'build-fedora-image.sh' <<<"$linux_make_output" \
  || grep -Fq 'fedora-mac-arm64' <<<"$linux_make_output"; then
  echo "Linux dev-full must not enable the ARM64 VM compatibility policy or run its compatibility check" >&2
  exit 1
fi

dev_make_output=$(make --no-print-directory --dry-run install \
  PLATFORM=kind PROFILE=dev NS=osac HOST_IS_MAC_ARM=true)
if grep -Fq 'osac-devstack' <<<"$dev_make_output" \
  || grep -Fq 'arm64VmCompatibility.enabled=true' <<<"$dev_make_output" \
  || grep -Fq 'build-fedora-image.sh' <<<"$dev_make_output"; then
  echo "PROFILE=dev must not install the dev-full ARM64 VM compatibility policy" >&2
  exit 1
fi

preflight_stub_dir=$(mktemp -d)
trap 'rm -rf "$preflight_stub_dir"' EXIT
cat >"$preflight_stub_dir/kubectl" <<'KUBECTL'
#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  version)
    if [[ "${2:-}" != "-o" || "${3:-}" != "json" ]]; then
      echo "kubectl version must request JSON: $*" >&2
      exit 2
    fi
    printf '{"serverVersion":{"gitVersion":"%s"}}\n' "${MOCK_SERVER_VERSION:-}"
    ;;
  get)
    printf '%s\n' "${MOCK_NODE_ARCHITECTURES:-}" | tr ' ' '\n'
    ;;
  *)
    echo "unexpected kubectl invocation: $*" >&2
    exit 2
    ;;
esac
KUBECTL
chmod +x "$preflight_stub_dir/kubectl"

compatibility_check=scripts/dev-full/check-cluster-compatibility.sh
if ! PATH="$preflight_stub_dir:$PATH" MOCK_SERVER_VERSION=v1.36.0 \
  MOCK_NODE_ARCHITECTURES='arm64 arm64' "$compatibility_check" >/dev/null; then
  echo "the installer must accept a Kubernetes 1.36 API server with arm64 nodes" >&2
  exit 1
fi
if ! PATH="$preflight_stub_dir:$PATH" MOCK_SERVER_VERSION=v1.37.1 \
  MOCK_NODE_ARCHITECTURES='arm64' "$compatibility_check" >/dev/null; then
  echo "the installer must accept Kubernetes API servers newer than 1.36" >&2
  exit 1
fi
if output=$(PATH="$preflight_stub_dir:$PATH" MOCK_SERVER_VERSION=v1.35.9 \
  MOCK_NODE_ARCHITECTURES='arm64' "$compatibility_check" 2>&1); then
  echo "the installer must reject Kubernetes API servers older than 1.36" >&2
  exit 1
elif ! grep -Fq 'requires a Kubernetes API server v1.36 or later' <<<"$output" \
  || ! grep -Fq 'Upgrade this Kind cluster or recreate it' <<<"$output"; then
  echo "an older Kubernetes API server must produce actionable remediation" >&2
  exit 1
fi
if output=$(PATH="$preflight_stub_dir:$PATH" MOCK_SERVER_VERSION=v1.36.0 \
  MOCK_NODE_ARCHITECTURES='arm64 amd64' "$compatibility_check" 2>&1); then
  echo "Apple Silicon dev-full must reject non-arm64 Kind nodes" >&2
  exit 1
elif ! grep -Fq 'requires arm64 Kind nodes' <<<"$output"; then
  echo "a non-arm64 Kind cluster must produce an architecture error" >&2
  exit 1
fi

if ! grep -Fq 'FULFILLMENT_TLS_CA_FILE: "/etc/osac-ui/tls/api/bundle.pem"' <<<"$chart_render" \
  || ! grep -Fq 'OIDC_TLS_CA_FILE: "/etc/osac-ui/tls/auth/bundle.pem"' <<<"$chart_render" \
  || ! grep -Fq 'FULFILLMENT_API_URL: "https://fulfillment-internal-api:8001"' <<<"$chart_render" \
  || ! grep -Fq 'OIDC_ISSUER_URL: "https://keycloak.osac.localhost:8443/realms/osac"' <<<"$chart_render" \
  || ! grep -Fq 'imagePullPolicy: IfNotPresent' <<<"$chart_render" \
  || ! grep -Fq 'mountPath: /etc/osac-ui/tls/api' <<<"$chart_render" \
  || ! grep -Fq 'mountPath: /etc/osac-ui/tls/auth' <<<"$chart_render" \
  || ! grep -Fq 'automountServiceAccountToken: false' <<<"$chart_render"; then
  echo "dev-full must deploy the shared osac-ui chart with verified TLS and Kind image settings" >&2
  exit 1
fi

if ! awk 'BEGIN { RS = "---" } /kind: Deployment/ && /name: osac-ui/ { count++ } END { exit count == 1 ? 0 : 1 }' \
  <<<"$chart_render"; then
  echo "osac-devstack must deploy exactly one UI Deployment through its chart dependency" >&2
  exit 1
fi
if awk 'BEGIN { RS = "---" } /kind: Route/ && /name: osac-ui/ { found = 1 } END { exit found ? 0 : 1 }' \
  <<<"$chart_render"; then
  echo "dev-full on Kind must disable the OpenShift UI Route" >&2
  exit 1
fi

ui_route_enabled_render=$(helm template test charts/osac-devstack --namespace osac \
  --set ui.route.enabled=true)
if ! awk 'BEGIN { RS = "---" } /kind: Route/ && /name: osac-ui/ { found = 1 } END { exit !found }' \
  <<<"$ui_route_enabled_render"; then
  echo "the shared UI chart must retain its configurable OpenShift Route" >&2
  exit 1
fi

ui_route_render=$(helm template test charts/osac-devstack --namespace osac --show-only templates/ui.yaml)
if ! grep -Fq 'kind: HTTPRoute' <<<"$ui_route_render" \
  || ! grep -Fq 'ui.osac.localhost' <<<"$ui_route_render" \
  || ! grep -Fq 'name: osac-ui' <<<"$ui_route_render"; then
  echo "dev-full must route the shared osac-ui Service through Gateway API" >&2
  exit 1
fi

for template in \
  templates/hooks/provision-tenant.yaml \
  templates/hooks/seed-catalog.yaml; do
  rendered=$(helm template test charts/osac-devstack --namespace osac "${profile_values[@]}" --show-only "$template")
  if ! grep -Fq 'name: ca-bundle' <<<"$rendered" \
    || ! grep -Fq 'key: bundle.pem' <<<"$rendered" \
    || ! grep -Fq 'mountPath: /etc/ca-bundle' <<<"$rendered"; then
    echo "$template must mount the trusted CA bundle" >&2
    exit 1
  fi
done

for template in \
  templates/hooks/seed-catalog.yaml \
  templates/hooks/provision-tenant.yaml; do
  rendered=$(helm template test charts/osac-devstack --namespace osac "${profile_values[@]}" --show-only "$template")
  if ! grep -Fq 'name: FULFILLMENT_ISSUER_URL' <<<"$rendered" \
    || ! grep -Fq 'name: FULFILLMENT_CLIENT_ID' <<<"$rendered" \
    || ! grep -Fq 'secretName: "fulfillment-controller-credentials"' <<<"$rendered" \
    || ! grep -Fq 'key: "client-id"' <<<"$rendered" \
    || ! grep -Fq 'key: "client-secret"' <<<"$rendered" \
    || ! grep -Fq 'mountPath: /var/run/secrets/fulfillment-client-secret' <<<"$rendered" \
    || ! grep -Fq 'value: "https://keycloak.osac.localhost:8443/realms/osac"' <<<"$rendered"; then
    echo "$template must provide service-account credentials by Secret reference" >&2
    exit 1
  fi
done

custom_auth_values=(
  --set service.auth.controllerCredentials[0].secret.name=custom-fulfillment-credentials
  --set service.auth.controllerCredentials[0].secret.items[0].key=custom-client-id
  --set service.auth.controllerCredentials[0].secret.items[1].key=custom-client-secret
)
for template in \
  templates/hooks/seed-catalog.yaml \
  templates/hooks/provision-tenant.yaml; do
  rendered=$(helm template test charts/osac-devstack --namespace osac \
    "${profile_values[@]}" "${custom_auth_values[@]}" --show-only "$template")
  if ! grep -Fq 'name: "custom-fulfillment-credentials"' <<<"$rendered" \
    || ! grep -Fq 'key: "custom-client-id"' <<<"$rendered" \
    || ! grep -Fq 'secretName: "custom-fulfillment-credentials"' <<<"$rendered" \
    || ! grep -Fq 'key: "custom-client-secret"' <<<"$rendered"; then
    echo "$template must use custom Fulfillment credential Secret references" >&2
    exit 1
  fi
done

for template in \
  templates/hooks/seed-catalog.yaml \
  templates/hooks/provision-tenant.yaml; do
  rendered=$(helm template test charts/osac-devstack --namespace osac \
    "${profile_values[@]}" --show-only "$template")
  if ! grep -Fq 'fsGroup: 1001' <<<"$rendered"; then
    echo "$template must make the mounted client-secret file readable by the CLI image" >&2
    exit 1
  fi
done

if ! grep -Fq 'fulfillment-auth.sh: |' <<<"$chart_render" \
  || ! grep -Fq 'get_fulfillment_access_token()' <<<"$chart_render" \
  || grep -Fq 'kubectl -n "${NS}" create token admin' <<<"$chart_render"; then
  echo "dev-full Fulfillment callers must exchange service-account credentials for Keycloak tokens" >&2
  exit 1
fi

rendered_script() {
  local script_name="$1"
  awk -v script_name="${script_name}" \
    '$0 == "  " script_name ": |" { in_script = 1; next }
     in_script && /^  [^ ]/ { exit }
     in_script { sub(/^    /, ""); print }' <<<"$chart_render"
}

seed_catalog_script=$(rendered_script "seed-catalog-simple.sh")
if ! grep -Fq 'AUTH_TOKEN="$(get_fulfillment_access_token)"' <<<"$seed_catalog_script" \
  || ! grep -Fq 'Authorization: Bearer ${AUTH_TOKEN}' <<<"$seed_catalog_script"; then
  echo "dev-full catalog seeding must authenticate Fulfillment requests with a Keycloak service-account token" >&2
  exit 1
fi

provision_tenant_script=$(rendered_script "provision-tenant.sh")
if ! grep -Fq 'fulfillment_token="$(get_fulfillment_access_token)"' <<<"$provision_tenant_script" \
  || ! grep -Fq '"authorization: Bearer ${FULFILLMENT_TOKEN}"' <<<"$provision_tenant_script" \
  || ! grep -Fq -- '--from-file=token=/dev/stdin' <<<"$provision_tenant_script"; then
  echo "dev-full tenant provisioning must pass its Keycloak token to grpcurl through the temporary Secret" >&2
  exit 1
fi
if grep -Fq 'kubectl get clusteruserdefinednetwork' <<<"$provision_tenant_script" \
  || grep -Fq 'get subnets' <<<"$provision_tenant_script" \
  || grep -Fq 'kubectl create namespace' <<<"$provision_tenant_script"; then
  echo "dev-full tenant hook must not wait for provider networking resources on Kind" >&2
  exit 1
fi

if ! grep -Fq -- '"-expand-headers"' <<<"$chart_render" \
  || ! grep -Fq 'authorization: Bearer ${FULFILLMENT_TOKEN}' <<<"$chart_render" \
  || ! grep -Fq 'kubectl -n "${NS}" delete secret "${TOKEN_SECRET_NAME}"' <<<"$chart_render"; then
  echo "dev-full tenant gRPC call must read and clean up its temporary Fulfillment-token Secret" >&2
  exit 1
fi

if ! grep -Fq -- '-cacert' <<<"$chart_render" \
  || ! grep -Fq -- '--cacert' <<<"$chart_render" \
  || grep -Eq 'curl.*[[:space:]](-k|--insecure)([[:space:]]|$)|grpcurl.*[[:space:]]-insecure' <<<"$chart_render"; then
  echo "dev-full setup hooks must verify TLS without insecure flags" >&2
  exit 1
fi

awx_render=$(helm template test charts/osac-devstack --namespace osac "${profile_values[@]}" --show-only templates/awx-instance.yaml)
if ! awk 'BEGIN { RS = "---" } /kind: AWX/ { found = 1; if ($0 !~ /app\.kubernetes\.io\/name: osac-devstack/ || $0 ~ /app\.kubernetes\.io\/managed-by/) bad = 1 } END { exit !(found && !bad) }' <<<"$awx_render"; then
  echo "AWX resource must use chart selector labels without the operator-owned managed-by label" >&2
  exit 1
fi

proxy_render=$(helm template test charts/osac-devstack --namespace osac "${profile_values[@]}" \
  --show-only charts/awx-operator/templates/deployment-awx-operator-controller-manager.yaml \
  | scripts/dev-full/helm-post-renderer/helm-post-render.sh)
if ! grep -Fq 'image: ghcr.io/kube-rbac-proxy/kube-rbac-proxy:v0.22.1' <<<"$proxy_render" \
  || grep -Fq 'image: gcr.io/kubebuilder/kube-rbac-proxy:v0.15.0' <<<"$proxy_render"; then
  echo "AWX operator post-renderer must replace the unavailable proxy image" >&2
  exit 1
fi

echo "Dev-full render, ARM64 admission, cluster-version, TLS, and Helm post-render checks passed."
