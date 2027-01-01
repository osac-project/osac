#!/usr/bin/env bash
# Tests for mirror-helm-charts.sh with a stubbed helm: no network, no registry.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=${here}/mirror-helm-charts.sh
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp}"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

# The stub serves upstream archives from $UPSTREAM and the mirror from $MIRROR,
# and logs every call to $STUB_LOG. The first $STUB_UPSTREAM_FAILS upstream
# pulls fail with a 503; $STUB_MIRROR_ERROR makes every mirror pull fail with
# something other than "not found".
mkdir -p "${tmp}/bin"
cat >"${tmp}/bin/helm" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cmd=$1; shift
echo "${cmd} $*" >>"${STUB_LOG}"
case "${cmd}" in
  pull)
    ref=$1; shift
    version="" dest=""
    while (( $# )); do
      case "$1" in
        --version) version=$2; shift 2 ;;
        -d) dest=$2; shift 2 ;;
        --repo) shift 2 ;;
        *) shift ;;
      esac
    done
    name=${ref##*/}
    if [[ "${ref}" == "oci://registry.test/charts/"* ]]; then
      if [[ -n "${STUB_MIRROR_ERROR:-}" ]]; then echo "connection reset by peer" >&2; exit 1; fi
      [[ -f "${MIRROR}/${name}-${version}.tgz" ]] || { echo "Error: ${ref}:${version}: not found" >&2; exit 1; }
      cp "${MIRROR}/${name}-${version}.tgz" "${dest}/"
    else
      n=$(cat "${STUB_STATE}/upstream-pulls" 2>/dev/null || echo 0)
      echo $(( n + 1 )) >"${STUB_STATE}/upstream-pulls"
      if (( n < ${STUB_UPSTREAM_FAILS:-0} )); then echo "503 Service Unavailable" >&2; exit 1; fi
      cp "${UPSTREAM}/${name}-${version}.tgz" "${dest}/"
    fi
    ;;
  push)
    cp "$1" "${MIRROR}/"
    ;;
  *) echo "unexpected helm ${cmd}" >&2; exit 1 ;;
esac
STUB
chmod +x "${tmp}/bin/helm"

new_case() { # resets all state; callers then seed upstream/mirror files
  rm -rf -- "${tmp}/case"
  mkdir -p "${tmp}/case/upstream" "${tmp}/case/mirror" "${tmp}/case/state"
  : >"${tmp}/case/log"
  export UPSTREAM=${tmp}/case/upstream MIRROR=${tmp}/case/mirror STUB_STATE=${tmp}/case/state STUB_LOG=${tmp}/case/log
  unset STUB_UPSTREAM_FAILS STUB_MIRROR_ERROR
}
printf 'netbox archive' >"${tmp}/netbox.tgz"
printf 'topolvm archive' >"${tmp}/topolvm.tgz"
netbox_sha=$(sha256sum "${tmp}/netbox.tgz" | cut -d' ' -f1)
topolvm_sha=$(sha256sum "${tmp}/topolvm.tgz" | cut -d' ' -f1)

write_config() { # NETBOX_SHA TOPOLVM_SHA
  cat >"${tmp}/charts.yaml" <<EOF
registry: registry.test/charts
charts:
  - name: netbox
    version: 8.3.91
    source: oci://upstream.test/netbox-chart/netbox
    sha256: $1
  - name: topolvm
    version: 17.2.0
    repo: https://charts.test/topolvm
    sha256: $2
EOF
}
seed_upstream() {
  cp "${tmp}/netbox.tgz" "${UPSTREAM}/netbox-8.3.91.tgz"
  cp "${tmp}/topolvm.tgz" "${UPSTREAM}/topolvm-17.2.0.tgz"
}
run() { # [--verify]; sets rc, out
  rc=0
  out=$(PATH="${tmp}/bin:${PATH}" MIRROR_CONFIG="${tmp}/charts.yaml" MIRROR_RETRIES=3 MIRROR_RETRY_DELAY=0 \
    "${script}" "$@" 2>&1) || rc=$?
}
pushes() { grep -c '^push ' "${STUB_LOG}" || true; }

echo "checking a missing chart is pulled, pinned and pushed"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"; seed_upstream
run
[[ ${rc} -eq 0 ]] || fail "mirroring failed: ${out}"
[[ "$(pushes)" == 2 ]] || fail "expected 2 pushes, got $(pushes)"
cmp -s "${tmp}/netbox.tgz" "${MIRROR}/netbox-8.3.91.tgz" || fail "netbox was not mirrored byte for byte"

echo "checking a chart the mirror already holds is left alone and never pulled upstream"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"
cp "${tmp}/netbox.tgz" "${MIRROR}/netbox-8.3.91.tgz"; cp "${tmp}/topolvm.tgz" "${MIRROR}/topolvm-17.2.0.tgz"
run
[[ ${rc} -eq 0 ]] || fail "re-run failed: ${out}"
[[ "$(pushes)" == 0 ]] || fail "re-run pushed ${out}"
[[ ! -f "${STUB_STATE}/upstream-pulls" ]] || fail "re-run pulled from upstream"

echo "checking a different archive in the mirror is never overwritten"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"; seed_upstream
printf 'tampered' >"${MIRROR}/netbox-8.3.91.tgz"
run
[[ ${rc} -ne 0 ]] || fail "overwrote a different archive"
grep -q 'not overwriting' <<<"${out}" || fail "no overwrite message: ${out}"
[[ "$(pushes)" == 0 ]] || fail "pushed over a different archive"
[[ "$(cat "${MIRROR}/netbox-8.3.91.tgz")" == tampered ]] || fail "the mirror's archive changed"

echo "checking an upstream archive that does not match its pin is never pushed"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"; seed_upstream
printf 'swapped upstream' >"${UPSTREAM}/netbox-8.3.91.tgz"
run
[[ ${rc} -ne 0 ]] || fail "pushed an archive that does not match its pin"
grep -q 'not pushing' <<<"${out}" || fail "no digest message: ${out}"
[[ "$(pushes)" == 0 ]] || fail "pushed before failing"

echo "checking an unexplained mirror error is not treated as 'not mirrored yet'"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"; seed_upstream
export STUB_MIRROR_ERROR=1
run
[[ ${rc} -ne 0 ]] || fail "treated a registry error as missing"
grep -q 'could not tell whether it is mirrored' <<<"${out}" || fail "no registry error message: ${out}"
[[ "$(pushes)" == 0 ]] || fail "pushed after a registry error"
[[ ! -f "${STUB_STATE}/upstream-pulls" ]] || fail "went upstream after a registry error"

echo "checking upstream downloads are retried, but not forever"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"; seed_upstream
export STUB_UPSTREAM_FAILS=2
run
[[ ${rc} -eq 0 ]] || fail "two upstream failures should be retried: ${out}"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"; seed_upstream
export STUB_UPSTREAM_FAILS=3
run
[[ ${rc} -ne 0 ]] || fail "three upstream failures should fail with 3 attempts"
grep -q 'could not pull netbox' <<<"${out}" || fail "no upstream failure message: ${out}"

echo "checking --verify passes only when the mirror serves the pinned archives"
new_case; write_config "${netbox_sha}" "${topolvm_sha}"
cp "${tmp}/netbox.tgz" "${MIRROR}/netbox-8.3.91.tgz"; cp "${tmp}/topolvm.tgz" "${MIRROR}/topolvm-17.2.0.tgz"
run --verify
[[ ${rc} -eq 0 ]] || fail "verify failed on a good mirror: ${out}"
rm -- "${MIRROR}/topolvm-17.2.0.tgz"
run --verify
[[ ${rc} -ne 0 ]] || fail "verify passed with a chart missing"
grep -q 'is not in the mirror' <<<"${out}" || fail "no missing-chart message: ${out}"
printf 'tampered' >"${MIRROR}/topolvm-17.2.0.tgz"
run --verify
[[ ${rc} -ne 0 ]] || fail "verify passed with a different archive"
[[ "$(pushes)" == 0 ]] || fail "verify must never push"

echo "checking a malformed pin is rejected"
new_case; write_config "not-a-digest" "${topolvm_sha}"; seed_upstream
run
[[ ${rc} -ne 0 ]] || fail "accepted a malformed sha256"
grep -q '64 lowercase hex' <<<"${out}" || fail "no pin message: ${out}"

echo "mirror-helm-charts tests passed"
