{{/*
Expand the name of the chart.
*/}}
{{- define "csi-driver.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "csi-driver.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" | lower }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" | lower }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" | lower }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "csi-driver.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "csi-driver.selectorLabels" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: osac-csi-driver
{{- end }}

{{/*
Selector labels.
*/}}
{{- define "csi-driver.selectorLabels" -}}
app.kubernetes.io/name: {{ include "csi-driver.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Controller service account name.
*/}}
{{- define "csi-driver.controllerServiceAccountName" -}}
{{- if .Values.serviceAccount.controller.name }}
{{- .Values.serviceAccount.controller.name }}
{{- else }}
{{- include "csi-driver.fullname" . }}-controller
{{- end }}
{{- end }}

{{/*
Node service account name.
*/}}
{{- define "csi-driver.nodeServiceAccountName" -}}
{{- if .Values.serviceAccount.node.name }}
{{- .Values.serviceAccount.node.name }}
{{- else }}
{{- include "csi-driver.fullname" . }}-node
{{- end }}
{{- end }}

{{/*
Namespace used by namespaced CSI resources. Direct chart installations use the
Helm release namespace; the umbrella chart overrides this for the shared hub
CSI namespace.
*/}}
{{- define "csi-driver.namespace" -}}
{{- default .Release.Namespace .Values.namespace -}}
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
{{- define "osac-csi-driver.imageRef" -}}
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
