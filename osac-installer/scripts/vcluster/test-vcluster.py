#!/usr/bin/env python3
"""Exercise every scripts/vcluster/ lifecycle script with stubbed CLIs.

Runs the real create/delete phases of common.sh, vcluster-runtime.sh,
openbao-namespace.sh, bootstrap-vcluster.sh, overlay.sh and
vcluster-run.sh against bash stubs for kubectl, oc, helm, curl, bao,
openssl, vcluster and make. The stubs log every argument they receive to
MOCK_LOG, so the tests assert phase ordering, command shape and the
pinned render values; because the scripts pass every secret through
files instead of command lines, the full-argument log also proves no
secret value leaks. The run's realm, Kafka share and routes are driven
through their own helm releases (<run>-infra, <run>-share) whose chart
sides test-vcluster-render.py pins; here the stubs pin the runner-side
shape: the helm commands, the secret mirrors the releases' Jobs feed,
and the down flow's uninstalls. The only live HTTP endpoint the stubs
serve is the Keycloak realm discovery URL the down verification scan
probes.

Every child process runs under an allowlist environment built from
scratch -- PATH (stub bin + system), HOME, TMPDIR, the MOCK_* knobs and
the explicit test inputs -- never os.environ. The Makefile exports
variables such as AAP_LICENSE_FILE, and the previous test suite leaked
them into the scripts under test; the allowlist kills that class
permanently, and the HermeticEnvironmentTests class proves it by
poisoning the test process's own environment (and by control runs
showing the poison would change the scripts' behavior if it ever
reached them).
"""

import base64
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock


INSTALLER = Path(__file__).resolve().parents[2]
VCLUSTER = INSTALLER / "scripts" / "vcluster"
COMMON = VCLUSTER / "common.sh"
RUNTIME = VCLUSTER / "vcluster-runtime.sh"
OPENBAO = VCLUSTER / "openbao-namespace.sh"
BOOTSTRAP = VCLUSTER / "bootstrap-vcluster.sh"
OVERLAY = VCLUSTER / "overlay.sh"
RUNNER = VCLUSTER / "vcluster-run.sh"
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
        # Any other named route's host (the overlay resolves custom AAP
        # instances through it).
        case "$out" in
          *'{.spec.host}'*) echo "${name}-${MOCK_RUN_NAME:?}.${CLUSTER_DOMAIN:?}"; exit 0 ;;
        esac
        exit 0 ;;
      service)
        if [[ "$name" == dns-default ]]; then
          printf '%s\n' "${MOCK_DNS_IP:?MOCK_DNS_IP}"
          exit 0
        fi
        exit 0 ;;
      pod|pods)
        # The shared OpenBao pod the openbao-namespace phase execs into.
        echo "${MOCK_OPENBAO_POD:-openbao-0}"
        exit 0 ;;
      secret|secrets)
        if [[ "$resource" == secrets ]]; then
          # The verification scan's name-anchored secret listing: empty
          # output is the empty list.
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
          ${MOCK_RUN_NAME:?}-realm-secrets)
            # The <run>-infra release's realm Job output: the realm
            # mirror's source.
            case "$out" in
              *controller-client-id*) echo "${MOCK_REALM_CONTROLLER_CLIENT_ID_B64:?}" ;;
              *ui-backend-client-id*) echo "${MOCK_REALM_UI_BACKEND_CLIENT_ID_B64:?}" ;;
              *controller-client-secret*) echo "${MOCK_REALM_CONTROLLER_SECRET_B64:?}" ;;
              *ui-backend-client-secret*) echo "${MOCK_REALM_UI_BACKEND_SECRET_B64:?}" ;;
              *aap-secret-reader-client-secret*) echo "${MOCK_REALM_AAP_READER_SECRET_B64:?}" ;;
              *) echo "kubectl stub: unexpected key for $name: $out" >&2; exit 1 ;;
            esac
            exit 0 ;;
          osac-aap-admin-password) echo "${MOCK_AAP_ADMIN_PASSWORD_B64:?}"; exit 0 ;;
          *)
            if [[ "$ns" == osac-kafka ]]; then
              # The Strimzi secrets of the share release's KafkaUsers,
              # materialized on demand: the kafka mirror reads each one's
              # password key.
              case "$out" in
                *'{.data.password}'*) echo "${MOCK_STRIMZI_PASSWORD_B64:?}" ;;
                *) echo "kubectl stub: unexpected output for $name: $out" >&2; exit 1 ;;
              esac
              exit 0
            fi
            echo "kubectl stub: unhandled secret $name in namespace ${ns:-<none>}" >&2
            exit 1 ;;
        esac ;;
      configmap|configmaps)
        case "$name" in
          ca-bundle) echo "stub-ca-bundle-content" ;;
          openshift-service-ca.crt) echo "stub-service-ca-content" ;;
          *) echo "kubectl stub: unhandled configmap $name" >&2; exit 1 ;;
        esac
        exit 0 ;;
      kafkauser)
        # The share release's users, discovered through the run-identity
        # label baked into its KafkaUser templates (the kafka mirror's
        # discovery and the release's ownership boundary).
        [[ -n "$label" ]] || {
          echo "kubectl stub: kafkauser get requires a label selector" >&2
          exit 1
        }
        [[ -f "${MOCK_KAFKAUSER_LIST:?}" ]] && cat "${MOCK_KAFKAUSER_LIST}"
        exit 0 ;;
      kafkausers.kafka.strimzi.io) printf '%s\n' "${MOCK_KAFKA_USERS:-}"; exit 0 ;;
      kafkatopics.kafka.strimzi.io) printf '%s\n' "${MOCK_KAFKA_TOPICS:-}"; exit 0 ;;
      clusterroles|clusterrolebindings) exit 0 ;;
      *) echo "kubectl stub: unhandled resource $resource" >&2; exit 1 ;;
    esac ;;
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
  label|wait) exit 0 ;;
  delete)
    resource="$2"; name="$3"
    case "$resource" in
      namespace|pod) exit 0 ;;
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
    # exec -i POD [--container server] -- sh|bash -s ARG... (the
    # openbao-namespace phase: the piped script runs here, with the bao
    # stub on PATH)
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
    # The aap release's install must be provably non-blocking: park the
    # stub on a gate file the test creates only after `up` returned -- a
    # foregrounded install would hang the script under test into the
    # subprocess timeout. The released marker (written after the gate
    # loop) lets the test wait for the stub's exit, so the sandbox
    # teardown never races the stub's last MOCK_LOG append.
    case "$*" in
      "upgrade --install ${MOCK_RUN_NAME:?}-aap "*)
        if [[ -n "${MOCK_AAP_HELM_WAIT:-}" ]]; then
          while [[ ! -f "${MOCK_AAP_HELM_WAIT}" ]]; do sleep 0.2; done
          printf 'aap helm released\n' >> "$MOCK_LOG"
        fi
        ;;
    esac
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

url=""
write_out=""
output_file=""
while (( $# )); do
  a="$1"; shift
  val=""
  case "$a" in
    -w|-o|--cacert|--connect-timeout|--max-time)
      val="${1:-}"; shift ;;
    -s|-sS|-S|--silent|--show-error) ;;
    *) url="$a" ;;
  esac
  case "$a" in
    -w) write_out="$val" ;;
    -o) output_file="$val" ;;
  esac
done

# Only the realm discovery endpoint is expected here: the down flow's
# verification scan probes it to decide whether the run's realm survived
# the <run>-infra release's pre-delete Job (MOCK_CURL_CODE steers the
# answer; 404 is the clean teardown).
run="${MOCK_RUN_NAME:?MOCK_RUN_NAME}"
keycloak_base="${MOCK_KEYCLOAK_BASE:?MOCK_KEYCLOAK_BASE}"
if [[ "$url" != "${keycloak_base}/realms/$run" ]]; then
  echo "curl stub: unhandled URL ${url}" >&2
  exit 1
fi

status="${MOCK_CURL_CODE:-404}"
if [[ -n "$output_file" ]]; then
  : >"$output_file"
fi
if [[ -n "$write_out" ]]; then
  w="${write_out//%\{http_code\}/$status}"
  printf '%s' "$w"
fi
exit 0
"""

BAO_STUB = r"""
set -uo pipefail
printf 'bao %s\n' "$*" >> "$MOCK_LOG"
case "$1" in
  namespace)
    state="${MOCK_BAO_STATE:?}"
    case "$2" in
      list)
        # Model OpenBao's two listing levels: a plain `namespace list`
        # prints the top-level namespaces (entries without a slash);
        # `namespace list -namespace=X` prints X's CHILDREN. With
        # -format=json the output is a JSON array of quoted names with
        # trailing slashes, exactly what the delete script parses.
        ns=""
        fmt=""
        for a in "${@:3}"; do
          case "$a" in
            -namespace=*) ns="${a#-namespace=}" ;;
            -format=json) fmt=json ;;
          esac
        done
        if [[ -n "$ns" ]]; then
          children="$(grep "^${ns}/" "$state" 2>/dev/null | sed "s|^${ns}/||")"
          if [[ -n "$children" ]]; then
            if [[ "$fmt" == json ]]; then
              # Real OpenBao pretty-prints the array: one quoted name
              # per line, which is exactly the shape the delete
              # script's per-line sed extraction parses.
              echo "["
              while IFS= read -r c; do
                [[ -n "$c" ]] || continue
                echo "  \"${c}/\","
              done <<<"$children"
              echo "]"
            else
              sed 's|$|/|' <<<"$children"
            fi
            exit 0
          fi
          [[ "$fmt" == json ]] && { echo "[]"; exit 0; }
          echo "No namespaces found" >&2
          exit 2
        fi
        if grep -q '^[^/]*$' "$state" 2>/dev/null; then
          grep '^[^/]*$' "$state" | sed 's|$|/|'
          exit 0
        fi
        echo "No namespaces found" >&2
        exit 2
        ;;
      create) echo "$3" >>"$state" ;;
      delete)
        ns=""
        target=""
        for a in "${@:3}"; do
          case "$a" in
            -namespace=*) ns="${a#-namespace=}" ;;
            *) target="$a" ;;
          esac
        done
        tmp="${state}.tmp"
        if [[ -n "$ns" ]]; then
          pattern="${ns}/${target}"
        else
          pattern="${target}"
        fi
        grep -vx "$pattern" "$state" >"$tmp" 2>/dev/null || true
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
# vcluster-runtime's check only proves the tool exists.
printf 'openssl %s\n' "$*" >> "$MOCK_LOG"
exit 0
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
    "openbao-namespace.sh",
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
    STRIMZI_PASSWORD = "strimzi-password-value"
    AAP_ADMIN_PASSWORD = "aap-admin-password-value"
    AAP_VCLUSTER_TOKEN = "aap-vcluster-token-value"
    BAO_ROOT_TOKEN = "bao-root-token-value"
    AAP_TOKEN_SENTINEL = "stub-aap-token-value"
    VCLUSTER_TOKEN_SENTINEL = "SECRET-VCLUSTER-TOKEN"
    # The <run>-infra release's realm Job output, served by the kubectl
    # stub: the client ids are the literals the chart pins, the secrets
    # are sentinels the leak greps hunt.
    REALM_CONTROLLER_CLIENT_ID = "osac-controller"
    REALM_UI_BACKEND_CLIENT_ID = "osac-ui-backend"
    REALM_CONTROLLER_SECRET = "realm-controller-client-secret-value"
    REALM_UI_BACKEND_SECRET = "realm-ui-backend-client-secret-value"
    REALM_AAP_READER_SECRET = "realm-aap-secret-reader-client-secret-value"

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

        # Outer-cluster state the stubs serve: the run's KafkaUsers (the
        # share release's, discovered by the run-identity label) and the
        # shared OpenBao's namespace/auth state.
        self.kafkauser_list = self.directory / "kafkausers.list"
        self.kafkauser_list.write_text("")
        self.bao_state = self.directory / "bao-state"
        self.bao_state.write_text("")
        self.bao_auth_state = self.directory / "bao-auth-state"
        self.bao_auth_state.write_text("")
        self.bao_bootstrap = self.directory / "bao-bootstrap.json"
        self.bao_bootstrap.write_text(json.dumps({"root_token": self.BAO_ROOT_TOKEN}))
        self.bao_ca = self.directory / "bao-ca-bundle.pem"
        self.bao_ca.write_text("-----BEGIN CERTIFICATE-----\nstub bao ca\n")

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
            "MOCK_RELEASES": "",
            "MOCK_RELEASES_JSON": "[]",
            "MOCK_ROUTE_EXISTS": "0",
            "MOCK_ROUTE_CREATE_FAILURE": "0",
            "MOCK_HELM_FAILURE": "0",
            "MOCK_CONNECT_FAILURE": "0",
            "MOCK_VERIFY_FAILURE": "0",
            "MOCK_CURL_CODE": "404",
            "MOCK_HOSTS_NS": "0",
            "MOCK_KAFKA_USERS": "",
            "MOCK_NAMESPACES": "",
            "MOCK_VC_DELETE": "ok",
            "MOCK_PG_DATABASE_EXIST": "0",
            "MOCK_OUTER_CA_B64": b64(self.OUTER_CA),
            "MOCK_STRIMZI_PASSWORD_B64": b64(self.STRIMZI_PASSWORD),
            "MOCK_AAP_ADMIN_PASSWORD_B64": b64(self.AAP_ADMIN_PASSWORD),
            "MOCK_REALM_CONTROLLER_CLIENT_ID_B64": b64(self.REALM_CONTROLLER_CLIENT_ID),
            "MOCK_REALM_UI_BACKEND_CLIENT_ID_B64": b64(self.REALM_UI_BACKEND_CLIENT_ID),
            "MOCK_REALM_CONTROLLER_SECRET_B64": b64(self.REALM_CONTROLLER_SECRET),
            "MOCK_REALM_UI_BACKEND_SECRET_B64": b64(self.REALM_UI_BACKEND_SECRET),
            "MOCK_REALM_AAP_READER_SECRET_B64": b64(self.REALM_AAP_READER_SECRET),
            "MOCK_AAP_ROUTE_HOST": AAP_HOST,
            "MOCK_AAP_GATEWAY_HOST": GATEWAY_HOST,
            "MOCK_OPENBAO_POD": "openbao-0",
            "MOCK_KAFKAUSER_LIST": str(self.kafkauser_list),
            "MOCK_BAO_STATE": str(self.bao_state),
            "MOCK_BAO_AUTH_STATE": str(self.bao_auth_state),
            "MOCK_BAO_BOOTSTRAP": str(self.bao_bootstrap),
            "MOCK_BAO_CA": str(self.bao_ca),
        }

        self.write_command("kubectl", KUBECTL_STUB)
        self.write_command("oc", OC_STUB)
        self.write_command("helm", HELM_STUB)
        self.write_command("curl", CURL_STUB)
        self.write_command("bao", BAO_STUB)
        self.write_command("openssl", OPENSSL_STUB)
        self.write_command("make", MAKE_STUB)
        self.write_command("vcluster", VCLUSTER_STUB)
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

    def commands(self):
        return self.log.read_text().splitlines() if self.log.exists() else []

    def commands_text(self):
        return "\n".join(self.commands())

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
            self.STRIMZI_PASSWORD, self.AAP_ADMIN_PASSWORD,
            self.AAP_VCLUSTER_TOKEN, self.BAO_ROOT_TOKEN,
            self.AAP_TOKEN_SENTINEL, self.VCLUSTER_TOKEN_SENTINEL,
            self.REALM_CONTROLLER_SECRET, self.REALM_UI_BACKEND_SECRET,
            self.REALM_AAP_READER_SECRET,
        ]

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
        # RUN=osac would make the run's realm release DELETE the shared
        # realm before re-importing it; RUN=master aims that DELETE at
        # the Keycloak master realm. All three must be refused by name.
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
        # The privileged SCC grant for the syncer's service account: the
        # AAP CSI driver's node plugin syncs to the host as a privileged,
        # hostPath-mounting, root-running node agent, and OpenShift's
        # admission rejects it without the grant (CI's outer cluster has
        # no SCCs at all). The syncer SA is the chart's vc-<run>.
        self.assertTrue(any(
            c == f"kubectl --kubeconfig {kubeconfig} -n vc-{RUN}"
                 f" create rolebinding {RUN}-privileged"
                 f" --clusterrole=system:openshift:scc:privileged"
                 f" --serviceaccount=vc-{RUN}:vc-{RUN}"
                 " --dry-run=client -o yaml"
            for c in self.commands()),
            "create-cluster must grant the privileged SCC to the syncer SA")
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

    def test_missing_run_name_fails_loudly(self):
        for command in ("create_cluster", "delete_cluster", "create_cluster ''"):
            with self.subTest(command=command):
                self.log.write_text("")
                result = self.run_shell(command)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("No run name given", result.stderr)
                self.assertEqual(self.commands(), [])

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

    # ── secret hygiene ────────────────────────────────────────────────────
    def test_no_secrets_or_tokens_reach_any_log(self):
        result = self.run_shell(f"create_cluster {RUN}")
        self.assert_success(result)
        self.assertIn(self.VCLUSTER_TOKEN_SENTINEL,
                      (self.out_dir / "kubeconfig").read_text())
        self.assert_no_secrets_leaked(result)
        # The minted kubeconfig content never reaches the summary either.
        self.assertNotIn("apiVersion: v1", result.stderr)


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

    def test_delete_waits_for_children_to_vanish_before_the_parent_delete(self):
        # OpenBao schedules child-namespace deletions asynchronously and
        # refuses the parent delete while any child still lists (400
        # "unable to delete namespace containing child namespaces",
        # live-verified on labrun3). The in-pod script must delete the
        # children, keep listing them until the answer is empty, and
        # only then delete the parent.
        self.bao_state.write_text(
            f"{self.run}\n{self.run}/shared\n{self.run}/system\n")
        result = self.run_script(OPENBAO, "delete", self.run)
        self.assert_success(result)
        commands = self.commands()
        child_deletes = [i for i, c in enumerate(commands)
                         if c.startswith(f"bao namespace delete -namespace={self.run} ")]
        self.assertEqual(len(child_deletes), 2,
                         f"both children must be deleted: {commands}")
        parent_deletes = [i for i, c in enumerate(commands)
                          if c == f"bao namespace delete {self.run}"]
        self.assertEqual(len(parent_deletes), 1, commands)
        # A children listing after the child deletes and before the
        # parent delete: the bounded wait that makes the parent delete
        # safe against the asynchronous child deletions.
        child_lists = [i for i, c in enumerate(commands)
                       if c == f"bao namespace list -namespace={self.run} -format=json"]
        self.assertTrue(child_lists, commands)
        self.assertLess(child_deletes[-1], child_lists[-1],
                        "the wait must follow the child deletes")
        self.assertLess(child_lists[-1], parent_deletes[0],
                        "the parent delete must follow the wait")
        self.assertNotIn(self.run, self.bao_state.read_text())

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

    def test_copies_read_the_outer_and_write_the_vcluster(self):
        result = self.run_script(BOOTSTRAP, "create", self.run)
        self.assert_success(result)
        commands = self.commands()
        remote = str(self.remote)
        vc = str(self.vc_kubeconfig)
        # One direction for every staged value, outer -> vcluster: the CA
        # lands in the vcluster's cert-manager namespace (where
        # cert-manager reads ClusterIssuer CA secrets) and the two
        # ConfigMaps in the release namespace.
        self.assertTrue([c for c in commands
                         if c.startswith(f"kubectl --kubeconfig {remote}"
                                         " -n cert-manager get secret default-ca")])
        self.assertTrue([c for c in commands
                         if c.startswith(f"kubectl --kubeconfig {vc}"
                                         " -n cert-manager create secret generic"
                                         " default-ca")])
        for configmap in ("ca-bundle", "openshift-service-ca.crt"):
            self.assertTrue([c for c in commands
                             if f"get configmap {configmap}" in c
                             and f"--kubeconfig {remote}" in c],
                            f"configmap {configmap} must be read from the outer")
            self.assertTrue([c for c in commands
                             if f"create configmap {configmap}" in c
                             and f"--kubeconfig {vc}" in c],
                            f"configmap {configmap} must be written to the vcluster")
        self.assertIn("kubectl created ClusterIssuer default-ca", commands)
        self.assertTrue([c for c in commands
                         if "wait --for=condition=Ready clusterissuer/default-ca"
                         " --timeout=120s" in c])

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

    def test_render_bmaas_and_caas_carry_the_bmf_keys(self):
        # Both b and c suites run the BMF operator in the outer
        # <run>-hosts namespace; only bmaas also enables the cluster
        # fulfillment instance group (continuing the single top-level aap
        # key).
        for suite in ("bmaas", "caas"):
            with self.subTest(suite=suite):
                result = self.run_script(OVERLAY, "render", self.run,
                                         env={"SUITE": suite,
                                              "AAP_CONTROLLER_URL": AAP_URL})
                self.assert_success(result)
                values = self.read_overlay()
                self.assertEqual(values["bmf"], {
                    "metal3": {"enabled": "true",
                               "namespace": f"{self.run}-hosts"},
                    "env": {"aapUrl": f"{GATEWAY_URL}/api/controller",
                            "aapTemplatePrefix": self.run},
                })
                self.assertEqual(values["aap"]["controllerUrl"], AAP_URL)
                if suite == "bmaas":
                    self.assertEqual(
                        values["aap"]["instanceGroups"],
                        {"clusterFulfillment": {"enabled": "true"}})
                else:
                    self.assertNotIn("instanceGroups", values["aap"])

    def test_render_rejects_unknown_suites(self):
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"SUITE": "bogus"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("SUITE must be vmaas, bmaas or caas", result.stderr)

    def test_prints_the_install_command_shape(self):
        # The runbook essentials only: the target and the one value a
        # vcluster cannot report itself. The suite layering and the
        # optional passthroughs are pinned by the two tests below.
        result = self.run_script(OVERLAY, "render", self.run,
                                 env={"AAP_CONTROLLER_URL": AAP_URL})
        self.assert_success(result)
        command = next(line for line in result.stderr.splitlines()
                       if line.startswith("make -C "))
        self.assertIn(
            f"make -C {INSTALLER} install-osac PLATFORM=openshift"
            " PROFILE=vcluster-ci NS=osac", command)
        # A vcluster cannot report clusterversion; the command carries the
        # outer cluster's version for the input-validation gate.
        self.assertIn("CLUSTER_OCP_VERSION=4.22", command)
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


# ── vcluster-run.sh ─────────────────────────────────────────────────────────
class VclusterRunTests(VclusterScriptsTest):

    # The share release's KafkaUsers: the kafka mirror discovers them by
    # the run-identity label, so the harness seeds the listing like the
    # share release's install would leave it.
    KAFKA_USER_SUFFIXES = ("fulfillment-service", "osac-metering",
                           "osac-metering-echo-adapter")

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
        self.kafkauser_list.write_text("".join(
            f"kafkauser.kafka.strimzi.io/{self.run}-{suffix}\n"
            for suffix in self.KAFKA_USER_SUFFIXES))

    def test_up_runs_phases_in_order(self):
        result = self.run_script(self.scripts / "vcluster-run.sh", "up", self.run)
        self.assert_success(result)
        vc = str(self.vc_kubeconfig)
        remote = str(self.remote)
        commands = self.commands()
        self.assert_in_order(
            "sibling vcluster-runtime.sh check",
            f"sibling vcluster-runtime.sh create-cluster {self.run}",
            # The realm release (<run>-infra) and its secret mirror.
            f"helm upgrade --install {self.run}-infra charts/osac-infra"
            f" -n keycloak --kubeconfig {remote}"
            f" -f values/vcluster-ci/inframode.yaml"
            f" --set-string runRealmClusterDomain={self.domain}",
            # The bootstrap creates the vcluster's osac namespace, which
            # the mirrors write into.
            f"make -C {self.sandbox} cert-manager",
            f"kubectl --kubeconfig {vc} -n osac create secret generic"
            " aap-vcluster-token",
            f"kubectl --kubeconfig {vc} -n osac create secret generic"
            f" {self.run}-fulfillment-controller-credentials",
            # The unprefixed twin: the AAP CSI-driver install role looks
            # for fulfillment-controller-credentials by its standalone
            # name (osac-infra's create-controller-credentials hook
            # provisions it there); the vcluster flow must stage the
            # same name inside the vcluster or the storage dispatch
            # dies at "Secret ... not found" and tenant onboarding
            # never reaches ClusterStorageReady (live-verified).
            f"kubectl --kubeconfig {vc} -n osac create secret generic"
            " fulfillment-controller-credentials",
            # The share release (<run>-share) and its secret mirror.
            f"helm upgrade --install {self.run}-share charts/osac"
            f" -n osac-kafka --kubeconfig {remote}",
            f"kubectl --kubeconfig {vc} -n osac create secret generic"
            f" {self.run}-fulfillment-service-kafka",
            f"sibling openbao-namespace.sh create {self.run}",
        )
        # The aap release (<run>-aap) launches AFTER the mirrors that
        # stage its inputs and BEFORE the share release. The phase order
        # is pinned through the synchronous phase markers: the
        # backgrounded command's own log line lands whenever its stub
        # gets scheduled, racing the phases after it (by design), so it
        # cannot join the assert_in_order chain above. Its position
        # AFTER the secret-reader mirror is deterministic, though: the
        # mirror's stub call returns before the phase forks the
        # background subshell.
        stderr_lines = result.stderr.splitlines()

        def stderr_position(needle: str) -> int:
            return next(i for i, line in enumerate(stderr_lines) if needle in line)

        self.assertLess(
            stderr_position("phase 'realm-secrets' (done)"),
            stderr_position("phase 'install-aap' (start)"),
            "install-aap must follow the realm-secrets mirror that stages its inputs")
        self.assertLess(
            stderr_position("phase 'install-aap' (done)"),
            stderr_position("phase 'install-share' (start)"),
            "install-aap must return before install-share: the bootstrap overlaps it in the background")
        command_lines = self.commands()
        mirror_line = next(i for i, c in enumerate(command_lines)
                           if "create secret generic aap-fulfillment-secret-reader" in c)
        aap_line = next(i for i, c in enumerate(command_lines)
                        if c.startswith(f"helm upgrade --install {self.run}-aap"))
        self.assertLess(mirror_line, aap_line)
        # The imperative phases are gone: the releases own the realm, the
        # Kafka share and the routes now.
        for dead in ("keycloak-realm.sh", "kafka-users.sh",
                     "publish-routes.sh", "aap-organization.sh"):
            self.assertFalse(any(dead in c for c in commands), dead)
            self.assertFalse(dead in result.stderr, dead)

        # The infra release: the layering values/vcluster-ci/inframode.yaml
        # documents, against the shared Keycloak's namespace, through the
        # outer kubeconfig (never the run's).
        infra = next(c for c in commands
                     if c.startswith(f"helm upgrade --install {self.run}-infra"))
        for fragment in (
                f"-n keycloak",
                f"--kubeconfig {remote}",
                "-f values/vcluster-ci/inframode.yaml",
                f"--set-string runRealmClusterDomain={self.domain}",
        ):
            self.assertIn(fragment, infra)

        # The AAP release: the command values/vcluster-ci/aap.yaml
        # documents (render_aap() in test-vcluster-render.py pins its
        # manifest), installed into the vcluster's release namespace
        # through the run's kubeconfig -- its bootstrap reads the Secrets
        # the bootstrap and realm-secrets phases staged there.
        aap = next(c for c in commands
                   if c.startswith(f"helm upgrade --install {self.run}-aap"))
        for fragment in (
                "-n osac",
                f"--kubeconfig {vc}",
                "-f values/vmaas-ci/instance.yaml",
                "-f values/vcluster-ci/instance.yaml",
                f"-f {self.out_dir}/instance-values.yaml",
                "-f values/vcluster-ci/aap.yaml",
                f"--set-string global.clusterDomain={self.domain}",
                f"--set aap.aap.instance.name=osac-aap",
                "--wait --wait-for-jobs --timeout 20m",
        ):
            self.assertIn(fragment, aap)
        self.assertNotIn(remote, aap)
        # The backgrounded install's output lands in the run directory,
        # not on the script's own stderr.
        self.assertTrue((self.out_dir / "aap-install.log").is_file(),
                        "the aap release's output must be redirected into the run directory")
        self.assertIn(f"{self.run}-aap release is configuring the shared AAP in the background",
                      result.stderr)

        # The share release: the command values/vcluster-ci/share.yaml
        # documents (render_share() in test-vcluster-render.py pins its
        # manifest).
        share = next(c for c in commands
                     if c.startswith(f"helm upgrade --install {self.run}-share"))
        for fragment in (
                "-n osac-kafka",
                f"--kubeconfig {remote}",
                "-f values/vcluster-ci/instance.yaml",
                f"-f {self.out_dir}/instance-values.yaml",
                "-f values/vcluster-ci/share.yaml",
                f"--set-string global.clusterDomain={self.domain}",
                f"--set service.externalHostname=fulfillment-api-{self.run}.{self.domain}",
                f"--set service.internalHostname=fulfillment-internal-api-{self.run}.{self.domain}",
                f"--set ui.externalHostname=osac-ui-{self.run}.{self.domain}",
                f"--set-string service.remoteRoutes.namespace=vc-{self.run}",
        ):
            self.assertIn(fragment, share)
        # Label hygiene: the OUTER releases (infra, share) run through the
        # remote kubeconfig and never the run's -- an ambient KUBECONFIG
        # pointing at the run's vcluster would silently target the wrong
        # cluster. The aap release is the deliberate exception: it is
        # in-vcluster, so it runs through the run's kubeconfig and never
        # the outer one.
        for c in commands:
            if c.startswith("helm "):
                self.assertIn("--kubeconfig ", c)
                if f"upgrade --install {self.run}-aap " in c:
                    self.assertIn(f"--kubeconfig {vc}", c)
                    self.assertNotIn(remote, c)
                else:
                    self.assertIn(f"--kubeconfig {remote}", c)
                    self.assertNotIn(vc, c)

        # The realm mirror: the three secrets keycloak-realm.sh used to
        # write, names and keys verbatim (aap-fulfillment-secret-reader
        # unprefixed on purpose: the AAP bootstrap Job reads the literal
        # name).
        controller = next(c for c in commands
                          if "create secret generic"
                          f" {self.run}-fulfillment-controller-credentials" in c)
        self.assertIn(str(self.vc_kubeconfig), controller)
        for key in ("client-id=", "client-secret="):
            self.assertIn(f"--from-file={key}", controller)
        ui_backend = next(c for c in commands
                          if "create secret generic"
                          f" {self.run}-osac-ui-backend-credentials" in c)
        self.assertIn(str(self.vc_kubeconfig), ui_backend)
        for key in ("client-id=", "client-secret="):
            self.assertIn(f"--from-file={key}", ui_backend)
        reader = next(c for c in commands
                      if "create secret generic aap-fulfillment-secret-reader" in c)
        self.assertIn(str(self.vc_kubeconfig), reader)
        self.assertIn("--from-file=client-secret=", reader)
        self.assertNotIn("client-id=", reader)

        # The kafka mirror: the chart's service.kafka.connection shape for
        # the fulfillment user, verbatim copies for the metering users.
        connection = next(c for c in commands
                          if "create secret generic"
                          f" {self.run}-fulfillment-service-kafka" in c)
        self.assertIn(str(self.vc_kubeconfig), connection)
        for key in ("brokers=", "user=", "password="):
            self.assertIn(f"--from-file={key}", connection)
        for suffix in ("osac-metering", "osac-metering-echo-adapter"):
            copies = [c for c in commands
                      if "create secret generic" in c
                      and f"{self.run}-{suffix}" in c]
            self.assertTrue(copies, f"secret {self.run}-{suffix} must be copied")
            self.assertIn(str(self.vc_kubeconfig), copies[0])
            self.assertIn("-n osac-kafka", copies[0])
        self.assert_no_secrets_leaked(result)

        self.assertIn("up complete", result.stderr)
        self.assertIn(
            f"make -C {self.sandbox} install-osac PLATFORM=openshift"
            " PROFILE=vcluster-ci NS=osac", result.stderr)
        # The printed follow-up repeats the share release's own command
        # (one source: the same helm invocation the phase ran).
        self.assertIn("re-run the same", result.stderr)
        self.assertIn(
            f"cd {self.sandbox} && helm upgrade --install {self.run}-share"
            " charts/osac", result.stderr)

    def test_up_aborts_naming_the_failing_phase(self):
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "up", self.run,
            env={"MOCK_HELM_FAILURE": "1"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("phase 'install-infra' FAILED", result.stderr)
        self.assertIn(f"vcluster-run.sh down {self.run}", result.stderr)
        commands = self.commands()
        self.assertTrue(any(
            c.startswith(f"helm upgrade --install {self.run}-infra")
            for c in commands))
        # Nothing after the failed phase ran: no bootstrap, no share
        # release, no mirrors.
        self.assertFalse(any("cert-manager" in c for c in commands))
        self.assertFalse(any(
            c.startswith(f"helm upgrade --install {self.run}-share")
            for c in commands))
        self.assertFalse(any("create secret generic" in c for c in commands))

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
        self.assertFalse(any(
            c.startswith(f"helm upgrade --install {self.run}-infra")
            for c in commands))

    def test_up_aborts_when_the_bootstrap_cannot_mint_the_token(self):
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "up", self.run,
            env={"MOCK_CREATE_TOKEN": ""})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("phase 'bootstrap' FAILED", result.stderr)
        self.assertFalse(any(
            c.startswith(f"helm upgrade --install {self.run}-share")
            for c in self.commands()))

    def _release_parked_aap_helm(self, gate: Path) -> None:
        """Create the gate and wait for the parked aap helm stub to exit.

        The stub's poll loop keeps invoking the sleep stub (which appends
        to MOCK_LOG), so the sandbox teardown must not race it: wait for
        the stub's released marker before returning.
        """
        gate.write_text("release\n")
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            if any(c == "aap helm released" for c in self.commands()):
                return
            time.sleep(0.05)
        self.fail("the parked aap helm stub did not exit within 10s of the gate's creation")

    def test_up_does_not_wait_for_the_backgrounded_aap_release(self):
        # The aap release's helm command must not block the up flow: helm
        # waits for post-install hooks regardless of --wait, and this
        # release's hooks ARE the work (the config-as-code bootstrap). The
        # stub parks the aap upgrade on a gate file this test releases
        # only AFTER `up` returned -- a foregrounded install would hang
        # the script under test into the subprocess timeout.
        gate = self.directory / "aap-helm-gate"
        self.addCleanup(self._release_parked_aap_helm, gate)
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "up", self.run,
            env={"MOCK_AAP_HELM_WAIT": str(gate)}, timeout=60)
        self.assert_success(result)
        # The phases after install-aap all ran although the aap upgrade
        # never exited.
        commands = self.commands()
        self.assertTrue(any(
            c.startswith(f"helm upgrade --install {self.run}-aap")
            for c in commands))
        self.assertTrue(any(
            c.startswith(f"helm upgrade --install {self.run}-share")
            for c in commands))
        self.assertTrue(any(
            c.startswith(f"sibling openbao-namespace.sh create {self.run}")
            for c in commands))
        self.assertIn("up complete", result.stderr)

    def test_up_aap_release_layers_the_suite_profile_and_extra_values(self):
        # The aap release must render the AAP subchart exactly as the
        # in-vcluster install did: the suite profile, the run layer, the
        # suite's run delta and the run's extra values (the pinned
        # bootstrap image) all ride the same layering, with the aap mode
        # file LAST so its component switches win over anything above it.
        extra = self.directory / "extra-values.yaml"
        extra.write_text("aap:\n  bootstrap:\n    image: quay.io/example/osac-aap:pr1234\n")
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "up", self.run,
            env={"SUITE": "bmaas", "AAP_CONTROLLER_URL": AAP_URL,
                 "VCLUSTER_EXTRA_VALUES": str(extra)})
        self.assert_success(result)
        aap = next(c for c in self.commands()
                   if c.startswith(f"helm upgrade --install {self.run}-aap"))
        # The layering order mirrors the install command's: the suite
        # profile, the run layer, the suite's run delta, the per-run
        # overlay, the extra values, and the aap mode file LAST (its
        # component switches must win over every layered profile).
        ordered = [
            "-f values/bmaas-ci/instance.yaml",
            "-f values/vcluster-ci/instance.yaml",
            "-f values/vcluster-ci/bmaas.yaml",
            f"-f {self.out_dir}/instance-values.yaml",
            f"-f {self.out_dir}/extra-values.yaml",
            "-f values/vcluster-ci/aap.yaml",
        ]
        positions = [aap.index(fragment) for fragment in ordered]
        self.assertEqual(positions, sorted(positions),
                         f"the aap release's --values must layer in install order: {aap}")
        # The mode file is the last --values: nothing may follow it but
        # the --set flags.
        self.assertEqual(aap[aap.rfind("-f "):].split()[1],
                         "values/vcluster-ci/aap.yaml")
        # The aap release owns the config-as-code Secret, so IT must
        # carry the remote-cluster kubeconfig wiring install-osac passes
        # to the osac release: without it the AAP instance groups run
        # in-vcluster, VM provisioning targets the vcluster, and every
        # DataVolume discovery fails (the pod spec template renders the
        # mount only when the secret name is set). The secret itself is
        # staged later by install-osac; only the NAME rides here.
        for flag in (
            "--set-string aap.configAsCode.remoteClusterKubeconfigSecretName=osac-remote-kubeconfig",
            "--set-string aap.configAsCode.remoteClusterKubeconfigSecretKey=kubeconfig",
        ):
            self.assertIn(flag, aap,
                          "the aap release must wire the remote-cluster "
                          f"kubeconfig secret into config-as-code: {aap}")

    def test_down_tears_down_in_load_bearing_order(self):
        self.out_dir.mkdir(exist_ok=True)
        (self.out_dir / "kubeconfig").write_text("vcluster\n")
        result = self.run_script(self.scripts / "vcluster-run.sh", "down", self.run)
        self.assert_success(result)
        vc = str(self.vc_kubeconfig)
        remote = str(self.remote)
        self.assert_in_order(
            # The osac release first: its db-drop post-delete hook needs
            # the vcluster alive.
            f"make -C {self.sandbox} uninstall-osac PLATFORM=openshift"
            " PROFILE=vcluster-ci NS=osac",
            f"make KUBECONFIG={vc}",
            # Then the aap release: its pre-delete deprovision hook reads
            # the vcluster's Secrets, so it too needs the vcluster alive.
            f"helm uninstall {self.run}-aap -n osac"
            f" --kubeconfig {vc} --ignore-not-found --wait"
            f" --timeout 35m",
            # Then the share release (the run's KafkaUsers, KafkaTopics
            # and Routes) and the infra release (its pre-delete Job
            # deletes the realm).
            f"helm uninstall {self.run}-share -n osac-kafka"
            f" --kubeconfig {remote} --ignore-not-found --wait"
            f" --timeout 10m",
            f"helm uninstall {self.run}-infra -n keycloak"
            f" --kubeconfig {remote} --ignore-not-found --timeout 15m",
            f"sibling openbao-namespace.sh delete {self.run}",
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
        self.assertIn(
            f"make -C {self.sandbox} uninstall-osac PLATFORM=openshift"
            " PROFILE=vcluster-ci NS=osac", commands)
        self.assertIn(f"make KUBECONFIG={vc}", commands)
        self.assertIn("phase 'uninstall-osac' (done)", result.stderr)
        # Before the bootstrap deletes and the vcluster's deletion.
        uninstall = commands.index(
            f"make -C {self.sandbox} uninstall-osac PLATFORM=openshift"
            " PROFILE=vcluster-ci NS=osac")
        bootstrap = next(i for i, c in enumerate(commands)
                         if c.startswith(f"kubectl --kubeconfig {vc}"
                                         " delete clusterrolebinding"))
        delete_cluster = next(i for i, c in enumerate(commands)
                              if f"sibling vcluster-runtime.sh delete-cluster"
                              in c)
        self.assertLess(uninstall, bootstrap)
        self.assertLess(uninstall, delete_cluster)

    def test_down_uninstalls_the_share_and_infra_releases_through_the_remote_kubeconfig(self):
        # Label hygiene: the share and infra releases live on the OUTER
        # cluster, so their uninstalls must go through REMOTE_KUBECONFIG --
        # an uninstall through any other kubeconfig would silently no-op
        # the teardown, and the verification scan below is the only thing
        # that would catch it. The aap release is the deliberate
        # exception: it lives in the vcluster, so its uninstall must go
        # through the run's kubeconfig instead.
        self.out_dir.mkdir(exist_ok=True)
        (self.out_dir / "kubeconfig").write_text("vcluster\n")
        result = self.run_script(self.scripts / "vcluster-run.sh", "down", self.run)
        self.assert_success(result)
        remote = str(self.remote)
        vc = str(self.vc_kubeconfig)
        share = next(c for c in self.commands()
                     if c.startswith(f"helm uninstall {self.run}-share"))
        self.assertIn("-n osac-kafka", share)
        self.assertIn(f"--kubeconfig {remote}", share)
        self.assertIn("--ignore-not-found", share)
        # --wait is load-bearing: without it helm returns once the delete
        # requests are issued (its --timeout covers only hooks), and a
        # Strimzi finalizer wedged on a KafkaTopic would leak the topic.
        self.assertIn("--wait", share)
        infra = next(c for c in self.commands()
                     if c.startswith(f"helm uninstall {self.run}-infra"))
        self.assertIn("-n keycloak", infra)
        self.assertIn(f"--kubeconfig {remote}", infra)
        self.assertIn("--ignore-not-found", infra)
        # The aap release's uninstall: the vcluster's release namespace,
        # through the run's kubeconfig, --ignore-not-found like the
        # others (a run whose up failed before the aap install still
        # tears down), and a timeout above the deprovision hook's own
        # 1800s deadline (helm waits for hooks regardless of --wait).
        aap = next(c for c in self.commands()
                   if c.startswith(f"helm uninstall {self.run}-aap"))
        for fragment in (
                "-n osac",
                f"--kubeconfig {vc}",
                "--ignore-not-found",
                "--wait",
                "--timeout 35m",
        ):
            self.assertIn(fragment, aap)
        self.assertNotIn(remote, aap)
        # No helm command ever runs without naming its kubeconfig, the
        # outer releases never through the run's, and the aap release
        # never through the outer one.
        for c in self.commands():
            if c.startswith("helm "):
                self.assertIn("--kubeconfig ", c)
                if f"uninstall {self.run}-aap " in c:
                    self.assertNotIn(remote, c)
                else:
                    self.assertNotIn(vc, c)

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

    def test_down_verification_scan_gates_on_label_scoped_topics(self):
        # The event topics are named <run>.events.<tenant> -- dots, which
        # the name-anchored pattern cannot match -- so the scan lists them
        # by the run-identity label instead. A wedged Strimzi finalizer
        # that survives the share release's --wait uninstall must fail
        # the teardown loudly, not leak the stream to the next run.
        self.out_dir.mkdir(exist_ok=True)
        result = self.run_script(
            self.scripts / "vcluster-run.sh", "down", self.run,
            env={"MOCK_KAFKA_TOPICS":
                 f"kafkatopic.kafka.strimzi.io/{self.run}.events.osac\n"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(f"KafkaTopic kafkatopic.kafka.strimzi.io/{self.run}.events.osac",
                      result.stderr)
        self.assertIn("left objects behind", result.stderr)
        commands = self.commands()
        remote = str(self.remote)
        self.assertTrue(
            any(f"--kubeconfig {remote} -n osac-kafka get kafkatopics" in c
                or f"-n osac-kafka get kafkatopics" in c for c in commands),
            self.commands_text())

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
        # The clean message is qualified by the release report: the AAP
        # and PostgreSQL footprints were removed by the osac release's
        # own hooks, the Kafka share by the share release's uninstall,
        # the realm by the infra release's pre-delete Job. The scan
        # covers the rest.
        self.assertIn(
            "The AAP, Kafka, realm and PostgreSQL footprints were removed",
            result.stderr)
        # The PostgreSQL databases are NOT survivors: db-init's
        # idempotent create turned survivors into silent stale-state
        # inheritance, so the db-drop post-delete hook now drops them
        # (fired by the uninstall-osac phase).
        self.assertNotIn("PostgreSQL databases", result.stderr)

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
