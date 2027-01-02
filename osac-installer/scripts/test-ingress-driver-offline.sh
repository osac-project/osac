#!/bin/bash
# Offline behavioral tests for the gatewayapi ingress driver wiring
# (OSAC-7866): make install-osac / uninstall-osac run against oc and helm
# STUBS only. No cluster credentials are used (KUBECONFIG is unset) and the
# stubs fail closed on unexpected subcommands.
#
# Usage: scripts/test-ingress-driver-offline.sh   (from osac-installer/)
#
# Scenarios:
#  1  helm failure        -> make install-osac fails
#  1b helm failure        -> a bridge still in its discovery loop is
#                            stopped instead of retried to its deadline
#  2  bridge failure      -> make install-osac fails with the bridge error
#                            even though helm succeeded
#  3  --set driver        -> rejected (INGRESS_DRIVER is the only source)
#  3c backslash pair      -> comma after an escaped backslash still
#                            splits assignments for the guard, like Helm
#  3d escaped comma       -> odd backslash run keeps one assignment,
#                            allowed when its key is unrelated
#  3e global mirror       -> a global.ingressDriver value differing
#                            from INGRESS_DRIVER rejected (empty is the
#                            chart's envoy default; --set-file compares
#                            the file's contents)
#  4  (removed: the installer bridge is gone, OSAC-9197)
#  5  GatewayClass missing-> fails fast with the install-infra pointer,
#                            helm never runs
#  6  custom gateway      -> preflight and helm args use the custom
#                            name/class/namespace
#  7  envoy uninstall     -> succeeds without oc on PATH
#  8  gatewayapi uninstll -> fails loudly without oc, with manual steps
#  9  gatewayapi uninstll -> removes legacy bridge slices when oc exists
# 10  envoy install       -> explicit envoy: no preflight, no cleanup
# 10z default install     -> selects gatewayapi (OSAC-9187) and fails
#                            closed when the GatewayClass is missing
# 16 gatewayapi w/o private Gateway class
#                         -> fails closed at make level, helm never runs
# 16b private Gateway class
#                         -> passed through; shared flag pinned false
# 16c values-file override
#                         -> internalSharedIngress in a values file loses
#                            to the unconditional --set flags
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

# The scenarios run the real install gate, whose chart-dependency file
# targets must already be satisfied: the stub helm fails closed on the
# repo/pull subcommands that build them. Require a prepared tree so a
# pristine checkout fails with a pointer instead of scenario noise.
for dep_dir in charts/osac-infra/charts charts/osac/charts; do
  if ! ls "$dep_dir"/*.tgz >/dev/null 2>&1; then
    echo "ERROR: no built chart dependencies in $dep_dir; run 'make helm-infra-deps && helm dependency build charts/osac/' first" >&2
    exit 1
  fi
done

WORK=$(mktemp -d /tmp/gw-driver-test.XXXXXX)
trap 'rm -rf "$WORK"' EXIT
unset KUBECONFIG

failures=0
pass()   { echo "PASS: $1"; }
fail()   { echo "FAIL: $1"; failures=$((failures + 1)); }

# ---------------------------------------------------------------- stubs
mkdir -p "$WORK/bin" "$WORK/bin-nooc"

cat > "$WORK/bin/oc" <<STUB
#!/bin/bash
echo "\$*" >> "\$GW_LOG_DIR/oc.log"
case "\$1 \$2" in
  "get ingresses.config/cluster") echo "apps.stub.cluster"; exit 0 ;;
  "get clusterversion") echo "4.22.14"; exit 0 ;;
  "get gatewayclass")
    if [ "\${OC_GWCLASS_MISSING:-}" = "1" ]; then
      echo 'Error from server (NotFound): not found' >&2; exit 1
    fi
    exit 0 ;;
esac
case "\$1" in
  get)
    if [[ "\$*" == *"get service"* ]]; then
      # The envoy-path bridge cleanup deletes a Service's bridge slice only
      # once its selector is back; OC_SVC_SELECTED=1 reports a selected
      # Service (helm restored the Envoy selector), the default reports a
      # selectorless one (helm has not touched it / failed early).
      # OC_SVC_FLIP=<n> flips the answer to selectorless after n selector
      # queries, simulating a later switch back to gatewayapi while a
      # detached cleanup watcher is still running (scenario 15e).
      if [ -n "\${OC_SVC_FLIP:-}" ]; then
        c=0; [ -f "\$GW_LOG_DIR/svc-selected-calls" ] && c=\$(cat "\$GW_LOG_DIR/svc-selected-calls" 2>/dev/null || echo 0)
        c=\$((c + 1)); echo "\$c" > "\$GW_LOG_DIR/svc-selected-calls"
        if [ "\$c" -le "\$OC_SVC_FLIP" ]; then echo "app:fulfillment-ingress-proxy"; fi
        exit 0
      fi
      if [ "\${OC_SVC_SELECTED:-}" = "1" ]; then echo "app:fulfillment-ingress-proxy"; fi
      exit 0
    fi
    if [[ "\$*" == *"endpointslices"* ]]; then
      # Readiness listing for the envoy-path legacy cleanup: name,ready per
      # line. OC_ENVOY_DELAY=<n> reports no ready endpoint for the first n
      # readiness queries and readiness afterwards, so scenarios can place
      # Envoy readiness inside the inline retry or after it (the detached
      # watcher).
      if [[ "\$*" == *"conditions.ready"* && "\$*" == *"metadata.name"* ]]; then
        n=0; [ -f "\$GW_LOG_DIR/envoy-ready-calls" ] && n=\$(cat "\$GW_LOG_DIR/envoy-ready-calls" 2>/dev/null || echo 0)
        n=\$((n + 1)); echo "\$n" > "\$GW_LOG_DIR/envoy-ready-calls"
        if [ "\$n" -gt "\${OC_ENVOY_DELAY:-0}" ]; then printf 'stub-envoy-slice,true\n'; else printf 'stub-envoy-slice,false\n'; fi
        exit 0
      fi
      # A name-listing query (the stale-slice sweep of the legacy
      # cleanup): return a name ending in -gateway, as a leftover bridge
      # slice from a pre-removal release would carry.
      echo "stub-slice-gateway"
    fi
    exit 0 ;;
  apply)
    exit 0 ;;
  delete)
    if [[ "\$*" == *"endpointslice"* ]]; then exit 0; fi
    exit 0 ;;
  create|label) exit 0 ;;
esac
echo "UNEXPECTED oc call: \$*" >&2
exit 99
STUB

cat > "$WORK/bin/helm" <<STUB
#!/bin/bash
echo "\$*" >> "\$GW_LOG_DIR/helm.log"
case "\$1" in
  version) echo "v3.17.0"; exit 0 ;;
  upgrade)
    if [ "\${HELM_EXIT:-0}" = "1" ]; then echo "stub: helm upgrade failed" >&2; exit 1; fi
    exit 0 ;;
  uninstall|template|dependency) exit 0 ;;
  get)
    if [ "\$2" = "values" ]; then
      if [ -n "\${HELM_VALUES_ERROR:-}" ]; then echo "\$HELM_VALUES_ERROR" >&2; exit 1; fi
      printf '%s\n' "\${HELM_VALUES_JSON:-\{\}}"
    fi
    exit 0 ;;
esac
echo "UNEXPECTED helm call: \$*" >&2
exit 99
STUB

chmod +x "$WORK/bin/oc" "$WORK/bin/helm"
cat > "$WORK/bin/kubectl" <<STUB
#!/bin/bash
echo "\$*" >> "\$GW_LOG_DIR/kubectl.log"
if [[ "\$*" == *"get service"* ]] && [ "\${OC_SVC_SELECTED:-}" = "1" ]; then
  echo "app:fulfillment-ingress-proxy"
fi
if [[ "\$*" == *"endpointslices"* && "\$*" == *"conditions.ready"* && "\$*" == *"metadata.name"* ]]; then
  n=0; [ -f "\$GW_LOG_DIR/envoy-ready-calls" ] && n=\$(cat "\$GW_LOG_DIR/envoy-ready-calls" 2>/dev/null || echo 0)
  n=\$((n + 1)); echo "\$n" > "\$GW_LOG_DIR/envoy-ready-calls"
  if [ "\$n" -gt "\${OC_ENVOY_DELAY:-0}" ]; then printf 'stub-envoy-slice,true\n'; else printf 'stub-envoy-slice,false\n'; fi
fi
exit 0
STUB
chmod +x "$WORK/bin/kubectl"

bash -n "$WORK/bin/oc" && bash -n "$WORK/bin/helm" || { echo "stub syntax error"; exit 1; }
cp "$WORK/bin/helm" "$WORK/bin-nooc/helm"
# The Kind CLI environment: kubectl and helm, no oc.
cp "$WORK/bin/kubectl" "$WORK/bin-nooc/kubectl"
# A controlled PATH for the no-oc scenarios: only the tools the recipes
# actually need, symlinked from the current PATH, never including a real
# oc (which may live in /usr/bin on some machines and defeat the scenario).
mkdir -p "$WORK/essentials"
# type -P, not command -v: an interactive alias (grep -> ugrep here) would
# otherwise produce a broken relative symlink and break the scenario.
for tool in bash sh env grep sed awk cat cut head tail printf sleep mkdir chmod sort make dirname basename uname date readlink ls tr; do
  tool_path=$(type -P "$tool" 2>/dev/null) && ln -sf "$tool_path" "$WORK/essentials/$tool"
done
NO_OC_PATH="$WORK/bin-nooc:$WORK/essentials"

# A digest-pinned dummy chart ref skips helm-osac-deps (whose recipe clears
# charts/osac/charts) so the test cannot disturb the working tree's built
# dependencies.
REF="stub-chart@sha256:0000000000000000000000000000000000000000000000000000000000000000"
# this stubbed, single-network harness exercises the wiring, not
# the provider-network boundary, so every gatewayapi scenario opts into the
# shared-Gateway escape hatch. The fail-closed gate itself is scenario 15.
COMMON=(PLATFORM=openshift PROFILE=vmaas-ci NS=gwtest OSAC_CHART_OCI_REF="$REF" INTERNAL_SHARED_INGRESS=true)
LICENSE="$WORK/license.zip"; echo stub-license > "$LICENSE"
# A values overlay that tries to select gatewayapi behind the installer's back
printf 'service:\n  ingress:\n    driver: gatewayapi\n' > "$WORK/gatewayapi-overlay.yaml"

# ------------------------------------------------------------- runner
# run <scenario-dir> [env VAR=...] [VAR=value...] -- make <args...>
# RUN_TIMEOUT=<seconds> (env, optional) wraps make in timeout(1) as a
# backstop so a regression that hangs a scenario fails fast instead of
# burning the bridge deadline.
# RUN_PATH=<path> (env, optional) overrides the stub PATH, e.g. to a PATH
# without oc for the Kind CLI-environment scenarios.
run_make() {
  local dir="$1"; shift
  local -a envs=()
  while [ "$1" != "--" ]; do envs+=("$1"); shift; done
  shift
  mkdir -p "$dir"
  local logdir="$dir/logs"
  mkdir -p "$logdir"
  local -a runner=(make)
  if [ -n "${RUN_TIMEOUT:-}" ]; then runner=(timeout "$RUN_TIMEOUT" make); fi
  # The gatewayAddress gate runs uv from the real PATH, which the stub
  # PATH below would hide; keep uv visible when it is installed.
  local uvdir=""
  if command -v uv >/dev/null 2>&1; then uvdir=$(dirname "$(command -v uv)"); fi
  local path="${RUN_PATH:-$WORK/bin:${uvdir:+$uvdir:}/usr/bin:/bin}"
  # RUN_CWD runs make from a different tree (scenario 14d copies the
  # installer to inject a profile-selected values file).
  (
    cd "${RUN_CWD:-.}" || exit 1
    env -u KUBECONFIG "${envs[@]}" \
      GW_LOG_DIR="$logdir" AAP_LICENSE_FILE="$LICENSE" \
      PATH="$path" \
      "${runner[@]}" "${COMMON[@]}" "$@"
  ) > "$dir/out.log" 2>&1
  echo $?
}

ok()      { [ "$1" -eq 0 ]; }
log_has() { grep -q "$2" "$1/out.log"; }
oc_has()  { grep -q "$2" "$1/logs/oc.log"; }
helm_has(){ grep -q "$2" "$1/logs/helm.log"; }
helm_not(){ ! grep -q "$2" "$1/logs/helm.log"; }

# ---------------------------------------------------------------- 1
rc=$(run_make "$WORK/s1" HELM_EXIT=1 -- install-osac INGRESS_DRIVER=gatewayapi)
if ! ok "$rc" && log_has "$WORK/s1" "stub: helm upgrade failed" && helm_has "$WORK/s1" "upgrade --install"; then
  pass "1 helm failure fails the install"
else fail "1 helm failure fails the install (rc=$rc)"; fi

# ---------------------------------------------------------------- 3
rc=$(run_make "$WORK/s3" -- install-osac EXTRA_HELM_ARGS="--set service.ingress.driver=gatewayapi")
if ! ok "$rc" && log_has "$WORK/s3" "set the ingress driver with INGRESS_DRIVER" \
   && { [ ! -f "$WORK/s3/logs/helm.log" ] || helm_not "$WORK/s3" "upgrade --install"; }; then
  pass "3 EXTRA_HELM_ARGS driver override rejected"
else fail "3 EXTRA_HELM_ARGS driver override rejected (rc=$rc)"; fi

# ---------------------------------------------------------------- 3b
rc=$(run_make "$WORK/s3b" -- install-osac EXTRA_HELM_ARGS="--set service.httpCorsAllowedOrigins[0]=https://x,service.ingress.driver=gatewayapi")
if ! ok "$rc" && log_has "$WORK/s3b" "set the ingress driver with INGRESS_DRIVER" \
   && { [ ! -f "$WORK/s3b/logs/helm.log" ] || helm_not "$WORK/s3b" "upgrade --install"; }; then
  pass "3b comma-joined driver override rejected"
else fail "3b comma-joined driver override rejected (rc=$rc)"; fi

# ---------------------------------------------------------------- 3c
# Helm consumes a backslash pair as one literal backslash, so a comma
# after an even-length run still separates assignments. Quoted
# EXTRA_HELM_ARGS preserve both backslashes, and the unquoted escaped
# dot dodges the Makefile substring check: without run-aware splitting
# the guard absorbs the comma into the first assignment and the second
# one flips the shared-ingress gate behind the installer's back.
rc=$(run_make "$WORK/s3c" -- install-osac EXTRA_HELM_ARGS="--set 'service.aiGrid.git.branch=release\\\\,'service.ingress.gatewayapi\\.internalSharedIngress=true")
if ! ok "$rc" && log_has "$WORK/s3c" "EXTRA_HELM_ARGS cannot assign" \
   && { [ ! -f "$WORK/s3c/logs/helm.log" ] || helm_not "$WORK/s3c" "upgrade --install"; }; then
  pass "3c backslash-pair comma split exposes hidden gatewayapi override"
else fail "3c backslash-pair comma split exposes hidden gatewayapi override (rc=$rc)"; fi

# ---------------------------------------------------------------- 3d
# An odd-length backslash run escapes the comma for Helm too, so the
# assignment stays one and an unrelated key with a literal comma in its
# value remains allowed.
rc=$(run_make "$WORK/s3d" -- install-osac EXTRA_HELM_ARGS="--set 'service.aiGrid.git.branch=release\\,patch'")
if ok "$rc"; then
  pass "3d odd-run escaped comma stays one allowed assignment"
else fail "3d odd-run escaped comma stays one allowed assignment (rc=$rc)"; fi

# ---------------------------------------------------------------- 3e
# The global driver mirror feeds the hook and AAP dial-URL template, so
# an EXTRA value differing from the rendered driver dials a topology the
# chart did not render.
rc=$(run_make "$WORK/s3e" -- install-osac INGRESS_DRIVER=gatewayapi EXTRA_HELM_ARGS="--set global.ingressDriver=envoy")
if ! ok "$rc" && log_has "$WORK/s3e" "the global driver mirror must match INGRESS_DRIVER" \
   && { [ ! -f "$WORK/s3e/logs/helm.log" ] || helm_not "$WORK/s3e" "upgrade --install"; }; then
  pass "3e global driver mirror differing from INGRESS_DRIVER rejected"
else fail "3e global driver mirror differing from INGRESS_DRIVER rejected (rc=$rc)"; fi

# An empty mirror value means the helper's envoy default, which cannot
# match the flipped gatewayapi default: rejected exactly like the explicit
# gatewayapi case (the metering IT targets pin their driver instead).
rc=$(run_make "$WORK/s3f" -- install-osac EXTRA_HELM_ARGS="--set global.ingressDriver=")
if ! ok "$rc" && log_has "$WORK/s3f" "the global driver mirror must match INGRESS_DRIVER"; then
  pass "3f empty global driver mirror rejected with the default driver"
else fail "3f empty global driver mirror rejected with the default driver (rc=$rc)"; fi

# The same empty value against gatewayapi would flip the dial URL back
# to the internal listener, so it is rejected too.
rc=$(run_make "$WORK/s3g" -- install-osac INGRESS_DRIVER=gatewayapi EXTRA_HELM_ARGS="--set global.ingressDriver=")
if ! ok "$rc" && log_has "$WORK/s3g" "the global driver mirror must match INGRESS_DRIVER"; then
  pass "3g empty global driver mirror rejected with INGRESS_DRIVER=gatewayapi"
else fail "3g empty global driver mirror rejected with INGRESS_DRIVER=gatewayapi (rc=$rc)"; fi

# ---------------------------------------------------------------- 3h
# --set-file loads the file's contents as the value, so a file holding
# exactly the rendered driver is a matching override, and one holding
# anything else is a mismatch.
printf 'gatewayapi' > "$WORK/driver-match"
rc=$(run_make "$WORK/s3h" -- install-osac INGRESS_DRIVER=gatewayapi EXTRA_HELM_ARGS="--set-file global.ingressDriver=$WORK/driver-match")
if ok "$rc"; then
  pass "3h file-backed driver matching INGRESS_DRIVER allowed"
else fail "3h file-backed driver matching INGRESS_DRIVER allowed (rc=$rc)"; fi

printf 'envoy' > "$WORK/driver-mismatch"
rc=$(run_make "$WORK/s3i" -- install-osac INGRESS_DRIVER=gatewayapi EXTRA_HELM_ARGS="--set-file global.ingressDriver=$WORK/driver-mismatch")
if ! ok "$rc" && log_has "$WORK/s3i" "the global driver mirror must match INGRESS_DRIVER"; then
  pass "3i file-backed driver differing from INGRESS_DRIVER rejected"
else fail "3i file-backed driver differing from INGRESS_DRIVER rejected (rc=$rc)"; fi

# ---------------------------------------------------------------- 5
rc=$(run_make "$WORK/s5" OC_GWCLASS_MISSING=1 -- install-osac INGRESS_DRIVER=gatewayapi)
if ! ok "$rc" && log_has "$WORK/s5" "run install-infra with gatewayapi.enabled=true" \
   && helm_not "$WORK/s5" "upgrade --install"; then
  pass "5 missing GatewayClass fails fast, helm never runs"
else fail "5 missing GatewayClass fails fast, helm never runs (rc=$rc)"; fi

# ---------------------------------------------------------------- 6
rc=$(run_make "$WORK/s6" -- install-osac INGRESS_DRIVER=gatewayapi \
      GATEWAY_NAME=custom-gw GATEWAY_CLASS_NAME=custom-class GATEWAY_NAMESPACE=custom-ns)
if ok "$rc" && oc_has "$WORK/s6" "get gatewayclass custom-class" \
   && helm_has "$WORK/s6" "gatewayName=custom-gw" \
   && helm_has "$WORK/s6" "gatewayClassName=custom-class" \
   && helm_has "$WORK/s6" "gatewayNamespace=custom-ns"; then
  pass "6 custom gateway settings reach preflight and helm"
else fail "6 custom gateway settings reach preflight and helm (rc=$rc)"; fi

# ---------------------------------------------------------------- 7-9
uninstall_rc() { # <dir> <values-json> <path>
  local dir="$1" values="$2" path="$3"
  mkdir -p "$dir/logs"
  env -u KUBECONFIG GW_LOG_DIR="$dir/logs" HELM_VALUES_JSON="$values" \
    HELM_VALUES_ERROR="${HELM_VALUES_ERROR:-}" \
    PATH="$path" make uninstall-osac PLATFORM=openshift PROFILE=vmaas-ci NS=gwtest \
    > "$dir/out.log" 2>&1
  echo $?
}

rc=$(uninstall_rc "$WORK/s7" '{"ingress":{"driver":"envoy"}}' "$NO_OC_PATH")
if ok "$rc"; then pass "7 envoy uninstall succeeds without oc"; else fail "7 envoy uninstall succeeds without oc (rc=$rc)"; fi

rc=$(uninstall_rc "$WORK/s8" '{"ingress":{"driver":"gatewayapi"}}' "$NO_OC_PATH")
if ok "$rc" && grep -q "delete endpointslice.*fulfillment-api-gateway" "$WORK/s8/logs/kubectl.log"; then
  pass "8 gatewayapi uninstall without oc removes bridge slices with kubectl"
else fail "8 gatewayapi uninstall without oc removes bridge slices with kubectl (rc=$rc)"; fi

# ---------------------------------------------------------------- 8b
# Without oc AND kubectl the cleanup cannot run: fail with manual steps.
mkdir -p "$WORK/bin-neither"
cp "$WORK/bin-nooc/helm" "$WORK/bin-neither/helm"
rc=$(uninstall_rc "$WORK/s8b" '{"ingress":{"driver":"gatewayapi"}}' "$WORK/bin-neither:$WORK/essentials")
if ! ok "$rc" && grep -q "neither oc nor kubectl is available" "$WORK/s8b/out.log" \
   && grep -q "oc delete endpointslice" "$WORK/s8b/out.log"; then
  pass "8b gatewayapi uninstall without oc or kubectl fails with manual steps"
else fail "8b gatewayapi uninstall without oc or kubectl fails with manual steps (rc=$rc)"; fi

rc=$(uninstall_rc "$WORK/s9" '{"ingress":{"driver":"gatewayapi"}}' "$WORK/bin:/usr/bin:/bin")
if ok "$rc" && grep -q "delete endpointslice.*fulfillment-api-gateway" "$WORK/s9/logs/oc.log"; then
  pass "9 gatewayapi uninstall removes bridge slices with oc"
else fail "9 gatewayapi uninstall removes bridge slices with oc (rc=$rc)"; fi

# ---------------------------------------------------------------- 9b
export HELM_VALUES_ERROR="Error: Kubernetes cluster unreachable"
rc=$(uninstall_rc "$WORK/s9b" '' "$WORK/bin:/usr/bin:/bin")
unset HELM_VALUES_ERROR
if ! ok "$rc"; then pass "9b uninstall fails on a values lookup error"; else fail "9b uninstall fails on a values lookup error (rc=$rc)"; fi

# ---------------------------------------------------------------- 9c
# A missing release must not stop the uninstall (regression: errexit ended
# the recipe at the lookup before the missing-release branch could run).
export HELM_VALUES_ERROR="Error: release: not found"
rc=$(uninstall_rc "$WORK/s9c" '' "$WORK/bin:/usr/bin:/bin")
unset HELM_VALUES_ERROR
if ok "$rc"; then pass "9c uninstall succeeds when no release exists"; else fail "9c uninstall succeeds when no release exists (rc=$rc)"; fi

# ---------------------------------------------------------------- 10
rc=$(run_make "$WORK/s10" -- install-osac INGRESS_DRIVER=envoy)
if ok "$rc" && ! grep -q "get endpointslices" "$WORK/s10/logs/oc.log" \
   && ! grep -q "get gatewayclass" "$WORK/s10/logs/oc.log" \
   && ! grep -q "Bridge EndpointSlices" "$WORK/s10/out.log"; then
  pass "10 explicit envoy install runs no preflight or legacy cleanup"
else fail "10 explicit envoy install runs no preflight or legacy cleanup (rc=$rc)"; fi

# ---------------------------------------------------------------- 10z
# The default driver is gatewayapi (OSAC-9187): an install with no
# INGRESS_DRIVER runs the GatewayClass preflight and fails closed when
# the class is missing.
rc=$(run_make "$WORK/s10z" OC_GWCLASS_MISSING=1 -- install-osac)
if ! ok "$rc" && log_has "$WORK/s10z" "run install-infra with gatewayapi.enabled=true" \
   && helm_not "$WORK/s10z" "upgrade --install"; then
  pass "10z default install selects gatewayapi (preflight fails closed)"
else fail "10z default install selects gatewayapi (preflight fails closed) (rc=$rc)"; fi

# ---------------------------------------------------------------- 10c
# Switching to envoy must remove the installer-owned bridge slices, but
# only after helm restored the Services' Envoy selectors (OC_SVC_SELECTED).
# On OpenShift the cleanup uses oc (kubectl is not in the documented
# OpenShift prerequisites), so the delete must reach oc.log and never
# kubectl.log.
rc=$(run_make "$WORK/s10c" OC_SVC_SELECTED=1 -- install-osac INGRESS_DRIVER=envoy)
if ok "$rc" && grep -q "delete endpointslice -n gwtest fulfillment-api-gateway" "$WORK/s10c/logs/oc.log" 2>/dev/null \
   && grep -q "delete endpointslice -n gwtest fulfillment-internal-api-gateway" "$WORK/s10c/logs/oc.log" 2>/dev/null \
   && { [ ! -f "$WORK/s10c/logs/kubectl.log" ] || ! grep -q "delete endpointslice" "$WORK/s10c/logs/kubectl.log"; }; then
  pass "10c envoy install removes stale bridge slices via oc on OpenShift"
else fail "10c envoy install removes stale bridge slices via oc on OpenShift (rc=$rc)"; fi

# ---------------------------------------------------------------- 10d
# Regression: the envoy install path runs no bridge or GatewayClass
# preflight (no endpointslice discovery, no gatewayclass lookup, no bridge
# apply); the CI helm-unit suite caught an oc call here on 2776d7fd. The
# driver-switch cleanup delete is expected in oc.log (10c).
rc=$(run_make "$WORK/s10d" -- install-osac INGRESS_DRIVER=envoy)
if ok "$rc" && ! grep -qE "^get endpointslices|^get gatewayclass" "$WORK/s10d/logs/oc.log" 2>/dev/null \
   && ! grep -q "Bridge EndpointSlices" "$WORK/s10d/out.log"; then
  pass "10d envoy install runs no preflight"
else fail "10d envoy install runs no preflight (rc=$rc)"; fi

# ---------------------------------------------------------------- 10e
# The Kind CLI environment (kubectl and helm, no oc) must complete the
# envoy cleanup through kubectl: the Kind platform branch may not grow an
# oc dependency. PLATFORM/PROFILE are overridden after COMMON so the last
# assignment wins.
rc=$(RUN_PATH="$NO_OC_PATH" run_make "$WORK/s10e" OC_SVC_SELECTED=1 -- install-osac INGRESS_DRIVER=envoy PLATFORM=kind PROFILE=dev)
if ok "$rc" && grep -q "delete endpointslice -n gwtest fulfillment-api-gateway" "$WORK/s10e/logs/kubectl.log" 2>/dev/null \
   && grep -q "delete endpointslice -n gwtest fulfillment-internal-api-gateway" "$WORK/s10e/logs/kubectl.log" 2>/dev/null \
   && grep -q -- "--context kind-" "$WORK/s10e/logs/kubectl.log" 2>/dev/null \
   && grep -q -- "--kubeconfig" "$WORK/s10e/logs/kubectl.log" 2>/dev/null; then
  pass "10e kind envoy cleanup uses kubectl without oc, on the kind target"
else fail "10e kind envoy cleanup uses kubectl without oc, on the kind target (rc=$rc)"; fi

# ---------------------------------------------------------------- 10b
# An instance-values overlay selecting gatewayapi must not beat the
# installer: an explicit INGRESS_DRIVER=envoy still forces envoy in the
# helm arguments, so the chart and the installer cannot disagree.
rc=$(run_make "$WORK/s10b" INSTANCE_VALUES_EXTRA="-f $WORK/gatewayapi-overlay.yaml" -- install-osac INGRESS_DRIVER=envoy)
if ok "$rc" && helm_has "$WORK/s10b" "service.ingress.driver=envoy" \
   && helm_not "$WORK/s10b" "service.ingress.driver=gatewayapi" \
   && ! grep -q "get endpointslices" "$WORK/s10b/logs/oc.log"; then
  pass "10b values-overlay driver cannot override INGRESS_DRIVER"
else fail "10b values-overlay driver cannot override INGRESS_DRIVER (rc=$rc)"; fi

# ---------------------------------------------------------------- 12
# The Service Mesh exclusion check in the GatewayClass wait hook: only the
# Subscription package name (spec.name) may trigger it, and a failed query
# must not read as a clean list.
HOOK="charts/osac-infra/files/hooks/wait-cio-gatewayclass.sh"
hook_run() { # <dir> <spec-name-lines | "fail">
  local dir="$1"; mkdir -p "$dir"
  cat > "$dir/oc" <<'HOOKSTUB'
#!/bin/bash
case "$1 $2" in
  "get subscription")
    if [ "${HOOK_SUBS:-}" = "fail" ]; then
      echo 'Error from server (Forbidden): stub' >&2; exit 1
    fi
    # JSONPath-aware: a query that also asks for metadata.name gets the
    # old shape (object name + package name per line), so a regression
    # back to matching the object name trips the check; a spec.name-only
    # query gets the package names alone.
    if [[ "$*" == *"metadata.name"* ]]; then
      printf 'servicemesh-audit %s\n' "${HOOK_SUBS:-}"
    else
      printf '%s\n' "${HOOK_SUBS:-}"
    fi
    exit 0 ;;
  "get gatewayclass")
    echo 'Accepted=True ControllerInstalled=True '
    exit 0 ;;
esac
echo "UNEXPECTED oc call: $*" >&2; exit 99
HOOKSTUB
  chmod +x "$dir/oc"
  env GATEWAYCLASS_NAME=gw-stub TIMEOUT_SECONDS=30 HOOK_SUBS="$2" \
    PATH="$dir:/usr/bin:/bin" bash "$HOOK" > "$dir/out.log" 2>&1
  echo $?
}

rc=$(hook_run "$WORK/s12a" "local-gateway-operator
servicemesh-operator")
if [ "$rc" -ne 0 ] && grep -q "a Service Mesh Subscription exists" "$WORK/s12a/out.log"; then
  pass "12a Service Mesh package in spec.name fails the hook"
else fail "12a Service Mesh package in spec.name fails the hook (rc=$rc)"; fi

# A Subscription whose object name looks like Service Mesh but whose
# package (spec.name) is unrelated must not trip the check.
rc=$(hook_run "$WORK/s12b" "local-storage-operator")
if [ "$rc" -eq 0 ] && grep -q "Accepted and its controller is installed" "$WORK/s12b/out.log"; then
  pass "12b unrelated package with a Service Mesh-looking object name passes"
else fail "12b unrelated package with a Service Mesh-looking object name passes (rc=$rc)"; fi

rc=$(hook_run "$WORK/s12c" "fail")
if [ "$rc" -ne 0 ] && grep -q "could not list Subscriptions" "$WORK/s12c/out.log" \
   && grep -q "Forbidden" "$WORK/s12c/out.log"; then
  pass "12c failed Subscription query fails the hook with the error"
else fail "12c failed Subscription query fails the hook with the error (rc=$rc)"; fi

# ---------------------------------------------------------------- 13
# The INGRESS_DRIVER gate must reject empty and multiword values with the
# clear Make error: filter treated both as valid and they reached
# --set service.ingress.driver=.
rc=$(run_make "$WORK/s13a" INGRESS_DRIVER= -- install-osac)
if ! ok "$rc" && log_has "$WORK/s13a" "INGRESS_DRIVER must be envoy or gatewayapi"; then
  pass "13a empty INGRESS_DRIVER rejected"
else fail "13a empty INGRESS_DRIVER rejected (rc=$rc)"; fi

rc=$(run_make "$WORK/s13b" INGRESS_DRIVER="envoy gatewayapi" -- install-osac)
if ! ok "$rc" && log_has "$WORK/s13b" "INGRESS_DRIVER must be envoy or gatewayapi"; then
  pass "13b multiword INGRESS_DRIVER rejected"
else fail "13b multiword INGRESS_DRIVER rejected (rc=$rc)"; fi

# ------------------------------------------------------- 16
# gatewayapi without the private Gateway class and without the
# shared-ingress escape hatch fails closed at make level, before helm.
# INTERNAL_SHARED_INGRESS= rides the make command line (after COMMON) so
# the last assignment wins and overrides the COMMON default to empty.
rc=$(run_make "$WORK/s16" -- install-osac INGRESS_DRIVER=gatewayapi INTERNAL_SHARED_INGRESS=)
if ! ok "$rc" && log_has "$WORK/s16" "requires INTERNAL_GATEWAY_CLASS_NAME" \
   && { [ ! -f "$WORK/s16/logs/helm.log" ] || helm_not "$WORK/s16" "upgrade --install"; }; then
  pass "16 gatewayapi without a private Gateway class fails closed"
else fail "16 gatewayapi without a private Gateway class fails closed (rc=$rc)"; fi

# The same install passes when the class is provided, and the class
# reaches the service chart's values.
rc=$(run_make "$WORK/s16b" -- install-osac INGRESS_DRIVER=gatewayapi INTERNAL_GATEWAY_CLASS_NAME=stub-private-class INTERNAL_SHARED_INGRESS=)
if ok "$rc" && helm_has "$WORK/s16b" "internalGateway.gatewayClassName=stub-private-class" \
   && helm_has "$WORK/s16b" "internalSharedIngress=false"; then
  pass "16b private Gateway class passed through, shared flag pinned false"
else fail "16b private Gateway class passed through, shared flag pinned false (rc=$rc)"; fi

# A values file trying to enable the shared-ingress escape hatch behind the
# gate cannot win: the --set flags are unconditional and take precedence.
printf 'service:\n  ingress:\n    gatewayapi:\n      internalSharedIngress: true\n' > "$WORK/shared-escape.yaml"
rc=$(run_make "$WORK/s16c" -- install-osac INGRESS_DRIVER=gatewayapi INTERNAL_GATEWAY_CLASS_NAME=stub-private-class INTERNAL_SHARED_INGRESS= INSTANCE_VALUES_EXTRA="-f $WORK/shared-escape.yaml")
if ok "$rc" && helm_has "$WORK/s16c" "internalSharedIngress=false" \
   && helm_not "$WORK/s16c" "internalSharedIngress=true"; then
  pass "16c values-file shared-ingress override loses to --set"
else fail "16c values-file shared-ingress override loses to --set (rc=$rc)"; fi

echo
if [ "$failures" -eq 0 ]; then
  echo "ALL SCENARIOS PASSED"
  exit 0
fi
echo "$failures SCENARIO(S) FAILED"
exit 1
