#!/usr/bin/env bash
set -euo pipefail

# Verifies the OSAC attribution recording rules offline. Renders the umbrella
# chart with observability enabled, extracts the osac-attribution-rules
# ConfigMap's custom_rules.yaml, and runs promtool check rules plus promtool
# test rules against the ownership fixtures. The rules join the inventory
# exporter's owner-info series to the raw workload families; the harness proves
# the join fails closed on conflicts, staleness, gaps and owner changes.
# Requires helm, yq (v4) and promtool on PATH.

scripts=$(cd "$(dirname "$0")" && pwd)
chart="$scripts/../charts/osac"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

"${HELM_BIN:-helm}" template osac "$chart" -n osac -f "$chart/ci/default-values.yaml" \
  --api-versions monitoring.coreos.com/v1/ServiceMonitor \
  --set global.osacDeploymentId=rules-test \
  --set global.observability.enabled=true \
  --set global.observability.acm.queryURL=https://acm.example.com \
  --set global.observability.acm.queryCAConfigMap=ca \
  --set global.observability.acm.clientCertSecret.name=cert \
  --set global.observability.services.metricsAuth.tag=test \
  --set global.observability.keycloak.issuerUrl=https://keycloak.example.com/realms/osac |
  yq -er 'select(.kind == "ConfigMap" and .metadata.name == "osac-attribution-rules").data."custom_rules.yaml"' > "$tmp/rules.yaml"
cp "$scripts/testdata/observability/ownership.test.yaml" "$tmp/"
cd "$tmp"
promtool check rules rules.yaml
promtool test rules ownership.test.yaml
