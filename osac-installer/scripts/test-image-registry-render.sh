#!/usr/bin/env bash
#
# Verify that global.imageRegistry rewrites every Helm-rendered OSAC image
# without changing the default (empty registry) rendering.
#
# Run through `make image-registry-render-test`: each chart needs its
# osac-common dependency built first.
#
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
installer_dir=$(cd "${script_dir}/.." && pwd)
repo_dir=$(cd "${installer_dir}/.." && pwd)

mirror="mirror.example.com:8443"
tmp_dir=$(mktemp -d)
trap 'rm -rf "${tmp_dir}"' EXIT

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

render() {
  local name=$1
  shift
  helm template "${name}" "$@" >"${tmp_dir}/${name}.yaml"
}

assert_contains() {
  local file=$1
  local expected=$2
  grep -Fq -- "${expected}" "${tmp_dir}/${file}.yaml" \
    || fail "expected '${expected}' in ${file} render"
}

assert_not_contains() {
  local file=$1
  local unexpected=$2
  if grep -Fq -- "${unexpected}" "${tmp_dir}/${file}.yaml"; then
    fail "unexpected '${unexpected}' in ${file} render"
  fi
}

# Assert that every rendered image starts with the expected registry prefix.
# Additional positional arguments are exact image references to allow (used for
# third-party subcharts that hardcode images).
assert_all_images_mirrored() {
  local file=$1
  local prefix=$2
  shift 2
  local -a allowed=("$@")
  local image allowed_image ok

  while IFS= read -r image; do
    if [[ -z "${image}" ]]; then
      continue
    fi
    case "${image}" in
      "${prefix}"/*) continue ;;
    esac
    ok=false
    for allowed_image in "${allowed[@]}"; do
      if [[ "${image}" == "${allowed_image}" ]]; then
        ok=true
        break
      fi
    done
    if [[ "${ok}" == false ]]; then
      echo "unmirrored image in ${file} render: ${image}" >&2
      fail "rewritten render contains an image outside ${prefix}"
    fi
  done < <(
    grep -E '^[[:space:]]*image:[[:space:]]*' "${tmp_dir}/${file}.yaml" \
      | sed -E 's/^[[:space:]]*image:[[:space:]]*//; s/^"//; s/"$//' \
      || true
  )
}

# osac-operator
render operator "${repo_dir}/osac-operator/charts/operator"
render operator-mirror "${repo_dir}/osac-operator/charts/operator" --set "global.imageRegistry=${mirror}"
assert_contains operator 'image: "ghcr.io/osac-project/osac-operator:latest"'
assert_contains operator-mirror "image: \"${mirror}/osac-project/osac-operator:latest\""
assert_not_contains operator-mirror 'image: "ghcr.io/osac-project/osac-operator'
assert_all_images_mirrored operator-mirror "${mirror}"

# Registry value with a path and a trailing slash
render operator-path "${repo_dir}/osac-operator/charts/operator" --set "global.imageRegistry=${mirror}/osac/"
assert_contains operator-path "image: \"${mirror}/osac/osac-project/osac-operator:latest\""
assert_all_images_mirrored operator-path "${mirror}/osac"

# Numeric image tags stay valid through the string conversion.
render operator-numeric "${repo_dir}/osac-operator/charts/operator" --set image.tag=123
assert_contains operator-numeric 'image: "ghcr.io/osac-project/osac-operator:123"'

# A packaged standalone chart must include the osac-common library chart.
package_dir="${tmp_dir}/packages"
mkdir -p "${package_dir}"
helm package "${repo_dir}/osac-operator/charts/operator" --destination "${package_dir}" >/dev/null
helm template packaged-operator "${package_dir}"/osac-operator-*.tgz \
  --set "global.imageRegistry=${mirror}" >"${tmp_dir}/packaged-operator.yaml"
assert_contains packaged-operator "image: \"${mirror}/osac-project/osac-operator:latest\""
assert_all_images_mirrored packaged-operator "${mirror}"

# bare-metal-fulfillment-operator
render bmf "${repo_dir}/bare-metal-fulfillment-operator/charts/operator"
render bmf-mirror "${repo_dir}/bare-metal-fulfillment-operator/charts/operator" --set "global.imageRegistry=${mirror}"
assert_contains bmf 'image: "ghcr.io/osac-project/bare-metal-fulfillment-operator:latest"'
assert_contains bmf-mirror "image: \"${mirror}/osac-project/bare-metal-fulfillment-operator:latest\""
assert_all_images_mirrored bmf-mirror "${mirror}"

# fulfillment-service
render fulfillment "${repo_dir}/fulfillment-service/charts/service" \
  -f "${repo_dir}/fulfillment-service/charts/service/ci-values.yaml"
render fulfillment-mirror "${repo_dir}/fulfillment-service/charts/service" \
  -f "${repo_dir}/fulfillment-service/charts/service/ci-values.yaml" --set "global.imageRegistry=${mirror}"
assert_contains fulfillment 'image: "ghcr.io/osac-project/fulfillment-service:latest"'
assert_contains fulfillment 'image: "docker.io/envoyproxy/envoy:v1.37.1"'
assert_contains fulfillment-mirror "image: \"${mirror}/osac-project/fulfillment-service:latest\""
assert_contains fulfillment-mirror "image: \"${mirror}/envoyproxy/envoy:v1.37.1\""
assert_all_images_mirrored fulfillment-mirror "${mirror}"

# osac-aap
render aap "${repo_dir}/osac-aap/charts/aap" --set configAsCode.eeImage=ghcr.io/osac-project/custom-ee:latest
render aap-mirror "${repo_dir}/osac-aap/charts/aap" --set configAsCode.eeImage=ghcr.io/osac-project/custom-ee:latest --set "global.imageRegistry=${mirror}"
assert_contains aap 'image: "ghcr.io/osac-project/osac-aap:latest"'
assert_contains aap 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains aap-mirror "image: \"${mirror}/osac-project/osac-aap:latest\""
assert_contains aap-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_contains aap-mirror "AAP_EE_IMAGE: \"${mirror}/osac-project/custom-ee:latest\""
assert_all_images_mirrored aap-mirror "${mirror}"

# The default AAP execution environment is only rendered when a registry is set.
render aap-default-ee "${repo_dir}/osac-aap/charts/aap" --set "global.imageRegistry=${mirror}"
assert_contains aap-default-ee "AAP_EE_IMAGE: \"${mirror}/osac-project/osac-aap:latest\""
render aap-no-ee "${repo_dir}/osac-aap/charts/aap"
assert_not_contains aap-no-ee "AAP_EE_IMAGE:"

# osac-metering
render metering "${repo_dir}/osac-metering/charts/osac-metering"
render metering-mirror "${repo_dir}/osac-metering/charts/osac-metering" --set "global.imageRegistry=${mirror}"
assert_contains metering 'image: "ghcr.io/osac-project/metering-service:latest"'
assert_contains metering 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains metering-mirror "image: \"${mirror}/osac-project/metering-service:latest\""
assert_contains metering-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_all_images_mirrored metering-mirror "${mirror}"

# osac-metering adapters (disabled by default)
metering_adapter_args=(
  --set echoAdapter.enabled=true
  --set echoAdapter.image.repository=ghcr.io/osac-project/metering-echo-adapter
  --set echoAdapter.image.tag=test
  --set m360Adapter.enabled=true
  --set m360Adapter.image.repository=ghcr.io/osac-project/metering-m360-adapter
  --set m360Adapter.image.tag=test
  --set m360Adapter.m360.apiKeySecret=test
  --set m360Adapter.m360.apiUrl=https://m360.example.com
)
render metering-adapters "${repo_dir}/osac-metering/charts/osac-metering" "${metering_adapter_args[@]}"
render metering-adapters-mirror "${repo_dir}/osac-metering/charts/osac-metering" "${metering_adapter_args[@]}" --set "global.imageRegistry=${mirror}"
assert_contains metering-adapters 'image: "ghcr.io/osac-project/metering-echo-adapter:test"'
assert_contains metering-adapters 'image: "ghcr.io/osac-project/metering-m360-adapter:test"'
assert_contains metering-adapters-mirror "image: \"${mirror}/osac-project/metering-echo-adapter:test\""
assert_contains metering-adapters-mirror "image: \"${mirror}/osac-project/metering-m360-adapter:test\""
assert_all_images_mirrored metering-adapters-mirror "${mirror}"

# osac-ui
ui_args=(
  --set api.fulfillment.certs.caBundle.configMap=ca-bundle
  --set auth.certs.caBundle.configMap=ca-bundle
  --set auth.oidcIssuerURL=https://keycloak.example.com/realms/osac
)
render ui "${repo_dir}/osac-ui/charts/ui" "${ui_args[@]}"
render ui-mirror "${repo_dir}/osac-ui/charts/ui" "${ui_args[@]}" --set "global.imageRegistry=${mirror}"
assert_contains ui 'image: "ghcr.io/osac-project/osac-ui:main"'
assert_contains ui-mirror "image: \"${mirror}/osac-project/osac-ui:main\""
assert_all_images_mirrored ui-mirror "${mirror}"

# Registry-less references get the mirror prefix prepended.
render ui-registryless "${repo_dir}/osac-ui/charts/ui" "${ui_args[@]}" \
  --set images.ui=envoyproxy/envoy:v1 \
  --set "global.imageRegistry=${mirror}"
assert_contains ui-registryless "image: \"${mirror}/envoyproxy/envoy:v1\""
assert_all_images_mirrored ui-registryless "${mirror}"

# osac umbrella chart
umbrella_args=(
  -f "${installer_dir}/charts/osac/ci/default-values.yaml"
)
render umbrella "${installer_dir}/charts/osac" "${umbrella_args[@]}"
render umbrella-mirror "${installer_dir}/charts/osac" "${umbrella_args[@]}" --set "global.imageRegistry=${mirror}"
assert_contains umbrella 'image: "ghcr.io/osac-project/osac-operator:latest"'
assert_contains umbrella 'image: "ghcr.io/osac-project/osac-aap:latest"'
assert_contains umbrella-mirror "image: \"${mirror}/osac-project/osac-operator:latest\""
assert_contains umbrella-mirror "image: \"${mirror}/osac-project/osac-aap:latest\""
assert_contains umbrella-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_contains umbrella-mirror \
  "image: \"${mirror}/sclorg/postgresql-18-c10s@sha256:6be2c9d855f06fb665257a6b0911676a38d740be7022cc61acee1c99a832b1b2\""
assert_all_images_mirrored umbrella-mirror "${mirror}"

# osac umbrella hooks that are disabled in the default CI values
render umbrella-hooks "${installer_dir}/charts/osac" "${umbrella_args[@]}" \
  --set hubAccess.enabled=true \
  --set lvms.enabled=true \
  --set clusterVersions.enabled=true \
  --set "global.imageRegistry=${mirror}"
assert_contains umbrella-hooks "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_all_images_mirrored umbrella-hooks "${mirror}"

# osac-infra
render infra "${installer_dir}/charts/osac-infra"
render infra-mirror "${installer_dir}/charts/osac-infra" --set "global.imageRegistry=${mirror}"
assert_contains infra 'image: "quay.io/jetstack/trust-manager:v0.20.0"'
assert_contains infra 'image: "quay.io/keycloak/keycloak:26.6.4"'
assert_contains infra-mirror "image: \"${mirror}/jetstack/trust-manager:v0.20.0\""
assert_contains infra-mirror "image: \"${mirror}/keycloak/keycloak:26.6.4\""
assert_contains infra-mirror \
  "image: \"${mirror}/sclorg/postgresql-18-c10s@sha256:6be2c9d855f06fb665257a6b0911676a38d740be7022cc61acee1c99a832b1b2\""
assert_all_images_mirrored infra-mirror "${mirror}"

# osac-infra bundled services and CoreDNS rewrite, disabled by default
render infra-gated "${installer_dir}/charts/osac-infra" \
  --set bundledVault.enabled=true \
  --set bundledPostgres.enabled=true \
  --set coredns.localhostRewrite=true \
  --set bundledVault.keycloakIssuerUrl=https://keycloak.example.com/realms/osac \
  --set "global.imageRegistry=${mirror}"
assert_contains infra-gated "image: \"${mirror}/openbao/openbao:2.6.2\""
assert_contains infra-gated "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_contains infra-gated \
  "image: \"${mirror}/sclorg/postgresql-18-c10s@sha256:6be2c9d855f06fb665257a6b0911676a38d740be7022cc61acee1c99a832b1b2\""
assert_all_images_mirrored infra-gated "${mirror}"

# osac-infra optional operator hooks, disabled by default. EVPN is omitted
# because it requires real fabric values; the other gates only render hooks.
render infra-features "${installer_dir}/charts/osac-infra" \
  --set metal3.enabled=true \
  --set mce.enabled=true \
  --set cnv.enabled=true \
  --set metallb.enabled=true \
  --set lvms.enabled=true \
  --set kafka.enabled=true \
  --set "global.imageRegistry=${mirror}"
assert_contains infra-features "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_all_images_mirrored infra-features "${mirror}"

# Third-party charts in osac-infra. NetBox and its Bitnami subcharts honor
# global.imageRegistry; NetBox's test pod and TopoLVM need explicit overrides.
render infra-third "${installer_dir}/charts/osac-infra" \
  --set netbox.enabled=true \
  --set topolvm.enabled=true \
  --set "global.imageRegistry=${mirror}" \
  --set netbox.global.security.allowInsecureImages=true \
  --set "netbox.test.image.repository=${mirror}/busybox" \
  --set "topolvm.image.repository=${mirror}/topolvm/topolvm-with-sidecar"
assert_contains infra-third "image: \"${mirror}/netbox-community/netbox:v4.7.2\""
assert_contains infra-third "image: ${mirror}/bitnami/postgresql:latest"
assert_contains infra-third "image: \"${mirror}/busybox:1.38.0\""
assert_contains infra-third \
  "image: \"${mirror}/topolvm/topolvm-with-sidecar:0.41.1@sha256:70548dbe0c6addcccf79a557f29e95db2e6dc2cba2102988c91f30086004d0fc\""
assert_all_images_mirrored infra-third "${mirror}"

# osac-deps
render deps "${installer_dir}/charts/osac-deps"
render deps-mirror "${installer_dir}/charts/osac-deps" --set "global.imageRegistry=${mirror}"
assert_contains deps 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains deps-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_all_images_mirrored deps-mirror "${mirror}"

# osac-devstack: the AWX operator subchart hardcodes its own images, so allow
# those two while requiring everything else under the mirror.
render devstack "${installer_dir}/charts/osac-devstack"
render devstack-mirror "${installer_dir}/charts/osac-devstack" --set "global.imageRegistry=${mirror}"
assert_contains devstack 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains devstack-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_contains devstack-mirror "value: \"${mirror}/fullstorydev/grpcurl:latest\""
assert_contains devstack-mirror "value: \"${mirror}/osac-project/osac-aap:latest\""
assert_contains devstack-mirror 'image: quay.io/ansible/awx-operator:2.19.1'
assert_contains devstack-mirror 'image: gcr.io/kubebuilder/kube-rbac-proxy:v0.15.0'
assert_all_images_mirrored devstack-mirror "${mirror}" \
  'quay.io/ansible/awx-operator:2.19.1' \
  'gcr.io/kubebuilder/kube-rbac-proxy:v0.15.0'

# osac-csi-driver, including trust admission
csi_args=(
  --namespace osac-csi
  --set global.fulfillmentTrust.enabled=true
  --set global.fulfillmentTrust.admission.image.tag=v0.6.0
  --set global.fulfillmentTrust.clusterOrderUID=test-cluster-order-uid
  --set global.fulfillmentTrust.tenant=tenant1
  --set controller.fulfillment.endpoint=fulfillment-internal-api:8001
  --set controller.fulfillment.issuerUrl=https://keycloak.example.com/realms/osac
  --set controller.fulfillment.tls.caBundle.configMap=ca-bundle
  --set controller.fulfillment.tls.caBundle.key=bundle.pem
  --set controller.fulfillment.credentials.secretName=fulfillment-controller-credentials
)
render csi "${repo_dir}/osac-csi-driver/charts/csi-driver" "${csi_args[@]}"
render csi-mirror "${repo_dir}/osac-csi-driver/charts/csi-driver" "${csi_args[@]}" --set "global.imageRegistry=${mirror}"
assert_contains csi 'image: "ghcr.io/osac-project/osac-csi-driver:main"'
assert_contains csi 'image: "registry.k8s.io/sig-storage/csi-provisioner:v5.1.0"'
assert_contains csi 'image: "ghcr.io/osac-project/osac-operator:v0.6.0"'
assert_contains csi-mirror "image: \"${mirror}/osac-project/osac-csi-driver:main\""
assert_contains csi-mirror "image: \"${mirror}/sig-storage/csi-provisioner:v5.1.0\""
assert_contains csi-mirror "image: \"${mirror}/osac-project/osac-operator:v0.6.0\""
assert_contains csi-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_all_images_mirrored csi-mirror "${mirror}"

# osac-csi-driver vendor node DaemonSets (disabled by default)
csi_vendor_args=(
  --set vendors.pure.enabled=true
  --set vendors.trident.enabled=true
  --set vendors.vast.enabled=true
)
render csi-vendors "${repo_dir}/osac-csi-driver/charts/csi-driver" "${csi_vendor_args[@]}"
render csi-vendors-mirror "${repo_dir}/osac-csi-driver/charts/csi-driver" "${csi_vendor_args[@]}" --set "global.imageRegistry=${mirror}"
assert_contains csi-vendors 'image: "docker.io/portworx/px-pure-csi-driver:26.2.2"'
assert_contains csi-vendors 'image: "registry.connect.redhat.com/netapp/trident:25.10.0"'
assert_contains csi-vendors 'image: "docker.io/vastdataorg/csi:v2.6.8"'
assert_contains csi-vendors-mirror "image: \"${mirror}/portworx/px-pure-csi-driver:26.2.2\""
assert_contains csi-vendors-mirror "image: \"${mirror}/netapp/trident:25.10.0\""
assert_contains csi-vendors-mirror "image: \"${mirror}/vastdataorg/csi:v2.6.8\""
assert_all_images_mirrored csi-vendors-mirror "${mirror}"

# osac-csi-driver vendor controllers
csi_backend_args=(
  --set trident.enabled=true
  --set vast.enabled=true
  --set pure.enabled=true
)
render csi-backends "${repo_dir}/osac-csi-driver/charts/csi-backends" "${csi_backend_args[@]}"
render csi-backends-mirror "${repo_dir}/osac-csi-driver/charts/csi-backends" "${csi_backend_args[@]}" --set "global.imageRegistry=${mirror}"
assert_contains csi-backends 'image: "registry.connect.redhat.com/netapp/trident:25.10.0"'
assert_contains csi-backends 'image: "docker.io/vastdataorg/csi:v2.6.8"'
assert_contains csi-backends-mirror "image: \"${mirror}/netapp/trident:25.10.0\""
assert_contains csi-backends-mirror "image: \"${mirror}/vastdataorg/csi:v2.6.8\""
assert_contains csi-backends-mirror "image: \"${mirror}/portworx/px-pure-csi-driver:26.2.2\""
assert_all_images_mirrored csi-backends-mirror "${mirror}"

render csi-backends-numeric "${repo_dir}/osac-csi-driver/charts/csi-backends" --set trident.enabled=true --set trident.image.tag=123
assert_contains csi-backends-numeric 'image: "registry.connect.redhat.com/netapp/trident:123"'

# Repeated hyphens and double underscores are valid repository separators.
for valid_registry in \
  mirror.example.com:8443/team--prod \
  mirror.example.com:8443/team__prod; do
  if ! helm template osac "${installer_dir}/charts/osac" "${umbrella_args[@]}" \
    --set "global.imageRegistry=${valid_registry}" >/dev/null 2>&1; then
    fail "valid global.imageRegistry value '${valid_registry}' was rejected"
  fi
done

# Invalid registry values must fail schema validation.
for invalid_registry in \
  https://mirror.example.com \
  mirror \
  mirror.example.com/OSAC \
  mirror.example.com:8443/team..prod; do
  if helm template osac "${installer_dir}/charts/osac" "${umbrella_args[@]}" \
    --set "global.imageRegistry=${invalid_registry}" >/dev/null 2>&1; then
    fail "invalid global.imageRegistry value '${invalid_registry}' was accepted"
  fi
done

echo "image registry render test: OK"
