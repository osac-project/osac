#!/bin/bash
# Maintain the in-cluster bridge for the gatewayapi ingress driver (OSAC-7866).
#
# In gatewayapi mode the fulfillment-api / fulfillment-internal-api Services
# are selectorless and in-cluster callers (UI, operator, CLI pods) reach them
# via the well-known service DNS names, so each Service must be wired to the
# gateway Pods through EndpointSlices.
#
# This script runs OUTSIDE the cluster, with the installer's admin
# credentials. OpenShift's RestrictedEndpointsAdmission plugin rejects an
# EndpointSlice address inside the pod or service network (172.30.0.0/16,
# 10.128.0.0/14 by default) for non-privileged identities, on both create and
# update, so an in-cluster Job with a ServiceAccount cannot maintain the
# bridge. The address is therefore resolved from the gateway Service's own
# EndpointSlices (the ready gateway Pod IPs) and applied as the installing
# admin. The chart's static ingress.gatewayapi.gatewayAddress path remains
# for controller-based setups.
#
# Usage: gateway-bridge.sh <namespace> [gateway-namespace] [gateway-service]
#                            [timeout-seconds]
#
# The script waits for the gateway Pods to appear, so it can be started
# before or while `helm install --wait` runs; the callers crash-loop until
# the bridge exists, which would otherwise deadlock the wait.
set -euo pipefail

# Prefer oc; fall back to kubectl for environments that ship only kubectl
# (OSAC-8428). The invocations below use only flags the two share.
if command -v oc >/dev/null 2>&1; then
    CLI=oc
elif command -v kubectl >/dev/null 2>&1; then
    CLI=kubectl
else
    echo "ERROR: neither oc nor kubectl found in PATH" >&2
    exit 1
fi

NS="${1:?usage: gateway-bridge.sh <namespace> [gateway-namespace] [gateway-service] [timeout-seconds]}"
GATEWAY_NAMESPACE="${2:-openshift-ingress}"
GATEWAY_SERVICE="${3:-osac-gateway-openshift-default}"
TIMEOUT_SECONDS="${4:-1800}"

# The Service name is used as a kubernetes.io/service-name label selector;
# label values cap at 63 characters. Fail early with a clear message
# instead of timing out on a selector that can never match.
if [ "${#GATEWAY_SERVICE}" -gt 63 ]; then
  echo "ERROR: gateway Service name '${GATEWAY_SERVICE}' is ${#GATEWAY_SERVICE} characters; label values cap at 63. Use a shorter GATEWAY_NAME or namespace." >&2
  exit 1
fi

deadline=$(( SECONDS + TIMEOUT_SECONDS ))
gateway_ips=""

# Discover the ready gateway Pod addresses into gateway_ips. Exits on the
# shared deadline; safe to call again later for a fresh snapshot.
discover_gateway_ips() {
  while :; do
    # IPv4 only: the bridge slice is addressType IPv4, and a dual-stack gateway
    # Service has one slice per family, so an unfiltered query would mix them.
    # IPv6 gateways are not bridged (v1 constraint; the chart's static
    # gatewayAddress path handles both families).
    #
    # One snapshot for the addresses AND their terminating state: reading them
    # from two queries races - an endpoint that leaves the slice between the
    # queries is never seen as terminating, and the guard below would publish
    # its (possibly dead) address. A terminating endpoint can still report
    # ready=true; snapshotting it would freeze a dead Pod IP into the bridge
    # (nothing reconciles the bridge afterwards), so wait until no endpoint is
    # terminating. Query failure must not be treated as "no endpoints": a
    # transient error would read as an empty snapshot and the bridge would
    # publish a dying Pod's address, so retry instead.
    # Comma-separated fields, not tabs: read collapses runs of IFS whitespace
    # (so a missing terminating condition would shift the address into the
    # terminating field), while a non-whitespace IFS keeps empty fields intact.
    local snapshot=""
    if ! snapshot=$("${CLI}" get endpointslices -n "${GATEWAY_NAMESPACE}" \
      -l "kubernetes.io/service-name=${GATEWAY_SERVICE}" \
      -o jsonpath='{range .items[?(@.addressType=="IPv4")].endpoints[*]}{.conditions.ready}{","}{.conditions.terminating}{","}{.addresses[*]}{"\n"}{end}' 2>/dev/null); then
      if (( SECONDS >= deadline )); then
        echo "ERROR: endpointslice query for ${GATEWAY_NAMESPACE}/${GATEWAY_SERVICE} keeps failing after ${TIMEOUT_SECONDS}s" >&2
        exit 1
      fi
      echo "  endpointslice query failed; retrying discovery..." >&2
      sleep 10
      continue
    fi
    gateway_ips=""
    local ready terminating addresses
    while IFS=',' read -r ready terminating addresses; do
      [ -n "${ready}" ] || continue
      if [[ "${ready}" == "true" && "${terminating}" != "true" && -n "${addresses}" ]]; then
        gateway_ips+="${addresses} "
      fi
    done <<< "${snapshot}"
    if [[ -n "${gateway_ips// /}" ]]; then
      echo "Gateway ${GATEWAY_NAMESPACE}/${GATEWAY_SERVICE} Pod IPs: ${gateway_ips}"
      return 0
    fi
    if (( SECONDS >= deadline )); then
      echo "ERROR: no ready gateway Pod IPs for ${GATEWAY_NAMESPACE}/${GATEWAY_SERVICE} after ${TIMEOUT_SECONDS}s" >&2
      exit 1
    fi
    echo "  waiting for ready gateway Pod IPs (${GATEWAY_NAMESPACE}/${GATEWAY_SERVICE})..."
    sleep 10
  done
}

discover_gateway_ips

bridge() {
  local service="$1" port_name="$2" eps=""
  local ip
  for ip in ${gateway_ips}; do
    eps+="- addresses:"$'\n'"  - ${ip}"$'\n'
  done
  "${CLI}" apply -n "${NS}" -f - <<EOF
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: ${service}-gateway
  labels:
    kubernetes.io/service-name: ${service}
addressType: IPv4
endpoints:
${eps}ports:
- name: ${port_name}
  port: 443
  protocol: TCP
EOF
}

# Wait for the release to make the Services selectorless before touching
# their slices: this script starts alongside helm, and on a driver switch
# the gateway may already be ready while the Services still carry their
# Envoy selector - deleting slices then would let the EndpointSlice
# controller recreate them. A missing Service (clean install, helm not
# that far yet) also keeps waiting.
for service in fulfillment-api fulfillment-internal-api; do
  until selector=$("${CLI}" get service -n "${NS}" "${service}" \
      -o jsonpath='{.spec.selector}' 2>/dev/null) && [ -z "${selector}" ]; do
    if (( SECONDS >= deadline )); then
      echo "ERROR: Service ${NS}/${service} did not become selectorless after ${TIMEOUT_SECONDS}s" >&2
      exit 1
    fi
    echo "  waiting for ${NS}/${service} to become selectorless..."
    sleep 5
  done
done

# Refresh the snapshot before applying: the selectorless wait above can span
# a gateway rollout, and the addresses captured before it can belong to Pods
# that were replaced meanwhile. On an unchanged gateway this returns the same
# addresses immediately.
discover_gateway_ips

# Remove the Envoy-era leftovers of the two Services at their source. The
# Services are selectorless now, so the endpoints controllers no longer
# reconcile them - but the legacy Endpoints object and the slices the
# mirroring controller keeps deriving from it survive a driver switch, and
# deleting slices alone is futile: the mirroring controller recreates them
# from the Endpoints object (observed live). Delete the Endpoints object
# first, then every slice that is not a bridge slice.
for service in fulfillment-api fulfillment-internal-api; do
  "${CLI}" delete endpoints -n "${NS}" "${service}" --ignore-not-found
  "${CLI}" get endpointslices -n "${NS}" -l "kubernetes.io/service-name=${service}" \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null \
    | { grep -v -- '-gateway$' || true; } \
    | while read -r stale; do
        [ -n "${stale}" ] || continue
        echo "removing stale EndpointSlice ${NS}/${stale} (service ${service})"
        "${CLI}" delete endpointslice -n "${NS}" "${stale}"
      done
done

bridge fulfillment-api external-api
bridge fulfillment-internal-api internal-api

# Post-apply sweep: verify nothing foreign reappeared behind the bridge.
# With the Endpoints objects gone the mirroring controller has no source,
# so any survivor here means an unexpected reconciler - fail loudly
# instead of leaving consumers with split traffic.
sleep 10
for service in fulfillment-api fulfillment-internal-api; do
  # Capture the list and check its exit status: a failed query piped straight
  # into the count yields 0, and the `|| true` on the count would report a
  # broken verification as success.
  slice_list=""
  if ! slice_list=$("${CLI}" get endpointslices -n "${NS}" -l "kubernetes.io/service-name=${service}" \
    -o jsonpath='{range .items[*]}{.metadata.name}{" "}{end}' 2>/dev/null); then
    echo "ERROR: could not list EndpointSlices for ${NS}/${service} after the bridge was applied; the bridge is unverified" >&2
    exit 1
  fi
  foreign=$(printf '%s\n' "${slice_list}" \
    | tr ' ' '\n' | { grep -v -- '-gateway$' || true; } | grep -c . || true)
  if [ "${foreign:-0}" -gt 0 ]; then
    echo "ERROR: foreign EndpointSlices remain for ${service} after the bridge was applied" >&2
    exit 1
  fi
done

echo "Bridge EndpointSlices applied in ${NS}."
