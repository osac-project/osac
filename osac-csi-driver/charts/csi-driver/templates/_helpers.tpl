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
Install mode. Each helper returns "true" or an empty string, so callers test
it with `if include ...`.
*/}}
{{- define "csi-driver.mode" -}}
{{- .Values.mode | default "all" -}}
{{- end }}

{{/*
True when the controller Deployment renders (modes all and hubController).
*/}}
{{- define "csi-driver.renderController" -}}
{{- if ne (include "csi-driver.mode" .) "guestNode" }}true{{ end -}}
{{- end }}

{{/*
True when the node half renders (modes all and guestNode).
*/}}
{{- define "csi-driver.renderNode" -}}
{{- if ne (include "csi-driver.mode" .) "hubController" }}true{{ end -}}
{{- end }}

{{/*
True when fulfillment trust and its guards apply: mode all with trust enabled.
*/}}
{{- define "csi-driver.trustEnabled" -}}
{{- if and (eq (include "csi-driver.mode" .) "all") .Values.global.fulfillmentTrust.enabled }}true{{ end -}}
{{- end }}

{{/*
Service account the hub controller uses in a guest cluster.
*/}}
{{- define "csi-driver.hubControllerServiceAccountName" -}}
osac-csi-hub-controller
{{- end }}

{{/*
True when the VAST NFS node DaemonSet renders.
*/}}
{{- define "csi-driver.vastNFSEnabled" -}}
{{- $vast := .Values.vendors.vast -}}
{{- if and $vast.enabled $vast.protocols $vast.protocols.nfs $vast.protocols.nfs.enabled }}true{{ end -}}
{{- end }}

{{/*
ServiceAccount of the VAST NFS node plugin. It has its own SCC because the
plugin needs host networking, which the shared node SCC does not allow.
*/}}
{{- define "csi-driver.vastNFSServiceAccountName" -}}
{{- include "csi-driver.fullname" . }}-vast-node-nfs
{{- end }}

{{/*
Socket directory of the VAST NFS node plugin: the block socket directory with
"-nfs" appended.
*/}}
{{- define "csi-driver.vastNFSSocketDir" -}}
{{- printf "%s-nfs" .Values.vendors.vast.node.socketPath -}}
{{- end }}

{{/*
Value of the node DaemonSet's --vendor-sockets: node.vendorSockets as given,
plus "vast/nfs=<NFS socket>" when the VAST NFS node renders and
node.vendorSockets has no "vast/nfs" entry. Protocol suffixes compare
lowercased, as the driver's parser does, so "vast/NFS" counts.
*/}}
{{- define "csi-driver.nodeVendorSockets" -}}
{{- $explicit := .Values.node.vendorSockets | default "" -}}
{{- $entries := list -}}
{{- if $explicit -}}
{{- $entries = append $entries $explicit -}}
{{- end -}}
{{- $keys := dict -}}
{{- range $pair := splitList "," $explicit -}}
{{- if trim $pair -}}
{{- $key := trim (first (splitList "=" $pair)) -}}
{{- if contains "/" $key -}}
{{- $parts := splitList "/" $key -}}
{{- $key = printf "%s/%s" (first $parts) (lower (join "/" (rest $parts))) -}}
{{- end -}}
{{- $_ := set $keys $key true -}}
{{- end -}}
{{- end -}}
{{- if and (include "csi-driver.vastNFSEnabled" .) (not (hasKey $keys "vast/nfs")) -}}
{{- $entries = append $entries (printf "vast/nfs=%s/csi.sock" (include "csi-driver.vastNFSSocketDir" .)) -}}
{{- end -}}
{{- join "," $entries -}}
{{- end }}
