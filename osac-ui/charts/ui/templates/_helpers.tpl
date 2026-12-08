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
Rewrite an image reference for a mirror registry.
Keep this helper in sync with the other OSAC charts.

Arguments:
  image  - full image reference, tag, or digest
  global - the chart's global values map

When global.imageRegistry is empty the image is returned unchanged.
Otherwise the original registry host is replaced, preserving the repository
path, tag, and digest. Images without a registry host get the override
prepended.
*/}}
{{- define "osac-ui.imageRef" -}}
{{- $image := .image -}}
{{- $registry := "" -}}
{{- if .global -}}
{{- $registry = .global.imageRegistry | default "" -}}
{{- end -}}
{{- if and $registry $image -}}
{{- $parts := splitList "/" $image -}}
{{- $first := first $parts -}}
{{- if and (gt (len $parts) 1) (or (contains "." $first) (contains ":" $first) (eq $first "localhost")) -}}
{{- printf "%s/%s" (trimSuffix "/" $registry) (join "/" (rest $parts)) -}}
{{- else -}}
{{- printf "%s/%s" (trimSuffix "/" $registry) $image -}}
{{- end -}}
{{- else -}}
{{- $image -}}
{{- end -}}
{{- end }}
