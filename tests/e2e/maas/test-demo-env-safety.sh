#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/maas-demo-env-test.XXXXXX")"
trap 'rm -rf -- "$TEST_ROOT"' EXIT

DEMO_DIR="${TEST_ROOT}/osac-6488-maas-demo"
mkdir -m 700 "$DEMO_DIR"
SENTINEL="${TEST_ROOT}/env-was-executed"
printf 'touch %q\n' "$SENTINEL" >"${DEMO_DIR}/demo.env"
chmod 600 "${DEMO_DIR}/demo.env"

for script_args in "demo.sh status" "run-kind.sh --invalid"; do
  read -r script arg <<<"$script_args"
  if OSAC_MAAS_DEMO_DIR="$DEMO_DIR" bash "${SCRIPT_DIR}/${script}" "$arg" >/dev/null 2>&1; then
    echo "expected ${script} to reject an unmarked demo environment" >&2
    exit 1
  fi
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

echo "Demo environment safety checks passed."
