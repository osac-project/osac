{{- /*
Standard Kubernetes/Helm recommended labels.
Usage: {{- include "osac.standardLabels" . | nindent X }}
*/}}
{{- define "osac.standardLabels" -}}
app.kubernetes.io/name: {{ default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion }}
{{- end }}
{{- end }}

{{- /*
URL the UI proxy dials to reach the Fulfillment API. An explicit
api.fulfillment.url wins in both modes. Empty derives it from the driver:
under the envoy driver (or when installed standalone) the UI proxy dials the
fulfillment-internal-api Service on 8001 (it needs both public and private
RPCs); under the gatewayapi driver it is the DNS name of the CIO-managed
Gateway's own Service, so UI traffic reaches the Gateway Pods directly --
the CIO reconciles that Service's endpoints, and no bridge EndpointSlices
are involved. The Service name is the Gateway name and class name joined
with a hyphen; the CIO creates it in the gateway namespace.

OSAC-8612 split mode: the UI proxy needs both public and private RPCs, so
it dials the PRIVATE Gateway's own Service instead -- the public Gateway
serves no private method on any hostname in split mode. Split mode is
selected by a non-empty global.gatewayapi.internalGateway.gatewayClassName
(mirrored from the service chart by the installer) UNLESS
global.gatewayapi.internalSharedIngress is true (shared mode renders no
private Gateway, so callers stay on the public dial); an explicit
serviceDns overrides the derived <name>-<class>.<namespace>.svc:443 form
for Gateway controllers that name their Service differently.
*/}}
{{- define "osac-ui.fulfillmentApiUrl" -}}
{{- if .Values.api.fulfillment.url -}}
{{- .Values.api.fulfillment.url -}}
{{- else if eq (.Values.global.ingressDriver | default "envoy") "gatewayapi" -}}
{{- $igw := .Values.global.gatewayapi.internalGateway -}}
{{- if and $igw.gatewayClassName (not .Values.global.gatewayapi.internalSharedIngress) -}}
{{- $name := $igw.name | default (printf "osac-gateway-internal-%s" .Release.Namespace) -}}
{{- $dns := $igw.serviceDns | default (printf "%s-%s.%s.svc:443" $name $igw.gatewayClassName ($igw.namespace | default .Values.global.gatewayapi.gatewayNamespace)) -}}
{{- printf "https://%s" $dns -}}
{{- else -}}
{{- $gw := .Values.global.gatewayapi.gatewayName | default (printf "osac-gateway-%s" .Release.Namespace) -}}
{{- printf "https://%s-%s.%s.svc:443" $gw .Values.global.gatewayapi.gatewayClassName .Values.global.gatewayapi.gatewayNamespace -}}
{{- end -}}
{{- else -}}
{{- printf "https://fulfillment-internal-api:8001" -}}
{{- end -}}
{{- end }}
