#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/demo-env.sh"
DEMO_DIR="${OSAC_MAAS_DEMO_DIR:-${TMPDIR:-/tmp}/osac-6488-maas-demo}"
DEMO_DIR="$(realpath -ms -- "$DEMO_DIR")"
ENV_FILE="${DEMO_DIR}/demo.env"
DEMO_MARKER="${DEMO_DIR}/.osac-maas-demo"

case "${1:-help}" in
  status) maas_demo_lock -s ;;
  add-hub|manual-add-spoke|add-managedcluster|update-managedcluster) maas_demo_lock -x ;;
esac
maas_demo_load_env "$DEMO_DIR" "$ENV_FILE" "$DEMO_MARKER" || exit 1

OSAC_SOURCE_HUB="hub"
MAAS_HUB_NAME="maas-demo-hub"
MAAS_SECRET_NAME="maas-demo-kubeconfig"
FIRST_MANAGED_CLUSTER="demo-inference-one"
SECOND_MANAGED_CLUSTER="demo-inference-two"
MANUAL_MANAGED_CLUSTER="demo-manual-spoke"

osac() {
  "$OSAC_CLI_PATH" --config "$OSAC_CONFIG" "$@"
}

show_run() {
  printf '$ ' >&2
  printf '%q ' "$@" >&2
  printf '\n' >&2
  "$@" || return
  printf '\n'
}

show_command() {
  printf '$ %s\n\n' "$1" >&2
}

require_demo_env() {
  [[ -f "$ENV_FILE" ]] || { echo "Error: run run-kind.sh --setup-only first" >&2; return 1; }
  : "${OSAC_CLI_PATH:?Run run-kind.sh --setup-only first}"
  : "${OSAC_CONFIG:?Run run-kind.sh --setup-only first}"
  : "${KUBECONFIG:?Run run-kind.sh --setup-only first}"
  : "${MAAS_HOST_KUBECONFIG:?Run run-kind.sh --setup-only first}"
  : "${MAAS_OPERATOR_KUBECONFIG:?Run run-kind.sh --setup-only first}"
  : "${OSAC_FULFILLMENT_PRIVATE_ADDRESS:?Run run-kind.sh --setup-only first}"
  : "${OSAC_NAMESPACE:?Run run-kind.sh --setup-only first}"
  command -v jq >/dev/null 2>&1 || { echo "Error: jq is required" >&2; return 1; }

  # The demo uses the private API with a short-lived token from the local
  # cluster's admin service account. Keep the token script in the CLI config
  # so each CLI invocation can refresh it as needed.
  if [[ ! -s "${OSAC_CONFIG}/config.json" ]]; then
    local token_script
    printf -v token_script 'kubectl --kubeconfig %q create token admin -n %q --duration=4h' \
      "$KUBECONFIG" "$OSAC_NAMESPACE"
    show_run osac login \
      --address "$OSAC_FULFILLMENT_PRIVATE_ADDRESS" --insecure \
      --token-script "$token_script" --private
  fi
}

workloadcluster_id() {
  osac get workloadclusters --output json |
    jq -r --arg name "$1" '
      def resources: if type == "array" then . elif has("items") then (.items // []) else [.] end;
      [resources[]? | select(
        .metadata.name == $name or .spec.maas_spoke_config.managed_cluster_name == $name
      )][0].id // empty
    '
}

wait_for_registration() {
  local name="$1" expected_status="$2" managed_cluster="${3:-}" expected_role="${4:-}" expected_reason="${5:-}"
  show_command "osac get workloadclusters --output json  # waiting for $name availability=$expected_status reason=$expected_reason"
  for _ in $(seq 1 60); do
    if osac get workloadclusters --output json 2>/dev/null |
      jq -e --arg name "$name" --arg status "$expected_status" \
        --arg managed_cluster "$managed_cluster" --arg role "$expected_role" --arg reason "$expected_reason" '
        def resources: if type == "array" then . elif has("items") then (.items // []) else [.] end;
        any(resources[]?;
          (.metadata.name == $name or .spec.maas_spoke_config.managed_cluster_name == $name) and
          ($managed_cluster == "" or
            .spec.maas_spoke_config.managed_cluster_name == $managed_cluster or
            (.spec.maas_spoke_config.managed_cluster_name == null and .metadata.name == $managed_cluster)) and
          ($role == "" or .spec.maas_spoke_config.role == ({inference:"AI_GRID_ROLE_INFERENCE", ingress:"AI_GRID_ROLE_INGRESS", combined:"AI_GRID_ROLE_COMBINED"}[$role] // $role)) and
          any(.status.conditions[]?; .type == "Available" and .status == $status and ($reason == "" or .reason == $reason)))
      ' >/dev/null; then
      return 0
    fi
    sleep 3
  done
  echo "Timed out waiting for WorkloadCluster '$name' availability=$expected_status" >&2
  return 1
}

# Include the checked resourceVersion so a replacement cannot receive this patch.
patch_demo_managedcluster() {
  local name="$1" patch="$2" uid="" object version current_uid versioned_patch result
  shift 2
  for _ in 1 2 3; do
    object="$(kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" get managedcluster "$name" -o json)"
    current_uid="$(jq -er 'select(.metadata.labels["osac.openshift.io/maas-demo"] == "true") | .metadata.uid' <<<"$object")" || {
      echo "Could not verify demo ownership of ManagedCluster '$name'." >&2
      return 1
    }
    if [[ -n "$uid" && "$uid" != "$current_uid" ]]; then
      echo "ManagedCluster '$name' was replaced during the demo." >&2
      return 1
    fi
    uid="$current_uid"
    version="$(jq -er '.metadata.resourceVersion' <<<"$object")"
    versioned_patch="$(jq -c --arg version "$version" '.metadata.resourceVersion = $version' <<<"$patch")"
    if result="$(show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" patch managedcluster "$name" \
      --type=merge --patch "$versioned_patch" "$@" 2>&1)"; then
      printf '%s\n\n' "$result"
      return 0
    fi
    printf '%s\n' "$result" >&2
    [[ "$result" == *"(Conflict)"* ]] || return 1
  done
  return 1
}

set_demo_availability() {
  local name="$1" available="$2" reason="$3" message="$4" patch
  patch="$(jq -nc --arg id "demo-$name" --arg available "$available" --arg reason "$reason" --arg message "$message" '
    {status: {
      clusterClaims: [{name: "id.k8s.io", value: $id}],
      conditions: [
        {type: "HubAcceptedManagedCluster", status: "True", reason: "HubClusterAdminAccepted", message: "Accepted by hub cluster admin."},
        {type: "ManagedClusterConditionAvailable", status: $available, reason: $reason, message: $message}
      ]
    }}')"
  patch_demo_managedcluster "$name" "$patch" --subresource=status
}

create_managedcluster() {
  local name="$1" role="${2:-}" existing
  existing="$(kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" get managedcluster "$name" --ignore-not-found -o name)"
  if [[ -z "$existing" ]]; then
    jq -n --arg name "$name" --arg role "$role" '{
      apiVersion: "cluster.open-cluster-management.io/v1",
      kind: "ManagedCluster",
      metadata: {name: $name, labels: {"osac.openshift.io/maas-demo": "true"}},
      spec: {hubAcceptsClient: true}
    } | if $role != "" then .metadata.labels += {"ai-grid/enabled": "true", "ai-grid/role": $role} else . end' |
      show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" create -f -
  fi
  set_demo_availability "$name" True Joined "ManagedCluster is available."
}

wait_for_projected_workloadcluster() {
  local name="$1" id=""
  show_command "osac get workloadclusters --output json  # resolve the Fulfillment ID for $name"
  show_command "kubectl --kubeconfig \$KUBECONFIG -n $OSAC_NAMESPACE get workloadcluster <Fulfillment-ID>  # waiting for projection"
  printf 'Waiting for the projected WorkloadCluster CR' >&2
  for attempt in $(seq 1 60); do
    if id="$(workloadcluster_id "$name")" && [[ -n "$id" ]] && kubectl --request-timeout=5s --kubeconfig "$KUBECONFIG" -n "$OSAC_NAMESPACE" \
      get workloadcluster "$id" >/dev/null 2>&1; then
      printf ' done\n\n' >&2
      return 0
    fi
    if ((attempt % 5 == 0)); then
      printf '.' >&2
    fi
    sleep 2
  done
  printf '\n' >&2
  echo "Timed out waiting for projected WorkloadCluster CR '$name'" >&2
  return 1
}

show_projected_workloadcluster() {
  local name="$1" id
  show_command "osac get workloadclusters --output json  # resolve the Fulfillment ID for $name"
  id="$(workloadcluster_id "$name")"
  if [[ -z "$id" ]]; then
    echo "WorkloadCluster '$name' was not found in Fulfillment" >&2
    return 1
  fi
  echo "The projected CR is named by its Fulfillment ID: $id"
  show_run kubectl --kubeconfig "$KUBECONFIG" -n "$OSAC_NAMESPACE" \
    get workloadcluster "$id" -o yaml
}

require_default_source_hub() {
  show_command "osac get hub $OSAC_SOURCE_HUB --output json  # use the default OSAC Hub"
  local hub
  hub="$(osac get hub "$OSAC_SOURCE_HUB" --output json | jq -r 'if type == "array" then .[0].id // empty else .id // empty end')"
  if [[ -z "$hub" ]]; then
    echo "Default OSAC Hub '$OSAC_SOURCE_HUB' is missing; run run-kind.sh --setup-only first." >&2
    return 1
  fi
}

ensure_maas_secret() {
  show_command "osac get secret $MAAS_SECRET_NAME --output json  # check whether the demo kubeconfig Secret exists"
  local secret
  secret="$(osac get secret "$MAAS_SECRET_NAME" --output json)"
  if jq -e 'if type == "array" then length > 0 else has("id") end' <<<"$secret" >/dev/null; then
    if ! jq -er '(if type == "array" then .[0] else . end).data.kubeconfig' <<<"$secret" |
      base64 --decode | cmp -s -- "$MAAS_OPERATOR_KUBECONFIG" -; then
      echo "The demo Secret differs from $MAAS_OPERATOR_KUBECONFIG." >&2
      printf 'Run %q --config %q edit secret %q -o json and set data.kubeconfig to the base64-encoded contents of that file.\n' \
        "$OSAC_CLI_PATH" "$OSAC_CONFIG" "$MAAS_SECRET_NAME" >&2
      return 1
    fi
    echo "Using existing secret '$MAAS_SECRET_NAME'."
    return
  fi
  show_run osac create secret \
    --name "$MAAS_SECRET_NAME" --type kubeconfig --from-file="kubeconfig=${MAAS_OPERATOR_KUBECONFIG}"
}

add_hub() {
  require_demo_env
  require_default_source_hub
  show_run kubectl --kubeconfig "$KUBECONFIG" get crd workloadclusters.osac.openshift.io

  show_command "osac get workloadclusters --output json  # check for existing MaaS Hub registration"

  local hub_id
  hub_id="$(workloadcluster_id "$MAAS_HUB_NAME")"

  echo "Creating a ManagedCluster that already exists before the MaaS Hub is imported."
  create_managedcluster "$FIRST_MANAGED_CLUSTER" inference

  echo "Registering the existing ACM Hub as a WorkloadCluster in Fulfillment."
  ensure_maas_secret
  if [[ -z "$hub_id" ]]; then
    show_run osac create workloadcluster \
      --name "$MAAS_HUB_NAME" --source-hub "$OSAC_SOURCE_HUB" --types maas-hub \
      --secret "$MAAS_SECRET_NAME" --namespace ai-grid
  else
    echo "MaaS Hub '$MAAS_HUB_NAME' is already registered; waiting for its projection and observation."
  fi

  wait_for_projected_workloadcluster "$MAAS_HUB_NAME"
  show_projected_workloadcluster "$MAAS_HUB_NAME"
  wait_for_registration "$MAAS_HUB_NAME" True
  wait_for_registration "$FIRST_MANAGED_CLUSTER" True "$FIRST_MANAGED_CLUSTER" inference
  echo "Hub observation and initial spoke discovery have reported back to Fulfillment."
  show_run osac get workloadclusters
}

show_status() {
  require_demo_env
  show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" get managedclusters --show-labels
  show_run osac get workloadclusters
  show_run kubectl --kubeconfig "$KUBECONFIG" -n "$OSAC_NAMESPACE" get workloadclusters
}

manual_add_spoke() {
  require_demo_env
  show_command "osac get workloadclusters --output json  # confirm the MaaS Hub exists"
  local registration_id
  registration_id="$(workloadcluster_id "$MAAS_HUB_NAME")"
  if [[ -z "$registration_id" ]]; then
    echo "Run 'add-hub' before registering a manual spoke." >&2
    return 1
  fi
  show_command "osac get workloadclusters --output json  # check for existing manual spoke"
  local spoke_id
  spoke_id="$(workloadcluster_id "$MANUAL_MANAGED_CLUSTER")"
  if [[ -z "$spoke_id" ]]; then
    create_managedcluster "$MANUAL_MANAGED_CLUSTER"
    show_run osac create workloadcluster \
      --name "$MANUAL_MANAGED_CLUSTER" --source-hub "$OSAC_SOURCE_HUB" --types maas-spoke \
      --maas-hub "$MAAS_HUB_NAME" --role inference --managed-cluster-name "$MANUAL_MANAGED_CLUSTER"
  else
    echo "Manual spoke '$MANUAL_MANAGED_CLUSTER' is already registered."
  fi
  wait_for_registration "$MANUAL_MANAGED_CLUSTER" True "$MANUAL_MANAGED_CLUSTER"
  wait_for_projected_workloadcluster "$MANUAL_MANAGED_CLUSTER"
  show_projected_workloadcluster "$MANUAL_MANAGED_CLUSTER"
}

add_managedcluster() {
  require_demo_env
  show_command "osac get workloadclusters --output json  # confirm the MaaS Hub exists"
  local registration_id
  registration_id="$(workloadcluster_id "$MAAS_HUB_NAME")"
  if [[ -z "$registration_id" ]]; then
    echo "Run 'add-hub' before adding another ManagedCluster." >&2
    return 1
  fi
  create_managedcluster "$SECOND_MANAGED_CLUSTER" inference
  wait_for_registration "$SECOND_MANAGED_CLUSTER" True "$SECOND_MANAGED_CLUSTER" inference
  wait_for_projected_workloadcluster "$SECOND_MANAGED_CLUSTER"
  show_projected_workloadcluster "$SECOND_MANAGED_CLUSTER"
}

update_managedcluster() {
  require_demo_env
  show_command "osac get workloadclusters --output json  # confirm the second spoke exists"
  local registration_id
  registration_id="$(workloadcluster_id "$SECOND_MANAGED_CLUSTER")"
  if [[ -z "$registration_id" ]]; then
    echo "Run 'add-managedcluster' before updating it." >&2
    return 1
  fi
  patch_demo_managedcluster "$SECOND_MANAGED_CLUSTER" '{"metadata":{"labels":{"ai-grid/role":"ingress","ai-grid/region":"demo"}}}'
  set_demo_availability "$SECOND_MANAGED_CLUSTER" False DemoUnavailable "Set unavailable for the demo."
  wait_for_registration "$SECOND_MANAGED_CLUSTER" False "$SECOND_MANAGED_CLUSTER" inference DemoUnavailable
  show_command "kubectl --kubeconfig \$MAAS_HOST_KUBECONFIG get managedcluster $SECOND_MANAGED_CLUSTER -o json  # confirm OSAC restored the desired role"
  for _ in $(seq 1 60); do
    if kubectl --request-timeout=5s --kubeconfig "$MAAS_HOST_KUBECONFIG" get managedcluster "$SECOND_MANAGED_CLUSTER" -o json 2>/dev/null |
      jq -e '.metadata.labels["ai-grid/role"] == "inference"' >/dev/null; then
      show_projected_workloadcluster "$SECOND_MANAGED_CLUSTER"
      return
    fi
    sleep 3
  done
  echo "Timed out waiting for OSAC to restore ai-grid/role=inference" >&2
  return 1
}

case "${1:-help}" in
  add-hub)
    [[ $# -eq 1 ]] || { echo "Usage: $0 add-hub" >&2; exit 2; }
    add_hub
    ;;
  status)
    [[ $# -eq 1 ]] || { echo "Usage: $0 status" >&2; exit 2; }
    show_status
    ;;
  manual-add-spoke)
    [[ $# -eq 1 ]] || { echo "Usage: $0 manual-add-spoke" >&2; exit 2; }
    manual_add_spoke
    ;;
  add-managedcluster)
    [[ $# -eq 1 ]] || { echo "Usage: $0 add-managedcluster" >&2; exit 2; }
    add_managedcluster
    ;;
  update-managedcluster)
    [[ $# -eq 1 ]] || { echo "Usage: $0 update-managedcluster" >&2; exit 2; }
    update_managedcluster
    ;;
  help|--help|-h)
    cat <<EOF
Usage: $0 <command>

Commands:
  add-hub               Register the existing ACM Hub and discover its first spoke
  status                Show ACM ManagedClusters, Fulfillment WorkloadClusters, and OSAC Hub CRs
  manual-add-spoke      Register an existing ManagedCluster manually
  add-managedcluster    Add another labeled ManagedCluster for automatic discovery
  update-managedcluster Change that ManagedCluster's labels and availability

Example sequence:
  ./tests/e2e/maas/run-kind.sh --setup-only
  ./tests/e2e/maas/demo.sh add-hub
  ./tests/e2e/maas/demo.sh status
  ./tests/e2e/maas/demo.sh manual-add-spoke
  ./tests/e2e/maas/demo.sh add-managedcluster
  ./tests/e2e/maas/demo.sh update-managedcluster
  ./tests/e2e/maas/demo.sh status
EOF
    ;;
  *)
    echo "Unknown command: $1" >&2
    echo "Run $0 --help for available commands." >&2
    exit 2
    ;;
esac
