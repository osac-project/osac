{{/*
Rewrite an image reference for a mirror registry.

Arguments:
  image  - full image reference, tag, or digest
  global - the chart's global values map

When global.imageRegistry is empty the image is returned unchanged.
Otherwise the original registry host is replaced, preserving the repository
path, tag, and digest. Images without a registry host get the override
prepended.
*/}}
{{- define "osac-common.imageRef" -}}
{{- $image := .image -}}
{{- $registry := "" -}}
{{- with .global -}}
{{- $registry = .imageRegistry | default "" -}}
{{- end -}}
{{- if and $registry (not (regexMatch "^((localhost(:[0-9]+)?|[A-Za-z0-9][A-Za-z0-9._-]*\\.[A-Za-z0-9][A-Za-z0-9._-]*(:[0-9]+)?|[A-Za-z0-9][A-Za-z0-9-]*:[0-9]+)(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)*/?)?$" $registry)) -}}
{{- fail "global.imageRegistry must be a registry host with an optional lowercase path, without a scheme or whitespace" -}}
{{- end -}}
{{- if and $registry $image -}}
{{- $registry = trimSuffix "/" $registry -}}
{{- $parts := splitList "/" $image -}}
{{- $first := first $parts -}}
{{- if and (gt (len $parts) 1) (or (contains "." $first) (contains ":" $first) (eq $first "localhost")) -}}
{{- $image = join "/" (rest $parts) -}}
{{- end -}}
{{- printf "%s/%s" $registry $image -}}
{{- else -}}
{{- $image -}}
{{- end -}}
{{- end }}
