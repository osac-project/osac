{{- define "osac-metering.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end -}}

{{- define "osac-metering.fullname" -}}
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
{{- end -}}

{{- define "osac-metering.osacDeploymentId" -}}
{{- .Values.global.osacDeploymentId -}}
{{- end -}}

{{- define "osac-metering.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "osac-metering.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "osac-metering.selectorLabels" -}}
app.kubernetes.io/name: {{ include "osac-metering.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "osac-metering.kafkaClusterName" -}}
{{- .Values.kafka.clusterName | default "osac-kafka" }}
{{- end -}}

{{- define "osac-metering.kafkaClusterNamespace" -}}
{{- .Values.kafka.clusterNamespace | default "osac-kafka" }}
{{- end -}}

{{- define "osac-metering.kafkaBrokers" -}}
{{- .Values.kafka.brokers | default "osac-kafka-kafka-bootstrap.osac-kafka.svc.cluster.local:9093" }}
{{- end -}}

{{- define "osac-metering.kafkaSaslUsername" -}}
osac-metering
{{- end -}}

{{- define "osac-metering.kafkaSaslSecretName" -}}
osac-metering
{{- end -}}

{{/*
Init container that waits for the Kafka SASL secret in the cluster namespace
and copies its password into the shared kafka-secrets emptyDir.
Args: list of [context, saslSecretName]
*/}}
{{- define "osac-metering.kafkaSecretsInitContainer" -}}
{{- $root := index . 0 -}}
{{- $saslSecret := index . 1 -}}
- name: fetch-kafka-secrets
  image: {{ $root.Values.cliImage | default "quay.io/openshift/origin-cli:4.20.0" }}
  env:
    - name: HOME
      value: /tmp
    - name: SOURCE_NS
      value: {{ include "osac-metering.kafkaClusterNamespace" $root }}
    - name: SASL_SECRET
      value: {{ $saslSecret }}
  volumeMounts:
    - name: kafka-secrets
      mountPath: /etc/kafka-secrets
    - name: tmp
      mountPath: /tmp
  securityContext:
    # The CLI image defaults to root, which kind refuses under the main
    # container's runAsNonRoot. OpenShift's restricted SCC assigns its own UID
    # range and rejects a pinned one, so the init container opts out of the
    # non-root requirement instead: it only reads a Secret and writes to
    # emptyDirs.
    runAsNonRoot: false
    allowPrivilegeEscalation: false
    readOnlyRootFilesystem: true
    capabilities:
      drop:
        - ALL
  resources:
    requests:
      cpu: 50m
      memory: 64Mi
    limits:
      cpu: 100m
      memory: 128Mi
  command:
    - /bin/bash
    - -euo
    - pipefail
    - -c
    - |
      DEADLINE=$((SECONDS + 300))
      wait_for_secret() {
        local name=$1 ns=$2
        echo "Waiting for secret ${name} in ${ns} (timeout 5m)..."
        until oc get secret "${name}" -n "${ns}" > /dev/null 2>&1; do
          if [ $SECONDS -ge $DEADLINE ]; then
            echo "Timed out waiting for secret ${name} in ${ns}"
            exit 1
          fi
          sleep 5
        done
      }

      wait_for_secret "${SASL_SECRET}" "${SOURCE_NS}"

      oc get secret "${SASL_SECRET}" -n "${SOURCE_NS}" -o jsonpath='{.data.password}' | base64 -d > /etc/kafka-secrets/password
      echo "Kafka SASL secret fetched."
{{- end -}}

{{/*
ACLs shared by the adapter KafkaUsers: the adapter reads every tenant's
heartbeat topic and the shared inference topic, writes every tenant's
dead-letter topic plus the inference dead-letter topic, and reads its own
consumer group.
Args: adapter user name (also the consumer group name)
*/}}
{{- define "osac-metering.adapterKafkaUserAcls" -}}
{{- $user := . -}}
- resource:
    type: topic
    name: osac.metering.heartbeat.
    patternType: prefix
  operations:
    - Read
    - Describe
  host: "*"
- resource:
    type: topic
    name: osac.metering.inference
    patternType: literal
  operations:
    - Read
    - Describe
  host: "*"
- resource:
    type: topic
    name: osac.metering.dlq.
    patternType: prefix
  operations:
    - Write
    - Describe
  host: "*"
- resource:
    type: topic
    name: osac.metering.inference.dlq
    patternType: literal
  operations:
    - Write
    - Describe
  host: "*"
- resource:
    type: group
    name: {{ $user }}
    patternType: literal
  operations:
    - Read
  host: "*"
{{- end -}}

{{/*
Return "true" when this chart should render its ServiceMonitor. A standalone
install sets serviceMonitor.enabled; the umbrella chart enables it through
global.observability, the only value Helm propagates into subcharts.
*/}}
{{- define "osac-metering.serviceMonitorEnabled" -}}
{{- $serviceMonitor := .Values.serviceMonitor | default dict -}}
{{- $globalObservability := (.Values.global | default dict).observability | default dict -}}
{{- if or $serviceMonitor.enabled $globalObservability.enabled -}}true{{- end -}}
{{- end -}}

{{/*
Resolve the scrape interval. The standalone serviceMonitor.interval wins when
set; otherwise the umbrella's global.observability.collection.osacControlPlane
is used. Fails rather than defaulting so no template hardcodes an interval.

Keep this in sync with the identical helper in the fulfillment chart. A
subchart cannot call a parent or sibling template, so the resolution is
duplicated.
*/}}
{{- define "osac-metering.serviceMonitorInterval" -}}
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
{{- end -}}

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
{{- define "osac-metering.serviceMonitorApiVersion" -}}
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
{{- define "osac-metering.serviceMonitorCrdServed" -}}
{{- $apiVersion := include "osac-metering.serviceMonitorApiVersion" . -}}
{{- if .Capabilities.APIVersions.Has (printf "%s/ServiceMonitor" $apiVersion) -}}true{{- end -}}
{{- end -}}
