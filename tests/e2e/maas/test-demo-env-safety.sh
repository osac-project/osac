#!/usr/bin/env bash
set -euo pipefail

source_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/maas-demo-env-test.XXXXXX")"
trap 'rm -rf -- "$TEST_ROOT"' EXIT

# Run the real entry points with a private lock and the same Kind template.
SCRIPT_DIR="$TEST_ROOT/repo/tests/e2e/maas"
mkdir -p "$SCRIPT_DIR"
ln -s "$source_dir/demo.sh" "$source_dir/run-kind.sh" "$SCRIPT_DIR/"
ln -s "$source_dir/../../../osac-installer" "$TEST_ROOT/repo/osac-installer"
lock_dir="$TEST_ROOT/demo.lock"
printf 'source %q\nmaas_demo_lock_dir=%q\n' "$source_dir/demo-env.sh" "$lock_dir" >"$SCRIPT_DIR/demo-env.sh"

export XDG_RUNTIME_DIR="$TEST_ROOT/runtime"
mkdir -m 700 -- "$XDG_RUNTIME_DIR"
DEMO_DIR="${TEST_ROOT}/osac-6488-maas-demo"
mkdir -m 700 "$DEMO_DIR"
SENTINEL="${TEST_ROOT}/env-was-executed"
printf 'touch %q\n' "$SENTINEL" >"${DEMO_DIR}/demo.env"
chmod 600 "${DEMO_DIR}/demo.env"

mkdir -p "${TEST_ROOT}/tools"
printf '#!/usr/bin/env bash\nexit 97\n' >"${TEST_ROOT}/tools/kind"
chmod 700 "${TEST_ROOT}/tools/kind"
OSAC_MAAS_DEMO_DIR="$DEMO_DIR" bash "${SCRIPT_DIR}/demo.sh" --help >"$TEST_ROOT/help"
grep -Fq 'Usage:' "$TEST_ROOT/help"
[[ ! -e "$SENTINEL" ]]
for script_args in "demo.sh status" "run-kind.sh --cleanup-only"; do
  read -r script arg <<<"$script_args"
  if PATH="${TEST_ROOT}/tools:$PATH" OSAC_MAAS_DEMO_DIR="$DEMO_DIR" bash "${SCRIPT_DIR}/${script}" "$arg" >"$TEST_ROOT/error" 2>&1; then
    echo "expected ${script} to reject an unmarked demo environment" >&2
    exit 1
  fi
  grep -Fq "private ownership marker" "$TEST_ROOT/error"
  if [[ -e "$SENTINEL" ]]; then
    echo "${script} executed an untrusted demo environment file" >&2
    exit 1
  fi
done

SAFE_DEMO_DIR="${TEST_ROOT}/safe/osac-6488-maas-demo"
mkdir -p -m 755 "$SAFE_DEMO_DIR"
: >"${SAFE_DEMO_DIR}/.osac-maas-demo"
printf 'export MAAS_DEMO_ENV_TEST=loaded\n' >"${SAFE_DEMO_DIR}/demo.env"
chmod 600 "${SAFE_DEMO_DIR}/.osac-maas-demo" "${SAFE_DEMO_DIR}/demo.env"
bash -c '
  source "$1/demo-env.sh"
  maas_demo_load_env "$2" "$2/demo.env" "$2/.osac-maas-demo"
  [[ "${MAAS_DEMO_ENV_TEST:-}" == loaded ]]
' bash "$SCRIPT_DIR" "$SAFE_DEMO_DIR"

chmod 777 "$TEST_ROOT/safe"
if OSAC_MAAS_DEMO_DIR="$SAFE_DEMO_DIR" bash "$SCRIPT_DIR/demo.sh" status >"$TEST_ROOT/error" 2>&1; then
  echo "demo accepted a replaceable directory" >&2
  exit 1
fi
grep -Fq "untrusted demo parent" "$TEST_ROOT/error"
chmod 700 "$TEST_ROOT/safe"

ln -s "$SAFE_DEMO_DIR" "$TEST_ROOT/demo-link"
if OSAC_MAAS_DEMO_DIR="$TEST_ROOT/demo-link/" bash "$SCRIPT_DIR/demo.sh" status >"$TEST_ROOT/error" 2>&1; then
  exit 1
fi
grep -Fq "untrusted directory" "$TEST_ROOT/error"

# Setup and cleanup of one directory cannot overlap, even before a cluster is created.
mkdir -m 700 -- "$lock_dir" 2>/dev/null || [[ -d "$lock_dir" ]]
[[ ! -L "$lock_dir" && -O "$lock_dir" && "$(stat -c '%a' -- "$lock_dir")" == 700 ]]
(
  flock -x -w 30 9 || { echo "could not acquire demo lock" >&2; exit 1; }
  unset XDG_RUNTIME_DIR
  for mode in --setup-only --cleanup-only; do
    if PATH="$TEST_ROOT/tools:$PATH" OSAC_MAAS_DEMO_DIR="$SAFE_DEMO_DIR" bash "$SCRIPT_DIR/run-kind.sh" "$mode" >"$TEST_ROOT/error" 2>&1; then
      exit 1
    fi
    grep -Fq "already running" "$TEST_ROOT/error"
  done
  for script in run-kind.sh demo.sh; do
    args=()
    [[ "$script" != demo.sh ]] || args+=(status)
    if PATH="$TEST_ROOT/tools:$PATH" OSAC_MAAS_DEMO_DIR="$SAFE_DEMO_DIR" bash "$SCRIPT_DIR/$script" "${args[@]}" >"$TEST_ROOT/error" 2>&1; then
      exit 1
    fi
    grep -Fq "already running" "$TEST_ROOT/error"
  done
) 9<"$lock_dir"

# Readers may coexist with status, but a demo mutation needs exclusive access.
(
  flock -s -w 30 9 || exit 1
  for mutation in add-hub manual-add-spoke add-managedcluster update-managedcluster; do
    if OSAC_MAAS_DEMO_DIR="$SAFE_DEMO_DIR" bash "$SCRIPT_DIR/demo.sh" "$mutation" >"$TEST_ROOT/error" 2>&1; then
      exit 1
    fi
    grep -Fq "already running" "$TEST_ROOT/error"
  done
) 9<"$lock_dir"

# A same-name ManagedCluster in a reused hub must never be adopted by the demo.
(
  export PATH="$TEST_ROOT/tools:$PATH" OSAC_MAAS_DEMO_DIR="$SAFE_DEMO_DIR"
  export OSAC_CONFIG="$TEST_ROOT/config" OSAC_CLI_PATH="$TEST_ROOT/tools/osac"
  export KUBECONFIG=unused MAAS_HOST_KUBECONFIG=unused MAAS_OPERATOR_KUBECONFIG=unused
  export OSAC_FULFILLMENT_PRIVATE_ADDRESS=unused OSAC_NAMESPACE=osac
  mkdir -p "$OSAC_CONFIG"
  echo '{}' >"$OSAC_CONFIG/config.json"
  printf '%s\n' '#!/usr/bin/env bash' 'echo "[{\"id\":\"hub\",\"metadata\":{\"name\":\"maas-demo-hub\"},\"spec\":{\"cluster_types\":[\"CLUSTER_TYPE_MAAS_HUB\"]}}]"' >"$OSAC_CLI_PATH"
  export DEMO_WRITES="$TEST_ROOT/managedcluster-writes"
  cat >"$TEST_ROOT/tools/kubectl" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *" get managedcluster "*" -o name") echo managedcluster/demo-inference-two ;;
  *" get managedcluster "*" -o json") echo '{"metadata":{"resourceVersion":"1"}}' ;;
  *) echo "$*" >>"$DEMO_WRITES"; exit 1 ;;
esac
EOF
  chmod 700 "$OSAC_CLI_PATH" "$TEST_ROOT/tools/kubectl"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$TEST_ROOT/tools/grpcurl"
  chmod 700 "$TEST_ROOT/tools/grpcurl"
  if bash "$SCRIPT_DIR/run-kind.sh" >"$TEST_ROOT/error" 2>&1; then
    echo "E2E accepted a deployment with an existing MaaS Hub" >&2
    exit 1
  fi
  grep -Fq "needs a clean deployment" "$TEST_ROOT/error"
  rm -- "$TEST_ROOT/tools/grpcurl"
  if bash "$SCRIPT_DIR/demo.sh" add-managedcluster >"$TEST_ROOT/error" 2>&1; then
    echo "demo accepted an unowned ManagedCluster" >&2
    exit 1
  fi
  grep -Fq "Could not verify demo ownership" "$TEST_ROOT/error"
  [[ ! -e "$DEMO_WRITES" ]]
  # A ready spoke with the same ACM name on a different hub cannot authorize the demo update.
  cat >"$OSAC_CLI_PATH" <<'EOF'
#!/usr/bin/env bash
cat <<'JSON'
[
  {"id":"hub","metadata":{"name":"maas-demo-hub"},"spec":{"cluster_types":["CLUSTER_TYPE_MAAS_HUB"]}},
  {"id":"other-spoke","spec":{"maas_spoke_config":{"managed_cluster_name":"demo-inference-two","maas_hub":{"id":"other"}}}}
]
JSON
EOF
  if bash "$SCRIPT_DIR/demo.sh" update-managedcluster >"$TEST_ROOT/error" 2>&1; then
    echo "demo accepted a spoke from a different MaaS Hub" >&2
    exit 1
  fi
  grep -Fq "Run 'add-managedcluster'" "$TEST_ROOT/error"
  [[ ! -e "$DEMO_WRITES" ]]
  rm -- "$TEST_ROOT/tools/kubectl"
)

# Partial setup has a marker but no demo.env. Stub Kind so cleanup only acts
# on this temporary filesystem fixture.
rm -- "${SAFE_DEMO_DIR}/demo.env"
mkdir -p "${TEST_ROOT}/tools"
printf '#!/usr/bin/env bash\n[[ "$*" == "get clusters" ]]\n' >"${TEST_ROOT}/tools/kind"
chmod 700 "${TEST_ROOT}/tools/kind"
partial_cleanup() {
  PATH="${TEST_ROOT}/tools:$PATH" OSAC_MAAS_DEMO_DIR="$SAFE_DEMO_DIR" \
    bash "${SCRIPT_DIR}/run-kind.sh" --cleanup-only
}
chmod 644 "${SAFE_DEMO_DIR}/.osac-maas-demo"
if partial_cleanup >/dev/null 2>&1; then
  echo "partial cleanup accepted a non-private marker" >&2
  exit 1
fi
chmod 600 "${SAFE_DEMO_DIR}/.osac-maas-demo"
for subdir in bin cli-config; do
  ln -s "${TEST_ROOT}/tools" "${SAFE_DEMO_DIR}/$subdir"
  if partial_cleanup >/dev/null 2>&1; then
    echo "partial cleanup accepted a symlinked $subdir" >&2
    exit 1
  fi
  rm -- "${SAFE_DEMO_DIR}/$subdir"
done
touch "$SAFE_DEMO_DIR/.demo.env.abcdefgh"
partial_cleanup
[[ ! -e "$SAFE_DEMO_DIR" ]]
partial_cleanup
# Fail after creating two custom clusters. Cleanup in a new shell must use
# those names and the absolute paths derived from the relative demo directory.
(
  cd "$TEST_ROOT/safe"
  export OSAC_MAAS_DEMO_DIR=./osac-6488-maas-demo
  export PATH="$TEST_ROOT/tools:$PATH" KIND_CALLS="$TEST_ROOT/kind.log"
  export KIND_CLUSTERS="$TEST_ROOT/clusters"
  echo existing-dev >"$KIND_CLUSTERS"
  cat >"$TEST_ROOT/tools/kind" <<'EOF'
#!/usr/bin/env bash
set -eu
echo "$*" >>"$KIND_CALLS"
case "$1 $2" in
  "get clusters") cat "$KIND_CLUSTERS" ;;
  "create cluster")
    echo "$4" >>"$KIND_CLUSTERS"
    sed -n 's/^      - hostPath: "\(.*\)"$/\1/p' "$6" >"$KIND_CLUSTERS.$4.owner"
    [[ "$4" != fail-osac ]] ;;
  "delete cluster")
    [[ "$4" != "${FAIL_DELETE:-}" ]] || exit 1
    sed -i "/^$4$/d" "$KIND_CLUSTERS" ;;
  "export kubeconfig") touch "${!#}" ;;
esac
EOF
  printf '#!/usr/bin/env bash\nexit 23\n' >"$TEST_ROOT/tools/make"
  chmod 700 "$TEST_ROOT/tools/make"
  # Setup checks the toolchain before starting. This path only invokes Kind and make.
  cat >"$TEST_ROOT/tools/podman" <<'EOF'
#!/usr/bin/env bash
set -eu
case "$1" in
  port) echo 127.0.0.1:8443 ;;
  inspect)
    node="${!#}"
    file="$KIND_CLUSTERS.${node%-control-plane}.owner"
    if [[ -f "$file" ]]; then cat "$file"; fi ;;
  *) exit 23 ;;
esac
EOF
  chmod 700 "$TEST_ROOT/tools/podman"
  for tool in kubectl oc go helm uv; do
    ln -s "$TEST_ROOT/tools/make" "$TEST_ROOT/tools/$tool"
  done
  OSAC_CLUSTER_NAME=custom-osac MAAS_CLUSTER_NAME=custom-acm \
    bash "$SCRIPT_DIR/run-kind.sh" --setup-only && exit 1
  [[ ! -e "$OSAC_MAAS_DEMO_DIR/demo.env" ]]
  grep -Fxq "export kubeconfig --name custom-osac --kubeconfig $SAFE_DEMO_DIR/osac-host.kubeconfig" "$KIND_CALLS"
  unset OSAC_CLUSTER_NAME MAAS_CLUSTER_NAME
  install -m 600 /dev/null "$SAFE_DEMO_DIR/demo.env"
  if FAIL_DELETE=custom-acm bash "$SCRIPT_DIR/run-kind.sh" --cleanup-only; then
    echo "cleanup unexpectedly succeeded after a Kind deletion error" >&2
    exit 1
  fi
  [[ ! -e "$SAFE_DEMO_DIR/demo.env" && -e "$SAFE_DEMO_DIR/.osac-maas-demo" ]]
  bash "$SCRIPT_DIR/run-kind.sh" --cleanup-only
  grep -Fxq "delete cluster --name custom-osac --kubeconfig $SAFE_DEMO_DIR/osac-host.kubeconfig" "$KIND_CALLS"
  grep -Fxq "delete cluster --name custom-acm --kubeconfig $SAFE_DEMO_DIR/maas-host.kubeconfig" "$KIND_CALLS"
  [[ "$(kind get clusters)" == existing-dev ]]
  [[ ! -e "$SAFE_DEMO_DIR" ]]

  OSAC_CLUSTER_NAME=replaced-osac MAAS_CLUSTER_NAME=existing-dev \
    bash "$SCRIPT_DIR/run-kind.sh" --setup-only && exit 1
  # A new instance has the same name but none of the old node's mounts.
  rm -- "$KIND_CLUSTERS.replaced-osac.owner"
  bash "$SCRIPT_DIR/run-kind.sh" --cleanup-only
  grep -Fxq replaced-osac "$KIND_CLUSTERS"
  sed -i '/^replaced-osac$/d' "$KIND_CLUSTERS"

  : >"$KIND_CALLS"
  OSAC_CLUSTER_NAME=fail-osac MAAS_CLUSTER_NAME=existing-dev \
    bash "$SCRIPT_DIR/run-kind.sh" --setup-only && exit 1
  bash "$SCRIPT_DIR/run-kind.sh" --cleanup-only
  grep -Fxq "delete cluster --name fail-osac --kubeconfig $SAFE_DEMO_DIR/osac-host.kubeconfig" "$KIND_CALLS"
  [[ "$(kind get clusters)" == existing-dev ]]
  if grep -Fq 'delete cluster --name existing-dev ' "$KIND_CALLS"; then
    echo "cleanup deleted a pre-existing cluster" >&2
    exit 1
  fi
  [[ ! -e "$SAFE_DEMO_DIR" ]]
)
echo "Demo environment safety checks passed."
