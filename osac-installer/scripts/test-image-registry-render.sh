#!/usr/bin/env bash
#
# Verify that global.imageRegistry rewrites every Helm-rendered OSAC image
# without changing the default (empty registry) rendering.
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

assert_no_public_registry() {
  local file=$1
  local pattern='image: "(ghcr\.io|quay\.io|docker\.io|gcr\.io|registry\.redhat\.io|registry\.k8s\.io|registry\.connect\.redhat\.com)/'
  if grep -Eq "${pattern}" "${tmp_dir}/${file}.yaml"; then
    echo "public registry image left in ${file} render:" >&2
    grep -E "${pattern}" "${tmp_dir}/${file}.yaml" >&2 || true
    fail "rewritten render still references a public registry"
  fi
}

# osac-operator
render operator "${repo_dir}/osac-operator/charts/operator"
render operator-mirror "${repo_dir}/osac-operator/charts/operator" --set "global.imageRegistry=${mirror}"
assert_contains operator 'image: "ghcr.io/osac-project/osac-operator:latest"'
assert_contains operator-mirror "image: \"${mirror}/osac-project/osac-operator:latest\""
assert_not_contains operator-mirror 'image: "ghcr.io/osac-project/osac-operator'
assert_no_public_registry operator-mirror

# bare-metal-fulfillment-operator
render bmf "${repo_dir}/bare-metal-fulfillment-operator/charts/operator"
render bmf-mirror "${repo_dir}/bare-metal-fulfillment-operator/charts/operator" --set "global.imageRegistry=${mirror}"
assert_contains bmf 'image: "ghcr.io/osac-project/bare-metal-fulfillment-operator:latest"'
assert_contains bmf-mirror "image: \"${mirror}/osac-project/bare-metal-fulfillment-operator:latest\""
assert_no_public_registry bmf-mirror

# fulfillment-service
render fulfillment "${repo_dir}/fulfillment-service/charts/service" \
  -f "${repo_dir}/fulfillment-service/charts/service/ci-values.yaml"
render fulfillment-mirror "${repo_dir}/fulfillment-service/charts/service" \
  -f "${repo_dir}/fulfillment-service/charts/service/ci-values.yaml" --set "global.imageRegistry=${mirror}"
assert_contains fulfillment 'image: "ghcr.io/osac-project/fulfillment-service:latest"'
assert_contains fulfillment 'image: "docker.io/envoyproxy/envoy:v1.37.1"'
assert_contains fulfillment-mirror "image: \"${mirror}/osac-project/fulfillment-service:latest\""
assert_contains fulfillment-mirror "image: \"${mirror}/envoyproxy/envoy:v1.37.1\""
assert_no_public_registry fulfillment-mirror

# osac-aap
render aap "${repo_dir}/osac-aap/charts/aap" --set configAsCode.eeImage=ghcr.io/osac-project/custom-ee:latest
render aap-mirror "${repo_dir}/osac-aap/charts/aap" --set configAsCode.eeImage=ghcr.io/osac-project/custom-ee:latest --set "global.imageRegistry=${mirror}"
assert_contains aap 'image: "ghcr.io/osac-project/osac-aap:latest"'
assert_contains aap 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains aap-mirror "image: \"${mirror}/osac-project/osac-aap:latest\""
assert_contains aap-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_contains aap-mirror "AAP_EE_IMAGE: \"${mirror}/osac-project/custom-ee:latest\""
assert_no_public_registry aap-mirror

# osac-metering
render metering "${repo_dir}/osac-metering/charts/osac-metering"
render metering-mirror "${repo_dir}/osac-metering/charts/osac-metering" --set "global.imageRegistry=${mirror}"
assert_contains metering 'image: "ghcr.io/osac-project/metering-service:latest"'
assert_contains metering 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains metering-mirror "image: \"${mirror}/osac-project/metering-service:latest\""
assert_contains metering-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_no_public_registry metering-mirror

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
assert_no_public_registry ui-mirror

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
assert_no_public_registry umbrella-mirror

# osac-infra
render infra "${installer_dir}/charts/osac-infra"
render infra-mirror "${installer_dir}/charts/osac-infra" --set "global.imageRegistry=${mirror}"
assert_contains infra 'image: "quay.io/jetstack/trust-manager:v0.20.0"'
assert_contains infra 'image: "quay.io/keycloak/keycloak:26.6.4"'
assert_contains infra-mirror "image: \"${mirror}/jetstack/trust-manager:v0.20.0\""
assert_contains infra-mirror "image: \"${mirror}/keycloak/keycloak:26.6.4\""
assert_contains infra-mirror \
  "image: \"${mirror}/sclorg/postgresql-18-c10s@sha256:6be2c9d855f06fb665257a6b0911676a38d740be7022cc61acee1c99a832b1b2\""
assert_no_public_registry infra-mirror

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
assert_no_public_registry infra-third

# osac-deps
render deps "${installer_dir}/charts/osac-deps"
render deps-mirror "${installer_dir}/charts/osac-deps" --set "global.imageRegistry=${mirror}"
assert_contains deps 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains deps-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_no_public_registry deps-mirror

# osac-devstack: the AWX operator subchart hardcodes its own images, so only
# the chart-controlled images are checked here.
render devstack "${installer_dir}/charts/osac-devstack"
render devstack-mirror "${installer_dir}/charts/osac-devstack" --set "global.imageRegistry=${mirror}"
assert_contains devstack 'image: "quay.io/openshift/origin-cli:4.20.0"'
assert_contains devstack-mirror "image: \"${mirror}/openshift/origin-cli:4.20.0\""
assert_contains devstack-mirror "value: \"${mirror}/fullstorydev/grpcurl:latest\""
assert_contains devstack-mirror "value: \"${mirror}/osac-project/osac-aap:latest\""
assert_contains devstack-mirror 'image: quay.io/ansible/awx-operator:2.19.1'
assert_contains devstack-mirror 'image: gcr.io/kubebuilder/kube-rbac-proxy:v0.15.0'

# osac-csi-driver, including trust admission and disabled vendor templates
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
assert_no_public_registry csi-mirror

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
assert_no_public_registry csi-backends-mirror

echo "image registry render test: OK"
