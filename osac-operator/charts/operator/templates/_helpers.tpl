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

{{/*
The ServiceMonitor renders when the umbrella chart enabled observability.
There is no standalone override: the scraper identity and CA ConfigMap it
depends on are installer-created observability resources. Keep in sync with
the identical helper in the other OSAC component charts; subcharts cannot call
sibling templates.
*/}}
{{- define "osac-operator.serviceMonitorEnabled" -}}
{{- $globalObservability := (.Values.global | default dict).observability | default dict -}}
{{- if $globalObservability.enabled -}}true{{- end -}}
{{- end }}

{{/*
Resolve the scrape interval. Fails rather than hardcoding a default.
*/}}
{{- define "osac-operator.serviceMonitorInterval" -}}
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
API group the ServiceMonitors are emitted under. standalone and the disabled
path keep monitoring.coreos.com/v1 byte-identically; ACM mode emits
monitoring.rhobs/v1, the COO group, so the platform Prometheus and UWM can no
longer select the monitors. The task-0 record marks the served rhobs versions
UNVERIFIED, so the templates gate on the group being served through
Capabilities.APIVersions and render nothing when it is not.

Keep this in sync with the identical helper in the other component charts. A
subchart cannot call a parent or sibling template, so the resolution is
duplicated.
*/}}
{{- define "osac-operator.serviceMonitorApiVersion" -}}
{{- $globalObservability := (.Values.global | default dict).observability | default dict -}}
{{- $enabled := $globalObservability.enabled | default false -}}
{{- $backend := $globalObservability.backend | default "standalone" | toString -}}
{{- if and $enabled (eq $backend "acm") -}}monitoring.rhobs/v1{{- else -}}monitoring.coreos.com/v1{{- end -}}
{{- end -}}

{{/*
True when this chart's ServiceMonitors should render under the currently
selected API group. The capability guard follows the backend: standalone
requires the coreos ServiceMonitor CRD exactly as before; ACM mode requires
the rhobs group the COO operator serves. A cluster that serves neither
renders no monitor rather than emitting an unverified API version.
*/}}
{{- define "osac-operator.serviceMonitorCrdServed" -}}
{{- $apiVersion := include "osac-operator.serviceMonitorApiVersion" . -}}
{{- if .Capabilities.APIVersions.Has (printf "%s/ServiceMonitor" $apiVersion) -}}true{{- end -}}
{{- end -}}
