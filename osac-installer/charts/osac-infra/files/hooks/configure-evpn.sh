#!/usr/bin/env bash

set -euo pipefail

CONFIG_DIR="${CONFIG_DIR:-/config}"
# shellcheck disable=SC1091
source "${CONFIG_DIR}/settings.env"
WAIT_FOR_BFD="${WAIT_FOR_BFD:-false}"
SECONDARY_VTEP_CIDR="${SECONDARY_VTEP_CIDR:-}"
# Limit of each wait for OpenPERouter; the Job's deadline allows for them.
OPENPEROUTER_TIMEOUT_SECONDS="${OPENPEROUTER_TIMEOUT_SECONDS:-600}"

wait_until() {
    local timeout_seconds="$1"
    local description="$2"
    shift 2

    local started_at="$SECONDS"
    while true; do
        if "$@" >/dev/null 2>&1; then
            return 0
        fi
        if (( SECONDS - started_at >= timeout_seconds )); then
            echo "Timed out waiting for ${description}" >&2
            return 1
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

# Apply the Underlay of every node. Fails only when OpenPERouter's admission
# webhook did not answer, so that the caller repeats it; it then continues at the
# same node. Any other failure sets rejected_node to the node's index in
# evpn.nodes. The output of oc can hold node names and addresses, so it is not
# printed.
next_node=0
rejected_node=""
apply_underlays() {
    local output
    while (( next_node < ${#desired_underlay_names[@]} )); do
        if output="$(awk -v want="${next_node}" \
            '/^---$/ { document++; next } document + 0 == want' \
            "${CONFIG_DIR}/underlay.yaml" | oc apply -f - 2>&1)"; then
            next_node=$((next_node + 1))
            continue
        fi
        if [[ "${output}" == *"failed calling webhook"* ]]; then
            return 1
        fi
        rejected_node="${next_node}"
        return 0
    done
}

# Succeed when every VM-capable node has a working OpenPERouter underlay; else
# print what is wrong, by the node's index in evpn.nodes. The conditions are those
# of the openperouter_evpn role's prerequisite check (_node_without_underlay in
# osac-aap); test-evpn-render.py compares the two.
underlays_ready() {
    python3 - "${CONFIG_DIR}/nodes.txt" \
        <(oc get nodes -l kubevirt.io/schedulable=true -o json) \
        <(oc get underlays.network.openperouter.io -n openperouter-system -o json) \
        <(oc get routernodeconfigurationstatuses.network.openperouter.io \
            -n openperouter-system -o json) <<'PYTHON'
import json
import sys


def selects(selector, labels):
    selector = selector or {}
    operators = {
        "In": lambda e: labels.get(e["key"]) in e["values"],
        "NotIn": lambda e: labels.get(e["key"]) not in e["values"],
        "Exists": lambda e: e["key"] in labels,
        "DoesNotExist": lambda e: e["key"] not in labels,
    }
    return all(
        labels.get(key) == value
        for key, value in (selector.get("matchLabels") or {}).items()
    ) and all(
        operators[e["operator"]](e) for e in selector.get("matchExpressions") or []
    )


def failed(router):
    status = router.get("status") or {}
    resources = status.get("failedResources") or []
    ready = next(
        (c for c in status.get("conditions") or [] if c["type"] == "Ready"), {}
    )
    return any(r.get("kind") == "Underlay" for r in resources) or (
        ready.get("status") == "False"
        and (not resources or ready.get("reason") == "UnderlayFailed")
    )


with open(sys.argv[1]) as file:
    configured = {name: index for index, name in enumerate(file.read().split("\n"))}
nodes, underlays, statuses = (
    json.load(open(path))["items"] for path in sys.argv[2:]
)
routers = {router["metadata"]["name"]: router for router in statuses}
problems = []
missing = False
for node in nodes:
    name, labels = node["metadata"]["name"], node["metadata"].get("labels") or {}
    if not any(selects(u["spec"].get("nodeSelector"), labels) for u in underlays):
        problem = "no Underlay selects the node by its label kubernetes.io/hostname"
    elif name not in routers:
        problem = "OpenPERouter reports no status"
    elif failed(routers[name]):
        problem = "OpenPERouter reports a failed underlay"
    else:
        continue
    if name in configured:
        problems.append(f"evpn.nodes: node index {configured[name]}: {problem}")
    else:
        missing = True
if missing:
    problems.append(
        "evpn.nodes: a VM-capable node is missing; list the VM-capable nodes with:"
        " oc get nodes -l kubevirt.io/schedulable=true"
    )
print(*problems, sep="\n")
sys.exit(bool(problems))
PYTHON
}

echo "Checking EVPN cluster prerequisites"
if [[ -n "${SECONDARY_VTEP_CIDR}" ]] && ! python3 -c '
import ipaddress
import sys

first, second = (ipaddress.ip_network(cidr, strict=False) for cidr in sys.argv[1:])
sys.exit(first.overlaps(second))' "${SECONDARY_VTEP_CIDR}" "${VTEP_CIDR}"; then
    echo "ERROR: evpn.secondaryVtepCIDR and evpn.vtepCIDR overlap" >&2
    echo "No cluster configuration was changed" >&2
    exit 1
fi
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
    wait_until 300 "cluster network operator EVPN settings" network_configuration_ready
    sleep 30
    wait_until 1800 "network cluster operator to finish its rollout" network_operator_ready
fi

for crd in \
    frrconfigurations.frrk8s.metallb.io \
    bgpsessionstates.frrk8s.metallb.io \
    vteps.k8s.ovn.org \
    routeadvertisements.k8s.ovn.org; do
    wait_until 900 "CRD ${crd} to be created" oc get crd "${crd}"
    oc wait --for=condition=Established "crd/${crd}" --timeout=300s
done
wait_until 900 "an FRR-K8s pod to become Ready" frr_pod_ready

echo "Waiting for NMState operator"
wait_until 900 "NMState operator CSV to succeed" nmstate_csv_ready
oc apply -f "${CONFIG_DIR}/nmstate.yaml"
oc wait nmstate/nmstate --for=condition=Available --timeout=900s
wait_until 900 "NodeNetworkConfigurationPolicy CRD to be created" \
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
        exit 1
    fi
done < "${CONFIG_DIR}/nodes.txt"

echo "Applying tenant VTEP"
oc apply -f "${CONFIG_DIR}/vtep.yaml"
wait_until 900 "VTEP tenant-vtep to be accepted and allocated" vtep_allocated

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
        if ! wait_until "${BGP_TIMEOUT_SECONDS}" \
            "BGP session for peers.txt entry ${peer_entry}" \
            bgp_session_established "${node_name}" "${peer_address}" "${WAIT_FOR_BFD}"; then
            echo "peers.txt entry ${peer_entry}: BGP/BFD session did not converge; statuses:" >&2
            oc get bgpsessionstates.frrk8s.metallb.io \
                -n openshift-frr-k8s \
                -l "frrk8s.metallb.io/peer=${peer_address},frrk8s.metallb.io/node=${node_name}" \
                -o jsonpath='{range .items[*]}BGP={.status.bgpStatus} BFD={.status.bfdStatus}{"\n"}{end}' \
                || true
            echo "Check the fabric side and the evpn values." >&2
            exit 1
        fi
    done < "${CONFIG_DIR}/peers.txt"
fi

underlay_crd=underlays.network.openperouter.io
status_crd=routernodeconfigurationstatuses.network.openperouter.io
declare -a desired_underlay_names=()
if [[ -n "${SECONDARY_VTEP_CIDR}" ]]; then
    echo "Applying per-node OpenPERouter underlays"
    if ! wait_until "${OPENPEROUTER_TIMEOUT_SECONDS}" "OpenPERouter's API" \
        oc get crd "${underlay_crd}" "${status_crd}"; then
        echo "evpn.secondaryVtepCIDR needs OpenPERouter; install it on this cluster" >&2
        exit 1
    fi
    oc wait --for=condition=Established \
        "crd/${underlay_crd}" "crd/${status_crd}" --timeout=300s
    while IFS= read -r node_name || [[ -n "${node_name:-}" ]]; do
        [[ -z "${node_name}" ]] && continue
        desired_underlay_names+=("osac-secondary-${node_name}")
    done < "${CONFIG_DIR}/nodes.txt"
    if ! wait_until "${OPENPEROUTER_TIMEOUT_SECONDS}" \
        "OpenPERouter's admission webhook to answer" apply_underlays; then
        echo "Check OpenPERouter: oc -n openperouter-system get pods" >&2
        exit 1
    fi
    if [[ -n "${rejected_node}" ]]; then
        echo "ERROR: evpn.nodes: node index ${rejected_node}: the OpenPERouter Underlay could not be applied; the reason can hold configured values and is not printed" >&2
        echo "Check that no other Underlay selects the node: oc -n openperouter-system get underlays -o yaml" >&2
        exit 1
    fi
fi

# A cluster that does not serve OpenPERouter's API has no Underlay to prune.
served_underlay_crd="$(oc get crd "${underlay_crd}" --ignore-not-found -o name)"
if [[ -n "${served_underlay_crd}" ]]; then
    prune_evpn_resources "${underlay_crd}" openperouter-system \
        "Underlay" "${desired_underlay_names[@]}"
fi

if [[ -n "${SECONDARY_VTEP_CIDR}" ]] && ! wait_until "${OPENPEROUTER_TIMEOUT_SECONDS}" \
    "a working OpenPERouter underlay on every VM-capable node" underlays_ready; then
    underlays_ready >&2 || true
    echo "Check OpenPERouter: oc -n openperouter-system get pods,routernodeconfigurationstatuses" >&2
    exit 1
fi

echo "EVPN host networking is configured. RouteAdvertisements may show ConfigurationPending until OSAC creates the first CUDN; that is expected."
