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
Dial URL for the BMF operator's Secret API client. The BMF chart cannot
see the fulfillment subchart's values: the gatewayapi driver dials the
Gateway's own Service (the private one in split mode), other drivers
the internal listener. Shared mode
(global.gatewayapi.internalSharedIngress=true) keeps the public dial
even when internalGateway.gatewayClassName is set, because shared mode
renders no private Gateway. An explicit secretAPI.url overrides.
*/}}
{{- define "bare-metal-fulfillment-operator.secretApiUrl" -}}
{{- $driver := .Values.global.ingressDriver | default "" -}}
{{- if not $driver -}}
{{- /* No driver set (an explicitly empty override when the URL is also
empty): no derivation, so the client stays off. A standalone install
uses the chart's own nonempty default URL and never reaches here. */ -}}
{{- else if eq $driver "gatewayapi" -}}
{{- $igw := .Values.global.gatewayapi.internalGateway -}}
{{- if and $igw.gatewayClassName (not .Values.global.gatewayapi.internalSharedIngress) -}}
{{- $name := $igw.name | default (printf "osac-internal-gateway-%s" .Release.Namespace) -}}
{{- $dns := $igw.serviceDns | default (printf "%s-%s.%s.svc:443" $name $igw.gatewayClassName ($igw.namespace | default .Values.global.gatewayapi.gatewayNamespace)) -}}
{{- printf "https://%s" $dns -}}
{{- else -}}
{{- $gw := .Values.global.gatewayapi.gatewayName | default (printf "osac-gateway-%s" .Release.Namespace) -}}
{{- printf "https://%s-%s.%s.svc:443" $gw .Values.global.gatewayapi.gatewayClassName .Values.global.gatewayapi.gatewayNamespace -}}
{{- end -}}
{{- else -}}
{{- printf "https://fulfillment-internal-api:8001" -}}
{{- end -}}
{{- end -}}
Emit the metricRelabelings that stamp every scraped sample with a visibility
label: default platform, overridden to provider for the provider-class families.
The list comes from the umbrella's global.observability.collection.
providerOnlyMetrics so this stamp and the admin gate's platform scope stay in
sync. When no provider family is configured only the platform default is
emitted.

Keep this in sync with the identical helper in the sibling charts. A subchart
cannot call a parent or sibling template, so the resolution is duplicated.
*/}}
{{- define "bare-metal-fulfillment-operator.visibilityMetricRelabelings" -}}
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
