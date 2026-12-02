#!/usr/bin/env bash
set -euo pipefail
umask 077

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
OSAC_ROOT="$(cd -- "${SCRIPT_DIR}/../../.." && pwd)"
source "${SCRIPT_DIR}/demo-env.sh"
OSAC_CLUSTER_NAME="${OSAC_CLUSTER_NAME:-osac-maas-demo}"
MAAS_CLUSTER_NAME="${MAAS_CLUSTER_NAME:-aigrid-maas-demo}"
DEMO_DIR="${OSAC_MAAS_DEMO_DIR:-${TMPDIR:-/tmp}/osac-6488-maas-demo}"
ENV_FILE="${DEMO_DIR}/demo.env"
DEMO_MARKER="${DEMO_DIR}/.osac-maas-demo"
maas_demo_load_env "$DEMO_DIR" "$ENV_FILE" "$DEMO_MARKER" || exit 1
OSAC_HOST_KUBECONFIG="${DEMO_DIR}/osac-host.kubeconfig"
MAAS_HOST_KUBECONFIG="${DEMO_DIR}/maas-host.kubeconfig"
OSAC_HUB_KUBECONFIG="${DEMO_DIR}/osac-hub-internal.kubeconfig"
MAAS_OPERATOR_KUBECONFIG="${DEMO_DIR}/maas-hub-internal.kubeconfig"
FULFILLMENT_IMAGE="localhost/osac-fulfillment-service:maas-demo"
OPERATOR_IMAGE="localhost/osac-operator:maas-demo"

export KIND_EXPERIMENTAL_PROVIDER=podman

fail() {
  echo "Error: $*" >&2
  exit 1
}

validate_demo_dir() {
  [[ "$(basename -- "$DEMO_DIR")" == "osac-6488-maas-demo" ]] ||
    fail "demo directory must be named osac-6488-maas-demo: $DEMO_DIR"
  [[ ! -L "$DEMO_DIR" ]] || fail "refusing to use a symlink as the demo directory: $DEMO_DIR"
}

require_command() {
  command -v "$1" >/dev/null 2>&1 || fail "required command not found: $1"
}

cluster_exists() {
  kind get clusters | grep -Fxq "$1"
}

export_kubeconfig() {
  local name="$1" output="$2"
  mkdir -p "$(dirname -- "$output")"
  kind export kubeconfig --name "$name" --kubeconfig "$output"
  chmod 600 "$output"
}

create_cluster() {
  local name="$1" kubeconfig="$2" config="$3"
  if cluster_exists "$name"; then
    echo "Using existing Kind cluster '$name'."
  else
    echo "Creating Podman-backed Kind cluster '$name'."
    kind create cluster --name "$name" --config "$config" --kubeconfig "$kubeconfig" --wait 120s
  fi
  export_kubeconfig "$name" "$kubeconfig"
}

make_internal_kubeconfig() {
  local source="$1" output="$2" cluster_name="$3"
  cp "$source" "$output"
  chmod 600 "$output"
  local kube_cluster
  kube_cluster="$(kubectl --kubeconfig "$output" config view -o jsonpath='{.clusters[0].name}')"
  kubectl --kubeconfig "$output" config unset "clusters.${kube_cluster}.certificate-authority-data" >/dev/null 2>&1 || true
  kubectl --kubeconfig "$output" config unset "clusters.${kube_cluster}.certificate-authority" >/dev/null 2>&1 || true
  kubectl --kubeconfig "$output" config set-cluster "$kube_cluster" \
    --server="https://${cluster_name}-control-plane:6443" \
    --insecure-skip-tls-verify=true >/dev/null
}

write_env_file() {
  mkdir -p "$DEMO_DIR"
  {
    printf 'export OSAC_MAAS_DEMO_DIR=%q\n' "$DEMO_DIR"
    printf 'export OSAC_CLUSTER_NAME=%q\n' "$OSAC_CLUSTER_NAME"
    printf 'export MAAS_CLUSTER_NAME=%q\n' "$MAAS_CLUSTER_NAME"
    printf 'export KUBECONFIG=%q\n' "$OSAC_HOST_KUBECONFIG"
    printf 'export OSAC_NAMESPACE=%q\n' "osac"
    printf 'export OSAC_CLI_PATH=%q\n' "${DEMO_DIR}/bin/osac"
    printf 'export OSAC_CONFIG=%q\n' "${DEMO_DIR}/cli-config"
    printf 'export OSAC_FULFILLMENT_ADDRESS=%q\n' "fulfillment-api.osac.localhost:8443"
    printf 'export OSAC_FULFILLMENT_PRIVATE_ADDRESS=%q\n' "fulfillment-internal-api.osac.localhost:8443"
    printf 'export OSAC_HUB_KUBECONFIG=%q\n' "$OSAC_HUB_KUBECONFIG"
    printf 'export MAAS_HOST_KUBECONFIG=%q\n' "$MAAS_HOST_KUBECONFIG"
    printf 'export MAAS_OPERATOR_KUBECONFIG=%q\n' "$MAAS_OPERATOR_KUBECONFIG"
  } >"$ENV_FILE"
  chmod 600 "$ENV_FILE"
}

setup() {
  validate_demo_dir
  if [[ -e "$DEMO_DIR" && ! -f "$DEMO_MARKER" ]]; then
    [[ -d "$DEMO_DIR" ]] || fail "demo path exists and is not a directory: $DEMO_DIR"
    local only_cli_config=false
    if [[ -d "${DEMO_DIR}/cli-config" && ! -L "${DEMO_DIR}/cli-config" &&
      -f "${DEMO_DIR}/cli-config/config.json" && ! -L "${DEMO_DIR}/cli-config/config.json" ]] &&
      [[ -z "$(find "$DEMO_DIR" -mindepth 1 -maxdepth 1 ! -name cli-config -print -quit)" ]] &&
      [[ -z "$(find "${DEMO_DIR}/cli-config" -mindepth 1 -maxdepth 1 ! -name config.json -print -quit)" ]]; then
      only_cli_config=true
    fi
    if [[ "$only_cli_config" != true ]]; then
      [[ -z "$(find "$DEMO_DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]] ||
        fail "demo directory already contains files and is not owned by this script: $DEMO_DIR"
    else
      echo "Reusing the demo CLI config left by the previous cleanup."
    fi
  fi
  for command in kind podman kubectl oc jq go make helm uv; do
    require_command "$command"
  done
  mkdir -p "$DEMO_DIR"
  [[ -O "$DEMO_DIR" ]] || fail "demo directory is not owned by the current user: $DEMO_DIR"
  chmod 700 "$DEMO_DIR"
  : >"$DEMO_MARKER"
  chmod 600 "$DEMO_MARKER"

  local osac_kind_config="${OSAC_ROOT}/osac-installer/kind-config.yaml"
  local maas_kind_config="${DEMO_DIR}/maas-kind-config.yaml"
  cat >"$maas_kind_config" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
EOF

  create_cluster "$OSAC_CLUSTER_NAME" "$OSAC_HOST_KUBECONFIG" "$osac_kind_config"
  create_cluster "$MAAS_CLUSTER_NAME" "$MAAS_HOST_KUBECONFIG" "$maas_kind_config"

  make -C "${OSAC_ROOT}/fulfillment-service" image-build \
    IMG="$FULFILLMENT_IMAGE" CONTAINER_TOOL=podman
  make -C "${OSAC_ROOT}/osac-operator" image-build \
    IMG="$OPERATOR_IMAGE" CONTAINER_TOOL=podman
  # Load separately: the Podman Kind provider can assign the first image ID to
  # both local tags when multiple images are loaded in one invocation.
  kind load docker-image --name "$OSAC_CLUSTER_NAME" "$FULFILLMENT_IMAGE"
  kind load docker-image --name "$OSAC_CLUSTER_NAME" "$OPERATOR_IMAGE"

  mkdir -p "${DEMO_DIR}/bin"
  (cd "${OSAC_ROOT}/fulfillment-service" && go build -o "${DEMO_DIR}/bin/osac" ./cmd/osac)

  local extra_helm_args
  extra_helm_args="--set global.services.maas.enabled=true \
--set service.externalHostname=fulfillment-api.osac.localhost \
--set service.internalHostname=fulfillment-internal-api.osac.localhost \
--set service.images.service.repository=localhost/osac-fulfillment-service \
--set service.images.service.tag=maas-demo \
--set service.images.service.pullPolicy=IfNotPresent \
--set operator.image.repository=localhost/osac-operator \
--set operator.image.tag=maas-demo \
--set operator.image.pullPolicy=IfNotPresent"
  KIND_EXPERIMENTAL_PROVIDER=podman make -C "${OSAC_ROOT}/osac-installer" install \
    PLATFORM=kind PROFILE=dev NS=osac KIND_CLUSTER_NAME="$OSAC_CLUSTER_NAME" \
    KIND_KUBECONFIG="$OSAC_HOST_KUBECONFIG" \
    CONTAINER_TOOL=podman EXTRA_HELM_ARGS="$extra_helm_args"

  for deployment in fulfillment-controller fulfillment-grpc-server osac-operator; do
    kubectl --kubeconfig "$OSAC_HOST_KUBECONFIG" -n osac rollout restart "deployment/$deployment"
    kubectl --kubeconfig "$OSAC_HOST_KUBECONFIG" -n osac rollout status "deployment/$deployment" --timeout=5m
  done

  make_internal_kubeconfig "$OSAC_HOST_KUBECONFIG" "$OSAC_HUB_KUBECONFIG" "$OSAC_CLUSTER_NAME"
  make_internal_kubeconfig "$MAAS_HOST_KUBECONFIG" "$MAAS_OPERATOR_KUBECONFIG" "$MAAS_CLUSTER_NAME"
  kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" apply \
    -f "${SCRIPT_DIR}/managedcluster-crd.yaml"

  write_env_file
  echo
  echo "Demo environment is ready. In a new shell run:"
  printf '  source %q\n' "$ENV_FILE"
  printf '  %q\n' "${SCRIPT_DIR}/demo.sh"
  echo "The E2E test also runs here with:"
  printf '  %q\n' "${SCRIPT_DIR}/run-kind.sh"
}

cleanup() {
  validate_demo_dir
  [[ -f "$DEMO_MARKER" ]] || fail "refusing cleanup; demo ownership marker is missing: $DEMO_MARKER"
  for name in "$OSAC_CLUSTER_NAME" "$MAAS_CLUSTER_NAME"; do
    if cluster_exists "$name"; then
      kind delete cluster --name "$name"
    fi
  done
  rm -f -- "$ENV_FILE" "${DEMO_DIR}/maas-kind-config.yaml" \
    "$OSAC_HUB_KUBECONFIG" "$MAAS_OPERATOR_KUBECONFIG" \
    "$OSAC_HOST_KUBECONFIG" "$MAAS_HOST_KUBECONFIG" "${DEMO_DIR}/bin/osac" \
    "${DEMO_DIR}/cli-config/config.json"
  rmdir -- "${DEMO_DIR}/bin" 2>/dev/null || true
  rmdir -- "${DEMO_DIR}/cli-config" 2>/dev/null || true
  if [[ -z "$(find "$DEMO_DIR" -mindepth 1 -maxdepth 1 ! -name .osac-maas-demo -print -quit)" ]]; then
    rm -f -- "$DEMO_MARKER"
    rmdir -- "$DEMO_DIR" 2>/dev/null || echo "Leaving non-empty demo directory: $DEMO_DIR"
  else
    echo "Leaving non-empty owned demo directory: $DEMO_DIR"
  fi
}

case "${1:-}" in
  --setup-only)
    [[ $# -eq 1 ]] || fail "--setup-only takes no additional arguments"
    setup
    ;;
  --cleanup-only)
    [[ $# -eq 1 ]] || fail "--cleanup-only takes no additional arguments"
    cleanup
    ;;
  "")
    [[ -f "$ENV_FILE" ]] || fail "run --setup-only first; no environment file at $ENV_FILE"
    cd "$OSAC_ROOT"
    uv run --frozen pytest -n 0 -x --confcutdir=tests/e2e/maas tests/e2e/maas/
    ;;
  *)
    fail "usage: $0 [--setup-only|--cleanup-only]"
    ;;
esac
