#!/usr/bin/env bash

set -Eeuo pipefail

module_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
repo_root="$(cd -- "$module_dir/../../.." && pwd)"
script_path="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/$(basename -- "${BASH_SOURCE[0]}")"
manifest="$module_dir/networking-profiles.json"
default_kind_config="$repo_root/osac-installer/kind-config-dev-caas.yaml"
kind_config_helper="$module_dir/scripts/kind_config_with_extra_mount.py"
profile="${1:-}"
# The installer registers the CaaS Hub in the OSAC release namespace.
hub_namespace="${NS:-osac}"
password_file=""
agentless_host_root=""
agentless_workspace=""
agentless_kind_config=""
agentless_env_dir=""
agentless_seed_file=""
agentless_cleanup_failed=0

fail() {
	printf 'ERROR: %s\n' "$*" >&2
	exit 2
}

cleanup_agentless_fixture() {
	if [[ -n "$agentless_seed_file" ]]; then
		rm -f -- "$agentless_seed_file"
	fi
	if [[ -n "$agentless_workspace" && -d "$agentless_workspace" ]]; then
		if ! python3 "$repo_root/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" \
			--cleanup-workspace "$agentless_workspace"; then
			printf 'ERROR: failed to clean up AgentlessNet fixture %s\n' "$agentless_workspace" >&2
			agentless_cleanup_failed=1
		fi
	fi
	if [[ -n "$agentless_kind_config" ]]; then
		rm -f -- "$agentless_kind_config"
	fi
	if [[ -n "$agentless_env_dir" ]]; then
		rm -rf -- "$agentless_env_dir"
	fi
}

capture_profile_diagnostics() {
	local result="$1"
	local profile_log_dir="${PROFILE_LOG_DIR:-}"
	local clusters
	(( result == 0 )) && return 0
	[[ -n "$profile_log_dir" ]] || return 0

	profile_log_dir="$profile_log_dir/$cluster_name"
	if ! mkdir -p -- "$profile_log_dir"; then
		printf 'WARNING: unable to create profile log directory %s; skipping failure diagnostics\n' \
			"$profile_log_dir" >&2
		return 0
	fi
	if ! clusters="$(kind get clusters 2>/dev/null)"; then
		printf 'WARNING: unable to inspect Kind clusters for failure diagnostics\n' >&2
		return 0
	fi
	if ! grep -Fqx -- "$cluster_name" <<<"$clusters"; then
		return 0
	fi

	kind export logs "$profile_log_dir/kind" --name "$cluster_name" || true
	kubectl --kubeconfig "$KUBECONFIG" get pods -A -o wide \
		>"$profile_log_dir/pods.txt" 2>&1 || true
	kubectl --kubeconfig "$KUBECONFIG" get events -A --sort-by=.lastTimestamp \
		>"$profile_log_dir/events.txt" 2>&1 || true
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
	# OSAC-7924 consumer suites; empty NETWORKING_CONSUMER_SUITES skips.
	if [[ -n "${NETWORKING_CONSUMER_SUITES:-}" ]]; then
		make_args+=("NETWORKING_CONSUMER_SUITES=$NETWORKING_CONSUMER_SUITES")
		make -C "$module_dir" consumer-suites "${make_args[@]}"
	fi
}

write_agentless_kind_config() {
	local host_root="$1"
	local node_path="$2"
	agentless_kind_config="$(mktemp)"
	python3 "$kind_config_helper" "$default_kind_config" "$host_root" "$node_path" "$agentless_kind_config"
}

prepare_agentless_fixture_env() {
	local fixture_name="$1"
	local host_root mount_root node_path job_workspace prepared
	local -n _make_args=$2

	[[ -f "$repo_root/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" ]] ||
		fail "AgentlessNet fixture helper is missing from this checkout"
	[[ -f "$kind_config_helper" ]] || fail "Kind config helper is missing: $kind_config_helper"

	agentless_host_root="$(mktemp -d "${TMPDIR:-/tmp}/osac-7925-agentless.XXXXXX")"
	host_root="$agentless_host_root"
	chmod 0700 "$host_root"
	mount_root="$host_root/worker-workspace"
	mkdir -- "$mount_root"
	chmod 0755 "$mount_root"
	node_path="/osac-agentless-fixture"
	job_workspace="/osac-agentless-fixture"

	# AWX syncs the monorepo root; AgentlessNet fixtures live under osac-aap/.
	prepared="$(
		python3 "$repo_root/osac-aap/tests/integration/common/agentless_net_awx_fixture.py" \
			--workspace "$mount_root" \
			--job-workspace "$job_workspace" \
			--project-root-in-job /runner/project/osac-aap \
			--tenant "osac-7925-${fixture_name}" \
			--fixture-name "$fixture_name"
	)"
	agentless_workspace="$(jq -er '.workspace' <<<"$prepared")"
	write_agentless_kind_config "$mount_root" "$node_path"
	agentless_env_dir="$(mktemp -d "${TMPDIR:-/tmp}/osac-7925-agentless-env.XXXXXX")"
	agentless_seed_file="$agentless_workspace/seed-switch.json"
	cp -- "$agentless_workspace/switch.json" "$agentless_seed_file"
	# Keep the host parent private and mount only its worker-accessible child.
	find "$agentless_workspace" -type d -exec chmod 0777 {} +
	find "$agentless_workspace" -type f -exec chmod 0666 {} +
	# Export selected fixture settings into Helm values for network-fulfillment-ig.
	local key value file_path
	while IFS= read -r key; do
		value="$(jq -er --arg key "$key" '.job_environment[$key] // empty' <<<"$prepared")"
		[[ -n "$value" ]] || continue
		file_path="$agentless_env_dir/$key"
		printf '%s' "$value" >"$file_path"
		chmod 600 "$file_path"
	done < <(
		jq -r '.job_environment | keys[]' <<<"$prepared" | grep -Fx \
			-e AGENTLESS_NET_VN_INVENTORY \
			-e AGENTLESS_NET_STATE_FILE \
			-e AGENTLESS_NET_SSH_PRIVATE_KEY \
			-e ANSIBLE_SSH_EXECUTABLE \
			-e OSAC_AGENTLESS_SWITCH_STATE_FILE \
			-e OSAC_AGENTLESS_SWITCH_FAIL_MARKER \
			-e OSAC_AGENTLESS_NET_CONTRACT_TEST_MODE \
			-e OSAC_AGENTLESS_DHCP_LEASE_FILE \
			-e PYTHONPATH
	)
	for key in \
		AGENTLESS_NET_VN_INVENTORY \
		AGENTLESS_NET_STATE_FILE \
		ANSIBLE_SSH_EXECUTABLE \
		OSAC_AGENTLESS_SWITCH_STATE_FILE \
		OSAC_AGENTLESS_SWITCH_FAIL_MARKER \
		OSAC_AGENTLESS_NET_CONTRACT_TEST_MODE \
		OSAC_AGENTLESS_DHCP_LEASE_FILE \
		PYTHONPATH; do
		[[ -s "$agentless_env_dir/$key" ]] || fail "AgentlessNet fixture did not provide required worker setting $key"
	done

	_make_args+=(
		"KIND_CONFIG=$agentless_kind_config"
		"AGENTLESS_ENV_DIR=$agentless_env_dir"
		"AGENTLESS_FAKE_WORKSPACE=$agentless_workspace"
	)
	export AGENTLESS_FAKE_WORKSPACE="$agentless_workspace"
}

set_agentless_fixture_ownership() {
	[[ -n "$agentless_workspace" ]] || return 0

	# StateStore requires worker UID 1000 and private 0600 database files. Use
	# each runtime's host ownership mapping for this temporary fixture only.
	local container_tool="${CONTAINER_TOOL:-podman}"
	local runtime
	local state_file state_metadata
	local -a state_files=()
	runtime="$(basename -- "$container_tool")"
	while IFS= read -r -d '' state_file; do
		state_files+=("$state_file")
	done < <(find "$agentless_workspace" -maxdepth 1 -type f -name 'network.sqlite3*' -print0)
	((${#state_files[@]} > 0)) || fail "AgentlessNet fixture did not create SQLite state files"

	case "$runtime" in
		podman)
			for state_file in "${state_files[@]}"; do
				podman unshare chown 1000:1000 "$state_file"
				podman unshare chmod 0600 "$state_file"
				if ! state_metadata="$(podman unshare stat -c '%u:%g:%a' -- "$state_file")"; then
					fail "could not verify AgentlessNet SQLite fixture ownership"
				fi
				[[ "$state_metadata" == 1000:1000:600 ]] ||
					fail "AgentlessNet SQLite fixture has unexpected worker ownership or mode: $state_metadata"
			done
			;;
		docker)
			local -a container_state_files=()
			for state_file in "${state_files[@]}"; do
				container_state_files+=("/fixture/$(basename -- "$state_file")")
			done
			if ! "$container_tool" run --rm --user 0:0 --volume "$agentless_workspace:/fixture" \
				--entrypoint /bin/sh localhost/osac-aap:it -ec '
					for state_file do
						chown 1000:1000 "$state_file"
						chmod 0600 "$state_file"
						state_metadata="$(stat -c "%u:%g:%a" -- "$state_file")"
						[ "$state_metadata" = 1000:1000:600 ] || exit 1
					done
				' sh "${container_state_files[@]}"; then
				fail "could not set or verify AgentlessNet SQLite ownership with Docker"
			fi
			;;
		*)
			fail "AgentlessNet profile does not support container runtime '$runtime'"
			;;
	esac
}

if [[ "$profile" == "__run-deployed" ]]; then
	run_deployed_profile "$@"
	exit 0
fi

[[ -n "$profile" ]] || fail "usage: make -C tests/integration/caas profile PROFILE=<name>"
command -v jq >/dev/null || fail "jq is required to read the checked-in profile matrix"
[[ -f "$manifest" ]] || fail "profile matrix is missing: $manifest"

profile_json="$(jq -ce --arg name "$profile" '.profiles[] | select(.name == $name)' "$manifest")" ||
	fail "unknown profile '$profile'; see $manifest"

unqualified_profiles="$(jq -r '[.profiles[] | select(.status == "unqualified") | .name] | join(", ")' "$manifest")"
[[ -z "$unqualified_profiles" ]] || fail "profile matrix has unqualified rows: $unqualified_profiles"

status="$(jq -r '.status' <<<"$profile_json")"
case "$status" in
	runnable) ;;
	runnable-after-6194)
		[[ -f "$repo_root/osac-aap/tests/integration/fixtures/netris/kind_fixture.py" ]] ||
			fail "$profile requires the OSAC-6194 Netris fixture from PR #2612"
		;;
	contract-rejected)
		rejection_boundary="$(jq -r '.expectedRejection.boundary // empty' <<<"$profile_json")"
		case "$rejection_boundary" in
			installer-render | network-class) ;;
			*) fail "$profile has no supported rejection boundary in $manifest" ;;
		esac
		;;
	unqualified)
		fail "$profile has no support/rejection evidence and must not be run as a supported profile"
		;;
	*) fail "profile '$profile' has unsupported status '$status'" ;;
esac

jq -e '.overlays | type == "array"' <<<"$profile_json" >/dev/null ||
	fail "profile '$profile' has no values overlay list"
mapfile -t overlay_paths < <(jq -r '.overlays[]' <<<"$profile_json")

extra_values=()
for overlay in "${overlay_paths[@]}"; do
	overlay_path="$module_dir/$overlay"
	[[ -f "$overlay_path" ]] || fail "profile overlay is missing: $overlay_path"
	extra_values+=("$overlay_path")
done
extra_values_arg="${extra_values[*]}"

networking_enabled="$(jq -r '.networkingEnabled' <<<"$profile_json")"
services="$(jq -r '.services | join(",")' <<<"$profile_json")"
fabric_manager="$(jq -r '.fabricManager' <<<"$profile_json")"
k8s_manager="$(jq -r '.k8sManager' <<<"$profile_json")"
fixture="$(jq -r '.fixture' <<<"$profile_json")"
rejection_boundary="$(jq -r '.expectedRejection.boundary // empty' <<<"$profile_json")"
rejection_message="$(jq -r '.expectedRejection.messageContains // empty' <<<"$profile_json")"

profile_make_args=(
	"NS=$hub_namespace"
	"EXTRA_VALUES=$extra_values_arg"
	"NETWORK_PROFILE_NAME=$profile"
	"NETWORK_PROFILE_SERVICES=$services"
	"EXPECTED_FABRIC_MANAGER=$fabric_manager"
	"EXPECTED_K8S_MANAGER=$k8s_manager"
	"EXPECTED_NETWORKING_ENABLED=$networking_enabled"
)

if [[ "$status" == "contract-rejected" && "$rejection_boundary" == "installer-render" ]]; then
	[[ -n "$rejection_message" ]] || fail "$profile has no expected installer rejection message"
	if output="$(make -C "$module_dir" _profile-render "${profile_make_args[@]}" 2>&1)"; then
		fail "$profile unexpectedly passed installer rendering"
	fi
	grep -Fq -- "$rejection_message" <<<"$output" ||
		fail "$profile was rejected, but not with the expected installer validation"
	printf 'Verified installer rejection for %s: %s\n' "$profile" "$rejection_message"
	exit 0
fi

command -v kind >/dev/null || fail "kind is required to create an isolated profile cluster"
[[ -f "$default_kind_config" ]] || fail "default Kind config is missing: $default_kind_config"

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
	local clusters
	local retain_cluster_state=0
	trap - EXIT INT TERM
	capture_profile_diagnostics "$result"
	if ! clusters="$(kind get clusters 2>/dev/null)"; then
		printf 'ERROR: unable to inspect Kind clusters during cleanup; keeping recovery files\n' >&2
		result=1
		retain_cluster_state=1
	elif grep -Fqx -- "$cluster_name" <<<"$clusters"; then
		if ! kind delete cluster --name "$cluster_name"; then
			printf 'WARNING: Kind reported an error deleting profile cluster %s; checking whether it remains\n' "$cluster_name" >&2
		fi
		if ! clusters="$(kind get clusters 2>/dev/null)"; then
			printf 'ERROR: unable to confirm removal of Kind cluster %s; keeping recovery files\n' "$cluster_name" >&2
			result=1
			retain_cluster_state=1
		elif grep -Fqx -- "$cluster_name" <<<"$clusters"; then
			printf 'ERROR: profile-created Kind cluster %s still exists; keeping recovery files\n' "$cluster_name" >&2
			result=1
			retain_cluster_state=1
		fi
	fi

	if (( retain_cluster_state )); then
		if [[ -n "$agentless_kind_config" ]]; then
			rm -f -- "$agentless_kind_config" || result=1
		fi
		if [[ -n "$agentless_env_dir" ]]; then
			rm -rf -- "$agentless_env_dir" || result=1
		fi
		printf 'Recovery kubeconfig retained at %s\n' "$KUBECONFIG" >&2
		if [[ -n "$agentless_host_root" ]]; then
			printf 'AgentlessNet fixture state retained at %s\n' "$agentless_host_root" >&2
		fi
	else
		cleanup_agentless_fixture
		if (( agentless_cleanup_failed )); then
			result=1
		fi
		if [[ -n "$agentless_host_root" ]]; then
			rm -rf -- "$agentless_host_root" || result=1
		fi
		rm -f -- "$KUBECONFIG" || result=1
	fi
	exit "$result"
}
trap cleanup_cluster EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

make_args=(
	"KIND_CLUSTER_NAME=$cluster_name"
	"KUBECONFIG=$KUBECONFIG"
	"${profile_make_args[@]}"
)

printf 'Running networking profile %s in fresh Kind cluster %s\n' "$profile" "$cluster_name"
printf 'Services: %s; Fabric Manager: %s; Kubernetes Manager: %s\n' \
	"$services" "$fabric_manager" "${k8s_manager:-none}"

if [[ "$fixture" == "agentless-net" ]]; then
	prepare_agentless_fixture_env "job-${run_id}" make_args
fi

make -C "$module_dir" _prepare-platform _ee-image-build "${make_args[@]}"
set_agentless_fixture_ownership
make -C "$module_dir" _ee-image-load "${make_args[@]}"

if [[ "$status" == "contract-rejected" && "$rejection_boundary" == "network-class" ]]; then
	[[ -n "$rejection_message" ]] || fail "$profile has no expected NetworkClass rejection message"
	make -C "$module_dir" _deploy "${make_args[@]}"
	deadline=$((SECONDS + 180))
	while (( SECONDS < deadline )); do
		if network_classes="$(kubectl --namespace "$hub_namespace" --request-timeout=20s \
			get networkclasses.osac.openshift.io -o json 2>/dev/null)" &&
			jq -e --arg expected "$rejection_message" '
				any(.items[]?; any(.status.conditions[]?;
					.type == "Ready" and .status == "False" and .reason == "Failed" and
					(.message | contains($expected))))
			' <<<"$network_classes" >/dev/null; then
			printf 'Verified NetworkClass rejection for %s: %s\n' "$profile" "$rejection_message"
			exit 0
		fi
		sleep 2
	done
	fail "$profile did not produce the expected NetworkClass rejection"
fi

if [[ "$fixture" == "netris" || "$fixture" == "netris-and-ovn" ]]; then
	python3 "$repo_root/osac-aap/tests/integration/fixtures/netris/kind_fixture.py" run \
		--kubeconfig "$KUBECONFIG" \
		--namespace "$hub_namespace" \
		--image localhost/osac-aap:it \
		--pull-policy Never \
		-- bash "$script_path" __run-deployed "${make_args[@]}"
else
	bash "$script_path" __run-deployed "${make_args[@]}"
fi
