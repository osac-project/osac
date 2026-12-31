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
#  4  gatewayAddress      -> rejected with the installer bridge enabled
#  5  GatewayClass missing-> fails fast with the install-infra pointer,
#                            helm never runs
#  6  custom gateway      -> preflight, helm args and bridge discovery all
#                            use the custom name/class/namespace
#  7  envoy uninstall     -> succeeds without oc on PATH
#  8  gatewayapi uninstll -> fails loudly without oc, with manual steps
#  9  gatewayapi uninstll -> removes the bridge slices when oc exists
# 10  envoy install       -> no bridge, no GatewayClass preflight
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
      # Discovery snapshot: ready,terminating,addresses per line, matching
      # the bridge's single-query jsonpath (comma fields so an absent
      # terminating condition keeps its position; the second line omits
      # it). With OC_BRIDGE_STALL=1 the query succeeds but reports no
      # ready addresses, so the bridge parks in its discovery retry loop
      # (scenario 1b): only a kill from the installer recipe can end it.
      # With OC_SWEEP_FAIL=1 the query fails once the bridge has applied
      # its slices (scenario 11): the post-apply verification must not
      # report a failed query as a clean sweep.
      if [ "\${OC_SWEEP_FAIL:-}" = "1" ] && [ -f "\$GW_LOG_DIR/bridge-applied" ]; then
        echo 'Error from server (Forbidden): stub' >&2; exit 1
      fi
      if [[ "\$*" == *"conditions.ready"* && "\$*" == *"metadata.name"* ]]; then
        # Readiness listing for the envoy-path cleanup: name,ready per line.
        # OC_ENVOY_DELAY=<n> reports no ready endpoint for the first n
        # readiness queries and readiness afterwards, so scenarios can
        # place Envoy readiness inside the inline retry or after it (the
        # detached watcher).
        n=0; [ -f "\$GW_LOG_DIR/envoy-ready-calls" ] && n=\$(cat "\$GW_LOG_DIR/envoy-ready-calls" 2>/dev/null || echo 0)
        n=\$((n + 1)); echo "\$n" > "\$GW_LOG_DIR/envoy-ready-calls"
        if [ "\$n" -gt "\${OC_ENVOY_DELAY:-0}" ]; then printf 'stub-envoy-slice,true\n'; else printf 'stub-envoy-slice,false\n'; fi
        exit 0
      fi
      if [[ "\$*" == *"conditions.ready"* ]]; then
        if [ "\${OC_BRIDGE_STALL:-}" != "1" ]; then printf 'true,false,10.10.10.10\ntrue,,10.10.10.11\n'; fi
      else
        # A name-listing query (stale cleanup, post-apply sweep): return a
        # name ending in -gateway so the bridge's own-name exclusion filters
        # it, as a real bridge slice would be.
        echo "stub-slice-gateway"
      fi
    fi
    exit 0 ;;
  apply)
    input=\$(cat)
    if printf '%s' "\$input" | grep -q EndpointSlice; then
      touch "\$GW_LOG_DIR/bridge-applied"
      printf '%s\n' "\$input" >> "\$GW_LOG_DIR/applies.log"
    fi
    if [ "\${OC_APPLY_FAIL:-}" = "1" ] && printf '%s' "\$input" | grep -q EndpointSlice; then
      echo "stub: endpointslice apply rejected" >> "\$GW_LOG_DIR/oc.log"
      exit 1
    fi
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

# ---------------------------------------------------------------- 1b
# Helm failing while the bridge is still discovering must stop the bridge
# instead of letting its retry loop run to the 1800s deadline (~30 wasted
# minutes). The stalled stub keeps the bridge in its discovery loop; only
# the recipe's kill can end the install promptly.
start=$SECONDS
rc=$(RUN_TIMEOUT=90 run_make "$WORK/s1b" HELM_EXIT=1 OC_BRIDGE_STALL=1 -- install-osac INGRESS_DRIVER=gatewayapi)
elapsed=$((SECONDS - start))
if ! ok "$rc" && [ "$rc" -ne 124 ] \
   && log_has "$WORK/s1b" "stopping the gateway bridge discovery loop" \
   && [ "$elapsed" -lt 60 ]; then
  pass "1b helm failure stops a still-discovering bridge (${elapsed}s)"
else fail "1b helm failure stops a still-discovering bridge (rc=$rc, ${elapsed}s)"; fi

# ---------------------------------------------------------------- 2
rc=$(run_make "$WORK/s2" OC_APPLY_FAIL=1 -- install-osac INGRESS_DRIVER=gatewayapi)
if ! ok "$rc" && helm_has "$WORK/s2" "upgrade --install" \
   && log_has "$WORK/s2" "the gateway bridge failed" \
   && oc_has "$WORK/s2" "endpointslice apply rejected"; then
  pass "2 bridge failure fails the install despite helm success"
else fail "2 bridge failure fails the install despite helm success (rc=$rc)"; fi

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

# An empty mirror value is the chart's envoy default; the metering
# integration targets pass it with the default driver and must keep working.
rc=$(run_make "$WORK/s3f" -- install-osac EXTRA_HELM_ARGS="--set global.ingressDriver=")
if ok "$rc"; then
  pass "3f empty global driver mirror allowed with the default driver"
else fail "3f empty global driver mirror allowed with the default driver (rc=$rc)"; fi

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

# ---------------------------------------------------------------- 4
rc=$(run_make "$WORK/s4" -- install-osac INGRESS_DRIVER=gatewayapi EXTRA_HELM_ARGS="--set service.ingress.gatewayapi.gatewayAddress=1.2.3.4")
if ! ok "$rc" && log_has "$WORK/s4" "gatewayAddress"; then
  pass "4 gatewayAddress with installer bridge rejected"
else fail "4 gatewayAddress with installer bridge rejected (rc=$rc)"; fi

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
   && helm_has "$WORK/s6" "gatewayNamespace=custom-ns" \
   && oc_has "$WORK/s6" "service-name=custom-gw-custom-class" \
   && oc_has "$WORK/s6" "get endpointslices -n custom-ns" \
   && grep -q "10.10.10.10" "$WORK/s6/logs/applies.log" 2>/dev/null \
   && grep -q "10.10.10.11" "$WORK/s6/logs/applies.log" 2>/dev/null \
   && [ "$(grep -c "kind: EndpointSlice" "$WORK/s6/logs/applies.log" 2>/dev/null || echo 0)" -ge 4 ]; then
  pass "6 custom gateway settings reach preflight, helm and the bridge"
else fail "6 custom gateway settings reach preflight, helm and the bridge (rc=$rc)"; fi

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
rc=$(run_make "$WORK/s10" -- install-osac)
if ok "$rc" && ! grep -q "get endpointslices" "$WORK/s10/logs/oc.log" \
   && ! grep -q "get gatewayclass" "$WORK/s10/logs/oc.log" \
   && ! grep -q "Bridge EndpointSlices" "$WORK/s10/out.log"; then
  pass "10 default envoy install runs no bridge or preflight"
else fail "10 default envoy install runs no bridge or preflight (rc=$rc)"; fi

# ---------------------------------------------------------------- 10c
# Switching to envoy must remove the installer-owned bridge slices, but
# only after helm restored the Services' Envoy selectors (OC_SVC_SELECTED).
# On OpenShift the cleanup uses oc (kubectl is not in the documented
# OpenShift prerequisites), so the delete must reach oc.log and never
# kubectl.log.
rc=$(run_make "$WORK/s10c" OC_SVC_SELECTED=1 -- install-osac)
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
rc=$(run_make "$WORK/s10d" -- install-osac)
if ok "$rc" && ! grep -qE "^get endpointslices|^get gatewayclass" "$WORK/s10d/logs/oc.log" 2>/dev/null \
   && ! grep -q "Bridge EndpointSlices" "$WORK/s10d/out.log"; then
  pass "10d envoy install runs no bridge or preflight"
else fail "10d envoy install runs no bridge or preflight (rc=$rc)"; fi

# ---------------------------------------------------------------- 10e
# The Kind CLI environment (kubectl and helm, no oc) must complete the
# envoy cleanup through kubectl: the Kind platform branch may not grow an
# oc dependency. PLATFORM/PROFILE are overridden after COMMON so the last
# assignment wins.
rc=$(RUN_PATH="$NO_OC_PATH" run_make "$WORK/s10e" OC_SVC_SELECTED=1 -- install-osac PLATFORM=kind PROFILE=dev)
if ok "$rc" && grep -q "delete endpointslice -n gwtest fulfillment-api-gateway" "$WORK/s10e/logs/kubectl.log" 2>/dev/null \
   && grep -q "delete endpointslice -n gwtest fulfillment-internal-api-gateway" "$WORK/s10e/logs/kubectl.log" 2>/dev/null \
   && grep -q -- "--context kind-" "$WORK/s10e/logs/kubectl.log" 2>/dev/null \
   && grep -q -- "--kubeconfig" "$WORK/s10e/logs/kubectl.log" 2>/dev/null; then
  pass "10e kind envoy cleanup uses kubectl without oc, on the kind target"
else fail "10e kind envoy cleanup uses kubectl without oc, on the kind target (rc=$rc)"; fi

# ---------------------------------------------------------------- 15a
# Helm failing before it restores the Services' Envoy selectors must keep
# the bridge slices: the selectorless Services would have no endpoints at
# all otherwise, and in-cluster callers lose the APIs until a later
# install succeeds. The default stub reports selectorless Services.
rc=$(run_make "$WORK/s15a" HELM_EXIT=1 -- install-osac)
if ! ok "$rc" && ! grep -q "delete endpointslice" "$WORK/s15a/logs/oc.log" 2>/dev/null \
   && ! grep -q "delete endpointslice" "$WORK/s15a/logs/kubectl.log" 2>/dev/null; then
  pass "15a helm failure before selector restore keeps the bridge slices"
else fail "15a helm failure before selector restore keeps the bridge slices (rc=$rc)"; fi

# ---------------------------------------------------------------- 15b
# Helm failing after it restored the selectors must still remove the
# bridge slices: Envoy owns the Services with a ready endpoint, and
# leaving the bridge would split traffic between the gateway and the
# new Envoy.
rc=$(run_make "$WORK/s15b" HELM_EXIT=1 OC_SVC_SELECTED=1 -- install-osac)
if ! ok "$rc" && grep -q "delete endpointslice -n gwtest fulfillment-api-gateway" "$WORK/s15b/logs/oc.log" 2>/dev/null \
   && grep -q "delete endpointslice -n gwtest fulfillment-internal-api-gateway" "$WORK/s15b/logs/oc.log" 2>/dev/null; then
  pass "15b helm failure after selector restore still removes the bridge slices"
else fail "15b helm failure after selector restore still removes the bridge slices (rc=$rc)"; fi

# ---------------------------------------------------------------- 15c
# A restored selector with no ready Envoy endpoint must keep the bridge
# slice: deleting it would leave the Service with no ready endpoints at
# all. Covers a helm failure (or early --wait exit) after the Service
# update but before the Envoy rollout reports readiness. The watcher is
# bounded (2 attempts, 1s) and Envoy never reports readiness.
rc=$(run_make "$WORK/s15c" HELM_EXIT=1 OC_SVC_SELECTED=1 OC_ENVOY_DELAY=99 \
      ENVOY_CLEANUP_WATCH_ATTEMPTS=2 ENVOY_CLEANUP_WATCH_INTERVAL=1 -- install-osac)
if ! ok "$rc" && ! grep -q "delete endpointslice" "$WORK/s15c/logs/oc.log" 2>/dev/null \
   && ! grep -q "delete endpointslice" "$WORK/s15c/logs/kubectl.log" 2>/dev/null \
   && grep -q "keeping its bridge slice" "$WORK/s15c/out.log"; then
  pass "15c no ready Envoy endpoint keeps the bridge slice"
else fail "15c no ready Envoy endpoint keeps the bridge slice (rc=$rc)"; fi

# ---------------------------------------------------------------- 15d
# Envoy readiness arriving AFTER the inline retry window must still
# remove the bridge slice: the detached watcher keeps checking once the
# make has exited and deletes the slice as soon as Envoy can serve. The
# stub reports no readiness for the first 3 queries (the inline retry)
# and readiness from the watcher's first poll on.
rc=$(run_make "$WORK/s15d" HELM_EXIT=1 OC_SVC_SELECTED=1 OC_ENVOY_DELAY=3 \
      ENVOY_CLEANUP_WATCH_ATTEMPTS=10 ENVOY_CLEANUP_WATCH_INTERVAL=1 -- install-osac)
late_delete=1
for _ in 1 2 3 4 5 6 7 8 9 10; do
  if grep -q "delete endpointslice -n gwtest fulfillment-api-gateway" "$WORK/s15d/logs/oc.log" 2>/dev/null \
     && grep -q "delete endpointslice -n gwtest fulfillment-internal-api-gateway" "$WORK/s15d/logs/oc.log" 2>/dev/null; then
    late_delete=0; break
  fi
  sleep 1
done
if ! ok "$rc" && grep -q "keeping its bridge slice" "$WORK/s15d/out.log" \
   && [ "$late_delete" -eq 0 ]; then
  pass "15d late Envoy readiness still removes the bridge slice"
else fail "15d late Envoy readiness still removes the bridge slice (rc=$rc, late_delete=$late_delete)"; fi

# ---------------------------------------------------------------- 15e
# A stale cleanup watcher must not delete a bridge that belongs to a
# LATER gatewayapi install: the fence re-checks the Service selector
# before deleting, and a switch back to gatewayapi makes it selectorless
# again. OC_SVC_FLIP=2 serves the two inline selector queries (one per
# Service) and reports selectorless from the watcher's fence check on;
# OC_ENVOY_DELAY=6 keeps all six inline readiness checks (three per
# Service) unready. The 20s watch interval keeps the watcher polls off
# the inline loops (they span ~15s), so the watchers see readiness only
# on their own polls - and the fence stops the delete.
rc=$(run_make "$WORK/s15e" HELM_EXIT=1 OC_SVC_FLIP=2 OC_ENVOY_DELAY=6 \
      ENVOY_CLEANUP_WATCH_ATTEMPTS=2 ENVOY_CLEANUP_WATCH_INTERVAL=20 -- install-osac)
# Cover both watcher polls (~20s and ~35s after their spawns) before
# concluding that no delete happened.
sleep 45
stale_delete=0
if grep -q "delete endpointslice" "$WORK/s15e/logs/oc.log" 2>/dev/null; then
  stale_delete=1
fi
if ! ok "$rc" && grep -q "keeping its bridge slice" "$WORK/s15e/out.log" \
   && [ "$stale_delete" -eq 0 ]; then
  pass "15e stale watcher does not delete a later gatewayapi bridge"
else fail "15e stale watcher does not delete a later gatewayapi bridge (rc=$rc, stale_delete=$stale_delete)"; fi

# ---------------------------------------------------------------- 15f
# Reconciliation after the watcher expires: Envoy readiness arriving
# past the watcher's bounded window is handled by the NEXT install -
# its inline cleanup sees the ready endpoint and removes the bridge
# slice. First run: watcher expires unready. Second run (same log dir,
# readiness now immediate): the delete lands.
rc=$(run_make "$WORK/s15f" HELM_EXIT=1 OC_SVC_SELECTED=1 OC_ENVOY_DELAY=99 \
      ENVOY_CLEANUP_WATCH_ATTEMPTS=2 ENVOY_CLEANUP_WATCH_INTERVAL=1 -- install-osac)
if ok "$rc" || grep -q "delete endpointslice" "$WORK/s15f/logs/oc.log" 2>/dev/null; then
  fail "15f watcher-expiry precondition failed (rc=$rc)"; else
  rc2=$(run_make "$WORK/s15f" OC_SVC_SELECTED=1 OC_ENVOY_DELAY=0 -- install-osac)
  if ok "$rc2" && grep -q "delete endpointslice -n gwtest fulfillment-api-gateway" "$WORK/s15f/logs/oc.log" 2>/dev/null \
     && grep -q "delete endpointslice -n gwtest fulfillment-internal-api-gateway" "$WORK/s15f/logs/oc.log" 2>/dev/null; then
    pass "15f a later install reconciles an expired watcher's bridge"
  else fail "15f a later install reconciles an expired watcher's bridge (rc=$rc2)"; fi
fi

# ---------------------------------------------------------------- 10b
# An instance-values overlay selecting gatewayapi must not beat the
# installer: INGRESS_DRIVER=envoy (the default) still forces envoy in the
# helm arguments, so the chart and the installer cannot disagree.
rc=$(run_make "$WORK/s10b" INSTANCE_VALUES_EXTRA="-f $WORK/gatewayapi-overlay.yaml" -- install-osac)
if ok "$rc" && helm_has "$WORK/s10b" "service.ingress.driver=envoy" \
   && helm_not "$WORK/s10b" "service.ingress.driver=gatewayapi" \
   && ! grep -q "get endpointslices" "$WORK/s10b/logs/oc.log"; then
  pass "10b values-overlay driver cannot override INGRESS_DRIVER"
else fail "10b values-overlay driver cannot override INGRESS_DRIVER (rc=$rc)"; fi

# ---------------------------------------------------------------- 11
# A failed post-apply verification query must fail the bridge (and with it
# the install) instead of reporting an unverified bridge as success.
rc=$(run_make "$WORK/s11" OC_SWEEP_FAIL=1 -- install-osac INGRESS_DRIVER=gatewayapi)
if ! ok "$rc" && log_has "$WORK/s11" "the bridge is unverified" \
   && log_has "$WORK/s11" "the gateway bridge failed"; then
  pass "11 failed verification query fails the install"
else fail "11 failed verification query fails the install (rc=$rc)"; fi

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

# ---------------------------------------------------------------- 14
# A static gatewayAddress in an instance values file (or -f overlay) must
# be rejected exactly like the EXTRA_HELM_ARGS spelling: the chart's static
# slices and the installer bridge use identical slice names, and a release
# that later clears the value deletes the slices the bridge applied.
# The overlays are passed as make command-line variables: the guard runs
# after the values-list freeze, and an environment-spelled variable is
# reset by the Makefile's own profile selection before it gets there.
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: 192.0.2.99\n' > "$WORK/gwaddr-overlay.yaml"
rc=$(run_make "$WORK/s14a" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14a" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14a" "gwaddr-overlay.yaml"; then
  pass "14a values-file gatewayAddress rejected with the offending file"
else fail "14a values-file gatewayAddress rejected with the offending file (rc=$rc)"; fi

# A quoted non-empty address counts as set too; only "" / '' / null / ~
# mean unset.
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: "192.0.2.99"\n' > "$WORK/gwaddr-quoted-overlay.yaml"
rc=$(run_make "$WORK/s14c" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-quoted-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14c" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14c" "gwaddr-quoted-overlay.yaml"; then
  pass "14c quoted values-file gatewayAddress rejected"
else fail "14c quoted values-file gatewayAddress rejected (rc=$rc)"; fi

# The profile-selected values file is checked too, not just caller
# overlays: run the gate from a copied tree whose vmaas-ci profile file
# (selected by the standard PLATFORM/PROFILE pair, not passed by the
# caller) sets a static gatewayAddress.
cp -a "$ROOT" "$WORK/tree"
sed -i '/^service:/a\  ingress:\n    gatewayapi:\n      gatewayAddress: 192.0.2.99' "$WORK/tree/values/vmaas-ci/instance.yaml"
rc=$(RUN_CWD="$WORK/tree" run_make "$WORK/s14d" -- install-osac INGRESS_DRIVER=gatewayapi)
if ! ok "$rc" && log_has "$WORK/s14d" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14d" "vmaas-ci/instance.yaml"; then
  pass "14d profile-selected values file gatewayAddress rejected"
else fail "14d profile-selected values file gatewayAddress rejected (rc=$rc)"; fi

# A file name carrying a shell metacharacter (with no whitespace, so it
# survives the recipe's unquoted word-splitting) reaches Helm as one -f
# argument and is checked like any file: the values lists travel to the
# check through the environment, never the command line.
meta="$WORK/gwaddr~semi.yaml"
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: ""\n' > "$meta"
rc=$(run_make "$WORK/s14e" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $meta")
if ok "$rc" && helm_has "$WORK/s14e" "$meta" && ! log_has "$WORK/s14e" "cannot be combined"; then
  pass "14e metacharacter filename reaches Helm as one argument"
else fail "14e metacharacter filename reaches Helm as one argument (rc=$rc)"; fi

# Flow-style mappings carry the setting too, on one line or nested.
printf 'service:\n  ingress:\n    gatewayapi: {gatewayAddress: "192.0.2.99"}\n' > "$WORK/gwaddr-flow-overlay.yaml"
rc=$(run_make "$WORK/s14f" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-flow-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14f" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14f" "gwaddr-flow-overlay.yaml"; then
  pass "14f flow-style values-file gatewayAddress rejected"
else fail "14f flow-style values-file gatewayAddress rejected (rc=$rc)"; fi

printf 'service: {ingress: {gatewayapi: {gatewayAddress: "192.0.2.99"}}}\n' > "$WORK/gwaddr-flow1-overlay.yaml"
rc=$(run_make "$WORK/s14g" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-flow1-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14g" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14g" "gwaddr-flow1-overlay.yaml"; then
  pass "14g single-line flow gatewayAddress rejected"
else fail "14g single-line flow gatewayAddress rejected (rc=$rc)"; fi

# A quoted string that merely mentions the key is not a setting.
printf 'service:\n  ingress:\n    gatewayapi: {note: "gatewayAddress: 192.0.2.99"}\n' > "$WORK/gwaddr-note-overlay.yaml"
rc=$(run_make "$WORK/s14h" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-note-overlay.yaml")
if ok "$rc"; then
  pass "14h quoted string mentioning gatewayAddress is not a setting"
else fail "14h quoted string mentioning gatewayAddress is not a setting (rc=$rc)"; fi

# Quoted keys are keys: "gatewayAddress" sets the same value.
printf 'service:\n  ingress:\n    gatewayapi:\n      "gatewayAddress": "192.0.2.99"\n' > "$WORK/gwaddr-qkey-overlay.yaml"
rc=$(run_make "$WORK/s14i" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-qkey-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14i" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14i" "gwaddr-qkey-overlay.yaml"; then
  pass "14i quoted-key values-file gatewayAddress rejected"
else fail "14i quoted-key values-file gatewayAddress rejected (rc=$rc)"; fi

printf 'service: {"ingress": {"gatewayapi": {"gatewayAddress": "192.0.2.99"}}}\n' > "$WORK/gwaddr-qkey1-overlay.yaml"
rc=$(run_make "$WORK/s14j" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-qkey1-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14j" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14j" "gwaddr-qkey1-overlay.yaml"; then
  pass "14j quoted-key single-line flow gatewayAddress rejected"
else fail "14j quoted-key single-line flow gatewayAddress rejected (rc=$rc)"; fi

# An anchored flow mapping (&name {…}) sets the value like any other.
printf 'service:\n  ingress:\n    gatewayapi: &gateway {gatewayAddress: "192.0.2.99"}\n' > "$WORK/gwaddr-anchor-overlay.yaml"
rc=$(run_make "$WORK/s14k" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-anchor-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14k" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14k" "gwaddr-anchor-overlay.yaml"; then
  pass "14k anchored flow values-file gatewayAddress rejected"
else fail "14k anchored flow values-file gatewayAddress rejected (rc=$rc)"; fi

# A value on its own line, under the key, is a set value.
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress:\n        "192.0.2.99"\n' > "$WORK/gwaddr-nextline-overlay.yaml"
rc=$(run_make "$WORK/s14l" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-nextline-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14l" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14l" "gwaddr-nextline-overlay.yaml"; then
  pass "14l next-line values-file gatewayAddress rejected"
else fail "14l next-line values-file gatewayAddress rejected (rc=$rc)"; fi

# An explicit tag (alone or with an anchor) before the flow mapping.
printf 'service:\n  ingress:\n    gatewayapi: &a !!map {gatewayAddress: "192.0.2.99"}\n' > "$WORK/gwaddr-tag-overlay.yaml"
rc=$(run_make "$WORK/s14m" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-tag-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14m" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14m" "gwaddr-tag-overlay.yaml"; then
  pass "14m tagged flow values-file gatewayAddress rejected"
else fail "14m tagged flow values-file gatewayAddress rejected (rc=$rc)"; fi

# A globbed overlay expands the same way for the check as it does for
# the Helm recipe that word-splits the list unquoted.
mkdir -p "$WORK/gwaddr-glob"
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: ""\n' > "$WORK/gwaddr-glob/a-empty.yaml"
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: "192.0.2.99"\n' > "$WORK/gwaddr-glob/b-set.yaml"
rc=$(run_make "$WORK/s14n" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-glob/*.yaml")
if ! ok "$rc" && log_has "$WORK/s14n" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14n" "b-set.yaml" && ! log_has "$WORK/s14n" "a-empty.yaml"; then
  pass "14n globbed overlay gatewayAddress rejected with the offending file"
else fail "14n globbed overlay gatewayAddress rejected with the offending file (rc=$rc)"; fi

# A values URL cannot be checked without racing Helm's own download, so
# the gate rejects the spelling in gatewayapi mode outright.
rc=$(run_make "$WORK/s14o" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f https://example.com/overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14o" "values URLs cannot be checked" \
   && log_has "$WORK/s14o" "https://example.com/overlay.yaml" \
   && ! log_has "$WORK/s14o" "helm upgrade" ; then
  pass "14o values URL rejected with the download-it-locally message"
else fail "14o values URL rejected with the download-it-locally message (rc=$rc)"; fi

# The attached --values=<url> spelling reaches Helm too (pflag accepts
# --flag=value); it must be rejected like the detached URL form.
rc=$(run_make "$WORK/s14p" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="--values=https://example.com/overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14p" "values URLs cannot be checked" \
   && log_has "$WORK/s14p" "https://example.com/overlay.yaml" \
   && ! log_has "$WORK/s14p" "helm upgrade" ; then
  pass "14p attached --values URL rejected"
else fail "14p attached --values URL rejected (rc=$rc)"; fi

# Helm's values flag is a string slice: -f a.yaml,b.yaml is two files.
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: ""\n' > "$WORK/gwaddr-cs-empty.yaml"
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: "192.0.2.99"\n' > "$WORK/gwaddr-cs-set.yaml"
rc=$(run_make "$WORK/s14q" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-cs-empty.yaml,$WORK/gwaddr-cs-set.yaml")
if ! ok "$rc" && log_has "$WORK/s14q" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14q" "gwaddr-cs-set.yaml" && ! log_has "$WORK/s14q" "gwaddr-cs-empty.yaml"; then
  pass "14q comma-separated values files checked individually"
else fail "14q comma-separated values files checked individually (rc=$rc)"; fi

# pflag also accepts the shorthand with the value glued on (-fx, no =).
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: "192.0.2.99"\n' > "$WORK/gwaddr-glued-overlay.yaml"
rc=$(run_make "$WORK/s14r" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f$WORK/gwaddr-glued-overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14r" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14r" "gwaddr-glued-overlay.yaml"; then
  pass "14r glued -f<file> overlay checked"
else fail "14r glued -f<file> overlay checked (rc=$rc)"; fi

rc=$(run_make "$WORK/s14s" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-fhttps://example.com/overlay.yaml")
if ! ok "$rc" && log_has "$WORK/s14s" "values URLs cannot be checked" \
   && log_has "$WORK/s14s" "https://example.com/overlay.yaml" \
   && ! log_has "$WORK/s14s" "helm upgrade" ; then
  pass "14s glued -f<url> rejected"
else fail "14s glued -f<url> rejected (rc=$rc)"; fi

# Teardown must not be blocked by the values gate: an operator with a
# stale driver setting and a rejected overlay can still uninstall.
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: "192.0.2.99"\n' > "$WORK/gwaddr-stale-overlay.yaml"
rc=$(run_make "$WORK/s14t" -- uninstall-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-stale-overlay.yaml")
if ok "$rc" && ! log_has "$WORK/s14t" "cannot be combined"; then
  pass "14t uninstall skips the values gate"
else fail "14t uninstall skips the values gate (rc=$rc)"; fi

# A CSV-quoted field keeps its commas: -f "site,blue.yaml" reaches the
# recipe as one argument carrying literal quotes (the shell does not
# strip quotes from an unquoted expansion, so Helm receives them too);
# the checker decodes them with shlex.split, so it is one file to the
# checker as well.
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: "192.0.2.99"\n' > "$WORK/site,blue.yaml"
rc=$(run_make "$WORK/s14u" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f \"${WORK}/site,blue.yaml\"")
if ! ok "$rc" && log_has "$WORK/s14u" "cannot be combined with INGRESS_DRIVER=gatewayapi" \
   && log_has "$WORK/s14u" "site,blue.yaml"; then
  pass "14u CSV-quoted comma filename checked as one file"
else fail "14u CSV-quoted comma filename checked as one file (rc=$rc)"; fi

# A quoted key in EXTRA_HELM_ARGS is caught like the unquoted spelling.
rc=$(run_make "$WORK/s14v" EXTRA_HELM_ARGS='--set-string "service.ingress.driver"=gatewayapi' -- install-osac)
if ! ok "$rc" && log_has "$WORK/s14v" "set the ingress driver with INGRESS_DRIVER="; then
  pass "14v quoted EXTRA_HELM_ARGS driver key rejected"
else fail "14v quoted EXTRA_HELM_ARGS driver key rejected (rc=$rc)"; fi

# An explicitly empty gatewayAddress stays allowed.
printf 'service:\n  ingress:\n    gatewayapi:\n      gatewayAddress: ""\n' > "$WORK/gwaddr-empty-overlay.yaml"
rc=$(run_make "$WORK/s14b" -- install-osac INGRESS_DRIVER=gatewayapi INSTANCE_VALUES_EXTRA="-f $WORK/gwaddr-empty-overlay.yaml")
if ok "$rc"; then
  pass "14b empty values-file gatewayAddress allowed"
else fail "14b empty values-file gatewayAddress allowed (rc=$rc)"; fi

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
