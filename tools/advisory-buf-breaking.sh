#!/usr/bin/env bash
# Compare the current public API to a public-module snapshot of a Git commit.
# Run from the repository root with Buf, yq, and jq on PATH.
set -uo pipefail

BASE_SHA="${1:-}"
GITHUB_STEP_SUMMARY="${GITHUB_STEP_SUMMARY:-/dev/stdout}"
if [[ ! "${BASE_SHA}" =~ ^[0-9a-f]{40}$ ]]; then
  echo "**State: INCOMPLETE** — the event did not provide a full base SHA." >> "$GITHUB_STEP_SUMMARY"
  echo "::warning title=advisory-buf-breaking::INCOMPLETE: no explicit base SHA was available."
  exit 0
fi

# Use the same public-module snapshot and comparison for fixtures and CI.
if ! fixture_dir=$(mktemp -d); then
  echo "**Fixture state: INCOMPLETE** — could not create temporary Buf fixtures." >> "$GITHUB_STEP_SUMMARY"
  echo "::warning title=advisory-buf-breaking::INCOMPLETE: could not create fixture directory."
  exit 0
fi
trap 'rm -rf "${fixture_dir}"' EXIT

compare_public_api() (
  local deadline=$1 sha=$2 snapshot side
  local paths=(proto/buf.yaml proto/public)
  if git cat-file -e "${sha}:proto/buf.lock" 2>/dev/null; then
    paths+=(proto/buf.lock)
  fi
  snapshot=$(mktemp -d "${fixture_dir}/comparison.XXXXXX") || return 2
  mkdir -p "${snapshot}/base" "${snapshot}/current/proto" || return 2
  git archive "${sha}" "${paths[@]}" | tar -x -C "${snapshot}/base" || return 2
  cp -R proto/public proto/buf.yaml "${snapshot}/current/proto/" || return 2
  if [[ -f proto/buf.lock ]]; then
    cp proto/buf.lock "${snapshot}/current/proto/" || return 2
  fi
  # Preserve dependency pins and breaking rules from each side.
  # The workspace's local plugin supplies lint rules only.
  for side in base current; do
    yq -i 'del(.lint, .plugins) | .modules |= map(select(.path == "public"))' \
      "${snapshot}/${side}/proto/buf.yaml" || return 2
    yq -e '.modules | length == 1' "${snapshot}/${side}/proto/buf.yaml" >/dev/null || return 2
  done
  timeout --kill-after=10s "${deadline}" buf breaking "${snapshot}/current/proto" \
    --against "${snapshot}/base/proto" --timeout 0 --error-format=json
)

fixture_repo="${fixture_dir}/repo"
mkdir -p "${fixture_repo}/proto/public"
cat > "${fixture_repo}/proto/buf.yaml" <<'YAML'
version: v2
modules:
  - path: public
breaking:
  use:
    - FILE
YAML
cat > "${fixture_repo}/proto/public/sample.proto" <<'PROTO'
syntax = "proto3";
package advisory.fixture.v1;
message Sample {
  string id = 1;
}
PROTO
git init --quiet "${fixture_repo}"
git -C "${fixture_repo}" config user.name "Advisory fixture"
git -C "${fixture_repo}" config user.email "advisory-fixture@example.invalid"
git -C "${fixture_repo}" add proto
git -C "${fixture_repo}" commit --quiet -m "fixture baseline"
fixture_sha=$(git -C "${fixture_repo}" rev-parse HEAD)
fixture_ok=true
if ! (cd "${fixture_repo}" && compare_public_api 1m "${fixture_sha}") > "${fixture_dir}/clean.json" 2>&1; then
  fixture_ok=false
fi
sed -i 's/string id/int32 id/' "${fixture_repo}/proto/public/sample.proto"
if (cd "${fixture_repo}" && compare_public_api 1m "${fixture_sha}") > "${fixture_dir}/bad.json" 2>&1; then
  fixture_ok=false
elif ! jq -se 'length > 0 and any(.[]; .type == "FIELD_SAME_TYPE" and (.path | endswith("/public/sample.proto")))' "${fixture_dir}/bad.json" >/dev/null; then
  fixture_ok=false
fi
echo "Buf clean fixture output:"
cat "${fixture_dir}/clean.json"
echo "Buf known-bad fixture output:"
cat "${fixture_dir}/bad.json"
if [[ "${fixture_ok}" != true ]]; then
  echo "**Fixture state: INCOMPLETE** — Buf did not accept the clean sample and flag the intentional field type change." >> "$GITHUB_STEP_SUMMARY"
  echo "::warning title=advisory-buf-breaking::INCOMPLETE: fixture behavior was not verified."
else
  echo "**Fixture state: verified** — clean sample accepted; intentional field type change detected." >> "$GITHUB_STEP_SUMMARY"
fi

echo "Comparing public protobuf API against ${BASE_SHA}."
started=$SECONDS
output="${fixture_dir}/public-breaking.json"
if compare_public_api 5m "${BASE_SHA}" > "${output}" 2>&1; then
  status=0
else
  status=$?
fi
elapsed=$((SECONDS - started))
cat "${output}"
if [[ "${status}" == 0 ]]; then
  production_state="CLEAN — no public API breaking changes"
  production_count=0
elif [[ "${status}" == 124 || "${status}" == 137 ]]; then
  production_state="INCOMPLETE — buf breaking reached its 5-minute deadline"
  production_count=0
elif jq -se 'length > 0 and all(.[]; (.type | type == "string") and .type != "COMPILE" and (.path | type == "string"))' "${output}" >/dev/null; then
  count=$(jq -s 'length' "${output}")
  production_state="FINDINGS — ${count} public API breaking change(s)"
  production_count=${count}
else
  production_state="INCOMPLETE — buf breaking exited ${status} without a parseable violations report"
  production_count=0
fi
if [[ "${fixture_ok}" != true ]]; then
  echo "**State: UNVERIFIED** — fixture verification failed; production comparison result: ${production_state} against ${BASE_SHA} (${elapsed}s). Inspect the logs; no clean result is claimed." >> "$GITHUB_STEP_SUMMARY"
  echo "::warning title=advisory-buf-breaking::UNVERIFIED: fixture failed; production comparison is not trusted."
elif [[ "${status}" == 0 ]]; then
  echo "**State: clean** — no public API breaking changes against ${BASE_SHA} (${elapsed}s)." >> "$GITHUB_STEP_SUMMARY"
elif [[ "${production_state}" == FINDINGS* ]]; then
  echo "**State: FINDINGS** — ${production_count} public API breaking change(s) against ${BASE_SHA} (${elapsed}s); inspect this step's log. Advisory only." >> "$GITHUB_STEP_SUMMARY"
  echo "::warning title=advisory-buf-breaking::${production_count} public API compatibility finding(s); advisory only."
else
  echo "**State: ${production_state} (${elapsed}s).**" >> "$GITHUB_STEP_SUMMARY"
  echo "::warning title=advisory-buf-breaking::INCOMPLETE: inspect setup and command output."
fi
