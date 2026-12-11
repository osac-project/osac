#!/bin/bash
# Wait for the CIO-managed GatewayClass to be accepted by OpenShift.
#
# Creating the GatewayClass makes OpenShift install istiod and the gateway
# data plane (embedded Sail). That takes a while; this hook blocks until the
# GatewayClass reports Accepted and its controller is installed, so the
# platform chart install that follows never races an unready gateway.
# Also fails fast if a Service Mesh subscription is present: the CIO
# gateway and Red Hat OpenShift Service Mesh mutually exclude each other,
# and the failure mode later is opaque.
set -euo pipefail

GATEWAYCLASS_NAME="${GATEWAYCLASS_NAME:?GATEWAYCLASS_NAME must be set}"
TIMEOUT_SECONDS="${TIMEOUT_SECONDS:-900}"

# Detect the conflicting package by its package name only (Subscription
# spec.name, e.g. servicemesh-operator). The object's metadata.name is
# arbitrary, and matching it too rejects unrelated Subscriptions that
# merely carry a Service Mesh-looking object name. Keep stderr out of the
# matched list, and fail if the check itself cannot run instead of
# silently skipping it.
sub_err=$(mktemp)
if ! sub_packages=$(oc get subscription -A --request-timeout=30s \
  -o jsonpath='{range .items[*]}{.spec.name}{"\n"}{end}' 2>"$sub_err"); then
  echo "ERROR: could not list Subscriptions to check for Service Mesh:" >&2
  cat "$sub_err" >&2
  rm -f "$sub_err"
  exit 1
fi
rm -f "$sub_err"
if printf '%s\n' "${sub_packages}" | grep -iq 'servicemesh'; then
  echo "ERROR: a Service Mesh Subscription exists on this cluster."
  echo "The CIO-managed Gateway API and OpenShift Service Mesh are mutually"
  echo "exclusive; remove Service Mesh or keep the envoy ingress driver."
  exit 1
fi

HEARTBEAT=/tmp/heartbeat
touch "$HEARTBEAT"
deadline=$(( SECONDS + TIMEOUT_SECONDS ))
while :; do
  conditions=$(oc get gatewayclass "${GATEWAYCLASS_NAME}" --request-timeout=30s \
    -o jsonpath='{range .status.conditions[*]}{.type}={.status}{" "}{end}' 2>/dev/null || true)
  echo "GatewayClass ${GATEWAYCLASS_NAME}: ${conditions:-not found yet}"
  if [[ "${conditions}" == *"Accepted=True"* ]] \
    && [[ "${conditions}" == *"ControllerInstalled=True"* ]]; then
    echo "GatewayClass ${GATEWAYCLASS_NAME} is Accepted and its controller is installed."
    exit 0
  fi
  if (( SECONDS >= deadline )); then
    echo "ERROR: GatewayClass ${GATEWAYCLASS_NAME} not ready after ${TIMEOUT_SECONDS}s"
    echo "last conditions: ${conditions:-<absent>}"
    exit 1
  fi
  touch "$HEARTBEAT"
  sleep 10
done
