#!/usr/bin/env bash
# Build the AWX execution image and time the CI cache import and export with it.
set -euo pipefail

image=$1
root=$2
tool=${CONTAINER_TOOL:-podman}
build_args=(-t "$image" -f "$root/osac-aap/Containerfile" "$root")
started=$SECONDS
cache_result=disabled

# The default Docker driver can export the GitHub cache with the containerd image store.
# Keep using that driver so this build can use the preloaded UBI base.
if [[ "$tool" == docker && "${EE_BUILD_CACHE:-}" == true && -n "${ACTIONS_RESULTS_URL:-}" && -n "${ACTIONS_RUNTIME_TOKEN:-}" ]] &&
    docker info --format '{{json .DriverStatus}}' | grep -F 'io.containerd.snapshotter.v1' >/dev/null; then
    scope=caas-ee-v1
    cache_args=(--cache-from "type=gha,scope=$scope,timeout=2m")
    if [[ "${EE_BUILD_CACHE_WRITE:-}" == true ]]; then
        cache_args+=(--cache-to "type=gha,scope=$scope,mode=max,timeout=3m,ignore-error=true")
    fi

    build_log=$(mktemp)
    trap 'rm -f -- "$build_log"' EXIT
    docker buildx build --progress=plain "${cache_args[@]}" "${build_args[@]}" 2>&1 | tee "$build_log"
    # The final hash-checked install is the package layer we want to reuse.
    cache_result=$(awk '
        /\[final .*\] RUN .*--force-reinstall -r requirements-hashed.txt/ { install_step = $1 }
        $2 == "CACHED" { cached[$1] = 1 }
        END { print install_step == "" ? "unknown" : (cached[install_step] ? "hit" : "miss") }
    ' "$build_log")
else
    "$tool" build "${build_args[@]}"
fi

message="AWX execution image build: $((SECONDS - started)) s (final Python package layer cache: $cache_result)"
printf '%s\n' "$message"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    printf '%s\n' "$message" >> "$GITHUB_STEP_SUMMARY"
fi
