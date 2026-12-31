"""Unit tests of the openperouter_evpn Kubernetes Manager's pure logic and role files.

What the role does with a cluster is covered by the Kind target
tests/integration/targets/openperouter_evpn.
"""

from __future__ import annotations

import copy
import hashlib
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
NS = "osac-vn-66666666-6666-4666-8666-666666666666"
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
        "resource": vn if kind == "VirtualNetwork" else snapshot(kind, spec={"ipv4Cidr": "10.0.1.0/24"}),
        "vm_services": {"dhcp": "kubernetes", "default_route": False},
    }
    if kind != "VirtualNetwork":
        out["virtual_network"] = vn
    if kind == "Subnet":
        out["network_segment"] = {"type": "evpn", "l2_vni": 10100}
        out["ipam"] = {"gateway_ipv4": "10.0.1.1", "overlay_ipv4_cidrs": ["10.0.1.0/25", "10.0.1.128/26"]}
    if kind == "NetworkAttachment":
        out["target"] = {"kind": "ComputeInstance", "id": VM1}
        out["network_attachment"] = {"subnet": SUBNET_A, "interface": {"type": "overlay", "name": "net1"},
                                     "security_group_ids": [SG], "vm_namespace": NS}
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
    ("system:serviceaccount:osac:osac-sa", "osac"),
    ("system:serviceaccount:osac:customer-aap-sa", "osac"),
    ("system:serviceaccount::osac-sa", ""),
    ("system:serviceaccount:osac:", ""),
    ("kubernetes-admin", ""),
    ("", ""),
    (None, ""),
])
def test_the_osac_namespace_is_the_one_of_the_job_account(username, namespace: str) -> None:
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
    [router_status("node-a", "False", "ConfigurationFailed")],
    [router_status("node-a", "False", "ConfigurationFailed", [])],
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


# ------------------------------------------------- rules ConfigMap and copies

RULES_HASH = "osac.openshift.io/rules-hash"
WEB = {"ingressRules": [{"protocol": "tcp", "portFrom": 22, "portTo": 22, "sourceCidr": "10.200.5.0/24"}], "egressRules": []}
WEB_JSON = ('{"egress":[],"ingress":[{"from":[{"ipBlock":{"cidr":"10.200.5.0/24"}}],'
            '"ports":[{"endPort":22,"port":22,"protocol":"TCP"}]}]}')


def rules_map(spec: dict | None = None) -> dict:
    plan = F["plan"](job("create_security_group", resource=snapshot("SecurityGroup", spec=WEB if spec is None else spec)))
    assert plan["error"] is None
    return plan["objects"]["ConfigMap"]


def policy_copy(namespace: str = "ns", **annotations) -> dict:
    return {"metadata": {"name": f"osac-sg-{SG}", "namespace": namespace, "resourceVersion": "7",
                         "annotations": {"k8s.v1.cni.cncf.io/policy-for": "ns/x", **annotations}},
            "spec": {"podSelector": {"matchExpressions": [{"key": "vm", "operator": "In", "values": [VM1]}]},
                     "policyTypes": ["Ingress", "Egress"], "ingress": [], "egress": [{}]}}


def test_a_security_group_is_kept_as_canonical_json_with_its_hash() -> None:
    config_map = rules_map()
    assert (config_map["apiVersion"], config_map["kind"], config_map["metadata"]["name"]) == ("v1", "ConfigMap", f"osac-sg-{SG}")
    assert config_map["data"] == {"rules": WEB_JSON, "hash": hashlib.sha256(WEB_JSON.encode()).hexdigest()}
    reordered = {"egressRules": [], "ingressRules": [dict(reversed(WEB["ingressRules"][0].items()))]}
    assert rules_map(reordered) == config_map
    assert rules_map({})["data"]["hash"] != config_map["data"]["hash"]


def test_a_security_group_with_an_icmp_rule_has_no_plan() -> None:
    spec = {"ingressRules": [{"protocol": "icmp", "sourceCidr": "10.0.0.0/8"}]}
    assert "icmp" in plan_error("create_security_group", resource=snapshot("SecurityGroup", spec=spec))
    deleted = F["plan"](job("delete_security_group", resource=snapshot("SecurityGroup", spec=spec)))
    assert deleted["error"] is None and "data" not in deleted["objects"]["ConfigMap"]


def test_a_rule_update_replaces_the_data_of_the_config_map() -> None:
    wanted = {"ConfigMap": rules_map()}
    live = on_cluster(wanted["ConfigMap"], annotations=None)
    live["data"] = {**wanted["ConfigMap"]["data"], "stray": "x"}
    changes = F["changes"](wanted, {"ConfigMap": live})
    assert (changes["error"], changes["create"]) == (None, [])
    assert changes["restore"][0]["patch"] == [
        {"op": "test", "path": "/metadata/resourceVersion", "value": "7"},
        {"op": "add", "path": "/metadata/annotations", "value": wanted["ConfigMap"]["metadata"]["annotations"]},
        {"op": "add", "path": "/data", "value": wanted["ConfigMap"]["data"]}]
    assert F["changes"](wanted, {"ConfigMap": on_cluster(wanted["ConfigMap"])})["restore"] == []


def test_a_copy_gets_the_rules_and_keeps_its_members() -> None:
    config_map, ingress = rules_map(), F["rules"](WEB)["ingress"]
    hashed = {RULES_HASH: config_map["data"]["hash"]}
    [update] = F["rule_updates"]([policy_copy()], config_map)
    assert update == {"namespace": "ns", "name": f"osac-sg-{SG}", "patch": [
        {"op": "replace", "path": "/metadata/resourceVersion", "value": "7"},
        {"op": "add", "path": "/metadata/annotations", "value": {"k8s.v1.cni.cncf.io/policy-for": "ns/x", **hashed}},
        {"op": "add", "path": "/spec/egress", "value": []},
        {"op": "add", "path": "/spec/ingress", "value": ingress}]}
    current = policy_copy(**hashed)
    current["spec"].update(ingress=ingress, egress=[])
    assert F["rule_updates"]([current], config_map) == []


@pytest.mark.parametrize("change", [{"spec": {"egress": [{}]}}, {"metadata": {"annotations": None}}])
def test_a_copy_that_differs_in_rules_or_hash_only_is_written(change: dict) -> None:
    config_map = rules_map()
    current = policy_copy(**{RULES_HASH: config_map["data"]["hash"]})
    current["spec"].update(ingress=F["rules"](WEB)["ingress"], egress=[])
    [[section, fields]] = change.items()
    current[section].update(fields)
    assert [u["namespace"] for u in F["rule_updates"]([current], config_map)] == ["ns"]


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


# ---------------------------------------- objects of a VirtualNetwork and Subnet

L2VNI, POLICY, NETWORK = "L2VNI", "NodeNetworkConfigurationPolicy", "ClusterUserDefinedNetwork"
NAME = f"osac-sn-{SUBNET_A}"
VM_NODES = {"kubevirt.io/schedulable": "true"}


def objects(task: str = "create_subnet", **overrides) -> dict:
    plan = F["plan"](job(task, **overrides))
    assert plan["error"] is None
    return plan["objects"]


def on_cluster(wanted: dict, **metadata) -> dict:
    live = copy.deepcopy(wanted)
    live["metadata"].update({"uid": "u1", "resourceVersion": "7", **metadata})
    return live


def found(task: str = "create_subnet") -> tuple[dict, dict]:
    wanted = objects(task)
    return wanted, {kind: on_cluster(o) for kind, o in wanted.items()}


def test_the_l3vni_joins_the_ip_vrf_of_the_virtual_network() -> None:
    l3vni = objects("create_virtual_network")["L3VNI"]
    assert (l3vni["metadata"]["name"], l3vni["metadata"]["namespace"]) == (f"osac-vn-{VN}", "openperouter-system")
    assert l3vni["spec"] == {"nodeSelector": {"matchLabels": VM_NODES}, "vrf": "osac-20100", "vni": 20100,
                             "exportRTs": ["0:20100"], "importRTs": ["0:20100"]}


def test_a_dhcp_subnet_gets_a_gateway_a_bridge_mapping_and_ipam() -> None:
    wanted = objects()
    assert list(wanted) == [L2VNI, POLICY, NETWORK]
    assert {o["metadata"]["name"] for o in wanted.values()} == {NAME}
    assert wanted[L2VNI]["spec"] == {
        "nodeSelector": {"matchLabels": VM_NODES}, "vni": 10100, "gatewayIPs": ["10.0.1.1/24"],
        "routingDomain": {"type": "L3VNI", "l3vni": {"name": f"osac-vn-{VN}"}},
        "hostMaster": {"type": "OVSBridge", "ovsBridge": {"lifecycle": "Managed"}}}
    assert wanted[POLICY]["spec"] == {"nodeSelector": VM_NODES, "desiredState": {"ovn": {"bridge-mappings": [
        {"localnet": NAME, "bridge": "br-hs-10100", "state": "present"}]}}}
    assert wanted[NETWORK]["spec"] == {
        "namespaceSelector": {"matchLabels": {f"subnet.osac.openshift.io/{SUBNET_A}": "true"}},
        "network": {"topology": "Localnet", "localnet": {
            "role": "Secondary", "physicalNetworkName": NAME, "mtu": 1500,
            "ipam": {"mode": "Enabled", "lifecycle": "Persistent"},
            "subnets": ["10.0.1.0/24"], "excludeSubnets": ["10.0.1.1/32", "10.0.1.192/26"]}}}


def test_a_static_subnet_has_a_gateway_and_no_ipam() -> None:
    wanted = objects(vm_services={"dhcp": "none", "default_route": False}, ipam={"gateway_ipv4": "10.0.1.1"})
    assert wanted[L2VNI]["spec"]["gatewayIPs"] == ["10.0.1.1/24"]
    assert wanted[NETWORK]["spec"]["network"]["localnet"] == {
        "role": "Secondary", "physicalNetworkName": NAME, "mtu": 1500, "ipam": {"mode": "Disabled"}}


@pytest.mark.parametrize("task,kind,owner", [("create_virtual_network", "VirtualNetwork", VN), ("create_subnet", "Subnet", SUBNET_A),
    ("create_security_group", "SecurityGroup", SG)])
def test_every_object_names_its_owner(task: str, kind: str, owner: str) -> None:
    for wanted in objects(task).values():
        assert wanted["metadata"]["labels"] == {
            "osac.openshift.io/owner-kind": kind.lower(), "osac.openshift.io/owner-id": owner, "osac.openshift.io/tenant": TENANT,
            "osac.openshift.io/virtualnetwork-id": VN, "osac.openshift.io/k8s-manager": "openperouter_evpn"}
        assert wanted["metadata"]["annotations"] == {
            "osac.openshift.io/tenant": TENANT, "osac.openshift.io/owner-reference": f"{kind}/{kind.lower()}"}


def test_a_delete_knows_the_objects_without_vnis() -> None:
    wanted = objects("delete_subnet", network_segment=None, ipam=None)
    assert wanted[POLICY]["spec"]["desiredState"] == {"ovn": {"bridge-mappings": [{"localnet": NAME, "state": "absent"}]}}
    assert "spec" not in wanted[L2VNI] and "spec" not in wanted[NETWORK]
    assert [o["metadata"] for o in wanted.values()] == [o["metadata"] for o in objects().values()]
    vn = snapshot("VirtualNetwork")
    assert "spec" not in objects("delete_virtual_network", resource=vn)["L3VNI"]


@pytest.mark.parametrize("overrides,word", [
    ({"resource": snapshot("Subnet", spec={"ipv4Cidr": "10.0.1.1/24"})}, "ipv4Cidr"),
    ({"resource": snapshot("Subnet", spec={"ipv4Cidr": 5})}, "ipv4Cidr"),
    ({"resource": snapshot("Subnet")}, "resource.spec"),
    ({"resource": snapshot("Subnet", metadata={})}, "resource.metadata.name"),
    ({"ipam": None}, "ipam"),
    ({"ipam": {"gateway_ipv4": "fd00::1"}}, "gateway_ipv4"),
    ({"ipam": {"gateway_ipv4": "10.0.2.1"}}, "gateway_ipv4"),
    ({"ipam": {"gateway_ipv4": "10.0.1.1"}}, "overlay_ipv4_cidrs"),
    ({"ipam": {"gateway_ipv4": "10.0.1.1", "overlay_ipv4_cidrs": []}}, "overlay_ipv4_cidrs"),
    ({"ipam": {"gateway_ipv4": "10.0.1.1", "overlay_ipv4_cidrs": ["10.0.0.0/16"]}}, "overlay_ipv4_cidrs"),
])
def test_an_invalid_address_layout_is_final(overrides: dict, word: str) -> None:
    assert word in plan_error("create_subnet", **overrides)


def test_a_layout_over_the_ovn_kubernetes_limit_is_final() -> None:
    assert "at most 25" in plan_error("create_subnet", ipam={"gateway_ipv4": "10.0.1.1", "overlay_ipv4_cidrs": alternating(25)})


# ------------------------------------------------- ownership, drift and restore


@pytest.mark.parametrize("change,owned", [
    ({}, True),
    ({"tenant": None, "virtualnetwork-id": None, "k8s-manager": None}, True),
    ({"owner-id": None}, False),
    ({"owner-kind": "virtualnetwork"}, False),
    ({"tenant": "other"}, False),
    ({"k8s-manager": "cudn_evpn"}, False),
])
def test_an_object_is_owned_unless_a_label_says_otherwise(change: dict, owned: bool) -> None:
    wanted = objects()[NETWORK]
    labels = {**wanted["metadata"]["labels"], **{f"osac.openshift.io/{k}": v for k, v in change.items()}}
    live = on_cluster(wanted, labels={k: v for k, v in labels.items() if v is not None})
    assert F["owned"](live, wanted) is owned


def test_a_missing_or_unlabelled_object_is_not_owned() -> None:
    wanted = objects()[NETWORK]
    for live in (None, {}, {"metadata": {"name": NAME}}):
        assert F["owned"](live, wanted) is False


def test_a_policy_of_another_manager_is_named() -> None:
    wanted = objects()[L2VNI]
    owner = {k: wanted["metadata"]["labels"][k] for k in ("osac.openshift.io/owner-kind", "osac.openshift.io/owner-id")}
    ours = {"metadata": {"namespace": "n", "name": "ours", "labels": owner}}
    other = {"metadata": {"namespace": "n", "name": "other", "labels": {**owner, "osac.openshift.io/k8s-manager": "cudn_evpn"}}}
    assert F["foreign"]([ours], wanted) is None
    assert F["foreign"]([ours, other], wanted) == {
        "message": f"MultiNetworkPolicy n/other exists and is not owned by Subnet {SUBNET_A}", "retryable": False}


def test_live_reports_what_exists_what_is_served_and_what_is_foreign() -> None:
    wanted = objects()
    results = [{"resources": [on_cluster(wanted[L2VNI])], "api_found": True}, {"resources": [], "api_found": False},
               {"resources": [], "api_found": True}]
    live = F["live"](results, wanted)
    assert live["error"] is None
    assert (live["found"][L2VNI]["metadata"]["uid"], live["found"][POLICY], live["served"][POLICY]) == ("u1", None, False)
    results[2]["resources"] = [{"metadata": {"name": NAME}}]
    assert F["live"](results, wanted)["error"] == {
        "message": f"ClusterUserDefinedNetwork {NAME} exists and is not owned by Subnet {SUBNET_A}", "retryable": False}


def test_missing_objects_are_created_and_matching_ones_left_alone() -> None:
    wanted, live = found()
    assert F["changes"](wanted, live) == {"error": None, "create": [], "restore": []}
    live[POLICY] = None
    assert F["changes"](wanted, live)["create"] == [wanted[POLICY]]


def test_defaults_of_the_api_server_are_no_drift() -> None:
    wanted, live = found()
    live[L2VNI]["spec"]["vxlanPort"] = 4789
    live[NETWORK]["spec"]["network"]["localnet"]["macSecurity"] = "Enabled"
    assert F["changes"](wanted, live)["error"] is None


@pytest.mark.parametrize("task,kind,path,value", [
    *(("create_virtual_network", "L3VNI", path, value) for path, value in (
        ("vni", 1), ("vrf", "x"), ("exportRTs", []), ("importRTs", ["0:1"]), ("nodeSelector", None))),
    *(("create_subnet", L2VNI, path, value) for path, value in (
        ("vni", 1), ("routingDomain", None), ("gatewayIPs", ["10.0.1.2/24"]), ("hostMaster", None), ("nodeSelector", {}))),
    ("create_subnet", POLICY, "nodeSelector", {}),
    ("create_subnet", POLICY, "desiredState", {"ovn": {"bridge-mappings": []}}),
    ("create_subnet", NETWORK, "network.topology", "Layer2"),
    *(("create_subnet", NETWORK, f"network.localnet.{path}", value) for path, value in (
        ("role", "Primary"), ("physicalNetworkName", "x"), ("subnets", None), ("excludeSubnets", ["10.0.1.1/32"]),
        ("ipam.mode", "Disabled"), ("ipam.lifecycle", None), ("mtu", 1400))),
])
def test_an_owned_object_that_differs_is_final_and_names_the_field(task: str, kind: str, path: str, value) -> None:
    wanted, live = found(task)
    *parents, key = path.split(".")
    target = live[kind]["spec"]
    for parent in parents:
        target = target[parent]
    target[key] = value
    changes = F["changes"](wanted, live)
    assert changes["error"]["retryable"] is False
    assert f"{kind} {wanted[kind]['metadata']['name']} ({path})" in changes["error"]["message"]
    assert (changes["create"], changes["restore"]) == ([], [])


def test_an_object_being_deleted_is_retried_unless_another_one_drifted() -> None:
    wanted, live = found()
    live[NETWORK]["metadata"]["deletionTimestamp"] = "2026-01-01T00:00:00Z"
    assert F["changes"](wanted, live)["error"] == {
        "message": f"ClusterUserDefinedNetwork {NAME} is still being deleted", "retryable": True}
    live[L2VNI]["spec"]["vni"] = 1
    assert F["changes"](wanted, live)["error"]["retryable"] is False


def test_metadata_and_the_selector_are_restored_and_foreign_keys_kept() -> None:
    wanted, live = found()
    live[NETWORK]["metadata"]["labels"].pop("osac.openshift.io/tenant")
    live[NETWORK]["metadata"]["labels"]["other"] = "kept"
    live[NETWORK]["metadata"]["annotations"] = None
    live[NETWORK]["spec"]["namespaceSelector"] = {"matchLabels": {"x": "y"}}
    [restore] = F["changes"](wanted, live)["restore"]
    assert restore["wanted"] == wanted[NETWORK]
    assert restore["patch"] == [
        {"op": "test", "path": "/metadata/resourceVersion", "value": "7"},
        {"op": "add", "path": "/metadata/labels", "value": {**wanted[NETWORK]["metadata"]["labels"], "other": "kept"}},
        {"op": "add", "path": "/metadata/annotations", "value": wanted[NETWORK]["metadata"]["annotations"]},
        {"op": "add", "path": "/spec/namespaceSelector", "value": wanted[NETWORK]["spec"]["namespaceSelector"]}]


def test_a_mapping_is_removed_once() -> None:
    live, absent = on_cluster(objects()[POLICY]), objects("delete_subnet")[POLICY]
    assert F["unmap"](live, absent) == [
        {"op": "test", "path": "/metadata/uid", "value": "u1"},
        {"op": "add", "path": "/spec/nodeSelector", "value": VM_NODES},
        {"op": "add", "path": "/spec/desiredState", "value": absent["spec"]["desiredState"]}]
    assert F["unmap"](on_cluster(absent), absent) == []


# ------------------------------------------------------------------- readiness


def conditions(*items: tuple) -> dict:
    return {"conditions": [{"type": t, "status": s, "message": m} for t, s, m in items]}


@pytest.mark.parametrize("status,message", [
    (conditions(("NetworkCreated", "True", "")), None),
    (conditions(("NetworkCreated", "True", ""), ("NetworkAllocationSucceeded", "True", "")), None),
    (conditions(("NetworkCreated", "True", ""), ("NetworkAllocationSucceeded", "False", "no\n range")), "no range"),
    (conditions(("NetworkCreated", "False", "bad")), "bad"),
    ({}, "no message"),
])
def test_the_network_is_ready_once_it_is_created(status: dict, message: str | None) -> None:
    state = F["network_state"]([{"status": status}], objects()[NETWORK])
    assert state["done"] is (message is None)
    assert state["error"] == (message and {"message": f"ClusterUserDefinedNetwork {NAME} is not ready: {message}", "retryable": True})


def enactment(name: str, generation: int, *items: tuple) -> dict:
    return {"metadata": {"labels": {"nmstate.io/node": name}}, "status": {"policyGeneration": generation, **conditions(*items)}}


OK = ("Available", "True", "")
NODES = [{"metadata": {"name": "b"}}, {"metadata": {"name": "a"}}]


@pytest.mark.parametrize("policy,enactments,done,message", [
    ([OK], [enactment("a", 2, OK), enactment("b", 2, OK)], True, None),
    # Available of the previous generation, and a node without an enactment.
    ([OK], [enactment("a", 2, OK), enactment("b", 1, OK)], True, "is not applied: node b"),
    ([OK], [], True, "is not applied: node a, b"),
    ([OK], [enactment("a", 2, OK), enactment("b", 2, ("Available", "False", ""))], True, "is not applied: node b"),
    ([("Available", "False", "")], [enactment("a", 2, OK), enactment("b", 2, OK)], False, "is not applied: the policy is not Available"),
    ([("Degraded", "True", "1/2 failed")], [enactment("a", 2, ("Failing", "True", "node a: bad"))], True, "is Degraded: node a: bad."),
    ([("Degraded", "True", "1/2 failed")], [enactment("a", 1, ("Failing", "True", "old"))], True, "is Degraded: 1/2 failed."),
])
def test_a_policy_is_applied_when_every_node_has_its_generation(policy, enactments, done: bool, message: str | None) -> None:
    live = [{"metadata": {"generation": 2}, "status": conditions(*policy)}]
    state = F["policy_state"](live, objects()[POLICY], enactments, NODES)
    assert state["done"] is done
    if message is None:
        assert state["error"] is None
    else:
        assert state["error"]["retryable"] is True
        assert state["error"]["message"].startswith(f"NodeNetworkConfigurationPolicy {NAME} {message}")


def node_state(name: str, *interfaces: tuple) -> dict:
    return {"metadata": {"name": name}, "status": {"currentState": {"interfaces": [{"name": n, "type": t} for n, t in interfaces]}}}


BRIDGE = ("br-hs-10100", "ovs-bridge")


@pytest.mark.parametrize("states,missing", [
    ([node_state("a", BRIDGE), node_state("b", ("eth0", "ethernet"), BRIDGE)], ""),
    ([node_state("a", BRIDGE), node_state("b", ("br-hs-10100", "ovs-interface"), ("br-hs-10101", "ovs-bridge"))], "b"),
    ([node_state("b", BRIDGE), {"metadata": {"name": "a"}}], "a"),
    ([], "a, b"),
])
def test_the_bridge_must_exist_on_every_node(states: list, missing: str) -> None:
    state = F["bridge_state"](states, NODES, objects()[L2VNI])
    assert state == ({"done": False, "error": {
        "message": f"L2VNI {NAME} is not ready: OpenPERouter has not created the bridge br-hs-10100 on node {missing}",
        "retryable": True}} if missing else {"done": True, "error": None})


def test_a_policy_that_is_gone_is_not_applied() -> None:
    state = F["policy_state"]([], objects()[POLICY], [], NODES)
    assert (state["done"], state["error"]["retryable"]) == (False, True)


@pytest.mark.parametrize("items,failed", [
    ([("Failing", "True", "gave up"), ("Progressing", "False", "")], "gave up"),
    ([("Failing", "True", "retrying"), ("Progressing", "True", "")], ""),
    ([("Aborted", "True", "another node failed")], "another node failed"),
])
def test_only_a_node_that_gave_up_ends_the_wait(items: list, failed: str) -> None:
    progress = F["enactments"]([enactment("a", 2, *items)], [{"metadata": {"generation": 2}}], NODES)
    assert progress == {"pending": ["a", "b"], "failed": failed}


def failure(reason: str, kind: str = L2VNI, name: str = NAME) -> dict:
    return {"kind": kind, "name": name, "reason": reason, "message": "vni in use"}


@pytest.mark.parametrize("failed,done,retryable,message", [
    ([], True, None, ""),
    ([failure("ValidationFailed", name="osac-sn-other"), failure("ValidationFailed", kind="L3VNI")], True, None, ""),
    ([failure("DependencyFailed")], False, True, "node b reports DependencyFailed: vni in use"),
    ([failure("DependencyFailed"), failure("ValidationFailed")], True, False, "node b reports ValidationFailed: vni in use"),
])
def test_a_vni_is_ready_when_no_node_reports_it(failed: list, done: bool, retryable: bool | None, message: str) -> None:
    state = F["router_state"]([router_status("a"), router_status("b", failed=failed)], NODES, objects()[L2VNI])
    assert state["done"] is done
    assert (state["error"] or {}).get("retryable") is retryable
    assert message in (state["error"] or {"message": ""})["message"]


def test_a_node_without_a_router_status_is_waited_for() -> None:
    state = F["router_state"]([router_status("a")], NODES, objects()[L2VNI])
    assert state["done"] is False
    assert "node b has no RouterNodeConfigurationStatus" in state["error"]["message"]


def test_a_node_that_applies_nothing_is_waited_for() -> None:
    broken = router_status("b", "False", "ConfigurationFailed")
    broken["status"]["conditions"][1]["message"] = "failed to setup underlay: link not found"
    state = F["router_state"]([router_status("a"), broken], NODES, objects()[L2VNI])
    assert state["done"] is False
    assert state["error"]["retryable"] is True
    assert "node b reports ConfigurationFailed: failed to setup underlay: link not found" in state["error"]["message"]


@pytest.mark.parametrize("failed", [
    None,
    [{"kind": "Underlay", "name": "u", "reason": "ValidationFailed", "message": "bad underlay"}],
    [failure("ValidationFailed", name="osac-sn-other"),
     {"kind": "Underlay", "name": "u", "reason": "ValidationFailed", "message": "bad underlay"}],
])
def test_an_underlay_that_fails_during_the_wait_is_waited_for(failed: list | None) -> None:
    broken = router_status("b", "False", "UnderlayFailed", failed)
    state = F["router_state"]([router_status("a"), broken], NODES, objects()[L2VNI])
    assert state["done"] is False
    assert state["error"]["retryable"] is True
    assert ("node b reports ValidationFailed: bad underlay" if failed else "node b reports UnderlayFailed") in state["error"]["message"]


def test_the_failure_of_another_vni_does_not_hold_this_one() -> None:
    other = router_status("b", "False", "ConfigurationFailed", [failure("ValidationFailed", name="osac-sn-other")])
    assert F["router_state"]([router_status("a"), other], NODES, objects()[L2VNI]) == {"done": True, "error": None}


def test_a_final_error_is_reported_before_a_retryable_one() -> None:
    ready, retry, final = ({"error": e} for e in (None, {"message": "r", "retryable": True}, {"message": "f", "retryable": False}))
    assert F["first_error"]([ready, retry, final]) == final["error"]
    assert F["first_error"]([ready, retry]) == retry["error"]
    assert F["first_error"]([ready]) is None


# ---------------------------------------------------------------- attachments

APPLY, DETACH = "apply_network_attachment", "delete_network_attachment"
ATTACHED, POLICY_FOR = "osac.openshift.io/attached-compute-instances", "k8s.v1.cni.cncf.io/policy-for"
OWNER_REF = "osac.openshift.io/owner-reference"
BASELINE, COPY = f"osac-baseline-deny-{SUBNET_A}", f"osac-sg-{SG}"
EXPOSE = f"subnet.osac.openshift.io/{SUBNET_A}"
CUDN = {"metadata": {"annotations": {OWNER_REF: "Subnet/subnet", "other": "x"}}}
LIMITS = {"conflict_retries": 5, "gone_retries": 60, "gone_delay": 10}


def attachment(**changes) -> dict:
    return {**job(APPLY)["network_attachment"], **changes}


def attach_plan(task: str = APPLY, vm: str = VM1, **overrides) -> dict:
    plan = F["plan"](job(task, target={"kind": "ComputeInstance", "id": vm}, **overrides))
    assert plan["error"] is None
    return plan


def rules_source() -> dict:
    return on_cluster(rules_map())


def change(policies: list, task: str = APPLY, vm: str = VM1, group: str = "", source: dict | None = None) -> dict:
    if source is None and task == APPLY:
        source = rules_source() if group else CUDN
    return F["policy_change"](policies, attach_plan(task, vm), group, source)


def shared(*vms: str) -> list[dict]:
    """The baseline deny and the copy after these VMs were bound."""
    policies: list[dict] = []
    for group in ("", SG):
        for vm in vms:
            written = change(policies, vm=vm, group=group)
            live = policies.pop() if written["step"] == "patch" else None
            policies.append(patched(live, written["patch"]) if live else on_cluster(written["policy"]))
    return policies


def patched(live: dict, patch: list[dict]) -> dict:
    live = copy.deepcopy(live)
    for op in patch:
        *parents, key = [k.replace("~1", "/") for k in op["path"].split("/")[1:]]
        target = live
        for parent in parents:
            target = target[parent]
        target[key] = op["value"]
    return live


@pytest.mark.parametrize("changes", [{"interface": {"type": "physical", "name": "eth1"}}, {"interface": None},
                                     {"vm_namespace": None}, {"vm_namespace": ""}])
def test_only_a_secondary_vm_interface_is_attached(changes: dict) -> None:
    assert "attaches only secondary VM interfaces" in plan_error(APPLY, network_attachment=attachment(**changes))


@pytest.mark.parametrize("overrides,word", [
    ({"network_attachment": attachment(subnet="a")}, "network_attachment.subnet"),
    ({"network_attachment": attachment(security_group_ids=[])}, "security_group_ids"),
    ({"network_attachment": attachment(security_group_ids=SG)}, "security_group_ids"),
    ({"network_attachment": attachment(security_group_ids=[SG, "x"])}, "security_group_ids"),
    ({"network_attachment": attachment(vm_namespace="../a")}, "vm_namespace"),
    ({"target": {"kind": "BareMetalInstance", "id": VM1}}, "target.kind"),
    ({"target": None}, "target"),
])
@pytest.mark.parametrize("task", [APPLY, DETACH])
def test_an_invalid_attachment_is_final(task: str, overrides: dict, word: str) -> None:
    assert word in plan_error(task, **overrides)


@pytest.mark.parametrize("network_attachment", [None, attachment(vm_namespace=None)])
def test_the_delete_of_a_refused_attachment_has_nothing_to_remove(network_attachment: dict | None) -> None:
    plan = F["plan"](job(DETACH, network_attachment=network_attachment, target=None))
    assert (plan["error"], plan["vm_namespace"]) == (None, "")
    assert "objects" not in plan


def test_an_attachment_needs_the_three_objects_of_its_subnet() -> None:
    needed = attach_plan()["objects"]
    assert {kind: o["metadata"]["name"] for kind, o in needed.items()} == dict.fromkeys((L2VNI, POLICY, NETWORK), NAME)
    assert all(F["owned"](on_cluster(o), needed[kind]) for kind, o in objects().items())


@pytest.mark.parametrize("namespaces,retryable", [
    ([], True),
    ([{"metadata": {"labels": {"osac.openshift.io/tenant": TENANT}, "deletionTimestamp": "t"}}], True),
    ([{"metadata": {"labels": {"osac.openshift.io/tenant": VN}}}], False),
    ([{"metadata": {"name": NS}}], False),
])
def test_the_namespace_must_exist_and_be_the_tenants(namespaces: list, retryable: bool) -> None:
    error = F["namespace_error"](namespaces, attach_plan())
    assert error["retryable"] is retryable and NS in error["message"]
    assert F["namespace_error"]([{"metadata": {"labels": {"osac.openshift.io/tenant": TENANT}}}], attach_plan()) is None


def test_the_first_vm_creates_a_baseline_that_denies_everything() -> None:
    created = change([])
    assert (created["error"], created["step"]) == (None, "create")
    policy = created["policy"]
    assert (policy["metadata"]["name"], policy["metadata"]["namespace"]) == (BASELINE, NS)
    assert policy["metadata"]["labels"] == {
        "osac.openshift.io/owner-kind": "subnet", "osac.openshift.io/owner-id": SUBNET_A, "osac.openshift.io/tenant": TENANT,
        "osac.openshift.io/virtualnetwork-id": VN, "osac.openshift.io/k8s-manager": "openperouter_evpn"}
    assert policy["metadata"]["annotations"] == {
        "osac.openshift.io/tenant": TENANT, OWNER_REF: "Subnet/subnet", POLICY_FOR: f"{NS}/{NAME}", ATTACHED: VM1}
    assert policy["spec"] == {"podSelector": {}, "policyTypes": ["Ingress", "Egress"], "ingress": [], "egress": []}


def test_the_first_vm_of_a_group_creates_its_copy() -> None:
    created = change([on_cluster(change([])["policy"])], group=SG)
    policy = created["policy"]
    assert (created["step"], policy["metadata"]["name"]) == ("create", COPY)
    assert policy["metadata"]["annotations"] == {
        "osac.openshift.io/tenant": TENANT, OWNER_REF: "SecurityGroup/securitygroup", POLICY_FOR: f"{NS}/{NAME}",
        RULES_HASH: rules_map()["data"]["hash"]}
    assert policy["spec"] == {
        "podSelector": {"matchExpressions": [{"key": "osac.openshift.io/compute-instance-id", "operator": "In", "values": [VM1]}]},
        "policyTypes": ["Ingress", "Egress"], "ingress": F["rules"](WEB)["ingress"], "egress": []}


def test_another_vm_is_added_to_the_version_that_was_read() -> None:
    baseline_deny, group = shared(VM1)
    added = change([baseline_deny, group], vm=VM2)
    assert added["step"] == "patch"
    assert added["patch"][0] == {"op": "replace", "path": "/metadata/resourceVersion", "value": "7"}
    assert patched(baseline_deny, added["patch"])["metadata"]["annotations"][ATTACHED] == f"{VM1},{VM2}"
    [_, group] = shared(VM1, VM2)
    assert group["spec"]["podSelector"]["matchExpressions"][0]["values"] == [VM1, VM2]


@pytest.mark.parametrize("group", ["", SG])
def test_a_bind_that_is_in_place_writes_nothing(group: str) -> None:
    assert change(shared(VM1, VM2), group=group)["step"] == "none"


@pytest.mark.parametrize("group,spec", [("", {"egress": [{}]}), ("", {"podSelector": {"matchLabels": {"a": "b"}}}),
                                        (SG, {"ingress": [{}]}), (SG, {"policyTypes": ["Ingress"]})])
def test_a_bind_repairs_a_policy_that_allows_something_else(group: str, spec: dict) -> None:
    policies = shared(VM1)
    live = policies[bool(group)]
    wanted = copy.deepcopy(live["spec"])
    live["spec"].update(spec)
    assert patched(live, change(policies, group=group)["patch"])["spec"] == wanted


def test_a_copy_gets_rules_that_changed_after_it_was_made() -> None:
    policies = shared(VM1)
    source = on_cluster(rules_map({"egressRules": [{"protocol": "all", "destinationCidr": "0.0.0.0/0"}]}))
    copied = patched(policies[1], change(policies, group=SG, source=source)["patch"])
    assert (copied["spec"]["ingress"], copied["spec"]["egress"]) == ([], [{"to": [{"ipBlock": {"cidr": "0.0.0.0/0"}}]}])
    assert copied["metadata"]["annotations"][RULES_HASH] == source["data"]["hash"]


@pytest.mark.parametrize("source,retryable,word", [
    ({}, True, "is missing"), ({"metadata": {}, "data": {}}, True, "is missing"),
    ({"metadata": {"labels": {}}, "data": {"rules": "{}", "hash": "h"}}, False, "is not owned by"),
])
def test_a_group_needs_its_own_rules(source: dict, retryable: bool, word: str) -> None:
    error = change([], group=SG, source=source)["error"]
    assert error["retryable"] is retryable and word in error["message"] and f"SecurityGroup {SG}" in error["message"]


def test_the_rules_of_a_group_in_another_network_are_not_used() -> None:
    source = rules_source()
    source["metadata"]["labels"]["osac.openshift.io/virtualnetwork-id"] = VN2
    assert change([], group=SG, source=source)["error"]["retryable"] is False


@pytest.mark.parametrize("task", [APPLY, DETACH])
@pytest.mark.parametrize("group,name,owner", [("", BASELINE, f"Subnet {SUBNET_A}"), (SG, COPY, f"SecurityGroup {SG}")])
def test_a_policy_of_someone_else_is_final(task: str, group: str, name: str, owner: str) -> None:
    stranger = {"metadata": {"name": name, "namespace": NS}}
    assert change([stranger], task, group=group)["error"] == {
        "message": f"MultiNetworkPolicy {NS}/{name} exists and is not owned by {owner}", "retryable": False}


def test_a_vm_is_not_added_to_a_policy_being_deleted_but_removed_from_it() -> None:
    policies = shared(VM1)
    policies[0]["metadata"]["deletionTimestamp"] = "t"
    assert change(policies, vm=VM2)["error"]["retryable"] is True
    assert change(policies, DETACH)["step"] == "patch"


def test_an_unbind_keeps_the_rules_and_the_other_vms() -> None:
    policies = shared(VM1, VM2)
    policies[0] = patched(policies[0], change(policies, DETACH)["patch"])
    assert policies[0]["metadata"]["annotations"][ATTACHED] == VM2
    left = change(policies, DETACH, group=SG)
    assert {op["path"] for op in left["patch"]} == {"/metadata/resourceVersion", "/spec/podSelector"}
    assert patched(policies[1], left["patch"])["spec"]["podSelector"]["matchExpressions"][0]["values"] == [VM2]


def test_the_last_unbind_empties_the_baseline_and_deletes_the_copy() -> None:
    policies = shared(VM1)
    policies[0] = patched(policies[0], change(policies, DETACH)["patch"])
    assert policies[0]["metadata"]["annotations"][ATTACHED] == ""
    left = change(policies, DETACH, group=SG)
    assert (left["step"], left["version"]) == ("delete", "7")


@pytest.mark.parametrize("group", ["", SG])
def test_an_unbind_of_a_vm_that_is_not_bound_writes_nothing(group: str) -> None:
    assert change([], DETACH, group=group)["step"] == "none"
    assert change(shared(VM2), DETACH, group=group)["step"] == "none"


def test_a_vm_is_unbound_from_every_own_copy_of_the_network() -> None:
    [_, group] = shared(VM1)
    def variant(name: str, **labels) -> dict:
        labels = {**group["metadata"]["labels"], "osac.openshift.io/owner-id": name.removeprefix("osac-sg-"), **labels}
        return {**group, "metadata": {**group["metadata"], "name": name, "labels": labels}}
    policies = [group, variant(f"osac-sg-{SUBNET_B}"), variant(f"osac-sg-{VN}", **{"osac.openshift.io/virtualnetwork-id": VN2}),
                variant(f"osac-sg-{VN2}", **{"osac.openshift.io/k8s-manager": "cudn_evpn"}), {"metadata": {"name": "x"}},
                {"metadata": {"name": "y"}, "spec": group["spec"]}]
    assert F["bound_groups"](policies, attach_plan(DETACH)) == [SUBNET_B, SG]
    assert F["bound_groups"](policies, attach_plan(DETACH, VM2)) == []


def test_the_label_is_removed_whether_or_not_it_is_still_there() -> None:
    path = f"/metadata/labels/subnet.osac.openshift.io~1{SUBNET_A}"
    assert F["expose_patch"](SUBNET_A) == [{"op": "add", "path": path, "value": "true"}]
    assert F["expose_patch"](SUBNET_A, False) == [{"op": "add", "path": path, "value": "true"}, {"op": "remove", "path": path}]


EMPTY = {"annotations": {ATTACHED: ""}}
NAD = {"kind": "NetworkAttachmentDefinition", "metadata": {"name": NAME}}


def withdraw(baseline_metadata: dict | None, labels: dict | None, nad: dict | None, history: list | None = None) -> dict:
    deny = None if baseline_metadata is None else {
        "kind": "MultiNetworkPolicy", "metadata": {**shared(VM1)[0]["metadata"], **baseline_metadata}}
    found_objects = (deny, None if labels is None else {"metadata": {"labels": labels}}, nad)
    results = [{"resources": [o] if o else []} for o in found_objects]
    return F["withdrawal"](results, attach_plan(DETACH), history or [], LIMITS)


@pytest.mark.parametrize("baseline_metadata,labels,nad,step", [
    ({}, {EXPOSE: "true"}, NAD, "done"),
    ({}, {}, None, "label"),
    ({}, {EXPOSE: "false"}, None, "label"),
    ({}, {}, NAD, "label"),
    (EMPTY, {EXPOSE: "true"}, NAD, "unlabel"),
    (None, {EXPOSE: "true"}, None, "unlabel"),
    (EMPTY, {}, NAD, "wait"),
    (None, {}, NAD, "wait"),
    (EMPTY, {}, None, "delete"),
    ({**EMPTY, "deletionTimestamp": "t"}, {}, None, "wait"),
    (None, {}, None, "done"),
    ({"labels": {}}, {}, None, "done"),
    (EMPTY, None, None, "done"),
])
def test_the_network_is_withdrawn_step_by_step_and_kept_for_another_vm(baseline_metadata, labels, nad, step: str) -> None:
    result = withdraw(baseline_metadata, labels, nad)
    assert (result["error"], result["step"], result["version"]) == (None, step, "7" if step == "delete" else "")


def test_the_withdrawal_ends_with_a_retryable_error() -> None:
    assert withdraw(EMPTY, {}, NAD, ["wait"] * 59)["error"] is None
    assert withdraw(EMPTY, {}, NAD, ["wait"] * 60)["error"] == {
        "message": f"NetworkAttachmentDefinition {NAME} is not gone after 600 seconds", "retryable": True}
    held = {**EMPTY, "deletionTimestamp": "t"}
    assert withdraw(held, {}, None, ["wait"] * 60)["error"]["message"] == f"MultiNetworkPolicy {BASELINE} is not gone after 600 seconds"
    assert withdraw(EMPTY, {}, None, ["delete"] * 5)["error"] is None
    error = withdraw(EMPTY, {}, None, ["unlabel", *["delete"] * 6])["error"]
    assert error["retryable"] is True and "at each of 6 attempts" in error["message"]


# ----------------------------------------------------------------- role files


def test_the_waits_are_five_and_ten_minutes() -> None:
    role_vars = yaml.safe_load((ROLE / "vars/main.yml").read_text())
    assert [role_vars[f"openperouter_evpn_{k}"] for k in ("ready_retries", "ready_delay", "gone_retries", "gone_delay")] == [30, 10, 60, 10]


def test_a_conflict_is_retried_five_times() -> None:
    assert yaml.safe_load((ROLE / "vars/main.yml").read_text())["openperouter_evpn_conflict_retries"] == 5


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
