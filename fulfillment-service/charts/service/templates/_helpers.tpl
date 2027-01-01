{{/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/}}

{{/*
Return the hostname for the fulfillment API. Fails if 'externalHostname' is not set.
*/}}
{{- define "fulfillment-api.hostname" -}}
{{- required "externalHostname is required" .Values.externalHostname -}}
{{- end -}}

{{/*
Select exactly one Vault client ID source from the existing values and volume
projections.
*/}}
{{- define "fulfillment-service.vaultClientIdArg" -}}
{{- $count := 0 -}}
{{- range .vault.credentials -}}
  {{- range list .secret .configMap -}}
    {{- with . -}}
      {{- range .items -}}
        {{- if eq .param "client-id" -}}{{- $count = add1 $count -}}{{- end -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- if and .vault.keycloakClientId (eq (int $count) 0) -}}
--vault-keycloak-client-id={{ .vault.keycloakClientId }}
{{- else if and (not .vault.keycloakClientId) (eq (int $count) 1) -}}
--vault-keycloak-client-id-file={{ .mount }}/client-id
{{- else -}}
{{- fail "set vault.keycloakClientId or project exactly one client-id in vault.credentials, not both" -}}
{{- end -}}
{{- end -}}

{{/*
Generate the token issuer URL for JWT signing and JWKS discovery.

On OpenShift a Route provides TLS passthrough on port 443, so the URL omits the port. In the kind
variant traffic goes directly to the Kubernetes Service on port 8000 -- except under the gatewayapi
driver, where the api Services are selectorless and the issuer is the stable-named Gateway Service
the chart renders; its hostname is served by the gateway's gateway-service route, which carries
the JWKS rule.
*/}}
{{- define "fulfillment-api.tokenIssuerUrl" -}}
{{- if eq .Values.variant "openshift" -}}
https://{{ include "fulfillment-api.hostname" . }}
{{- else if eq .Values.ingress.driver "gatewayapi" -}}
https://{{ include "fulfillment-api.gatewayServiceHost" . }}
{{- else -}}
https://{{ include "fulfillment-api.hostname" . }}:8000
{{- end -}}
{{- end -}}

{{/*
Return the hostname for the fulfillment internal API. Fails if 'internalHostname' is not set.
*/}}
{{- define "fulfillment-internal-api.hostname" -}}
{{- required "internalHostname is required" .Values.internalHostname -}}
{{- end -}}

{{- define "fulfillment-mcp-server.hostname" -}}
{{- $hostname := required "mcp.externalHostname is required when mcp.enabled=true" .Values.mcp.externalHostname -}}
{{- if eq .Values.variant "kind" -}}
{{- $expected := printf "mcp.%s.localhost" .Release.Namespace -}}
{{- if ne $hostname $expected -}}
{{- fail (printf "mcp.externalHostname must be %s for the kind variant" $expected) -}}
{{- end -}}
{{- end -}}
{{- $hostname -}}
{{- end -}}

{{- define "fulfillment-mcp-server.externalPort" -}}
{{- $port := int .Values.mcp.externalPort -}}
{{- if and (eq .Values.variant "openshift") (ne $port 443) -}}
{{- fail "mcp.externalPort must be 443 for the openshift variant" -}}
{{- end -}}
{{- $port -}}
{{- end -}}

{{/*
Check if a service tier is enabled via global.services.<key>.enabled.
Args: list of [context, serviceKey]
Falls back to true when global.services is not set.
Returns non-empty string for enabled, empty for disabled (for use in {{- if include ... }}).
*/}}
{{- define "fulfillment-service.serviceEnabled" -}}
{{- $ctx := index . 0 -}}
{{- $svcKey := index . 1 -}}
{{- $enabled := true -}}
{{- if $ctx.Values.global -}}
{{- if $ctx.Values.global.services -}}
{{- $svc := index $ctx.Values.global.services $svcKey -}}
{{- if $svc -}}
{{- if hasKey $svc "enabled" -}}
{{- $enabled = $svc.enabled -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $enabled -}}
{{- end }}

{{/*
Check if quota is enabled.
*/}}
{{- define "fulfillment-service.quotaEnabled" -}}
{{- $enabled := false -}}
{{- with .Values.global -}}
{{- with .quota -}}
{{- if hasKey . "enabled" -}}
{{- $enabled = .enabled -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $enabled -}}
{{- end }}

{{/*
Networking installation settings, from global.networking:
- provisioningEnabled (default true): whether OSAC runs provider networking jobs. It can't change after installation.
- excludedIpv4Cidrs (default empty): canonical IPv4 CIDRs that the provider's infrastructure uses.
Renders the command line arguments shared by the gRPC server and the controllers.
*/}}
{{- define "fulfillment-service.networkingArgs" -}}
{{- $networking := dict -}}
{{- if .Values.global -}}
{{- $networking = .Values.global.networking | default dict -}}
{{- end -}}
{{- $enabled := true -}}
{{- if hasKey $networking "provisioningEnabled" -}}
{{- $enabled = $networking.provisioningEnabled -}}
{{- end }}
{{- $excluded := $networking.excludedIpv4Cidrs | default list -}}
{{- $agentless := $networking.agentlessNet | default dict -}}
{{- if and (eq ($networking.fabricManager | default "") "agentless_net") $agentless.transitPoolCidr -}}
{{- $excluded = append $excluded $agentless.transitPoolCidr -}}
{{- end }}
- --networking-provisioning-enabled={{ $enabled }}
{{- with ($excluded | uniq) }}
- --networking-excluded-ipv4-cidrs={{ join "," . }}
{{- end }}
{{- end }}

{{/*
Gateway API identity for the gatewayapi ingress driver. The Gateway, its
Certificate and the TLS Secret live in the shared gateway namespace, so the
defaults carry the release namespace: two gatewayapi releases on one cluster
would otherwise fight over the same objects. An explicitly configured
ingress.gatewayapi.gatewayName wins unchanged.
*/}}
{{- define "fulfillment-api.gatewayName" -}}
{{- .Values.ingress.gatewayapi.gatewayName | default (printf "osac-gateway-%s" .Release.Namespace) -}}
{{- end -}}

{{/*
Full DNS name (host:port) of the CIO-managed Gateway's Service. Internal
callers dial this in gatewayapi mode instead of the release-namespace
fulfillment Services, so their traffic goes directly to the Gateway's
Pods — the CIO reconciles the Service's endpoints on Pod replacement.
The Service name is the Gateway name and class name joined with a hyphen;
the CIO creates it in the gateway namespace.
*/}}
{{- define "fulfillment-api.gatewayServiceDns" -}}
{{- $gw := include "fulfillment-api.gatewayName" . -}}
{{- printf "%s-%s.%s.svc:443" $gw .Values.ingress.gatewayapi.gatewayClassName .Values.ingress.gatewayapi.gatewayNamespace -}}
{{- end -}}

{{/*
Hostname-only form of the Gateway's Service DNS name, for Certificate
SANs (SANs are hostnames without ports).
*/}}
{{- define "fulfillment-api.gatewayServiceHost" -}}
{{- $dns := include "fulfillment-api.gatewayServiceDns" . -}}
{{- trimSuffix ":443" $dns -}}
{{- end -}}

{{/*
Name of the Gateway's own Service (the first DNS label of the Service
hostname). On OpenShift the CIO creates it; on kind this chart renders it
(gateway-api/gateway-service.yaml) with that name, selecting the Envoy
Gateway proxy Pods, because Envoy Gateway's own managed Service carries a
generated name the callers cannot derive.
*/}}
{{- define "fulfillment-api.gatewayServiceName" -}}
{{- $gw := include "fulfillment-api.gatewayName" . -}}
{{- printf "%s-%s" $gw .Values.ingress.gatewayapi.gatewayClassName -}}
{{- end -}}

{{/*
Name of the frontend TLS Secret in the gateway namespace (distinct from the
release-namespace envoy secret of the same base name; the gateway copy must
also be unique per release).
*/}}
{{- define "fulfillment-api.gatewaySecretName" -}}
{{- printf "fulfillment-api-tls-%s" .Release.Namespace -}}
{{- end -}}

{{/*
Exposure mode for the internal hostname under driver=gatewayapi: "shared"
keeps it on the public Gateway (single-network installs only), "split"
serves it from a dedicated private Gateway. Split mode requires
ingress.gatewayapi.internalGateway.gatewayClassName; rendering fails
without it so the internal hostname is never silently served from the
public Gateway. Called from templates gated on driver=gatewayapi.
*/}}
{{- define "fulfillment-gatewayapi.internalMode" -}}
{{- if not .Values.ingress.gatewayapi.internalSharedIngress -}}
{{- if eq .Values.variant "kind" -}}
{{- fail "ingress.gatewayapi.internalSharedIngress must be true when variant=kind: Kind has no private load balancer, so the internal hostname stays on the shared Gateway" -}}
{{- end -}}
{{- $class := required "ingress.gatewayapi.internalGateway.gatewayClassName is required when ingress.driver=gatewayapi: the internal hostname must be served by a private Gateway backed by a provider-network-only load balancer, never the public one (single-network labs may set ingress.gatewayapi.internalSharedIngress=true instead; see the README)" .Values.ingress.gatewayapi.internalGateway.gatewayClassName -}}
{{- if eq $class .Values.ingress.gatewayapi.gatewayClassName -}}
{{- fail "ingress.gatewayapi.internalGateway.gatewayClassName must differ from ingress.gatewayapi.gatewayClassName: a private Gateway on the public class would be reachable from outside the provider network" -}}
{{- end -}}
{{- if eq (include "fulfillment-internal-gateway.name" .) (include "fulfillment-api.gatewayName" .) -}}
{{- fail "ingress.gatewayapi.internalGateway.name must differ from the public Gateway name: one Gateway object cannot carry both listener sets" -}}
{{- end -}}
{{- end -}}
{{- if .Values.ingress.gatewayapi.internalSharedIngress -}}
shared
{{- else -}}
split
{{- end -}}
{{- end -}}

{{/*
Identity of the dedicated private Gateway (split mode). Defaults keep the
release namespace in the name so two gatewayapi releases cannot fight over
the same object, mirroring fulfillment-api.gatewayName.
*/}}
{{- define "fulfillment-internal-gateway.name" -}}
{{- .Values.ingress.gatewayapi.internalGateway.name | default (printf "osac-internal-gateway-%s" .Release.Namespace) -}}
{{- end -}}

{{/*
Namespace of the private Gateway. Defaults to the shared gatewayNamespace so
both Gateways can reference the same frontend TLS Secret; any other value
renders a second Certificate copy in that namespace.
*/}}
{{- define "fulfillment-internal-gateway.namespace" -}}
{{- .Values.ingress.gatewayapi.gatewayNamespace -}}
{{- end -}}

{{/*
In-cluster "host:port" of the private Gateway's Service (split mode).
Defaults to the CIO Service naming <name>-<class>.<namespace>.svc:443;
Gateway controllers that name it differently need the
ingress.gatewayapi.internalGateway.serviceDns override.
*/}}
{{- define "fulfillment-internal-gateway.serviceDns" -}}
{{- .Values.ingress.gatewayapi.internalGateway.serviceDns | default (printf "%s-%s.%s.svc:443" (include "fulfillment-internal-gateway.name" .) .Values.ingress.gatewayapi.internalGateway.gatewayClassName (include "fulfillment-internal-gateway.namespace" .)) -}}
{{- end -}}

{{/*
Hostname-only form for Certificate SANs (SANs carry no port).
*/}}
{{- define "fulfillment-internal-gateway.serviceHost" -}}
{{- regexReplaceAll ":[0-9]+$" (include "fulfillment-internal-gateway.serviceDns" .) "" -}}
{{- end -}}

{{/*
Dial target for the controller, REST gateway and MCP server. Split mode
dials the private Gateway's Service, shared mode the public one. Only
valid under driver=gatewayapi.
*/}}
{{- define "fulfillment-api.callerGatewayServiceDns" -}}
{{- if eq (include "fulfillment-gatewayapi.internalMode" .) "split" -}}
{{- include "fulfillment-internal-gateway.serviceDns" . -}}
{{- else -}}
{{- include "fulfillment-api.gatewayServiceDns" . -}}
{{- end -}}
{{- end -}}
Return "true" when this chart should render its ServiceMonitors. A standalone
install sets serviceMonitor.enabled; the umbrella chart enables them through
global.observability, the only value Helm propagates into subcharts.
*/}}
{{- define "fulfillment-service.serviceMonitorEnabled" -}}
{{- $serviceMonitor := .Values.serviceMonitor | default dict -}}
{{- $globalObservability := (.Values.global | default dict).observability | default dict -}}
{{- if or $serviceMonitor.enabled $globalObservability.enabled -}}true{{- end -}}
{{- end -}}

{{/*
Resolve the scrape interval. The standalone serviceMonitor.interval wins when
set; otherwise the umbrella's global.observability.collection.osacControlPlane
is used. Fails rather than defaulting so no template hardcodes an interval.

Keep this in sync with the identical helper in the metering chart. A subchart
cannot call a parent or sibling template, so the resolution is duplicated.
*/}}
{{- define "fulfillment-service.serviceMonitorInterval" -}}
{{- $serviceMonitor := .Values.serviceMonitor | default dict -}}
{{- $globalObservability := (.Values.global | default dict).observability | default dict -}}
{{- $collection := $globalObservability.collection | default dict -}}
{{- $interval := $serviceMonitor.interval | default "" | toString -}}
{{- if not $interval -}}
{{- $interval = $collection.osacControlPlane | default "" | toString -}}
{{- end -}}
{{- if not $interval -}}
{{- fail "serviceMonitor.interval or global.observability.collection.osacControlPlane must be set" -}}
{{- end -}}
{{- $interval -}}
{{- end }}

{{/*
Emit the metricRelabelings that stamp every scraped sample with a visibility
label: default platform, overridden to provider for the provider-class families.
The list comes from the umbrella's global.observability.collection.
providerOnlyMetrics so this stamp and the admin gate's platform scope stay in
sync; a standalone install may override via serviceMonitor.providerOnlyMetrics.
When no provider family is configured only the platform default is emitted.

Keep this in sync with the identical helper in the sibling charts. A subchart
cannot call a parent or sibling template, so the resolution is duplicated.
*/}}
{{- define "fulfillment-service.visibilityMetricRelabelings" -}}
{{- $serviceMonitor := .Values.serviceMonitor | default dict -}}
{{- $globalObservability := (.Values.global | default dict).observability | default dict -}}
{{- $collection := $globalObservability.collection | default dict -}}
{{- $providerMetrics := $serviceMonitor.providerOnlyMetrics | default $collection.providerOnlyMetrics | default (list) -}}
- targetLabel: visibility
  replacement: platform
# Only the inventory exporter may publish the owner-info families: an
# application scrape that emits them is untrusted and dropped at scrape time.
- sourceLabels: [__name__]
  action: drop
  regex: osac_(vm|volume|hosted_cluster)_owner_info
{{- if $providerMetrics }}
- sourceLabels: [__name__]
  regex: {{ printf "(%s)" (join "|" $providerMetrics) | quote }}
  targetLabel: visibility
  replacement: provider
{{- end }}
{{- end }}
