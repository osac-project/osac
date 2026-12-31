#!/usr/bin/env bash
set -euo pipefail

# Cross-chart render contract for the kind gatewayapi driver (OSAC-9197
# PR 2): the fulfillment HTTPRoutes (service chart) and the Envoy Gateway
# listeners (infra chart) are rendered by SEPARATE Helm releases, wired
# together by the installer Makefile, which passes the same fulfillment
# hostnames to both. This test renders both charts with identical custom
# hostnames and asserts every route parentRef sectionName has a matching
# Gateway listener -- the failure mode of a diverging install is a route
# that references a listener which is never created, so it is never
# admitted. It also guards the base-profile FQDN case, where the routes
# must NOT reference the external/internal listeners, and proves the
# parity check bites by rendering the infra chart without the hostnames.

cd "$(dirname "$0")/.."

EXT_HOST="fulfillment-api.custom.example"
INT_HOST="fulfillment-internal-api.custom.example"
GW_SVC_HOST="default-default.envoy-gateway.svc"

render_infra() {
  # Args: extra --set strings for the fulfillment listener hostnames.
  helm template osac-infra charts/osac-infra --namespace envoy-gateway \
    --values values/dev/kind-infra.yaml \
    --set envoygateway.fulfillmentListeners.enabled=true \
    --set envoygateway.fulfillmentListeners.namespace=osac \
    --set envoygateway.fulfillmentListeners.certificateName=fulfillment-api-tls-osac \
    --set-string envoygateway.fulfillmentListeners.gatewayServiceHost="$GW_SVC_HOST" \
    "$@" \
    --show-only templates/envoy-gateway-resources.yaml
}

render_instance() {
  # Args: extra values/sets for the kind instance (the umbrella defaults
  # service.variant to openshift; the kind profile values set it to kind,
  # so always render on top of values/dev/kind-instance.yaml).
  helm template osac charts/osac --namespace osac \
    --values values/dev/kind-instance.yaml \
    --set-string global.osacDeploymentId=ci/osac \
    --set service.ingress.driver=gatewayapi \
    --set service.ingress.gatewayapi.internalSharedIngress=true \
    --set service.ingress.gatewayapi.gatewayName=default \
    --set service.ingress.gatewayapi.gatewayClassName=default \
    --set service.ingress.gatewayapi.gatewayNamespace=envoy-gateway \
    "$@" \
    --show-only charts/service/templates/gateway-api/httproute-external.yaml \
    --show-only charts/service/templates/gateway-api/httproute-internal.yaml \
    --show-only charts/service/templates/gateway-api/httproute-gateway-service.yaml
}

listener_names() {
  # Listener names of the fulfillment Gateway: indented "- name: X" lines
  # inside its spec.listeners block (4-space item indent).
  awk '/^kind: Gateway$/ {in_gateway = 1; next}
       in_gateway && /^  listeners:/ {in_listeners = 1; next}
       in_listeners && /^    - name:/ {print $3}
       in_listeners && /^  [^ ]/ {exit}' <<<"$1"
}

route_section_names() {
  # parentRef sectionName values of the rendered HTTPRoutes.
  awk '/^kind: HTTPRoute$/ {in_route = 1}
       in_route && /^ *sectionName:/ {print $2}
       /^---/ {in_route = 0}' <<<"$1" | sort -u
}

# 1. Custom hostnames: every route sectionName must have a matching
#    listener on the Gateway, and both custom hostnames must be served.
infra_with_hostnames=$(render_infra \
  --set-string envoygateway.fulfillmentListeners.externalHostname="$EXT_HOST" \
  --set-string envoygateway.fulfillmentListeners.internalHostname="$INT_HOST")
instance_custom=$(render_instance \
  --set-string service.externalHostname="$EXT_HOST" \
  --set-string service.internalHostname="$INT_HOST")

for section in $(route_section_names "$instance_custom"); do
  if ! grep -qx "$section" <(listener_names "$infra_with_hostnames"); then
    echo "route parentRef sectionName '$section' has no matching Gateway listener" >&2
    echo "(infra render listeners: $(listener_names "$infra_with_hostnames" | tr '\n' ' '))" >&2
    exit 1
  fi
done
for host in "$EXT_HOST" "$INT_HOST"; do
  if ! grep -Fq "hostname: \"$host\"" <<<"$infra_with_hostnames"; then
    echo "infra render must serve hostname '$host' on the fulfillment listeners" >&2
    exit 1
  fi
done

# 2. Base-profile FQDN hostnames: the routes must NOT reference the
#    external/internal listeners (the service-name listeners suffice).
#    kind-instance.yaml ships exactly the FQDN forms the Makefile now
#    passes, so render it unchanged.
instance_fqdn=$(render_instance)
if grep -q 'sectionName: external\|sectionName: internal' <<<"$instance_fqdn"; then
  echo "FQDN-form hostnames must not reference the external/internal listeners" >&2
  exit 1
fi

# 3. The check bites: the same custom-hostname instance render against an
#    infra render WITHOUT the hostnames has no external/internal listeners,
#    so the parity assertion in step 1 would fail. Guard against that
#    combination silently passing (e.g. after a template rename).
infra_without_hostnames=$(render_infra)
if grep -qx "external" <(listener_names "$infra_without_hostnames") \
  || grep -qx "internal" <(listener_names "$infra_without_hostnames"); then
  echo "infra render without hostnames must not create the external/internal listeners" >&2
  exit 1
fi
sections_custom=$(route_section_names "$instance_custom")
if ! grep -qx "external" <<<"$sections_custom"; then
  echo "custom hostnames must reference the external listener (test precondition)" >&2
  exit 1
fi

echo "gatewayapi listener parity: OK"
