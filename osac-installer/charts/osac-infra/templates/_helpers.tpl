{{- define "osac-infra.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "osac-infra.fullname" -}}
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

{{- define "osac-infra.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "osac-infra.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "osac-infra.hookLabels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "osac-infra.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Pod security context shared by the credential-generation Jobs. The explicit
runAsNonRoot requirement applies to both the default OpenShift path and the
numeric security context used by Kind profiles.
*/}}
{{- define "osac-infra.cliJobPodSecurityContext" -}}
runAsNonRoot: true
{{- with .Values.cliJobPodSecurityContext }}
{{- with .runAsUser }}
runAsUser: {{ . }}
{{- end }}
{{- with .runAsGroup }}
runAsGroup: {{ . }}
{{- end }}
{{- with .fsGroup }}
fsGroup: {{ . }}
{{- end }}
{{- end }}
{{- end }}

{{/*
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
{{- define "osac-infra.imageRef" -}}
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
