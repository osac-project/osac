#!/usr/bin/env python3
"""Exercise every scripts/vcluster/ lifecycle script with stubbed CLIs.

Runs the real create/delete phases of common.sh, vcluster-runtime.sh,
keycloak-realm.sh, kafka-users.sh, openbao-namespace.sh,
bootstrap-vcluster.sh, overlay.sh, publish-routes.sh and vcluster-run.sh
against bash stubs for kubectl, oc, helm, curl, bao, openssl, vcluster and
make. The stubs log every argument they receive to MOCK_LOG, so the tests
assert phase ordering, command shape and the pinned render values; because
the scripts pass every secret through files instead of command lines, the
full-argument log also proves no secret value leaks. The AAP endpoints the
deleted aap-org.sh used are gone (the aap chart's config-as-code owns them
now): the curl stub serves only the Keycloak admin API, and any other URL
fails loudly.

Every child process runs under an allowlist environment built from
scratch -- PATH (stub bin + system), HOME, TMPDIR, the MOCK_* knobs and the
explicit test inputs -- never os.environ. The Makefile exports variables
such as AAP_LICENSE_FILE, and the previous test suite leaked them into the
scripts under test; the allowlist kills that class permanently, and the
HermeticEnvironmentTests class proves it by poisoning the test process's
own environment (and by control runs showing the poison would change the
scripts' behavior if it ever reached them).
"""

import base64
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock


INSTALLER = Path(__file__).resolve().parents[2]
VCLUSTER = INSTALLER / "scripts" / "vcluster"
COMMON = VCLUSTER / "common.sh"
RUNTIME = VCLUSTER / "vcluster-runtime.sh"
KEYCLOAK = VCLUSTER / "keycloak-realm.sh"
KAFKA = VCLUSTER / "kafka-users.sh"
OPENBAO = VCLUSTER / "openbao-namespace.sh"
BOOTSTRAP = VCLUSTER / "bootstrap-vcluster.sh"
OVERLAY = VCLUSTER / "overlay.sh"
PUBLISH = VCLUSTER / "publish-routes.sh"
RUNNER = VCLUSTER / "vcluster-run.sh"
REALM_JSON_SOURCE = INSTALLER / "charts" / "osac-infra" / "files" / "realm.json"
BUNDLED_OPENBAO = (INSTALLER / "charts" / "osac-infra" / "templates"
                   / "bundled-openbao.yaml")

RUN = "run1"
DOMAIN = "apps.ci.example.com"
AAP_HOST = f"osac-aap.{DOMAIN}"
AAP_URL = f"https://{AAP_HOST}"
# The gateway route shares the instance name; the stub serves both routes.
GATEWAY_HOST = f"gateway-{AAP_HOST}"
GATEWAY_URL = f"https://{GATEWAY_HOST}"
KEYCLOAK_BASE = f"https://keycloak-keycloak.{DOMAIN}"
ORDERS_NAMESPACE = "osac"
INSTANCE_LABEL_KEY = "osac.openshift.io/instance"

SYSTEM_PATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"


def b64(text):
    return base64.b64encode(text.encode()).decode()


# ── shared command stubs ────────────────────────────────────────────────────
# Every stub appends its full argument list to MOCK_LOG first, so ordering
# assertions and the no-secret-leak greps see exactly what the scripts ran.

KUBECTL_STUB = r"""
set -uo pipefail
printf 'kubectl %s\n' "$*" >> "$MOCK_LOG"

positional=()
kc="" ns="" out="" label=""
while (( $# )); do
  a="$1"; shift
  val=""
  case "$a" in
    --kubeconfig|--namespace|-n|-o|-l|--selector|--container|--field-selector)
      val="${1:-}"; shift ;;
    -i|--ignore-not-found|--overwrite|--dry-run=client|--all) ;;
    --)
      while (( $# )); do positional+=("$1"); shift; done
      break ;;
    *) positional+=("$a") ;;
  esac
  case "$a" in
    --kubeconfig) kc="$val" ;;
    --namespace|-n) ns="$val" ;;
    -o) out="$val" ;;
    -l|--selector) label="$val" ;;
  esac
done
set -- "${positional[@]}"
cmd="${1:-}"

not_found() {
  echo "Error from server (NotFound): $1 not found" >&2
  exit 1
}

case "$cmd" in
  get)
    resource="$2"; name="${3:-}"
    case "$resource" in
      clusterversion)
        # The overlay reads the outer cluster's OpenShift version for the
        # printed install command's CLUSTER_OCP_VERSION.
        printf '%s\n' "${MOCK_OCP_VERSION:-4.22.0}"
        exit 0 ;;
      namespace|namespaces)
        if [[ "$resource" == namespaces ]]; then
          printf '%s\n' "${MOCK_NAMESPACES:-}"
          exit 0
        fi
        if [[ -z "$name" ]]; then
          # Cluster-scoped listing with the minted vcluster kubeconfig.
          if [[ "${MOCK_VERIFY_FAILURE:-0}" == 1 ]]; then
            echo "error: the minted kubeconfig cannot reach the vcluster API" >&2
            exit 1
          fi
          echo "namespace/default"
          exit 0
        fi
        case "$out" in
          *uid-range*)
            attempts_file="${MOCK_LOG}.uid-attempts"
            attempt=0
            [[ -f "$attempts_file" ]] && attempt=$(cat "$attempts_file")
            attempt=$((attempt + 1))
            echo "$attempt" > "$attempts_file"
            if (( attempt > ${MOCK_UID_EMPTY_ATTEMPTS:-0} )) && [[ -n "${MOCK_UID_RANGE:-}" ]]; then
              printf '%s\n' "$MOCK_UID_RANGE"
            fi
            exit 0 ;;
          *metadata.labels*)
            case "${MOCK_ORDERS_LABEL:-missing}" in
              missing) not_found "namespaces \"${name}\"" ;;
              unlabelled) exit 0 ;;
              self) printf '%s\n' "${MOCK_RUN_NAME:?}"; exit 0 ;;
              *) printf '%s\n' "$MOCK_ORDERS_LABEL"; exit 0 ;;
            esac ;;
        esac
        if [[ "$name" == *-hosts ]]; then
          if [[ "${MOCK_HOSTS_NS:-0}" == 1 ]]; then echo "$name"; exit 0; fi
          not_found "namespaces \"${name}\""
        fi
        if [[ "$name" == default ]]; then
          # Every cluster has namespace default; the API-stability probe
          # reads it.
          echo "namespace/default"; exit 0
        fi
        if [[ "$name" == osac ]]; then
          # The shared orders namespace install-outer creates. Absent only
          # when the test explicitly simulates install-outer not having run
          # (MOCK_SHARED_OSAC_NS=0).
          if [[ "${MOCK_SHARED_OSAC_NS:-1}" == 1 ]]; then
            echo "namespace/osac"; exit 0
          fi
          not_found "namespaces \"${name}\""
        fi
        if [[ "$out" == name ]]; then
          if [[ "$name" == vc-* && "${MOCK_NS_EXISTS:-0}" == 1 ]]; then
            echo "namespace/$name"; exit 0
          fi
          not_found "namespaces \"${name}\""
        fi
        exit 0 ;;
      route|routes)
        if [[ "$name" == osac-aap-controller ]]; then
          printf '%s\n' "${MOCK_AAP_ROUTE_HOST:?MOCK_AAP_ROUTE_HOST}"
          exit 0
        fi
        if [[ "$name" == osac-aap ]]; then
          printf '%s\n' "${MOCK_AAP_GATEWAY_HOST:?MOCK_AAP_GATEWAY_HOST}"
          exit 0
        fi
        if [[ -z "$name" ]]; then exit 0; fi
        if [[ "$out" == name ]]; then
          if [[ "${MOCK_ROUTE_EXISTS:-0}" == 1 ]]; then
            echo "route.route.openshift.io/$name"; exit 0
          fi
          not_found "routes \"${name}\""
        fi
        case "$out" in
          *'{.spec.host}'*) echo "${name}-${MOCK_RUN_NAME:?}.${CLUSTER_DOMAIN:?}"; exit 0 ;;
          *'{.spec.tls.termination}'*)
            case "$name" in fulfillment-*) echo passthrough ;; *) echo edge ;; esac
            exit 0 ;;
          *'{.spec.port.targetPort}'*)
            case "$name" in
              fulfillment-api) echo external-api ;;
              fulfillment-internal-api) echo internal-api ;;
              *) echo http ;;
            esac
            exit 0 ;;
          *'{.spec.tls.insecureEdgeTerminationPolicy}'*) echo Redirect; exit 0 ;;
          *'{.spec.to.name}'*) printf '%s\n' "${MOCK_ROUTE_BACKEND:-}"; exit 0 ;;
          *Admitted*)
            flag="${MOCK_LOG}.admit-nf"
            if [[ "${MOCK_ROUTE_NOT_FOUND_ONCE:-0}" == 1 && ! -f "$flag" ]]; then
              : > "$flag"
              not_found "routes \"${name}\""
            fi
            printf '%s\n' "${MOCK_ROUTE_ADMITTED:-True}"; exit 0 ;;
        esac
        exit 0 ;;
      service)
        if [[ "$name" == dns-default ]]; then
          printf '%s\n' "${MOCK_DNS_IP:?MOCK_DNS_IP}"
          exit 0
        fi
        exit 0 ;;
      services)
        printf '%s\n' "${MOCK_VC_SERVICES:-}"
        exit 0 ;;
      job)
        case "$name" in
          osac-aap-bootstrap)
            case "$out" in
              *'{.spec.template.spec.containers[0].image}'*) echo "mock-ee-image:tag"; exit 0 ;;
              *) echo "kubectl stub: unexpected job key: $out" >&2; exit 1 ;;
            esac ;;
        esac
        echo "kubectl stub: unhandled job get $name" >&2; exit 1 ;;
      pod|pods)
        case "$name" in
          osac-aap-deprovision-*)
            echo "${MOCK_DEPROVISION_POD_PHASE:-Succeeded}"
            exit 0 ;;
        esac
        echo "${MOCK_OPENBAO_POD:-openbao-0}"
        exit 0 ;;
      secret|secrets)
        if [[ "$resource" == secrets ]]; then
          printf '%s\n' "${MOCK_SECRETS:-}"
          exit 0
        fi
        case "$out" in
          *'{{range $key, $value := .data}}'*)
            case "$name" in
              default-ca) echo "ca.crt tls.crt tls.key " ;;
              *) echo "password " ;;
            esac
            exit 0 ;;
        esac
        case "$name" in
          default-ca) echo "${MOCK_OUTER_CA_B64:?MOCK_OUTER_CA_B64}"; exit 0 ;;
          keycloak-admin-credentials)
            case "$out" in
              *admin-password*) echo "${MOCK_KC_ADMIN_PASSWORD_B64:?}" ;;
              *default-user-password*) echo "${MOCK_DEFAULT_USER_PASSWORD_B64:?}" ;;
              *) echo "kubectl stub: unexpected key for $name: $out" >&2; exit 1 ;;
            esac
            exit 0 ;;
          osac-aap-admin-password) echo "${MOCK_AAP_ADMIN_PASSWORD_B64:?}"; exit 0 ;;
          config-as-code-ig)
            case "$out" in
              *'{.data}'*) echo "${MOCK_CAC_DATA_B64:?MOCK_CAC_DATA_B64}"; exit 0 ;;
              *) echo "kubectl stub: unexpected key for $name: $out" >&2; exit 1 ;;
            esac
            exit 0 ;;
          *)
            if [[ "$ns" != osac-kafka ]]; then
              echo "kubectl stub: unhandled secret $name in namespace ${ns:-<none>}" >&2
              exit 1
            fi
            # The kafka-topics.sh sweeper user: the stub's Strimzi
            # operator materializes its secret on demand.
            if [[ "$name" == *-topic-sweeper ]]; then
              case "$out" in
                *'{.data.password}'*) echo "${MOCK_STRIMZI_PASSWORD_B64:?}" ;;
                *) exit 0 ;;
              esac
              exit 0
            fi
            if ! grep -qx "secret/${name}" "${MOCK_KAFKA_SECRET_LIST:?}" 2>/dev/null; then
              not_found "secrets \"${name}\""
            fi
            case "$out" in
              *'{.data.password}'*) echo "${MOCK_STRIMZI_PASSWORD_B64:?}" ;;
              *name) echo "secret/${name}" ;;
              *) echo "kubectl stub: unexpected output for $name: $out" >&2; exit 1 ;;
            esac
            exit 0 ;;
        esac ;;
      configmap|configmaps)
        case "$name" in
          ca-bundle) echo "stub-ca-bundle-content" ;;
          openshift-service-ca.crt) echo "stub-service-ca-content" ;;
          *) echo "kubectl stub: unhandled configmap $name" >&2; exit 1 ;;
        esac
        exit 0 ;;
      pods)
        echo "${MOCK_OPENBAO_POD:-openbao-0}"
        exit 0 ;;
      kafkauser)
        if [[ -n "$label" ]]; then
          [[ -f "${MOCK_KAFKAUSER_LIST:?}" ]] && cat "${MOCK_KAFKAUSER_LIST}"
          exit 0
        fi
        if grep -qx "kafkauser.kafka.strimzi.io/${name}" "${MOCK_KAFKAUSER_LIST:?}" 2>/dev/null; then
          echo "kafkauser.kafka.strimzi.io/${name}"
        else
          not_found "kafkausers.kafka.strimzi.io \"${name}\""
        fi
        exit 0 ;;
      kafkausers.kafka.strimzi.io) printf '%s\n' "${MOCK_KAFKA_USERS:-}"; exit 0 ;;
      kafkatopics) printf '%s\n' "${MOCK_KAFKA_TOPICS_LIST:-}"; exit 0 ;;
      clusterroles) printf '%s\n' "${MOCK_CLUSTERROLES:-}"; exit 0 ;;
      clusterrolebindings) printf '%s\n' "${MOCK_CLUSTERROLEBINDINGS:-}"; exit 0 ;;
      *) echo "kubectl stub: unhandled resource $resource" >&2; exit 1 ;;
    esac ;;
  run)
    printf 'kubectl %s\n' "$*" >> "$MOCK_LOG"
    printf 'pod/%s created\n' "$2"
    exit 0 ;;
  logs)
    printf 'mock deprovision log line\n'
    exit 0 ;;
  create)
    case "${2:-}" in
      secret) name="${4:-}" ;;
      *) name="${3:-}" ;;
    esac
    case "${2:-}" in
      namespace) kind=Namespace ;;
      rolebinding) kind=RoleBinding ;;
      clusterrolebinding) kind=ClusterRoleBinding ;;
      serviceaccount) kind=ServiceAccount ;;
      secret) kind=Secret ;;
      configmap) kind=ConfigMap ;;
      token)
        echo "${MOCK_CREATE_TOKEN-stub-aap-token-value}"
        exit 0 ;;
      -f)
        # A manifest from stdin (the ClusterIssuer create): consume it,
        # log its kind and name like the apply branch does.
        manifest="$(cat)"
        kind="$(printf '%s\n' "$manifest" | awk '/^kind: /{print $2; exit}')"
        name="$(printf '%s\n' "$manifest" | awk '/^  name: /{print $2; exit}')"
        printf 'kubectl created %s %s\n' "${kind:-unknown}" "${name:-unknown}" >> "$MOCK_LOG"
        exit 0 ;;
      *)
        echo "kubectl stub: unhandled create $*" >&2
        exit 1 ;;
    esac
    printf 'apiVersion: v1\nkind: %s\nmetadata:\n  name: %s\n' "$kind" "$name"
    exit 0 ;;
  apply)
    manifest="$(cat)"
    printf 'kubectl apply-body-start\n%s\nkubectl apply-body-end\n' "$manifest" >> "$MOCK_LOG"
    kind="$(printf '%s\n' "$manifest" | awk '/^kind: /{print $2; exit}')"
    name="$(printf '%s\n' "$manifest" | awk '/^  name: /{print $2; exit}')"
    printf 'kubectl applied %s %s\n' "${kind:-unknown}" "${name:-unknown}" >> "$MOCK_LOG"
    exit 0 ;;
  label|patch|wait) exit 0 ;;
  delete)
    resource="$2"; name="$3"
    case "$resource" in
      namespace|pod) exit 0 ;;
      kafkatopic)
        # Label-scoped deletion: the topic CRs of one run vanish together.
        : > "${MOCK_KAFKA_TOPICS_LIST:-/dev/null}"
        exit 0 ;;
      kafkauser|secret)
        if [[ "$ns" == osac-kafka ]]; then
          list="${MOCK_KAFKA_SECRET_LIST:?}"
          line="secret/${name}"
          if [[ "$resource" == kafkauser ]]; then
            list="${MOCK_KAFKAUSER_LIST:?}"
            line="kafkauser.kafka.strimzi.io/${name}"
          fi
          tmp="${list}.tmp"
          # grep exits 1 when nothing survives the filter: that is the
          # expected empty-list result, not a stub failure.
          grep -vx "$line" "$list" >"$tmp" 2>/dev/null || true
          mv "$tmp" "$list"
          exit 0
        fi
        # Fall through: an in-vcluster secret delete (bootstrap cleanup).
        ;&
      clusterrolebinding|serviceaccount|configmap|clusterissuer|secret)
        case "${MOCK_VC_DELETE:-ok}" in
          ok) exit 0 ;;
          notfound) echo 'Error from server (NotFound)' >&2; exit 1 ;;
          unreachable)
            echo 'The connection to the server localhost:6443 was refused' >&2
            exit 1 ;;
        esac
        exit 1 ;;
      *) echo "kubectl stub: unhandled delete $*" >&2; exit 1 ;;
    esac ;;
  exec)
    rest=("${positional[@]:2}")
    # exec deployment/postgres -- psql -U postgres ... -c SQL (the up
    # flow's stale-database refusal and the verification scan's survivor
    # check)
    if [[ "${positional[1]:-}" == deployment/postgres ]]; then
      case "$*" in
        *"pg_database"*) echo "${MOCK_PG_DATABASE_EXIST:-0}"; exit 0 ;;
        *) echo "kubectl stub: unexpected postgres exec: $*" >&2; exit 1 ;;
      esac
    fi
    # exec <kafka-pod> bin/kafka-topics.sh ... (the kafka-topics.sh
    # teardown shapes): list serves a state file seeded from
    # MOCK_KAFKA_TOPICS (empty by default); delete removes the topic
    # from it, so the teardown's verification observes its own deletions.
    if [[ "${rest[0]:-}" == bin/kafka-topics.sh ]]; then
      state="${MOCK_LOG}.kafka-topics"
      case "$*" in
        *"--list"*)
          if [[ -n "${MOCK_KAFKA_LIST_FAIL:-}" ]]; then exit 1; fi
          [[ -f "$state" ]] || printf '%s\n' "${MOCK_KAFKA_TOPICS:-}" > "$state"
          cat "$state"; exit 0 ;;
        *"--delete --topic"*)
          topic="$*"; topic="${topic##*--topic }"
          [[ -f "$state" ]] || printf '%s\n' "${MOCK_KAFKA_TOPICS:-}" > "$state"
          grep -v "^${topic}$" "$state" > "${state}.new" || true
          mv "${state}.new" "$state"
          echo "$*"; exit 0 ;;
        *) echo "kubectl stub: unexpected kafka-topics exec: $*" >&2; exit 1 ;;
      esac
    fi
    # exec POD -- cat /opt/kafka/cluster-ca-certs/ca.password (the
    # kafka-topics.sh client-config step)
    if [[ "${rest[0]:-}" == cat ]]; then
      echo "mock-ca-password"
      exit 0
    fi
    # exec -i POD [--container server] -- sh|bash -s ARG...
    if [[ "${rest[0]:-}" != sh && "${rest[0]:-}" != bash ]] || [[ "${rest[1]:-}" != -s ]]; then
      echo "kubectl stub: unexpected exec shape: $*" >&2
      exit 1
    fi
    script_args=()
    for a in "${rest[@]:2}"; do
      case "$a" in
        /vault/data/bootstrap.json) a="${MOCK_BAO_BOOTSTRAP:?MOCK_BAO_BOOTSTRAP}" ;;
        /vault/ca/bundle.pem) a="${MOCK_BAO_CA:?MOCK_BAO_CA}" ;;
      esac
      script_args+=("$a")
    done
    script_file="$(mktemp)"
    cat >"$script_file"
    bash "$script_file" "${script_args[@]}"
    status=$?
    rm -f "$script_file"
    exit $status ;;
  *) echo "kubectl stub: unhandled command $cmd" >&2; exit 1 ;;
esac
"""

OC_STUB = r"""
set -uo pipefail
printf 'oc %s\n' "$*" >> "$MOCK_LOG"
if [[ "${1:-}" == --kubeconfig ]]; then shift 2; fi
if [[ "${1:-}" == --namespace ]]; then shift 2; fi
case "${1:-} ${2:-}" in
  "get namespace")
    if [[ "$*" == *status.phase* ]]; then echo "Active"; exit 0; fi
    if [[ "$*" == *"-o name"* ]]; then echo "namespace/${3:-}"; exit 0; fi
    exit 0 ;;
  "create route")
    if [[ "${MOCK_ROUTE_CREATE_FAILURE:-0}" == 1 ]]; then
      printf 'route creation failed\n' >&2
      exit 1
    fi
    echo "route.route.openshift.io/vcluster-api created"
    exit 0 ;;
  wait) exit 0 ;;
esac
exit 0
"""

HELM_STUB = r"""
set -uo pipefail
printf 'helm %s\n' "$*" >> "$MOCK_LOG"
case "${1:-}" in
  template)
    cat "${MOCK_HELM_RENDER:?MOCK_HELM_RENDER must name a render file}"
    exit 0 ;;
  list)
    if [[ "$*" == *"-o json"* ]]; then
      printf '%s\n' "${MOCK_HELM_RELEASES_JSON:-[]}"
    else
      printf '%s\n' "${MOCK_RELEASES:-}"
    fi
    exit 0 ;;
  upgrade)
    if [[ "${MOCK_HELM_FAILURE:-0}" == 1 ]]; then
      printf 'helm upgrade failed\n' >&2
      exit 1
    fi
    previous=""
    for argument in "$@"; do
      if [[ "$previous" == --values ]]; then
        if grep -q '__[A-Z_]*__' "$argument"; then
          printf 'helm values contain placeholders\n' >> "$MOCK_LOG"
        else
          printf 'helm values fully rendered\n' >> "$MOCK_LOG"
        fi
      fi
      previous="$argument"
    done
    exit 0 ;;
  uninstall)
    if [[ "${MOCK_HELM_FAILURE:-0}" == 1 ]]; then
      printf 'helm uninstall failed\n' >&2
      exit 1
    fi
    exit 0 ;;
  *) echo "helm stub: unhandled invocation: $*" >&2; exit 1 ;;
esac
"""

CURL_STUB = r"""
set -uo pipefail
printf 'curl %s\n' "$*" >> "$MOCK_LOG"

method="GET"
url=""
write_out=""
output_file=""
data_binary=""
data_inline=""
fail_with_body=0
qs=()

while (( $# )); do
  a="$1"; shift
  val=""
  case "$a" in
    -X|-w|-o|-H|-d|--data-binary|--data-urlencode|--cacert|--connect-timeout|--max-time)
      val="${1:-}"; shift ;;
    -s|-sS|-S|--silent|--show-error|-G|--fail-with-body) ;;
    *) url="$a" ;;
  esac
  case "$a" in
    -X) method="$val" ;;
    -w) write_out="$val" ;;
    -o) output_file="$val" ;;
    -d) data_inline="$val" ;;
    --data-binary) data_binary="$val" ;;
    --data-urlencode) qs+=("$val") ;;
    --fail-with-body) fail_with_body=1 ;;
  esac
done

if (( ${#qs[@]} )); then
  sep="?"
  [[ "$url" == *"?"* ]] && sep="&"
  joined=""
  for item in "${qs[@]}"; do joined+="${item}&"; done
  url="${url}${sep}${joined%&}"
fi

keycloak_base="${MOCK_KEYCLOAK_BASE:?MOCK_KEYCLOAK_BASE}"
if [[ "$url" == "$keycloak_base"* ]]; then
  path="${url#"$keycloak_base"}"
elif [[ "$url" == *"/api/controller/v2/"* || "$url" == *"/api/gateway/v1/"* ]]; then
  # The AAP API: every listing answers empty (no run-prefixed objects),
  # every delete succeeds. The aap-organization.sh teardown treats any
  # survivor as a failure, so empty listings drive the happy path; the
  # deletion tests inject objects through MOCK_AAP_LIST.
  case "$method" in
    DELETE) exit 0 ;;
    GET)
      if [[ -n "${MOCK_AAP_LIST:-}" ]]; then
        printf '%s\n' "$MOCK_AAP_LIST"
      else
        echo '{"count":0,"results":[]}'
      fi
      exit 0 ;;
  esac
  echo "curl stub: unhandled AAP method ${method} ${url}" >&2
  exit 1
elif [[ "$url" == */realms/* ]]; then
  # The discovery endpoint the verification scan probes; the status code
  # decides whether the realm is a leftover.
  path=""
else
  echo "curl stub: unhandled URL ${url}" >&2
  exit 1
fi
qpath="${path%%\?*}"
query="${path#"$qpath"}"

if [[ -n "${MOCK_CAPTURE_BODIES:-}" ]]; then
  if [[ -n "$data_binary" ]]; then
    printf '%s %s\n' "${method} ${qpath}" "$(cat "${data_binary#@}")" >> "$MOCK_CAPTURE_BODIES"
  elif [[ -n "$data_inline" ]]; then
    printf '%s %s\n' "${method} ${qpath}" "$data_inline" >> "$MOCK_CAPTURE_BODIES"
  fi
fi

respond() {
  status="$1"; body="$2"
  if (( fail_with_body )) && (( status >= 400 )); then
    printf '%s\n' "$body" >&2
    exit 22
  fi
  if [[ -n "$output_file" ]]; then
    printf '%s' "$body" >"$output_file"
  else
    printf '%s' "$body"
  fi
  if [[ -n "$write_out" ]]; then
    w="${write_out//%\{http_code\}/$status}"
    w="${w//\\n/$'\n'}"
    printf '%s' "$w"
  fi
  exit 0
}

run="${MOCK_RUN_NAME:?MOCK_RUN_NAME}"
if [[ "$url" == "$keycloak_base"* ]]; then
  case "$method $qpath" in
    "GET /realms/$run")
      # The discovery endpoint the verification scan probes: 404 = the
      # realm is gone; MOCK_CURL_CODE steers it (a leftover realm answers
      # 200).
      respond "${MOCK_CURL_CODE:-404}" ""
      ;;
    "POST /realms/master/protocol/openid-connect/token")
      if [[ "${MOCK_KEYCLOAK_TOKEN_FAILURE:-0}" == 1 ]]; then
        respond 503 "token endpoint down"
      fi
      respond 200 '{"access_token":"stub-admin-access-token"}'
      ;;
    "DELETE /admin/realms/$run")
      respond "${MOCK_KEYCLOAK_DELETE_STATUS:-204}" ""
      ;;
    "POST /admin/realms")
      respond "${MOCK_KEYCLOAK_IMPORT_STATUS:-201}" "${MOCK_KEYCLOAK_IMPORT_BODY:-}"
      ;;
    "GET /admin/realms/$run")
      respond 200 '{"realm":"stub"}'
      ;;
    "GET /admin/realms/$run/users")
      respond 200 '[{"id":"user-1"}]'
      ;;
    "PUT /admin/realms/$run/users/"*"/reset-password")
      respond 204 ""
      ;;
    "GET /admin/realms/$run/clients")
      case "$query" in
        *clientId=realm-management*) respond 200 '[{"id":"rm-1","clientId":"realm-management"}]' ;;
        *clientId=osac-controller*) respond 200 '[{"id":"ctrl-1","clientId":"osac-controller"}]' ;;
        *) respond 200 '[]' ;;
      esac
      ;;
    "GET /admin/realms/$run/clients/rm-1/roles/"*)
      role="${qpath##*/}"
      respond 200 "{\"id\":\"role-${role}\",\"name\":\"${role}\"}"
      ;;
    "GET /admin/realms/$run/clients/ctrl-1/service-account-user")
      respond 200 '{"id":"sa-1"}'
      ;;
    "POST /admin/realms/$run/users/sa-1/role-mappings/clients/rm-1"|"DELETE /admin/realms/$run/users/sa-1/role-mappings/clients/rm-1")
      respond 204 ""
      ;;
    "GET /admin/realms/$run/components")
      respond 200 '[{"id":"comp-mappers","providerId":"allowed-protocol-mappers","subType":"authenticated","config":{"allowed-protocol-mapper-types":["oidc-user-property-mapper"]}},{"id":"comp-templates","providerId":"allowed-client-templates","subType":"authenticated","config":{"allowed-client-scopes":["profile"]}}]'
      ;;
    "PUT /admin/realms/$run/components/"*)
      respond 204 ""
      ;;
    "GET /admin/realms/$run/client-policies/profiles")
      respond 200 '{"profiles":[]}'
      ;;
    "PUT /admin/realms/$run/client-policies/profiles")
      respond 204 ""
      ;;
    "GET /admin/realms/$run/client-policies/policies")
      respond 200 '{"policies":[]}'
      ;;
    "PUT /admin/realms/$run/client-policies/policies")
      respond 204 ""
      ;;
  esac
  echo "curl stub: unhandled Keycloak endpoint ${method} ${qpath}" >&2
  exit 1
fi

# Not the admin API: only the realm discovery endpoint is expected here.
respond "${MOCK_CURL_CODE:-404}" ""
"""

BAO_STUB = r"""
set -uo pipefail
printf 'bao %s\n' "$*" >> "$MOCK_LOG"
case "$1" in
  namespace)
    state="${MOCK_BAO_STATE:?}"
    case "$2" in
      list)
        if [[ -s "$state" ]]; then
          sed 's|$|/|' "$state"
          exit 0
        fi
        echo "No namespaces found" >&2
        exit 2
        ;;
      create) echo "$3" >>"$state" ;;
      delete)
        tmp="${state}.tmp"
        grep -vx "$3" "$state" >"$tmp" 2>/dev/null || true
        mv "$tmp" "$state"
        ;;
    esac
    ;;
  auth)
    auth_state="${MOCK_BAO_AUTH_STATE:?}"
    case "$2" in
      list)
        run="${3#-namespace=}"
        if grep -qx "$run" "$auth_state" 2>/dev/null; then
          echo "jwt/"
          exit 0
        fi
        exit 1
        ;;
      enable)
        run="${3#-namespace=}"
        echo "$run" >>"$auth_state"
        ;;
    esac
    ;;
  read) echo '{"data":{"type":"jwt"}}' ;;
  policy|write) ;;
  *) echo "bao stub: unhandled command $1" >&2; exit 1 ;;
esac
exit 0
"""

OPENSSL_STUB = r"""
set -euo pipefail
printf 'openssl %s\n' "$*" >> "$MOCK_LOG"
counter_file="${MOCK_SECRET_COUNTER:?}"
n=1
if [[ -f "$counter_file" ]]; then n=$(( $(cat "$counter_file") + 1 )); fi
echo "$n" >"$counter_file"
printf 'stub-secret-%d' "$n"
"""

MAKE_STUB = r"""
set -uo pipefail
printf 'make %s\n' "$*" >> "$MOCK_LOG"
printf 'make KUBECONFIG=%s\n' "${KUBECONFIG:-<unset>}" >> "$MOCK_LOG"
exit 0
"""

VCLUSTER_STUB = r"""
set -uo pipefail
printf 'vcluster %s\n' "$*" >> "$MOCK_LOG"
if [[ "${1:-}" != connect ]]; then exit 0; fi
if [[ "${MOCK_CONNECT_FAILURE:-0}" == 1 ]]; then
  printf 'vcluster connect failed\n' >&2
  exit 1
fi
# stdout is redirected into the kubeconfig file: include a sentinel token
# that must never appear in any log or diagnostic.
printf 'apiVersion: v1\nkind: Config\nuser:\n  token: SECRET-VCLUSTER-TOKEN\n'
"""

SLEEP_STUB = r"""
printf "sleep %s\n" "$*" >> "$MOCK_LOG"
"""

RM_STUB = r"""
printf "rm %s\n" "$*" >> "$MOCK_LOG"
exec /usr/bin/rm "$@"
"""

# The orchestrator's siblings are replaced by tiny logging fakes in a
# sandbox copy of scripts/, so vcluster-run.sh runs against stubs while
# bootstrap-vcluster.sh and overlay.sh stay real.
SIBLING_STUB = """#!/usr/bin/env bash
set -euo pipefail
printf 'sibling %s %s\\n' "$(basename "$0")" "$*" >> "$MOCK_LOG"
if [[ "${MOCK_FAIL_SIBLING:-}" == "$(basename "$0")" ]]; then
  echo "stub failure for $(basename "$0")" >&2
  exit 3
fi
"""

SIBLINGS = (
    "vcluster-runtime.sh",
    "keycloak-realm.sh",
    "kafka-users.sh",
    "openbao-namespace.sh",
    "publish-routes.sh",
)


def parse_scalar_yaml(text):
    """Parse the overlay's comment-free nested scalar maps.

    The overlay is generated by overlay.sh with two-space indents, scalar
    values and no lists, so an indentation walk is enough; comparing the
    parsed tree pins the exact (reduced) key set.
    """
    root = {}
    stack = [(-1, root)]
    for raw in text.splitlines():
        line = raw.split("#", 1)[0].rstrip()
        if not line.strip():
            continue
        indent = len(line) - len(line.lstrip())
        key, _, value = line.strip().partition(":")
        while len(stack) > 1 and indent <= stack[-1][0]:
            stack.pop()
        parent = stack[-1][1]
        if value.strip():
            parent[key.strip()] = value.strip()
        else:
            child = {}
            parent[key.strip()] = child
            stack.append((indent, child))
    return root


class VclusterScriptsTest(unittest.TestCase):
    """Shared harness: sandbox, allowlist environment and logging stubs."""

    maxDiff = None

    OUTER_CA = "-----BEGIN CERTIFICATE-----\nstub outer ca\n-----END CERTIFICATE-----\n"
    KC_ADMIN_PASSWORD = "kc-admin-password-value"
    DEFAULT_USER_PASSWORD = "default-user-password-value"
    STRIMZI_PASSWORD = "strimzi-password-value"
    AAP_ADMIN_PASSWORD = "aap-admin-password-value"
    AAP_VCLUSTER_TOKEN = "aap-vcluster-token-value"
    BAO_ROOT_TOKEN = "bao-root-token-value"
    KC_ACCESS_TOKEN = "stub-admin-access-token"
    AAP_TOKEN_SENTINEL = "stub-aap-token-value"
    VCLUSTER_TOKEN_SENTINEL = "SECRET-VCLUSTER-TOKEN"

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="osac-vcluster-test-")
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        self.run = RUN
        self.domain = DOMAIN

        self.bin = self.directory / "bin"
        self.bin.mkdir()
        self.log = self.directory / "commands.log"
        self.home = self.directory / "home"
        self.home.mkdir()
        self.tmp = self.directory / "tmp"
        self.tmp.mkdir()

        self.remote = self.directory / "remote.kubeconfig"
        self.remote.write_text("outer cluster config\n")
        self.out_dir = self.directory / "out"
        self.out_dir.mkdir()
        self.vc_kubeconfig = self.out_dir / "kubeconfig"
        self.vc_kubeconfig.write_text("vcluster config\n")

        # Outer-cluster state the stubs serve.
        self.kafkauser_list = self.directory / "kafkausers.list"
        self.kafkauser_list.write_text("")
        self.secret_list = self.directory / "kafka-secrets.list"
        self.secret_list.write_text("")
        self.helm_render = self.directory / "helm-render.yaml"
        self.helm_render.write_text("# empty render\n")
        self.bao_state = self.directory / "bao-state"
        self.bao_state.write_text("")
        self.bao_auth_state = self.directory / "bao-auth-state"
        self.bao_auth_state.write_text("")
        self.bao_bootstrap = self.directory / "bao-bootstrap.json"
        self.bao_bootstrap.write_text(json.dumps({"root_token": self.BAO_ROOT_TOKEN}))
        self.bao_ca = self.directory / "bao-ca-bundle.pem"
        self.bao_ca.write_text("-----BEGIN CERTIFICATE-----\nstub bao ca\n")
        self.bodies = self.directory / "curl-bodies.log"
        self.bodies.write_text("")

        # The allowlist: constructed from scratch, NEVER from os.environ
        # (make exports AAP_LICENSE_FILE and friends; the previous test
        # suite leaked them into the scripts under test).
        self.env = {
            "PATH": f"{self.bin}:{SYSTEM_PATH}",
            "HOME": str(self.home),
            "TMPDIR": str(self.tmp),
            "MOCK_LOG": str(self.log),
            "REMOTE_KUBECONFIG": str(self.remote),
            "KUBECONFIG": str(self.vc_kubeconfig),
            "CLUSTER_DOMAIN": self.domain,
            "SUITE": "vmaas",
            "VCLUSTER_OUT_DIR": str(self.out_dir),
            "MOCK_RUN_NAME": self.run,
            "MOCK_KEYCLOAK_BASE": KEYCLOAK_BASE,
            # Cluster-state knobs; every one has a benign default so a
            # test overrides only what it probes.
            "MOCK_UID_RANGE": "1000670000/10000",
            "MOCK_UID_EMPTY_ATTEMPTS": "0",
            "MOCK_DNS_IP": "172.30.0.10",
            "MOCK_NS_EXISTS": "0",
            "MOCK_ORDERS_LABEL": "missing",
            "MOCK_RELEASES": "",
            "MOCK_RELEASES_JSON": "[]",
            "MOCK_ROUTE_EXISTS": "0",
            "MOCK_ROUTE_CREATE_FAILURE": "0",
            "MOCK_HELM_FAILURE": "0",
            "MOCK_CONNECT_FAILURE": "0",
            "MOCK_VERIFY_FAILURE": "0",
            "MOCK_KEYCLOAK_TOKEN_FAILURE": "0",
            "MOCK_KEYCLOAK_DELETE_STATUS": "204",
            "MOCK_KEYCLOAK_IMPORT_STATUS": "201",
            "MOCK_CURL_CODE": "404",
            "MOCK_HOSTS_NS": "0",
            "MOCK_KAFKA_USERS": "",
            "MOCK_SECRETS": "",
            "MOCK_NAMESPACES": "",
            "MOCK_CLUSTERROLES": "",
            "MOCK_CLUSTERROLEBINDINGS": "",
            "MOCK_VC_SERVICES": "",
            "MOCK_ROUTE_BACKEND": "",
            "MOCK_ROUTE_ADMITTED": "True",
            "MOCK_ROUTE_NOT_FOUND_ONCE": "0",
            "MOCK_VC_DELETE": "ok",
            "MOCK_OUTER_CA_B64": b64(self.OUTER_CA),
            "MOCK_KC_ADMIN_PASSWORD_B64": b64(self.KC_ADMIN_PASSWORD),
            "MOCK_DEFAULT_USER_PASSWORD_B64": b64(self.DEFAULT_USER_PASSWORD),
            "MOCK_STRIMZI_PASSWORD_B64": b64(self.STRIMZI_PASSWORD),
            "MOCK_AAP_ADMIN_PASSWORD_B64": b64(self.AAP_ADMIN_PASSWORD),
            "MOCK_CAC_DATA_B64": json.dumps(
                {
                    # The values are base64 (kubectl secret data), the
                    # whole is the JSON map the {.data} jsonpath returns.
                    "AAP_HOSTNAME": b64(f"https://{GATEWAY_HOST}"),
                    "OSAC_INSTANCE_ID": b64("run1"),
                    "AAP_ORGANIZATION_NAME": b64("run1"),
                    "AAP_PREFIX": b64("run1"),
                }
            ),
            "MOCK_AAP_ROUTE_HOST": AAP_HOST,
            "MOCK_AAP_GATEWAY_HOST": GATEWAY_HOST,
            "MOCK_OPENBAO_POD": "openbao-0",
            "MOCK_KAFKAUSER_LIST": str(self.kafkauser_list),
            "MOCK_KAFKA_SECRET_LIST": str(self.secret_list),
            "MOCK_HELM_RENDER": str(self.helm_render),
            "MOCK_BAO_STATE": str(self.bao_state),
            "MOCK_BAO_AUTH_STATE": str(self.bao_auth_state),
            "MOCK_BAO_BOOTSTRAP": str(self.bao_bootstrap),
            "MOCK_BAO_CA": str(self.bao_ca),
            "MOCK_CAPTURE_BODIES": str(self.bodies),
            "MOCK_SECRET_COUNTER": str(self.directory / "secret-counter"),
        }

        self.write_command("kubectl", KUBECTL_STUB)
        self.write_command("oc", OC_STUB)
        self.write_command("helm", HELM_STUB)
        self.write_command("curl", CURL_STUB)
        self.write_command("bao", BAO_STUB)
        self.write_command("openssl", OPENSSL_STUB)
        self.write_command("make", MAKE_STUB)
        self.write_command("vcluster", VCLUSTER_STUB)
        # uv: the kafka-topics.sh wrapper execs `uv run --script` for the
        # typed topic sweep; the stub records the invocation. The sweep's
        # own behavior is covered by the python-level tests of
        # kafka_topics.py's contract, not through this stub.
        self.write_command("uv", 'printf \'uv %s\\n\' "$*" >> "$MOCK_LOG"; exit 0')
        self.write_command("sleep", SLEEP_STUB)
        self.write_command("rm", RM_STUB)
        self.write_command("jq", "exit 0")
        python = sys.executable or shutil.which("python3")
        self.assertIsNotNone(python, "python3 must be available")
        self.write_command("python3", f"exec {shlex.quote(python)} \"$@\"")

    # ── harness helpers ─────────────────────────────────────────────────
    def write_command(self, name, body):
        path = self.bin / name
        path.write_text("#!/usr/bin/env bash\n" + body.lstrip("\n") + "\n")
        path.chmod(0o755)
        return path

    def child_env(self, extra=None, remove=()):
        """The child-process environment: the allowlist plus explicit test
        inputs. os.environ is never consulted."""
        env = dict(self.env)
        if extra:
            env.update(extra)
        for key in remove:
            env.pop(key, None)
        return env

    def run_script(self, script, *args, env=None, remove=(), timeout=120):
        return subprocess.run(
            ["/bin/bash", str(script), *args],
            env=self.child_env(env, remove), text=True, capture_output=True,
            timeout=timeout,
        )

    def run_shell(self, command, runtime=None, env=None, remove=(), timeout=60):
        """Source a script and run one of its functions."""
        return subprocess.run(
            ["/bin/bash", "-c",
             f"source {shlex.quote(str(runtime or RUNTIME))}; {command}"],
            env=self.child_env(env, remove), text=True, capture_output=True,
            timeout=timeout,
        )

    def run_common(self, snippet, env=None, remove=()):
        return subprocess.run(
            ["/bin/bash", "-c",
             f"source {shlex.quote(str(COMMON))}; {snippet}"],
            env=self.child_env(env, remove), text=True, capture_output=True,
            timeout=30,
        )

    def run_script_until_killed(self, script, *args, env=None, timeout=6):
        """Run a script expected to retry for longer than the test window,
        then kill its whole process group and return the process."""
        process = subprocess.Popen(
            ["/bin/bash", str(script), *args], env=self.child_env(env),
            text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            start_new_session=True,
        )
        try:
            process.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            os.killpg(os.getpgid(process.pid), signal.SIGKILL)
            process.communicate()
            return process
        self.fail(
            "the script was expected to keep retrying but finished with exit "
            f"{process.returncode}:\n{self.failure_context(process)}")

    def commands(self):
        return self.log.read_text().splitlines() if self.log.exists() else []

    def commands_text(self):
        return "\n".join(self.commands())

    def matching(self, predicate):
        return [line for line in self.commands() if predicate(line)]

    def assert_success(self, result):
        self.assertEqual(result.returncode, 0, self.failure_context(result))

    def assert_in_order(self, *needles):
        commands = self.commands()
        previous = -1
        for needle in needles:
            indexes = [i for i, line in enumerate(commands) if needle in line]
            self.assertTrue(
                indexes,
                f"no log line matches {needle!r}; log:\n{self.commands_text()}")
            self.assertGreater(
                indexes[0], previous,
                f"{needle!r} must come after the previous phase; log:\n"
                f"{self.commands_text()}")
            previous = indexes[0]

    def secret_sentinels(self):
        return [
            self.KC_ADMIN_PASSWORD, self.DEFAULT_USER_PASSWORD,
            self.STRIMZI_PASSWORD, self.AAP_ADMIN_PASSWORD,
            self.AAP_VCLUSTER_TOKEN, self.BAO_ROOT_TOKEN,
            self.KC_ACCESS_TOKEN, self.AAP_TOKEN_SENTINEL,
            self.VCLUSTER_TOKEN_SENTINEL,
        ] + [f"stub-secret-{n}" for n in range(1, 6)]

    def assert_no_secrets_leaked(self, *results):
        """No secret value may appear in the stubs' full argument log or in
        the scripts' own output: the scripts pass every secret through
        files, so full-argument logging is safe by design."""
        texts = [self.commands_text()] + \
            [r.stderr + r.stdout for r in results]
        for secret in self.secret_sentinels():
            for text in texts:
                self.assertNotIn(
                    secret, text,
                    f"the secret value {secret!r} leaked into logs or output")

    def failure_context(self, result=None, lines=40):
        parts = []
        if result is not None:
            parts.append("--- stdout (tail) ---\n" + result.stdout[-2000:])
            parts.append("--- stderr (tail) ---\n" + result.stderr[-2000:])
        parts.append(f"--- mock log (last {lines} lines) ---\n"
                     + "\n".join(self.commands()[-lines:]))
        return "\n".join(parts)

    def isolate_path(self):
        """Keep only the stub directory on PATH, with the shell tools the
        script itself needs."""
        self.env["PATH"] = str(self.bin)
        for command in ("dirname",):
            target = shutil.which(command)
            self.assertIsNotNone(target, f"{command} must be available")
            (self.bin / command).symlink_to(target)

    def sandbox_runtime(self, template_extra=None):
        """Copy the runtime, lib.sh, common.sh and the template into a
        sandbox directory, optionally corrupting the template."""
        sandbox = self.directory / "runtime-sandbox"
        scripts = sandbox / "scripts"
        (scripts / "vcluster").mkdir(parents=True)
        shutil.copy(INSTALLER / "scripts" / "lib.sh", scripts / "lib.sh")
        shutil.copy(INSTALLER / "scripts" / "oc.sh", scripts / "oc.sh")
        shutil.copy(RUNTIME, scripts / "vcluster" / "vcluster-runtime.sh")
        shutil.copy(COMMON, scripts / "vcluster" / "common.sh")
        template = scripts / "vcluster" / "values.yaml.template"
        shutil.copy(VCLUSTER / "values.yaml.template", template)
        if template_extra:
            with template.open("a") as handle:
                handle.write(template_extra)
        return scripts / "vcluster" / "vcluster-runtime.sh"

    def sandbox_run_scripts(self):
        """Sandbox copy of scripts/ with the orchestrator's siblings faked,
        so vcluster-run.sh runs against stubs while bootstrap-vcluster.sh
        and overlay.sh stay real."""
        self.sandbox = self.directory / "installer"
        shutil.copytree(INSTALLER / "scripts", self.sandbox / "scripts")
        self.scripts = self.sandbox / "scripts" / "vcluster"
        for sibling in SIBLINGS:
            path = self.scripts / sibling
            path.write_text(SIBLING_STUB)
            path.chmod(0o755)

    def write_instance_values(self):
        self.out_dir.mkdir(exist_ok=True)
        (self.out_dir / "instance-values.yaml").write_text(
            f"global:\n  instanceId: {self.run}\n")

    def write_kafka_render(self, names=None):
        if names is None:
            names = [
                f"{self.run}-fulfillment-service",
                f"{self.run}-osac-metering",
                f"{self.run}-osac-metering-echo-adapter",
            ]
        docs = "".join(
            "---\n"
            "# Source: charts/osac/templates/kafka-user.yaml\n"
            "apiVersion: kafka.strimzi.io/v1\n"
            "kind: KafkaUser\n"
            "metadata:\n"
            f"  name: {name}\n"
            "  namespace: osac-kafka\n"
            "  labels:\n"
            "    strimzi.io/cluster: osac-kafka\n"
            "spec:\n"
            "  authentication:\n"
            "    type: scram-sha-512\n"
            for name in names)
        # The run's pre-created event topics ride the same render
        # (kafka.remoteTopics): the chart emits one KafkaTopic per tenant.
        for tenant in ("osac", "shared", "system", "tenant1", "tenant2"):
            docs += (
                "---\n"
                "# Source: charts/osac/templates/vcluster/remote-topics.yaml\n"
                "apiVersion: kafka.strimzi.io/v1\n"
                "kind: KafkaTopic\n"
                "metadata:\n"
                f"  name: {self.run}.events.{tenant}\n"
                "  namespace: osac-kafka\n"
                "  labels:\n"
                "    strimzi.io/cluster: osac-kafka\n"
                f"    osac.openshift.io/instance: {self.run}\n"
                "spec:\n"
                f"  topicName: {self.run}.events.{tenant}\n"
                "  partitions: 1\n"
                "  replicas: 3\n"
                "  config:\n"
                '    retention.ms: "-1"\n'
                '    retention.bytes: "-1"\n'
                "    cleanup.policy: delete\n")
        self.helm_render.write_text(docs if docs else "# no KafkaUsers here\n")

    def seed_kafka_state(self):
        """The post-create state: three run-labelled users and secrets."""
        suffixes = ("fulfillment-service", "osac-metering",
                    "osac-metering-echo-adapter")
        self.kafkauser_list.write_text(
            "".join(f"kafkauser.kafka.strimzi.io/{self.run}-{s}\n" for s in suffixes))
        self.secret_list.write_text(
            "".join(f"secret/{self.run}-{s}\n" for s in suffixes))


# ── common.sh ───────────────────────────────────────────────────────────────
class CommonHelperTests(VclusterScriptsTest):

    def test_run_name_regex_accepts_valid_names(self):
        for name in ("a", "run1", "0123456789ab", "r12345678901"):
            with self.subTest(name=name):
                result = self.run_common(
                    f"validate_run_name {shlex.quote(name)} && echo VALID")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("VALID", result.stdout)

    def test_run_name_regex_rejects_bad_names(self):
        for name in ("Run1", "run-1", "run_1", "run 1", "0123456789abc", ""):
            with self.subTest(name=name):
                result = self.run_common(
                    f"validate_run_name {shlex.quote(name)}; echo REACHED")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(
                    "must be 1-12 lowercase letters and digits, with no '-'",
                    result.stderr)
                self.assertNotIn("REACHED", result.stdout)

    def test_run_name_rejection_names_the_reserved_realm_names(self):
        # RUN=osac would make keycloak-realm.sh DELETE the shared realm
        # before re-importing it; RUN=master aims that DELETE at the
        # Keycloak master realm. All three must be refused by name.
        for name in ("osac", "master", "default"):
            with self.subTest(name=name):
                result = self.run_common(
                    f"validate_run_name {shlex.quote(name)}; echo REACHED")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f"Run name '{name}' is reserved", result.stderr)
                # The error names every reserved realm, so the caller can
                # pick a name that cannot collide with any of them.
                for reserved in ("osac", "master", "default"):
                    self.assertIn(reserved, result.stderr)
                self.assertNotIn("REACHED", result.stdout)

    def test_remote_kubeconfig_is_required_and_must_be_a_file(self):
        result = self.run_common("require_remote_kubeconfig",
                                 remove=("REMOTE_KUBECONFIG",))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("REMOTE_KUBECONFIG is required", result.stderr)
        absent = self.directory / "absent.kubeconfig"
        result = self.run_common(
            "require_remote_kubeconfig", env={"REMOTE_KUBECONFIG": str(absent)})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"REMOTE_KUBECONFIG ({absent}) is not a file", result.stderr)

    def test_cluster_domain_is_required(self):
        result = self.run_common("require_cluster_domain",
                                 remove=("CLUSTER_DOMAIN",))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("CLUSTER_DOMAIN is required", result.stderr)

    def test_suite_must_be_one_of_the_three_suites(self):
        for suite in ("vmaas", "bmaas", "caas"):
            with self.subTest(suite=suite):
                result = self.run_common(
                    f"require_suite && echo OK", env={"SUITE": suite})
                self.assertEqual(result.returncode, 0, result.stderr)
        for suite in ("vmaass", "VMAAS", ""):
            with self.subTest(suite=suite):
                result = self.run_common(
                    f"require_suite", env={"SUITE": suite})
                self.assertNotEqual(result.returncode, 0)
                expected = "vmaass" if suite == "vmaass" else (
                    "VMAAS" if suite else "unset")
                self.assertIn(f"SUITE must be vmaas, bmaas or caas (got '{expected}')",
                              result.stderr)

    def test_parse_create_delete_sets_action_and_run(self):
        result = self.run_common(
            'parse_create_delete create run42 && echo "ACTION=$ACTION RUN=$RUN"')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ACTION=create RUN=run42", result.stdout)
        result = self.run_common(
            'parse_create_delete delete run42 && echo "ACTION=$ACTION RUN=$RUN"')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ACTION=delete RUN=run42", result.stdout)

    def test_parse_create_delete_rejects_wrong_usage(self):
        for snippet in ("parse_create_delete create",
                        "parse_create_delete create run1 extra",
                        "parse_create_delete destroy run1"):
            with self.subTest(snippet=snippet):
                result = self.run_common(snippet)
                self.assertNotEqual(result.returncode, 0)
                self.assertTrue(
                    "Usage:" in result.stderr or "Unknown action" in result.stderr,
                    result.stderr)


# ── vcluster-runtime.sh ─────────────────────────────────────────────────────
class VclusterRuntimeTests(VclusterScriptsTest):

    # ── check ────────────────────────────────────────────────────────────
    def test_check_lists_every_missing_tool(self):
        self.isolate_path()
        for name in ("vcluster", "jq", "openssl"):
            (self.bin / name).unlink()
        result = self.run_script(RUNTIME, "check")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Missing required tools: vcluster jq openssl", result.stderr)

    def test_check_requires_readable_remote_kubeconfig(self):
        self.isolate_path()
        result = self.run_script(RUNTIME, "check", remove=("REMOTE_KUBECONFIG",))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("REMOTE_KUBECONFIG is required", result.stderr)
        result = self.run_script(
            RUNTIME, "check",
            env={"REMOTE_KUBECONFIG": str(self.directory / "absent.kubeconfig")})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("is not a file", result.stderr)

    def test_check_requires_cluster_domain(self):
        self.isolate_path()
        result = self.run_script(RUNTIME, "check", remove=("CLUSTER_DOMAIN",))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("CLUSTER_DOMAIN is required", result.stderr)

    def test_check_passes_with_all_tools(self):
        self.isolate_path()
        result = self.run_script(RUNTIME, "check")
        self.assert_success(result)
        self.assertIn("All vcluster prerequisites met", result.stderr)

    def test_unknown_subcommand_is_rejected(self):
        result = self.run_script(RUNTIME, "explode", RUN)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("unknown subcommand: explode", result.stderr)

    # ── create-cluster ────────────────────────────────────────────────────
    def test_create_cluster_phase_ordering(self):
        result = self.run_shell(f"create_cluster {RUN}")
        self.assert_success(result)
        kubeconfig = str(self.remote)
        self.assert_in_order(
            f"kubectl --kubeconfig {kubeconfig} get namespace vc-{RUN} -o name",
            f"kubectl --kubeconfig {kubeconfig} create namespace vc-{RUN}",
            "create rolebinding",
            "uid-range",
            f"kubectl --kubeconfig {kubeconfig} -n openshift-dns"
            f" get service dns-default -o jsonpath={{.spec.clusterIP}}",
            f"helm upgrade --install {RUN} vcluster",
            "helm values fully rendered",
            "create route passthrough",
            f"vcluster connect {RUN}",
            f"kubectl --kubeconfig {self.out_dir}/kubeconfig get namespace -o name",
            f"kubectl --kubeconfig {kubeconfig} get namespace osac -o name",
        )
        # The labelling runs right after the namespace creation.
        labelling = next(i for i, c in enumerate(self.commands())
                         if c.startswith(
                             f"kubectl --kubeconfig {kubeconfig} label namespace vc-{RUN}"))
        creation = self.commands().index(
            f"kubectl --kubeconfig {kubeconfig} create namespace vc-{RUN}")
        self.assertLess(creation, labelling)
        # The chart's --wait replaces any explicit pod wait.
        self.assertFalse(any("wait --for=condition=ready pod" in c
                             for c in self.commands()))
        # The shared orders namespace is required, never created: the run
        # must not own install-outer's namespace.
        self.assertIn(f"kubectl --kubeconfig {self.remote}"
                      " get namespace osac -o name", self.commands())
        self.assertFalse(any("applied Namespace osac" in c
                             for c in self.commands()))

    def test_create_cluster_reuses_existing_namespace_and_route(self):
        result = self.run_shell(f"create_cluster {RUN}", env={
            "MOCK_NS_EXISTS": "1", "MOCK_ROUTE_EXISTS": "1"})
        self.assert_success(result)
        commands = self.commands()
        self.assertFalse(any("create namespace" in c for c in commands))
        self.assertFalse(any("create route passthrough" in c for c in commands))
        self.assertTrue(any(
            c.startswith(f"helm upgrade --install {RUN} vcluster") for c in commands))
        self.assertTrue(any("create rolebinding" in c for c in commands))

    def test_rendered_values_have_all_substitutions(self):
        result = self.run_shell(f"create_cluster {RUN}")
        self.assert_success(result)
        content = (self.out_dir / "vcluster-values.yaml").read_text()
        self.assertIn("fsGroup: 1000670000", content)
        self.assertIn("runAsUser: 1000670000", content)
        self.assertIn(f"https://{RUN}.vc-{RUN}.svc.cluster.local", content)
        self.assertIn(f"vcluster-api-{RUN}.{DOMAIN}", content)
        self.assertIn(f"vc-{RUN}.svc.cluster.local:1053", content)
        self.assertIn("forward . 172.30.0.10", content)
        self.assertNotIn("__", content)
        log_text = self.commands_text()
        self.assertIn("helm values fully rendered", log_text)
        self.assertNotIn("helm values contain placeholders", log_text)

    def test_kubeconfig_is_written_with_mode_600_and_verified(self):
        result = self.run_shell(f"create_cluster {RUN}")
        self.assert_success(result)
        kubeconfig = self.out_dir / "kubeconfig"
        self.assertEqual(kubeconfig.stat().st_mode & 0o777, 0o600)
        self.assertIn(self.VCLUSTER_TOKEN_SENTINEL, kubeconfig.read_text())
        self.assertIn(
            f"kubectl --kubeconfig {kubeconfig} get namespace -o name",
            self.commands())

    def test_helm_install_command_shape(self):
        result = self.run_shell(f"create_cluster {RUN}")
        self.assert_success(result)
        line = next(c for c in self.commands()
                    if c.startswith("helm upgrade --install"))
        self.assertTrue(line.startswith(f"helm upgrade --install {RUN} vcluster"), line)
        self.assertIn("--repo https://charts.loft.sh", line)
        self.assertIn("--version 0.36.1", line)
        self.assertIn("--repository-config=", line)
        self.assertIn(f"--namespace vc-{RUN}", line)
        self.assertIn(f"--values {self.out_dir}/vcluster-values.yaml", line)
        self.assertIn("--wait --timeout 10m", line)
        self.assertIn(f"--kubeconfig {self.remote}", line)

    def test_chart_version_is_configurable(self):
        result = self.run_shell(f"create_cluster {RUN}",
                                env={"VCLUSTER_CHART_VERSION": "9.9.9"})
        self.assert_success(result)
        line = next(c for c in self.commands()
                    if c.startswith("helm upgrade --install"))
        self.assertIn("--version 9.9.9", line)

    def test_route_uses_named_https_port_and_service(self):
        result = self.run_shell(f"create_cluster {RUN}")
        self.assert_success(result)
        line = next(c for c in self.commands() if "create route passthrough" in c)
        self.assertIn(f"--service {RUN}", line)
        self.assertIn("--port https", line)
        self.assertIn(f"--hostname vcluster-api-{RUN}.{DOMAIN}", line)

    def test_run_name_validation_rejects_bad_names(self):
        for name in ("Run1", "run-1", "run_1", "waytoolongrun1", "run 1"):
            with self.subTest(name=name):
                self.log.write_text("")
                result = self.run_shell(f"create_cluster {shlex.quote(name)}")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(
                    "must be 1-12 lowercase letters and digits", result.stderr)
                self.assertEqual(self.commands(), [])

    def test_missing_run_name_fails_loudly(self):
        for command in ("create_cluster", "delete_cluster", "create_cluster ''"):
            with self.subTest(command=command):
                self.log.write_text("")
                result = self.run_shell(command)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("No run name given", result.stderr)
                self.assertEqual(self.commands(), [])

    def test_run_name_from_environment(self):
        result = self.run_shell("create_cluster", env={"RUN": RUN})
        self.assert_success(result)
        self.assertTrue((self.out_dir / "kubeconfig").is_file())

    def test_unsubstituted_placeholder_guard_fires(self):
        runtime = self.sandbox_runtime(
            template_extra="\nleftover: __LEFTOVER_PLACEHOLDER__\n")
        # The harness pre-creates this file for scripts that require an
        # existing kubeconfig; create_cluster's own writes stop before it.
        (self.out_dir / "kubeconfig").unlink(missing_ok=True)
        self.log.write_text("")
        result = self.run_shell(f"create_cluster {RUN}", runtime=runtime)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("still contain placeholders", result.stderr)
        self.assertFalse(any(c.startswith("helm upgrade") for c in self.commands()))
        self.assertFalse((self.out_dir / "kubeconfig").exists())

    def test_uid_range_poll_retries_until_annotation_appears(self):
        result = self.run_shell(f"create_cluster {RUN}",
                                env={"MOCK_UID_EMPTY_ATTEMPTS": "2"})
        self.assert_success(result)
        commands = self.commands()
        uid_reads = [c for c in commands if "uid-range" in c]
        self.assertEqual(len(uid_reads), 3)
        self.assertEqual(commands.count("sleep 2"), 2)
        self.assertIn("fsGroup: 1000670000",
                      (self.out_dir / "vcluster-values.yaml").read_text())

    def test_uid_range_poll_timeout_fails_loudly(self):
        result = self.run_shell(
            f"create_cluster {RUN}",
            env={"MOCK_UID_RANGE": "", "VCLUSTER_UID_POLL_TIMEOUT": "0"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no openshift.io/sa.scc.uid-range annotation", result.stderr)
        self.assertFalse(any(c.startswith("helm upgrade") for c in self.commands()))

    def test_helm_failure_stops_before_route_and_kubeconfig(self):
        # create_cluster owns this file's lifecycle; the harness
        # pre-creates it for the scripts that require an existing
        # kubeconfig, so remove it to observe the runtime's own writes.
        (self.out_dir / "kubeconfig").unlink(missing_ok=True)
        result = self.run_shell(f"create_cluster {RUN}",
                                env={"MOCK_HELM_FAILURE": "1"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Helm could not install", result.stderr)
        commands = self.commands()
        self.assertFalse(any("create route" in c for c in commands))
        self.assertFalse(any(c.startswith("vcluster connect") for c in commands))
        self.assertFalse((self.out_dir / "kubeconfig").exists())

    def test_connect_failure_removes_partial_kubeconfig(self):
        result = self.run_shell(f"create_cluster {RUN}",
                                env={"MOCK_CONNECT_FAILURE": "1"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Could not mint the vcluster kubeconfig", result.stderr)
        self.assertFalse((self.out_dir / "kubeconfig").exists())

    def test_kubeconfig_verification_failure_fails_loudly(self):
        result = self.run_shell(f"create_cluster {RUN}",
                                env={"MOCK_VERIFY_FAILURE": "1"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("cannot list namespaces", result.stderr)

    # ── delete-cluster ────────────────────────────────────────────────────
    def test_delete_uninstalls_release_before_namespace_deletion(self):
        result = self.run_shell(f"delete_cluster {RUN}",
                                env={"MOCK_RELEASES": f"{RUN}\nother-release"})
        self.assert_success(result)
        kubeconfig = str(self.remote)
        self.assert_in_order(
            f"helm list --all --short --namespace vc-{RUN}"
            f" --kubeconfig {kubeconfig}",
            f"helm uninstall {RUN} --namespace vc-{RUN} --wait --timeout 10m"
            f" --kubeconfig {kubeconfig}",
            f"kubectl --kubeconfig {kubeconfig} delete namespace vc-{RUN}"
            " --ignore-not-found",
        )

    def test_delete_absent_release_skips_uninstall_but_deletes_namespace(self):
        result = self.run_shell(f"delete_cluster {RUN}")
        self.assert_success(result)
        commands = self.commands()
        self.assertFalse(any(c.startswith("helm uninstall") for c in commands))
        self.assertIn("nothing to uninstall", result.stderr)
        self.assertTrue(any(
            c.startswith(f"kubectl --kubeconfig {self.remote}"
                         f" delete namespace vc-{RUN}") for c in commands))

    def test_delete_exact_matches_release_name_only(self):
        # A release whose name merely contains the run must not be uninstalled.
        result = self.run_shell(
            f"delete_cluster {RUN}",
            env={"MOCK_RELEASES": f"prefix{RUN}\n{RUN}suffix\nx{RUN}x"})
        self.assert_success(result)
        self.assertFalse(any(c.startswith("helm uninstall") for c in self.commands()))

    def test_delete_never_touches_the_shared_orders_namespace(self):
        # The shared osac namespace (install-outer's) is never deleted by a
        # run, whatever its labels: a run deleting it would take the shared
        # AAP and CA bundle down with it.
        result = self.run_shell(f"delete_cluster {RUN}")
        self.assert_success(result)
        commands = self.commands()
        self.assertFalse(any(
            c.startswith(f"kubectl --kubeconfig {self.remote}"
                         f" delete namespace osac") for c in commands), commands)
        self.assertIn("shared orders namespace", result.stderr)

    def test_create_requires_the_shared_orders_namespace(self):
        # Without install-outer's namespace the run refuses to start rather
        # than creating and labelling it (the old hazard).
        result = self.run_shell(f"create_cluster {RUN}",
                                env={"MOCK_SHARED_OSAC_NS": "0"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Run make install-outer first", result.stderr)

    def test_delete_rejects_bad_run_names(self):
        self.log.write_text("")
        result = self.run_shell("delete_cluster Not-Valid")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("must be 1-12 lowercase letters and digits", result.stderr)
        self.assertEqual(self.commands(), [])

    # ── secret hygiene ────────────────────────────────────────────────────
    def test_no_secrets_or_tokens_reach_any_log(self):
        result = self.run_shell(f"create_cluster {RUN}")
        self.assert_success(result)
        self.assertIn(self.VCLUSTER_TOKEN_SENTINEL,
                      (self.out_dir / "kubeconfig").read_text())
        self.assert_no_secrets_leaked(result)
        # The minted kubeconfig content never reaches the summary either.
        self.assertNotIn("apiVersion: v1", result.stderr)


# ── keycloak-realm.sh ───────────────────────────────────────────────────────
class KeycloakRealmTests(VclusterScriptsTest):

    def test_create_imports_realm_resolving_every_placeholder(self):
        result = self.run_script(KEYCLOAK, "create", self.run)
        self.assert_success(result)
        commands = self.commands()

        # Delete-then-POST ordering: a stale realm must be gone before the
        # import, and the import status is verified explicitly.
        deletes = [i for i, line in enumerate(commands)
                   if " -X DELETE " in line and f"/admin/realms/{self.run}" in line]
        posts = [i for i, line in enumerate(commands)
                 if " -X POST " in line and "/admin/realms " in line]
        self.assertTrue(deletes, "the stale realm must be deleted before the import")
        self.assertTrue(posts, "the realm must be imported with a POST")
        self.assertLess(deletes[0], posts[0])

        # The rendered realm: renamed to the run, every id stripped, all
        # eight placeholders resolved (no literal __OSAC_ marker left).
        realm_posts = [line for line in self.bodies.read_text().splitlines()
                       if line.startswith("POST /admin/realms ")]
        self.assertEqual(len(realm_posts), 1)
        realm = realm_posts[0]
        self.assertNotIn("__OSAC_", realm)
        self.assertIn(f'"realm": "{self.run}"', realm)
        self.assertNotIn('"id":', realm)
        self.assertIn(f'"username": "admin"', realm)
        self.assertIn(self.KC_ADMIN_PASSWORD, realm)
        self.assertIn(f"https://osac-ui-{self.run}.{self.domain}", realm)
        for n in range(1, 6):
            self.assertIn(f"stub-secret-{n}", realm)
        self.assert_no_secrets_leaked(result)

    def test_admin_token_is_minted_once_per_create(self):
        result = self.run_script(KEYCLOAK, "create", self.run)
        self.assert_success(result)
        mints = [c for c in self.commands()
                 if "/realms/master/protocol/openid-connect/token" in c]
        self.assertEqual(len(mints), 1, self.commands_text())

    def test_create_fails_on_html_200_lookalike(self):
        # A proxy answering 200 with an HTML page must not pass as a
        # successful realm import: the import requires HTTP 201.
        result = self.run_script(KEYCLOAK, "create", self.run, env={
            "MOCK_KEYCLOAK_IMPORT_STATUS": "200",
            "MOCK_KEYCLOAK_IMPORT_BODY": "<html><body>login page</body></html>",
        })
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("expected 201", result.stderr)
        self.assert_no_secrets_leaked(result)

    def test_create_fails_without_admin_token(self):
        result = self.run_script(KEYCLOAK, "create", self.run,
                                 env={"MOCK_KEYCLOAK_TOKEN_FAILURE": "1"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("admin token", result.stderr)
        self.assert_no_secrets_leaked(result)

    def test_fixture_user_passwords_are_reset(self):
        result = self.run_script(KEYCLOAK, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        # The realm fixture carries eight non-service-account users; each
        # is looked up with exact=true and reset through the admin API.
        lookups = [c for c in commands
                   if "/users" in c and "exact=true" in c]
        resets = [c for c in commands if "/reset-password" in c]
        self.assertEqual(len(lookups), 8, self.commands_text())
        self.assertEqual(len(resets), 8, self.commands_text())
        for username in ("my_user", "tenant1_admin", "twotenant"):
            self.assertIn(f"Set password for realm user {username}.", result.stderr)

    def test_controller_realm_management_roles(self):
        result = self.run_script(KEYCLOAK, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        self.assertTrue([c for c in commands
                         if "role-mappings/clients/rm-1" in c and " -X POST " in c])
        self.assertTrue([c for c in commands
                         if "role-mappings/clients/rm-1" in c and " -X DELETE " in c])
        self.assertIn(
            "Granted create-client and view-clients to the osac-controller",
            result.stderr)

    def test_registration_policies_are_extended(self):
        result = self.run_script(KEYCLOAK, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        self.assertTrue([c for c in commands if "/components/comp-mappers" in c])
        self.assertTrue([c for c in commands if "/components/comp-templates" in c])
        self.assertTrue([c for c in commands if "/client-policies/profiles" in c])
        self.assertTrue([c for c in commands if "/client-policies/policies" in c])

    def test_vcluster_credential_secrets_created_with_derived_names(self):
        result = self.run_script(KEYCLOAK, "create", self.run)
        self.assert_success(result)
        for name in (f"{self.run}-fulfillment-controller-credentials",
                     f"{self.run}-osac-ui-backend-credentials",
                     "aap-fulfillment-secret-reader"):
            creates = [line for line in self.commands()
                       if "create secret generic" in line and name in line]
            self.assertTrue(
                creates, f"secret {name} must be created in the vcluster")
            self.assertIn(str(self.vc_kubeconfig), creates[0])

    def test_delete_removes_realm(self):
        result = self.run_script(KEYCLOAK, "delete", self.run)
        self.assert_success(result)
        self.assertTrue([c for c in self.commands()
                         if " -X DELETE " in c and f"/admin/realms/{self.run}" in c])
        self.assert_no_secrets_leaked(result)

    def test_delete_tolerates_missing_realm(self):
        result = self.run_script(KEYCLOAK, "delete", self.run,
                                 env={"MOCK_KEYCLOAK_DELETE_STATUS": "404"})
        self.assert_success(result)

    def test_create_requires_the_vcluster_kubeconfig_file(self):
        result = self.run_script(
            KEYCLOAK, "create", self.run,
            env={"KUBECONFIG": str(self.directory / "absent.kubeconfig")})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("KUBECONFIG", result.stderr)
        self.assertIn("is not a file", result.stderr)


# ── kafka-users.sh ──────────────────────────────────────────────────────────
class KafkaUsersTests(VclusterScriptsTest):

    def setUp(self):
        super().setUp()
        self.write_instance_values()
        self.write_kafka_render()

    def test_create_render_carries_the_pinned_flags(self):
        self.seed_kafka_state()
        result = self.run_script(KAFKA, "create", self.run)
        self.assert_success(result)
        helm = [line for line in self.commands() if line.startswith("helm ")]
        self.assertEqual(len(helm), 1, self.commands_text())
        for fragment in (
                "template osac charts/osac",
                "-f values/vmaas-ci/instance.yaml",
                "-f values/vcluster-ci/instance.yaml",
                f"-f {self.out_dir}/instance-values.yaml",
                f"--set-string global.instanceId={self.run}",
                f"--set-string global.clusterDomain={self.domain}",
                f"--set service.externalHostname=fulfillment-api-{self.run}.{self.domain}",
                f"--set service.internalHostname=fulfillment-internal-api-{self.run}.{self.domain}",
                f"--set ui.externalHostname=osac-ui-{self.run}.{self.domain}",
                f"--set ui.auth.oidcIssuerURL=https://keycloak-keycloak.{self.domain}"
                f"/realms/{self.run}",
                "--set kafka.remoteUsers.enabled=true",
                f"--set aap.controllerUrl=https://{AAP_HOST}",
        ):
            self.assertIn(fragment, helm[0])

    def test_create_render_uses_the_configured_aap_url(self):
        self.seed_kafka_state()
        result = self.run_script(
            KAFKA, "create", self.run,
            env={"AAP_CONTROLLER_URL": "https://custom-aap.example.com"})
        self.assert_success(result)
        helm = next(line for line in self.commands()
                    if line.startswith("helm "))
        self.assertIn("--set aap.controllerUrl=https://custom-aap.example.com", helm)

    def test_create_applies_and_labels_users(self):
        self.seed_kafka_state()
        result = self.run_script(KAFKA, "create", self.run)
        self.assert_success(result)
        self.assertTrue([c for c in self.commands()
                         if c.startswith(f"kubectl --kubeconfig {self.remote}")
                         and "apply -f -" in c and "osac-kafka" in c])
        for suffix in ("fulfillment-service", "osac-metering",
                       "osac-metering-echo-adapter"):
            self.assertTrue(
                [c for c in self.commands()
                 if "label kafkauser" in c and f"{self.run}-{suffix}" in c
                 and f"{INSTANCE_LABEL_KEY}={self.run}" in c],
                f"KafkaUser {self.run}-{suffix} must carry the instance label")

    def test_fulfillment_connection_secret_shape(self):
        self.seed_kafka_state()
        result = self.run_script(KAFKA, "create", self.run)
        self.assert_success(result)
        connection = [line for line in self.commands()
                      if "create secret generic" in line
                      and f"{self.run}-fulfillment-service-kafka" in line]
        self.assertTrue(connection, "the connection secret must be created")
        self.assertIn(str(self.vc_kubeconfig), connection[0])
        for key in ("brokers=", "user=", "password="):
            self.assertIn(f"--from-file={key}", connection[0])
        self.assert_no_secrets_leaked(result)

    def test_metering_secrets_copied_verbatim(self):
        self.seed_kafka_state()
        result = self.run_script(KAFKA, "create", self.run)
        self.assert_success(result)
        for suffix in ("osac-metering", "osac-metering-echo-adapter"):
            copies = [line for line in self.commands()
                      if "create secret generic" in line
                      and f"{self.run}-{suffix}" in line]
            self.assertTrue(copies, f"secret {self.run}-{suffix} must be copied")
            self.assertIn(str(self.vc_kubeconfig), copies[0])
            # The copy lands in the vcluster's osac-kafka namespace.
            self.assertIn("-n osac-kafka", copies[0])

    def test_create_fails_without_kafkauser_documents(self):
        self.write_kafka_render(names=[])
        result = self.run_script(KAFKA, "create", self.run)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no KafkaUser", result.stderr)

    def test_create_fails_without_fulfillment_user(self):
        self.write_kafka_render(names=[f"{self.run}-osac-metering"])
        result = self.run_script(KAFKA, "create", self.run)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"{self.run}-fulfillment-service", result.stderr)

    def test_create_fails_without_the_values_overlay(self):
        (self.out_dir / "instance-values.yaml").unlink()
        result = self.run_script(KAFKA, "create", self.run)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("instance-values.yaml", result.stderr)

    def test_strimzi_secret_wait_polls_and_does_not_proceed(self):
        # One user's Strimzi secret never appears: the wait keeps polling
        # and the run never reaches the connection secret. The loud 300s
        # timeout die is real wall-clock time (no test knob -- flagged in
        # the suite's report), so the process is killed after a window.
        users = (f"{self.run}-fulfillment-service", f"{self.run}-osac-metering")
        self.write_kafka_render(names=list(users))
        self.kafkauser_list.write_text(
            "".join(f"kafkauser.kafka.strimzi.io/{name}\n" for name in users))
        self.secret_list.write_text(
            f"secret/{self.run}-fulfillment-service\n")
        process = self.run_script_until_killed(KAFKA, "create", self.run)
        polls = [c for c in self.commands()
                 if "get secret" in c and "-o jsonpath={.data.password}" in c]
        self.assertGreater(
            len(polls), 5,
            "the Strimzi secret wait must keep polling; log tail:\n"
            + "\n".join(self.commands()[-20:]))
        self.assertFalse(any("create secret generic" in c
                             for c in self.commands()))

    def test_delete_removes_users_before_secrets(self):
        self.seed_kafka_state()
        result = self.run_script(KAFKA, "delete", self.run)
        self.assert_success(result)
        commands = self.commands()
        user_deletes = [i for i, line in enumerate(commands)
                        if "delete kafkauser" in line]
        secret_deletes = [i for i, line in enumerate(commands)
                          if "delete secret" in line]
        self.assertEqual(len(user_deletes), 3)
        self.assertEqual(len(secret_deletes), 3)
        # The KafkaUsers go first: Strimzi recreates a user's secret while
        # the KafkaUser still exists.
        self.assertLess(max(user_deletes), min(secret_deletes))
        # Everything run-owned is gone (waited absent).
        self.assertEqual(self.kafkauser_list.read_text(), "")
        self.assertEqual(self.secret_list.read_text(), "")
        self.assertTrue([c for c in self.commands()
                         if f"-l {INSTANCE_LABEL_KEY}={self.run}" in c])

    def test_delete_without_users_succeeds(self):
        result = self.run_script(KAFKA, "delete", self.run)
        self.assert_success(result)
        self.assertIn("nothing to delete", result.stderr)


# ── openbao-namespace.sh ────────────────────────────────────────────────────
class OpenbaoNamespaceTests(VclusterScriptsTest):

    def test_create_wires_namespace_and_auth_through_pod_exec(self):
        result = self.run_script(OPENBAO, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        issuer = f"https://keycloak-keycloak.{self.domain}/realms/{self.run}"

        # Every bao call rides a kubectl exec into the shared pod.
        execs = [c for c in commands if " exec -i " in c]
        self.assertTrue(execs, "the bao calls must run through kubectl exec")
        for line in execs:
            self.assertIn(f"--kubeconfig {self.remote}", line)
            self.assertIn("-n osac-infra", line)
            self.assertIn("exec -i openbao-0 --container server -- sh -s", line)
            self.assertIn("/vault/data/bootstrap.json", line)

        self.assertIn(f"bao namespace create {self.run}", commands)
        self.assertIn(f"bao auth enable -namespace={self.run} -path=jwt jwt",
                      commands)
        self.assertIn(
            f"bao policy write -namespace={self.run} lifecycle"
            f" /tmp/lifecycle-policy-{self.run}.hcl", commands)
        self.assertTrue([c for c in commands
                         if c.startswith(f"bao write -namespace={self.run}"
                                         " auth/jwt/config")
                         and f"oidc_discovery_url={issuer}" in c
                         and "oidc_discovery_ca_pem=@" in c
                         and "default_role=lifecycle" in c])
        self.assertTrue([c for c in commands
                         if c.startswith(f"bao write -namespace={self.run}"
                                         " auth/jwt/role/lifecycle")
                         and "role_type=jwt" in c
                         and "bound_audiences=osac-api" in c
                         and "user_claim=sub" in c
                         and "token_ttl=1h" in c])

        # The root token never left the pod: it was parsed inside the
        # exec from the bootstrap file, so it is in neither the stubs'
        # argument log nor the script's own output.
        self.assertNotIn(self.BAO_ROOT_TOKEN, self.commands_text())
        self.assertNotIn(self.BAO_ROOT_TOKEN, result.stderr + result.stdout)

    def test_create_is_idempotent(self):
        self.bao_state.write_text(f"{self.run}\n")
        self.bao_auth_state.write_text(f"{self.run}\n")
        result = self.run_script(OPENBAO, "create", self.run)
        self.assert_success(result)
        self.assertIn("already exists", result.stderr)
        commands = self.commands()
        self.assertNotIn(f"bao namespace create {self.run}", commands)
        self.assertNotIn(f"bao auth enable -namespace={self.run} -path=jwt jwt",
                         commands)

    def test_delete_removes_namespace_and_waits_for_absence(self):
        self.bao_state.write_text(f"{self.run}\n")
        result = self.run_script(OPENBAO, "delete", self.run)
        self.assert_success(result)
        commands = self.commands()
        self.assertIn(f"bao namespace delete {self.run}", commands)
        # The absence check ran again after the delete (the wait).
        deletes = [i for i, c in enumerate(commands)
                   if f"bao namespace delete {self.run}" in c]
        lists = [i for i, c in enumerate(commands)
                 if "bao namespace list" in c]
        self.assertLess(deletes[0], lists[-1])
        self.assertNotIn(self.run, self.bao_state.read_text())
        self.assertNotIn(self.BAO_ROOT_TOKEN,
                         self.commands_text() + result.stderr + result.stdout)

    def test_delete_absent_namespace_succeeds(self):
        result = self.run_script(OPENBAO, "delete", self.run)
        self.assert_success(result)
        self.assertIn("nothing to delete", result.stderr)
        self.assertNotIn(f"bao namespace delete {self.run}", self.commands())


class OpenbaoLifecyclePolicyTests(unittest.TestCase):
    """The run script's lifecycle policy must match the chart's copy.

    openbao-namespace.sh re-creates per-run what bundled-openbao.yaml's
    init.sh creates for the shared install, so the two lifecycle policies
    are one contract. They drifted once: the script dropped the
    +/sys/auth read rule and fulfillment's ListAuthWithContext failed
    with 403 on every tenant reconcile where the jwt mount pre-exists.
    This comparison would have caught the drift in either direction.
    """

    RULE = re.compile(
        r'path "([^"]+)"\s*\{[^}]*?capabilities = (\[[^\]]*\])', re.S)

    def policy_rules(self, text):
        """The (path, capabilities) pairs of the <<'POLICY' heredoc, in
        file order -- the heredoc both files write their policy from."""
        rest = text[text.index("<<'POLICY'"):]
        end = re.search(r"^\s*POLICY\s*$", rest, re.M).start()
        return self.RULE.findall(rest[:end])

    def test_policy_matches_bundled_openbao_exactly(self):
        script = self.policy_rules(OPENBAO.read_text())
        chart = self.policy_rules(BUNDLED_OPENBAO.read_text())
        self.assertTrue(chart, "the bundled chart's policy was not found")
        self.assertEqual(script, chart)


# ── bootstrap-vcluster.sh ───────────────────────────────────────────────────
class BootstrapVclusterTests(VclusterScriptsTest):

    def test_create_installs_cert_manager_through_the_installer_target(self):
        result = self.run_script(BOOTSTRAP, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        self.assertIn(f"make -C {INSTALLER} cert-manager", commands)
        # The exported KUBECONFIG points the target at the vcluster.
        self.assertIn(f"make KUBECONFIG={self.vc_kubeconfig}", commands)

    def test_create_phase_ordering(self):
        result = self.run_script(BOOTSTRAP, "create", self.run)
        self.assert_success(result)
        remote = str(self.remote)
        vc = str(self.vc_kubeconfig)
        self.assert_in_order(
            f"kubectl --kubeconfig {vc} get namespace default -o name",
            f"kubectl --kubeconfig {vc} get namespace osac -o name",
            f"kubectl --kubeconfig {vc} create namespace osac",
            f"kubectl --kubeconfig {vc} delete clusterrolebinding"
            " osac-e2e-system-admin --ignore-not-found",
            f"kubectl --kubeconfig {vc} create clusterrolebinding"
            " osac-e2e-system-admin",
            f"make -C {INSTALLER} cert-manager",
            f"kubectl --kubeconfig {remote} -n cert-manager get secret default-ca",
            f"kubectl --kubeconfig {vc} -n cert-manager create secret generic"
            " default-ca",
            f"kubectl --kubeconfig {remote} -n osac get configmap ca-bundle",
            f"kubectl --kubeconfig {remote} -n osac get secret"
            " osac-aap-admin-password",
            f"kubectl --kubeconfig {vc} -n osac create serviceaccount {self.run}-aap",
            f"kubectl --kubeconfig {vc} -n osac create token {self.run}-aap"
            " --duration 8760h",
        )

    def test_ca_copy_reads_outer_and_writes_vcluster(self):
        result = self.run_script(BOOTSTRAP, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        # The CA lands in the vcluster's cert-manager namespace (where
        # cert-manager reads ClusterIssuer CA secrets), read from the
        # outer cluster's kubeconfig.
        self.assertTrue([c for c in commands
                         if c.startswith(f"kubectl --kubeconfig {self.remote}"
                                         " -n cert-manager get secret default-ca")])
        self.assertTrue([c for c in commands
                         if c.startswith(f"kubectl --kubeconfig {self.vc_kubeconfig}"
                                         " -n cert-manager create secret generic"
                                         " default-ca")])
        self.assertIn("kubectl created ClusterIssuer default-ca", commands)
        self.assertTrue([c for c in commands
                         if "wait --for=condition=Ready clusterissuer/default-ca"
                         " --timeout=120s" in c])

    def test_configmap_copies_use_the_outer_kubeconfig(self):
        result = self.run_script(BOOTSTRAP, "create", self.run)
        self.assert_success(result)
        remote = str(self.remote)
        vc = str(self.vc_kubeconfig)
        commands = self.commands()
        for configmap in ("ca-bundle", "openshift-service-ca.crt"):
            self.assertTrue([c for c in commands
                             if f"get configmap {configmap}" in c
                             and f"--kubeconfig {remote}" in c],
                            f"configmap {configmap} must be read from the outer")
            self.assertTrue([c for c in commands
                             if f"create configmap {configmap}" in c
                             and f"--kubeconfig {vc}" in c],
                            f"configmap {configmap} must be written to the vcluster")

    def test_aap_token_secret_and_file(self):
        result = self.run_script(BOOTSTRAP, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        secret_creates = [c for c in commands
                          if "create secret generic aap-vcluster-token" in c]
        self.assertTrue(secret_creates, "the aap-vcluster-token secret is staged")
        self.assertIn(str(self.vc_kubeconfig), secret_creates[0])
        self.assertIn("--from-file=token=", secret_creates[0])
        # The out-of-band file copy: mode 600, never echoed.
        token_file = self.out_dir / "aap-token"
        self.assertEqual(token_file.read_text(), self.AAP_TOKEN_SENTINEL)
        self.assertEqual(token_file.stat().st_mode & 0o777, 0o600)
        self.assert_no_secrets_leaked(result)

    def test_create_requires_both_kubeconfigs(self):
        result = self.run_script(BOOTSTRAP, "create", self.run,
                                 remove=("REMOTE_KUBECONFIG",))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("REMOTE_KUBECONFIG is required", result.stderr)
        result = self.run_script(
            BOOTSTRAP, "create", self.run,
            env={"KUBECONFIG": str(self.directory / "absent.kubeconfig")})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("is not a file", result.stderr)

    def test_delete_removes_only_bootstrap_objects_in_order(self):
        result = self.run_script(BOOTSTRAP, "delete", self.run)
        self.assert_success(result)
        vc = str(self.vc_kubeconfig)
        self.assert_in_order(
            f"kubectl --kubeconfig {vc} delete clusterrolebinding"
            " osac-e2e-system-admin",
            f"kubectl --kubeconfig {vc} delete clusterrolebinding {self.run}-aap",
            f"kubectl --kubeconfig {vc} -n osac delete serviceaccount"
            f" {self.run}-aap",
            f"kubectl --kubeconfig {vc} -n osac delete secret"
            " aap-vcluster-token",
        )

    def test_delete_is_fatal_on_real_errors_but_tolerates_notfound(self):
        # NotFound counts as success for every object.
        result = self.run_script(BOOTSTRAP, "delete", self.run,
                                 env={"MOCK_VC_DELETE": "notfound"})
        self.assert_success(result)
        self.assertIn("already gone", result.stderr)
        # Any other failure is fatal: down calls this while the vcluster
        # is still alive.
        result = self.run_script(BOOTSTRAP, "delete", self.run,
                                 env={"MOCK_VC_DELETE": "unreachable"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Could not delete", result.stderr)

    def test_delete_warns_when_the_vcluster_never_bootstrapped(self):
        result = self.run_script(
            BOOTSTRAP, "delete", self.run,
            env={"KUBECONFIG": str(self.directory / "absent.kubeconfig")})
        self.assert_success(result)
        self.assertIn("nothing to delete inside the vcluster", result.stderr)


# ── overlay.sh ──────────────────────────────────────────────────────────────
class OverlayTests(VclusterScriptsTest):

    def read_overlay(self):
        path = self.out_dir / "instance-values.yaml"
        self.assertTrue(path.is_file(), f"{path} was not rendered")
        return parse_scalar_yaml(path.read_text())

    def test_render_carries_exactly_the_reduced_vmaas_key_set(self):
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"AAP_CONTROLLER_URL": AAP_URL})
        self.assert_success(result)
        self.assertEqual(self.read_overlay(), {
            "global": {"instanceId": self.run},
            "operator": {"aap": {"url": f"{GATEWAY_URL}/api/controller"}},
            "aap": {
                "controllerUrl": AAP_URL,
                "gatewayUrl": GATEWAY_URL,
                "configAsCode": {
                    "vclusterCredential": {"secretName": "aap-vcluster-token"}},
            },
        })

    def test_render_bmaas_carries_the_bmf_and_instance_group_keys(self):
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"SUITE": "bmaas",
                                      "AAP_CONTROLLER_URL": AAP_URL})
        self.assert_success(result)
        values = self.read_overlay()
        self.assertEqual(values["bmf"], {
            "metal3": {"enabled": "true", "namespace": f"{self.run}-hosts"},
            "env": {"aapUrl": f"{GATEWAY_URL}/api/controller",
                    "aapTemplatePrefix": self.run},
        })
        # Only bmaas enables the cluster fulfillment instance group, and
        # it continues the single top-level aap key.
        self.assertEqual(
            values["aap"]["instanceGroups"],
            {"clusterFulfillment": {"enabled": "true"}})
        self.assertEqual(values["aap"]["controllerUrl"], AAP_URL)

    def test_render_caas_carries_bmf_but_no_instance_group(self):
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"SUITE": "caas",
                                      "AAP_CONTROLLER_URL": AAP_URL})
        self.assert_success(result)
        values = self.read_overlay()
        self.assertEqual(values["bmf"]["metal3"]["namespace"], f"{self.run}-hosts")
        self.assertNotIn("instanceGroups", values["aap"])

    def test_render_rejects_unknown_suites(self):
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"SUITE": "bogus"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("SUITE must be vmaas, bmaas or caas", result.stderr)

    def test_prints_the_install_command_shape(self):
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"AAP_CONTROLLER_URL": AAP_URL})
        self.assert_success(result)
        command = next(line for line in result.stderr.splitlines()
                       if line.startswith("make -C "))
        self.assertIn(
            f"make -C {INSTALLER} install-osac PLATFORM=openshift"
            " PROFILE=vcluster-ci NS=osac", command)
        self.assertIn(f"KUBECONFIG={self.out_dir}/kubeconfig", command)
        self.assertIn(f"REMOTE_KUBECONFIG={self.remote}", command)
        self.assertIn(f"CLUSTER_DOMAIN={self.domain}", command)
        # A vcluster cannot report clusterversion; the command carries the
        # outer cluster's version for the input-validation gate.
        self.assertIn("CLUSTER_OCP_VERSION=4.22", command)
        self.assertIn(f"--set aap.aap.instance.name=osac-aap", command)
        self.assertIn(
            f'EXTRA_HELM_ARGS="--values {self.out_dir}/instance-values.yaml',
            command)
        # vmaas is the Makefile's own base (PROFILE=vcluster-ci layers
        # vmaas-ci then the run layer), so it adds no suite values; the b
        # and c suites layer their profile, a re-applied run layer and the
        # suite's run delta.
        self.assertNotIn("values/bmaas-ci", command)
        self.assertNotIn("values/vcluster-ci/vmaas.yaml", command)
        for fragment in (
                f"--set service.externalHostname=fulfillment-api-{self.run}.{self.domain}",
                f"--set service.internalHostname=fulfillment-internal-api-{self.run}.{self.domain}",
                f"--set ui.externalHostname=osac-ui-{self.run}.{self.domain}",
                f"--set ui.auth.oidcIssuerURL=https://keycloak-keycloak.{self.domain}"
                f"/realms/{self.run}",
        ):
            self.assertIn(fragment, command)
        self.assertNotIn("AAP_LICENSE_FILE", command)

    def test_install_command_layers_the_suite_profile(self):
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"SUITE": "bmaas",
                                      "AAP_CONTROLLER_URL": AAP_URL})
        self.assert_success(result)
        command = next(line for line in result.stderr.splitlines()
                       if line.startswith("make -C "))
        # The b and c suites replace the Makefile's vmaas-ci base with their
        # own profile, re-apply the run layer over it (the suite profiles
        # carry the run layer's keys as their standalone literals) and add
        # the suite's run delta.
        self.assertIn(
            f'EXTRA_HELM_ARGS="--values {INSTALLER}'
            f'/values/bmaas-ci/instance.yaml'
            f' --values {INSTALLER}/values/vcluster-ci/instance.yaml'
            f' --values {INSTALLER}/values/vcluster-ci/bmaas.yaml'
            f' --values {self.out_dir}/instance-values.yaml',
            command)

    def test_install_command_carries_optional_passthroughs(self):
        extra = self.directory / "extra-values.yaml"
        extra.write_text("# lab-specific values\n")
        result = self.run_script(
            OVERLAY, "render", self.run,
            env={"AAP_CONTROLLER_URL": AAP_URL,
                 "AAP_LICENSE_FILE": "/tmp/license.zip",
                 "AAP_INSTANCE": "custom-aap",
                 "VCLUSTER_EXTRA_VALUES": str(extra)})
        self.assert_success(result)
        command = next(line for line in result.stderr.splitlines()
                       if line.startswith("make -C "))
        self.assertIn("AAP_LICENSE_FILE=/tmp/license.zip", command)
        self.assertIn("--set aap.aap.instance.name=custom-aap", command)
        # The extra values ride the run directory copy, not the original
        # path: every render of the run (install, routes, kafka-users)
        # layers the same file.
        run_dir = self.out_dir
        self.assertTrue((run_dir / "extra-values.yaml").is_file(),
                        "overlay.sh must copy VCLUSTER_EXTRA_VALUES into the run directory")
        self.assertEqual((run_dir / "extra-values.yaml").read_text(),
                         "# lab-specific values\n")
        self.assertIn(f"--values {run_dir}/extra-values.yaml", command)

    def test_extra_values_missing_file_is_rejected(self):
        result = self.run_script(
            OVERLAY, "render", self.run,
            env={"AAP_CONTROLLER_URL": AAP_URL,
                 "VCLUSTER_EXTRA_VALUES": str(self.directory / "missing.yaml")})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("VCLUSTER_EXTRA_VALUES", result.stderr)
        self.assertIn("is not a file", result.stderr)

    def test_aap_controller_url_resolves_from_the_outer_route(self):
        result = self.run_script(OVERLAY, "render", self.run)
        self.assert_success(result)
        self.assertIn(
            f"kubectl --kubeconfig {self.remote} -n osac get route osac-aap-controller"
            " -o jsonpath={.spec.host}", self.commands())
        values = self.read_overlay()
        self.assertEqual(values["aap"]["controllerUrl"], AAP_URL)

    def test_usage_is_printed_without_a_subcommand(self):
        result = self.run_script(OVERLAY)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Usage:", result.stderr)


# ── publish-routes.sh ───────────────────────────────────────────────────────
class PublishRoutesTests(VclusterScriptsTest):

    ROUTE_COMPONENTS = ("fulfillment-api", "fulfillment-internal-api",
                        "osac-ui", "osac-metering-echo-adapter")

    def setUp(self):
        super().setUp()
        self.write_instance_values()
        self.write_route_render()

    def write_route_render(self, with_routes=True):
        docs = []
        if with_routes:
            for component in self.ROUTE_COMPONENTS:
                termination = "passthrough" if component.startswith("fulfillment") else "edge"
                docs.append(
                    "---\n"
                    "apiVersion: route.openshift.io/v1\n"
                    "kind: Route\n"
                    "metadata:\n"
                    f"  name: {component}\n"
                    f"  namespace: vc-{self.run}\n"
                    "spec:\n"
                    f"  host: {component}-{self.run}.{self.domain}\n"
                    "  to:\n"
                    "    kind: Service\n"
                    f"    name: {component}\n"
                    "  port:\n"
                    f"    targetPort: {component}\n"
                    "  tls:\n"
                    f"    termination: {termination}\n")
        else:
            docs.append(
                "---\n"
                "apiVersion: apps/v1\n"
                "kind: Deployment\n"
                "metadata:\n"
                "  name: fulfillment-api\n")
        self.helm_render.write_text("".join(docs))

    def test_pre_install_uses_predicted_syncer_backends_without_admission_wait(self):
        result = self.run_script(PUBLISH, "create", self.run, "--pre-install")
        self.assert_success(result)
        commands = self.commands()
        helm_template = next(line for line in commands
                             if line.startswith("helm template "))
        for pinned in (
                "template osac charts/osac",
                "-f values/vmaas-ci/instance.yaml",
                "-f values/vcluster-ci/instance.yaml",
                f"--set-string global.instanceId={self.run}",
                "--set service.remoteRoutes.enabled=true",
                f"--set-string service.remoteRoutes.namespace=vc-{self.run}",
        ):
            self.assertIn(pinned, helm_template)
        self.assertTrue([c for c in commands
                         if c.startswith(f"kubectl --kubeconfig {self.remote}")
                         and "apply -f -" in c], commands)
        # Backends are the predicted syncer names, and no admission wait runs.
        for component in self.ROUTE_COMPONENTS:
            self.assertTrue(
                [c for c in commands
                 if f"patch route {component}" in c
                 and f"{component}-x-osac-x-{self.run}" in c],
                f"route {component} must point at its predicted syncer service")
        self.assertFalse(any("Admitted" in c for c in commands))
        self.assertIn("no admission wait", result.stderr)

    def test_post_install_discovers_syncer_suffixed_services(self):
        services = "\n".join(
            f"{component}\n{component}-x-osac-x-{self.run}"
            for component in self.ROUTE_COMPONENTS)
        result = self.run_script(PUBLISH, "create", self.run,
                                 env={"MOCK_VC_SERVICES": services})
        self.assert_success(result)
        commands = self.commands()
        for component in self.ROUTE_COMPONENTS:
            patched = [c for c in commands if f"patch route {component}" in c]
            self.assertEqual(len(patched), 1, self.commands_text())
            # The syncer's -x- suffixed name wins over the bare chart name.
            self.assertIn(f"{component}-x-osac-x-{self.run}", patched[0])
            self.assertNotIn(f'"name":"{component}"', patched[0])
        # The post-install mode waits for admission on every route.
        self.assertEqual(sum("Admitted" in c for c in commands), 4)

    def test_post_install_falls_back_to_the_bare_service_name(self):
        services = "\n".join(self.ROUTE_COMPONENTS)
        result = self.run_script(PUBLISH, "create", self.run,
                                 env={"MOCK_VC_SERVICES": services})
        self.assert_success(result)
        for component in self.ROUTE_COMPONENTS:
            patched = [c for c in self.commands()
                       if f"patch route {component}" in c]
            self.assertEqual(len(patched), 1)
            self.assertIn(f'"name":"{component}"', patched[0])

    def test_admission_wait_reapplies_a_disappeared_route(self):
        services = "\n".join(
            f"{component}-x-osac-x-{self.run}"
            for component in self.ROUTE_COMPONENTS)
        result = self.run_script(
            PUBLISH, "create", self.run,
            env={"MOCK_VC_SERVICES": services, "MOCK_ROUTE_NOT_FOUND_ONCE": "1"})
        self.assert_success(result)
        self.assertIn("disappeared", result.stderr)
        # The rendered manifest was applied again after the NotFound read.
        applies = [c for c in self.commands()
                   if c.startswith(f"kubectl --kubeconfig {self.remote}")
                   and "apply -f -" in c]
        self.assertEqual(len(applies), 2, self.commands_text())

    def test_zero_route_render_fails(self):
        self.write_route_render(with_routes=False)
        result = self.run_script(PUBLISH, "create", self.run)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no Route documents", result.stderr)

    def test_post_install_fails_when_no_service_exists(self):
        result = self.run_script(PUBLISH, "create", self.run)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("No service for fulfillment-api", result.stderr)
        self.assertIn("publish with --pre-install", result.stderr)

    def test_ambiguous_syncer_match_fails(self):
        services = "\n".join(
            f"{component}-x-osac-x-{self.run}\n{component}-x-other"
            for component in self.ROUTE_COMPONENTS)
        result = self.run_script(PUBLISH, "create", self.run,
                                 env={"MOCK_VC_SERVICES": services})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("ambiguously", result.stderr)

    def test_requires_the_values_overlay(self):
        (self.out_dir / "instance-values.yaml").unlink()
        result = self.run_script(PUBLISH, "create", self.run)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("instance-values.yaml", result.stderr)
        self.assertIn("overlay.sh render", result.stderr)

    def test_usage_is_enforced(self):
        result = self.run_script(PUBLISH)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("usage: publish-routes.sh create <run> [--pre-install]",
                      result.stderr)


# ── vcluster-run.sh ─────────────────────────────────────────────────────────
class VclusterRunTests(VclusterScriptsTest):

    def setUp(self):
        super().setUp()
        self.env["AAP_CONTROLLER_URL"] = AAP_URL
        self.sandbox_run_scripts()
        # The orchestrator's own default location: under the sandboxed
        # installer's .vcluster-runs/ tree, like a real run (down's
        # remove_out_dir refuses anything outside that tree without an
        # explicit VCLUSTER_OUT_DIR_CONFIRM=yes).
        self.out_dir = self.sandbox / ".vcluster-runs" / self.run
        self.out_dir.mkdir(parents=True)
        self.vc_kubeconfig = self.out_dir / "kubeconfig"
        self.vc_kubeconfig.write_text("vcluster config\n")
        self.env["VCLUSTER_OUT_DIR"] = str(self.out_dir)
        self.env["KUBECONFIG"] = str(self.vc_kubeconfig)
        self.write_instance_values()

    def test_up_runs_phases_in_order_without_an_aap_phase(self):
        result = self.run_script(self.scripts / "vcluster-run.sh", "up", self.run)
        self.assert_success(result)
        vc = str(self.vc_kubeconfig)
        self.assert_in_order(
            "sibling vcluster-runtime.sh check",
            f"sibling vcluster-runtime.sh create-cluster {self.run}",
            f"make -C {self.sandbox} cert-manager",
            f"kubectl --kubeconfig {vc} -n osac create secret generic"
            " aap-vcluster-token",
            f"sibling keycloak-realm.sh create {self.run}",
            f"sibling kafka-users.sh create {self.run}",
            f"sibling openbao-namespace.sh create {self.run}",
            # Pre-install routes: the console-proxy's JWKS fetch deadlocks
            # helm --wait without them (live-verified).
            f"sibling publish-routes.sh create {self.run} --pre-install",
        )
        # The aap-org phase is gone: the aap chart's config-as-code owns
        # the org, credential and schedules now.
        self.assertNotIn("aap-org", self.commands_text())
        self.assertNotIn("aap-org", result.stderr)
        # The overlay phase ran between create-cluster and the bootstrap.
        self.assertTrue((self.out_dir / "instance-values.yaml").is_file())
        self.assertIn("up complete", result.stderr)
        self.assertIn(f"vcluster-publish-routes RUN={self.run}", result.stderr)
        self.assertIn(
            f"make -C {self.sandbox} install-osac PLATFORM=openshift"
            " PROFILE=vcluster-ci NS=osac", result.stderr)

    def test_up_aborts_naming_the_failing_phase(self):
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "up", self.run,
            env={"MOCK_FAIL_SIBLING": "keycloak-realm.sh"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("phase 'keycloak-realm' FAILED", result.stderr)
        self.assertIn(f"vcluster-run.sh down {self.run}", result.stderr)
        commands = self.commands()
        self.assertTrue(any(f"keycloak-realm.sh create {self.run}" in c
                            for c in commands))
        self.assertFalse(any(f"kafka-users.sh create" in c for c in commands))
        self.assertFalse(any(f"openbao-namespace.sh create" in c for c in commands))

    def test_up_refuses_a_predecessors_leftover_database(self):
        # db-init recreates idempotently (WHERE NOT EXISTS), so a database
        # left behind by a predecessor whose down never ran is inherited
        # silently: stale tenants without their Keycloak organizations
        # (live-verified: a from-scratch rerun failed every e2e fixture on
        # the missing organization). Up must refuse before creating
        # anything, naming the remediation.
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "up", self.run,
            env={"MOCK_PG_DATABASE_EXIST": "1"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"Database '{self.run}_service' already exists", result.stderr)
        self.assertIn(f"vcluster-down RUN={self.run}", result.stderr)
        self.assertIn("Refusing to inherit stale state", result.stderr)
        # Nothing was created: the refusal precedes every phase.
        commands = self.commands()
        self.assertFalse(any("create-cluster" in c for c in commands))
        self.assertFalse(any("keycloak-realm.sh create" in c for c in commands))

    def test_up_aborts_when_the_bootstrap_cannot_mint_the_token(self):
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "up", self.run,
            env={"MOCK_CREATE_TOKEN": ""})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("phase 'bootstrap' FAILED", result.stderr)
        self.assertFalse(any(f"keycloak-realm.sh create" in c
                             for c in self.commands()))

    def test_down_tears_down_in_load_bearing_order(self):
        self.out_dir.mkdir(exist_ok=True)
        (self.out_dir / "kubeconfig").write_text("vcluster\n")
        result = self.run_script(self.scripts / "vcluster-run.sh", "down", self.run)
        self.assert_success(result)
        vc = str(self.vc_kubeconfig)
        remote = str(self.remote)
        self.assert_in_order(
            f"sibling kafka-users.sh delete {self.run}",
            f"sibling openbao-namespace.sh delete {self.run}",
            f"sibling keycloak-realm.sh delete {self.run}",
            f"make -C {self.sandbox} uninstall-osac NS=osac",
            f"make KUBECONFIG={vc}",
            f"kubectl --kubeconfig {vc} delete clusterrolebinding"
            " osac-e2e-system-admin",
            f"sibling vcluster-runtime.sh delete-cluster {self.run}",
            f"rm -rf -- {self.out_dir}",
            f"kubectl --kubeconfig {remote} get kafkausers.kafka.strimzi.io -A",
        )
        self.assertFalse(self.out_dir.exists())
        self.assertIn("down complete", result.stderr)

    def test_down_uninstalls_the_release_firing_the_db_drop_hook(self):
        # The drop of the run's databases is db-init's inverse, so the
        # chart owns it: the db-drop post-delete hook fires on helm
        # uninstall and fails loudly when a database survives (the
        # stale-inheritance bug this teardown closes; a same-named rerun
        # otherwise inherits its predecessor's tenants). The phase uses
        # the installer's own target with the exported KUBECONFIG
        # pointing at the run's vcluster, and runs while the vcluster
        # still lives: post-delete hooks do NOT fire on bare namespace
        # deletion.
        self.out_dir.mkdir(exist_ok=True)
        (self.out_dir / "kubeconfig").write_text("vcluster\n")
        result = self.run_script(self.scripts / "vcluster-run.sh", "down", self.run)
        self.assert_success(result)
        commands = self.commands()
        vc = str(self.vc_kubeconfig)
        self.assertIn(f"make -C {self.sandbox} uninstall-osac NS=osac", commands)
        self.assertIn(f"make KUBECONFIG={vc}", commands)
        self.assertIn("phase 'uninstall-osac' (done)", result.stderr)
        # After the aap-organization phase (its deprovision pod reads the
        # chart-owned config-as-code secret the uninstall deletes) and
        # before the bootstrap deletes and the vcluster's deletion.
        deprovision = next(i for i, c in enumerate(commands)
                           if f" run osac-aap-deprovision-{self.run} " in f" {c} ")
        uninstall = commands.index(
            f"make -C {self.sandbox} uninstall-osac NS=osac")
        bootstrap = next(i for i, c in enumerate(commands)
                         if c.startswith(f"kubectl --kubeconfig {vc}"
                                         " delete clusterrolebinding"))
        self.assertLess(deprovision, uninstall)
        self.assertLess(uninstall, bootstrap)

    def test_down_verification_scan_is_name_anchored(self):
        self.out_dir.mkdir(exist_ok=True)
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"MOCK_KAFKA_USERS":
                 f"osac-kafka/{self.run}-fulfillment-service\n"
                 f"osac-kafka/{self.run}0-other\n"})
        self.assertNotEqual(result.returncode, 0)
        # The run-anchored leftover is listed; run10 is not run1.
        self.assertIn(f"kafkauser osac-kafka/{self.run}-fulfillment-service",
                      result.stderr)
        self.assertNotIn(f"{self.run}0-other", result.stderr)
        self.assertIn("left objects behind", result.stderr)

    def test_down_verification_scan_covers_helm_releases_and_realm(self):
        self.out_dir.mkdir(exist_ok=True)
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"MOCK_HELM_RELEASES_JSON":
                 json.dumps([{"name": self.run, "namespace": f"vc-{self.run}"}]),
                 "MOCK_CURL_CODE": "200"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"helm release vc-{self.run}/{self.run}", result.stderr)
        self.assertIn(f"keycloak realm {self.run} (HTTP 200)", result.stderr)

    def test_down_verification_scan_passes_clean(self):
        self.out_dir.mkdir(exist_ok=True)
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"MOCK_KAFKA_USERS": f"osac-kafka/{self.run}0-other\n",
                 "MOCK_NAMESPACES": f"osac-kafka\n{self.run}0\n"})
        self.assert_success(result)
        self.assertIn(
            f"found nothing named after run {self.run}", result.stderr)
        # The clean message is qualified by the phase report: the AAP,
        # Kafka-topic and PostgreSQL footprints were removed by their
        # phases, and the scan covers the rest. Nothing survives: the
        # lab validates fresh installations.
        self.assertIn("The AAP, Kafka and PostgreSQL footprints were removed", result.stderr)
        # The PostgreSQL databases are NOT survivors: db-init's
        # idempotent create turned survivors into silent stale-state
        # inheritance, so the db-drop post-delete hook now drops them
        # (fired by the uninstall-osac phase).
        self.assertNotIn("PostgreSQL databases", result.stderr)

    def test_down_deletes_the_runs_kafka_topics(self):
        # The broker auto-creates <run>.events.* topics on first produce
        # and nothing removed them, so a same-named rerun started on its
        # predecessor's message streams. The down flow must invoke the
        # typed sweep (uv run --script kafka_topics.py); the sweep's own
        # behavior -- parsing, verification, loud failure -- is covered
        # by the KafkaTopicsScriptTests at the python level.
        self.out_dir.mkdir(exist_ok=True)
        (self.out_dir / "kubeconfig").write_text("vcluster\n")
        result = self.run_script(self.scripts / "vcluster-run.sh", "down", self.run)
        self.assert_success(result)
        # The topic CRs are deleted by the kafka-users phase, label-scoped.
        commands = self.commands()
        self.assertTrue(
            any(
                f"kafka-users.sh delete {self.run}" in c
                for c in commands
            ),
            self.commands_text(),
        )

    def test_down_deletes_the_runs_aap_footprint_by_replaying_its_declarations(self):
        # The deprovision is the configure playbook over the same
        # declarations with platform_state: absent, run in a pod of the
        # very image the install's bootstrap job ran -- read from that
        # job's spec, not tracked as a second pin -- with the creation
        # environment replayed from the run's own config-as-code secret:
        # the delete path cannot drift from the create path because
        # there is only one path.
        self.out_dir.mkdir(exist_ok=True)
        result = self.run_script(self.scripts / "aap-organization.sh", "delete", self.run)
        self.assert_success(result)
        out = result.stdout + result.stderr
        self.assertIn("The deprovision playbook removed run", out)
        commands = self.commands()
        # The playbook rides inside the run's overrides JSON, where the
        # pieces carry JSON punctuation between them.
        self.assertTrue(
            any(
                "ansible-playbook" in c and "osac.config_as_code.deprovision" in c
                for c in commands
            ),
            self.commands_text(),
        )
        # The creation environment is replayed: the env of the run's own
        # config-as-code secret reaches the deprovision pod.
        self.assertTrue(
            any(f"--env OSAC_INSTANCE_ID={self.run}" in c for c in commands),
            self.commands_text(),
        )
        # The image is the bootstrap job's own: derived, never pinned.
        self.assertTrue(
            any(
                "get job osac-aap-bootstrap" in c
                and "{.spec.template.spec.containers[0].image}" in c
                for c in commands
            ),
            self.commands_text(),
        )
        run_commands = [
            c for c in commands
            if f" run osac-aap-deprovision-{self.run} " in f" {c} "
        ]
        self.assertTrue(run_commands, self.commands_text())
        run_command = run_commands[0]
        self.assertIn("mock-ee-image:tag", run_command)
        self.assertIn("ca-bundle", run_command)
        # Everything the deprovision needs comes from the run's own
        # vcluster: the phase must not consult the outer cluster.
        self.assertTrue(run_command.startswith(
            f"kubectl --kubeconfig {self.vc_kubeconfig} "), run_command)
        self.assertFalse(
            any(f"--kubeconfig {self.remote}" in c for c in commands),
            self.commands_text(),
        )

    def test_down_fails_loudly_when_the_deprovision_pod_fails(self):
        # A failed playbook fails the phase: the pod's exit is the
        # verdict, and the wait must not read a dead pod as success.
        result = self.run_script(
            self.scripts / "aap-organization.sh", "delete", self.run,
            env={"MOCK_DEPROVISION_POD_PHASE": "Failed"})
        self.assertNotEqual(result.returncode, 0)
        out = result.stdout + result.stderr
        self.assertIn("the playbook failed", out)

    def test_down_warns_at_the_bmh_boundary_without_touching_the_namespace(self):
        self.out_dir.mkdir(exist_ok=True)
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"MOCK_HOSTS_NS": "1",
                 "MOCK_NAMESPACES": f"{self.run}-hosts\n"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("setup-virtual-bmh.sh", result.stderr)
        self.assertIn("does not touch that namespace", result.stderr)
        self.assertIn(f"namespace {self.run}-hosts", result.stderr)
        self.assertFalse(any(f"delete namespace {self.run}-hosts" in c
                             for c in self.commands()))

    def test_down_refuses_to_remove_an_out_of_tree_out_dir(self):
        # A caller-controlled VCLUSTER_OUT_DIR (an accidental $HOME, "."
        # or any directory outside the installer's .vcluster-runs/ tree)
        # must never reach rm -rf.
        elsewhere = self.directory / "elsewhere"
        elsewhere.mkdir()
        (elsewhere / "precious.txt").write_text("do not delete\n")
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"VCLUSTER_OUT_DIR": str(elsewhere), "KUBECONFIG": ""})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(
            f"Refusing to remove VCLUSTER_OUT_DIR '{elsewhere}'", result.stderr)
        self.assertIn(f"{self.sandbox}/.vcluster-runs", result.stderr)
        self.assertIn("VCLUSTER_OUT_DIR_CONFIRM=yes", result.stderr)
        self.assertFalse(any(c.startswith("rm -rf") for c in self.commands()))
        self.assertTrue((elsewhere / "precious.txt").exists())

    def test_down_removes_an_out_of_tree_dir_only_with_explicit_confirmation(self):
        # The two-step: VCLUSTER_OUT_DIR_CONFIRM=yes is the caller's
        # explicit opt-in for an out-of-tree directory.
        elsewhere = self.directory / "elsewhere"
        elsewhere.mkdir()
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"VCLUSTER_OUT_DIR": str(elsewhere), "KUBECONFIG": "",
                 "VCLUSTER_OUT_DIR_CONFIRM": "yes"})
        self.assert_success(result)
        self.assertIn(f"rm -rf -- {elsewhere}", self.commands())
        self.assertFalse(elsewhere.exists())
        self.assertIn("down complete", result.stderr)

    def test_down_refuses_to_remove_the_root_directory(self):
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"VCLUSTER_OUT_DIR": "/", "KUBECONFIG": ""})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Refusing to remove VCLUSTER_OUT_DIR '/'", result.stderr)
        self.assertFalse(any(c.startswith("rm -rf") for c in self.commands()))

    def test_usage_is_enforced(self):
        for args in ((), ("sideways", self.run), ("up",)):
            with self.subTest(args=args):
                result = self.run_script(
                    self.scripts / "vcluster-run.sh", *args)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Usage:", result.stderr)


# ── allowlist environment (the make-export leak killer) ─────────────────────
class HermeticEnvironmentTests(VclusterScriptsTest):
    """Prove the harness never inherits os.environ.

    The Makefile exports AAP_LICENSE_FILE (and CI exports more); the
    previous test suite leaked such variables into the scripts under test
    and CI broke. Every child env here is the allowlist only. These tests
    poison the TEST PROCESS's own environment -- exactly what make does to
    this file -- and assert the scripts behave identically, plus control
    runs proving the poison would change behavior if it ever leaked.
    """

    HOSTILE = {
        "AAP_LICENSE_FILE": "/hostile/aap-license.zip",
        "VCLUSTER_EXTRA_VALUES": "/hostile/missing-extra-values.yaml",
        "KEYCLOAK_URL": "https://keycloak.evil.invalid",
        "AAP_CONTROLLER_URL": "https://aap.evil.invalid",
        "AAP_INSTANCE": "hostile-aap",
        "VCLUSTER_UID_POLL_TIMEOUT": "0",
    }
    # SUITE is allowlisted with the harness's own value, so an ambient
    # value must lose to it rather than be dropped.
    AMBIENT = {**HOSTILE, "SUITE": "caas"}
    # Only distinctive fragments can be grepped in output: ANSI color
    # codes carry digits, so numeric values appear in every log line.
    DISTINCTIVE = ("/hostile/", "evil.invalid", "hostile-aap")

    def test_child_environment_is_exactly_the_allowlist(self):
        with mock.patch.dict(os.environ, self.AMBIENT):
            env = self.child_env()
        for key in self.HOSTILE:
            self.assertNotIn(key, env,
                             f"the allowlist must drop ambient {key}")
        self.assertEqual(env.get("SUITE"), "vmaas",
                         "the allowlist value must win over the ambient SUITE")
        self.assertEqual(set(env), set(self.env))
        self.assertTrue(env["PATH"].startswith(str(self.bin) + ":"))

    def test_hostile_ambient_variables_leave_the_overlay_unchanged(self):
        baseline = self.run_script(OVERLAY, "render", self.run)
        self.assert_success(baseline)
        baseline_command = next(
            line for line in baseline.stderr.splitlines()
            if line.startswith("make -C "))
        baseline_values = (self.out_dir / "instance-values.yaml").read_text()
        with mock.patch.dict(os.environ, self.AMBIENT):
            hostile = self.run_script(OVERLAY, "render", self.run)
        self.assert_success(hostile)
        self.assertEqual(
            (self.out_dir / "instance-values.yaml").read_text(),
            baseline_values,
            "the rendered overlay changed under hostile ambient variables")
        hostile_command = next(
            line for line in hostile.stderr.splitlines()
            if line.startswith("make -C "))
        self.assertEqual(hostile_command, baseline_command)
        for fragment in self.DISTINCTIVE:
            self.assertNotIn(fragment, hostile.stderr)
            self.assertNotIn(fragment, self.commands_text())

    def test_hostile_ambient_variables_leave_keycloak_create_unchanged(self):
        with mock.patch.dict(os.environ, self.AMBIENT):
            result = self.run_script(KEYCLOAK, "create", self.run)
        self.assert_success(result)
        curls = [c for c in self.commands() if c.startswith("curl ")]
        self.assertTrue(curls, "keycloak-realm.sh must have talked to Keycloak")
        for line in curls:
            self.assertIn(KEYCLOAK_BASE, line)
            self.assertNotIn("evil.invalid", line)
        self.assertNotIn("evil.invalid", result.stderr + result.stdout)

    def test_hostile_ambient_variables_leave_cluster_creation_unchanged(self):
        # The UID-range annotation appears only on the second poll; a
        # leaked VCLUSTER_UID_POLL_TIMEOUT=0 would abort the create.
        with mock.patch.dict(os.environ, self.AMBIENT):
            result = self.run_shell(
                f"create_cluster {RUN}", env={"MOCK_UID_EMPTY_ATTEMPTS": "1"})
        self.assert_success(result)
        self.assertTrue((self.out_dir / "kubeconfig").is_file())

    def test_control_a_leaked_keycloak_url_would_change_behavior(self):
        # Sensitivity control: when the hostile KEYCLOAK_URL is passed
        # explicitly, the script follows it and fails -- so the allowlist
        # above is load-bearing, not vacuous.
        result = self.run_script(
            KEYCLOAK, "create", self.run,
            env={"KEYCLOAK_URL": self.HOSTILE["KEYCLOAK_URL"]})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(self.HOSTILE["KEYCLOAK_URL"], result.stderr)

    def test_control_a_leaked_poll_timeout_would_change_behavior(self):
        # Sensitivity control: an explicitly passed zero poll timeout
        # aborts the create while the annotation is still missing.
        result = self.run_shell(
            f"create_cluster {RUN}",
            env={"MOCK_UID_EMPTY_ATTEMPTS": "1",
                 "VCLUSTER_UID_POLL_TIMEOUT": "0"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no openshift.io/sa.scc.uid-range annotation",
                      result.stderr)


if __name__ == "__main__":
    unittest.main()
