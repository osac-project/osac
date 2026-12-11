"""Idempotent setup of lab objects that the E2E session creates before the suites run."""

from __future__ import annotations

import re
import subprocess
from typing import Any

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

POOL_READY_STATES: frozenset[str] = frozenset({"EXTERNAL_IP_POOL_STATE_READY"})


def ensure_external_ip_pool(
    private_grpc: GRPCClient, *, name: str, cidr: str, retries: int = 60, delay: int = 10
) -> str:
    """Return the id of a READY ExternalIPPool for ``cidr``, creating it when absent.

    A pool that already has the CIDR is adopted whatever its name, so a re-run or a lab
    created by older tooling does not get a duplicate. A pool with the same name but a
    different CIDR is a conflict and fails the run.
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
        pool_id = private_grpc.create_external_ip_pool(name=name, cidrs=[cidr])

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


def wait_for_bmi_template(private_grpc: GRPCClient, *, template: str, retries: int = 40, delay: float = 15) -> None:
    """Wait until AAP has published the BareMetalInstance template ``template``."""

    def listed() -> bool:
        items: list[dict[str, Any]] = private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstanceTemplates/List").get(
            "items", []
        )
        return any(item.get("metadata", {}).get("name") == template for item in items)

    poll_until(
        fn=listed,
        until=bool,
        retries=retries,
        delay=delay,
        description=(
            f"BareMetalInstance template '{template}' to be published by AAP "
            "(check the osac-publish-templates AAP job output)"
        ),
        resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        resource_id=template,
    )


def ensure_bmi_catalog_item(private_grpc: GRPCClient, *, name: str, template: str, auto_external_ip: bool) -> None:
    """Create the shared BareMetalInstance catalog item ``name``, tolerating one that already exists."""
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


def ensure_lab_bmi_instance_type(
    private_grpc: GRPCClient, *, name: str, host_label: str, cores: int, memory_gb: int, network_interface: str
) -> None:
    """Ensure the lab's BareMetalInstanceType: one fabric Ethernet 100Gbps port on ``network_interface``."""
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


def _is_already_exists(error: subprocess.CalledProcessError) -> bool:
    return bool(re.search(r"Code:\s*AlreadyExists", (error.stdout or "") + (error.stderr or "")))


def _redacted_output(error: subprocess.CalledProcessError, secret: str) -> str:
    output = (error.stderr or "") + (error.stdout or "")
    return output.replace(secret, "***") if secret else output


def _find_backend_id(private_grpc: GRPCClient, name: str) -> str | None:
    for item in private_grpc.list_storage_backends():
        if item.get("metadata", {}).get("name") == name:
            return item["id"]
    return None


def ensure_lab_storage(
    private_grpc: GRPCClient,
    *,
    backend_name: str,
    provider: str,
    endpoint: str,
    username: str,
    password: str,
    nfs_tier: str | None,
    block_tier: str | None,
) -> None:
    """Register the lab's storage backend and its NFS and BLOCK tiers, tolerating ones that already exist.

    The password is redacted from every error raised here: grpcurl echoes the request, credentials
    included, in the failed command and its output, so none of that is re-raised.
    Empty username and password register a backend without credentials; one without the other is refused.
    """
    __tracebackhide__ = True  # the frame's locals hold the password
    if bool(username) != bool(password):
        raise ValueError(f"Storage backend '{backend_name}' needs both username and password, or neither")
    backend_id = _find_backend_id(private_grpc, backend_name)
    if backend_id is None:
        try:
            backend_id = private_grpc.create_storage_backend(
                name=backend_name, provider=provider, endpoint=endpoint, username=username, password=password
            )
        except subprocess.CalledProcessError as e:
            if not _is_already_exists(e):
                detail = _redacted_output(e, password)
                raise RuntimeError(f"Failed to create storage backend '{backend_name}': {detail}") from None
            backend_id = _find_backend_id(private_grpc, backend_name)
            if backend_id is None:
                raise RuntimeError(
                    f"Storage backend '{backend_name}' reported AlreadyExists but is not listed"
                ) from None

    for tier, protocol in ((nfs_tier, "STORAGE_PROTOCOL_NFS"), (block_tier, "STORAGE_PROTOCOL_BLOCK")):
        if not tier:
            continue
        try:
            private_grpc.get_storage_tier(name=tier)
            continue
        except ValueError:
            pass
        try:
            private_grpc.create_storage_tier(name=tier, backend_id=backend_id, protocol=protocol)
        except subprocess.CalledProcessError as e:
            if not _is_already_exists(e):
                detail = _redacted_output(e, password)
                raise RuntimeError(f"Failed to create storage tier '{tier}': {detail}") from None
