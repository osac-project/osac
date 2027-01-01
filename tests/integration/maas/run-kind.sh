#!/usr/bin/env bash
set -euo pipefail
umask 077

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
OSAC_ROOT="$(cd -- "${SCRIPT_DIR}/../../.." && pwd)"
source "${SCRIPT_DIR}/demo-env.sh"
OSAC_CLUSTER_NAME="${OSAC_CLUSTER_NAME:-osac-maas-demo}"
MAAS_CLUSTER_NAME="${MAAS_CLUSTER_NAME:-aigrid-maas-demo}"
DEMO_DIR="${OSAC_MAAS_DEMO_DIR:-${TMPDIR:-/tmp}/osac-6488-maas-demo}"
DEMO_DIR="$(realpath -ms -- "$DEMO_DIR")"
ENV_FILE="${DEMO_DIR}/demo.env"
DEMO_MARKER="${DEMO_DIR}/.osac-maas-demo"
case "${1:-}" in
  --setup-only|--cleanup-only|"") maas_demo_lock -x ;;
esac
maas_demo_load_env "$DEMO_DIR" "$ENV_FILE" "$DEMO_MARKER" || exit 1
# The marker stores the two requested names followed by the clusters this
# setup attempted to create. Reused clusters stay outside cleanup ownership.
owned_clusters=()
if [[ -s "$DEMO_MARKER" ]]; then
  maas_demo_validate_owner "$DEMO_DIR" "$DEMO_MARKER" || exit 1
  mapfile -t cluster_names <"$DEMO_MARKER"
  if (( ${#cluster_names[@]} < 2 || ${#cluster_names[@]} > 4 )) || [[ -z "${cluster_names[0]}" || -z "${cluster_names[1]}" ]]; then
    echo "Error: invalid cluster names in $DEMO_MARKER" >&2
    exit 1
  fi
  OSAC_CLUSTER_NAME="${cluster_names[0]}"
  MAAS_CLUSTER_NAME="${cluster_names[1]}"
  owned_clusters=("${cluster_names[@]:2}")
  for name in "${owned_clusters[@]}"; do
    if [[ "$name" != "$OSAC_CLUSTER_NAME" && "$name" != "$MAAS_CLUSTER_NAME" ]]; then
      echo "Error: unexpected cleanup target in $DEMO_MARKER" >&2
      exit 1
    fi
  done
fi
OSAC_HOST_KUBECONFIG="${DEMO_DIR}/osac-host.kubeconfig"
MAAS_HOST_KUBECONFIG="${DEMO_DIR}/maas-host.kubeconfig"
OSAC_HUB_KUBECONFIG="${DEMO_DIR}/osac-hub-internal.kubeconfig"
MAAS_OPERATOR_KUBECONFIG="${DEMO_DIR}/maas-hub-internal.kubeconfig"
FULFILLMENT_IMAGE="localhost/osac-fulfillment-service:maas-demo"
OPERATOR_IMAGE="localhost/osac-operator:maas-demo"
NOTIFICATIONS_IMAGE="localhost/osac-notifications:maas-demo"

export KIND_EXPERIMENTAL_PROVIDER=podman

fail() {
  echo "Error: $*" >&2
  exit 1
}

validate_demo_dir() {
  [[ "$(basename -- "$DEMO_DIR")" == "osac-6488-maas-demo" ]] ||
    fail "demo directory must be named osac-6488-maas-demo: $DEMO_DIR"
  [[ ! -L "$DEMO_DIR" ]] || fail "refusing to use a symlink as the demo directory: $DEMO_DIR"
  local subdir
  for subdir in bin cli-config; do
    [[ ! -L "$DEMO_DIR/$subdir" ]] || fail "refusing to use a symlink as a demo subdirectory: $subdir"
  done
}

require_command() {
  command -v "$1" >/dev/null 2>&1 || fail "required command not found: $1"
}

cluster_exists() {
  local clusters
  clusters="$(kind get clusters)" || fail "could not list Kind clusters"
  grep -Fxq -- "$1" <<<"$clusters"
}

export_kubeconfig() {
  local name="$1" output="$2"
  mkdir -p "$(dirname -- "$output")"
  kind export kubeconfig --name "$name" --kubeconfig "$output"
  chmod 600 "$output"
}

# The read-only marker mount identifies each owned node, including nodes
# created by a setup that stopped before Kind exported a kubeconfig.
cluster_owner() {
  podman inspect --type container --format \
    '{{range .Mounts}}{{if eq .Destination "/run/osac-maas-demo-owner"}}{{.Source}}{{end}}{{end}}' "$1-control-plane"
}

create_cluster() {
  local name="$1" kubeconfig="$2" config="$3"
  local owner
  if cluster_exists "$name"; then
    owner="$(cluster_owner "$name")"
    [[ -z "$owner" || "$owner" == "$DEMO_MARKER" ]] || fail "Kind cluster '$name' belongs to a different demo directory"
    echo "Using existing Kind cluster '$name'."
  else
    # Persist ownership before Kind can leave a partially created node.
    if ! printf '%s\n' "${owned_clusters[@]}" | grep -Fx -- "$name" >/dev/null; then
      printf '%s\n' "$name" >>"$DEMO_MARKER"
      owned_clusters+=("$name")
    fi
    echo "Creating Podman-backed Kind cluster '$name'."
    local owned_config="${DEMO_DIR}/owned-kind-config.yaml"
    cp -- "$config" "$owned_config"
    # Both templates define a single control-plane node.
    {
      printf '\n    extraMounts:\n      - hostPath: '
      jq -Rn --arg marker "$DEMO_MARKER" '$marker'
      printf '        containerPath: /run/osac-maas-demo-owner\n        readOnly: true\n'
    } >>"$owned_config"
    local -a kind_args=(create cluster --name "$name" --config "$owned_config" --kubeconfig "$kubeconfig" --wait 120s)
    if [[ -n "${KIND_NODE_IMAGE:-}" ]]; then
      kind_args+=(--image "${KIND_NODE_IMAGE}")
    fi
    kind "${kind_args[@]}"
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
  local api_port="$1" temporary
  temporary="$(mktemp --tmpdir="$DEMO_DIR" .demo.env.XXXXXXXX)"
  printf 'export %s=%q\n' \
    OSAC_MAAS_DEMO_DIR "$DEMO_DIR" \
    OSAC_CLUSTER_NAME "$OSAC_CLUSTER_NAME" \
    MAAS_CLUSTER_NAME "$MAAS_CLUSTER_NAME" \
    KUBECONFIG "$OSAC_HOST_KUBECONFIG" \
    OSAC_NAMESPACE "osac" \
    OSAC_CLI_PATH "${DEMO_DIR}/bin/osac" \
    OSAC_CONFIG "${DEMO_DIR}/cli-config" \
    OSAC_FULFILLMENT_ADDRESS "fulfillment-api.osac.localhost:$api_port" \
    OSAC_FULFILLMENT_PRIVATE_ADDRESS "fulfillment-internal-api.osac.localhost:$api_port" \
    OSAC_HUB_KUBECONFIG "$OSAC_HUB_KUBECONFIG" \
    MAAS_HOST_KUBECONFIG "$MAAS_HOST_KUBECONFIG" \
    MAAS_OPERATOR_KUBECONFIG "$MAAS_OPERATOR_KUBECONFIG" >"$temporary"
  mv -fT -- "$temporary" "$ENV_FILE"
}

load_image() (
  local archive
  archive="$(mktemp -- "$DEMO_DIR/image.XXXXXXXX.tar")"
  trap 'rm -f -- "$archive"' EXIT
  podman save --output "$archive" "$1"
  kind load image-archive --name "$OSAC_CLUSTER_NAME" "$archive"
)

setup() {
  validate_demo_dir
  [[ "$OSAC_CLUSTER_NAME" != "$MAAS_CLUSTER_NAME" ]] || fail "OSAC and MaaS need distinct Kind cluster names"
  maas_demo_validate_parent "$DEMO_DIR"
  mkdir -p -- "$(dirname -- "$DEMO_DIR")"
  maas_demo_validate_parent "$DEMO_DIR"
  for command in kind podman kubectl oc jq go make helm uv; do
    require_command "$command"
  done
  if [[ -e "$DEMO_MARKER" || -L "$DEMO_MARKER" ]]; then
    maas_demo_validate_owner "$DEMO_DIR" "$DEMO_MARKER" || exit 1
  elif [[ -e "$DEMO_DIR" || -L "$DEMO_DIR" ]]; then
    [[ -d "$DEMO_DIR" && ! -L "$DEMO_DIR" && -O "$DEMO_DIR" ]] || fail "untrusted existing demo directory: $DEMO_DIR"
    local dir_mode
    dir_mode="$(stat -c '%a' -- "$DEMO_DIR")"
    (( (8#$dir_mode & 0022) == 0 )) || fail "demo directory is writable by other users: $DEMO_DIR"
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
  else
    mkdir -m 700 -- "$DEMO_DIR" || fail "could not exclusively create demo directory: $DEMO_DIR"
  fi
  chmod 700 "$DEMO_DIR"
  if [[ ! -s "$DEMO_MARKER" ]]; then
    printf '%s\n' "$OSAC_CLUSTER_NAME" "$MAAS_CLUSTER_NAME" >"$DEMO_MARKER"
  fi
  chmod 600 "$DEMO_MARKER"

  # A failed repeat setup must not advertise the previous deployment as ready.
  rm -f -- "$ENV_FILE"
  local osac_kind_config="${OSAC_ROOT}/osac-installer/kind-config.yaml"
  local maas_kind_config="${DEMO_DIR}/maas-kind-config.yaml"
  cat >"$maas_kind_config" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
# Do not inherit the host's search domain, as in osac-installer/kind-config.yaml.
networking:
  dnsSearch: []
nodes:
  - role: control-plane
EOF

  create_cluster "$OSAC_CLUSTER_NAME" "$OSAC_HOST_KUBECONFIG" "$osac_kind_config"
  local binding api_port
  binding="$(podman port "${OSAC_CLUSTER_NAME}-control-plane" 30443/tcp)" ||
    fail "the OSAC Kind cluster must publish TCP port 30443; use osac-installer/kind-config.yaml"
  # Podman may list IPv4 and IPv6 mappings on separate lines.
  binding="${binding%%$'\n'*}"
  api_port="${binding##*:}"
  [[ "$api_port" =~ ^[0-9]+$ ]] || fail "the OSAC Kind cluster has no published port for 30443/tcp"
  create_cluster "$MAAS_CLUSTER_NAME" "$MAAS_HOST_KUBECONFIG" "$maas_kind_config"

  make -C "${OSAC_ROOT}/fulfillment-service" image-build \
    IMG="$FULFILLMENT_IMAGE" CONTAINER_TOOL=podman
  make -C "${OSAC_ROOT}/osac-operator" image-build \
    IMG="$OPERATOR_IMAGE" CONTAINER_TOOL=podman
  # No released osac-notifications image exists yet, so the demo build makes
  # its own from the repo root, the same context its Containerfile requires.
  podman build -t "$NOTIFICATIONS_IMAGE" \
    -f "${OSAC_ROOT}/osac-notifications/Containerfile" "${OSAC_ROOT}"
  load_image "$FULFILLMENT_IMAGE"
  load_image "$OPERATOR_IMAGE"
  load_image "$NOTIFICATIONS_IMAGE"

  mkdir -p "${DEMO_DIR}/bin"
  (cd "${OSAC_ROOT}/fulfillment-service" && go build -o "${DEMO_DIR}/bin/osac" ./cmd/osac)

  # Exercise WorkloadCluster import with the dev profile's MaaS service discovery disabled.
  local extra_helm_args
  extra_helm_args="--set service.externalHostname=fulfillment-api.osac.localhost \
--set service.internalHostname=fulfillment-internal-api.osac.localhost \
--set service.images.service.repository=localhost/osac-fulfillment-service \
--set service.images.service.tag=maas-demo \
--set service.images.service.pullPolicy=IfNotPresent \
--set operator.image.repository=localhost/osac-operator \
--set operator.image.tag=maas-demo \
--set operator.image.pullPolicy=IfNotPresent \
--set notifications.image.repository=localhost/osac-notifications \
--set notifications.image.tag=maas-demo \
--set notifications.image.pullPolicy=IfNotPresent"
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
  local crd
  crd="$(kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" --request-timeout=10s get \
    crd managedclusters.cluster.open-cluster-management.io --ignore-not-found -o json)"
  if [[ -z "$crd" ]]; then
    kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" create -f "${SCRIPT_DIR}/managedcluster-crd.yaml"
  elif ! jq -e 'any(.spec.versions[]; .name == "v1" and .served and (.subresources | has("status")))' <<<"$crd" >/dev/null; then
    fail "existing ManagedCluster CRD must serve v1 with its status subresource"
  fi

  kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" wait --for=condition=Established --timeout=60s \
    crd/managedclusters.cluster.open-cluster-management.io
  local deadline=$((SECONDS + 60))
  until kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" --request-timeout=3s get \
    --raw '/apis/cluster.open-cluster-management.io/v1/managedclusters?limit=1' >/dev/null; do
    ((SECONDS < deadline)) || fail "ManagedCluster API did not become ready"
    sleep 1
  done
  local cli="${DEMO_DIR}/bin/osac" token_script
  printf -v token_script 'kubectl --kubeconfig %q create token admin -n osac --duration=4h' "$OSAC_HOST_KUBECONFIG"
  deadline=$((SECONDS + 60))
  until timeout 8s "$cli" --config "${DEMO_DIR}/cli-config" login --private --insecure \
      --address "fulfillment-internal-api.osac.localhost:$api_port" --token-script "$token_script" >/dev/null &&
    timeout 8s "$cli" --config "${DEMO_DIR}/cli-config" get hubs --output json >/dev/null; do
    ((SECONDS < deadline)) || fail "the private Fulfillment API is unavailable on port $api_port"
    sleep 1
  done
  write_env_file "$api_port"
  echo
  echo "MaaS integration environment is ready. Run the integration test with:"
  printf '  OSAC_MAAS_DEMO_DIR=%q %q\n' "$DEMO_DIR" "${SCRIPT_DIR}/run-kind.sh"
}

cleanup() {
  validate_demo_dir
  [[ -e "$DEMO_DIR" ]] || return 0
  maas_demo_validate_owner "$DEMO_DIR" "$DEMO_MARKER" || exit 1
  rm -f -- "$ENV_FILE"
  local name owner kubeconfig
  for name in "${owned_clusters[@]}"; do
    if cluster_exists "$name"; then
      owner="$(cluster_owner "$name")"
      if [[ "$owner" == "$DEMO_MARKER" ]]; then
        kubeconfig="$OSAC_HOST_KUBECONFIG"
        if [[ "$name" == "$MAAS_CLUSTER_NAME" ]]; then kubeconfig="$MAAS_HOST_KUBECONFIG"; fi
        kind delete cluster --name "$name" --kubeconfig "$kubeconfig"
      else
        echo "Preserving Kind cluster '$name': its node has no ownership marker from this directory."
      fi
    fi
  done
  rm -f -- "${DEMO_DIR}"/.demo.env.???????? "${DEMO_DIR}/owned-kind-config.yaml" "${DEMO_DIR}/maas-kind-config.yaml" \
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
    require_command grpcurl
    if ! workload_clusters_json=$("$OSAC_CLI_PATH" --config "$OSAC_CONFIG" get workloadclusters \
      --filter '1 in this.spec.cluster_types || 2 in this.spec.cluster_types' -o json); then
      fail "could not list WorkloadClusters; check the OSAC CLI output and deployment"
    fi
    if ! jq -e '. == []' <<<"$workload_clusters_json" >/dev/null; then
      fail "MaaS integration needs a clean deployment. For a script-owned cluster, run --cleanup-only then --setup-only; a reused OSAC cluster is preserved, so use a fresh disposable cluster or remove its MaaS registrations before rerunning."
    fi
    cd "$OSAC_ROOT"
    uv run --frozen pytest -n 0 -x --confcutdir=tests/integration/maas tests/integration/maas/
    ;;
  *)
    fail "usage: $0 [--setup-only|--cleanup-only]"
    ;;
esac
