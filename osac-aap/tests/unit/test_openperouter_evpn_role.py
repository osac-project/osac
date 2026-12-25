"""Unit tests of the openperouter_evpn Kubernetes Manager's pure logic and role files.

What the role does with a cluster is covered by the Kind target
tests/integration/targets/openperouter_evpn.
"""

from __future__ import annotations

import copy
import importlib.util
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
TEMPLATES = ROOT / "collections/ansible_collections/osac/templates"
ROLE = TEMPLATES / "roles/openperouter_evpn"

_spec = importlib.util.spec_from_file_location("openperouter_evpn_filter", TEMPLATES / "plugins/filter/openperouter_evpn.py")
_module = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_module)
F = {name.removeprefix("openperouter_evpn_"): f for name, f in _module.FilterModule().filters().items()}

VN = "11111111-1111-4111-8111-111111111111"
VN2 = "11111111-1111-4111-8111-222222222222"
SUBNET_A = "22222222-2222-4222-8222-aaaaaaaaaaaa"
SUBNET_B = "22222222-2222-4222-8222-bbbbbbbbbbbb"
SG = "33333333-3333-4333-8333-333333333333"
VM1 = "44444444-4444-4444-8444-000000000001"
VM2 = "44444444-4444-4444-8444-000000000002"
TENANT = "55555555-5555-4555-8555-555555555555"
MAX_VNI = 16777215

TASKS = {
    f"{verb}_{noun}"
    for verb, noun in (
        *((v, n) for v in ("create", "delete") for n in ("virtual_network", "subnet", "security_group")),
        ("apply", "network_attachment"),
        ("delete", "network_attachment"),
    )
}
CREATES = sorted(t for t in TASKS if not t.startswith("delete_"))
DELETES = sorted(t for t in TASKS if t.startswith("delete_"))
KINDS = {"virtual_network": "VirtualNetwork", "subnet": "Subnet", "security_group": "SecurityGroup",
         "network_attachment": "NetworkAttachment"}
IDS = {"VirtualNetwork": VN, "Subnet": SUBNET_A, "SecurityGroup": SG, "NetworkAttachment": VM1}


def snapshot(kind: str, **extra) -> dict:
    return {"kind": kind, "id": IDS[kind], "metadata": {"name": kind.lower()}, **extra}


def job(task: str, /, **overrides) -> dict:
    kind = KINDS[task.split("_", 1)[1]]
    vn = snapshot("VirtualNetwork", status={"l3Vni": 20100})
    out = {
        "task": task,
        "manager": {"name": "openperouter_evpn", "type": "kubernetes", "ansible_role": "osac.templates.openperouter_evpn"},
        "tenant": TENANT,
        "cluster": {"id": "vm-cluster-1"},
        "resource": vn if kind == "VirtualNetwork" else snapshot(kind),
        "vm_services": {"dhcp": "kubernetes", "default_route": False},
    }
    if kind != "VirtualNetwork":
        out["virtual_network"] = vn
    if kind == "Subnet":
        out["network_segment"] = {"type": "evpn", "l2_vni": 10100}
    out.update(overrides)
    return {k: v for k, v in out.items() if v is not None}


def plan_error(task: str, /, **overrides) -> str:
    error = F["plan"](job(task, **overrides))["error"]
    assert error["retryable"] is False
    return error["message"]


# ---------------------------------------------------------------- task input


@pytest.mark.parametrize("task", sorted(TASKS))
def test_a_valid_input_gives_the_cluster_and_identity(task: str) -> None:
    plan = F["plan"](job(task))
    assert plan["error"] is None
    assert (plan["task"], plan["cluster_id"], plan["tenant"], plan["vn_id"]) == (task, "vm-cluster-1", TENANT, VN)


@pytest.mark.parametrize("dhcp", ["kubernetes", "none"])
@pytest.mark.parametrize("task", ["create_subnet", "apply_network_attachment"])
def test_dhcp_and_static_subnets_are_served(task: str, dhcp: str) -> None:
    assert F["plan"](job(task, vm_services={"dhcp": dhcp, "default_route": False}))["error"] is None


@pytest.mark.parametrize("services", [
    None, "kubernetes", {}, {"dhcp": "kubernetes"}, {"default_route": False},
    {"dhcp": "fabric", "default_route": False}, {"dhcp": "kubernetes", "default_route": True},
    {"dhcp": "none", "default_route": 0}, {"dhcp": ["none"], "default_route": False},
])
@pytest.mark.parametrize("task", ["create_subnet", "apply_network_attachment"])
def test_other_vm_services_are_final(task: str, services) -> None:
    message = plan_error(task, vm_services=services)
    assert "openperouter_evpn serves secondary interfaces without a default route" in message


@pytest.mark.parametrize("task", ["create_virtual_network", "create_security_group", *DELETES])
def test_vm_services_do_not_matter_to_the_other_tasks(task: str) -> None:
    assert F["plan"](job(task, vm_services={"dhcp": "fabric", "default_route": True}))["error"] is None


@pytest.mark.parametrize("segment", [None, "evpn", {}, {"type": "vlan", "l2_vni": 5}])
def test_create_subnet_needs_an_evpn_segment(segment) -> None:
    assert "network_segment.type must be evpn" in plan_error("create_subnet", network_segment=segment)


@pytest.mark.parametrize("vni", [None, 0, MAX_VNI + 1, "10100", True])
def test_create_subnet_needs_a_valid_l2_vni(vni) -> None:
    assert "network_segment.l2_vni" in plan_error("create_subnet", network_segment={"type": "evpn", "l2_vni": vni})


def test_an_attachment_on_another_network_type_is_final() -> None:
    assert "network_segment.type must be evpn" in plan_error("apply_network_attachment", network_segment={"type": "vlan"})
    assert F["plan"](job("apply_network_attachment", network_segment={"type": "evpn", "l2_vni": 1}))["error"] is None


@pytest.mark.parametrize("status", [None, ["invalid"], {}, {"l3Vni": 0}, {"l3Vni": "20100"}, {"l3Vni": True}, {"l3Vni": MAX_VNI + 1}])
@pytest.mark.parametrize("task,key", [("create_virtual_network", "resource"), ("create_subnet", "virtual_network")])
def test_a_missing_l3_vni_is_final_and_names_the_virtual_network(task: str, key: str, status) -> None:
    message = plan_error(task, **{key: snapshot("VirtualNetwork", status=status)})
    assert "status.l3Vni" in message and VN in message


@pytest.mark.parametrize("task", DELETES)
def test_deletes_need_no_vnis_or_vm_services(task: str) -> None:
    bare = job(task, vm_services=None, network_segment=None)
    for key in ("resource", "virtual_network"):
        bare.get(key, {}).pop("status", None)
    assert F["plan"](bare)["error"] is None


@pytest.mark.parametrize("cluster", [None, "c", {}, {"id": ""}, {"id": 5}, {"id": "../hub"}, {"id": "a/b"}, {"id": ".."}, {"id": "a\n"}])
@pytest.mark.parametrize("task", ["create_subnet", "delete_subnet"])
def test_a_cluster_id_that_is_no_file_name_is_final(task: str, cluster) -> None:
    assert "cluster.id" in plan_error(task, cluster=cluster)


@pytest.mark.parametrize("overrides,word", [
    ({"task": "create_nat_gateway"}, "task"),
    ({"task": []}, "task"),
    ({"tenant": ""}, "tenant"),
    ({"tenant": None}, "tenant"),
    ({"tenant": "a/b"}, "tenant"),
    ({"resource": None}, "resource"),
    ({"resource": {"kind": "VirtualNetwork", "id": VN}}, "resource.kind"),
    ({"resource": {"kind": "Subnet", "id": "Not-A-UUID"}}, "resource.id"),
    ({"virtual_network": None}, "virtual_network"),
    ({"virtual_network": {"kind": "VirtualNetwork"}}, "virtual_network.id"),
])
def test_an_invalid_identity_is_final(overrides: dict, word: str) -> None:
    assert word in plan_error("create_subnet", **overrides)


def test_an_input_that_is_no_mapping_is_final() -> None:
    assert F["plan"]([])["error"]["retryable"] is False


@pytest.mark.parametrize("username,namespace", [
    ("system:serviceaccount:osac:osac-remote-access", "osac"),
    ("system:serviceaccount:osac:default", ""),
    ("system:serviceaccount::osac-remote-access", ""),
    ("kubernetes-admin", ""),
    ("", ""),
    (None, ""),
])
def test_the_osac_namespace_is_the_one_of_the_remote_access_account(username, namespace: str) -> None:
    assert F["osac_namespace"](username) == namespace


# ------------------------------------------------------------- prerequisites


def served(*kinds: str) -> dict:
    return {kind: {"name": kind.lower()} for kind in kinds}


def webhook_config(name: str, selector: dict | None = None) -> dict:
    return {"metadata": {"name": "x"}, "webhooks": [{"name": name, "namespaceSelector": selector}]}


OPT_OUT = {"matchExpressions": [{"key": "mutatevirtualmachines.kubemacpool.io", "operator": "NotIn", "values": ["ignore"]}]}
OPT_IN = {"matchExpressions": [{"key": "mutatevirtualmachines.kubemacpool.io", "operator": "In", "values": ["allocate"]}]}
OPT_IN_LABEL = {"matchLabels": {"mutatevirtualmachines.kubemacpool.io": "allocate"}}
MAC_WEBHOOK = "mutatevirtualmachines.kubemacpool.io"


def node(name: str, **labels) -> dict:
    return {"metadata": {"name": name, "labels": {"kubernetes.io/hostname": name, **labels}}}


def underlay(name: str) -> dict:
    return {"spec": {"nodeSelector": {"matchLabels": {"kubernetes.io/hostname": name}}}}


def router_status(name: str, ready: str = "True", reason: str = "ConfigurationSuccessful", failed: list | None = None) -> dict:
    return {"metadata": {"name": name},
            "status": {"conditions": [{"type": "Degraded", "status": "False"}, {"type": "Ready", "status": ready, "reason": reason}],
                       "failedResources": failed}}


def prepared() -> dict:
    return {
        "apis": {
            "k8s.ovn.org/v1": served("ClusterUserDefinedNetwork"),
            "k8s.cni.cncf.io/v1alpha1": served("IPAMClaim"),
            "k8s.cni.cncf.io/v1beta1": served("MultiNetworkPolicy"),
            "network.openperouter.io/v1alpha1": served("L3VNI", "L2VNI", "Underlay", "RouterNodeConfigurationStatus"),
            "nmstate.io/v1": served("NodeNetworkConfigurationPolicy"),
        },
        "webhooks": [webhook_config("ipam-claims.k8s.cni.cncf.io"), webhook_config(MAC_WEBHOOK, OPT_OUT)],
        "nodes": [node("node-b"), node("node-a")],
        "underlays": [underlay("node-a"), underlay("node-b")],
        "statuses": [router_status("node-a"), router_status("node-b")],
        "networks": [{"spec": {"useMultiNetworkPolicy": True}}],
    }


def unmet(state: dict, checks: str = "all") -> str:
    return F["prerequisites"](state, "c1", checks)


def without(state: dict, group: str, kind: str) -> dict:
    del state["apis"][group][kind]
    return state


NO_CUDN = "ClusterUserDefinedNetwork is not available on cluster c1"
NO_IPAM = "KubeVirt IPAM extensions are not installed on cluster c1"
NO_MAC = "KubeMacPool does not assign VM MAC addresses on cluster c1"
NO_OPENPEROUTER = "OpenPERouter is not installed on cluster c1"
NO_UNDERLAY = "OpenPERouter underlay is not ready on cluster c1: node "
NO_NMSTATE = "NMState is not installed on cluster c1"
NO_POLICY = "MultiNetworkPolicy is not enabled on cluster c1"


def test_a_prepared_cluster_meets_every_check() -> None:
    assert unmet(prepared()) == ""
    assert unmet(prepared(), "policy") == ""


@pytest.mark.parametrize("group,kind,message", [
    ("k8s.ovn.org/v1", "ClusterUserDefinedNetwork", NO_CUDN),
    ("k8s.cni.cncf.io/v1alpha1", "IPAMClaim", NO_IPAM),
    ("network.openperouter.io/v1alpha1", "L3VNI", NO_OPENPEROUTER),
    ("network.openperouter.io/v1alpha1", "L2VNI", NO_OPENPEROUTER),
    ("network.openperouter.io/v1alpha1", "Underlay", NO_OPENPEROUTER),
    ("network.openperouter.io/v1alpha1", "RouterNodeConfigurationStatus", NO_OPENPEROUTER),
    ("nmstate.io/v1", "NodeNetworkConfigurationPolicy", NO_NMSTATE),
    ("k8s.cni.cncf.io/v1beta1", "MultiNetworkPolicy", NO_POLICY),
])
def test_an_api_that_is_not_served_is_named(group: str, kind: str, message: str) -> None:
    assert unmet(without(prepared(), group, kind)) == message
    state = prepared()
    del state["apis"][group]
    assert unmet(state) == message


def test_rows_are_reported_in_order() -> None:
    state = {"apis": {}, "webhooks": [], "nodes": [node("n")], "underlays": [], "statuses": [], "networks": []}
    full = prepared()
    seen = [unmet(state)]
    state["apis"]["k8s.ovn.org/v1"] = full["apis"]["k8s.ovn.org/v1"]
    seen.append(unmet(state))
    state["apis"]["k8s.cni.cncf.io/v1alpha1"] = full["apis"]["k8s.cni.cncf.io/v1alpha1"]
    seen.append(unmet(state))
    state["webhooks"] = full["webhooks"][:1]
    seen.append(unmet(state))
    state["webhooks"] = full["webhooks"]
    seen.append(unmet(state))
    state["apis"]["network.openperouter.io/v1alpha1"] = full["apis"]["network.openperouter.io/v1alpha1"]
    seen.append(unmet(state))
    state["underlays"], state["statuses"] = [underlay("n")], [router_status("n")]
    seen.append(unmet(state))
    state["apis"]["nmstate.io/v1"] = full["apis"]["nmstate.io/v1"]
    seen.append(unmet(state))
    assert seen == [NO_CUDN, NO_IPAM, NO_IPAM, NO_MAC, NO_OPENPEROUTER, NO_UNDERLAY + "n", NO_NMSTATE, NO_POLICY]


def test_the_ipam_claim_api_without_its_controller_is_not_enough() -> None:
    state = prepared()
    state["webhooks"].pop(0)
    assert unmet(state) == NO_IPAM


@pytest.mark.parametrize("webhooks,message", [
    ([], NO_MAC),
    ([webhook_config(MAC_WEBHOOK, OPT_IN)], NO_MAC),
    ([webhook_config(MAC_WEBHOOK, OPT_IN_LABEL)], NO_MAC),
    ([webhook_config(MAC_WEBHOOK, None)], ""),
    ([webhook_config(MAC_WEBHOOK, OPT_IN), webhook_config(MAC_WEBHOOK, OPT_OUT)], ""),
    ([{"metadata": {"name": "empty"}}], NO_MAC),
])
def test_kubemacpool_must_work_without_an_opt_in(webhooks: list, message: str) -> None:
    state = prepared()
    state["webhooks"] = state["webhooks"][:1] + webhooks
    assert unmet(state) == message


@pytest.mark.parametrize("statuses", [
    [],
    [router_status("node-a", "False", "UnderlayFailed")],
    [router_status("node-a", failed=[{"kind": "L2VNI", "name": "x"}, {"kind": "Underlay", "name": "u"}])],
])
def test_a_node_whose_underlay_failed_is_named(statuses: list) -> None:
    state = prepared()
    state["statuses"] = [*statuses, router_status("node-b")]
    assert unmet(state) == NO_UNDERLAY + "node-a"


@pytest.mark.parametrize("status", [
    router_status("node-a", "False", "DependencyFailed", [{"kind": "L2VNI", "name": "x"}]),
    {"metadata": {"name": "node-a"}},
])
def test_other_router_failures_do_not_block(status: dict) -> None:
    state = prepared()
    state["statuses"] = [status, router_status("node-b")]
    assert unmet(state) == ""


def test_a_cluster_without_vm_capable_nodes_has_no_unready_underlay() -> None:
    state = prepared()
    state["nodes"], state["underlays"], state["statuses"] = [], [], []
    assert unmet(state) == ""


def test_a_node_without_an_underlay_is_named_and_the_first_by_name_wins() -> None:
    state = prepared()
    state["underlays"].pop()
    assert unmet(state) == NO_UNDERLAY + "node-b"
    state["underlays"] = []
    assert unmet(state) == NO_UNDERLAY + "node-a"


@pytest.mark.parametrize("selector,selected", [
    (None, True),
    ({}, True),
    ({"matchLabels": {"rack": "1"}}, True),
    ({"matchLabels": {"rack": "2"}}, False),
    ({"matchExpressions": [{"key": "rack", "operator": "In", "values": ["1", "2"]}]}, True),
    ({"matchExpressions": [{"key": "rack", "operator": "In", "values": ["2"]}]}, False),
    ({"matchExpressions": [{"key": "rack", "operator": "NotIn", "values": ["2"]}]}, True),
    ({"matchExpressions": [{"key": "rack", "operator": "NotIn", "values": ["1"]}]}, False),
    ({"matchExpressions": [{"key": "absent", "operator": "NotIn", "values": ["1"]}]}, True),
    ({"matchExpressions": [{"key": "rack", "operator": "Exists"}]}, True),
    ({"matchExpressions": [{"key": "absent", "operator": "Exists"}]}, False),
    ({"matchExpressions": [{"key": "rack", "operator": "DoesNotExist"}]}, False),
    ({"matchLabels": {"rack": "1"}, "matchExpressions": [{"key": "rack", "operator": "DoesNotExist"}]}, False),
])
def test_an_underlay_selects_nodes_like_a_kubernetes_label_selector(selector, selected: bool) -> None:
    state = prepared()
    state["nodes"] = [node("n", rack="1")]
    state["statuses"] = [router_status("n")]
    state["underlays"] = [{"spec": {"nodeSelector": selector}}]
    assert unmet(state) == ("" if selected else NO_UNDERLAY + "n")


@pytest.mark.parametrize("networks", [[], [{}], [{"spec": {}}], [{"spec": {"useMultiNetworkPolicy": False}}]])
def test_multi_network_policy_must_be_switched_on(networks: list) -> None:
    state = prepared()
    state["networks"] = networks
    assert unmet(state) == NO_POLICY
    assert unmet(state, "policy") == NO_POLICY


def test_the_policy_check_ignores_the_other_rows() -> None:
    state = {"apis": {"k8s.cni.cncf.io/v1beta1": served("MultiNetworkPolicy")}, "networks": [{"spec": {"useMultiNetworkPolicy": True}}]}
    assert unmet(state, "policy") == ""


# --------------------------------------------------------------------- names


def test_interface_names_fit_a_linux_interface_for_the_largest_vni() -> None:
    assert F["bridge_name"](10100) == "br-hs-10100"
    assert F["vrf_name"](20100) == "osac-20100"
    assert max(len(F["bridge_name"](MAX_VNI)), len(F["vrf_name"](MAX_VNI))) <= 15


def test_the_physical_network_is_named_after_the_subnet() -> None:
    assert F["physical_network"](SUBNET_A) == f"osac-sn-{SUBNET_A}"


# ---------------------------------------------------------------- addressing


@pytest.mark.parametrize("cidr,gateway,overlay,expected", [
    ("10.0.1.0/24", "10.0.1.1", ["10.0.1.0/25", "10.0.1.128/26"], ["10.0.1.1/32", "10.0.1.192/26"]),
    ("10.0.1.0/24", "10.0.1.1", ["10.0.1.0/25"], ["10.0.1.1/32", "10.0.1.128/25"]),
    ("10.0.1.0/28", "10.0.1.1", ["10.0.1.0/29", "10.0.1.8/30"], ["10.0.1.1/32", "10.0.1.12/30"]),
    ("10.0.1.0/24", "10.0.1.1", ["10.0.1.0/24"], ["10.0.1.1/32"]),
    ("10.0.1.0/24", "10.0.1.1", ["10.0.1.64/26", "10.0.1.0/27"],
     ["10.0.1.1/32", "10.0.1.32/27", "10.0.1.128/25"]),
])
def test_exclude_subnets_cover_the_gateway_and_all_outside_the_overlay(cidr, gateway, overlay, expected) -> None:
    assert F["exclude_subnets"](cidr, gateway, overlay) == {"error": None, "exclude_subnets": expected}


def alternating(outside: int) -> list[str]:
    """Overlay /30s that leave `outside` separate /30s of a /24 uncovered."""
    blocks = [f"10.0.1.{i * 4}/30" for i in range(64)]
    return [b for i, b in enumerate(blocks) if i % 2 == 0 or i >= 2 * outside]


def test_exclude_subnets_stop_at_the_ovn_kubernetes_limit() -> None:
    assert len(F["exclude_subnets"]("10.0.1.0/24", "10.0.1.1", alternating(24))["exclude_subnets"]) == 25
    result = F["exclude_subnets"]("10.0.1.0/24", "10.0.1.1", alternating(25))
    assert result["error"]["retryable"] is False
    assert "26" in result["error"]["message"] and "at most 25" in result["error"]["message"]
    assert result["exclude_subnets"] == []


# --------------------------------------------------------------------- rules


def test_rules_map_in_input_order() -> None:
    result = F["rules"]({
        "ingressRules": [
            {"protocol": "tcp", "portFrom": 22, "portTo": 22, "sourceCidr": "10.200.5.0/24"},
            {"protocol": "udp", "portFrom": 5000, "portTo": 5100, "sourceCidr": "0.0.0.0/0"},
        ],
        "egressRules": [{"protocol": "all", "destinationCidr": "10.200.0.0/16"}],
    })
    assert result == {
        "error": None,
        "ingress": [
            {"from": [{"ipBlock": {"cidr": "10.200.5.0/24"}}], "ports": [{"protocol": "TCP", "port": 22, "endPort": 22}]},
            {"from": [{"ipBlock": {"cidr": "0.0.0.0/0"}}], "ports": [{"protocol": "UDP", "port": 5000, "endPort": 5100}]},
        ],
        "egress": [{"to": [{"ipBlock": {"cidr": "10.200.0.0/16"}}]}],
    }


@pytest.mark.parametrize("spec", [{}, {"ingressRules": [], "egressRules": None}])
def test_a_direction_without_rules_allows_nothing(spec: dict) -> None:
    assert F["rules"](spec) == {"error": None, "ingress": [], "egress": []}


@pytest.mark.parametrize("direction,cidr", [("ingressRules", "sourceCidr"), ("egressRules", "destinationCidr")])
def test_an_icmp_rule_is_final(direction: str, cidr: str) -> None:
    rules = [{"protocol": "all", cidr: "10.0.0.0/8"}, {"protocol": "icmp", cidr: "10.0.0.0/8"}]
    result = F["rules"]({direction: rules})
    assert result["error"]["retryable"] is False
    assert "icmp" in result["error"]["message"] and f"{direction}[1]" in result["error"]["message"]
    assert result["ingress"] == result["egress"] == []


@pytest.mark.parametrize("spec", [
    [], {"ingressRules": {}}, {"ingressRules": ["tcp"]},
    {"ingressRules": [{"protocol": "sctp", "sourceCidr": "10.0.0.0/8"}]},
    {"ingressRules": [{"protocol": "all"}]},
    {"ingressRules": [{"protocol": "all", "sourceCidr": "10.0.0.1/8"}]},
    {"ingressRules": [{"protocol": "all", "sourceCidr": "fd00::/8"}]},
    {"ingressRules": [{"protocol": "all", "destinationCidr": "10.0.0.0/8"}]},
    {"ingressRules": [{"protocol": "all", "sourceCidr": "10.0.0.0/8", "portFrom": 1, "portTo": 2}]},
    {"ingressRules": [{"protocol": "tcp", "sourceCidr": "10.0.0.0/8"}]},
    {"ingressRules": [{"protocol": "tcp", "sourceCidr": "10.0.0.0/8", "portFrom": 9, "portTo": 8}]},
    {"ingressRules": [{"protocol": "tcp", "sourceCidr": "10.0.0.0/8", "portFrom": 0, "portTo": 8}]},
    {"ingressRules": [{"protocol": "tcp", "sourceCidr": "10.0.0.0/8", "portFrom": 1, "portTo": 65536}]},
])
def test_a_rule_that_cannot_be_expressed_never_widens_the_policy(spec) -> None:
    result = F["rules"](spec)
    assert result["error"]["retryable"] is False
    assert result["ingress"] == result["egress"] == []


# --------------------------------------------------------- members, policy-for


def test_members_from_the_first_bind_to_the_last_unbind() -> None:
    assert F["members"](None, [VM2]) == [VM2]
    assert F["members"](VM2, [VM1]) == [VM1, VM2]
    assert F["members"]([VM1, VM2], [VM1]) == [VM1, VM2]
    assert F["members"](f"{VM1},{VM2}", [], [VM1]) == [VM2]
    assert F["members"]([VM2], remove=[VM2]) == []
    assert F["members"]("", remove=[VM1]) == []


def baseline(subnet: str, vms: str | None, vn: str = VN, **labels) -> dict:
    return {"metadata": {
        "labels": {"osac.openshift.io/owner-kind": "subnet", "osac.openshift.io/owner-id": subnet,
                   "osac.openshift.io/virtualnetwork-id": vn, "osac.openshift.io/k8s-manager": "openperouter_evpn", **labels},
        "annotations": None if vms is None else {"osac.openshift.io/attached-compute-instances": vms}}}


@pytest.mark.parametrize("members,baselines,expected", [
    ([VM1], [baseline(SUBNET_A, VM1)], f"ns/osac-sn-{SUBNET_A}"),
    ([VM1, VM2], [baseline(SUBNET_B, VM2), baseline(SUBNET_A, f"{VM1},{VM2}")], f"ns/osac-sn-{SUBNET_A},ns/osac-sn-{SUBNET_B}"),
    ([VM1], [baseline(SUBNET_A, VM1), baseline(SUBNET_B, VM2)], f"ns/osac-sn-{SUBNET_A}"),
    ([VM1], [baseline(SUBNET_A, VM1), baseline(SUBNET_B, VM1, vn=VN2)], f"ns/osac-sn-{SUBNET_A}"),
    ([VM1], [baseline(SUBNET_A, VM1, **{"osac.openshift.io/owner-kind": "securitygroup"})], ""),
    ([VM1], [baseline(SUBNET_A, VM1, **{"osac.openshift.io/k8s-manager": "cudn_evpn"})], ""),
    ([VM1], [baseline(SUBNET_A, None), {"metadata": {}}], ""),
    ([], [baseline(SUBNET_A, VM1)], ""),
])
def test_policy_for_lists_the_networks_its_members_are_attached_to(members, baselines, expected: str) -> None:
    assert F["policy_for"](baselines, "ns", VN, members) == expected


# ----------------------------------------------------------------- role files


def tasks_of(path: Path) -> list[dict]:
    def walk(items: list) -> list[dict]:
        return [t for item in items for t in (item, *(x for k in ("block", "rescue", "always") for x in walk(item.get(k) or [])))]
    return walk(yaml.safe_load(path.read_text()))


def includes(task: str) -> list[str]:
    return [t["ansible.builtin.include_tasks"] for t in tasks_of(ROLE / f"tasks/{task}.yaml") if "ansible.builtin.include_tasks" in t]


def test_the_role_has_the_eight_kubernetes_task_files_and_specs() -> None:
    assert {p.stem for p in (ROLE / "tasks").glob("*.yaml") if not p.stem.startswith("_")} == TASKS
    specs = yaml.safe_load((ROLE / "meta/argument_specs.yaml").read_text())["argument_specs"]
    assert set(specs) == TASKS
    for spec in specs.values():
        assert set(spec["options"]) == {"osac_job_vars"}


def test_the_metadata_names_the_manager() -> None:
    meta = yaml.safe_load((ROLE / "meta/osac.yaml").read_text())
    assert (meta["template_type"], meta["k8s_manager"]) == ("network", ROLE.name)
    assert meta["capabilities"] == {"supports_ipv4": True, "supports_ipv6": False, "supports_dual_stack": False}


@pytest.mark.parametrize("task", sorted(TASKS))
def test_every_task_rescues_into_osac_error(task: str) -> None:
    top = yaml.safe_load((ROLE / f"tasks/{task}.yaml").read_text())
    assert len(top) == 1 and "block" in top[0]
    assert [t["ansible.builtin.include_tasks"] for t in top[0]["rescue"]] == ["_fail.yaml"]


def test_only_create_and_apply_check_the_prerequisites() -> None:
    for task in CREATES:
        assert includes(task)[:2] == ["_start.yaml", "_prerequisites.yaml"]
    for task in DELETES:
        assert includes(task)[0] == "_start.yaml" and "_prerequisites.yaml" not in includes(task)


def test_every_api_call_names_the_cluster_kubeconfig() -> None:
    """Without it a call would reach the cluster the job pod runs on."""
    calls = 0
    for path in (ROLE / "tasks").glob("*.yaml"):
        for task in tasks_of(path):
            for module, args in copy.deepcopy(task).items():
                if module.startswith("kubernetes.core."):
                    calls += 1
                    assert args.get("kubeconfig") == "{{ openperouter_evpn_kubeconfig }}", f"{path.name}: {task['name']}"
    assert calls
