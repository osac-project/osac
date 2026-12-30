"""Unit tests of the k8s_only Kubernetes Manager's pure logic.

k8s_only is the fabric-less CUDN-based Kubernetes Manager: one namespace,
baseline deny, one plain Layer 2 ClusterUserDefinedNetwork per VirtualNetwork
on the cluster's default transport, and one NetworkPolicy per SecurityGroup.
It shares the CUDN EVPN manager's ownership and policy logic without EVPN
transport, VTEP, VNIs or route targets.
"""

from __future__ import annotations

import copy
import importlib.util
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
ROLE = ROOT / "collections/ansible_collections/osac/templates/roles/k8s_only"
FILTER = ROOT / "collections/ansible_collections/osac/templates/plugins/filter/cudn.py"

_spec = importlib.util.spec_from_file_location("cudn_filter", FILTER)
assert _spec and _spec.loader
ce = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(ce)

TENANT = "5d6a0f1e-2b3c-4d5e-8f90-a1b2c3d4e5f6"
VN = "3f1c9a2e-7b4d-4e8a-9c6f-0d2e4b6a8c10"
SUBNET = "8a2b4c6d-1e3f-4a5b-9c7d-2e4f6a8b0c12"
SUBNET2 = "1b2c3d4e-5f60-4a7b-8c9d-0e1f2a3b4c5d"
SG = "7b6a5c4d-3e2f-4a1b-9c8d-7e6f5a4b3c2d"
SG2 = "6a5b4c3d-2e1f-4a0b-9c8d-7e6f5a4b3c2e"
POOL = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
EIP = "2b3c4d5e-6f70-4a8b-9c0d-1e2f3a4b5c6d"
EIPA = "4d5e6f70-8a9b-4c5d-8e6f-7a8b9c0d1e2f"
VM = "9c8b7a6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
VM2 = "0f1e2d3c-4b5a-4968-8776-655443322110"
MANAGER = {"name": "k8s_only", "type": "kubernetes", "ansible_role": "osac.templates.k8s_only"}
IPAM = {
    "gateway_ipv4": "10.0.1.1",
    "overlay_ipv4_cidrs": ["10.0.1.0/25", "10.0.1.128/26"],
    "physical_ipv4_cidrs": ["10.0.1.192/26"],
    "lb_vip_ipv4_cidrs": [],
}


def snapshot(kind: str, api_id: str, spec: dict | None = None, name: str | None = None) -> dict:
    return {
        "apiVersion": "osac.openshift.io/v1alpha1",
        "kind": kind,
        "id": api_id,
        "metadata": {"name": name or f"{kind.lower()}-{api_id[:8]}", "namespace": "osac-networking",
                     "uid": "0e9d8c7b-6a5f-4e3d-8c2b-1a0f9e8d7c6b", "generation": 1},
        "spec": spec if spec is not None else {},
    }


VN_SNAP = snapshot("VirtualNetwork", VN, {"ipv4Cidr": "10.0.0.0/16"}, "vn-a")


def job(task: str, **overrides) -> dict:
    """The osac_job_vars of one k8s_only task, as the operator builds them.

    A k8s_only NetworkClass has no fabric manager, so there is no
    network_segment and no VirtualNetwork l3Vni.
    """
    base: dict = {"manager": MANAGER, "task": task, "tenant": TENANT}
    if task in ("create_external_ip_pool", "delete_external_ip_pool"):
        # ExternalIPPool is provider-scoped: the operator sends no tenant.
        base.pop("tenant")
        base["resource"] = snapshot(
            "ExternalIPPool", POOL,
            {"cidrs": ["198.51.100.0/24"], "ipFamily": "IPv4"}, "pool-a")
    elif task in ("create_external_ip", "delete_external_ip"):
        base.update(
            resource=snapshot("ExternalIP", EIP, {"pool": POOL}, "eip-a"),
            external_ip_pool=snapshot(
                "ExternalIPPool", POOL,
                {"cidrs": ["198.51.100.0/24"], "ipFamily": "IPv4"}, "pool-a"),
        )
    elif task in ("attach_external_ip", "detach_external_ip"):
        base.update(
            resource=snapshot(
                "ExternalIPAttachment", EIPA,
                {"externalIP": EIP, "computeInstance": VM}, "eipa-a"),
            external_ip={"id": EIP, "address": "198.51.100.10"},
            destination={
                "address": "10.0.1.5",
                "routing_domain": {
                    "type": "tenant_virtual_network",
                    "virtual_network_id": VN,
                    "subnet_id": SUBNET,
                },
            },
            external_ip_protocol_ports=[
                {"protocol": "TCP", "port": 22},
                {"protocol": "TCP", "port": 443},
                {"protocol": "UDP", "port": 53},
            ],
        )
    elif task.endswith("virtual_network"):
        base["resource"] = VN_SNAP
    elif task.endswith("subnet"):
        base.update(resource=snapshot("Subnet", SUBNET, {"ipv4Cidr": "10.0.1.0/24"}, "subnet-a"),
                    virtual_network=VN_SNAP, ipam=IPAM)
    elif task.endswith("security_group"):
        base.update(resource=snapshot("SecurityGroup", SG, {
            "ingressRules": [
                {"protocol": "tcp", "portFrom": 22, "portTo": 22, "sourceCidr": "0.0.0.0/0"},
                {"protocol": "udp", "portFrom": 5000, "portTo": 5100, "sourceCidr": "10.0.1.0/24"},
                {"protocol": "all", "sourceCidr": "10.0.0.0/16"},
            ],
            "egressRules": [{"protocol": "all", "destinationCidr": "0.0.0.0/0"}],
        }, "web"), virtual_network=VN_SNAP)
    else:
        base.update(
            resource=snapshot("NetworkAttachment", VM, {"target": {"kind": "ComputeInstance", "id": VM}, "subnet": SUBNET}),
            target={"kind": "ComputeInstance", "id": VM},
            network_attachment={"subnet": SUBNET, "interface": {"type": "overlay"}, "security_group_ids": [SG]},
            virtual_network=VN_SNAP,
            subnet=snapshot("Subnet", SUBNET, {"ipv4Cidr": "10.0.1.0/24"}, "subnet-a"),
        )
    base.update(overrides)
    return copy.deepcopy(base)


def plan(task: str, **overrides) -> dict:
    result = ce.k8s_only_plan(job(task, **overrides))
    assert result["error"] is None, result["error"]
    return result


def error(task: str, **overrides) -> dict:
    result = ce.k8s_only_plan(job(task, **overrides))
    assert result["error"] is not None
    return result["error"]


# ---------------------------------------------------------------------------
# Every task plans without fabric input
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("task", ce.K8S_ONLY_TASKS)
def test_every_task_plans(task: str) -> None:
    p = plan(task)
    assert p["task"] == task
    assert "vtep_name" not in p


def test_no_fabric_input_is_needed_or_synthesized() -> None:
    plain = plan("create_subnet")["cudn_manifest"]
    with_fabric = plan(
        "create_subnet",
        network_segment={"type": "evpn", "l2_vni": 10100},
        virtual_network={**VN_SNAP, "status": {"l3Vni": 20001}},
    )["cudn_manifest"]
    assert with_fabric == plain


def test_delete_subnet_needs_no_layout() -> None:
    p = plan("delete_subnet", ipam=None)
    assert p["cudn_name"] == f"osac-vn-{VN}" and p["subnet_id"] == SUBNET


def test_external_ip_pool_plans_metallb_resources_without_tenant() -> None:
    p = plan("create_external_ip_pool")
    assert p["tenant"] == ""
    assert p["pool_name"] == "pool-a"
    assert p["pool_namespace"] == "metallb-system"
    assert p["l2_advertisement_name"] == "pool-a-l2adv"
    pool = p["pool_manifest"]
    assert pool["apiVersion"] == "metallb.io/v1beta1"
    assert pool["kind"] == "IPAddressPool"
    assert pool["metadata"]["name"] == "pool-a"
    assert pool["metadata"]["namespace"] == "metallb-system"
    assert pool["metadata"]["labels"][ce.LABEL_OWNER_KIND] == "externalippool"
    assert pool["metadata"]["labels"][ce.LABEL_OWNER_ID] == POOL
    assert pool["metadata"]["labels"][ce.LABEL_MANAGER] == "k8s_only"
    assert pool["spec"] == {
        "autoAssign": False,
        "avoidBuggyIPs": True,
        "addresses": ["198.51.100.0/24"],
    }
    l2 = p["l2_advertisement_manifest"]
    assert l2["apiVersion"] == "metallb.io/v1beta1"
    assert l2["kind"] == "L2Advertisement"
    assert l2["metadata"]["name"] == "pool-a-l2adv"
    assert l2["metadata"]["namespace"] == "metallb-system"
    assert l2["spec"] == {"ipAddressPools": ["pool-a"]}


def test_external_ip_pool_delete_plans_names_only() -> None:
    p = plan("delete_external_ip_pool")
    assert p["pool_name"] == "pool-a"
    assert p["l2_advertisement_name"] == "pool-a-l2adv"
    assert "pool_manifest" not in p
    assert "l2_advertisement_manifest" not in p


@pytest.mark.parametrize("cidrs", [
    [],
    "198.51.100.0/24",
    ["198.51.100.1/24"],
    ["2001:db8::/64"],
    ["198.51.100.0/24", "198.51.100.0/24"],
])
def test_external_ip_pool_rejects_bad_cidrs(cidrs) -> None:
    resource = snapshot("ExternalIPPool", POOL, {"cidrs": cidrs, "ipFamily": "IPv4"}, "pool-a")
    err = error("create_external_ip_pool", resource=resource)
    assert err["retryable"] is False
    assert err["message"].startswith("k8s_only received an invalid task input:")


def test_external_ip_pool_requires_a_name() -> None:
    resource = snapshot("ExternalIPPool", POOL, {"cidrs": ["198.51.100.0/24"]}, "pool-a")
    resource["metadata"]["name"] = ""
    err = error("create_external_ip_pool", resource=resource)
    assert err["retryable"] is False
    assert "resource.metadata.name must be a non-empty string" in err["message"]


def test_external_ip_plans_claim_ownership() -> None:
    p = plan("create_external_ip")
    assert p["pool_id"] == POOL
    assert p["pool_name"] == "pool-a"
    assert p["pool_cidrs"] == ["198.51.100.0/24"]
    assert p["claim_namespace"] == "osac-networking"
    assert p["claim_field_manager"] == f"k8s-only-externalip-{EIP}"
    assert p["claim_labels"][ce.LABEL_OWNER_KIND] == "externalip"
    assert p["claim_labels"][ce.LABEL_OWNER_ID] == EIP
    assert p["claim_labels"][ce.LABEL_MANAGER] == "k8s_only"
    assert p["claim_annotations"][ce.ANNOTATION_OWNER_REFERENCE] == "ExternalIP/eip-a"


def test_external_ip_delete_plans_no_candidates() -> None:
    p = plan("delete_external_ip")
    assert p["claim_namespace"] == "osac-networking"
    assert "pool_cidrs" not in p


def test_external_ip_rejects_a_pool_snapshot_mismatch() -> None:
    other = snapshot("ExternalIPPool", VM, {"cidrs": ["198.51.100.0/24"]}, "pool-b")
    err = error("create_external_ip", external_ip_pool=other)
    assert err["retryable"] is False
    assert "resource.spec.pool must equal external_ip_pool.id" in err["message"]


@pytest.mark.parametrize("metadata", [
    {"name": "eip-a"},
    {"namespace": "osac-networking"},
    {"namespace": "", "name": "eip-a"},
    {"namespace": "osac-networking", "name": ""},
])
def test_external_ip_requires_its_metadata_identity(metadata) -> None:
    resource = snapshot("ExternalIP", EIP, {"pool": POOL}, "eip-a")
    resource["metadata"] = metadata
    err = error("create_external_ip", resource=resource)
    assert err["retryable"] is False
    assert "resource.metadata" in err["message"]


@pytest.mark.parametrize("cidrs", [
    None,
    [],
    "198.51.100.0/24",
    ["198.51.100.0/24", "198.51.100.0/24"],
])
def test_external_ip_rejects_bad_pool_cidrs(cidrs) -> None:
    pool = snapshot("ExternalIPPool", POOL, {"cidrs": cidrs}, "pool-a")
    err = error("create_external_ip", external_ip_pool=pool)
    assert err["retryable"] is False
    assert "external_ip_pool.spec.cidrs" in err["message"]


def _claim(address: str, owner: str = VM) -> dict:
    return {
        "metadata": {"labels": {
            ce.LABEL_OWNER_KIND: "externalip",
            ce.LABEL_OWNER_ID: owner,
        }},
        "data": {"address": address, "pool": POOL, "owner": owner},
    }


def test_claim_candidate_skips_buggy_and_taken_addresses() -> None:
    p = plan("create_external_ip")
    first = ce.k8s_only_claim_candidate(p, [])
    assert first["address"] == "198.51.100.1"
    assert first["claim_name"] == "osac-eip-claim-" + __import__("hashlib").sha256(
        b"198.51.100.1").hexdigest()
    assert first["manifest"]["data"] == {
        "address": "198.51.100.1", "pool": POOL, "owner": EIP,
    }
    assert first["manifest"]["metadata"]["namespace"] == "osac-networking"

    claims = [_claim("198.51.100.1"), _claim("198.51.100.2"), _claim("198.51.100.255")]
    assert ce.k8s_only_claim_candidate(p, claims)["address"] == "198.51.100.3"
    assert ce.k8s_only_claim_candidate(p, [], ["198.51.100.1"])["address"] == "198.51.100.2"


def test_claim_candidate_recovers_only_its_own_claim() -> None:
    p = plan("create_external_ip")
    own = ce.k8s_only_claim_candidate(p, [_claim("198.51.100.7", owner=EIP)])
    assert own == {"address": "198.51.100.7", "recover": True}

    other = _claim("198.51.100.7", owner=VM)
    assert ce.k8s_only_claim_candidate(p, [other])["address"] == "198.51.100.1"


def test_claim_candidate_reports_an_exhausted_pool() -> None:
    p = plan("create_external_ip")
    claims = [_claim(f"198.51.100.{i}") for i in range(1, 255)]
    assert ce.k8s_only_claim_candidate(p, claims) == {}


def test_claim_candidate_validates_its_inputs() -> None:
    p = plan("create_external_ip")
    with pytest.raises(ce._InputError, match="claims must be a list"):
        ce.k8s_only_claim_candidate(p, {})
    with pytest.raises(ce._InputError, match="attempted must be a list of addresses"):
        ce.k8s_only_claim_candidate(p, [], "198.51.100.1")
    with pytest.raises(ce._InputError, match="attempted must be a list of addresses"):
        ce.k8s_only_claim_candidate(p, [], [1])


def test_claim_candidate_ignores_malformed_claims() -> None:
    p = plan("create_external_ip")
    wrong_kind = _claim("198.51.100.1", owner=EIP)
    wrong_kind["metadata"]["labels"][ce.LABEL_OWNER_KIND] = "other"
    wrong_address = _claim("not-an-address", owner=EIP)
    claims = [None, wrong_kind, {**_claim("198.51.100.2"), "data": {"address": 2}}, wrong_address]
    assert ce.k8s_only_claim_candidate(p, claims)["address"] == "198.51.100.1"


# ---------------------------------------------------------------------------
# ExternalIPAttachment Services
# ---------------------------------------------------------------------------


def test_external_ip_attachment_plans_one_service_per_protocol() -> None:
    p = plan("attach_external_ip")
    assert p["service_names"] == [f"osac-eip-{EIP}-tcp", f"osac-eip-{EIP}-udp"]
    tcp, udp = p["service_manifests"]
    assert tcp["metadata"] == {
        "name": f"osac-eip-{EIP}-tcp",
        "namespace": f"osac-vn-{VN}",
        "labels": {
            ce.LABEL_TENANT: TENANT,
            ce.LABEL_OWNER_KIND: "externalipattachment",
            ce.LABEL_OWNER_ID: EIPA,
            ce.LABEL_MANAGER: "k8s_only",
            "osac.openshift.io/externalip": EIP,
            "osac.openshift.io/managed-by": "osac-fulfillment",
        },
        "annotations": {
            ce.ANNOTATION_TENANT: TENANT,
            ce.ANNOTATION_OWNER_REFERENCE: "ExternalIPAttachment/eipa-a",
            "metallb.io/allow-shared-ip": f"osac-eip-{EIP}",
        },
    }
    assert tcp["spec"] == {
        "type": "LoadBalancer",
        "loadBalancerIP": "198.51.100.10",
        "externalTrafficPolicy": "Local",
        "selector": {"osac.openshift.io/compute-instance-id": VM},
        "ports": [
            {"name": "tcp-22", "protocol": "TCP", "port": 22, "targetPort": 22},
            {"name": "tcp-443", "protocol": "TCP", "port": 443, "targetPort": 443},
        ],
    }
    assert udp["metadata"]["name"] == f"osac-eip-{EIP}-udp"
    assert udp["spec"]["ports"] == [
        {"name": "udp-53", "protocol": "UDP", "port": 53, "targetPort": 53},
    ]
    assert udp["spec"]["loadBalancerIP"] == tcp["spec"]["loadBalancerIP"]
    assert udp["metadata"]["annotations"] == tcp["metadata"]["annotations"]


def test_external_ip_attachment_delete_plans_service_names_only() -> None:
    p = plan("detach_external_ip")
    assert p["service_names"] == [f"osac-eip-{EIP}-tcp", f"osac-eip-{EIP}-udp"]
    assert p["namespace"] == f"osac-vn-{VN}"
    assert "service_manifests" not in p


@pytest.mark.parametrize("destination", [
    None,
    {},
    {"address": "10.0.1.5", "routing_domain": {"type": "provider_management"}},
    {"address": "10.0.1.5", "routing_domain": {"type": "tenant_virtual_network"}},
    {"address": "10.0.1.5", "routing_domain": {
        "type": "tenant_virtual_network", "virtual_network_id": "not-a-uuid", "subnet_id": SUBNET}},
])
def test_external_ip_attachment_requires_its_vm_virtual_network(destination) -> None:
    err = error("attach_external_ip", destination=destination)
    assert err["retryable"] is False
    assert "destination" in err["message"]


@pytest.mark.parametrize("ports", [
    None,
    [],
    "TCP/22",
    [{"protocol": "SCTP", "port": 22}],
    [{"protocol": "TCP", "port": 0}],
    [{"protocol": "TCP", "port": 65536}],
    [{"protocol": "TCP", "port": "22"}],
    [{"protocol": "TCP"}],
    [{"protocol": "TCP", "port": 22}, {"protocol": "TCP", "port": 22}],
])
def test_external_ip_attachment_rejects_bad_port_lists(ports) -> None:
    err = error("attach_external_ip", external_ip_protocol_ports=ports)
    assert err["retryable"] is False
    assert err["message"].startswith("k8s_only received an invalid task input:")


def test_external_ip_attachment_requires_a_compute_instance() -> None:
    resource = snapshot(
        "ExternalIPAttachment", EIPA, {"externalIP": EIP, "cluster": VM}, "eipa-a")
    err = error("attach_external_ip", resource=resource)
    assert err["retryable"] is False
    assert "ComputeInstance" in err["message"]


@pytest.mark.parametrize("external_ip", [
    None,
    {},
    {"id": EIP},
    {"id": EIP, "address": "2001:db8::1"},
    {"id": EIP, "address": "not-an-address"},
])
def test_external_ip_attachment_requires_the_allocated_ipv4(external_ip) -> None:
    err = error("attach_external_ip", external_ip=external_ip)
    assert err["retryable"] is False
    assert "external_ip" in err["message"]


def test_external_ip_attachment_requires_the_matching_external_ip() -> None:
    err = error("attach_external_ip", external_ip={"id": VM, "address": "198.51.100.10"})
    assert err["retryable"] is False
    assert "resource.spec.externalIP must equal external_ip.id" in err["message"]


# ---------------------------------------------------------------------------
# Namespace and baseline
# ---------------------------------------------------------------------------


def test_namespace_has_the_primary_network_and_k8s_only_labels_at_creation() -> None:
    ns = plan("create_virtual_network")["namespace_manifest"]
    assert ns["metadata"]["name"] == f"osac-vn-{VN}"
    assert ns["metadata"]["labels"] == {
        "k8s.ovn.org/primary-user-defined-network": "",
        "osac.openshift.io/tenant": TENANT,
        "osac.openshift.io/virtualnetwork-id": VN,
        "osac.openshift.io/owner-kind": "virtualnetwork",
        "osac.openshift.io/owner-id": VN,
        "osac.openshift.io/k8s-manager": "k8s_only",
    }
    assert ns["metadata"]["annotations"] == {
        "osac.openshift.io/tenant": TENANT,
        "osac.openshift.io/owner-reference": "VirtualNetwork/vn-a",
    }


def test_baseline_denies_both_ways_except_dhcp() -> None:
    baseline = plan("create_virtual_network")["baseline_manifest"]
    assert baseline["metadata"]["namespace"] == f"osac-vn-{VN}"
    assert baseline["spec"] == {
        "podSelector": {},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [{"ports": [{"protocol": "UDP", "port": 68}]}],
        "egress": [{"ports": [{"protocol": "UDP", "port": 67}]}],
    }


# ---------------------------------------------------------------------------
# Hub network
# ---------------------------------------------------------------------------


def test_cudn_is_a_plain_layer2_primary_network_without_evpn() -> None:
    cudn = plan("create_subnet")["cudn_manifest"]
    assert cudn["apiVersion"] == "k8s.ovn.org/v1"
    assert cudn["metadata"]["name"] == f"osac-vn-{VN}"
    assert cudn["metadata"]["labels"] == {
        "osac.openshift.io/tenant": TENANT,
        "osac.openshift.io/virtualnetwork-id": VN,
        "osac.openshift.io/owner-kind": "subnet",
        "osac.openshift.io/owner-id": SUBNET,
        "osac.openshift.io/k8s-manager": "k8s_only",
    }
    assert cudn["metadata"]["annotations"]["osac.openshift.io/owner-subnet"] == SUBNET
    assert cudn["spec"]["namespaceSelector"] == {
        "matchLabels": {"osac.openshift.io/virtualnetwork-id": VN, "osac.openshift.io/tenant": TENANT}
    }
    assert cudn["spec"]["network"] == {
        "topology": "Layer2",
        "layer2": {
            "role": "Primary",
            "mtu": 1500,
            "subnets": ["10.0.1.0/24"],
            "defaultGatewayIPs": ["10.0.1.1"],
            "infrastructureSubnets": ["10.0.1.1/32", "10.0.1.2/32"],
            "reservedSubnets": ["10.0.1.192/26"],
            "ipam": {"mode": "Enabled", "lifecycle": "Persistent"},
        },
    }


def test_namespace_selector_matches_the_namespace_labels() -> None:
    selector = plan("create_subnet")["cudn_manifest"]["spec"]["namespaceSelector"]["matchLabels"]
    labels = plan("create_virtual_network")["namespace_manifest"]["metadata"]["labels"]
    assert all(labels[k] == v for k, v in selector.items())


def test_more_than_25_reserved_subnets_is_a_final_implementation_limit() -> None:
    overlay = ["10.0.0.0/21", *[f"10.0.{i // 16}.{(i % 16) * 16}/28" for i in range(128, 192, 2)]]
    ipam = {"gateway_ipv4": "10.0.0.1", "overlay_ipv4_cidrs": overlay,
            "physical_ipv4_cidrs": [], "lb_vip_ipv4_cidrs": []}
    resource = snapshot("Subnet", SUBNET, {"ipv4Cidr": "10.0.0.0/20"})
    err = error("create_subnet", ipam=ipam, resource=resource)
    assert err["retryable"] is False
    assert err["message"].startswith("k8s_only implementation limit:")
    assert "25" in err["message"]


def test_a_subnet_longer_than_a_29_prefix_is_a_final_input_error() -> None:
    resource = snapshot("Subnet", SUBNET, {"ipv4Cidr": "10.0.1.0/30"})
    ipam = {"gateway_ipv4": "10.0.1.1", "overlay_ipv4_cidrs": ["10.0.1.0/30"],
            "physical_ipv4_cidrs": [], "lb_vip_ipv4_cidrs": []}
    err = error("create_subnet", resource=resource, ipam=ipam)
    assert err["retryable"] is False
    assert err["message"].endswith("k8s_only requires an IPv4 Subnet with prefix length /29 or shorter")


# ---------------------------------------------------------------------------
# Readiness
# ---------------------------------------------------------------------------


def test_no_transport_readiness_ignores_transport_accepted() -> None:
    cudn = {"status": {"conditions": [
        {"type": "NetworkCreated", "status": "True"},
        {"type": "NetworkAllocationSucceeded", "status": "True"},
    ]}}
    assert ce.k8s_only_cudn_ready(cudn) == {"ready": True, "pending": []}


def test_readiness_requires_network_created_and_allocation() -> None:
    cudn = {"status": {"conditions": [{"type": "NetworkCreated", "status": "True"}]}}
    assert ce.k8s_only_cudn_ready(cudn) == {
        "ready": False,
        "pending": ["NetworkAllocationSucceeded=pending"],
    }


def test_evpn_readiness_still_requires_transport_accepted() -> None:
    cudn = {"status": {"conditions": [
        {"type": "NetworkCreated", "status": "True"},
        {"type": "NetworkAllocationSucceeded", "status": "True"},
    ]}}
    assert ce.cudn_evpn_cudn_ready(cudn) == {
        "ready": False,
        "pending": ["TransportAccepted=pending"],
    }


# ---------------------------------------------------------------------------
# Owner claim
# ---------------------------------------------------------------------------


def owned_cudn() -> dict:
    manifest = plan("create_subnet")["cudn_manifest"]
    return copy.deepcopy({**manifest, "metadata": {**manifest["metadata"],
                                                   "uid": "u1", "resourceVersion": "7"}})


def test_owner_assessment_and_sibling() -> None:
    p = plan("create_subnet")
    assert ce.k8s_only_cudn_assess(owned_cudn(), p) == {
        "state": "owner", "owner": SUBNET, "drift": [], "metadata_patch": None, "selector_patch": None,
    }
    other = owned_cudn()
    other["metadata"]["annotations"][ce.ANNOTATION_OWNER_SUBNET] = SUBNET2
    result = ce.k8s_only_cudn_assess(other, p)
    assert result["state"] == "other" and result["owner"] == SUBNET2


def test_foreign_and_terminating_networks_are_not_taken_over() -> None:
    p = plan("create_subnet")
    foreign = owned_cudn()
    foreign["metadata"]["labels"][ce.LABEL_TENANT] = "other"
    assert ce.k8s_only_cudn_assess(foreign, p)["state"] == "foreign"
    terminating = owned_cudn()
    terminating["metadata"]["deletionTimestamp"] = "2026-01-01T00:00:00Z"
    assert ce.k8s_only_cudn_assess(terminating, p)["state"] == "terminating"


def test_shared_helpers_are_aliases() -> None:
    assert ce.k8s_only_cudn_assess is ce.cudn_evpn_cudn_assess
    assert ce.k8s_only_owned is ce.cudn_evpn_owned
    assert ce.k8s_only_rules_patch is ce.cudn_evpn_rules_patch
    assert ce.k8s_only_membership_patch is ce.cudn_evpn_membership_patch


def test_owned_checks_the_k8s_only_manager() -> None:
    ns = plan("create_virtual_network")["namespace_manifest"]
    assert ce.k8s_only_owned(ns, "virtualnetwork", VN, TENANT, "k8s_only")
    assert not ce.k8s_only_owned(ns, "virtualnetwork", VN, TENANT, "cudn_evpn")


# ---------------------------------------------------------------------------
# SecurityGroup policies
# ---------------------------------------------------------------------------


def test_rules_translate_to_network_policy() -> None:
    policy = plan("create_security_group")["policy_manifest"]
    assert policy["metadata"]["name"] == f"osac-sg-{SG}"
    assert policy["metadata"]["namespace"] == f"osac-vn-{VN}"
    assert policy["metadata"]["labels"]["osac.openshift.io/k8s-manager"] == "k8s_only"
    assert policy["spec"]["policyTypes"] == ["Ingress", "Egress"]
    assert policy["spec"]["ingress"] == [
        {"from": [{"ipBlock": {"cidr": "0.0.0.0/0"}}], "ports": [{"protocol": "TCP", "port": 22}]},
        {"from": [{"ipBlock": {"cidr": "10.0.1.0/24"}}],
         "ports": [{"protocol": "UDP", "port": 5000, "endPort": 5100}]},
        {"from": [{"ipBlock": {"cidr": "10.0.0.0/16"}}]},
    ]
    assert policy["spec"]["egress"] == [{"to": [{"ipBlock": {"cidr": "0.0.0.0/0"}}]}]


def test_icmp_only_rule_is_final_and_names_k8s_only() -> None:
    sg = snapshot("SecurityGroup", SG, {
        "ingressRules": [{"protocol": "icmp", "sourceCidr": "0.0.0.0/0"}], "egressRules": [],
    })
    err = error("create_security_group", resource=sg)
    assert err["retryable"] is False
    assert err["message"].startswith("k8s_only implementation limit:")
    assert "NetworkPolicy cannot match ICMP" in err["message"]


def test_all_protocol_includes_icmp_without_ports() -> None:
    sg = snapshot("SecurityGroup", SG, {
        "ingressRules": [{"protocol": "all", "sourceCidr": "10.0.0.0/16"}], "egressRules": [],
    })
    assert plan("create_security_group", resource=sg)["rules"]["ingress"] == [
        {"from": [{"ipBlock": {"cidr": "10.0.0.0/16"}}]}
    ]


def test_a_group_delete_plans_no_rules_and_no_manifest() -> None:
    result = plan("delete_security_group")
    assert result["policy_name"] == f"osac-sg-{SG}"
    assert "rules" not in result and "policy_manifest" not in result


# ---------------------------------------------------------------------------
# Attachments and results
# ---------------------------------------------------------------------------


def test_apply_returns_exactly_the_vm_namespace() -> None:
    p = plan("apply_network_attachment")
    assert p["result"] == {"vm_attachment": {"namespace": f"osac-vn-{VN}"}}
    assert p["target_id"] == VM and p["security_group_ids"] == [SG]


def test_attachment_delete_accepts_its_stored_input() -> None:
    attachment = {"subnet": SUBNET, "interface": {"type": "overlay", "ipv4_address": "10.0.1.17"},
                  "security_group_ids": [SG, SG2]}
    p = plan("delete_network_attachment", network_attachment=attachment)
    assert p["policy_names"] == [f"osac-sg-{SG}", f"osac-sg-{SG2}"]


@pytest.mark.parametrize(
    "overrides",
    [
        {"target": {"kind": "BareMetalInstance", "id": VM}},
        {"target": {"kind": "ComputeInstance", "id": VM2}},
        {"network_attachment": {"subnet": SUBNET2, "interface": {"type": "overlay"}, "security_group_ids": [SG]}},
        {"network_attachment": {"subnet": SUBNET, "interface": {"type": "physical"}, "security_group_ids": [SG]}},
        {"network_attachment": {"subnet": SUBNET, "interface": {"type": "overlay"}, "security_group_ids": []}},
        {"network_attachment": {"subnet": SUBNET, "interface": {"type": "overlay"}, "security_group_ids": [SG, SG]}},
    ],
)
def test_malformed_attachment_input_is_final(overrides: dict) -> None:
    err = error("apply_network_attachment", **overrides)
    assert err["retryable"] is False
    assert err["message"].startswith("k8s_only received an invalid task input:")


def test_attachment_errors_name_k8s_only() -> None:
    err = error("apply_network_attachment", target={"kind": "BareMetalInstance", "id": VM})
    assert err["message"].endswith("k8s_only attaches only VMs: target.kind must be ComputeInstance")


# ---------------------------------------------------------------------------
# Common input
# ---------------------------------------------------------------------------


def test_manager_type_must_be_kubernetes() -> None:
    err = ce.k8s_only_plan({**job("create_virtual_network"),
                            "manager": {**MANAGER, "type": "fabric"}})["error"]
    assert err["message"].endswith("k8s_only is a Kubernetes Manager; manager.type must be kubernetes")


def test_unknown_manager_is_rejected() -> None:
    err = ce._plan_result(job("create_virtual_network"), "unknown")["error"]
    assert err["retryable"] is False
    assert "unknown Kubernetes Manager 'unknown'" in err["message"]


def test_malformed_common_input_is_final() -> None:
    err = ce.k8s_only_plan({**job("create_virtual_network"), "tenant": ""})["error"]
    assert err is not None
    assert err["retryable"] is False
    assert set(err) == {"message", "retryable"}


# ---------------------------------------------------------------------------
# Role files and dispatch
# ---------------------------------------------------------------------------


def _tasks(path: Path) -> list:
    """Every task of a task file, nested blocks included."""
    out = []
    for task in yaml.safe_load(path.read_text()) or []:
        out.append(task)
        for key in ("block", "rescue", "always"):
            out.extend(_tasks_of(task.get(key) or []))
    return out


def _tasks_of(tasks: list) -> list:
    out = []
    for task in tasks:
        out.append(task)
        for key in ("block", "rescue", "always"):
            out.extend(_tasks_of(task.get(key) or []))
    return out


def test_role_has_the_generic_task_files() -> None:
    files = {p.stem for p in (ROLE / "tasks").glob("*.yaml") if not p.stem.startswith("_")}
    assert set(ce.K8S_ONLY_TASKS) <= files


def test_every_entry_point_takes_only_osac_job_vars() -> None:
    specs = yaml.safe_load((ROLE / "meta/argument_specs.yaml").read_text())["argument_specs"]
    assert set(specs) == set(ce.K8S_ONLY_TASKS)
    for spec in specs.values():
        assert spec["options"] == {
            "osac_job_vars": {"type": "dict", "required": True, "description": "Network manager contract task input"}
        }


def test_role_metadata_registers_the_ipv4_k8s_manager() -> None:
    meta = yaml.safe_load((ROLE / "meta/osac.yaml").read_text())
    assert meta["template_type"] == "network"
    assert meta["k8s_manager"] == "k8s_only"
    assert meta["capabilities"] == {"supports_ipv4": True, "supports_ipv6": False, "supports_dual_stack": False}


@pytest.mark.parametrize("task", ce.K8S_ONLY_TASKS)
def test_every_task_rescues_into_osac_error(task: str) -> None:
    top = yaml.safe_load((ROLE / f"tasks/{task}.yaml").read_text())
    assert len(top) == 1 and "block" in top[0]
    assert top[0]["rescue"] == [
        {"name": "Report the failure to OSAC", "ansible.builtin.include_tasks": "_fail.yaml"}
    ]


@pytest.mark.parametrize("task", ce.K8S_ONLY_TASKS)
def test_only_expected_tasks_publish_results(task: str) -> None:
    stats = [t for t in _tasks(ROLE / f"tasks/{task}.yaml") if "ansible.builtin.set_stats" in t]
    if task == "apply_network_attachment":
        assert len(stats) == 1
        assert stats[0]["ansible.builtin.set_stats"]["data"] == {"osac_result": "{{ k8s_only.result }}"}
    elif task == "create_subnet":
        assert len(stats) == 1
        assert set(stats[0]["ansible.builtin.set_stats"]["data"]["osac_result"]) == {
            "compute_instance_supported", "compute_instance_unsupported_reason",
        }
    elif task == "create_external_ip":
        assert len(stats) == 1
        assert stats[0]["ansible.builtin.set_stats"]["data"] == {
            "osac_result": {"external_ip": {"address": "{{ _assigned_address }}"}},
        }
    else:
        assert stats == []


def test_role_takes_no_locks_and_reads_no_osac_crs() -> None:
    text = "\n".join(p.read_text() for p in (ROLE / "tasks").glob("*.yaml"))
    for forbidden in ("Lease", "vnet_lock", "osac.openshift.io/v1alpha1", "remote_cluster_kubeconfig",
                      "VirtualMachine"):
        assert forbidden not in text, forbidden


def test_errors_read_only_the_api_status_and_reason_of_a_failure() -> None:
    import re

    text = "\n".join(
        line for p in (ROLE / "tasks").glob("*.yaml") for line in p.read_text().splitlines()
        if not line.lstrip().startswith("#")
    )
    used = set(re.findall(r"ansible_failed_result(\.\w+)?", text))
    assert used == {".status", ".reason"}


def test_failure_handler_publishes_exactly_message_and_retryable() -> None:
    tasks = yaml.safe_load((ROLE / "tasks/_fail.yaml").read_text())
    report = tasks[0]["ansible.builtin.set_fact"]["_k8s_only_report"]
    assert set(report) == {"message", "retryable"}
    assert tasks[1]["ansible.builtin.set_stats"] == {
        "aggregate": False, "per_host": False, "data": {"osac_error": "{{ _k8s_only_report }}"}
    }
    assert "ansible.builtin.fail" in tasks[2]
