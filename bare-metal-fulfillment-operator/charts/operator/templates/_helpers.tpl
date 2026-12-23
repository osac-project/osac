{{/*
bare-metal-fulfillment-operator chart helpers
*/}}
{{- define "bare-metal-fulfillment-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "bare-metal-fulfillment-operator.fullname" -}}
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
{{- define "bare-metal-fulfillment-operator.labels" -}}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
{{ include "bare-metal-fulfillment-operator.selectorLabels" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "bare-metal-fulfillment-operator.selectorLabels" -}}
control-plane: controller-manager
app.kubernetes.io/name: {{ include "bare-metal-fulfillment-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Whether the metrics ServiceMonitor and its scraper identity render. The
umbrella chart drives this through global.observability; there is no
standalone override because the scraper Secret and CA ConfigMap are
installer-created observability resources. Identical helpers exist in sibling
charts because Helm subcharts cannot call each other's templates.
*/}}
{{- define "bare-metal-fulfillment-operator.serviceMonitorEnabled" -}}
{{- $globalObservability := (.Values.global | default dict).observability | default dict -}}
{{- if $globalObservability.enabled -}}true{{- end -}}
{{- end }}

{{/*
Scrape interval: serviceMonitor.interval, else the control-plane collection
interval. Failing here keeps a missing interval from rendering an invalid
ServiceMonitor.
*/}}
{{- define "bare-metal-fulfillment-operator.serviceMonitorInterval" -}}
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
Service account name
*/}}
{{- define "bare-metal-fulfillment-operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "bare-metal-fulfillment-operator.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- required "serviceAccount.name must be set when serviceAccount.create=false" .Values.serviceAccount.name }}
{{- end }}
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
{{- define "bare-metal-fulfillment-operator.serviceMonitorApiVersion" -}}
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
{{- define "bare-metal-fulfillment-operator.serviceMonitorCrdServed" -}}
{{- $apiVersion := include "bare-metal-fulfillment-operator.serviceMonitorApiVersion" . -}}
{{- if .Capabilities.APIVersions.Has (printf "%s/ServiceMonitor" $apiVersion) -}}true{{- end -}}
{{- end -}}
