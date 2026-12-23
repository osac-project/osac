#!/usr/bin/env bash
set -euo pipefail
scripts=$(cd "$(dirname "$0")" && pwd)
chart="$scripts/../charts/osac"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
"${HELM_BIN:-helm}" template osac "$chart" -n osac -f "$chart/ci/default-values.yaml" \
  --api-versions monitoring.rhobs/v1/ServiceMonitor \
  --api-versions monitoring.rhobs/v1alpha1/MonitoringStack \
  --api-versions monitoring.rhobs/v1alpha1/ScrapeConfig \
  --api-versions cluster.open-cluster-management.io/v1beta1/Placement \
  --set global.observability.acm.prerequisitesVerified=true \
  --set global.observability.acm.federationNamespace=verified-agent-ns \
  --set global.observability.acm.federationApp=verified-agent \
  --set global.osacDeploymentId=rules-test \
  --set global.observability.enabled=true,global.observability.backend=acm \
  --set global.observability.acm.queryURL=https://acm.example.com \
  --set global.observability.acm.queryCAConfigMap=ca,global.observability.acm.queryTokenAudience=osac \
  --set global.observability.services.metricsAuth.tag=test \
  --set global.observability.keycloak.issuerUrl=https://keycloak.example.com/realms/osac |
  yq -er 'select(.kind == "ConfigMap" and .metadata.name == "osac-attribution-rules").data."custom_rules.yaml"' > "$tmp/rules.yaml"
cp "$scripts/testdata/observability/ownership.test.yaml" "$tmp/"
cd "$tmp"
promtool check rules rules.yaml
promtool test rules ownership.test.yaml
