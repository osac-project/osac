#!/usr/bin/env bash

set -Eeuo pipefail

module_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
repo_root="$(cd -- "$module_dir/../../.." && pwd)"
script_path="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/$(basename -- "${BASH_SOURCE[0]}")"
manifest="$module_dir/networking-profiles.json"
default_kind_config="$repo_root/osac-installer/kind-config-dev-caas.yaml"
profile="${1:-}"
password_file=""
agentless_workspace=""
agentless_kind_config=""
agentless_env_dir=""

fail() {
	printf 'ERROR: %s\n' "$*" >&2
	exit 2
}

cleanup_agentless_fixture() {
	if [[ -n "$agentless_workspace" && -d "$agentless_workspace" ]]; then
		python3 "$repo_root/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" \
			--cleanup-workspace "$agentless_workspace" ||
			printf 'ERROR: failed to clean up AgentlessNet fixture %s\n' "$agentless_workspace" >&2
	fi
	if [[ -n "$agentless_kind_config" ]]; then
		rm -f -- "$agentless_kind_config"
	fi
	if [[ -n "$agentless_env_dir" ]]; then
		rm -rf -- "$agentless_env_dir"
	fi
}

run_deployed_profile() {
	shift
	local -a make_args=("$@")
	if [[ -n "${NETRIS_PASSWORD:-}" ]]; then
		password_file="$(mktemp)"
		chmod 600 "$password_file"
		printf '%s' "$NETRIS_PASSWORD" >"$password_file"
		unset NETRIS_PASSWORD
		make_args+=("NETRIS_PASSWORD_FILE=$password_file")
	fi
	trap 'if [[ -n "$password_file" ]]; then rm -f -- "$password_file"; fi' EXIT

	make -C "$module_dir" _deploy "${make_args[@]}"
	make -C "$module_dir" fixtures "${make_args[@]}"
}

write_agentless_kind_config() {
	local host_root="$1"
	local node_path="$2"
	agentless_kind_config="$(mktemp)"
	cat >"$agentless_kind_config" <<EOF
# Disposable local CaaS integration environment with an AgentlessNet fixture mount.
apiVersion: kind.x-k8s.io/v1alpha4
kind: Cluster
nodes:
  - role: control-plane
    image: kindest/node:v1.32.2
    extraPortMappings:
      - containerPort: 30443
        hostPort: 8443
        listenAddress: "127.0.0.1"
      - containerPort: 30080
        hostPort: 8080
        listenAddress: "127.0.0.1"
    extraMounts:
      - hostPath: ${host_root}
        containerPath: ${node_path}
    kubeadmConfigPatches:
      - |
        kind: ClusterConfiguration
        apiServer:
          extraArgs:
            service-account-issuer: https://kubernetes.default.svc
            service-account-signing-key-file: /etc/kubernetes/pki/sa.key
      - |
        kind: KubeletConfiguration
        containerLogMaxSize: "64Mi"
        containerLogMaxFiles: 20
EOF
}

prepare_agentless_fixture_env() {
	local fixture_name="$1"
	local host_root node_path job_workspace prepared
	local -n _make_args=$2

	[[ -f "$repo_root/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" ]] ||
		fail "profile requires the unmerged OSAC-6195 AgentlessNet AWX fixture (PR #2611)"

	host_root="$(mktemp -d "${TMPDIR:-/tmp}/osac-7925-agentless.XXXXXX")"
	node_path="/osac-agentless-fixture"
	job_workspace="/runner/artifacts/osac-awx-runs"
	write_agentless_kind_config "$host_root" "$node_path"

	# AWX syncs the monorepo root; AgentlessNet fixtures live under osac-aap/.
	prepared="$(
		python3 "$repo_root/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" \
			--workspace "$host_root" \
			--job-workspace "$job_workspace" \
			--project-root-in-job /runner/project/osac-aap \
			--tenant "osac-7925-${fixture_name}" \
			--fixture-name "$fixture_name"
	)"
	agentless_workspace="$(jq -er '.workspace' <<<"$prepared")"
	agentless_env_dir="$(mktemp -d "${TMPDIR:-/tmp}/osac-7925-agentless-env.XXXXXX")"

	# Export selected fixture settings into Helm values for network-fulfillment-ig.
	local key value file_path
	while IFS= read -r key; do
		value="$(jq -er --arg key "$key" '.job_environment[$key] // empty' <<<"$prepared")"
		[[ -n "$value" ]] || continue
		file_path="$agentless_env_dir/$key"
		printf '%s' "$value" >"$file_path"
		chmod 600 "$file_path"
	done < <(
		jq -r '.job_environment | keys[]' <<<"$prepared" | grep -E '^(AGENTLESS_NET_|OSAC_AGENTLESS_|ANSIBLE_SSH_EXECUTABLE|PYTHONPATH)$'
	)

	_make_args+=(
		"KIND_CONFIG=$agentless_kind_config"
		"AGENTLESS_ENV_DIR=$agentless_env_dir"
		"AGENTLESS_FIXTURE_NODE_PATH=$node_path"
		"AGENTLESS_FAKE_WORKSPACE=$agentless_workspace"
	)
	export AGENTLESS_FAKE_WORKSPACE="$agentless_workspace"
}

if [[ "$profile" == "__run-deployed" ]]; then
	run_deployed_profile "$@"
	exit 0
fi

[[ -n "$profile" ]] || fail "usage: make -C tests/integration/caas profile PROFILE=<name>"
command -v jq >/dev/null || fail "jq is required to read the checked-in profile matrix"
command -v kind >/dev/null || fail "kind is required to create an isolated profile cluster"
[[ -f "$manifest" ]] || fail "profile matrix is missing: $manifest"
[[ -f "$default_kind_config" ]] || fail "default Kind config is missing: $default_kind_config"

profile_json="$(jq -ce --arg name "$profile" '.profiles[] | select(.name == $name)' "$manifest")" ||
	fail "unknown profile '$profile'; see $manifest"

status="$(jq -r '.status' <<<"$profile_json")"
case "$status" in
	runnable) ;;
	runnable-after-6194)
		[[ -f "$repo_root/osac-aap/tests/integration/fixtures/netris/kind_fixture.py" ]] ||
			fail "$profile requires the unmerged OSAC-6194 Netris fixture (PR #2612)"
		;;
	runnable-after-6195)
		[[ -f "$repo_root/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" ]] ||
			fail "$profile requires the unmerged OSAC-6195 AgentlessNet AWX fixture (PR #2611)"
		;;
	contract-rejected)
		fail "$profile is expected to be rejected by the documented manager contract; it is not a runnable profile"
		;;
	unqualified)
		fail "$profile has no support/rejection evidence and must not be run as a supported profile"
		;;
	*) fail "profile '$profile' has unsupported status '$status'" ;;
esac

overlay="$(jq -er '.overlay' <<<"$profile_json")" || fail "profile '$profile' has no values overlay"
overlay_path="$module_dir/$overlay"
[[ -f "$overlay_path" ]] || fail "profile overlay is missing: $overlay_path"

networking_enabled="$(jq -r '.networkingEnabled' <<<"$profile_json")"
services="$(jq -r '.services | join(",")' <<<"$profile_json")"
fabric_manager="$(jq -r '.fabricManager' <<<"$profile_json")"
k8s_manager="$(jq -r '.k8sManager' <<<"$profile_json")"
fixture="$(jq -r '.fixture' <<<"$profile_json")"

profile_key="${profile//[^a-z0-9]/-}"
run_id="$(python3 -c 'import uuid; print(uuid.uuid4().hex[:8])')"
cluster_name="osac-7925-${profile_key:0:28}-${run_id}"
(( ${#cluster_name} <= 63 )) || fail "generated Kind cluster name is too long"
export KIND_CLUSTER_NAME="$cluster_name"
export KUBECONFIG="${HOME}/.kube/${cluster_name}-kind.kubeconfig"
mkdir -p -- "$(dirname -- "$KUBECONFIG")"
[[ ! -e "$KUBECONFIG" ]] || fail "refusing to overwrite existing kubeconfig $KUBECONFIG"

clusters="$(kind get clusters)" || fail "unable to inspect existing Kind clusters"
if grep -Fqx -- "$cluster_name" <<<"$clusters"; then
	fail "refusing to reuse existing Kind cluster '$cluster_name'"
fi

cleanup_cluster() {
	local result=$?
	trap - EXIT INT TERM
	cleanup_agentless_fixture
	if kind get clusters 2>/dev/null | grep -Fqx -- "$cluster_name"; then
		if ! kind delete cluster --name "$cluster_name"; then
			printf 'ERROR: failed to remove profile-created Kind cluster %s\n' "$cluster_name" >&2
			result=1
		fi
	fi
	rm -f -- "$KUBECONFIG"
	exit "$result"
}
trap cleanup_cluster EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

make_args=(
	"KIND_CLUSTER_NAME=$cluster_name"
	"KUBECONFIG=$KUBECONFIG"
	"NETWORK_PROFILE_VALUES=$overlay_path"
	"NETWORK_PROFILE_NAME=$profile"
	"NETWORK_PROFILE_SERVICES=$services"
	"EXPECTED_FABRIC_MANAGER=$fabric_manager"
	"EXPECTED_K8S_MANAGER=$k8s_manager"
	"NETWORKING_ENABLED=$networking_enabled"
)

printf 'Running networking profile %s in fresh Kind cluster %s\n' "$profile" "$cluster_name"
printf 'Services: %s; Fabric Manager: %s; Kubernetes Manager: %s\n' \
	"$services" "$fabric_manager" "${k8s_manager:-none}"

if [[ "$fixture" == "agentless-net" ]]; then
	prepare_agentless_fixture_env "job-${run_id}" make_args
fi

make -C "$module_dir" _prepare-platform _ee-image-build "${make_args[@]}"
make -C "$module_dir" _ee-image-load "${make_args[@]}"

if [[ "$fixture" == "netris" || "$fixture" == "netris-and-ovn" ]]; then
	python3 "$repo_root/osac-aap/tests/integration/fixtures/netris/kind_fixture.py" run \
		--kubeconfig "$KUBECONFIG" \
		--namespace osac \
		--image localhost/osac-aap:it \
		--pull-policy Never \
		-- bash "$script_path" __run-deployed "${make_args[@]}"
else
	bash "$script_path" __run-deployed "${make_args[@]}"
fi
