#!/usr/bin/env bash
###############################################################################
# run-ui-e2e.sh — Configure and run OSAC UI E2E flows
#
# Run prepare-setup-for-ui-run.sh first. This script only validates the prepared
# checkout, configures the requested flow, and runs Playwright.
###############################################################################
set -euo pipefail

OSAC_UI_BASE_URL="${OSAC_UI_BASE_URL:-}"
OSAC_API_BASE_URL="${OSAC_API_BASE_URL:-}"
OSAC_ADMIN_USERNAME="${OSAC_ADMIN_USERNAME:-admin}"
OSAC_ADMIN_PASSWORD="${OSAC_ADMIN_PASSWORD:-}"
OSAC_EXTRAVARS="${OSAC_EXTRAVARS:-}"
OSAC_CLI_PATH="${OSAC_CLI_PATH:-osac}"
OSAC_VM_FLOW_MODE="${OSAC_VM_FLOW_MODE:-full}"
OSAC_E2E_INSTANCE="${OSAC_E2E_INSTANCE:-1}"
FLOW_TAG="${OSAC_FLOW_TAG:-}"
OSAC_ALLOW_ROOT_E2E="${OSAC_ALLOW_ROOT_E2E:-false}"
OSAC_UI_DIR="${OSAC_UI_DIR:-}"
KUBECONFIG_PATH="${KUBECONFIG:-}"
unset KUBECONFIG

export IGNORE_HTTPS_ERRORS="${IGNORE_HTTPS_ERRORS:-false}"

RUN_SMOKE=false
SETUP_ONLY=true
PW_PROJECT=""
PW_TEST_PATH=""
PW_GREP=""
PW_REPORTER=""
PW_HEADED=""
PW_LIST=false
NO_DEPS=false
MODE_FLAG_SET=false
ADMIN_PASSWORD_SET=false
ADMIN_PASSWORD_FILE_SET=false
ADMIN_PASSWORD_FILE=""

if [[ "$OSAC_CLI_PATH" == osac ]] && ! command -v osac >/dev/null 2>&1 &&
  [[ -x "${HOME}/.local/bin/osac" ]]; then
  OSAC_CLI_PATH="${HOME}/.local/bin/osac"
fi

while (($# > 0)); do
  arg="$1"
  shift
  case $arg in
    --osac-ui-dir=*)    OSAC_UI_DIR="${arg#*=}" ;;
    --ignore-tls)       export IGNORE_HTTPS_ERRORS=true ;;
    --admin-user=*)     OSAC_ADMIN_USERNAME="${arg#*=}" ;;
    --admin-user)
      if (($# == 0)); then
        echo "--admin-user requires a username." >&2
        exit 1
      fi
      OSAC_ADMIN_USERNAME="$1"
      shift
      ;;
    --admin-password=*)
      OSAC_ADMIN_PASSWORD="${arg#*=}"
      ADMIN_PASSWORD_SET=true
      ;;
    --admin-password)
      if (($# == 0)); then
        echo "--admin-password requires a value." >&2
        exit 1
      fi
      OSAC_ADMIN_PASSWORD="$1"
      ADMIN_PASSWORD_SET=true
      shift
      ;;
    --admin-password-file=*)
      ADMIN_PASSWORD_FILE="${arg#*=}"
      ADMIN_PASSWORD_FILE_SET=true
      ;;
    --admin-password-file)
      if (($# == 0)) || [[ "$1" == --* ]]; then
        echo "--admin-password-file requires a path." >&2
        exit 1
      fi
      ADMIN_PASSWORD_FILE="$1"
      ADMIN_PASSWORD_FILE_SET=true
      shift
      ;;
    --instance=*)      OSAC_E2E_INSTANCE="${arg#*=}" ;;
    --instance)
      if (($# == 0)); then
        echo "--instance requires an index." >&2
        exit 1
      fi
      OSAC_E2E_INSTANCE="$1"
      shift
      ;;
    --run-smoke)        RUN_SMOKE=true; SETUP_ONLY=false ;;
    --test=*)           PW_TEST_PATH="${arg#*=}"; SETUP_ONLY=false ;;
    --project=*)        PW_PROJECT="${arg#*=}"; SETUP_ONLY=false ;;
    --grep=*)           PW_GREP="${arg#*=}" ;;
    --reporter=*)       PW_REPORTER="${arg#*=}" ;;
    --reporter)
      if (($# == 0)); then
        echo "--reporter requires a reporter name." >&2
        exit 1
      fi
      PW_REPORTER="$1"
      shift
      ;;
    --headed)           PW_HEADED="--headed"; SETUP_ONLY=false ;;
    --mode=*)           OSAC_VM_FLOW_MODE="${arg#*=}"; MODE_FLAG_SET=true ;;
    --extravars=*)      OSAC_EXTRAVARS="${arg#*=}" ;;
    --tag=*)            FLOW_TAG="${arg#*=}"; SETUP_ONLY=false ;;
    --allow-root-e2e)   OSAC_ALLOW_ROOT_E2E=true ;;
    --list)             PW_LIST=true; SETUP_ONLY=false ;;
    --no-deps)          NO_DEPS=true ;;
    --all)              PW_TEST_PATH="e2e-tests"; SETUP_ONLY=false ;;
    --help|-h)
      cat <<EOF
Usage: $0 [OPTIONS]

Run prepared OSAC UI Playwright flows. Run prepare-setup-for-ui-run.sh first.

Flow tags:
  vmaas_all  - all VMaaS flows (happy basic, resize and storage)
  vmaas_storage - VM storage UI checks with automatic prerequisite and tenant provisioning
  vmaas_full_happy_basic - complete VMaaS happy basic flow (no features, includes creation of all requires resources, create VM, delete VM and delete all pre-created resources)
  vmaas_resize - complete VM resize flow and cleanup
  create_pre-resources, delete_pre-resources, full_pre-resources - infrastructure resource group: create and delete resources requred for VM creation
  create_disk_image, delete_disk_image, full_disk_image - disk image lifecycle
  create_storage-tier, delete_storage-tier, full_storage-tier - storage tier lifecycle
  create_instance_type, delete_instance_type, full_instance_type - instance type lifecycle
  create_tenant, delete_tenant, full_tenant - tenant lifecycle
  create_catalog, delete_catalog, full_catalog - catalog lifecycle
  create_vm, delete_vm, full_vm - VM lifecycle
  create_vm_power, full_vm_power - VM Start/Stop/Restart buttons on the VM details page
  full_vm_delete_provisioning - delete the VM while it is still provisioning
  vm_create_validation - OPT-IN VM-10 create-validation suite; NOT part of
    vmaas_all: it submits rejected creates on purpose and verifies the same
    cause in the UI, the public API and the CLI. The quota journey is enabled
    by any non-empty OSAC_QUOTA_TENANT (the value is a switch, not the
    target) and zeroes the compute.vcpus quota of the run's own tenant —
    derived from extravars.yaml and --instance — during the run; it reports
    Not run without the variable. Use a fresh --instance index.
    Equivalent to --project=vmaas-vm-create-validation.
  full_vm_registration_hold - OPT-IN held VM registration flow; NOT part of vmaas_all:
    it restarts the fulfillment controller twice on the target cluster, so it must
    not share the cluster with any other run. It needs the registration-hold fixture
    binary (OSAC_REGISTRATION_HOLD_BIN), a kubeconfig that can patch the controller
    Deployment (OSAC_REGISTRATION_HOLD_KUBECONFIG or KUBECONFIG), and the explicit
    context OSAC_REGISTRATION_HOLD_CONTEXT.

create_* leaves a resource for delete_*; full_* runs the configured teardown.

Options:
  --tag=TAG              select a flow tag
  --test=PATH            pass a test-path filter to Playwright
  --project=PROJECT      select a Playwright project
  --grep=PATTERN         filter test titles
  --reporter=REPORTER    select a Playwright reporter (for example, line)
  --mode=MODE            set OSAC_VM_FLOW_MODE to create, delete, or full
  --extravars=PATH       temporarily use a VMaaS extravars.yaml
  --admin-user=USER      Keycloak admin user (default: admin)
  --admin-password=PASS  admin password (visible in process arguments)
  --admin-password-file=PATH  read the admin password from a file
  --instance=INDEX        resource-name index (default: 1)
  --headed               run with a headed browser using the prepared Xvfb
  --run-smoke            run the setup and smoke projects
  --list                 list discovered tests without executing them
  --no-deps              do not run Playwright project dependencies
  --allow-root-e2e       explicitly allow credentialed tests as root
  --osac-ui-dir=PATH     prepared osac-ui directory; auto-detected when unset
  --ignore-tls            accept untrusted TLS certificates
  --help, -h             print this help

Examples:
  bash $0 --tag=create_disk_image
  bash $0 --tag=delete_disk_image
  bash $0 --tag=full_disk_image
EOF
      exit 0
      ;;
    *) echo "Unknown option: $arg (use --help)"; exit 1 ;;
  esac
done

section() { printf '\n\e[1m== %s\e[0m\n' "$1"; }
ok()      { printf '  \e[32m✓\e[0m %s\n' "$1"; }
fail()    { printf '  \e[31m✗\e[0m %s\n' "$1" >&2; exit 1; }
info()    { printf '  → %s\n' "$1"; }

if [[ "$ADMIN_PASSWORD_FILE_SET" == true ]]; then
  [[ "$ADMIN_PASSWORD_SET" == false && -z "$OSAC_ADMIN_PASSWORD" ]] ||
    fail "Use only one admin password source."
  [[ -n "$ADMIN_PASSWORD_FILE" && -f "$ADMIN_PASSWORD_FILE" && -r "$ADMIN_PASSWORD_FILE" ]] ||
    fail "Admin password file is not readable."
  OSAC_ADMIN_PASSWORD="$(< "$ADMIN_PASSWORD_FILE")"
  [[ -n "$OSAC_ADMIN_PASSWORD" ]] || fail "Admin password file is empty."
  ADMIN_PASSWORD_SET=true
fi

[[ "$OSAC_E2E_INSTANCE" =~ ^[0-9]+$ ]] ||
  fail "--instance must be a non-negative integer."

cleanup() {
  if [[ -n ${xvfb_pid:-} ]]; then
    kill "$xvfb_pid" 2>/dev/null || true
  fi
  [[ -n ${xauth_file:-} ]] && rm -f -- "$xauth_file"
  [[ -n ${xvfb_log:-} ]] && rm -f -- "$xvfb_log"
  [[ -n ${cli_password_file:-} ]] && rm -f -- "$cli_password_file"
  [[ -n ${cli_config_dir:-} ]] && rm -rf -- "$cli_config_dir"
  [[ -n ${cli_cache_dir:-} ]] && rm -rf -- "$cli_cache_dir"
  if [[ ${extravars_linked:-false} == true ]]; then
    rm -f -- "$extravars_destination"
  fi
  if [[ -n ${extravars_backup:-} ]]; then
    mv -- "$extravars_backup" "$extravars_destination"
  elif [[ ${extravars_linked:-false} == true ]]; then
    rm -f -- "$extravars_destination"
  fi
}
trap cleanup EXIT

export_test_environment() {
  export OSAC_UI_BASE_URL OSAC_ADMIN_USERNAME OSAC_ADMIN_PASSWORD
  export OSAC_CLI_PATH OSAC_VM_FLOW_MODE OSAC_E2E_INSTANCE
}

placeholder_url() {
  case "$1" in
    *example.com*|*your-cluster*) return 0 ;;
    *) return 1 ;;
  esac
}

placeholder_username() {
  case "$1" in
    your-*|*example*|placeholder|changeme) return 0 ;;
    *) return 1 ;;
  esac
}

declare -A FLOW_CONFIG=(
  [vmaas_all]='vmaas-all-full-flows|full||false'
  [vmaas_storage]='vmaas-storage|full||false'
  [vmaas_full_happy_basic]='vmaas_full_happy_basic|full||false'
  [vmaas_resize]='vmaas-full-resize|full||false'
  [create_pre-resources]='vmaas-full-flow-pre-resource|create||false'
  [delete_pre-resources]='vmaas-full-flow-pre-resource|delete||false'
  [full_pre-resources]='vmaas-full-flow-pre-resource|full||false'
  [create_disk_image]='disk-image|create||false'
  [delete_disk_image]='disk-image|delete||false'
  [full_disk_image]='disk-image|full||false'
  [create_storage-tier]='storage-tier|create||false'
  [delete_storage-tier]='storage-tier|delete||false'
  [full_storage-tier]='storage-tier|full||false'
  [create_instance_type]='instance-type|create||false'
  [delete_instance_type]='instance-type|delete||false'
  [full_instance_type]='instance-type|full||false'
  [create_tenant]='tenant|create||false'
  [delete_tenant]='tenant|delete||false'
  [full_tenant]='tenant|full||false'
  [create_catalog]='catalog|create||false'
  [delete_catalog]='catalog|delete||false'
  [full_catalog]='catalog|full||false'
  [create_vm]='vm-flow|create||false'
  [delete_vm]='vm-flow|delete||false'
  [full_vm]='vm-flow|full||false'
  [create_vm_power]='vm-flow-power-actions|create||false'
  [full_vm_power]='vm-flow-power-actions|full||false'
  [full_vm_delete_provisioning]='vm-flow-delete-provisioning|full||false'
  [vm_create_validation]='vmaas-vm-create-validation|full||false'
  [full_vm_registration_hold]='vmaas-storage-registration-hold|full||false'
)

if [[ -n "$FLOW_TAG" ]]; then
  [[ "$FLOW_TAG" =~ ^[a-z0-9_-]+$ ]] ||
    fail "Unknown flow tag '${FLOW_TAG}'. See --help for available tags."
  [[ -n "${FLOW_CONFIG[$FLOW_TAG]+set}" ]] ||
    fail "Unknown flow tag '${FLOW_TAG}'. See --help for available tags."
  IFS='|' read -r flow_project flow_mode flow_grep flow_no_deps <<<"${FLOW_CONFIG[$FLOW_TAG]}"
  [[ -n "$PW_TEST_PATH" ]] || PW_TEST_PATH="e2e-tests/src"
  [[ -n "$PW_PROJECT" ]] || PW_PROJECT="$flow_project"
  [[ -n "$PW_GREP" ]] || PW_GREP="$flow_grep"
  [[ "$MODE_FLAG_SET" == true ]] || OSAC_VM_FLOW_MODE="$flow_mode"
  [[ "$flow_no_deps" == true ]] && NO_DEPS=true
fi

if [[ "$FLOW_TAG" == vmaas_all && "$PW_LIST" == false ]]; then
  # Storage as part of the full vmaas suite behaves like all other vmaas tests:
  # automatic tenant/prerequisite provisioning via the provider admin, per-run
  # identifiers generated by the Playwright configuration, and the LVMS tier
  # defaulted from extravars. No pre-provisioned fixture requirement.
  true
fi

if [[ "$FLOW_TAG" == full_vm_registration_hold && "$PW_LIST" == false ]]; then
  # The registration-hold flow is opt-in and never part of vmaas_all: it
  # restarts the fulfillment controller twice on the target cluster and must
  # not share that cluster with any other run. Fail fast, before any cluster
  # access, when its inputs are missing; the values themselves are never
  # printed because the kubeconfig is a credential.
  hold_bin="${OSAC_REGISTRATION_HOLD_BIN:-}"
  [[ -n "$hold_bin" && -f "$hold_bin" && -x "$hold_bin" ]] ||
    fail "Set OSAC_REGISTRATION_HOLD_BIN to an executable registration-hold fixture binary."
  hold_kubeconfig="${OSAC_REGISTRATION_HOLD_KUBECONFIG:-$KUBECONFIG_PATH}"
  [[ -n "$hold_kubeconfig" && -f "$hold_kubeconfig" ]] ||
    fail "The registration-hold flow needs a kubeconfig: set OSAC_REGISTRATION_HOLD_KUBECONFIG or KUBECONFIG."
  # KUBECONFIG was deliberately unset above. Preserve the explicitly selected
  # fixture target for Playwright, before route discovery can choose another.
  # Resolve to an absolute path first: pnpm --filter exec runs Playwright
  # from apps/playwright, and a relative kubeconfig would identify a
  # different file there.
  [[ "$hold_kubeconfig" = /* ]] || hold_kubeconfig="$PWD/$hold_kubeconfig"
  export OSAC_REGISTRATION_HOLD_KUBECONFIG="$hold_kubeconfig"
  [[ -n "${OSAC_REGISTRATION_HOLD_CONTEXT:-}" ]] ||
    fail "Set OSAC_REGISTRATION_HOLD_CONTEXT to the explicit kubeconfig context for the registration-hold fixture."
  # The journey provisions a tenant member through the identity provider,
  # exactly like the storage suite. Without these settings the spec would skip
  # itself and the run would look green without ever arming the hold, so fail
  # here instead.
  for idp_setting in OSAC_STORAGE_E2E_IDP_URL OSAC_STORAGE_E2E_IDP_ADMIN_USERNAME \
    OSAC_STORAGE_E2E_IDP_ADMIN_PASSWORD; do
    [[ -n "${!idp_setting:-}" ]] ||
      fail "The registration-hold flow provisions a tenant user: set ${idp_setting} (identity-provider settings are listed in the VM storage suite section of the e2e-tests README)."
  done
fi

[[ "$SETUP_ONLY" == false ]] || fail "Select a flow with --tag, --test, --project, or --run-smoke."

case "$OSAC_VM_FLOW_MODE" in
  create|delete|full) ;;
  *) fail "OSAC_VM_FLOW_MODE/--mode must be create, delete, or full." ;;
esac

needs_flow_setup=false
case "$PW_TEST_PATH" in
  *vmaas*|*e2e-tests*|generic|generic/*|*/generic|*/generic/*) needs_flow_setup=true ;;
esac
case "$PW_PROJECT" in
  *vmaas*|vm-flow*|tenant*|disk-image*|instance-type*|storage-tier*|catalog*)
    needs_flow_setup=true ;;
esac

need_login=true
[[ "$PW_LIST" == true && "$RUN_SMOKE" == false ]] && need_login=false

route_host=""
api_route_host=""
if command -v oc >/dev/null 2>&1; then
  oc_route_flags=(--request-timeout=10s)
  [[ "$IGNORE_HTTPS_ERRORS" == true ]] &&
    oc_route_flags+=(--insecure-skip-tls-verify=true)
  kubeconfig_candidates=()
  [[ -n "$KUBECONFIG_PATH" ]] && kubeconfig_candidates+=("$KUBECONFIG_PATH")
  kubeconfig_candidates+=(
    /home/kni/clusterconfigs/auth/kubeconfig
    /root/kubeconfig
    /root/dev-scripts/ocp/ostest/auth/kubeconfig
  )
  [[ -n "${HOME:-}" ]] && kubeconfig_candidates+=("${HOME}/.kube/config")
  # The registration-hold journey restarts the controller on exactly the
  # cluster the fixture targets. Route discovery must resolve that same
  # kubeconfig and context — never the kubeconfig's current context or an
  # ambient candidate — so the VM is created where the hold is armed and
  # binding can verify it. Without the explicit --context, a kubeconfig
  # whose current context points at another cluster would discover routes
  # there while the fixture mutates the intended one.
  if [[ "$FLOW_TAG" == full_vm_registration_hold && -n "${OSAC_REGISTRATION_HOLD_KUBECONFIG:-}" ]]; then
    kubeconfig_candidates=("$OSAC_REGISTRATION_HOLD_KUBECONFIG")
    [[ -n "${OSAC_REGISTRATION_HOLD_CONTEXT:-}" ]] &&
      oc_route_flags+=(--context "$OSAC_REGISTRATION_HOLD_CONTEXT")
  fi
  KUBECONFIG_PATH=""
  route_host=""
  api_route_host=""
  fallback_route_host=""
  fallback_api_route_host=""
  fallback_kubeconfig_path=""
  for candidate in "${kubeconfig_candidates[@]}"; do
    [[ -f "$candidate" ]] || continue
    candidate_route_host=$(KUBECONFIG="$candidate" oc "${oc_route_flags[@]}" \
      -n osac get route osac-ui -o jsonpath='{.spec.host}' 2>/dev/null || true)
    candidate_api_route_host=$(KUBECONFIG="$candidate" oc "${oc_route_flags[@]}" \
      -n osac get route fulfillment-api -o jsonpath='{.spec.host}' 2>/dev/null || true)
    if [[ -n "$candidate_route_host" ]]; then
      route_host="$candidate_route_host"
      api_route_host="$candidate_api_route_host"
      KUBECONFIG_PATH="$candidate"
      info "Using a reachable KUBECONFIG with an OSAC UI route."
      break
    fi
    if [[ -z "$fallback_route_host" ]]; then
      # The fallback derives the route from the API server, so it must
      # honor the same context selection as the get-route calls above:
      # without it, a kubeconfig whose current context points at cluster A
      # would derive cluster A's routes while the fixture targets cluster B.
      api_server=$(KUBECONFIG="$candidate" oc "${oc_route_flags[@]}" config view --minify \
        -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null || true)
      case "$api_server" in
        https://api.*)
          cluster_domain="${api_server#https://api.}"
          cluster_domain="${cluster_domain%%/*}"
          cluster_domain="${cluster_domain%:6443}"
          if [[ "$cluster_domain" == *.* ]]; then
            fallback_route_host="osac-ui-osac.apps.${cluster_domain}"
            fallback_api_route_host="$candidate_api_route_host"
            [[ -n "$fallback_api_route_host" ]] ||
              fallback_api_route_host="fulfillment-api-osac.apps.${cluster_domain}"
            fallback_kubeconfig_path="$candidate"
          fi
          ;;
      esac
    fi
  done
  if [[ -z "$route_host" && -n "$fallback_route_host" ]]; then
    route_host="$fallback_route_host"
    api_route_host="$fallback_api_route_host"
    KUBECONFIG_PATH="$fallback_kubeconfig_path"
    info "Derived OSAC routes from the kubeconfig API server."
    info "Using a KUBECONFIG with a derived OSAC UI route."
  fi
fi

if { [[ -z "$OSAC_UI_BASE_URL" ]] || placeholder_url "$OSAC_UI_BASE_URL"; } &&
  [[ -n "$route_host" ]]; then
  OSAC_UI_BASE_URL="https://${route_host}"
elif { [[ -z "$OSAC_UI_BASE_URL" ]] || placeholder_url "$OSAC_UI_BASE_URL"; }; then
  fail "Set OSAC_UI_BASE_URL, or provide a kubeconfig for a standard OSAC cluster."
fi

if [[ -z "$OSAC_API_BASE_URL" && -n "$api_route_host" ]]; then
  OSAC_API_BASE_URL="https://${api_route_host}"
fi

[[ -n "$OSAC_UI_BASE_URL" ]] && ! placeholder_url "$OSAC_UI_BASE_URL" ||
  fail "Set OSAC_UI_BASE_URL to a real UI route, or provide a working KUBECONFIG with oc installed."

case "$OSAC_UI_BASE_URL" in
  *[[:cntrl:][:space:]]*) fail "OSAC_UI_BASE_URL contains whitespace or control characters." ;;
  http://*://*|https://*://*) fail "OSAC_UI_BASE_URL is malformed." ;;
  http://*\@*|https://*\@*) fail "OSAC_UI_BASE_URL must not contain URL credentials." ;;
  *\?*|*\#*) fail "OSAC_UI_BASE_URL must not contain a query or fragment." ;;
  http://localhost|http://localhost:*|http://127.0.0.1|http://127.0.0.1:*|http://\[::1\]|http://\[::1\]:*) ;;
  http://*) fail "OSAC_UI_BASE_URL must use HTTPS except for loopback URLs." ;;
  https://*) ;;
  *) fail "OSAC_UI_BASE_URL must use an HTTP or HTTPS URL." ;;
esac

if [[ -z "$OSAC_API_BASE_URL" ]]; then
  ui_route_host="${OSAC_UI_BASE_URL#https://}"
  ui_route_host="${ui_route_host#http://}"
  ui_route_host="${ui_route_host%%/*}"
  case "$ui_route_host" in
    osac-ui-*.*)
      OSAC_API_BASE_URL="https://fulfillment-api-${ui_route_host#osac-ui-}"
      info "Derived OSAC_API_BASE_URL from the osac-ui route."
      ;;
  esac
fi

if [[ "$need_login" == true ]]; then
  [[ -n "$OSAC_ADMIN_USERNAME" ]] && ! placeholder_username "$OSAC_ADMIN_USERNAME" ||
    fail "Pass --admin-user=USER with a real Keycloak test user."
  [[ "$ADMIN_PASSWORD_SET" == true && -n "$OSAC_ADMIN_PASSWORD" ]] ||
    fail "Admin password is required. Pass --admin-password-file=PATH or --admin-password=PASSWORD."
  if (( EUID == 0 )) && [[ "$OSAC_ALLOW_ROOT_E2E" != true ]]; then
    fail "Credentialed tests refuse to run as root. Use a non-root user or --allow-root-e2e."
  fi
fi

export OSAC_UI_BASE_URL

if [[ -z "$OSAC_UI_DIR" ]]; then
  if [[ -d ./apps/playwright ]]; then
    OSAC_UI_DIR=.
  elif [[ -d ./osac-ui/apps/playwright ]]; then
    OSAC_UI_DIR=./osac-ui
  else
    fail "Cannot find prepared osac-ui. Use --osac-ui-dir=PATH."
  fi
fi
[[ -d "$OSAC_UI_DIR/apps/playwright" ]] || fail \
  "${OSAC_UI_DIR}/apps/playwright/ not found. Run prepare-setup-for-ui-run.sh first."
OSAC_UI_DIR="$(cd "$OSAC_UI_DIR" && pwd)"
pushd "$OSAC_UI_DIR" >/dev/null

command -v node >/dev/null 2>&1 || fail "Node.js is missing. Run prepare-setup-for-ui-run.sh."
command -v pnpm >/dev/null 2>&1 || fail "pnpm is missing. Run prepare-setup-for-ui-run.sh."
pnpm --filter @osac/playwright exec playwright --version >/dev/null 2>&1 ||
  fail "Playwright is not prepared. Run prepare-setup-for-ui-run.sh."

if [[ "$needs_flow_setup" == true ]]; then
  extravars_destination="${OSAC_UI_DIR}/apps/e2e-tests/extravars.yaml"
  extravars_backup=""
  extravars_linked=false
  if [[ -n "$OSAC_EXTRAVARS" ]]; then
    [[ -f "$OSAC_EXTRAVARS" ]] || fail "OSAC_EXTRAVARS does not exist: ${OSAC_EXTRAVARS}"
    source_extravars="$(cd "$(dirname "$OSAC_EXTRAVARS")" && pwd)/$(basename "$OSAC_EXTRAVARS")"
    if [[ "$source_extravars" != "$extravars_destination" ]]; then
      if [[ -e "$extravars_destination" || -L "$extravars_destination" ]]; then
        [[ -f "$extravars_destination" ]] || fail \
          "The e2e extravars destination is not a regular file: ${extravars_destination}"
        extravars_backup=$(mktemp /tmp/osac-ui-e2e-extravars.XXXXXX)
        cp -p "$extravars_destination" "$extravars_backup"
      fi
      rm -f -- "$extravars_destination"
      ln -s "$source_extravars" "$extravars_destination"
      extravars_linked=true
    fi
  fi
  [[ -f "$extravars_destination" ]] || fail \
    "Missing ${extravars_destination}. Provide --extravars=PATH."
  node --input-type=module -e '
    import { readFileSync } from "node:fs";
    import { parse } from "yaml";
    const data = parse(readFileSync(process.argv[1], "utf8"));
    for (const key of ["catalog", "instance_type", "disk_image", "storage_tier", "lifecycle_actions"]) {
      if (data?.[key] === undefined) throw new Error(`missing top-level key: ${key}`);
    }
  ' "$extravars_destination" || fail "Invalid e2e extravars: ${extravars_destination}"
  # The registration-hold flow needs the same automatically provisioned
  # storage prerequisites as vmaas_storage, so it shares this tier derivation.
  if [[ "$PW_LIST" == false && ( "$FLOW_TAG" == vmaas_all || "$FLOW_TAG" == vmaas_storage || "$FLOW_TAG" == full_vm_registration_hold ) ]]; then
    # Default the deployment's ready LVMS tier from the extravars file. The
    # per-run identifiers and fixture names are generated by the Playwright
    # configuration.
    if [[ -z "${OSAC_STORAGE_E2E_TIER:-}" ]]; then
      OSAC_STORAGE_E2E_TIER="$(node --input-type=module -e '
        import { readFileSync } from "node:fs";
        import { parse } from "yaml";
        const data = parse(readFileSync(process.argv[1], "utf8"));
        const tier = data?.storage_e2e?.tier;
        process.stdout.write(typeof tier === "string" ? tier : "");
      ' "$extravars_destination")"
      [[ -n "$OSAC_STORAGE_E2E_TIER" ]] ||
        fail "Set OSAC_STORAGE_E2E_TIER or add storage_e2e.tier to the extravars file."
      export OSAC_STORAGE_E2E_TIER
      ok "Storage LVMS tier from extravars: ${OSAC_STORAGE_E2E_TIER}"
    fi
  fi
  if [[ "$OSAC_CLI_PATH" == */* ]]; then
    [[ -x "$OSAC_CLI_PATH" ]] || fail "OSAC CLI is not executable: ${OSAC_CLI_PATH}"
  else
    command -v "$OSAC_CLI_PATH" >/dev/null 2>&1 || fail "OSAC CLI '${OSAC_CLI_PATH}' was not found."
  fi
  "$OSAC_CLI_PATH" version >/dev/null 2>&1 || fail "Unable to execute OSAC CLI '${OSAC_CLI_PATH}'."
  if [[ "$PW_LIST" == false ]]; then
    if ! timeout 20s "$OSAC_CLI_PATH" whoami >/dev/null 2>&1; then
      [[ "$need_login" == true ]] || fail "OSAC CLI is not authenticated."
      [[ -n "$OSAC_API_BASE_URL" ]] || fail \
        "OSAC CLI is not authenticated and no Fulfillment API route was found. Set OSAC_API_BASE_URL."
      cli_password_file=$(mktemp /tmp/osac-ui-e2e-cli-password.XXXXXX)
      chmod 600 "$cli_password_file"
      printf '%s' "$OSAC_ADMIN_PASSWORD" >"$cli_password_file"
      cli_config_dir=$(mktemp -d /tmp/osac-ui-e2e-cli-config.XXXXXX)
      cli_cache_dir=$(mktemp -d /tmp/osac-ui-e2e-cli-cache.XXXXXX)
      export OSAC_CONFIG="$cli_config_dir" OSAC_CACHE="$cli_cache_dir"
      cli_login_flags=(
        --flow=password
        --user="$OSAC_ADMIN_USERNAME"
        --password-file="$cli_password_file"
      )
      [[ "$IGNORE_HTTPS_ERRORS" == true ]] && cli_login_flags+=(--insecure)
      timeout 30s "$OSAC_CLI_PATH" login "$OSAC_API_BASE_URL" "${cli_login_flags[@]}" \
        >/dev/null 2>&1 || fail "OSAC CLI login failed."
      timeout 20s "$OSAC_CLI_PATH" whoami >/dev/null 2>&1 ||
        fail "OSAC CLI login completed, but authentication could not be verified."
      ok "OSAC CLI authenticated for this run"
    fi
  fi
fi

if [[ -n "$PW_HEADED" && -z ${DISPLAY:-} ]]; then
  command -v Xvfb >/dev/null 2>&1 || fail "Xvfb is missing. Run prepare-setup-for-ui-run.sh."
  command -v xauth >/dev/null 2>&1 || fail "xauth is missing. Run prepare-setup-for-ui-run.sh."
  export DISPLAY=:99
  xauth_file=$(mktemp /tmp/osac-ui-e2e-xauth.XXXXXX)
  chmod 600 "$xauth_file"
  xauth -f "$xauth_file" add "$DISPLAY" . \
    "$(od -An -N16 -tx1 /dev/urandom | tr -d '[:space:]')"
  export XAUTHORITY="$xauth_file"
  xvfb_log=$(mktemp /tmp/osac-ui-e2e-xvfb.XXXXXX.log)
  chmod 600 "$xvfb_log"
  Xvfb "$DISPLAY" -screen 0 1920x1080x24 -nolisten tcp \
    -auth "$XAUTHORITY" >"$xvfb_log" 2>&1 &
  xvfb_pid=$!
  display_socket="/tmp/.X11-unix/X${DISPLAY#:}"
  xvfb_ready=false
  for _ in {1..50}; do
    if ! kill -0 "$xvfb_pid" 2>/dev/null; then
      cat "$xvfb_log" >&2
      fail "Xvfb exited before its display became ready."
    fi
    if [[ -S "$display_socket" ]]; then
      xvfb_ready=true
      break
    fi
    sleep 0.1
  done
  if [[ "$xvfb_ready" != true ]]; then
    cat "$xvfb_log" >&2
    fail "Xvfb display was not ready within the startup timeout."
  fi
fi

HTTP_STATUS="$(curl -sk --max-time 15 --proto '=http,https' -o /dev/null \
  -w '%{http_code}' "$OSAC_UI_BASE_URL" 2>/dev/null || true)"
HTTP_STATUS="${HTTP_STATUS: -3}"
[[ "$HTTP_STATUS" =~ ^[23][0-9][0-9]$ ]] || fail "OSAC UI is not reachable."

export_test_environment
if [[ "$RUN_SMOKE" == true ]]; then
  SMOKE_ARGS=(--project=setup --project=smoke)
  [[ -n "$PW_REPORTER" ]] && SMOKE_ARGS+=(--reporter="$PW_REPORTER")
  pnpm --filter @osac/playwright exec playwright test "${SMOKE_ARGS[@]}"
fi

if [[ "$RUN_SMOKE" == true && "$PW_LIST" == false && -z "$PW_PROJECT" &&
  -z "$PW_TEST_PATH" ]]; then
  section "Smoke test complete"
  popd >/dev/null
  exit 0
fi

PW_ARGS=()
# The disruptive registration-hold journey lives only in its dedicated
# config; the default config must never be able to arm the hold.
if [[ "$FLOW_TAG" == full_vm_registration_hold ]]; then
  PW_ARGS+=(--config=playwright.registration-hold.config.ts)
fi
[[ "$NO_DEPS" == true ]] && PW_ARGS+=(--no-deps)
[[ -n "$PW_TEST_PATH" ]] && PW_ARGS+=("$PW_TEST_PATH")
[[ -n "$PW_PROJECT" ]] && PW_ARGS+=(--project="$PW_PROJECT")
[[ -n "$PW_GREP" ]] && PW_ARGS+=(-g "$PW_GREP")
[[ -n "$PW_REPORTER" ]] && PW_ARGS+=(--reporter="$PW_REPORTER")
[[ -n "$PW_HEADED" ]] && PW_ARGS+=(--headed)

section "Running OSAC UI E2E flow"
if [[ "$PW_LIST" == true ]]; then
  pnpm --filter @osac/playwright exec playwright test "${PW_ARGS[@]}" --list
else
  pnpm --filter @osac/playwright exec playwright test "${PW_ARGS[@]}"
fi

popd >/dev/null
