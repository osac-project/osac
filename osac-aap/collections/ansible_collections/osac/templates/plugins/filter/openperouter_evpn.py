"""Pure logic of the openperouter_evpn Kubernetes Manager (network manager contract).

The role's task files only call the Kubernetes API; what they decide is computed
here, so it can be tested without a cluster. A filter never raises for input it
rejects: it returns an ``error`` {message, retryable: false}, because the role
reports any raised exception as a retryable failure.
"""

from __future__ import annotations

import hashlib
import ipaddress
import json
import re
from typing import Any

MANAGER = "openperouter_evpn"
MAX_VNI = 16777215
MAX_EXCLUDE_SUBNETS = 25
REMOTE_ACCESS_ACCOUNT = "osac-remote-access"

ROUTER_NAMESPACE = "openperouter-system"
OPENPEROUTER_API = "network.openperouter.io/v1alpha1"
VM_NODES = {"kubevirt.io/schedulable": "true"}

LABEL_TENANT = "osac.openshift.io/tenant"
LABEL_VN = "osac.openshift.io/virtualnetwork-id"
LABEL_OWNER_KIND = "osac.openshift.io/owner-kind"
LABEL_OWNER_ID = "osac.openshift.io/owner-id"
LABEL_MANAGER = "osac.openshift.io/k8s-manager"
ANNOTATION_OWNER = "osac.openshift.io/owner-reference"
ANNOTATION_ATTACHED = "osac.openshift.io/attached-compute-instances"
ANNOTATION_RULES_HASH = "osac.openshift.io/rules-hash"
ANNOTATION_NETWORKS = "k8s.v1.cni.cncf.io/policy-for"
LABEL_VM = "osac.openshift.io/compute-instance-id"

# The webhook proves that the controller of the KubeVirt IPAM extensions is
# installed; the cluster network operator can serve IPAMClaim without it.
IPAM_WEBHOOK = "ipam-claims.k8s.cni.cncf.io"
MAC_WEBHOOK = "mutatevirtualmachines.kubemacpool.io"
OPENPEROUTER_KINDS = ("L3VNI", "L2VNI", "Underlay", "RouterNodeConfigurationStatus")

_UUID = re.compile(r"[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}")
_LABEL_VALUE = re.compile(r"[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?")
_NAMESPACE = re.compile(r"[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?")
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


def _retry(message: object) -> dict:
    return {"message": str(message), "retryable": True}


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


def _resource_name(resource: dict) -> str:
    name = (resource.get("metadata") or {}).get("name")
    if not isinstance(name, str) or not name:
        raise _Rejected("resource.metadata.name must be a name")
    return name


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


def _address(kind: type, value: Any, name: str) -> Any:
    # ipaddress also accepts integers; OSAC sends strings.
    try:
        return kind(value if isinstance(value, str) else "")
    except ValueError as exc:
        raise _Rejected(f"{name} must be a valid IPv4 value") from exc


def _addressing(job: dict) -> dict:
    """The gateway and, on a DHCP Subnet, the ranges of the Subnet's network."""
    cidr = _address(ipaddress.IPv4Network, _mapping(job["resource"].get("spec"), "resource.spec").get("ipv4Cidr"),
                    "resource.spec.ipv4Cidr")
    ipam = _mapping(job.get("ipam"), "ipam")
    gateway = _address(ipaddress.IPv4Address, ipam.get("gateway_ipv4"), "ipam.gateway_ipv4")
    if gateway not in cidr:
        raise _Rejected("ipam.gateway_ipv4 must be an address of the Subnet")
    out = {"error": None, "gateway": f"{gateway}/{cidr.prefixlen}", "ipam": {"ipam": {"mode": "Disabled"}}}
    if job["vm_services"]["dhcp"] == "none":
        return out
    overlay = ipam.get("overlay_ipv4_cidrs")
    if not isinstance(overlay, list) or not overlay:
        raise _Rejected("ipam.overlay_ipv4_cidrs must be a list of CIDRs")
    if not all(_address(ipaddress.IPv4Network, o, "ipam.overlay_ipv4_cidrs").subnet_of(cidr) for o in overlay):
        raise _Rejected("ipam.overlay_ipv4_cidrs must be inside the Subnet")
    excluded = openperouter_evpn_exclude_subnets(str(cidr), str(gateway), overlay)
    return out | {"error": excluded["error"], "ipam": {
        "ipam": {"mode": "Enabled", "lifecycle": "Persistent"},
        "subnets": [str(cidr)], "excludeSubnets": excluded["exclude_subnets"]}}


def _attachment(job: dict, apply: bool) -> dict:
    """The VM, the Subnet, the SecurityGroups and the namespace of an attachment.

    A delete without ``vm_namespace`` has nothing to remove: its apply was
    refused. ``vm_namespace`` is then "".
    """
    attachment = job.get("network_attachment")
    attachment = attachment if isinstance(attachment, dict) else {}
    if not attachment.get("vm_namespace") or (apply and _get(attachment, "interface.type") != "overlay"):
        if apply:
            raise _Rejected("openperouter_evpn attaches only secondary VM interfaces")
        return {"vm_namespace": ""}
    subnet_id = _text(attachment.get("subnet"), _UUID, "network_attachment.subnet", "a lowercase UUID API ID")
    groups = attachment.get("security_group_ids")
    if not isinstance(groups, list) or not groups:
        raise _Rejected("network_attachment.security_group_ids must be a list of API IDs")
    return {
        "vm_id": _snapshot(job, "target", "ComputeInstance")["id"],
        "subnet_id": subnet_id,
        "network": openperouter_evpn_physical_network(subnet_id),
        "group_ids": [_text(g, _UUID, "network_attachment.security_group_ids", "lowercase UUID API IDs") for g in groups],
        "vm_namespace": _text(attachment["vm_namespace"], _NAMESPACE, "network_attachment.vm_namespace", "a namespace name"),
    }


def openperouter_evpn_plan(job: Any) -> dict:
    """The checked input of one task, or only ``error`` for an input OSAC never sends.

    ``objects``, by kind and in the order they are created, are the manifests a
    create must find or make, or for a delete their identity, with the policy that
    removes the bridge mapping. An attachment's are the identity of its Subnet's.
    ``routing_domain`` identifies the L3VNI of a Subnet's VirtualNetwork. The
    ConfigMap of a SecurityGroup has no namespace: only the cluster knows it.
    """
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
        name = _resource_name(resource)
        addressing = _addressing(job) if task == "create_subnet" else None
        attachment = _attachment(job, task.startswith("apply_")) if TASKS[task] == "NetworkAttachment" else {}
    except _Rejected as exc:
        return {"error": _final(f"openperouter_evpn received an invalid task input: {exc}")}
    if addressing and addressing["error"]:
        return {"error": addressing["error"]}
    rules = openperouter_evpn_rules(resource.get("spec")) if task == "create_security_group" else None
    if rules and rules["error"]:
        return {"error": rules["error"]}
    plan = {"error": None, "task": task, "cluster_id": cluster_id, "tenant": tenant,
            "resource_id": resource["id"], "vn_id": vn["id"], **attachment}
    metadata = _metadata(TASKS[task], resource["id"], name, tenant, vn["id"])
    create = task.startswith("create_")
    if TASKS[task] == "VirtualNetwork":
        plan["objects"] = {"L3VNI": _l3vni(metadata, vn["status"]["l3Vni"] if create else None)}
    elif TASKS[task] == "Subnet":
        plan["objects"] = {
            "L2VNI": _l2vni(metadata, vn["id"], job["network_segment"]["l2_vni"], addressing) if create else _l2vni(metadata),
            "NodeNetworkConfigurationPolicy": _policy(metadata, job["network_segment"]["l2_vni"] if create else None),
            "ClusterUserDefinedNetwork": _network(metadata, resource["id"], addressing),
        }
        plan["routing_domain"] = _l3vni(_metadata("VirtualNetwork", vn["id"], "", tenant, vn["id"]), None)
    elif TASKS[task] == "SecurityGroup":
        plan["objects"] = {"ConfigMap": _rules_map(metadata, rules)}
    elif attachment["vm_namespace"]:
        subnet = _metadata("Subnet", attachment["subnet_id"], "", tenant, vn["id"])
        plan["objects"] = {
            "L2VNI": _l2vni(subnet), "NodeNetworkConfigurationPolicy": _policy(subnet, None),
            "ClusterUserDefinedNetwork": _network(subnet, attachment["subnet_id"], None)}
    return plan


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


def _underlay_failure(router: dict) -> dict:
    """What OpenPERouter reports when a node's underlay does not work, else {}.

    That is a failed ``Underlay``, or a node that is not ready for a reason that
    belongs to no resource, such as a missing underlay device. The result has
    ``reason`` and ``message``.
    """
    failed = (router.get("status") or {}).get("failedResources") or []
    for failure in failed:
        if failure.get("kind") == "Underlay":
            return failure
    ready = _condition(router, "Ready")
    if ready.get("status") == "False" and (not failed or ready.get("reason") == "UnderlayFailed"):
        return ready
    return {}


def _node_without_underlay(state: dict) -> str:
    """The first VM-capable node, by name, whose underlay is missing or failed."""
    routers = {r["metadata"]["name"]: r for r in state["statuses"]}
    for node in sorted(state["nodes"], key=lambda n: n["metadata"]["name"]):
        name, labels = node["metadata"]["name"], node["metadata"].get("labels") or {}
        selected = any(_selects(u["spec"].get("nodeSelector"), labels) for u in state["underlays"])
        if not selected or name not in routers or _underlay_failure(routers[name]):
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
# Objects of a VirtualNetwork, a Subnet and a SecurityGroup
# ---------------------------------------------------------------------------


_PREFIXES = {"VirtualNetwork": "osac-vn-", "Subnet": "osac-sn-", "SecurityGroup": "osac-sg-", "NetworkAttachment": ""}


def _metadata(kind: str, owner_id: str, cr_name: str, tenant: str, vn_id: str) -> dict:
    return {
        "name": f"{_PREFIXES[kind]}{owner_id}",
        "labels": {LABEL_OWNER_KIND: kind.lower(), LABEL_OWNER_ID: owner_id, LABEL_TENANT: tenant,
                   LABEL_VN: vn_id, LABEL_MANAGER: MANAGER},
        "annotations": {LABEL_TENANT: tenant, ANNOTATION_OWNER: f"{kind}/{cr_name}"},
    }


def _router_object(kind: str, metadata: dict, spec: dict | None) -> dict:
    out = {"apiVersion": OPENPEROUTER_API, "kind": kind, "metadata": metadata | {"namespace": ROUTER_NAMESPACE}}
    return out | ({"spec": {"nodeSelector": {"matchLabels": VM_NODES}} | spec} if spec else {})


def _l3vni(metadata: dict, l3_vni: int | None) -> dict:
    targets = [f"0:{l3_vni}"]
    return _router_object("L3VNI", metadata, l3_vni and {
        "vrf": openperouter_evpn_vrf_name(l3_vni), "vni": l3_vni, "exportRTs": targets, "importRTs": targets})


def _l2vni(metadata: dict, vn_id: str = "", l2_vni: int | None = None, addressing: dict | None = None) -> dict:
    return _router_object("L2VNI", metadata, l2_vni and {
        "vni": l2_vni,
        "routingDomain": {"type": "L3VNI", "l3vni": {"name": f"osac-vn-{vn_id}"}},
        "gatewayIPs": [addressing["gateway"]],
        "hostMaster": {"type": "OVSBridge", "ovsBridge": {"lifecycle": "Managed"}},
    })


def _policy(metadata: dict, l2_vni: int | None) -> dict:
    """The Subnet's bridge mapping, or its removal without a VNI."""
    mapping = {"localnet": metadata["name"]} | (
        {"bridge": openperouter_evpn_bridge_name(l2_vni), "state": "present"} if l2_vni else {"state": "absent"})
    return {"apiVersion": "nmstate.io/v1", "kind": "NodeNetworkConfigurationPolicy", "metadata": metadata,
            "spec": {"nodeSelector": VM_NODES, "desiredState": {"ovn": {"bridge-mappings": [mapping]}}}}


def _network(metadata: dict, subnet_id: str, addressing: dict | None) -> dict:
    out = {"apiVersion": "k8s.ovn.org/v1", "kind": "ClusterUserDefinedNetwork", "metadata": metadata}
    if not addressing:
        return out
    return out | {"spec": {
        "namespaceSelector": {"matchLabels": {f"subnet.osac.openshift.io/{subnet_id}": "true"}},
        "network": {"topology": "Localnet", "localnet": {
            "role": "Secondary", "physicalNetworkName": openperouter_evpn_physical_network(subnet_id),
            "mtu": 1500, **addressing["ipam"]}},
    }}


def _rules_map(metadata: dict, rules: dict | None) -> dict:
    """The ConfigMap with a SecurityGroup's mapped rules, as canonical JSON."""
    out = {"apiVersion": "v1", "kind": "ConfigMap", "metadata": metadata}
    if not rules:
        return out
    text = json.dumps({key: rules[key] for key in ("ingress", "egress")}, sort_keys=True, separators=(",", ":"))
    return out | {"data": {"rules": text, "hash": hashlib.sha256(text.encode()).hexdigest()}}


# What a create compares on an object it finds. The API server fills in defaults
# elsewhere in the spec, so the whole spec cannot be compared.
_COMPARED = {
    "L3VNI": ("vrf", "vni", "exportRTs", "importRTs", "nodeSelector"),
    "L2VNI": ("vni", "routingDomain", "gatewayIPs", "hostMaster", "nodeSelector"),
    "NodeNetworkConfigurationPolicy": ("nodeSelector", "desiredState"),
    "ClusterUserDefinedNetwork": ("network.topology", *(f"network.localnet.{key}" for key in (
        "role", "physicalNetworkName", "subnets", "excludeSubnets", "ipam.mode", "ipam.lifecycle", "mtu"))),
    "ConfigMap": (),
}
# What a create sets again, whole, on an object it finds.
_REPLACED = ("spec.namespaceSelector", "data")


def _get(value: Any, path: str) -> Any:
    for key in path.split("."):
        value = value.get(key) if isinstance(value, dict) else None
    return value


def _drift(live: dict, wanted: dict) -> list[str]:
    return [path for path in _COMPARED[wanted["kind"]] if _get(live.get("spec"), path) != _get(wanted["spec"], path)]


def _owner(wanted: dict) -> str:
    return f"{wanted['metadata']['annotations'][ANNOTATION_OWNER].split('/')[0]} {wanted['metadata']['labels'][LABEL_OWNER_ID]}"


def _title(wanted: dict) -> str:
    return f"{wanted['kind']} {wanted['metadata']['name']}"


def openperouter_evpn_owned(live: dict | None, wanted: dict) -> bool:
    """Whether an object names this owner and no ownership label contradicts it."""
    labels = ((live or {}).get("metadata") or {}).get("labels") or {}
    expected = wanted["metadata"]["labels"]
    return all(labels.get(key) == expected[key] for key in (LABEL_OWNER_KIND, LABEL_OWNER_ID)) and all(
        labels.get(key, value) == value for key, value in expected.items())


def openperouter_evpn_foreign(policies: list[dict], wanted: dict) -> dict | None:
    """An error for policies that name the owner of ``wanted`` but are not this manager's."""
    foreign = [p["metadata"] for p in policies if not openperouter_evpn_owned(p, wanted)]
    names = "; ".join(f"MultiNetworkPolicy {m['namespace']}/{m['name']}" for m in foreign)
    return _final(f"{names} exists and is not owned by {_owner(wanted)}") if foreign else None


def openperouter_evpn_live(results: list[dict], objects: dict) -> dict:
    """The objects found on the cluster, by kind, from one k8s_info result each.

    ``found`` has None for an absent object and ``served`` tells whether the
    cluster serves its API. An object of someone else is an ``error``.
    """
    found = {kind: next(iter(result["resources"]), None) for kind, result in zip(objects, results)}
    foreign = [objects[kind] for kind, live in found.items() if live and not openperouter_evpn_owned(live, objects[kind])]
    return {
        "found": found,
        "served": {kind: result["api_found"] for kind, result in zip(objects, results)},
        "error": _final("; ".join(f"{_title(o)} exists and is not owned by {_owner(o)}" for o in foreign)) if foreign else None,
    }


def _set_metadata(live: dict, wanted: dict) -> list[dict]:
    """The JSON patch operations that set the wanted labels and annotations and keep the others."""
    changes = []
    for key in ("labels", "annotations"):
        current = live["metadata"].get(key)
        merged = (current or {}) | wanted["metadata"][key]
        if merged != current:
            changes.append({"op": "add", "path": f"/metadata/{key}", "value": merged})
    return changes


def _restore(live: dict, wanted: dict) -> list[dict]:
    """The JSON patch that sets ownership metadata and the replaced fields again, or []."""
    metadata, changes = live["metadata"], _set_metadata(live, wanted)
    for path in _REPLACED:
        value = _get(wanted, path)
        if value and _get(live, path) != value:
            changes.append({"op": "add", "path": f"/{path.replace('.', '/')}", "value": value})
    # The test makes the patch fail when the object changed since it was read.
    return changes and [{"op": "test", "path": "/metadata/resourceVersion", "value": metadata["resourceVersion"]}, *changes]


def openperouter_evpn_changes(objects: dict, found: dict) -> dict:
    """What a create must do: ``create`` the absent objects and ``restore`` owned ones."""
    out: dict = {"error": None, "create": [], "restore": []}
    drifted, terminating = [], []
    for kind, wanted in objects.items():
        live = found[kind]
        if not live:
            out["create"].append(wanted)
        elif live["metadata"].get("deletionTimestamp"):
            terminating.append(_title(wanted))
        elif fields := _drift(live, wanted):
            drifted.append(f"{_title(wanted)} ({', '.join(fields)})")
        elif patch := _restore(live, wanted):
            out["restore"].append({"wanted": wanted, "patch": patch})
    owner = _owner(next(iter(objects.values())))
    if drifted:
        out["error"] = _final(f"{'; '.join(drifted)} differs from what {owner} needs. "
                              f"Workloads may use it, so it is not changed; delete and recreate the {owner.split()[0]}")
    elif terminating:
        out["error"] = _retry(f"{'; '.join(terminating)} is still being deleted")
    return out


def openperouter_evpn_unmap(live: dict, wanted: dict) -> list[dict]:
    """The JSON patch that makes a bridge mapping policy remove its mapping, or []."""
    return _drift(live, wanted) and [
        {"op": "test", "path": "/metadata/uid", "value": live["metadata"]["uid"]},
        *({"op": "add", "path": f"/spec/{key}", "value": value} for key, value in wanted["spec"].items()),
    ]


# ---------------------------------------------------------------------------
# Readiness. A state is {done, error}: ``done`` ends the wait, and ``error`` is
# what to report when the wait ended here, None once the object is ready.
# ---------------------------------------------------------------------------


def _condition(live: dict, name: str) -> dict:
    return next((c for c in (live.get("status") or {}).get("conditions") or [] if c.get("type") == name), {})


def _is_true(live: dict, name: str) -> bool:
    return _condition(live, name).get("status") == "True"


def _detail(text: Any) -> str:
    """Another controller's message on one line, short enough for a status."""
    return " ".join(str(text or "no message").split())[:400]


def openperouter_evpn_network_state(networks: list[dict], wanted: dict) -> dict:
    """Whether OVN-Kubernetes created the Subnet's network."""
    network = next(iter(networks), {})
    if _is_true(network, "NetworkCreated") and _condition(network, "NetworkAllocationSucceeded").get("status") != "False":
        return {"done": True, "error": None}
    pending = next((c for c in (_condition(network, "NetworkAllocationSucceeded"), _condition(network, "NetworkCreated"))
                    if c.get("status") == "False"), {})
    return {"done": False, "error": _retry(f"{_title(wanted)} is not ready: {_detail(pending.get('message'))}")}


def openperouter_evpn_bridge_state(states: list[dict], nodes: list[dict], l2vni: dict) -> dict:
    """Whether NMState sees the OVS bridge of an L2VNI on every VM-capable node.

    ``states`` are NodeNetworkStates, which are named after their node.
    """
    bridge = openperouter_evpn_bridge_name(l2vni["spec"]["vni"])
    present = {s["metadata"]["name"] for s in states for i in _get(s, "status.currentState.interfaces") or []
               if (i.get("name"), i.get("type")) == (bridge, "ovs-bridge")}
    missing = sorted({n["metadata"]["name"] for n in nodes} - present)
    if missing:
        return {"done": False, "error": _retry(
            f"{_title(l2vni)} is not ready: OpenPERouter has not created the bridge {bridge} on node {', '.join(missing)}")}
    return {"done": True, "error": None}


def openperouter_evpn_enactments(enactments: list[dict], policies: list[dict], nodes: list[dict]) -> dict:
    """How far NMState is with the policy's current generation.

    ``pending`` names the VM-capable nodes that did not apply it and ``failed``
    has the message of a node that gave up. A node that NMState still retries is
    Failing and Progressing at once.
    """
    generation = next(iter(policies), {"metadata": {}})["metadata"].get("generation")
    current = [e for e in enactments if (e.get("status") or {}).get("policyGeneration") == generation]
    applied = {(e["metadata"].get("labels") or {}).get("nmstate.io/node") for e in current if _is_true(e, "Available")}
    failed = [_condition(e, name).get("message") for name in ("Failing", "Aborted") for e in current
              if _is_true(e, name) and not _is_true(e, "Progressing")]
    return {"pending": sorted({n["metadata"]["name"] for n in nodes} - applied), "failed": _detail(failed[0]) if failed else ""}


def openperouter_evpn_policy_state(policies: list[dict], wanted: dict, enactments: list[dict], nodes: list[dict]) -> dict:
    """Whether every VM-capable node applied the policy's current generation."""
    policy, progress = next(iter(policies), {}), openperouter_evpn_enactments(enactments, policies, nodes)
    if _is_true(policy, "Degraded"):
        return {"done": True, "error": _retry(
            f"{_title(wanted)} is Degraded: {progress['failed'] or _detail(_condition(policy, 'Degraded').get('message'))}. "
            "NMState does not try again until an administrator fixes the node and deletes the policy")}
    available = _is_true(policy, "Available")
    if available and not progress["pending"]:
        return {"done": True, "error": None}
    waiting = f"node {', '.join(progress['pending'])}" if progress["pending"] else "the policy is not Available"
    return {"done": available, "error": _retry(f"{_title(wanted)} is not applied: {waiting}")}


def openperouter_evpn_router_state(statuses: list[dict], nodes: list[dict], wanted: dict) -> dict:
    """Whether OpenPERouter reports the VNI, or the underlay, as failed on a VM-capable node.

    It reports failures only, so a node that has not seen the VNI yet looks
    like one that applied it.
    """
    routers = {r["metadata"]["name"]: r for r in statuses}
    waiting = []
    for node in sorted(n["metadata"]["name"] for n in nodes):
        if node not in routers:
            waiting.append(f"node {node} has no RouterNodeConfigurationStatus")
            continue
        underlay = _underlay_failure(routers[node])
        if underlay:
            waiting.append(f"node {node} reports {underlay.get('reason')}: {_detail(underlay.get('message'))}")
        for failure in (routers[node].get("status") or {}).get("failedResources") or []:
            if (failure.get("kind"), failure.get("name")) != (wanted["kind"], wanted["metadata"]["name"]):
                continue
            message = f"node {node} reports {failure.get('reason')}: {_detail(failure.get('message'))}"
            if failure.get("reason") == "ValidationFailed":
                return {"done": True, "error": _final(f"OpenPERouter rejects {_title(wanted)}: {message}")}
            waiting.append(message)
    if waiting:
        return {"done": False, "error": _retry(f"{_title(wanted)} is not ready: {'; '.join(waiting)}")}
    return {"done": True, "error": None}


def openperouter_evpn_first_error(states: list[dict]) -> dict | None:
    """The error to report for several states: a final one, else the first."""
    return min((s["error"] for s in states if s["error"]), key=lambda e: e["retryable"], default=None)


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


def openperouter_evpn_rule_updates(copies: list[dict], rules_map: dict) -> list[dict]:
    """The copies of a SecurityGroup that lack its rules, each with the JSON patch that sets them.

    Attachments change the same copies, so a patch keeps their members and
    ``policy-for``. It carries the resourceVersion that was read: the API server
    answers 409 when the copy changed since then.
    """
    rules, updates = json.loads(rules_map["data"]["rules"]), []
    for policy in copies:
        metadata = policy["metadata"]
        annotations = metadata.get("annotations") or {}
        wanted = annotations | {ANNOTATION_RULES_HASH: rules_map["data"]["hash"]}
        if annotations == wanted and all(policy["spec"].get(key) == value for key, value in rules.items()):
            continue
        updates.append({"namespace": metadata["namespace"], "name": metadata["name"], "patch": [
            {"op": "replace", "path": "/metadata/resourceVersion", "value": metadata["resourceVersion"]},
            {"op": "add", "path": "/metadata/annotations", "value": wanted},
            *({"op": "add", "path": f"/spec/{key}", "value": value} for key, value in rules.items()),
        ]})
    return updates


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


# ---------------------------------------------------------------------------
# NetworkAttachments. The policies in a VM's namespace are shared by its VMs:
# the baseline deny of each Subnet and the copy of each SecurityGroup.
# ---------------------------------------------------------------------------


def openperouter_evpn_namespace_error(namespaces: list[dict], plan: dict) -> dict | None:
    """Why a VM's namespace cannot be used, None when it can."""
    metadata = next(iter(namespaces), {}).get("metadata")
    if not metadata or metadata.get("deletionTimestamp"):
        return _retry(f"Namespace {plan['vm_namespace']} does not exist or is being deleted on cluster {plan['cluster_id']}")
    if (metadata.get("labels") or {}).get(LABEL_TENANT) != plan["tenant"]:
        return _final(f"Namespace {plan['vm_namespace']} does not belong to tenant {plan['tenant']}")
    return None


def _shared_policy(plan: dict, group_id: str = "") -> dict:
    """The identity of a SecurityGroup's copy or, without a group, of the Subnet's baseline deny."""
    kind, owner_id = ("SecurityGroup", group_id) if group_id else ("Subnet", plan["subnet_id"])
    metadata = _metadata(kind, owner_id, "", plan["tenant"], plan["vn_id"]) | {"namespace": plan["vm_namespace"]}
    if not group_id:
        metadata["name"] = f"osac-baseline-deny-{owner_id}"
    return {"apiVersion": "k8s.cni.cncf.io/v1beta1", "kind": "MultiNetworkPolicy", "metadata": metadata}


def _attached(baseline: dict | None) -> list[str]:
    return openperouter_evpn_members(((baseline or {"metadata": {}})["metadata"].get("annotations") or {}).get(ANNOTATION_ATTACHED))


def _bound(copy: dict | None) -> list[str]:
    expressions = _get(copy, "spec.podSelector.matchExpressions") or []
    return openperouter_evpn_members(next((e.get("values") for e in expressions if e.get("key") == LABEL_VM), None))


def openperouter_evpn_bound_groups(policies: list[dict], plan: dict) -> list[str]:
    """The SecurityGroups of the attachment's VirtualNetwork whose copy still selects the VM."""
    groups = [(p["metadata"].get("labels") or {}).get(LABEL_OWNER_ID) for p in policies if plan["vm_id"] in _bound(p)]
    named = {p["metadata"]["name"]: p for p in policies}
    return sorted(g for g in groups if g and openperouter_evpn_owned(named.get(f"osac-sg-{g}"), _shared_policy(plan, g)))


def openperouter_evpn_policy_change(policies: list[dict], plan: dict, group_id: str, source: dict | None) -> dict:
    """The next write that binds the VM to, or unbinds it from, one shared policy.

    ``policies`` are all MultiNetworkPolicies of the namespace from one list, so
    a copy and the baselines its ``policy-for`` follows are of the same moment.
    ``source`` is, for a bind, the object the owner's own task wrote: the rules
    ConfigMap of the group, or the Subnet's network. ``step`` is create, patch,
    delete or none; a patch and a delete are for the version that was read.
    """
    policy, bind = _shared_policy(plan, group_id), plan["task"] == "apply_network_attachment"
    live = next((p for p in policies if p["metadata"]["name"] == policy["metadata"]["name"]), None)
    out: dict = {"error": None, "step": "none", "policy": policy, "patch": [], "version": ""}
    foreign = live and openperouter_evpn_foreign([live], policy)
    if foreign:
        return out | {"error": foreign}
    current = _bound(live) if group_id else _attached(live)
    if bind:
        rules_map = _rules_map(_metadata("SecurityGroup", group_id, "", plan["tenant"], plan["vn_id"]), None)
        if group_id and not _get(source, "data.rules"):
            return out | {"error": _retry(f"{_title(rules_map)} with the rules of {_owner(rules_map)} is missing on "
                                          f"cluster {plan['cluster_id']}; a rule update of the group restores it")}
        if group_id and not openperouter_evpn_owned(source, rules_map):
            return out | {"error": _final(f"{_title(rules_map)} exists and is not owned by {_owner(rules_map)}")}
        if live and live["metadata"].get("deletionTimestamp"):
            return out | {"error": _retry(f"{_title(policy)} is still being deleted")}
        members = openperouter_evpn_members(current, add=[plan["vm_id"]])
    elif plan["vm_id"] not in current:
        return out
    else:
        members = openperouter_evpn_members(current, remove=[plan["vm_id"]])
        if group_id and not members:
            return out | {"step": "delete", "version": live["metadata"]["resourceVersion"]}

    if group_id:
        annotations = {ANNOTATION_NETWORKS: openperouter_evpn_policy_for(policies, plan["vm_namespace"], plan["vn_id"], members)}
        spec: dict = {"podSelector": {"matchExpressions": [{"key": LABEL_VM, "operator": "In", "values": members}]}}
    else:
        annotations, spec = {ANNOTATION_ATTACHED: ",".join(members)}, {}
    if bind:
        annotations |= {LABEL_TENANT: plan["tenant"], **{
            key: value for key, value in (source["metadata"].get("annotations") or {}).items() if key == ANNOTATION_OWNER}}
        spec["policyTypes"] = ["Ingress", "Egress"]
        if group_id:
            annotations[ANNOTATION_RULES_HASH] = source["data"]["hash"]
            spec |= json.loads(source["data"]["rules"])
        else:
            annotations[ANNOTATION_NETWORKS] = f"{plan['vm_namespace']}/{plan['network']}"
            spec |= {"podSelector": {}, "ingress": [], "egress": []}
    policy = policy | {"metadata": policy["metadata"] | {"annotations": annotations}, "spec": spec}
    if not live:
        return out | {"step": "create", "policy": policy}
    changes = _set_metadata(live, policy) + [
        {"op": "add", "path": f"/spec/{key}", "value": value} for key, value in spec.items() if _get(live, f"spec.{key}") != value]
    if not changes:
        return out
    # The API server answers 409 when the policy changed since it was read.
    version = {"op": "replace", "path": "/metadata/resourceVersion", "value": live["metadata"]["resourceVersion"]}
    return out | {"step": "patch", "patch": [version, *changes]}


def openperouter_evpn_expose_patch(subnet_id: str, exposed: bool = True) -> list[dict]:
    """The JSON patch that sets or removes the namespace label of a Subnet's network.

    Removing an absent key is an error, so the removal sets the label first; the
    API server applies both as one change.
    """
    path = f"/metadata/labels/subnet.osac.openshift.io~1{subnet_id}"
    return [{"op": "add", "path": path, "value": "true"}, *([] if exposed else [{"op": "remove", "path": path}])]


def openperouter_evpn_withdrawal(results: list[dict], plan: dict, history: list[str], limits: dict) -> dict:
    """The next step after a VM was unbound: withdraw the Subnet's network from the
    namespace when no attachment of the Subnet is left there, else keep it exposed.

    ``results`` are the k8s_info results of the baseline deny, the namespace and
    the NetworkAttachmentDefinition, read in that order: with a label read after
    the baseline, a VM added later changes the baseline and fails its delete.
    ``step`` is label, unlabel, wait, delete or done. ``history`` has the steps
    taken before, which ``limits`` {conflict_retries, gone_retries, gone_delay} bound.
    """
    baseline, namespace, network = (next(iter(r["resources"]), None) for r in results)
    if not openperouter_evpn_owned(baseline, _shared_policy(plan)):
        baseline = None
    label = ((namespace or {"metadata": {}})["metadata"].get("labels") or {}).get(f"subnet.osac.openshift.io/{plan['subnet_id']}")
    remaining = network or baseline
    if not namespace:
        step = "done"
    elif _attached(baseline):
        step = "done" if label == "true" else "label"
    elif label is not None:
        step = "unlabel"
    elif network or (baseline and baseline["metadata"].get("deletionTimestamp")):
        step = "wait"
    else:
        step = "delete" if baseline else "done"
    error = None
    if step == "wait" and history.count(step) >= limits["gone_retries"]:
        error = _retry(f"{_title(remaining)} is not gone after {limits['gone_retries'] * limits['gone_delay']} seconds")
    elif step in ("label", "unlabel", "delete") and history.count(step) > limits["conflict_retries"]:
        error = _retry(f"the use of {plan['network']} in namespace {plan['vm_namespace']} changed at each of "
                       f"{history.count(step)} attempts to withdraw it")
    return {"error": error, "step": step, "version": baseline["metadata"]["resourceVersion"] if step == "delete" else ""}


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
                openperouter_evpn_owned,
                openperouter_evpn_foreign,
                openperouter_evpn_live,
                openperouter_evpn_changes,
                openperouter_evpn_unmap,
                openperouter_evpn_network_state,
                openperouter_evpn_bridge_state,
                openperouter_evpn_enactments,
                openperouter_evpn_policy_state,
                openperouter_evpn_router_state,
                openperouter_evpn_first_error,
                openperouter_evpn_exclude_subnets,
                openperouter_evpn_rules,
                openperouter_evpn_rule_updates,
                openperouter_evpn_members,
                openperouter_evpn_policy_for,
                openperouter_evpn_namespace_error,
                openperouter_evpn_bound_groups,
                openperouter_evpn_policy_change,
                openperouter_evpn_expose_patch,
                openperouter_evpn_withdrawal,
            )
        }
