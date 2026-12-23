{{/* Common naming for the observability tier. The umbrella chart owns the
     single switch; this chart never creates its namespace. */}}

{{- define "osac-observability.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end -}}

{{/* Selected metrics backend: standalone (the default) or acm. The umbrella
     validates the value; here it only picks a branch. */}}
{{- define "osac-observability.backend" -}}
{{- dig "observability" "backend" "standalone" (.Values.global | default dict) | toString -}}
{{- end -}}

{{/* True when the standalone Thanos stack (Receive, Query, Store, Compactor,
     stamper and its storage config) must render. ACM uses the hub,
     admin gates and inventory exporter. The helper emits "true" or nothing: a rendered "false" would be a
     non-empty string, which every `if include` treats as true. */}}
{{- define "osac-observability.standaloneStack" -}}
{{- if and (dig "observability" "enabled" false (.Values.global | default dict)) (eq (include "osac-observability.backend" .) "standalone") -}}
true
{{- end -}}
{{- end -}}

{{- define "osac-observability.acmStack" -}}
{{- if and (dig "observability" "enabled" false (.Values.global | default dict)) (eq (include "osac-observability.backend" .) "acm") -}}
true
{{- end -}}
{{- end -}}

{{- define "osac-observability.namespace" -}}
osac-observability
{{- end -}}

{{- define "osac-observability.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: thanos
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "osac-observability.selectorLabels" -}}
app.kubernetes.io/name: thanos
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* Image reference helper. An empty tag renders "registry/repository:", which
     is not a valid reference, so validate.yaml fails the render when
     observability is enabled instead of falling back to "latest". */}}
{{- define "osac-observability.image" -}}
{{- $image := . -}}
{{- printf "%s/%s:%s" $image.registry $image.repository $image.tag -}}
{{- end -}}

{{- define "osac-observability.serviceAccountName" -}}
{{- printf "%s-thanos" .Release.Name -}}
{{- end -}}

{{/* One component label per workload so NetworkPolicies and Services can
     select a single role and the label name matches the contract in AGENTS.md. */}}
{{- define "osac-observability.componentLabels" -}}
{{ include "osac-observability.labels" .root }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "osac-observability.componentSelectorLabels" -}}
{{ include "osac-observability.selectorLabels" .root }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{/* The two admin proxies must not select each other's pods, so they carry a
     per-workload instance label instead of the release-wide one. */}}
{{- define "osac-observability.adminProxyLabels" -}}
helm.sh/chart: {{ printf "%s-%s" .root.Chart.Name .root.Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: thanos
app.kubernetes.io/instance: {{ .instance }}
app.kubernetes.io/component: query-auth-proxy
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
{{- end -}}

{{- define "osac-observability.podSecurityContext" -}}
runAsNonRoot: true
seccompProfile:
  type: RuntimeDefault
{{- end -}}

{{- define "osac-observability.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop:
    - ALL
{{- end -}}
