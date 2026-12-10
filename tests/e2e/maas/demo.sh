#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/demo-env.sh"
DEMO_DIR="${OSAC_MAAS_DEMO_DIR:-${TMPDIR:-/tmp}/osac-6488-maas-demo}"
ENV_FILE="${DEMO_DIR}/demo.env"
DEMO_MARKER="${DEMO_DIR}/.osac-maas-demo"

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
  "$@"
  printf '\n'
}

show_command() {
  printf '$ %s\n\n' "$1" >&2
}

require_demo_env() {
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

resource_exists() {
  local kind="$1" name="$2"
  osac get "$kind" "$name" --output json 2>/dev/null |
    jq -e --arg name "$name" '
      if type == "array" then any(.[]?; .metadata.name == $name) else .metadata.name == $name end
    ' >/dev/null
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

create_managedcluster() {
  local name="$1" role="${2:-}"
  if [[ -n "$role" ]]; then
    show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" apply -f - <<EOF
apiVersion: cluster.open-cluster-management.io/v1
kind: ManagedCluster
metadata:
  name: ${name}
  labels:
    ai-grid/enabled: "true"
    ai-grid/role: ${role}
spec:
  hubAcceptsClient: true
EOF
  else
    show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" apply -f - <<EOF
apiVersion: cluster.open-cluster-management.io/v1
kind: ManagedCluster
metadata:
  name: ${name}
spec:
  hubAcceptsClient: true
EOF
  fi
  show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" patch managedcluster "$name" \
    --subresource=status --type=merge \
    --patch "{\"status\":{\"clusterClaims\":[{\"name\":\"id.k8s.io\",\"value\":\"demo-${name}\"}],\"conditions\":[{\"type\":\"HubAcceptedManagedCluster\",\"status\":\"True\",\"reason\":\"HubClusterAdminAccepted\",\"message\":\"Accepted by hub cluster admin.\"},{\"type\":\"ManagedClusterConditionAvailable\",\"status\":\"True\",\"reason\":\"Joined\",\"message\":\"ManagedCluster is available.\"}]}}"
}

wait_for_projected_workloadcluster() {
  local name="$1" id=""
  show_command "osac get workloadclusters --output json  # resolve the Fulfillment ID for $name"
  show_command "kubectl --kubeconfig \$KUBECONFIG -n $OSAC_NAMESPACE get workloadcluster <Fulfillment-ID>  # waiting for projection"
  printf 'Waiting for the projected WorkloadCluster CR' >&2
  for attempt in $(seq 1 60); do
    id="$(workloadcluster_id "$name")"
    if [[ -n "$id" ]] && kubectl --kubeconfig "$KUBECONFIG" -n "$OSAC_NAMESPACE" \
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
  if ! resource_exists hub "$OSAC_SOURCE_HUB"; then
    echo "Default OSAC Hub '$OSAC_SOURCE_HUB' is missing; run run-kind.sh --setup-only first." >&2
    return 1
  fi
}

ensure_maas_secret() {
  show_command "osac get secret $MAAS_SECRET_NAME --output json  # check whether the demo kubeconfig Secret exists"
  if resource_exists secret "$MAAS_SECRET_NAME"; then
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

  echo "Creating a ManagedCluster that already exists before the MaaS Hub is imported."
  create_managedcluster "$FIRST_MANAGED_CLUSTER" inference

  echo "Registering the existing ACM Hub as a WorkloadCluster in Fulfillment."
  ensure_maas_secret
  if [[ -z "$(workloadcluster_id "$MAAS_HUB_NAME")" ]]; then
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
  if [[ -z "$(workloadcluster_id "$MAAS_HUB_NAME")" ]]; then
    echo "Run 'add-hub' before registering a manual spoke." >&2
    return 1
  fi
  show_command "osac get workloadclusters --output json  # check for existing manual spoke"
  if [[ -n "$(workloadcluster_id "$MANUAL_MANAGED_CLUSTER")" ]]; then
    echo "Manual spoke '$MANUAL_MANAGED_CLUSTER' is already registered. Run 'status' to inspect it."
    return
  fi

  create_managedcluster "$MANUAL_MANAGED_CLUSTER"
  show_run osac create workloadcluster \
    --name "$MANUAL_MANAGED_CLUSTER" --source-hub "$OSAC_SOURCE_HUB" --types maas-spoke \
    --maas-hub "$MAAS_HUB_NAME" --role inference --managed-cluster-name "$MANUAL_MANAGED_CLUSTER"
  wait_for_registration "$MANUAL_MANAGED_CLUSTER" True "$MANUAL_MANAGED_CLUSTER"
  wait_for_projected_workloadcluster "$MANUAL_MANAGED_CLUSTER"
  show_projected_workloadcluster "$MANUAL_MANAGED_CLUSTER"
}

add_managedcluster() {
  require_demo_env
  show_command "osac get workloadclusters --output json  # confirm the MaaS Hub exists"
  if [[ -z "$(workloadcluster_id "$MAAS_HUB_NAME")" ]]; then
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
  if [[ -z "$(workloadcluster_id "$SECOND_MANAGED_CLUSTER")" ]]; then
    echo "Run 'add-managedcluster' before updating it." >&2
    return 1
  fi
  show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" label managedcluster "$SECOND_MANAGED_CLUSTER" \
    ai-grid/role=ingress ai-grid/region=demo --overwrite
  show_run kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" patch managedcluster "$SECOND_MANAGED_CLUSTER" \
    --subresource=status --type=merge \
    --patch "{\"status\":{\"clusterClaims\":[{\"name\":\"id.k8s.io\",\"value\":\"demo-${SECOND_MANAGED_CLUSTER}\"}],\"conditions\":[{\"type\":\"HubAcceptedManagedCluster\",\"status\":\"True\",\"reason\":\"HubClusterAdminAccepted\",\"message\":\"Accepted by hub cluster admin.\"},{\"type\":\"ManagedClusterConditionAvailable\",\"status\":\"False\",\"reason\":\"DemoUnavailable\",\"message\":\"Set unavailable for the demo.\"}]}}"
  wait_for_registration "$SECOND_MANAGED_CLUSTER" False "$SECOND_MANAGED_CLUSTER" inference DemoUnavailable
  show_command "kubectl --kubeconfig \$MAAS_HOST_KUBECONFIG get managedcluster $SECOND_MANAGED_CLUSTER -o json  # confirm OSAC restored the desired role"
  for _ in $(seq 1 60); do
    if kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" get managedcluster "$SECOND_MANAGED_CLUSTER" -o json 2>/dev/null |
      jq -e '.metadata.labels["ai-grid/role"] == "inference"' >/dev/null; then
      break
    fi
    sleep 3
  done
  kubectl --kubeconfig "$MAAS_HOST_KUBECONFIG" get managedcluster "$SECOND_MANAGED_CLUSTER" -o json |
    jq -e '.metadata.labels["ai-grid/role"] == "inference"' >/dev/null || {
      echo "Timed out waiting for OSAC to restore ai-grid/role=inference" >&2
      return 1
    }
  show_projected_workloadcluster "$SECOND_MANAGED_CLUSTER"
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
