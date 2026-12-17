"""Idempotent setup of the shared networking objects the E2E session needs, and the Netris install checks."""

from __future__ import annotations

import re
import subprocess
from typing import Any

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

POOL_READY_STATES: frozenset[str] = frozenset({"EXTERNAL_IP_POOL_STATE_READY"})


def ensure_external_ip_pool(
    private_grpc: GRPCClient,
    *,
    name: str,
    cidr: str,
    retries: int = 60,
    delay: int = 10,
    require_existing: bool = False,
) -> str:
    """Return the id of a READY ExternalIPPool for ``cidr``, creating it when absent.

    A pool that already has the CIDR is adopted whatever its name, so a re-run or a pool
    created by older tooling does not get a duplicate. A pool with the same name but a
    different CIDR is a conflict and fails the run. Conformance passes
    ``require_existing`` so it validates installation capacity instead of creating it.
    """
    items: list[dict[str, Any]] = private_grpc.call(service=f"{PRIVATE_API}.ExternalIPPools/List").get("items", [])

    by_cidr = next((item for item in items if cidr in item.get("spec", {}).get("cidrs", [])), None)
    by_name = next((item for item in items if item.get("metadata", {}).get("name") == name), None)

    if by_cidr is not None:
        pool_id: str = by_cidr["id"]
    elif by_name is not None:
        existing = by_name.get("spec", {}).get("cidrs", [])
        raise RuntimeError(
            f"ExternalIPPool '{name}' already exists with CIDRs {existing}, expected {cidr}; "
            "delete it or change OSAC_EXTERNAL_IP_POOL / OSAC_EXTERNAL_IP_POOL_CIDR"
        )
    else:
        if require_existing:
            raise RuntimeError(
                f"conformance requires a READY ExternalIPPool with CIDR {cidr}; "
                "create it with an administrator kubeconfig before the run"
            )
        try:
            pool_id = private_grpc.create_external_ip_pool(name=name, cidrs=[cidr])
        except subprocess.CalledProcessError:
            # A concurrent session may have created it: the server rejects a duplicate name
            # (AlreadyExists) and an overlapping CIDR (InvalidArgument). Adopt that pool.
            raced = next(
                (
                    item
                    for item in private_grpc.call(service=f"{PRIVATE_API}.ExternalIPPools/List").get("items", [])
                    if cidr in item.get("spec", {}).get("cidrs", [])
                ),
                None,
            )
            if raced is None:
                raise
            pool_id = raced["id"]

    poll_until(
        fn=lambda: private_grpc.get_external_ip_pool(pool_id=pool_id).get("object", {}).get("status", {}).get("state"),
        until=lambda state: state in POOL_READY_STATES,
        retries=retries,
        delay=delay,
        description=f"ExternalIPPool {pool_id} ({name}, {cidr}) to become READY",
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=pool_id,
    )
    return pool_id


CATALOG_ITEM_TEXT: dict[bool, tuple[str, str]] = {
    False: ("CI Default Bare Metal Instance", "Bare metal instance for CI testing"),
    True: (
        "CI Bare Metal Instance with Auto External IP",
        "Bare metal instance with automatic ExternalIP attachment for CI testing",
    ),
}


def ensure_bmi_catalog_item(
    private_grpc: GRPCClient, *, name: str, template: str, auto_external_ip: bool, require_existing: bool = False
) -> None:
    """Create the shared BareMetalInstance catalog item ``name``, tolerating one that already exists."""
    if require_existing:
        items = private_grpc.list_with_filter(
            service=f"{PRIVATE_API}.BareMetalInstanceCatalogItems/List", filter_expr=f"this.metadata.name == {name!r}"
        )
        if not any(item.get("metadata", {}).get("name") == name for item in items):
            raise RuntimeError(f"conformance requires a pre-created BareMetalInstance catalog item {name!r}")
        return
    fields: dict[str, Any] = {
        key: {"editable": {}} for key in ("ssh_key", "instance_type", "disk_image", "network_attachments")
    }
    if auto_external_ip:
        fields["auto_external_ip_attachment"] = {"editable": {}}
    title, description = CATALOG_ITEM_TEXT[auto_external_ip]
    try:
        private_grpc.create_baremetal_instance_catalog_item(
            name=name, title=title, description=description, template=template, fields=fields, api=PRIVATE_API
        )
    except subprocess.CalledProcessError as e:
        output = (e.stdout or "") + (e.stderr or "")
        if not re.search(r"Code:\s*AlreadyExists", output):
            raise RuntimeError(f"Failed to create BareMetalInstance catalog item '{name}': {output}") from e


def ensure_shared_bmi_instance_type(
    private_grpc: GRPCClient, *, name: str, host_label: str, cores: int, memory_gb: int, network_interface: str
) -> None:
    """Ensure the shared BareMetalInstanceType: one fabric Ethernet 100Gbps port on ``network_interface``."""
    key, sep, value = host_label.partition("=")
    if not sep or not key:
        raise ValueError(f"host label must be key=value, got '{host_label}'")
    private_grpc.ensure_bare_metal_instance_type(
        name=name,
        cores=cores,
        memory_gb=memory_gb,
        network_ports=[{"name": network_interface, "role": "fabric", "type": "Ethernet", "speed": "100Gbps"}],
        host_label_selector={key: value},
    )


FABRIC_MANAGER_CONFIGMAP = "osac-network-fabric-manager-netris"
K8S_MANAGER_CONFIGMAP = "osac-network-k8s-manager-cudn-evpn"
NETWORK_CLASS_READY = "NETWORK_CLASS_STATE_READY"


def _manager_configmap_problems(cm: dict[str, Any] | None, *, name: str, label: str, manager: str) -> list[str]:
    if cm is None:
        return [f"ConfigMap {name} is missing"]
    problems: list[str] = []
    data: dict[str, Any] = cm.get("data") or {}
    if cm.get("metadata", {}).get("labels", {}).get(label) != "true":
        problems.append(f"{name}: label {label} must be 'true'")
    if data.get("name") != manager:
        problems.append(f"{name}: data.name is {data.get('name')!r}, expected {manager!r}")
    if not cm.get("immutable"):
        problems.append(f"{name}: immutable must be true")
    return problems


def netris_evpn_install_problems(*, fabric_cm: dict[str, Any] | None, k8s_cm: dict[str, Any] | None) -> list[str]:
    """What is wrong with the installer-rendered Netris and cudn_evpn manager ConfigMaps (empty when fine)."""
    problems = _manager_configmap_problems(
        fabric_cm, name=FABRIC_MANAGER_CONFIGMAP, label="osac.openshift.io/network-fabric-manager", manager="netris"
    )
    if fabric_cm is not None:
        data: dict[str, Any] = fabric_cm.get("data") or {}
        if data.get("ansible_role") != "osac.templates.netris":
            problems.append(
                f"{FABRIC_MANAGER_CONFIGMAP}: data.ansible_role is {data.get('ansible_role')!r}, "
                "expected 'osac.templates.netris'"
            )
        network_types = [part.strip() for part in str(data.get("network_types") or "").split(",")]
        if "evpn" not in network_types:
            problems.append(
                f"{FABRIC_MANAGER_CONFIGMAP}: data.network_types {data.get('network_types')!r} must contain 'evpn'"
            )
        capabilities = {part.strip() for part in str(data.get("capabilities") or "").split(",") if part.strip()}
        expected_capabilities = {"eastWestEthernet", "security_group_icmp", "security_group_physical_noop"}
        if capabilities != expected_capabilities:
            problems.append(
                f"{FABRIC_MANAGER_CONFIGMAP}: data.capabilities is {data.get('capabilities')!r}, "
                f"expected {sorted(expected_capabilities)!r}"
            )
    problems += _manager_configmap_problems(
        k8s_cm, name=K8S_MANAGER_CONFIGMAP, label="osac.openshift.io/network-k8s-manager", manager="cudn_evpn"
    )
    if k8s_cm is not None and "capabilities" in (k8s_cm.get("data") or {}):
        problems.append(f"{K8S_MANAGER_CONFIGMAP}: data must not have a capabilities key")
    return problems


def wait_for_ready_network_class(
    private_grpc: GRPCClient,
    *,
    fabric_manager: str = "netris",
    k8s_manager: str = "cudn_evpn",
    network_type: str = "evpn",
    retries: int = 30,
    delay: int = 10,
) -> dict[str, Any]:
    """Wait for exactly one READY NetworkClass and require it to select the given managers.

    The installer creates the NetworkClass; the operator sets READY once it resolved the managers' registrations.
    """

    snapshot: list[dict[str, Any]] = []

    def states() -> str:
        # Keep the listing the poll accepts: a second read could see the class leave READY.
        snapshot[:] = private_grpc.list_network_classes()
        return ",".join(str(item.get("status", {}).get("state", "UNSET")) for item in snapshot)

    poll_until(
        fn=states,
        until=lambda found: found.split(",").count(NETWORK_CLASS_READY) == 1,
        retries=retries,
        delay=delay,
        description=f"exactly one NetworkClass in state {NETWORK_CLASS_READY} (states found are shown on timeout)",
        resource_kind=WaitResourceKind.NETWORK_CLASS,
        resource_id=f"{fabric_manager}/{k8s_manager}",
        retry_on_error=True,
    )

    items = snapshot
    observed = [item.get("status") for item in items]
    assert len(items) == 1, f"expected exactly one NetworkClass, observed statuses: {observed}"
    item = items[0]
    status: dict[str, Any] = item.get("status", {})
    # grpcurl prints proto JSON, whose keys are lowerCamelCase (fabric_manager -> fabricManager).
    assert item.get("fabricManager") == fabric_manager, (
        f"NetworkClass fabricManager is {item.get('fabricManager')!r}, expected {fabric_manager!r}; "
        f"observed: {observed}"
    )
    assert item.get("k8sManager") == k8s_manager, (
        f"NetworkClass k8sManager is {item.get('k8sManager')!r}, expected {k8s_manager!r}; observed: {observed}"
    )
    # proto3 JSON omits an empty networkType; only a present value is checked.
    assert status.get("networkType", network_type) == network_type, (
        f"NetworkClass status.networkType is {status.get('networkType')!r}, expected {network_type!r}"
    )
    return item
