#!/usr/bin/env bash
# Mirror the third-party Helm charts listed in .github/helm-mirror.yaml to our
# OCI registry; that file says why.
#
#   mirror-helm-charts.sh            pull each upstream chart, check its sha256
#                                    against the pinned one, and push it unless
#                                    the mirror already holds it
#   mirror-helm-charts.sh --verify   only check that the mirror serves every chart
#                                    with the pinned sha256. Run it without a
#                                    registry login: jobs pull anonymously.
#
# An upstream archive that does not match its pinned sha256 is never pushed, a
# mirrored version that holds a different archive is never overwritten, and an
# unexplained registry error never counts as "not mirrored yet".
#
# Environment:
#   MIRROR_CONFIG       chart list (default: ../helm-mirror.yaml)
#   MIRROR_REGISTRY     overrides `registry:` in the list (tests, local registries)
#   MIRROR_PLAIN_HTTP   non-empty: pass --plain-http to helm (local registries)
#   MIRROR_RETRIES      attempts per download (default 3)
#   MIRROR_RETRY_DELAY  seconds before the first retry, doubled each time (default 5)
set -euo pipefail

for tool in helm yq sha256sum; do
  command -v "${tool}" >/dev/null || { echo "ERROR: ${tool} is required" >&2; exit 1; }
done

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
config=${MIRROR_CONFIG:-${script_dir}/../helm-mirror.yaml}
retries=${MIRROR_RETRIES:-3}
retry_delay=${MIRROR_RETRY_DELAY:-5}
mode=mirror
case "${1:-}" in
  "") ;;
  --verify) mode=verify ;;
  *) echo "usage: $0 [--verify]" >&2; exit 2 ;;
esac

plain_http=()
[[ -z "${MIRROR_PLAIN_HTTP:-}" ]] || plain_http=(--plain-http)

log() { printf '%s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf -- "${work}"' EXIT

sha256_of() { sha256sum "$1" | cut -d' ' -f1; }

# retry_pull LOGFILE COMMAND...: run COMMAND up to ${retries} times, backing off
# between attempts, and leave the last attempt's output in LOGFILE.
retry_pull() {
  local logfile=$1 attempt=1 delay=${retry_delay}
  shift
  while :; do
    if "$@" >"${logfile}" 2>&1; then
      return 0
    fi
    if (( attempt >= retries )); then
      return 1
    fi
    log "  attempt ${attempt}/${retries} failed ($(tr '\n' ' ' <"${logfile}" | cut -c1-160)); retrying in ${delay}s"
    sleep "${delay}"
    delay=$(( delay * 2 ))
    attempt=$(( attempt + 1 ))
  done
}

# pull_upstream NAME VERSION SOURCE REPO DEST: fetch the upstream archive.
pull_upstream() {
  local name=$1 version=$2 source=$3 repo=$4 dest=$5
  mkdir -p "${dest}"
  if [[ -n "${source}" ]]; then
    retry_pull "${work}/pull.log" helm pull "${source}" --version "${version}" -d "${dest}"
  else
    retry_pull "${work}/pull.log" helm pull "${name}" --repo "${repo}" --version "${version}" -d "${dest}"
  fi || die "could not pull ${name} ${version} from upstream: $(tr '\n' ' ' <"${work}/pull.log")"
  [[ -f "${dest}/${name}-${version}.tgz" ]] || die "upstream pull of ${name} ${version} produced no ${name}-${version}.tgz"
}

# pull_mirror NAME VERSION DEST: 0 = pulled, 1 = the mirror does not have it
# (the registry says so), 2 = any other failure, which is never treated as
# "missing".
pull_mirror() {
  local name=$1 version=$2 dest=$3 attempt=1 delay=${retry_delay}
  mkdir -p "${dest}"
  while :; do
    if helm pull "oci://${registry}/${name}" --version "${version}" -d "${dest}" \
      "${plain_http[@]}" >"${work}/mirror.log" 2>&1; then
      return 0
    fi
    if grep -q -i -E 'not found|MANIFEST_UNKNOWN|NAME_UNKNOWN|404' "${work}/mirror.log"; then
      return 1
    fi
    if (( attempt >= retries )); then
      return 2
    fi
    sleep "${delay}"
    delay=$(( delay * 2 ))
    attempt=$(( attempt + 1 ))
  done
}

[[ -f "${config}" ]] || die "chart list ${config} not found"
registry=${MIRROR_REGISTRY:-$(yq -r '.registry' "${config}")}
[[ -n "${registry}" && "${registry}" != null ]] || die "no registry in ${config}"
mapfile -t rows < <(yq -r '.charts[] | [.name, (.version | tostring), (.source // ""), (.repo // ""), .sha256] | join("|")' "${config}")
(( ${#rows[@]} > 0 )) || die "${config} lists no charts"

failures=0
for row in "${rows[@]}"; do
  IFS='|' read -r name version source repo pinned <<<"${row}"
  [[ -n "${name}" && -n "${version}" ]] || die "an entry in ${config} lacks a name or version"
  [[ "${pinned}" =~ ^[0-9a-f]{64}$ ]] || die "${name}: sha256 in ${config} is not 64 lowercase hex digits"
  [[ -n "${source}" || -n "${repo}" ]] || die "${name}: needs a source or a repo in ${config}"
  [[ -z "${source}" || -z "${repo}" ]] || die "${name}: has both a source and a repo in ${config}"
  log "${name} ${version}"

  existing="${work}/mirror/${name}"
  rm -rf -- "${existing}"
  state=0
  pull_mirror "${name}" "${version}" "${existing}" || state=$?

  if [[ "${mode}" == verify ]]; then
    case "${state}" in
      0)
        actual=$(sha256_of "${existing}/${name}-${version}.tgz")
        if [[ "${actual}" == "${pinned}" ]]; then
          log "  mirror serves the pinned archive"
        else
          log "  ERROR: mirror serves sha256 ${actual}, pinned ${pinned}" >&2
          failures=$(( failures + 1 ))
        fi
        ;;
      1)
        log "  ERROR: ${registry}/${name}:${version} is not in the mirror (or is not publicly readable)" >&2
        failures=$(( failures + 1 ))
        ;;
      *)
        log "  ERROR: could not read the mirror: $(tr '\n' ' ' <"${work}/mirror.log" | cut -c1-200)" >&2
        failures=$(( failures + 1 ))
        ;;
    esac
    continue
  fi

  case "${state}" in
    0)
      actual=$(sha256_of "${existing}/${name}-${version}.tgz")
      [[ "${actual}" == "${pinned}" ]] \
        || die "${name} ${version}: the mirror holds sha256 ${actual}, but ${config} pins ${pinned}; not overwriting"
      log "  already mirrored with the pinned archive"
      continue
      ;;
    1) ;;
    *) die "${name} ${version}: could not tell whether it is mirrored: $(tr '\n' ' ' <"${work}/mirror.log" | cut -c1-200)" ;;
  esac

  upstream="${work}/upstream/${name}"
  rm -rf -- "${upstream}"
  pull_upstream "${name}" "${version}" "${source}" "${repo}" "${upstream}"
  actual=$(sha256_of "${upstream}/${name}-${version}.tgz")
  [[ "${actual}" == "${pinned}" ]] \
    || die "${name} ${version}: the upstream archive has sha256 ${actual}, but ${config} pins ${pinned}; not pushing"

  helm push "${upstream}/${name}-${version}.tgz" "oci://${registry}" "${plain_http[@]}" >"${work}/push.log" 2>&1 \
    || die "${name} ${version}: push failed: $(tr '\n' ' ' <"${work}/push.log" | cut -c1-200)"
  rm -rf -- "${work}/check"
  state=0
  pull_mirror "${name}" "${version}" "${work}/check" || state=$?
  (( state == 0 )) || die "${name} ${version}: pushed, but the mirror does not serve it back"
  [[ "$(sha256_of "${work}/check/${name}-${version}.tgz")" == "${pinned}" ]] \
    || die "${name} ${version}: the mirror serves a different archive than the one pushed"
  log "  pushed to ${registry}/${name}:${version}"
done

(( failures == 0 )) || die "${failures} chart(s) failed verification"
log "done"
