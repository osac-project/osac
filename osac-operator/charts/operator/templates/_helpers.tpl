{{/*
Expand the name of the chart.
*/}}
{{- define "osac-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "osac-operator.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "osac-operator.labels" -}}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
{{ include "osac-operator.selectorLabels" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Whether the network managers can apply SecurityGroup rules that use protocol icmp: every manager has to declare
security_group_icmp. The OSAC Kubernetes Managers don't, and Netris and AgentlessNet do. For another Fabric Manager
global.networking.securityGroupICMP says so. Keep it equal to
"fulfillment-service.securityGroupICMP".
*/}}
{{- define "osac-operator.securityGroupICMP" -}}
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
Selector labels
*/}}
{{- define "osac-operator.selectorLabels" -}}
control-plane: controller-manager
app.kubernetes.io/name: {{ include "osac-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Console proxy labels
*/}}
{{- define "osac-operator.consoleProxy.labels" -}}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
{{ include "osac-operator.consoleProxy.selectorLabels" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Console proxy selector labels
*/}}
{{- define "osac-operator.consoleProxy.selectorLabels" -}}
app: {{ printf "%s-console-proxy" (include "osac-operator.fullname" .) | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "osac-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: console-proxy
{{- end }}

{{/*
Service account name
*/}}
{{- define "osac-operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.name }}
{{- .Values.serviceAccount.name }}
{{- else }}
{{- include "osac-operator.fullname" . }}
{{- end }}
{{- end }}

{{/*
Resolve a service-tier controller flag from global.services or a local override.
Args: list of [context, controllerKey, serviceKey]
  - controllerKey: key in .Values.controllers (e.g. "clusterOrder")
  - serviceKey: key in .Values.global.services (e.g. "caas")
If controllers.<controllerKey> is explicitly set, it wins.
Otherwise, falls back to global.services.<serviceKey>.enabled (default true).
*/}}
{{- define "osac-operator.controllerEnabled" -}}
{{- $ctx := index . 0 -}}
{{- $ctrlKey := index . 1 -}}
{{- $svcKey := index . 2 -}}
{{- $ctrlVal := index $ctx.Values.controllers $ctrlKey -}}
{{- if $ctrlVal | kindIs "invalid" | not -}}
{{- $ctrlVal -}}
{{- else -}}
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
{{- end -}}
{{- end }}

{{/*
Vendor controller routes as YAML: .Values.vendorControllers, plus a vast/nfs
default when csiInstall is enabled. The route reaches a controller only when
vast.protocols.nfs is enabled in the csi-backends release. A null value removes
its route. Read it with fromYaml.
*/}}
{{- define "osac-operator.vendorControllers" -}}
{{- $routes := dict }}
{{- $values := .Values.vendorControllers | default dict }}
{{- range $route, $endpoint := $values }}
{{- if not (kindIs "invalid" $endpoint) }}
{{- $_ := set $routes $route $endpoint }}
{{- end }}
{{- end }}
{{- if and .Values.csiInstall.enabled (not (hasKey $values "vast/nfs")) }}
{{- $_ := set $routes "vast/nfs" "vast-csi-controller-nfs.osac-csi-backends.svc:50051" }}
{{- end }}
{{- toYaml $routes }}
{{- end }}
