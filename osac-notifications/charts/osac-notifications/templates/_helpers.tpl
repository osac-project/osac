{{- define "osac-notifications.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end -}}

{{- define "osac-notifications.fullname" -}}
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

{{- define "osac-notifications.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ include "osac-notifications.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "osac-notifications.selectorLabels" -}}
app.kubernetes.io/name: {{ include "osac-notifications.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "osac-notifications.kafkaClusterName" -}}
{{- .Values.kafka.clusterName | default "osac-kafka" }}
{{- end -}}

{{- define "osac-notifications.kafkaClusterNamespace" -}}
{{- .Values.kafka.clusterNamespace | default "osac-kafka" }}
{{- end -}}

{{- define "osac-notifications.kafkaBrokers" -}}
{{- .Values.kafka.brokers | default "osac-kafka-kafka-bootstrap.osac-kafka.svc.cluster.local:9093" }}
{{- end -}}

{{- define "osac-notifications.kafkaSaslUsername" -}}
osac-notifications
{{- end -}}

{{- define "osac-notifications.kafkaSaslSecretName" -}}
osac-notifications
{{- end -}}

{{/*
Init container that waits for the Kafka SASL secret in the cluster namespace
and copies its password into the shared kafka-secrets emptyDir.
Args: list of [context, saslSecretName]
*/}}
{{- define "osac-notifications.kafkaSecretsInitContainer" -}}
{{- $root := index . 0 -}}
{{- $saslSecret := index . 1 -}}
- name: fetch-kafka-secrets
  image: {{ $root.Values.cliImage | default "quay.io/openshift/origin-cli:4.20.0" }}
  env:
    - name: HOME
      value: /tmp
    - name: SOURCE_NS
      value: {{ include "osac-notifications.kafkaClusterNamespace" $root }}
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
Init container that concatenates the CLI image's system CA bundle and the
shared OSAC CA bundle (certs.caBundle) into the ca-combined emptyDir. The
service binary trusts only the Go system pool for its fulfillment gRPC
dial, its Keycloak token exchange, and webhook delivery HTTPS, and has no
CA-file flag for any of them; SSL_CERT_FILE points at the combined bundle
so the OSAC-internal endpoints and public webhook endpoints both verify.

Args: list of [context]
*/}}
{{- define "osac-notifications.caBundleInitContainer" -}}
{{- $root := index . 0 -}}
- name: build-ca-bundle
  image: {{ $root.Values.cliImage | default "quay.io/openshift/origin-cli:4.20.0" }}
  env:
    - name: HOME
      value: /tmp
  volumeMounts:
    - name: ca-bundle
      mountPath: /etc/ca-bundle
      readOnly: true
    - name: ca-combined
      mountPath: /etc/ssl/osac
    - name: tmp
      mountPath: /tmp
  securityContext:
    # Same reasoning as the Kafka init container above.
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
      cat /etc/pki/tls/certs/ca-bundle.crt /etc/ca-bundle/bundle.pem \
        > /etc/ssl/osac/ca-bundle.pem
      echo "Combined CA bundle written to /etc/ssl/osac/ca-bundle.pem."
{{- end -}}
