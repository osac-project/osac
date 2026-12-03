from __future__ import annotations

import json
from collections.abc import Callable
from typing import Any

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_new_vmi,
    wait_for_provision,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPClient, MCPToolError

pytestmark = [pytest.mark.regression, pytest.mark.requires_vmaas]

_REQUIRED_TOOLS = {
    "list_resources",
    "get_resource",
    "get_resource_outcome",
    "create_compute_instance",
    "update_compute_instance",
    "set_compute_instance_power",
    "restart_compute_instance",
    "delete_compute_instance",
    "create_network_resource",
}


def _discover_id(client: MCPClient, resource_type: str, *, by_id: str | None = None, by_name: str | None = None) -> str:
    if (by_id is None) == (by_name is None):
        raise ValueError("Discover exactly one resource by ID or name")
    field = "id" if by_id is not None else "name"
    value = by_id if by_id is not None else by_name
    result = client.call_tool(
        "list_resources", {"resource_type": resource_type, "filter": f"this.{field} == {json.dumps(value)}"}
    )
    items = result.get("items", [])
    assert len(items) == 1, f"Expected one {resource_type} for {value}, found {len(items)}"
    return items[0]["id"]


def _resource_items(client: MCPClient, resource_type: str, name: str) -> list[dict[str, Any]]:
    result = client.call_tool(
        "list_resources", {"resource_type": resource_type, "filter": f"this.name == {json.dumps(name)}"}
    )
    return result.get("items", [])


def _assert_authorization_error(error: MCPToolError) -> None:
    assert error.envelope["category"] == "authorization"
    assert error.envelope["grpc_code"] == "PermissionDenied"
    assert error.envelope["retryable"] is False


def _wait_for_vm_status(k8s: K8sClient, *, name: str, vm_namespace: str, expected: str) -> None:
    poll_until(
        fn=lambda: k8s.get_vm_printable_status(name=name, vm_namespace=vm_namespace, checked=False),
        until=lambda status: status == expected,
        retries=60,
        delay=5,
        description=f"{name} VirtualMachine {expected}",
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
        resource_id=name,
    )


def _vmi_count(k8s: K8sClient, *, vm_namespace: str, compute_instance_name: str) -> int:
    output = run(
        *k8s.base_args(),
        "get",
        "virtualmachineinstance",
        "-n",
        vm_namespace,
        "-l",
        f"osac.openshift.io/computeinstance={compute_instance_name}",
        "-o",
        "json",
    )
    return len(json.loads(output).get("items", []))


def _condition_projection(condition: dict[str, Any]) -> dict[str, str]:
    return {
        "type": condition.get("type", ""),
        "status": condition.get("status", ""),
        "reason": condition.get("reason", ""),
        "last_transition_time": condition.get("lastTransitionTime", condition.get("last_transition_time", "")),
    }


def test_deployed_vm_lifecycle_and_write_safety(
    mcp_client_factory: Callable[..., MCPClient],
    mcp_reader_credentials: dict[str, str],
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    mcp_catalog_item: str,
    mcp_project: dict[str, str],
    default_networking: dict[str, str],
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
) -> None:
    admin = mcp_client_factory()
    instance_id: str | None = None
    compute_instance_name: str | None = None
    deleted_with_mcp = False
    try:
        tool_names = {tool["name"] for tool in admin.list_tools()}
        assert tool_names >= _REQUIRED_TOOLS

        catalog_item_id = _discover_id(admin, "compute_instance_catalog_item", by_id=mcp_catalog_item)
        project_id = _discover_id(admin, "project", by_name=mcp_project["name"])
        disk_image_id = _discover_id(admin, "disk_image", by_name=default_disk_image)
        instance_type_id = _discover_id(admin, "instance_type", by_name=default_instance_type)
        storage_tier_id = _discover_id(admin, "storage_tier", by_name=default_storage_tier)
        subnet_id = _discover_id(admin, "subnet", by_id=default_networking["subnet_id"])
        security_group_id = _discover_id(admin, "security_group", by_id=default_networking["security_group_id"])
        create_arguments = {
            "catalog_item": catalog_item_id,
            "project_id": project_id,
            "disk_image_id": disk_image_id,
            "instance_type_id": instance_type_id,
            "boot_disk": {"size_gib": 20, "storage_tier_id": storage_tier_id},
            "network_attachments": [{"subnet_id": subnet_id, "security_group_ids": [security_group_id]}],
        }

        denied_name = unique_name("mcp-denied-vm")
        reader = mcp_client_factory(
            username=mcp_reader_credentials["username"], password=mcp_reader_credentials["password"]
        )
        try:
            with pytest.raises(MCPToolError) as denied_write:
                reader.call_tool("create_compute_instance", {"name": denied_name, **create_arguments})
            _assert_authorization_error(denied_write.value)
            assert _resource_items(admin, "compute_instance", denied_name) == []

            blocked_subnet_name = unique_name("mcp-blocked-subnet")
            dependent_vm_name = unique_name("mcp-dependent-vm")
            with pytest.raises(MCPToolError) as blocked_prerequisite:
                reader.call_tool(
                    "create_network_resource",
                    {
                        "resource_type": "subnet",
                        "name": blocked_subnet_name,
                        "virtual_network_id": default_networking["virtual_network_id"],
                        "ipv4_cidr": "172.19.200.0/24",
                    },
                )
            _assert_authorization_error(blocked_prerequisite.value)
            assert _resource_items(admin, "subnet", blocked_subnet_name) == []
            assert _resource_items(admin, "compute_instance", dependent_vm_name) == []
        finally:
            reader.close()

        instance_name = unique_name("mcp-lifecycle-vm")
        created = admin.call_tool("create_compute_instance", {"name": instance_name, **create_arguments})
        instance_id = created["id"]
        version = created["version"]
        assert created["state"] != "COMPUTE_INSTANCE_STATE_RUNNING"
        try:
            compute_instance_name = wait_for_cr(k8s=k8s_hub_client, uuid=instance_id)
            wait_for_provision(k8s=k8s_hub_client, name=compute_instance_name)
            wait_for_running(k8s=k8s_hub_client, name=compute_instance_name)
            vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=compute_instance_name)
            original_vmi_timestamp = k8s_virt_client.get_vmi_creation_timestamp(
                vmi_namespace=vm_namespace, compute_instance_name=compute_instance_name
            )
            assert original_vmi_timestamp != ""
            assert (
                _vmi_count(k8s_virt_client, vm_namespace=vm_namespace, compute_instance_name=compute_instance_name) == 1
            )

            updated = admin.call_tool(
                "update_compute_instance", {"id": instance_id, "version": version, "run_strategy": "HALTED"}
            )
            assert updated["id"] == instance_id
            assert updated["version"] > version
            version = updated["version"]
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Stopped"
            )

            started = admin.call_tool(
                "set_compute_instance_power", {"id": instance_id, "version": version, "action": "start"}
            )
            assert started["run_strategy"] == "ALWAYS"
            assert started["version"] > version
            version = started["version"]
            wait_for_running(k8s=k8s_hub_client, name=compute_instance_name)
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Running"
            )

            stopped = admin.call_tool(
                "set_compute_instance_power", {"id": instance_id, "version": version, "action": "stop"}
            )
            assert stopped["run_strategy"] == "HALTED"
            assert stopped["version"] > version
            version = stopped["version"]
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Stopped"
            )

            started_again = admin.call_tool(
                "set_compute_instance_power", {"id": instance_id, "version": version, "action": "start"}
            )
            assert started_again["run_strategy"] == "ALWAYS"
            assert started_again["version"] > version
            version = started_again["version"]
            wait_for_running(k8s=k8s_hub_client, name=compute_instance_name)
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Running"
            )

            restarted = admin.call_tool("restart_compute_instance", {"id": instance_id, "version": version})
            assert restarted["restart_requested_at"] != ""
            version = restarted["version"]
            wait_for_new_vmi(
                k8s=k8s_virt_client,
                vmi_namespace=vm_namespace,
                compute_instance_name=compute_instance_name,
                initial_timestamp=original_vmi_timestamp,
            )
            assert (
                _vmi_count(k8s_virt_client, vm_namespace=vm_namespace, compute_instance_name=compute_instance_name) == 1
            )

            admin.close()
            fresh = mcp_client_factory()
            try:
                resource = fresh.call_tool("get_resource", {"resource_type": "compute_instance", "id": instance_id})
                assert resource["resource"]["id"] == instance_id

                public_instance = grpc.get_compute_instance(ci_id=instance_id)["object"]
                outcome = fresh.call_tool(
                    "get_resource_outcome", {"resource_type": "compute_instance", "resource_id": instance_id}
                )
                assert outcome["resource"] == {
                    "type": "compute_instance",
                    "id": instance_id,
                    "version": public_instance["metadata"]["version"],
                }
                assert outcome["lifecycle_state"] == public_instance["status"]["state"]
                assert outcome["conditions"] == [
                    _condition_projection(condition) for condition in public_instance["status"].get("conditions", [])
                ]
                assert outcome["timing"]["observed_at"] != ""
                assert outcome["timing"]["last_restarted_at"] != ""
                facts = {fact["name"]: fact["value"] for fact in outcome["facts"]}
                assert facts.get("internal_ip_address", "") != ""
                assert facts.get("instance_type_id") == instance_type_id
                assert facts.get("network_attachment.0.subnet_id") == subnet_id
                assert "readiness_freshness" in outcome["unknowns"]
                assert outcome["next_actions"]

                deleted = fresh.call_tool("delete_compute_instance", {"id": instance_id})
                assert deleted["id"] == instance_id
                deleted_with_mcp = True
            finally:
                fresh.close()

            wait_for_deletion(k8s=k8s_hub_client, name=compute_instance_name)
            wait_for_grpc_removal(grpc=grpc, uuid=instance_id)

            verification = mcp_client_factory()
            try:
                with pytest.raises(MCPToolError) as not_found:
                    verification.call_tool("get_resource", {"resource_type": "compute_instance", "id": instance_id})
                assert not_found.value.envelope["category"] == "not_found"
                assert not_found.value.envelope["grpc_code"] == "NotFound"
            finally:
                verification.close()
        finally:
            if not deleted_with_mcp:
                if instance_id is not None:
                    grpc.delete_compute_instance(ci_id=instance_id)
                if compute_instance_name is not None:
                    wait_for_deletion(k8s=k8s_hub_client, name=compute_instance_name)
                if instance_id is not None:
                    wait_for_grpc_removal(grpc=grpc, uuid=instance_id)
    finally:
        admin.close()
