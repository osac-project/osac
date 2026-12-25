"""Pure logic of the openperouter_evpn Kubernetes Manager (network manager contract).

The role's task files only call the Kubernetes API; what they decide is computed
here, so it can be tested without a cluster. A filter never raises for input it
rejects: it returns an ``error`` {message, retryable: false}, because the role
reports any raised exception as a retryable failure.
"""

from __future__ import annotations

import ipaddress
import re
from typing import Any

MANAGER = "openperouter_evpn"
MAX_VNI = 16777215
MAX_EXCLUDE_SUBNETS = 25
REMOTE_ACCESS_ACCOUNT = "osac-remote-access"

LABEL_VN = "osac.openshift.io/virtualnetwork-id"
LABEL_OWNER_KIND = "osac.openshift.io/owner-kind"
LABEL_OWNER_ID = "osac.openshift.io/owner-id"
LABEL_MANAGER = "osac.openshift.io/k8s-manager"
ANNOTATION_ATTACHED = "osac.openshift.io/attached-compute-instances"

# The webhook proves that the controller of the KubeVirt IPAM extensions is
# installed; the cluster network operator can serve IPAMClaim without it.
IPAM_WEBHOOK = "ipam-claims.k8s.cni.cncf.io"
MAC_WEBHOOK = "mutatevirtualmachines.kubemacpool.io"
OPENPEROUTER_KINDS = ("L3VNI", "L2VNI", "Underlay", "RouterNodeConfigurationStatus")

_UUID = re.compile(r"[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}")
_LABEL_VALUE = re.compile(r"[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?")
_FILE_NAME = re.compile(r"[A-Za-z0-9][-A-Za-z0-9_.]{0,252}")

_KINDS = {
    "virtual_network": "VirtualNetwork",
    "subnet": "Subnet",
    "security_group": "SecurityGroup",
    "network_attachment": "NetworkAttachment",
}
TASKS = {f"{verb}_{noun}": kind for noun, kind in _KINDS.items()
         for verb in ("apply" if noun == "network_attachment" else "create", "delete")}


class _Rejected(Exception):
    """An input that no retry can make valid."""


def _final(message: object) -> dict:
    return {"message": str(message), "retryable": False}


# ---------------------------------------------------------------------------
# Task input
# ---------------------------------------------------------------------------


def _mapping(value: Any, name: str) -> dict:
    if not isinstance(value, dict):
        raise _Rejected(f"{name} must be a mapping")
    return value


def _text(value: Any, pattern: re.Pattern, name: str, what: str) -> str:
    if not isinstance(value, str) or not pattern.fullmatch(value):
        raise _Rejected(f"{name} must be {what}")
    return value


def _is_int(value: Any, low: int, high: int) -> bool:
    # bool is an int in Python; OSAC sends JSON integers only.
    return isinstance(value, int) and not isinstance(value, bool) and low <= value <= high


def _snapshot(job: dict, key: str, kind: str) -> dict:
    snapshot = _mapping(job.get(key), key)
    if snapshot.get("kind") != kind:
        raise _Rejected(f"{key}.kind must be {kind}")
    _text(snapshot.get("id"), _UUID, f"{key}.id", "a lowercase UUID API ID")
    return snapshot


def _check_l3_vni(vn: dict) -> None:
    status = vn.get("status")
    if not isinstance(status, dict) or not _is_int(status.get("l3Vni"), 1, MAX_VNI):
        raise _Rejected(f"VirtualNetwork {vn['id']} has no valid status.l3Vni")


def _check_vm_services(job: dict) -> None:
    services = job.get("vm_services")
    if (not isinstance(services, dict) or services.get("dhcp") not in ("kubernetes", "none")
            or services.get("default_route") is not False):
        raise _Rejected("openperouter_evpn serves secondary interfaces without a default route")


def _check_segment_type(segment: Any) -> None:
    if not isinstance(segment, dict) or segment.get("type") != "evpn":
        raise _Rejected("network_segment.type must be evpn")


def openperouter_evpn_plan(job: Any) -> dict:
    """The checked identity of one task, or only ``error`` for an input OSAC never sends."""
    try:
        job = _mapping(job, "osac_job_vars")
        task = job.get("task")
        if not isinstance(task, str) or task not in TASKS:
            raise _Rejected("task is not a Kubernetes Manager task")
        cluster_id = _text(_mapping(job.get("cluster"), "cluster.id").get("id"), _FILE_NAME, "cluster.id", "a cluster name")
        tenant = _text(job.get("tenant"), _LABEL_VALUE, "tenant", "a Kubernetes label value")
        resource = _snapshot(job, "resource", TASKS[task])
        vn = resource if TASKS[task] == "VirtualNetwork" else _snapshot(job, "virtual_network", "VirtualNetwork")
        if task in ("create_subnet", "apply_network_attachment"):
            _check_vm_services(job)
        if task == "create_subnet" or (task == "apply_network_attachment" and "network_segment" in job):
            _check_segment_type(job.get("network_segment"))
        if task == "create_subnet" and not _is_int(job["network_segment"].get("l2_vni"), 1, MAX_VNI):
            raise _Rejected(f"network_segment.l2_vni must be an integer from 1 to {MAX_VNI}")
        if task in ("create_virtual_network", "create_subnet"):
            _check_l3_vni(vn)
    except _Rejected as exc:
        return {"error": _final(f"openperouter_evpn received an invalid task input: {exc}")}
    return {"error": None, "task": task, "cluster_id": cluster_id, "tenant": tenant,
            "resource_id": resource["id"], "vn_id": vn["id"]}


def openperouter_evpn_osac_namespace(username: Any) -> str:
    """The namespace of the osac-remote-access service account, "" for any other user."""
    match = re.fullmatch(rf"system:serviceaccount:([^:]+):{REMOTE_ACCESS_ACCOUNT}", username or "")
    return match.group(1) if match else ""


# ---------------------------------------------------------------------------
# Cluster prerequisites
# ---------------------------------------------------------------------------


def _webhooks(state: dict, name: str) -> list[dict]:
    return [w for config in state["webhooks"] for w in config.get("webhooks") or [] if w.get("name") == name]


def _is_opt_in(webhook: dict) -> bool:
    """Whether KubeMacPool acts only in namespaces labelled ``allocate``."""
    selector = webhook.get("namespaceSelector") or {}
    return "allocate" in (selector.get("matchLabels") or {}).values() or any(
        e.get("operator") == "In" and "allocate" in (e.get("values") or [])
        for e in selector.get("matchExpressions") or []
    )


def _selects(selector: dict | None, labels: dict) -> bool:
    """Kubernetes LabelSelector semantics; an empty selector selects everything."""
    selector = selector or {}
    if any(labels.get(key) != value for key, value in (selector.get("matchLabels") or {}).items()):
        return False
    matches = {
        "In": lambda e: labels.get(e["key"]) in e["values"],
        "NotIn": lambda e: labels.get(e["key"]) not in e["values"],
        "Exists": lambda e: e["key"] in labels,
        "DoesNotExist": lambda e: e["key"] not in labels,
    }
    return all(matches[e["operator"]](e) for e in selector.get("matchExpressions") or [])


def _underlay_failed(router: dict) -> bool:
    status = router.get("status") or {}
    return any(
        c.get("type") == "Ready" and c.get("status") == "False" and c.get("reason") == "UnderlayFailed"
        for c in status.get("conditions") or []
    ) or any(f.get("kind") == "Underlay" for f in status.get("failedResources") or [])


def _node_without_underlay(state: dict) -> str:
    """The first VM-capable node, by name, whose underlay is missing or failed."""
    routers = {r["metadata"]["name"]: r for r in state["statuses"]}
    for node in sorted(state["nodes"], key=lambda n: n["metadata"]["name"]):
        name, labels = node["metadata"]["name"], node["metadata"].get("labels") or {}
        selected = any(_selects(u["spec"].get("nodeSelector"), labels) for u in state["underlays"])
        if not selected or name not in routers or _underlay_failed(routers[name]):
            return name
    return ""


def openperouter_evpn_prerequisites(state: dict, cluster_id: str, checks: str = "all") -> str:
    """The message of the first unmet prerequisite, "" when the cluster is ready.

    ``checks`` is ``all``, or ``policy`` for only MultiNetworkPolicy. ``state``
    has ``apis`` (kubernetes.core.k8s_cluster_info) and the listed objects
    ``networks`` and, for ``all``, ``webhooks``, ``nodes`` (VM-capable only),
    ``underlays`` and ``statuses``.
    """
    def served(group_version: str, *kinds: str) -> bool:
        return set(kinds) <= set(state["apis"].get(group_version) or {})

    if checks == "all":
        if not served("k8s.ovn.org/v1", "ClusterUserDefinedNetwork"):
            return f"ClusterUserDefinedNetwork is not available on cluster {cluster_id}"
        if not served("k8s.cni.cncf.io/v1alpha1", "IPAMClaim") or not _webhooks(state, IPAM_WEBHOOK):
            return f"KubeVirt IPAM extensions are not installed on cluster {cluster_id}"
        if all(_is_opt_in(w) for w in _webhooks(state, MAC_WEBHOOK)):
            return f"KubeMacPool does not assign VM MAC addresses on cluster {cluster_id}"
        if not served("network.openperouter.io/v1alpha1", *OPENPEROUTER_KINDS):
            return f"OpenPERouter is not installed on cluster {cluster_id}"
        node = _node_without_underlay(state)
        if node:
            return f"OpenPERouter underlay is not ready on cluster {cluster_id}: node {node}"
        if not served("nmstate.io/v1", "NodeNetworkConfigurationPolicy"):
            return f"NMState is not installed on cluster {cluster_id}"
    enabled = any((n.get("spec") or {}).get("useMultiNetworkPolicy") is True for n in state["networks"])
    if not enabled or not served("k8s.cni.cncf.io/v1beta1", "MultiNetworkPolicy"):
        return f"MultiNetworkPolicy is not enabled on cluster {cluster_id}"
    return ""


# ---------------------------------------------------------------------------
# Names
# ---------------------------------------------------------------------------


def openperouter_evpn_bridge_name(l2_vni: int) -> str:
    """The OVS bridge OpenPERouter creates for an L2VNI (at most 15 characters)."""
    return f"br-hs-{l2_vni}"


def openperouter_evpn_vrf_name(l3_vni: int) -> str:
    """The VRF of a VirtualNetwork (a Linux interface, at most 15 characters)."""
    return f"osac-{l3_vni}"


def openperouter_evpn_physical_network(subnet_id: str) -> str:
    """The physical network of a Subnet; its objects and NAD have the same name."""
    return f"osac-sn-{subnet_id}"


# ---------------------------------------------------------------------------
# Addressing
# ---------------------------------------------------------------------------


def openperouter_evpn_exclude_subnets(subnet_cidr: str, gateway: str, overlay_cidrs: list[str]) -> dict:
    """The addresses OVN-Kubernetes must not assign: the gateway, then the
    fewest CIDRs of the Subnet outside the overlay ranges, ascending."""
    outside = [ipaddress.IPv4Network(subnet_cidr)]
    for overlay in map(ipaddress.IPv4Network, overlay_cidrs):
        outside = [
            part for net in outside
            for part in (net.address_exclude(overlay) if overlay.subnet_of(net) else [] if net.subnet_of(overlay) else [net])
        ]
    excluded = [f"{gateway}/32", *map(str, ipaddress.collapse_addresses(outside))]
    if len(excluded) > MAX_EXCLUDE_SUBNETS:
        return {"exclude_subnets": [], "error": _final(
            f"openperouter_evpn implementation limit: the Subnet's address layout needs {len(excluded)} "
            f"excludeSubnets entries; OVN-Kubernetes allows at most {MAX_EXCLUDE_SUBNETS}")}
    return {"exclude_subnets": excluded, "error": None}


# ---------------------------------------------------------------------------
# SecurityGroup rules and members
# ---------------------------------------------------------------------------


def _rule(rule: Any, name: str, cidr_key: str, peer_key: str) -> dict:
    rule = _mapping(rule, name)
    protocol = rule.get("protocol")
    if protocol == "icmp":
        raise _Rejected(f"{name} has protocol icmp, which a MultiNetworkPolicy cannot match; "
                        "remove the rule or use protocol all for its CIDR")
    if protocol not in ("tcp", "udp", "all"):
        raise _Rejected(f"{name}.protocol must be tcp, udp or all")
    if set(rule) - {"protocol", cidr_key, *(("portFrom", "portTo") if protocol != "all" else ())}:
        raise _Rejected(f"{name} has unexpected keys")
    try:
        cidr = str(ipaddress.IPv4Network(rule.get(cidr_key)))
    except ValueError as exc:
        raise _Rejected(f"{name}.{cidr_key} must be an IPv4 CIDR") from exc
    mapped: dict = {peer_key: [{"ipBlock": {"cidr": cidr}}]}
    if protocol != "all":
        low, high = rule.get("portFrom"), rule.get("portTo")
        if not _is_int(low, 1, 65535) or not _is_int(high, low, 65535):
            raise _Rejected(f"{name} must have a port range from 1 to 65535")
        mapped["ports"] = [{"protocol": protocol.upper(), "port": low, "endPort": high}]
    return mapped


def openperouter_evpn_rules(spec: Any) -> dict:
    """The MultiNetworkPolicy ``ingress`` and ``egress`` of a SecurityGroup spec."""
    mapped: dict = {}
    try:
        spec = _mapping(spec, "resource.spec")
        for direction, field, cidr_key, peer_key in (
            ("ingressRules", "ingress", "sourceCidr", "from"),
            ("egressRules", "egress", "destinationCidr", "to"),
        ):
            rules = [] if spec.get(direction) is None else spec[direction]
            if not isinstance(rules, list):
                raise _Rejected(f"resource.spec.{direction} must be a list")
            mapped[field] = [_rule(r, f"{direction}[{i}]", cidr_key, peer_key) for i, r in enumerate(rules)]
    except _Rejected as exc:
        return {"error": _final(f"openperouter_evpn cannot apply the SecurityGroup rules: {exc}"), "ingress": [], "egress": []}
    return {"error": None, **mapped}


def openperouter_evpn_members(current: str | list | None, add: list | None = None, remove: list | None = None) -> list[str]:
    """The sorted ComputeInstance IDs after a bind or unbind.

    ``current`` is a policy's selector values or a baseline's comma-separated annotation.
    """
    ids = current.split(",") if isinstance(current, str) else current or []
    return sorted((set(ids) - {""} | set(add or [])) - set(remove or []))


def openperouter_evpn_policy_for(baselines: list[dict], namespace: str, vn_id: str, members: list[str]) -> str:
    """The ``policy-for`` annotation of a SecurityGroup copy.

    It names the network of every Subnet of the group's VirtualNetwork that at
    least one member is attached to, which the Subnet's baseline deny records.
    """
    wanted = {LABEL_OWNER_KIND: "subnet", LABEL_VN: vn_id, LABEL_MANAGER: MANAGER}
    subnets = []
    for baseline in baselines:
        labels = baseline["metadata"].get("labels") or {}
        attached = openperouter_evpn_members((baseline["metadata"].get("annotations") or {}).get(ANNOTATION_ATTACHED))
        if wanted.items() <= labels.items() and set(attached) & set(members):
            subnets.append(labels[LABEL_OWNER_ID])
    return ",".join(f"{namespace}/{openperouter_evpn_physical_network(s)}" for s in sorted(subnets))


class FilterModule:
    def filters(self) -> dict[str, Any]:
        return {
            f.__name__: f
            for f in (
                openperouter_evpn_plan,
                openperouter_evpn_osac_namespace,
                openperouter_evpn_prerequisites,
                openperouter_evpn_bridge_name,
                openperouter_evpn_vrf_name,
                openperouter_evpn_physical_network,
                openperouter_evpn_exclude_subnets,
                openperouter_evpn_rules,
                openperouter_evpn_members,
                openperouter_evpn_policy_for,
            )
        }
