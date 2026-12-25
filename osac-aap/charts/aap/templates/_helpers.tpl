{{/*
Expand the name of the chart.
*/}}
{{- define "osac-aap.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "osac-aap.fullname" -}}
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
{{- define "osac-aap.labels" -}}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: {{ include "osac-aap.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
AAP instance name
*/}}
{{- define "osac-aap.instanceName" -}}
{{- .Values.aap.instance.name }}
{{- end }}

{{/*
AAP gateway hostname (service name)
*/}}
{{- define "osac-aap.gatewayHostname" -}}
{{- include "osac-aap.instanceName" . }}
{{- end }}

{{/*
AAP EDA hostname
*/}}
{{- define "osac-aap.edaHostname" -}}
{{- printf "%s-eda-api" (include "osac-aap.instanceName" .) }}
{{- end }}

{{/*
Shared wait-for-aap readiness script (bootstrap-job.yaml, create-api-token.yaml).
Wall-clock-bounded (1500s epoch deadline, not iteration count) since each
iteration can take up to ~65s worst case -- keep activeDeadlineSeconds above this.
The AAP addresses come from osac-aap.urlEnv.
*/}}
{{- define "osac-aap.waitForAapScript" -}}
echo "Checking AAP controller and gateway readiness..."

# A threshold < 1 would satisfy the streak check immediately, reintroducing the race.
case "${AAP_READINESS_CONSECUTIVE_SUCCESSES}" in
  ''|*[!0-9]*)
    echo "ERROR: AAP_READINESS_CONSECUTIVE_SUCCESSES must be a positive integer, got '${AAP_READINESS_CONSECUTIVE_SUCCESSES}'"
    exit 1
    ;;
esac
if [ "${AAP_READINESS_CONSECUTIVE_SUCCESSES}" -lt 1 ]; then
  echo "ERROR: AAP_READINESS_CONSECUTIVE_SUCCESSES must be >= 1, got '${AAP_READINESS_CONSECUTIVE_SUCCESSES}'"
  exit 1
fi

echo "Waiting for AAP to be ready (${AAP_READINESS_CONSECUTIVE_SUCCESSES} consecutive successful checks required)..."

# netrc avoids leaking the password via curl -u's process args; cleaned up via
# trap since /tmp is a shared emptyDir mounted by later containers too.
trap 'rm -f /tmp/.netrc' EXIT
# curl matches netrc entries by host name only.
AAP_NETRC_HOST="${AAP_GATEWAY_URL#*://}"
( umask 077; printf 'machine %s\nlogin admin\npassword %s\n' "${AAP_NETRC_HOST%%[:/]*}" "${AAP_PASSWORD}" > /tmp/.netrc )

POLL_INTERVAL=5
AUTH_FAILURE_LIMIT=5
consecutive_successes=0
auth_failures=0
READINESS_DEADLINE=$(( $(date +%s) + 1500 ))
i=0
while [ "$(date +%s)" -lt "${READINESS_DEADLINE}" ]; do
  i=$((i + 1))
  # Use the same gateway route as the license module. The direct Controller
  # Service can answer before the gateway has a healthy Controller upstream.
  curl -sf --connect-timeout 5 --max-time 15 \
    "${AAP_CONTROLLER_PING_URL}" \
    | grep -q 'version'
  controller_ping="${?}"

  if [ "${controller_ping}" -ne 0 ]; then
    consecutive_successes=0
    echo "Attempt $i: controller_ping=fail gateway_ping=skipped auth=skipped delete=skipped streak: ${consecutive_successes}/${AAP_READINESS_CONSECUTIVE_SUCCESSES}"
    echo "AAP is not ready, waiting ${POLL_INTERVAL} seconds..."
    sleep "${POLL_INTERVAL}"
    continue
  fi

  curl -sf --connect-timeout 5 --max-time 15 \
    "${AAP_GATEWAY_URL}/api/gateway/v1/ping/" \
    | grep -q 'good'
  gateway_ping="${?}"

  if [ "${gateway_ping}" -ne 0 ]; then
    consecutive_successes=0
    echo "Attempt $i: controller_ping=ok gateway_ping=fail auth=skipped delete=skipped streak: ${consecutive_successes}/${AAP_READINESS_CONSECUTIVE_SUCCESSES}"
    echo "AAP is not ready, waiting ${POLL_INTERVAL} seconds..."
    sleep "${POLL_INTERVAL}"
    continue
  fi

  response=$(curl -s --connect-timeout 5 --max-time 15 -w '\n%{http_code}' -X POST \
    --netrc-file /tmp/.netrc \
    "${AAP_GATEWAY_URL}/api/gateway/v1/tokens/" \
    -H "Content-Type: application/json" -d '{"description": "readiness-check", "scope": "read"}')
  auth_code=$(echo "${response}" | tail -1)

  if [ "${auth_code}" = "200" ] || [ "${auth_code}" = "201" ]; then
    auth_failures=0
    auth_body=$(echo "${response}" | sed '$d')
    token_id=$(echo "${auth_body}" | python3 -c "import sys,json; print(json.load(sys.stdin)['id'])" 2>/dev/null)

    if [ -z "${token_id}" ]; then
      consecutive_successes=0
      delete_code="skipped"
      # Not logging auth_body: it may contain the live token value.
      echo "WARNING: readiness-check token created but its ID could not be parsed from the response"
    else
      delete_code=$(curl -s -o /dev/null -w '%{http_code}' --connect-timeout 5 --max-time 15 \
        -X DELETE --netrc-file /tmp/.netrc \
        "${AAP_GATEWAY_URL}/api/gateway/v1/tokens/${token_id}/")
      case "${delete_code}" in
        2??)
          consecutive_successes=$((consecutive_successes + 1))
          ;;
        *)
          consecutive_successes=0
          echo "WARNING: readiness-check token cleanup failed (delete_code='${delete_code}')"
          ;;
      esac
    fi
    echo "Attempt $i: controller_ping=ok gateway_ping=ok auth=${auth_code} delete=${delete_code} streak: ${consecutive_successes}/${AAP_READINESS_CONSECUTIVE_SUCCESSES}"
  else
    consecutive_successes=0
    if [ "${auth_code}" = "401" ] || [ "${auth_code}" = "403" ]; then
      auth_failures=$((auth_failures + 1))
      echo "WARNING: AAP authentication rejected (HTTP ${auth_code}), consecutive auth failures: ${auth_failures}/${AUTH_FAILURE_LIMIT}"
      if [ "${auth_failures}" -ge "${AUTH_FAILURE_LIMIT}" ]; then
        echo "ERROR: AAP authentication is failing repeatedly -- check AAP_PASSWORD/admin credentials"
        exit 1
      fi
    else
      auth_failures=0
    fi
    echo "Attempt $i: controller_ping=ok gateway_ping=ok auth=${auth_code} delete=skipped streak: ${consecutive_successes}/${AAP_READINESS_CONSECUTIVE_SUCCESSES}"
  fi

  if [ "${consecutive_successes}" -ge "${AAP_READINESS_CONSECUTIVE_SUCCESSES}" ]; then
    echo "AAP is ready!"
    exit 0
  fi

  echo "AAP is not ready, waiting ${POLL_INTERVAL} seconds..."
  sleep "${POLL_INTERVAL}"
done
echo "Timeout waiting for AAP."
exit 1
{{- end }}

{{/*
Polls for the AAP admin-password Secret before wait-for-aap mounts it via
secretKeyRef -- otherwise a missing Secret at pod-schedule time blocks the
whole pod in Init:CreateContainerConfigError with no log output.
*/}}
{{- define "osac-aap.waitForAdminSecretScript" -}}
echo "Waiting for AAP admin password Secret to be created by the operator..."
for i in {1..60}; do
  if oc get secret "${AAP_ADMIN_SECRET_NAME}" -n "${NAMESPACE}" --request-timeout=10s >/dev/null 2>&1; then
    echo "Found admin password Secret."
    exit 0
  fi
  echo "Attempt $i: admin password Secret not found yet, waiting 5 seconds..."
  sleep 5
done
echo "ERROR: Timed out waiting for admin password Secret to be created."
exit 1
{{- end }}

{{/*
AAP addresses for the wait and token scripts: the in-cluster services, or an
external AAP at controllerUrl (aap.instance.enabled=false), verified against
the ca-bundle ConfigMap.
*/}}
{{- define "osac-aap.urlEnv" -}}
{{- if .Values.aap.instance.enabled -}}
- name: AAP_GATEWAY_URL
  value: "http://{{ include "osac-aap.gatewayHostname" . }}"
- name: AAP_CONTROLLER_PING_URL
  value: "http://{{ include "osac-aap.gatewayHostname" . }}/api/controller/v2/ping/"
{{- else -}}
{{- /* AAP 2.6 splits the platform gateway from the controller API: the
gateway serves /api/gateway/v1 and the controller /api/controller/v2, on
separate routes. An external-AAP install needs both URLs; gatewayUrl
defaults to controllerUrl for deployments that serve both on one host. */}}
- name: AAP_GATEWAY_URL
  value: {{ required "controllerUrl is required when aap.instance.enabled is false" (coalesce .Values.gatewayUrl .Values.controllerUrl) | quote }}
- name: AAP_CONTROLLER_PING_URL
  value: "{{ .Values.controllerUrl }}/api/controller/v2/ping/"
- name: CURL_CA_BUNDLE
  value: /etc/ca-bundle/bundle.pem
{{- end -}}
{{- end }}

{{/* Shared wait-for-aap init container env/volumeMounts/resources/securityContext. */}}
{{- define "osac-aap.waitForAapContainerSpec" -}}
env:
- name: HOME
  value: /tmp
{{- include "osac-aap.urlEnv" . | nindent 0 }}
- name: AAP_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ include "osac-aap.instanceName" . }}-admin-password
      key: password
- name: AAP_READINESS_CONSECUTIVE_SUCCESSES
  value: {{ .Values.bootstrap.readinessConsecutiveSuccesses | quote }}
volumeMounts:
- name: tmp
  mountPath: /tmp
- name: ca-bundle
  mountPath: /etc/ca-bundle
  readOnly: true
resources:
  requests:
    cpu: 50m
    memory: 128Mi
  limits:
    cpu: 200m
    memory: 256Mi
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  runAsNonRoot: true
  capabilities:
    drop: ["ALL"]
{{- end }}

{{/* Shared wait-for-admin-secret init container env/volumeMounts/resources/securityContext. */}}
{{- define "osac-aap.waitForAdminSecretContainerSpec" -}}
env:
- name: HOME
  value: /tmp
- name: NAMESPACE
  valueFrom:
    fieldRef:
      fieldPath: metadata.namespace
- name: AAP_ADMIN_SECRET_NAME
  value: {{ printf "%s-admin-password" (include "osac-aap.instanceName" .) | quote }}
volumeMounts:
- name: tmp
  mountPath: /tmp
resources:
  requests:
    cpu: 50m
    memory: 128Mi
  limits:
    cpu: 200m
    memory: 256Mi
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  runAsNonRoot: true
  capabilities:
    drop: ["ALL"]
{{- end }}

{{/*
Name of the ConfigMap recording the fingerprint of the inputs applied by the
last successful bootstrap run.
*/}}
{{- define "osac-aap.bootstrapStateName" -}}
{{- printf "%s-bootstrap-state" (include "osac-aap.fullname" .) }}
{{- end }}

{{/*
Fingerprint of everything the config-as-code playbook reads, except the inputs
that are only known at run time (see bootstrapIdentityScript): the project
content, the subscription manifest Secret and the external Fulfillment reader
Secret/ConfigMap. Here: the rendered templates that become the config-as-code
secrets and the instance groups, plus the images the run uses. Bump algorithm=
whenever the inputs or the way they are folded in change, so existing markers
stop matching.
*/}}
{{- define "osac-aap.bootstrapInputsHash" -}}
{{- $config := printf "%s\n---\n%s\n---\n%s"
  (include (print $.Template.BasePath "/config-as-code-secret.yaml") .)
  (include (print $.Template.BasePath "/config-as-code-manifest.yaml") .)
  (include (print $.Template.BasePath "/instance-groups.yaml") .) -}}
{{- $images := printf "algorithm=v3\nbootstrap=%s\nee=%s\neePull=%s"
  .Values.bootstrap.image
  (.Values.configAsCode.eeImage | default "")
  (.Values.configAsCode.eeImagePull | default "") -}}
{{- printf "%s\n---\n%s" $config $images | sha256sum -}}
{{- end }}

{{/*
Fingerprints the bootstrap inputs before the playbook runs and decides whether
the run can be skipped. Writes the fingerprint to /state/identity for the
bootstrap container, and /state/skip when the playbook can be skipped.
*/}}
{{- define "osac-aap.bootstrapIdentityScript" -}}
set -eu
FORCE_RUN=false
if [ -n "${AAP_PROJECT_ARCHIVE_URI:-}" ]; then
  echo "Fingerprinting the project archive"
  archive_file=$(mktemp)
  if ! curl -fsSL --max-time 300 --max-redirs 5 -o "${archive_file}" "${AAP_PROJECT_ARCHIVE_URI:-}"; then
    echo "ERROR: failed to download the project archive; refusing to record an identity."
    rm -f "${archive_file}"
    exit 1
  fi
  if [ ! -s "${archive_file}" ]; then
    echo "ERROR: the project archive is empty; refusing to record an identity."
    rm -f "${archive_file}"
    exit 1
  fi
  project="archive:$(sha256sum "${archive_file}" | cut -d' ' -f1)"
  rm -f "${archive_file}"
else
  # A git ref can move without any chart change, and this image carries no git
  # client to resolve it, so a git project can never be proven unchanged.
  echo "Project is a git ref, which cannot be fingerprinted: always running."
  project="git:${AAP_PROJECT_GIT_URI:-default}:${AAP_PROJECT_GIT_BRANCH:-default}:$(date +%s%N)"
fi
# Fold the subscription manifest into the fingerprint: replacing license.zip
# must invalidate the skip state, because the subscription playbook applies it.
# If the manifest is unreadable the run cannot be proven unchanged, so it always
# runs.
manifest_listing=""
if [ -d /var/secrets/config-as-code-manifest ]; then
  # Secret volumes project keys as symlinks into a timestamped directory whose
  # path changes per pod, so hash relative to the resolved ..data projection
  # instead.
  manifest_root=/var/secrets/config-as-code-manifest
  if [ -d "${manifest_root}/..data" ]; then
    manifest_root="${manifest_root}/..data"
  fi
  manifest_listing=$(cd "${manifest_root}" && find . -type f -exec sha256sum {} + 2>/dev/null | sort) || manifest_listing=""
fi
if [ -z "${manifest_listing}" ]; then
  echo "The bootstrap manifest Secret is unreadable or empty: the playbook will always run."
  manifest_fingerprint="unreadable"
  FORCE_RUN=true
else
  manifest_fingerprint=$(printf '%s' "${manifest_listing}" | sha256sum | cut -d' ' -f1)
fi
# Fold the Fulfillment reader inputs into the fingerprint too: they reach
# both bootstrap containers as environment values (see
# bootstrapStateContainerSpec), so fingerprint the exact values configure
# consumes instead of re-reading the objects from the API. The kubelet
# resolves both containers' environment from one cache moments apart, so the
# recorded identity always describes the reader configure actually applied;
# a rotated reader fails the next comparison, and configure re-runs.
reader_fingerprint=$(printf '%s\0%s\0%s\0' "${OSAC_AAP_SECRET_READER_CLIENT_SECRET:-}" "${OSAC_AAP_SECRET_READER_ISSUER_URL:-}" "${OSAC_AAP_SECRET_READER_API_URL:-}" | sha256sum | cut -d' ' -f1)
identity=$(printf '%s\n%s\n%s\n%s\n' "{{ include "osac-aap.bootstrapInputsHash" . }}" "${project}" "manifest:${manifest_fingerprint}" "reader:${reader_fingerprint}" | sha256sum | cut -d' ' -f1)
printf '%s' "${identity}" > /state/identity
echo "Bootstrap identity ${identity}"
if [ "${FORCE_RUN}" = "true" ]; then
  echo "Cannot prove the subscription manifest is unchanged: running."
  exit 0
fi
if [ "${BOOTSTRAP_SKIP_WHEN_UNCHANGED}" != "true" ]; then
  echo "bootstrap.skipWhenUnchanged is off: running."
  exit 0
fi
marker=""
if [ -r /marker/identity ]; then
  marker=$(cat /marker/identity)
fi
if [ -n "${marker}" ] && [ "${marker}" = "${identity}" ]; then
  echo "Inputs unchanged since the last successful run ${marker}: skipping."
  : > /state/skip
  exit 0
fi
echo "Inputs changed since the last successful run ${marker:-none}: running."
{{- end }}

{{/*
Bootstrap container entrypoint: honour the skip decision, clear the recorded
identity (so a failed run cannot match the stale marker), run the playbook and
record the fingerprint of what was applied. Recording after the playbook is
what makes the next identical upgrade skippable.
*/}}
{{- define "osac-aap.bootstrapRunScript" -}}
set -eu
if [ -f /state/skip ]; then
  echo "Bootstrap inputs unchanged: nothing to apply."
  exit 0
fi
# Clear the recorded identity before applying: when this run fails, the next
# upgrade must not match the stale marker and skip over a half-applied state.
# set -e stops the job if the clear fails, before any change is applied.
echo "Clearing the recorded bootstrap identity before applying."
oc -n "${NAMESPACE}" patch configmap {{ include "osac-aap.bootstrapStateName" . }} \
  --type=merge -p '{"data":{"identity":""}}'
ansible-playbook -e aap_bootstrap=true{{ if .Values.aap.instance.enabled }} osac.config_as_code.subscription{{ end }} osac.config_as_code.configure
identity=$(cat /state/identity)
echo "Recording bootstrap identity ${identity}"
oc -n "${NAMESPACE}" patch configmap {{ include "osac-aap.bootstrapStateName" . }} \
  --type=merge -p "{\"data\":{\"identity\":\"${identity}\"}}" ||
  echo "WARNING: could not record the bootstrap identity; the next upgrade reruns."
{{- end }}

{{/* Shared bootstrap-state init container env/volumeMounts/resources/securityContext. */}}
{{- define "osac-aap.bootstrapStateContainerSpec" -}}
env:
- name: HOME
  value: /tmp
# The reader values must be fingerprinted through the same environment the
# bootstrap container consumes in bootstrap-job.yaml (see the reader fold in
# bootstrapIdentityScript): a separate API read could record a reader value
# configure never received after a rotation, and re-enable the stale skip.
# Both objects are optional, like their bootstrap-container counterparts.
- name: OSAC_AAP_SECRET_READER_CLIENT_SECRET
  valueFrom:
    secretKeyRef:
      name: aap-fulfillment-secret-reader
      key: client-secret
      optional: true
- name: OSAC_AAP_SECRET_READER_ISSUER_URL
  valueFrom:
    configMapKeyRef:
      name: aap-fulfillment-secret-reader
      key: OSAC_AAP_SECRET_READER_ISSUER_URL
      optional: true
- name: OSAC_AAP_SECRET_READER_API_URL
  valueFrom:
    configMapKeyRef:
      name: aap-fulfillment-secret-reader
      key: OSAC_AAP_SECRET_READER_API_URL
      optional: true
# Both URIs can carry credentials in the userinfo portion, so read them from
# the config-as-code Secret instead of inlining them in the pod spec. They are
# optional: unset values are legitimately absent from the Secret.
- name: AAP_PROJECT_ARCHIVE_URI
  valueFrom:
    secretKeyRef:
      name: {{ .Values.configAsCode.secret }}
      key: AAP_PROJECT_ARCHIVE_URI
      optional: true
- name: AAP_PROJECT_GIT_URI
  valueFrom:
    secretKeyRef:
      name: {{ .Values.configAsCode.secret }}
      key: AAP_PROJECT_GIT_URI
      optional: true
- name: AAP_PROJECT_GIT_BRANCH
  value: {{ .Values.configAsCode.projectGitBranch | default "" | quote }}
- name: BOOTSTRAP_SKIP_WHEN_UNCHANGED
  value: {{ .Values.bootstrap.skipWhenUnchanged | quote }}
volumeMounts:
- name: tmp
  mountPath: /tmp
- name: bootstrap-state
  mountPath: /state
- name: bootstrap-state-marker
  mountPath: /marker
# The subscription manifest is folded into the fingerprint (see
# bootstrapIdentityScript), so the init container needs the same read-only view
# as the bootstrap container.
- name: config-as-code-manifest-volume
  mountPath: /var/secrets/config-as-code-manifest
  readOnly: true
resources:
  requests:
    cpu: 50m
    memory: 128Mi
  limits:
    cpu: 200m
    memory: 256Mi
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  runAsNonRoot: true
  capabilities:
    drop: ["ALL"]
{{- end }}

{{/*
Job environment that names the OSAC CSI charts (csiCharts), for the instance
groups whose jobs install them. Empty values are left out. Usage:
  include "osac-aap.csiChartEnv" (dict "Values" .Values "backends" true)
*/}}
{{- define "osac-aap.csiChartEnv" -}}
{{- $charts := .Values.csiCharts | default dict -}}
{{- $driver := $charts.driver | default dict -}}
{{- $env := dict "OSAC_CSI_DRIVER_CHART_REF" ($driver.ref | default "") "OSAC_CSI_DRIVER_CHART_VERSION" ($driver.version | default "") -}}
{{- $image := $driver.image | default dict -}}
{{- $_ := set $env "OSAC_CSI_DRIVER_IMAGE_REPOSITORY" ($image.repository | default "") -}}
{{- $_ = set $env "OSAC_CSI_DRIVER_IMAGE_TAG" ($image.tag | default "") -}}
{{- $_ = set $env "OSAC_CSI_DRIVER_IMAGE_PULL_POLICY" ($image.pullPolicy | default "") -}}
{{- if .backends -}}
{{- $backends := $charts.backends | default dict -}}
{{- $_ := set $env "OSAC_CSI_BACKENDS_CHART_REF" ($backends.ref | default "") -}}
{{- $_ = set $env "OSAC_CSI_BACKENDS_CHART_VERSION" ($backends.version | default "") -}}
{{- end -}}
{{- toYaml $env -}}
{{- end }}

{{/*
Dial URL for the AAP publish-templates job to reach the internal
fulfillment API. The AAP chart cannot see the fulfillment subchart's
values: the gatewayapi driver dials the Gateway's own Service (the
private one in split mode); other drivers keep the internal listener
URL. An explicit OSAC_FULFILLMENT_SERVICE_URI always overrides.
*/}}
{{- define "osac-aap.fulfillmentServiceUri" -}}
{{- if eq (.Values.global.ingressDriver | default "envoy") "gatewayapi" -}}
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
