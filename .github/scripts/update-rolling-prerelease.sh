#!/usr/bin/env bash
# Update the one rolling nightly pre-release of a release line (OSAC-8623).
#
# Every nightly replaces the previous night's files on the same GitHub
# pre-release and moves its tag to the nightly commit, so nightlies never
# accumulate as releases. The pre-release is never marked Latest.
#
# Inputs (environment):
#   REPO           owner/name of the repository
#   GH_TOKEN       token that may write releases and tags of REPO
#   RELEASE_LINE   X.Y; the pre-release is nightly-X.Y
#   VERSION        umbrella nightly version; osac/v<VERSION> is its tag
#   SOURCE_SHA     commit the nightly was started from
#   RUN_URL        URL of the workflow run
#   ASSET_DIR      directory whose files become the release's only files
set -euo pipefail

: "${REPO:?}" "${RELEASE_LINE:?}" "${VERSION:?}" "${SOURCE_SHA:?}"
: "${RUN_URL:?}" "${ASSET_DIR:?}"

# Everything below ends up in a tag name, an API path or release text.
[[ "${RELEASE_LINE}" =~ ^[0-9]+\.[0-9]+$ ]] || {
  echo "::error::RELEASE_LINE must look like X.Y"
  exit 1
}
[[ "${VERSION}" =~ ^[0-9A-Za-z.+-]+$ ]] || {
  echo "::error::VERSION has unexpected characters"
  exit 1
}

TAG="nightly-${RELEASE_LINE}"
UMBRELLA_TAG="osac/v${VERSION}"

shopt -s nullglob
files=("${ASSET_DIR}"/*)
shopt -u nullglob
if ((${#files[@]} == 0)); then
  echo "::error::No files to publish in ${ASSET_DIR}"
  exit 1
fi
# The umbrella package is the one file every nightly has, so its absence
# means the download of an earlier job went wrong.
[[ -s "${ASSET_DIR}/osac-${VERSION}.tgz" ]] || {
  echo "::error::osac-${VERSION}.tgz is missing from ${ASSET_DIR}"
  exit 1
}

# The commit osac/v<VERSION> points at: the one the binaries were built from
# and the chart was tested at. It is not SOURCE_SHA, which lacks the stamped
# chart versions.
ref_json="$(gh api "repos/${REPO}/git/ref/tags/${UMBRELLA_TAG}")"
object_type="$(jq -r '.object.type' <<<"${ref_json}")"
object_sha="$(jq -r '.object.sha' <<<"${ref_json}")"
if [[ "${object_type}" == "tag" ]]; then
  object_sha="$(gh api "repos/${REPO}/git/tags/${object_sha}" --jq '.object.sha')"
fi
[[ "${object_sha}" =~ ^[0-9a-f]{40}$ ]] || {
  echo "::error::Could not resolve ${UMBRELLA_TAG} to a commit"
  exit 1
}

notes="$(mktemp)"
cat >"${notes}" <<NOTES
Rolling build of the latest passing nightly on release line ${RELEASE_LINE}.
It is replaced every night, so pin nothing to this page: use a versioned
release for anything that must stay put.

| | |
| --- | --- |
| Nightly version | \`${VERSION}\` |
| Umbrella tag | \`${UMBRELLA_TAG}\` |
| Built from | ${SOURCE_SHA} |
| Updated | $(date -u +%Y-%m-%dT%H:%MZ) |
| Run | ${RUN_URL} |

**Files**

- \`osac_<os>_<arch>\` and \`fulfillment-service_<os>_<arch>\`, with a
  \`.sigstore.json\` bundle each (see the README for how to verify them).
- \`osac-${VERSION}.tgz\`, the umbrella Helm chart. The same chart is on
  \`oci://ghcr.io/osac-project/charts/osac\` at version \`${VERSION}\`.

The tag \`${TAG}\` moves to \`${UMBRELLA_TAG}\`'s commit with every nightly.
NOTES

title="Nightly ${RELEASE_LINE} (rolling)"

if gh release view "${TAG}" --repo "${REPO}" >/dev/null 2>&1; then
  exists=true
else
  exists=false
fi

if [[ "${exists}" == "false" ]]; then
  gh release create "${TAG}" --repo "${REPO}" --target "${object_sha}" \
    --title "${title}" --notes-file "${notes}" --prerelease --latest=false
fi

# Move the tag first, so the files are never attached to an old commit.
tag_err="$(mktemp)"
if tag_json="$(gh api "repos/${REPO}/git/ref/tags/${TAG}" 2>"${tag_err}")"; then
  current="$(jq -r '.object.sha' <<<"${tag_json}")"
  # An annotated tag would need a different update, but this job only ever
  # creates lightweight ones. Refuse anything else rather than guess.
  [[ "$(jq -r '.object.type' <<<"${tag_json}")" == "commit" ]] || {
    echo "::error::${TAG} is not a lightweight tag; refusing to move it"
    exit 1
  }
  if [[ "${current}" != "${object_sha}" ]]; then
    gh api -X PATCH "repos/${REPO}/git/refs/tags/${TAG}" \
      -f sha="${object_sha}" -F force=true >/dev/null
    echo "Moved ${TAG} from ${current} to ${object_sha}"
  fi
elif grep -q 'HTTP 404' "${tag_err}"; then
  gh api -X POST "repos/${REPO}/git/refs" \
    -f ref="refs/tags/${TAG}" -f sha="${object_sha}" >/dev/null
  echo "Created ${TAG} at ${object_sha}"
else
  echo "::error::Could not read ${TAG}: $(head -c 200 "${tag_err}")"
  exit 1
fi

# Upload before deleting, so the page is never empty.
gh release upload "${TAG}" --repo "${REPO}" --clobber "${files[@]}"

keep=()
for file in "${files[@]}"; do
  keep+=("${file##*/}")
done
while IFS= read -r name; do
  [[ -n "${name}" ]] || continue
  found=false
  for wanted in "${keep[@]}"; do
    [[ "${name}" == "${wanted}" ]] && found=true
  done
  if [[ "${found}" == "false" ]]; then
    gh release delete-asset "${TAG}" "${name}" --repo "${REPO}" --yes
    echo "Removed previous file ${name}"
  fi
done < <(gh release view "${TAG}" --repo "${REPO}" --json assets --jq '.assets[].name')

# The notes and title also describe the new files, so they come last.
gh release edit "${TAG}" --repo "${REPO}" --title "${title}" \
  --notes-file "${notes}" --prerelease --latest=false

echo "Updated ${TAG}: https://github.com/${REPO}/releases/tag/${TAG}" |
  tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
