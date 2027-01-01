#!/usr/bin/env bash
set -euo pipefail

# Shared helpers for nightly chart publishing and Slack notifications.

if ! declare -F http_retry >/dev/null 2>&1; then
    # shellcheck source=lib.sh
    source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib.sh"
fi

readonly NIGHTLY_CHART_SLACK_ORDER=(
    osac-operator-crds
    bare-metal-fulfillment-operator-crds
    osac-operator
    fulfillment-service
    osac-aap
    bare-metal-fulfillment-operator
    osac-metering
    csi-driver
    csi-backends
    osac-ui
    osac
)

# Every umbrella dependency, mapped "<Chart.yaml dependency name>:<owning
# component>" -- the owning component is what COMPONENT_VERSIONS (nightly-
# build.yaml's per-release-cut version map) is keyed by.
# osac-operator-crds and bare-metal-fulfillment-operator-crds share their
# owning component's version with their non-crds sibling chart; they have no
# independent release cadence of their own.
readonly MONO_REPO_UMBRELLA_DEPENDENCIES=(
    "osac-operator-crds:osac-operator"
    "osac-operator:osac-operator"
    "fulfillment-service:fulfillment-service"
    "osac-aap:osac-aap"
    "bare-metal-fulfillment-operator-crds:bare-metal-fulfillment-operator"
    "bare-metal-fulfillment-operator:bare-metal-fulfillment-operator"
    "osac-metering:osac-metering"
    "osac-notifications:osac-notifications"
    "osac-ui:osac-ui"
)

# CI overlay values files with their own separate floating image tag
# overrides for mono-repo components (operator/aap/bmf/metering),
# on top of the umbrella chart's own values.yaml. Not every file overrides
# every component -- see stamp_ci_overlay_if_present.
readonly NIGHTLY_CI_OVERLAY_VALUES=(
    osac-installer/values/dev/instance.yaml
    osac-installer/values/vmaas-ci/instance.yaml
    osac-installer/values/vmaas-ci/source-csi-driver.yaml
    osac-installer/values/bmaas-ci/instance.yaml
    osac-installer/values/full-ci/instance.yaml
    osac-installer/values/full-ci/netris.yaml
)

# Usage: append_chart_source <manifest_file> <chart_name> <version> [short_sha] [full_sha]
# Appends one line to chart-sources.txt (chart name, version, optional source SHA).
append_chart_source() {
    local manifest_file="$1" chart_name="$2" version="$3"
    local short_sha="${4:-}" full_sha="${5:-}"
    if [[ -n "${short_sha}" && -n "${full_sha}" ]]; then
        printf '%s %s %s %s\n' "${chart_name}" "${version}" "${short_sha}" "${full_sha}" >> "${manifest_file}"
    else
        printf '%s %s\n' "${chart_name}" "${version}" >> "${manifest_file}"
    fi
}

# Usage: retag_component_image <image_repo> <source_short_sha> <target_version>
# Alias-tags the already-built <image_repo>:sha-<source_short_sha> image to
# <image_repo>:<target_version> via a server-side skopeo copy (no rebuild).
# <image_repo>:sha-<source_short_sha> is expected to already exist -- every
# mono-repo component's image-build workflow triggers unconditionally on
# push to main with no path filter, so a sha-<short> tag for main's current
# HEAD is reliably present in GHCR by the time nightly runs. If it isn't
# (e.g. a very recent merge whose build is still in flight), skopeo copy
# itself fails with a clear "manifest unknown" error under set -euo
# pipefail -- that failure IS the existence check; no separate pre-flight
# HEAD request is needed. Fails loudly, no silent fallback, no retry.
retag_component_image() {
    local image_repo="$1" source_short_sha="$2" target_version="$3"
    local source_tag="sha-${source_short_sha}"
    local safe_repo safe_source safe_target

    if [[ ! "${image_repo}" =~ ^[a-zA-Z0-9._/-]+$ ]]; then
        safe_repo=$(_gha_sanitize_for_message "${image_repo}")
        echo "::error::Invalid image repo '${safe_repo}'" >&2
        return 1
    fi
    if [[ ! "${source_short_sha}" =~ ^[0-9a-f]{7,40}$ ]]; then
        safe_source=$(_gha_sanitize_for_message "${source_short_sha}")
        echo "::error::Invalid source SHA '${safe_source}' for ${image_repo}" >&2
        return 1
    fi
    if [[ ! "${target_version}" =~ ^[a-zA-Z0-9._-]+$ ]]; then
        safe_target=$(_gha_sanitize_for_message "${target_version}")
        echo "::error::Invalid target version '${safe_target}' for ${image_repo}" >&2
        return 1
    fi

    echo "Retagging ${image_repo}:${source_tag} -> ${image_repo}:${target_version}..."
    if ! skopeo copy --all \
        "docker://${image_repo}:${source_tag}" \
        "docker://${image_repo}:${target_version}"; then
        safe_repo=$(_gha_sanitize_for_message "${image_repo}")
        echo "::error::Could not retag ${safe_repo}:${source_tag} -> ${target_version} — source image not found in GHCR yet (its build may still be in flight); failing nightly run rather than silently skipping or falling back to an older commit" >&2
        return 1
    fi
    skopeo inspect "docker://${image_repo}:${target_version}" > /dev/null
}

# Usage: promote_signed_image <image_repo> <digest> <target_version> <source_sha> <signing_identity>
# Promotes an already-pushed image digest to <image_repo>:<target_version>.
# The release tag is created only if absent. If it already exists, the
# original digest is reused only when <signing_identity> signed it from
# <source_sha> (a full retry rebuilds a different digest); the tag is never
# moved, and any other digest is a conflict. The final inspect runs without
# credentials so a successful promotion also proves an anonymous pull works.
promote_signed_image() {
    local image_repo="$1" digest="$2" target_version="$3" source_sha="$4" signing_identity="$5"
    local final_ref="docker://${image_repo}:${target_version}"
    local tag_exists release_digest existing_digest final_digest safe_repo

    if [[ ! "${digest}" =~ ^sha256:[0-9a-f]{64}$ ]]; then
        safe_repo=$(_gha_sanitize_for_message "${image_repo}")
        echo "::error::Invalid digest for ${safe_repo}: '${digest}'" >&2
        return 1
    fi
    if [[ -z "${source_sha}" || -z "${signing_identity}" ]]; then
        safe_repo=$(_gha_sanitize_for_message "${image_repo}")
        echo "::error::${safe_repo} promotion requires a source commit and signing identity" >&2
        return 1
    fi

    # A successful tag listing establishes absence without treating registry
    # errors as a missing tag.
    tag_exists=$(skopeo list-tags "docker://${image_repo}" | jq -er --arg version "${target_version}" '
      .Tags | if type == "array" then (index($version) != null | tostring)
      else error("registry response is missing the tag list") end')

    release_digest="${digest}"
    if [[ "${tag_exists}" == false ]]; then
        skopeo copy --all --preserve-digests \
            "docker://${image_repo}@${digest}" \
            "${final_ref}"
    else
        existing_digest=$(skopeo inspect --no-creds --no-tags --format '{{.Digest}}' "${final_ref}")
        if [[ "${existing_digest}" != "${digest}" ]]; then
            if ! cosign verify \
                --certificate-identity "${signing_identity}" \
                --certificate-oidc-issuer https://token.actions.githubusercontent.com \
                --certificate-github-workflow-sha "${source_sha}" \
                "${image_repo}@${existing_digest}" >/dev/null 2>&1; then
                safe_repo=$(_gha_sanitize_for_message "${image_repo}")
                echo "::error::${safe_repo}:${target_version} resolves to ${existing_digest}, which ${signing_identity} did not sign from source commit ${source_sha} (current build: ${digest})" >&2
                return 1
            fi
            release_digest="${existing_digest}"
        fi
    fi

    final_digest=$(skopeo inspect --no-creds --no-tags --format '{{.Digest}}' "${final_ref}")
    if [[ "${final_digest}" != "${release_digest}" ]]; then
        safe_repo=$(_gha_sanitize_for_message "${image_repo}")
        echo "::error::${safe_repo}:${target_version} resolves to ${final_digest}, expected ${release_digest}" >&2
        return 1
    fi
}

# Usage: stamp_component_image_refs <component> <umbrella_values> <tag_value>
# Stamps every values.yaml field (the component's own sub-chart plus the
# umbrella's corresponding field) that references <component>'s image to
# <tag_value>. Called twice per nightly run with two different tag_values:
# once in `prepare` with the provisional sha-<short> tag (before the image
# is even built, so E2E has something consistent to install), and once more
# in `publish` with the final resolved nightly version (after every test box
# passes and the image has been promoted via retag_component_image) --
# publish's call re-stamps the same fields in place before packaging, so the
# shipped chart's image tag literally equals the chart version. Components
# with no image of their own (operator-crds, bmf-crds, csi-backends) are not
# handled here -- there's nothing to stamp.
stamp_component_image_refs() {
    local component="$1" umbrella_values="$2" tag_value="$3"

    case "${component}" in
        osac-operator)
            TAG_VALUE="${tag_value}" yq -i '.image.tag = strenv(TAG_VALUE)' "osac-operator/charts/operator/values.yaml"
            stamp_umbrella_nested_field "${umbrella_values}" operator image tag "${tag_value}"
            ;;
        bare-metal-fulfillment-operator)
            TAG_VALUE="${tag_value}" yq -i '.image.tag = strenv(TAG_VALUE)' "bare-metal-fulfillment-operator/charts/operator/values.yaml"
            stamp_umbrella_nested_field "${umbrella_values}" bmf image tag "${tag_value}"
            ;;
        fulfillment-service)
            TAG_VALUE="${tag_value}" \
                yq -i '.images.service.tag = strenv(TAG_VALUE)' "fulfillment-service/charts/service/values.yaml"
            # Stamp tag in the umbrella values (4-level path: service.images.service.tag).
            # Uses awk (same rationale as stamp_umbrella_nested_field) to preserve
            # formatting -- yq -i reformats the file and breaks ct-lint's yamllint.
            local _tmp; _tmp="$(mktemp)"
            if ! awk -v val="${tag_value}" '
                BEGIN { depth=0; stamped=0 }
                /^service:/ { depth=1; print; next }
                depth==1 && /^  images:/ { depth=2; print; next }
                depth==2 && /^    service:/ { depth=3; print; next }
                depth==3 && /^      tag:/ {
                    match($0, /^[[:space:]]+/)
                    pfx = substr($0, RSTART, RLENGTH)
                    print pfx "tag: " val
                    depth=0; stamped=1; next
                }
                /^[^ #\t]/ && depth > 0 { depth=0 }
                { print }
                END { exit(stamped ? 0 : 1) }
            ' "${umbrella_values}" > "${_tmp}"; then
                rm -f "${_tmp}"
                echo "::error::service.images.service.tag not found in ${umbrella_values}" >&2
                return 1
            fi
            chmod --reference="${umbrella_values}" "${_tmp}"
            mv "${_tmp}" "${umbrella_values}"
            ;;
        osac-aap)
            IMAGE_REF="ghcr.io/osac-project/osac-aap:${tag_value}" \
                yq -i '.bootstrap.image = strenv(IMAGE_REF)' "osac-aap/charts/aap/values.yaml"
            stamp_umbrella_nested_field "${umbrella_values}" aap bootstrap image "ghcr.io/osac-project/osac-aap:${tag_value}"
            # configAsCode.eeImage is the execution-environment image AAP's
            # config-as-code sync uses (osac-aap/charts/aap/templates/config-as-code-secret.yaml)
            # -- the same osac-aap image as bootstrap.image above, just a
            # separate values.yaml field. Previously left at its committed
            # "" placeholder in every published chart until this was fixed
            # in OSAC-5183.
            IMAGE_REF="ghcr.io/osac-project/osac-aap:${tag_value}" \
                yq -i '.configAsCode.eeImage = strenv(IMAGE_REF)' "osac-aap/charts/aap/values.yaml"
            stamp_umbrella_nested_field "${umbrella_values}" aap configAsCode eeImage "ghcr.io/osac-project/osac-aap:${tag_value}"
            ;;
        osac-metering)
            TAG_VALUE="${tag_value}" yq -i '.image.tag = strenv(TAG_VALUE)' "osac-metering/charts/osac-metering/values.yaml"
            stamp_umbrella_nested_field "${umbrella_values}" metering image tag "${tag_value}"
            # m360Adapter has no umbrella-level override field -- stamp only
            # the subchart's own values.yaml. Stamped unconditionally even
            # though disabled by default: cheap, and avoids a stale
            # provisional/placeholder tag surfacing the moment someone flips
            # m360Adapter.enabled=true on a nightly install. (echoAdapter's
            # image block is commented out by default in this chart -- only
            # the vmaas-ci CI overlay enables and overrides it, stamped
            # separately.)
            TAG_VALUE="${tag_value}" yq -i '.m360Adapter.image.tag = strenv(TAG_VALUE)' "osac-metering/charts/osac-metering/values.yaml"
            ;;
        osac-csi-driver)
            TAG_VALUE="${tag_value}" yq -i '.image.tag = strenv(TAG_VALUE)' "osac-csi-driver/charts/csi-driver/values.yaml"
            ;;
        osac-notifications)
            TAG_VALUE="${tag_value}" yq -i '.image.tag = strenv(TAG_VALUE)' "osac-notifications/charts/osac-notifications/values.yaml"
            stamp_umbrella_nested_field "${umbrella_values}" notifications image tag "${tag_value}"
            ;;
        osac-ui)
            # osac-ui/charts/ui/templates/deployment.yaml reads .Values.images.ui.
            # Image tags are bare SemVer, matching other components. Mono-repo
            # promote-and-publish retags sha-* to ${SUB_VERSION} without a v-prefix.
            # Do not reintroduce a v-prefix special case.
            IMAGE_REF="ghcr.io/osac-project/osac-ui:${tag_value}" \
                yq -i '.images.ui = strenv(IMAGE_REF)' "osac-ui/charts/ui/values.yaml"
            stamp_umbrella_nested_field "${umbrella_values}" ui images ui "ghcr.io/osac-project/osac-ui:${tag_value}"
            ;;
        osac-observability)
            # The helper image (query-allowlist, admin-credentials,
            # query-auth-gate) is OSAC's own; the other two service images are
            # third-party and pinned by their upstream tag, so only metricsAuth
            # is stamped. The chart reads
            # the ref from global.observability.services.metricsAuth, which
            # Helm propagates from the umbrella -- there is no field in the
            # sub-chart's own values.yaml to stamp.
            #
            # Stamp tag in the umbrella values (5-level path:
            # global.observability.services.metricsAuth.tag). Uses awk (same
            # rationale as stamp_umbrella_nested_field) to preserve
            # formatting -- yq -i reformats the file and breaks ct-lint's
            # yamllint.
            local _tmp; _tmp="$(mktemp)"
            if ! awk -v val="${tag_value}" '
                BEGIN { depth=0; stamped=0 }
                /^global:/ { depth=1; print; next }
                depth==1 && /^  observability:/ { depth=2; print; next }
                depth==2 && /^    services:/ { depth=3; print; next }
                depth==3 && /^      metricsAuth:/ { depth=4; print; next }
                depth==4 && /^        tag:/ {
                    match($0, /^[[:space:]]+/)
                    pfx = substr($0, RSTART, RLENGTH)
                    print pfx "tag: " val
                    depth=0; stamped=1; next
                }
                /^[^ #\t]/ && depth > 0 { depth=0 }
                { print }
                END { exit(stamped ? 0 : 1) }
            ' "${umbrella_values}" > "${_tmp}"; then
                rm -f "${_tmp}"
                echo "::error::global.observability.services.metricsAuth.tag not found in ${umbrella_values}" >&2
                return 1
            fi
            # Write through rather than mv, so the destination keeps its own
            # mode without the GNU-only `chmod --reference` (this function is
            # unit-tested from a developer checkout on macOS too).
            cat "${_tmp}" > "${umbrella_values}"
            rm -f "${_tmp}"
            ;;
        *)
            echo "::error::stamp_component_image_refs: unknown component '${component}'" >&2
            return 1
            ;;
    esac
}

# Strip characters that break or inject GitHub Actions workflow commands.
_gha_sanitize_for_message() {
    local value="$1"
    value="${value//$'\n'/}"
    value="${value//$'\r'/}"
    value="${value//$'\x1b'/}"
    value="${value//::/ }"
    value="${value//%0A/}"
    value="${value//%0D/}"
    value="${value//%0a/}"
    value="${value//%0d/}"
    printf '%s' "${value}"
}

# Usage: read_validated_chart_name <chart_dir>
# Print chart name from Chart.yaml; return 1 with sanitized ::error if invalid.
read_validated_chart_name() {
    local chart_dir="$1"
    local chart_name safe_name safe_dir

    if [[ ! -f "${chart_dir}/Chart.yaml" ]]; then
        safe_dir=$(_gha_sanitize_for_message "${chart_dir}")
        echo "::error::Chart manifest '${safe_dir}/Chart.yaml' not found!" >&2
        return 1
    fi

    chart_name=$(yq -r '.name' "${chart_dir}/Chart.yaml")
    if [[ -z "${chart_name}" || "${chart_name}" == "null" ]]; then
        safe_dir=$(_gha_sanitize_for_message "${chart_dir}")
        echo "::error::Chart name missing in ${safe_dir}/Chart.yaml" >&2
        return 1
    fi
    if [[ ! "${chart_name}" =~ ^[a-zA-Z0-9._-]+$ ]]; then
        safe_name=$(_gha_sanitize_for_message "${chart_name}")
        safe_dir=$(_gha_sanitize_for_message "${chart_dir}")
        echo "::error title=${safe_name}::Invalid chart name in ${safe_dir}/Chart.yaml (name must match [a-zA-Z0-9._-]+)" >&2
        return 1
    fi
    echo "${chart_name}"
}

# Usage: push_and_sign_chart <chart_tgz_path> <chart_name> <oci_repo>
# Pushes a packaged chart to <oci_repo> (no oci:// prefix) and signs the
# resulting OCI artifact keylessly with cosign, using the calling workflow's
# GitHub Actions OIDC identity (Fulcio/Rekor). Requires cosign already
# installed on PATH and the calling job to grant permissions: id-token: write.
# Digest is parsed straight from `helm push`'s own stdout ("Digest:
# sha256:...") -- skopeo/crane-style inspection doesn't support Helm's OCI
# artifact media type, so there's no simpler way to resolve it.
push_and_sign_chart() {
    local chart_tgz="$1" chart_name="$2" oci_repo="$3"
    local output digest status=0
    local output_file
    output_file=$(mktemp)
    trap 'rm -f "${output_file}"' RETURN

    # GHCR has been observed to fail the final "Tag" step of an OCI push
    # with "not found" for a digest it was just handed -- a propagation
    # delay on the registry side (confirmed live: the identical push
    # succeeded for every other chart in the same job seconds earlier, and
    # the next nightly run's identical push succeeded outright). Retry a
    # few times via the shared retry_command helper before giving up.
    #
    # helm's output goes to a file rather than a `local output=$(...)`
    # capture so retry_command can drive the retry loop itself: a bare
    # assignment like that makes its exit status the exit status of the
    # command substitution, which under set -e would abort the function
    # right here on a failed push, before the "echo output" below ever
    # runs, silently discarding the one place helm's real error text lives
    # (confirmed live: a real push failure produced zero diagnostic output,
    # just "Process completed with exit code 1").
    retry_command 60 10 bash -c 'helm push "$1" "oci://$2" > "$3" 2>&1' _ \
        "${chart_tgz}" "${oci_repo}" "${output_file}" || status=$?
    output=$(cat "${output_file}")
    echo "${output}"
    if [[ "${status}" -ne 0 ]]; then
        echo "::error::helm push failed for ${chart_name} (exit ${status}) -- see output above" >&2
        return "${status}"
    fi

    digest=$(grep -oE '^Digest: sha256:[0-9a-f]+' <<<"${output}" | cut -d' ' -f2)
    if [[ -z "${digest}" ]]; then
        echo "::error::Could not parse digest from helm push output for ${chart_name}" >&2
        return 1
    fi

    # `|| status=$?` (not `if ! cosign ...; then status=$?`) for two
    # reasons: `!` inverts $? itself, so a `then`-block `status=$?` would
    # capture the inverted 0/1 boolean, not cosign's real exit code
    # (confirmed live: that form reported a real signing failure as
    # status 0); and leaving this as a bare last statement is aborted by
    # errexit without ever running the RETURN trap above (also confirmed
    # live -- unlike an explicit `return`, errexit on a function's last
    # command skips RETURN traps entirely), which would leak output_file.
    retry_command 60 10 cosign sign --yes "${oci_repo}/${chart_name}@${digest}" || status=$?
    if [[ "${status}" -ne 0 ]]; then
        echo "::error::cosign sign failed for ${chart_name} (exit ${status})" >&2
        rm -f "${output_file}"
        return "${status}"
    fi
}

# Usage: compute_nightly_chart_version <base_tag> <nightly_suffix>
compute_nightly_chart_version() {
    local base_tag="$1" nightly_suffix="$2"
    local base_version="${base_tag#v}"
    printf '%s-%s' "${base_version}" "${nightly_suffix}"
}

# Usage: stamp_umbrella_nested_field <values_yaml> <top_key> <nested_key> <leaf_key> <new_value> [optional]
# Awk-based rewrite of a single "<top_key>:\n  <nested_key>:\n    <leaf_key>: <value>"
# scalar field, preserving every other line byte-for-byte.
#
# Uses awk instead of yq -i because yq reformats the entire YAML file on
# write — removing blank lines and normalizing inline comment spacing from
# 2 spaces to 1 space before '#'. This causes ct lint's yamllint (which
# requires 2-space comment padding via ~/.ct/lintconf.yaml) to fail during
# the nightly publish job. awk preserves all formatting outside the target
# line.
#
# If [optional] is passed as a truthy 6th arg, a field not found in this
# file is a silent no-op (return 0) instead of a hard error — needed for CI
# overlay files, where not every environment overrides every component's
# image. Without it (the umbrella chart's own values.yaml, where every
# field is a mandatory always-present placeholder), a miss is a hard
# ::error::/return 1, since that would indicate real corruption.
stamp_umbrella_nested_field() {
    local values_yaml="$1" top_key="$2" nested_key="$3" leaf_key="$4" new_value="$5"
    local optional="${6:-false}"
    local safe_values_yaml tmp

    if [[ ! -f "${values_yaml}" ]]; then
        safe_values_yaml=$(_gha_sanitize_for_message "${values_yaml}")
        echo "::warning title=Missing values file::Values file not found: ${safe_values_yaml} — skipping ${top_key}.${nested_key}.${leaf_key} stamp" >&2
        return 0
    fi

    tmp="$(mktemp)"
    if ! awk -v top="${top_key}:" -v nested_pat="^[[:space:]]+${nested_key}:" \
            -v leaf="${leaf_key}" -v val="${new_value}" '
        BEGIN { in_top=0; in_nested=0; stamped=0; nested_indent="" }
        $0 == top { in_top=1; in_nested=0; nested_indent=""; print; next }
        /^[^ #\t]/ && $0 != top { in_top=0; in_nested=0; nested_indent="" }
        in_top && $0 ~ nested_pat {
            match($0, /^[[:space:]]+/)
            nested_indent = substr($0, RSTART, RLENGTH) "  "
            in_nested=1
            print
            next
        }
        in_nested && nested_indent != "" && match($0, "^" nested_indent leaf ":[[:space:]]") {
            print nested_indent leaf ": " val
            in_nested=0
            stamped=1
            next
        }
        { print }
        END { exit(stamped ? 0 : 1) }
    ' "${values_yaml}" > "${tmp}"; then
        rm -f "${tmp}"
        if [[ "${optional}" == true ]]; then
            return 0
        fi
        safe_values_yaml=$(_gha_sanitize_for_message "${values_yaml}")
        echo "::error::${top_key}.${nested_key}.${leaf_key} not found in ${safe_values_yaml}" >&2
        return 1
    fi
    chmod --reference="${values_yaml}" "${tmp}"
    mv "${tmp}" "${values_yaml}"
    if ! grep -qF "${new_value}" "${values_yaml}"; then
        safe_values_yaml=$(_gha_sanitize_for_message "${values_yaml}")
        echo "::error::Failed to stamp ${top_key}.${nested_key}.${leaf_key} in ${safe_values_yaml}" >&2
        return 1
    fi
}

# Usage: stamp_csi_chart_refs <umbrella_values> <driver_ref> <backends_ref> <version>
# Stamps the OSAC CSI charts that AAP's storage and CSI install jobs deploy:
# csiCharts in osac-aap's own values.yaml and aap.csiCharts in the umbrella
# values. <version> is osac-csi-driver's, which publishes both charts, not
# osac-aap's. The umbrella keeps its formatting (awk, same reason as
# stamp_umbrella_nested_field); the version is quoted so "1.0" stays a string.
stamp_csi_chart_refs() {
    local umbrella_values="$1" driver_ref="$2" backends_ref="$3" version="$4"
    local chart ref tmp

    DRIVER_REF="${driver_ref}" BACKENDS_REF="${backends_ref}" CHART_VERSION="${version}" yq -i '
        .csiCharts.driver.ref = strenv(DRIVER_REF) |
        .csiCharts.driver.version = strenv(CHART_VERSION) |
        .csiCharts.backends.ref = strenv(BACKENDS_REF) |
        .csiCharts.backends.version = strenv(CHART_VERSION)' "osac-aap/charts/aap/values.yaml"

    for chart in driver backends; do
        ref="${driver_ref}"
        [[ "${chart}" == backends ]] && ref="${backends_ref}"
        tmp="$(mktemp)"
        if ! awk -v chart="${chart}" -v ref="${ref}" -v ver="${version}" '
            BEGIN { depth=0; stamped=0 }
            /^aap:/ { depth=1; print; next }
            depth>=1 && /^[^ #]/ { depth=0 }
            depth>=2 && /^  [^ #]/ { depth=1 }
            depth==3 && /^    [^ #]/ { depth=2 }
            depth==1 && /^  csiCharts:/ { depth=2; print; next }
            depth==2 && $0 ~ "^    " chart ":" { depth=3; print; next }
            depth==3 && /^      ref:/ { print "      ref: \"" ref "\""; stamped++; next }
            depth==3 && /^      version:/ { print "      version: \"" ver "\""; stamped++; next }
            { print }
            END { exit(stamped == 2 ? 0 : 1) }
        ' "${umbrella_values}" > "${tmp}"; then
            rm -f "${tmp}"
            echo "::error::aap.csiCharts.${chart} ref and version not found in ${umbrella_values}" >&2
            return 1
        fi
        chmod --reference="${umbrella_values}" "${tmp}"
        mv "${tmp}" "${umbrella_values}"
    done
}

# Usage: stamp_ci_overlay_if_present <values_yaml> <yq_path> <new_value>
# Stamps an arbitrary-depth field (e.g. .metering.echoAdapter.image.tag) in a
# CI overlay file (osac-installer/values/*/instance.yaml or netris.yaml), only if that path
# already resolves to a non-null value in the file -- `yq -e <path> <file>`
# exits non-zero when the path is absent/null, which we use purely as an
# existence check (its own stdout/stderr is discarded). This avoids yq -i's
# default auto-vivification behavior, which would otherwise silently create
# a whole new key structure in overlay files
# that don't already configure that component. Unlike
# stamp_umbrella_nested_field, this uses yq -i directly (not awk): these CI
# overlay files are not yamllint/ct-lint-checked anywhere in this pipeline,
# and changes here only ever live on the ephemeral nightly/* temp branch
# (never merged, deleted by the cleanup job), so yq's whole-file comment
# reformatting has no consequence.
stamp_ci_overlay_if_present() {
    local values_yaml="$1" yq_path="$2" new_value="$3"
    if yq -e "${yq_path}" "${values_yaml}" > /dev/null 2>&1; then
        VALUE="${new_value}" yq -i "${yq_path} = strenv(VALUE)" "${values_yaml}"
    fi
}

# Usage: stamp_ci_overlay_csi_driver <values_yaml> <needs_build> <provisional_tag> <final_version> <chart_ref>
# A rebuilt csi-driver keeps the overlay's source chart and runs this run's
# provisional image. A pinned one has no source build to match, so it runs
# its published chart (chart_ref at final_version) and image together.
stamp_ci_overlay_csi_driver() {
    local values_yaml="$1" needs_build="$2" provisional_tag="$3" final_version="$4" chart_ref="$5"
    if [[ "${needs_build}" == "true" ]]; then
        stamp_ci_overlay_if_present "${values_yaml}" '.aap.csiCharts.driver.image.tag' "${provisional_tag}"
        return
    fi
    stamp_ci_overlay_if_present "${values_yaml}" '.aap.csiCharts.driver.ref' "${chart_ref}"
    stamp_ci_overlay_if_present "${values_yaml}" '.aap.csiCharts.driver.version' "${final_version}"
    stamp_ci_overlay_if_present "${values_yaml}" '.aap.csiCharts.driver.image.tag' "${final_version}"
}

# Usage: _chart_slack_rank <chart_name>
_chart_slack_rank() {
    local chart_name="$1"
    local i
    for i in "${!NIGHTLY_CHART_SLACK_ORDER[@]}"; do
        if [[ "${NIGHTLY_CHART_SLACK_ORDER[$i]}" == "${chart_name}" ]]; then
            echo "${i}"
            return 0
        fi
    done
    echo 999
}

# Usage: _sort_chart_manifest <manifest_file>
_sort_chart_manifest() {
    local manifest_file="$1"
    local -a rows=()
    local chart_name version rank _short_sha _full_sha safe_path

    if [[ ! -f "${manifest_file}" ]]; then
        safe_path=$(_gha_sanitize_for_message "${manifest_file}")
        echo "::warning title=_sort_chart_manifest::Manifest file not found: ${safe_path}" >&2
        return 0
    fi

    while read -r chart_name version _short_sha _full_sha; do
        [[ -z "${chart_name}" ]] && continue
        rank=$(_chart_slack_rank "${chart_name}")
        rows+=("${rank} ${chart_name} ${version}")
    done < "${manifest_file}"

    if ((${#rows[@]} == 0)); then
        return 0
    fi

    printf '%s\n' "${rows[@]}" | sort -n -k1,1 | while read -r _rank chart version; do
        printf '%s %s\n' "${chart}" "${version}"
    done
}

# Usage: _slack_display_name <chart_name>
_slack_display_name() {
    local chart_name="$1"
    if [[ "${chart_name}" == "osac" ]]; then
        echo "osac (umbrella)"
    else
        echo "${chart_name}"
    fi
}

# Usage: _slack_table_hline <width>
_slack_table_hline() {
    local width="$1"
    printf '─%.0s' $(seq 1 "${width}")
}

# Usage: _slack_name_cell <width> <name>
_slack_name_cell() {
    local width="$1" name="$2"
    printf '%-*s' "${width}" "${name}"
}

# Usage: _slack_version_cell_plain <version_w> <ver>
_slack_version_cell_plain() {
    local version_w="$1" ver="$2"
    local pad=$(( version_w - ${#ver} ))
    (( pad < 0 )) && pad=0
    printf '%s%*s' "${ver}" "${pad}" ""
}

# Usage: _format_slack_linked_version <version> <url>
_format_slack_linked_version() {
    local version="$1" url="$2"
    if [[ -n "${url}" ]]; then
        printf '<%s|%s>' "${url}" "${version}"
    else
        printf '%s' "${version}"
    fi
}

# Usage: _slack_version_cell_linked <version_w> <ver> <url>
_slack_version_cell_linked() {
    local version_w="$1" ver="$2" url="$3"
    local linked pad
    linked=$(_format_slack_linked_version "${ver}" "${url}")
    pad=$(( version_w - ${#ver} ))
    (( pad < 0 )) && pad=0
    printf '%s%*s' "${linked}" "${pad}" ""
}

# Usage: _build_slack_charts_table <manifest_file> [linked] [repo_owner]
# Reads GH_TOKEN from environment when linked=true.
_build_slack_charts_table() {
    local manifest_file="$1"
    local linked="${2:-false}"
    local repo_owner="${3:-}"
    local -a names=() versions=() urls=()
    local chart_name version display_name url
    local name_w=5 version_w=7
    local name ver i table

    if [[ "${linked}" == true ]]; then
        while read -r chart_name version _short_sha _full_sha; do
            [[ -z "${chart_name}" ]] && continue
            display_name=$(_slack_display_name "${chart_name}")
            url=$(chart_version_url "${chart_name}" "${version}" "${repo_owner}")
            names+=("${display_name}")
            versions+=("${version}")
            urls+=("${url}")
        done < <(_sort_chart_manifest "${manifest_file}")
    else
        while read -r chart_name version _short_sha _full_sha; do
            [[ -z "${chart_name}" ]] && continue
            display_name=$(_slack_display_name "${chart_name}")
            names+=("${display_name}")
            versions+=("${version}")
        done < <(_sort_chart_manifest "${manifest_file}")
    fi

    for name in "${names[@]}"; do
        (( ${#name} > name_w )) && name_w=${#name}
    done
    for ver in "${versions[@]}"; do
        (( ${#ver} > version_w )) && version_w=${#ver}
    done

    local name_border=$(( name_w + 2 )) version_border=$(( version_w + 2 ))

    table="┌$(_slack_table_hline "${name_border}")┬$(_slack_table_hline "${version_border}")┐"
    if [[ "${linked}" == true ]]; then
        table="${table}"$'\n'"│ $(_slack_name_cell "${name_w}" "Chart") │ $(_slack_version_cell_linked "${version_w}" "Version" "") │"
        table="${table}"$'\n'"├$(_slack_table_hline "${name_border}")┼$(_slack_table_hline "${version_border}")┤"
        for i in "${!names[@]}"; do
            table="${table}"$'\n'"│ $(_slack_name_cell "${name_w}" "${names[$i]}") │ $(_slack_version_cell_linked "${version_w}" "${versions[$i]}" "${urls[$i]}") │"
        done
    else
        table="${table}"$'\n'"│ $(_slack_name_cell "${name_w}" "Chart") │ $(_slack_version_cell_plain "${version_w}" "Version") │"
        table="${table}"$'\n'"├$(_slack_table_hline "${name_border}")┼$(_slack_table_hline "${version_border}")┤"
        for i in "${!names[@]}"; do
            table="${table}"$'\n'"│ $(_slack_name_cell "${name_w}" "${names[$i]}") │ $(_slack_version_cell_plain "${version_w}" "${versions[$i]}") │"
        done
    fi
    table="${table}"$'\n'"└$(_slack_table_hline "${name_border}")┴$(_slack_table_hline "${version_border}")┘"
    printf '%s' "${table}"
}

# Usage: rewrite_umbrella_dependency <chart_yaml> <dep_name> <version> <oci_repo>
# yamllint is not performed on Chart.yaml. Hence, use of yq is safe here.
rewrite_umbrella_dependency() {
    local chart_yaml="$1" dep_name="$2" version="$3" oci_repo="$4"
    local safe_chart_yaml
    if [[ ! -f "${chart_yaml}" ]]; then
        safe_chart_yaml=$(_gha_sanitize_for_message "${chart_yaml}")
        echo "::error::Chart manifest not found: ${safe_chart_yaml}" >&2
        return 1
    fi
    DEP_NAME="${dep_name}" DEP_VERSION="${version}" yq -i \
        '(.dependencies[] | select(.name == strenv(DEP_NAME))).version = strenv(DEP_VERSION)' \
        "${chart_yaml}"
    DEP_NAME="${dep_name}" DEP_REPO="${oci_repo}" yq -i \
        '(.dependencies[] | select(.name == strenv(DEP_NAME))).repository = strenv(DEP_REPO)' \
        "${chart_yaml}"
}

# Usage: rewrite_umbrella_mono_repo_dependencies <chart_yaml> <oci_repo> <component_versions_json> [skipped_file]
# Rewrite every umbrella dependency (see MONO_REPO_UMBRELLA_DEPENDENCIES)
# from its committed file:// path to a pinned oci:// reference, for every
# dependency whose owning
# component has a resolved version in component_versions_json (a JSON map
# of component name -> version, same shape as nightly-build.yaml's
# COMPONENT_VERSIONS output). A dependency whose owning component has no
# resolved version is left on its committed file:// path -- mirrors how the
# nightly build already skips packaging/publishing that component's
# sub-chart entirely when it has no release tag yet, so there is nothing to
# point the umbrella at. That's an expected, non-error state (e.g. a
# brand-new component with no release cut yet), so it's still a ::warning::
# here, not a failure -- but a raw log warning is easy to miss on an
# otherwise-green nightly run, so also record it (one "<dep_name> (<component>:
# no resolved version this run)" line per skip) to skipped_file when given,
# so a caller can surface it somewhere a human actually looks (see
# build_slack_skipped_umbrella_dependencies_summary).
rewrite_umbrella_mono_repo_dependencies() {
    local chart_yaml="$1" oci_repo="$2" component_versions_json="$3" skipped_file="${4:-}"
    local entry dep_name component version

    for entry in "${MONO_REPO_UMBRELLA_DEPENDENCIES[@]}"; do
        dep_name="${entry%%:*}"
        component="${entry#*:}"
        version=$(jq -r --arg k "${component}" '.[$k] // empty' <<<"${component_versions_json}")
        if [[ -z "${version}" ]]; then
            echo "::warning::Skipping OCI rewrite for ${dep_name} — no resolved version for ${component} this run (stays on its committed file:// path)" >&2
            if [[ -n "${skipped_file}" ]]; then
                printf '%s (%s: no resolved version this run)\n' "${dep_name}" "${component}" >> "${skipped_file}"
            fi
            continue
        fi
        rewrite_umbrella_dependency "${chart_yaml}" "${dep_name}" "${version}" "${oci_repo}"
    done
}

# Usage: chart_version_url <chart_name> <version> <repo_owner>
# Reads GH_TOKEN from environment.
chart_version_url() {
    local chart_name="$1" version="$2" repo_owner="$3"
    local gh_token="${GH_TOKEN:-}"
    local encoded_version response url

    if [[ ! "${chart_name}" =~ ^[a-zA-Z0-9._-]+$ ]]; then
        echo "::warning::Skipping GHCR package lookup for chart with invalid name; Slack link omitted" >&2
        return 0
    fi

    if [[ ! "${repo_owner}" =~ ^[a-zA-Z0-9._-]+$ ]]; then
        echo "::warning::Skipping GHCR package lookup for invalid repo owner; Slack link omitted" >&2
        return 0
    fi

    if [[ ! "${version}" =~ ^[a-zA-Z0-9._+-]+$ ]]; then
        echo "::warning::Skipping GHCR package lookup for invalid version; Slack link omitted" >&2
        return 0
    fi

    encoded_version=$(jq -rn --arg v "${version}" '$v|@uri')

    if ! response=$(curl -sf --max-time 15 \
        -H "Authorization: Bearer ${gh_token}" \
        -H "Accept: application/vnd.github+json" \
        "https://api.github.com/orgs/${repo_owner}/packages/container/charts%2F${chart_name}/versions?per_page=100"); then
        echo "::warning::Could not look up GHCR package page for chart ${chart_name}@${version} (Packages API request failed); Slack link omitted" >&2
        return 0
    fi

    url=$(jq -r --arg v "${version}" '.[] | select(.metadata.container.tags | index($v)) | .html_url' <<< "${response}" | head -1) || {
        echo "::warning::Could not parse Packages API response for chart ${chart_name}@${version}; Slack link omitted" >&2
        return 0
    }

    if [[ -z "${url}" || "${url}" == "null" ]]; then
        echo "::warning::No GHCR package page found for chart ${chart_name}@${version} (not in first 100 package versions); Slack link omitted" >&2
        return 0
    fi

    echo "${url}?tag=${encoded_version}"
}

# Usage: _osac_ui_source_from_manifest <manifest_file>
_osac_ui_source_from_manifest() {
    local manifest_file="$1"
    local chart_name version short_sha full_sha

    while read -r chart_name version short_sha full_sha; do
        if [[ "${chart_name}" == "osac-ui" && -n "${short_sha}" ]]; then
            if [[ -n "${full_sha}" ]]; then
                printf '%s (%s)' "${short_sha}" "${full_sha}"
            else
                printf '%s' "${short_sha}"
            fi
            return 0
        fi
    done < "${manifest_file}"
}

# Usage: build_slack_images_published_summary <images_file>
# Wraps images.txt's content in a fenced code block for Slack -- same
# rationale as build_slack_charts_published_summary's table: unfenced,
# Slack reflows the plain-text list into a proportional font and long
# image refs wrap awkwardly. This is the one place a nightly's exact,
# digest-pinned image references show up without downloading the run
# artifact -- the Slack message a nightly success already sends to
# everyone, rather than something you have to know to go look for.
build_slack_images_published_summary() {
    local images_file="$1"
    local content truncated last_line_boundary

    if [[ ! -f "${images_file}" ]]; then
        echo "::warning title=build_slack_images_published_summary::images.txt not found: ${images_file}" >&2
        return 0
    fi

    content=$(<"${images_file}")
    # Slack's own block.text.text limit is 3000 chars; images.txt isn't
    # expected to get anywhere near that today, but truncate defensively
    # rather than have the whole Slack API call fail on some future
    # component explosion. Cut at the last newline at or before the limit
    # (not a hard byte count) so a truncated message never ends mid-line
    # with a broken, unusable image reference.
    if (( ${#content} > 2800 )); then
        truncated="${content:0:2800}"
        last_line_boundary="${truncated%$'\n'*}"
        if [[ "${last_line_boundary}" != "${truncated}" ]]; then
            truncated="${last_line_boundary}"
        fi
        content="${truncated}"$'\n... (truncated -- see the workflow run artifact for the full list)'
    fi

    printf '*Images published:*\n```\n%s\n```' "${content}"
}

# Usage: build_slack_skipped_umbrella_dependencies_summary <skipped_file>
# Surface any umbrella dependency that stayed on its committed file:// path
# this run (no resolved release tag yet for its owning component -- see
# rewrite_umbrella_mono_repo_dependencies) in the same Slack message every
# other nightly success is already posted to, since nothing about a green
# nightly run otherwise prompts anyone to go looking for this in the raw
# job logs. Unlike build_slack_images_published_summary, a missing or empty
# skipped_file is the expected common case (every mono-repo component
# already has a release tag most nights) -- not a warning, just an empty
# string so the caller omits this Slack block entirely.
build_slack_skipped_umbrella_dependencies_summary() {
    local skipped_file="$1"
    local content

    if [[ ! -s "${skipped_file}" ]]; then
        return 0
    fi

    content=$(<"${skipped_file}")
    printf ':warning: *Umbrella dependencies still on `file://` this run (no release tag yet):*\n```\n%s\n```' "${content}"
}

# Usage: build_slack_charts_published_summary <manifest_file> <repo_owner>
# Reads GH_TOKEN from environment.
build_slack_charts_published_summary() {
    local manifest_file="$1" repo_owner="$2"
    local table ui_source

    table=$(_build_slack_charts_table "${manifest_file}" true "${repo_owner}")

    # Wrapped in a triple-backtick code fence to keep the box-drawing table
    # monospace-aligned -- unfenced, Slack renders it in a proportional font
    # and the columns don't line up (confirmed live: a real posted message
    # without the fence showed a jagged, misaligned table). The fence does
    # NOT break the <url|text> link markup used for the per-chart GHCR links
    # -- also confirmed live: an earlier fenced message still rendered the
    # linked version cell as a real, clickable, underlined link with a
    # working preview tooltip. Slack supports both at once; the previous
    # comment here assumed otherwise, which was the actual bug.
    printf '*Charts published:*\n```\n%s\n```' "${table}"

    ui_source=$(_osac_ui_source_from_manifest "${manifest_file}") || true
    if [[ -n "${ui_source}" ]]; then
        printf '\n\n*osac-ui source:* `%s` (image tag `sha-%s`)' "${ui_source}" "${ui_source%% *}"
    fi
}
