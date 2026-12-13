#!/usr/bin/env bash

set -euo pipefail

CONFIG_DIR="${CONFIG_DIR:-/config}"
# shellcheck disable=SC1091
source "${CONFIG_DIR}/settings.env"
WAIT_FOR_BFD="${WAIT_FOR_BFD:-false}"
PATH_TIMEOUT_SECONDS="${PATH_TIMEOUT_SECONDS:-0}"
VERBOSE_DIAGNOSTICS="${VERBOSE_DIAGNOSTICS:-false}"

wait_until() {
    local timeout_seconds="$1"
    local description="$2"
    shift 2

    local started_at="$SECONDS"
    local next_report=60
    local elapsed
    while true; do
        if "$@" >/dev/null 2>&1; then
            return 0
        fi
        elapsed=$(( SECONDS - started_at ))
        if (( elapsed >= timeout_seconds )); then
            echo "Timed out waiting for ${description} after ${elapsed}s" >&2
            return 1
        fi
        if (( elapsed >= next_report )); then
            echo "Still waiting for ${description} (${elapsed}s of ${timeout_seconds}s)" >&2
            next_report=$(( next_report + 60 ))
        fi
        sleep 10
    done
}

network_configuration_ready() {
    local providers route_advertisements routing_via_host ip_forwarding
    providers="$(oc get network.operator.openshift.io cluster \
        -o jsonpath='{range .spec.additionalRoutingCapabilities.providers[*]}{@}{","}{end}')"
    route_advertisements="$(oc get network.operator.openshift.io cluster \
        -o jsonpath='{.spec.defaultNetwork.ovnKubernetesConfig.routeAdvertisements}')"
    routing_via_host="$(oc get network.operator.openshift.io cluster \
        -o jsonpath='{.spec.defaultNetwork.ovnKubernetesConfig.gatewayConfig.routingViaHost}')"
    ip_forwarding="$(oc get network.operator.openshift.io cluster \
        -o jsonpath='{.spec.defaultNetwork.ovnKubernetesConfig.gatewayConfig.ipForwarding}')"
    [[ "${providers}" == "FRR," \
        && "${route_advertisements}" == "Enabled" \
        && "${routing_via_host}" == "true" \
        && "${ip_forwarding}" == "Global" ]]
}

network_operator_ready() {
    local available progressing degraded
    available="$(oc get clusteroperator network \
        -o jsonpath='{.status.conditions[?(@.type=="Available")].status}')"
    progressing="$(oc get clusteroperator network \
        -o jsonpath='{.status.conditions[?(@.type=="Progressing")].status}')"
    degraded="$(oc get clusteroperator network \
        -o jsonpath='{.status.conditions[?(@.type=="Degraded")].status}')"
    [[ "${available}" == "True" \
        && "${progressing}" == "False" \
        && "${degraded}" == "False" ]]
}

frr_pod_ready() {
    local pods ready
    pods="$(oc get pods -n openshift-frr-k8s \
        -l "app=frr-k8s,component=frr-k8s" \
        -o jsonpath='{range .items[*]}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}')"
    while read -r ready; do
        if [[ "${ready}" == "True" ]]; then
            return 0
        fi
    done <<< "${pods}"
    return 1
}

nmstate_csv_ready() {
    local csvs phase
    csvs="$(oc get csv -n openshift-nmstate \
        -l 'operators.coreos.com/kubernetes-nmstate-operator.openshift-nmstate' \
        -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}')"
    while read -r phase; do
        if [[ "${phase}" == "Succeeded" ]]; then
            return 0
        fi
    done <<< "${csvs}"
    return 1
}

vtep_allocated() {
    local accepted reason
    accepted="$(oc get vtep.k8s.ovn.org tenant-vtep \
        -o jsonpath='{.status.conditions[?(@.type=="Accepted")].status}')"
    reason="$(oc get vtep.k8s.ovn.org tenant-vtep \
        -o jsonpath='{.status.conditions[?(@.type=="Accepted")].reason}')"
    [[ "${accepted}" == "True" && "${reason}" == "Allocated" ]]
}

bgp_session_established() {
    local node="$1"
    local peer="$2"
    local require_bfd="$3"
    local sessions status bfd_status
    sessions="$(oc get bgpsessionstates.frrk8s.metallb.io \
        -n openshift-frr-k8s \
        -l "frrk8s.metallb.io/peer=${peer},frrk8s.metallb.io/node=${node}" \
        -o jsonpath='{range .items[*]}{.status.bgpStatus}{" "}{.status.bfdStatus}{"\n"}{end}')"
    while read -r status bfd_status; do
        if [[ "${status}" != "Established" ]]; then
            continue
        fi
        if [[ "${require_bfd}" == "true" && "${bfd_status}" != "Up" ]]; then
            continue
        fi
        return 0
    done <<< "${sessions}"
    return 1
}

frr_pod_for_node() {
    local node="$1"

    oc get pods -n openshift-frr-k8s --no-headers -o wide 2>/dev/null \
        | awk -v node="${node}" '$1 ~ /^frr-k8s-[a-z0-9]+$/ && $7 == node { print $1; exit }'
}

# The underlay path the BGP session needs: a route to the peer and a neighbour
# entry for it, seen from the node's network namespace (the FRR-K8s pod is a
# host-network pod). Unnumbered peers are named by their interface, so for them
# the check is that the interface is up. Nothing here is printed: the failure
# names the peers.txt entry, not the node or the address.
bgp_path_ready() {
    local node="$1"
    local peer="$2"
    local pod neighbor
    local probe

    pod="$(frr_pod_for_node "${node}")"
    if [[ -z "${pod}" ]]; then
        return 1
    fi
    probe=(oc exec -n openshift-frr-k8s "${pod}" --)
    # A stalled exec must not outlive the path budget.
    if command -v timeout >/dev/null 2>&1; then
        probe=(timeout 15s "${probe[@]}")
    fi
    if [[ "${peer}" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ || "${peer}" == *:* ]]; then
        if ! "${probe[@]}" ip route get "${peer}" >/dev/null 2>&1; then
            return 1
        fi
        neighbor="$("${probe[@]}" ip neigh show "${peer}" 2>/dev/null || true)"
        [[ "${neighbor}" =~ (REACHABLE|STALE|DELAY|PROBE) ]]
    else
        "${probe[@]}" ip link show "${peer}" 2>/dev/null \
            | grep -q "state UP"
    fi
}

# On failure: what the hook knows, without node names or addresses. The verbose
# form adds the full resources and logs, and is opt-in because this output is
# published with the installation artifacts.
dump_evpn_diagnostics() {
    local verbose="${VERBOSE_DIAGNOSTICS:-false}"

    echo "=== EVPN hook diagnostics ===" >&2
    echo "--- bgpsessionstates (status only) ---" >&2
    { oc get bgpsessionstates.frrk8s.metallb.io -n openshift-frr-k8s \
        -o jsonpath='{range .items[*]}BGP={.status.bgpStatus} BFD={.status.bfdStatus}{"\n"}{end}' \
        || true; } >&2 2>/dev/null
    # Named resources: the hook's ClusterRole grants get, not list, on these.
    echo "--- routeadvertisements osac-evpn (conditions) ---" >&2
    { oc get routeadvertisements.k8s.ovn.org/osac-evpn \
        -o jsonpath='{range .status.conditions[*]}{.type}={.status}/{.reason}{"\n"}{end}' \
        || true; } >&2 2>/dev/null
    echo "--- vteps tenant-vtep (conditions) ---" >&2
    { oc get vteps.k8s.ovn.org/tenant-vtep \
        -o jsonpath='{range .status.conditions[*]}{.type}={.status}/{.reason}{"\n"}{end}' \
        || true; } >&2 2>/dev/null
    if [[ "${verbose}" == "true" ]]; then
        echo "--- verbose: node names, addresses and full dumps follow ---" >&2
        { oc get frrconfigurations.frrk8s.metallb.io -n openshift-frr-k8s -o yaml || true; } >&2 2>/dev/null
        { oc get bgpsessionstates.frrk8s.metallb.io -n openshift-frr-k8s -o yaml || true; } >&2 2>/dev/null
        { oc get nodenetworkconfigurationpolicies.nmstate.io -o yaml || true; } >&2 2>/dev/null
        { oc get events -n openshift-frr-k8s --sort-by=.lastTimestamp || true; } >&2 2>/dev/null
    fi
}

require_wait() {
    local timeout_seconds="$1"
    local description="$2"
    shift 2

    if ! wait_until "${timeout_seconds}" "${description}" "$@"; then
        dump_evpn_diagnostics
        exit 1
    fi
}

prune_evpn_resources() {
    local resource_type="$1"
    local namespace="$2"
    local display_name="$3"
    shift 3

    local -a desired_names=("$@")
    local -a namespace_args=()
    local resources resource resource_name desired_name desired

    if [[ -n "${namespace}" ]]; then
        namespace_args=(-n "${namespace}")
    fi

    if ! resources="$(oc get "${resource_type}" "${namespace_args[@]}" \
        -l osac.openshift.io/evpn=true -o name)"; then
        echo "Failed to list ${display_name} resources for pruning" >&2
        return 1
    fi

    while IFS= read -r resource; do
        [[ -z "${resource}" ]] && continue
        resource_name="${resource##*/}"
        desired=false
        for desired_name in "${desired_names[@]}"; do
            if [[ "${resource_name}" == "${desired_name}" ]]; then
                desired=true
                break
            fi
        done
        if [[ "${desired}" == "false" ]]; then
            oc delete "${namespace_args[@]}" "${resource}"
            if [[ "${resource_type}" == "nncp" ]]; then
                echo "Deleted stale NNCP ${resource_name}; deleting it does not remove interface addresses from the node."
            else
                echo "Deleted stale ${display_name} ${resource_name}."
            fi
        fi
    done <<< "${resources}"
}

echo "Checking EVPN cluster prerequisites"
network_type="$(oc get network.operator.openshift.io cluster \
    -o jsonpath='{.spec.defaultNetwork.type}' 2>/dev/null || true)"
if [[ "${network_type}" != "OVNKubernetes" ]]; then
    echo "ERROR: EVPN requires defaultNetwork.type OVNKubernetes; found '${network_type}'" >&2
    echo "No cluster configuration was changed" >&2
    exit 1
fi

node_index=0
while IFS= read -r node_name || [[ -n "${node_name:-}" ]]; do
    if [[ -z "${node_name}" ]]; then
        continue
    fi
    node_index=$((node_index + 1))
    if ! oc get node "${node_name}" >/dev/null 2>&1; then
        echo "ERROR: nodes.txt entry ${node_index} does not match an existing cluster node" >&2
        echo "No cluster configuration was changed" >&2
        exit 1
    fi
done < "${CONFIG_DIR}/nodes.txt"

if [[ "${CONFIGURE_CLUSTER_NETWORK}" == "true" ]]; then
    echo "Patching cluster network operator for FRR and route advertisements"
    oc patch network.operator.openshift.io cluster \
        --type=merge --patch-file "${CONFIG_DIR}/cluster-network-patch.json"
    require_wait 300 "cluster network operator EVPN settings" network_configuration_ready
    sleep 30
    require_wait 1800 "network cluster operator to finish its rollout" network_operator_ready
fi

for crd in \
    frrconfigurations.frrk8s.metallb.io \
    bgpsessionstates.frrk8s.metallb.io \
    vteps.k8s.ovn.org \
    routeadvertisements.k8s.ovn.org; do
    require_wait 900 "CRD ${crd} to be created" oc get crd "${crd}"
    oc wait --for=condition=Established "crd/${crd}" --timeout=300s
done
require_wait 900 "an FRR-K8s pod to become Ready" frr_pod_ready

echo "Waiting for NMState operator"
require_wait 900 "NMState operator CSV to succeed" nmstate_csv_ready
oc apply -f "${CONFIG_DIR}/nmstate.yaml"
oc wait nmstate/nmstate --for=condition=Available --timeout=900s
require_wait 900 "NodeNetworkConfigurationPolicy CRD to be created" \
    oc get crd nodenetworkconfigurationpolicies.nmstate.io
oc wait --for=condition=Established \
    crd/nodenetworkconfigurationpolicies.nmstate.io --timeout=300s

echo "Applying per-node EVPN network policies"
oc apply -f "${CONFIG_DIR}/nncp.yaml"
node_index=0
while IFS= read -r node_name || [[ -n "${node_name:-}" ]]; do
    [[ -z "${node_name}" ]] && continue
    node_index=$((node_index + 1))
    if ! oc wait "nncp/osac-evpn-${node_name}" \
        --for=condition=Available --timeout=900s >/dev/null 2>&1; then
        echo "nodes.txt entry ${node_index}: NNCP readiness failed; conditions:" >&2
        oc get "nncp/osac-evpn-${node_name}" \
            -o jsonpath='{range .status.conditions[*]}{.type}={.status}/{.reason}{"\n"}{end}' \
            2>/dev/null || true
        dump_evpn_diagnostics
        exit 1
    fi
done < "${CONFIG_DIR}/nodes.txt"

echo "Applying tenant VTEP"
oc apply -f "${CONFIG_DIR}/vtep.yaml"
require_wait 900 "VTEP tenant-vtep to be accepted and allocated" vtep_allocated

echo "Applying underlay FRR configuration and route advertisements"
oc apply -f "${CONFIG_DIR}/frr.yaml"
oc apply -f "${CONFIG_DIR}/routeadvertisements.yaml"

declare -a desired_nncp_names=()
declare -a desired_frr_names=()
while IFS= read -r node_name || [[ -n "${node_name:-}" ]]; do
    [[ -z "${node_name}" ]] && continue
    desired_nncp_names+=("osac-evpn-${node_name}")
    desired_frr_names+=("osac-evpn-${node_name}" "osac-evpn-raw-${node_name}")
done < "${CONFIG_DIR}/nodes.txt"

prune_evpn_resources nncp "" "NNCP" "${desired_nncp_names[@]}"
prune_evpn_resources frrconfigurations openshift-frr-k8s \
    "FRRConfiguration" "${desired_frr_names[@]}"

if [[ "${WAIT_FOR_ESTABLISHED}" == "true" ]]; then
    peer_entry=0
    while read -r node_name peer_address \
        || [[ -n "${node_name:-}${peer_address:-}" ]]; do
        [[ -z "${node_name:-}" || -z "${peer_address:-}" ]] && continue
        peer_entry=$((peer_entry + 1))
        if (( PATH_TIMEOUT_SECONDS > 0 )) && ! wait_until "${PATH_TIMEOUT_SECONDS}" \
            "an underlay path for peers.txt entry ${peer_entry}" \
            bgp_path_ready "${node_name}" "${peer_address}"; then
            # Advisory: the session wait below still decides the install, so a
            # node where the check cannot run never fails the hook by itself.
            echo "peers.txt entry ${peer_entry}: warning: no underlay path (route or neighbour entry) to the BGP peer yet; the session wait follows." >&2
            dump_evpn_diagnostics
        fi
        if ! wait_until "${BGP_TIMEOUT_SECONDS}" \
            "BGP session for peers.txt entry ${peer_entry}" \
            bgp_session_established "${node_name}" "${peer_address}" "${WAIT_FOR_BFD}"; then
            echo "peers.txt entry ${peer_entry}: BGP/BFD session did not converge; statuses:" >&2
            dump_evpn_diagnostics
            echo "Check the fabric side and the evpn values." >&2
            exit 1
        fi
    done < "${CONFIG_DIR}/peers.txt"
fi

echo "EVPN host networking is configured. RouteAdvertisements may show ConfigurationPending until OSAC creates the first CUDN; that is expected."
