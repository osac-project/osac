#!/usr/bin/env bash
# Prepare the AWX execution image from a registry artifact or a source build.
set -euo pipefail

image=$1
root=$2
tool=${CONTAINER_TOOL:-podman}
started=$SECONDS
registry_image=${CAAS_EE_REGISTRY_IMAGE:-ghcr.io/osac-project/osac-aap}

# The publisher builds from these paths so the fingerprint covers every COPY input.
artifact_inputs=(
    .containerignore .dockerignore .gitattributes
    osac-aap/Containerfile
    osac-aap/collections osac-aap/vendor
    osac-aap/execution-environment/ansible-builder-scripts
    osac-aap/execution-environment/bindep.txt
    osac-aap/execution-environment/requirements.txt
    osac-aap/execution-environment/requirements-hashed.txt
)

report() {
    printf '%s\n' "$1"
    if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
        printf '%s\n' "$1" >> "$GITHUB_STEP_SUMMARY"
    fi
}

artifact_key() {
    git -C "$root" ls-tree -z HEAD -- "${artifact_inputs[@]}" | sha256sum | cut -d ' ' -f 1
}

artifact_digest() {
    local digest
    digest=$(docker buildx imagetools inspect --format '{{json .Manifest}}' "$1" | jq -er '.digest | strings') &&
        [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] &&
        printf '%s\n' "$digest"
}

if [[ "$image" == --publish ]]; then
    key=$(artifact_key)
    ref="$registry_image:ci-ee-amd64-$key"
    if [[ "${CAAS_EE_REFRESH:-}" != true ]] && digest=$(artifact_digest "$ref" 2>/dev/null); then
        report "AWX execution image already published at $ref"
    else
        git -C "$root" archive HEAD -- "${artifact_inputs[@]}" |
            docker build --platform linux/amd64 --label "io.osac.caas.ee-inputs=$key" \
                --label "org.opencontainers.image.source=${GITHUB_SERVER_URL}/${GITHUB_REPOSITORY}" \
                -t "$ref" -f osac-aap/Containerfile -
        report "AWX execution image publisher build: $((SECONDS - started)) s"
        started=$SECONDS
        docker push "$ref"
        digest=$(artifact_digest "$ref")
        report "AWX execution image upload: $((SECONDS - started)) s ($registry_image@$digest)"
    fi
    if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
        printf 'digest=%s\n' "$digest" >> "$GITHUB_OUTPUT"
    fi
    exit 0
fi

if [[ "$tool" == docker && "${CAAS_EE_USE_ARTIFACT:-}" == true ]] && key=$(artifact_key); then
    if digest=$(artifact_digest "$registry_image:ci-ee-amd64-$key" 2>/dev/null) &&
        docker pull --platform linux/amd64 "$registry_image@$digest" &&
        label=$(docker image inspect --format '{{index .Config.Labels "io.osac.caas.ee-inputs"}}' "$registry_image@$digest") &&
        [[ "$label" == "$key" ]]; then
        docker tag "$registry_image@$digest" "$image"
        report "AWX execution image pull: $((SECONDS - started)) s ($registry_image@$digest)"
        exit 0
    fi
    report "AWX execution image artifact unavailable for these inputs ($((SECONDS - started)) s), building from source"
    started=$SECONDS
fi

"$tool" build -t "$image" -f "$root/osac-aap/Containerfile" "$root"
report "AWX execution image build: $((SECONDS - started)) s"
