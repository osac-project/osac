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
Dial address (host:port) for the operator's fulfillment gRPC client. The
operator chart cannot see the fulfillment subchart's values: the
gatewayapi driver dials the Gateway's own Service (the private one in
split mode), the envoy driver the internal listener. A standalone
install (global.ingressDriver empty) leaves the address empty, so the
client stays off and the pod starts without fulfillment credentials.
The umbrella always sets global.ingressDriver. An explicit
fulfillment.serverAddress always overrides.
*/}}
{{- define "osac-operator.fulfillmentServerAddress" -}}
{{- $driver := .Values.global.ingressDriver | default "" -}}
{{- if not $driver -}}
{{- /* Standalone install: the client stays off (empty address); the
umbrella always sets global.ingressDriver, so only standalone renders
land here. */ -}}
{{- else if eq $driver "gatewayapi" -}}
{{- $igw := .Values.global.gatewayapi.internalGateway -}}
{{- if and $igw.gatewayClassName (not .Values.global.gatewayapi.internalSharedIngress) -}}
{{- $name := $igw.name | default (printf "osac-internal-gateway-%s" .Release.Namespace) -}}
{{- $igw.serviceDns | default (printf "%s-%s.%s.svc:443" $name $igw.gatewayClassName ($igw.namespace | default .Values.global.gatewayapi.gatewayNamespace)) -}}
{{- else -}}
{{- $gw := .Values.global.gatewayapi.gatewayName | default (printf "osac-gateway-%s" .Release.Namespace) -}}
{{- printf "%s-%s.%s.svc:443" $gw .Values.global.gatewayapi.gatewayClassName .Values.global.gatewayapi.gatewayNamespace -}}
{{- end -}}
{{- else -}}
{{- printf "fulfillment-internal-api:8001" -}}
{{- end -}}
{{- end -}}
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
Emit the metricRelabelings that stamp every scraped sample with a visibility
label: default platform, overridden to provider for the provider-class families.
The list comes from the umbrella's global.observability.collection.
providerOnlyMetrics so this stamp and the admin gate's platform scope stay in
sync. When no provider family is configured only the platform default is emitted.

Keep this in sync with the identical helper in the sibling charts. A subchart
cannot call a parent or sibling template, so the resolution is duplicated.
*/}}
{{- define "osac-operator.visibilityMetricRelabelings" -}}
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
