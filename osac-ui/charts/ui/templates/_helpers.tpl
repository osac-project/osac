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
*/}}
{{- define "osac-ui.fulfillmentApiUrl" -}}
{{- if .Values.api.fulfillment.url -}}
{{- .Values.api.fulfillment.url -}}
{{- else if eq (.Values.global.ingressDriver | default "envoy") "gatewayapi" -}}
{{- $gw := .Values.global.gatewayapi.gatewayName | default (printf "osac-gateway-%s" .Release.Namespace) -}}
{{- printf "https://%s-%s.%s.svc:443" $gw .Values.global.gatewayapi.gatewayClassName .Values.global.gatewayapi.gatewayNamespace -}}
{{- else -}}
{{- printf "https://fulfillment-internal-api:8001" -}}
{{- end -}}
{{- end }}
