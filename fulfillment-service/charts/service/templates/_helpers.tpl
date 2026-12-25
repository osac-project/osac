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
variant traffic goes directly to the Kubernetes Service on port 8000.
*/}}
{{- define "fulfillment-api.tokenIssuerUrl" -}}
{{- if eq .Values.variant "openshift" -}}
https://{{ include "fulfillment-api.hostname" . }}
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
The address plan in force: global.networking.networkClass.addressPlan when set, otherwise the default
plan derived from the enabled services (a service missing from global.services counts as enabled) and
global.networking.k8sManager. Returns JSON {overlay, fabric, lbVip, explicit}. It reads only
.Values.global, so the umbrella chart calls it too: this is the single derivation.
*/}}
{{- define "fulfillment-service.addressPlan" -}}
{{- $networking := dict -}}
{{- if .Values.global -}}
{{- $networking = .Values.global.networking | default dict -}}
{{- end -}}
{{- $plan := ($networking.networkClass | default dict).addressPlan -}}
{{- if $plan -}}
{{- toJson (dict "overlay" $plan.overlay "fabric" $plan.fabric "lbVip" $plan.lbVip "explicit" true) -}}
{{- else -}}
{{- $caas := eq (include "fulfillment-service.serviceEnabled" (list $ "caas")) "true" -}}
{{- $bmaas := eq (include "fulfillment-service.serviceEnabled" (list $ "bmaas")) "true" -}}
{{- $derived := list 0.0 1.0 0.0 -}}
{{- if and $networking.k8sManager (not $networking.fabricManager) -}}
  {{- /* Kubernetes-only profile: VMaaS only, no Fabric share. */ -}}
  {{- $derived = list 1.0 0.0 0.0 -}}
{{- else if $networking.k8sManager -}}
  {{- if $caas -}}{{- $derived = list 0.5 0.25 0.25 -}}
  {{- else if $bmaas -}}{{- $derived = list 0.5 0.5 0.0 -}}
  {{- else -}}{{- $derived = list 0.75 0.25 0.0 -}}
  {{- end -}}
{{- else if $caas -}}
  {{- $derived = list 0.0 0.75 0.25 -}}
{{- end -}}
{{- toJson (dict "overlay" (index $derived 0) "fabric" (index $derived 1) "lbVip" (index $derived 2) "explicit" false) -}}
{{- end -}}
{{- end -}}

{{/*
Whether the network managers can apply SecurityGroup rules that use protocol icmp: every manager has to declare
security_group_icmp. The OSAC Kubernetes Managers don't, and Netris and AgentlessNet do. For another Fabric Manager
global.networking.securityGroupICMP says so. The umbrella chart calls it too;
keep it equal to "osac-operator.securityGroupICMP".
*/}}
{{- define "fulfillment-service.securityGroupICMP" -}}
{{- $networking := dig "networking" dict (.Values.global | default dict) -}}
{{- if $networking.k8sManager -}}
false
{{- else if hasKey $networking "securityGroupICMP" -}}
{{- $networking.securityGroupICMP -}}
{{- else -}}
{{- has ($networking.fabricManager | default "") (list "netris" "agentless_net") -}}
{{- end -}}
{{- end -}}

{{/*
Networking installation settings, from global.networking:
- provisioningEnabled (default true): whether OSAC runs provider networking jobs. It can't change after installation.
- excludedIpv4Cidrs (default empty): canonical IPv4 CIDRs that the provider's infrastructure uses.
- fabricManager and k8sManager: the configured network managers, which the private capabilities report.
- securityGroupICMP (optional): see "fulfillment-service.securityGroupICMP".
- networkClass (optional): tenant defaults, east-west capability and Subnet address plan. Without it the
  fulfillment service uses its own defaults, except for the address plan, which is always rendered (see
  "fulfillment-service.addressPlan").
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
- --networking-security-group-icmp={{ include "fulfillment-service.securityGroupICMP" . }}
{{- with $networking.fabricManager }}
- {{ printf "--networking-fabric-manager=%s" . | quote }}
{{- end }}
{{- with $networking.k8sManager }}
- {{ printf "--networking-k8s-manager=%s" . | quote }}
{{- end }}
{{- $plan := include "fulfillment-service.addressPlan" . | fromJson }}
{{- $plan = omit $plan "explicit" }}
- {{ printf "--networking-address-plan=%s" (toJson $plan) | quote }}
{{- with $networking.networkClass }}
{{- $defaults := .defaults | default dict }}
{{- with $defaults.virtualNetworkIPv4CIDR }}
- {{ printf "--networking-default-virtual-network-ipv4-cidr=%s" . | quote }}
{{- end }}
{{- with $defaults.subnetIPv4CIDR }}
- {{ printf "--networking-default-subnet-ipv4-cidr=%s" . | quote }}
{{- end }}
{{- $rules := dict "ingressRules" ($defaults.ingressRules | default list) "egressRules" ($defaults.egressRules | default list) }}
- {{ printf "--networking-default-security-group-rules=%s" (toJson $rules) | quote }}
{{- $eastWest := .eastWestCapabilities | default dict }}
- --networking-east-west-ethernet={{ $eastWest.supportsEastWestEthernet | default false }}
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
Name of the frontend TLS Secret in the gateway namespace (distinct from the
release-namespace envoy secret of the same base name; the gateway copy must
also be unique per release).
*/}}
{{- define "fulfillment-api.gatewaySecretName" -}}
{{- printf "fulfillment-api-tls-%s" .Release.Namespace -}}
{{- end -}}
