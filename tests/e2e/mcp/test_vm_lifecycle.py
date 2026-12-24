from __future__ import annotations

import json
import re
import subprocess
from collections.abc import Callable
from datetime import datetime
from typing import Any

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    _GRPCURL_NOT_FOUND_EXIT_CODE,
    unique_name,
    wait_for_cr,
    wait_for_grpc_removal,
    wait_for_new_vmi,
    wait_for_provision,
    wait_for_running,
    wait_for_subnet_grpc_removal,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandTimedOut, poll_until, run, time
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPClient, MCPToolError
from tests.e2e.networking.vmaas import stack

pytestmark = [pytest.mark.mcp, pytest.mark.regression, pytest.mark.requires_vmaas]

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

_UNKNOWN_CREATE_DETAIL = re.compile(r"^ComputeInstance ID (?P<id>[^ ]+) may exist; use get_resource to check it\.$")
_CONFIRMATION_RETRIES = 3
_CONFIRMATION_RETRY_DELAY = 2


def _discover_id(client: MCPClient, resource_type: str, *, by_id: str | None = None, by_name: str | None = None) -> str:
    if (by_id is None) == (by_name is None):
        raise ValueError("Discover exactly one resource by ID or name")
    field = "id" if by_id is not None else "metadata.name"
    value = by_id if by_id is not None else by_name
    items = _resource_items(client, resource_type, field=field, value=value)
    assert len(items) == 1, f"Expected one {resource_type} for {value}, found {len(items)}"
    return items[0]["id"]


def _resource_items(client: MCPClient, resource_type: str, *, field: str, value: str) -> list[dict[str, Any]]:
    result = client.call_tool(
        "list_resources", {"resource_type": resource_type, "filter": f"this.{field} == {json.dumps(value)}"}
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
    return _labeled_resource_count(
        k8s,
        resource="virtualmachineinstance",
        namespace=vm_namespace,
        label=f"osac.openshift.io/computeinstance={compute_instance_name}",
    )


def _labeled_resource_count(k8s: K8sClient, *, resource: str, namespace: str, label: str) -> int:
    output = run(*k8s.base_args(), "get", resource, "-n", namespace, "-l", label, "-o", "json")
    return len(json.loads(output).get("items", []))


def _compute_instance_cr_count(k8s: K8sClient, *, uuid: str) -> int:
    return _labeled_resource_count(
        k8s, resource="computeinstance", namespace=k8s.namespace, label=f"osac.openshift.io/computeinstance-uuid={uuid}"
    )


def _provider_vm_count(k8s: K8sClient, *, vm_namespace: str, compute_instance_name: str) -> int:
    return _labeled_resource_count(
        k8s,
        resource="virtualmachine",
        namespace=vm_namespace,
        label=f"osac.openshift.io/computeinstance={compute_instance_name}",
    )


def _wait_for_labeled_resource_removal(
    k8s: K8sClient,
    *,
    resource: str,
    namespace: str,
    label: str,
    description: str,
    resource_kind: WaitResourceKind,
    resource_id: str,
) -> None:
    poll_until(
        fn=lambda: _labeled_resource_count(k8s, resource=resource, namespace=namespace, label=label),
        until=lambda count: count == 0,
        retry_on_error=True,
        retries=120,
        delay=5,
        description=description,
        resource_kind=resource_kind,
        resource_id=resource_id,
    )


def _candidate_compute_instance_id(error: MCPToolError) -> str | None:
    if error.envelope.get("category") != "unknown_outcome":
        return None
    for detail in error.envelope.get("details", []):
        if isinstance(detail, str) and (match := _UNKNOWN_CREATE_DETAIL.fullmatch(detail)):
            return match.group("id")
    return None


def _confirmed_candidate_compute_instance(
    grpc: GRPCClient, *, candidate_id: str, project: str
) -> dict[str, Any] | None:
    for attempt in range(_CONFIRMATION_RETRIES):
        try:
            response = grpc.get_compute_instance(ci_id=candidate_id)
        except (subprocess.CalledProcessError, CommandTimedOut) as exc:
            if isinstance(exc, subprocess.CalledProcessError) and exc.returncode == _GRPCURL_NOT_FOUND_EXIT_CODE:
                return None
            if attempt == _CONFIRMATION_RETRIES - 1:
                raise
            time.sleep(_CONFIRMATION_RETRY_DELAY)
            continue

        instance = response.get("object", {})
        metadata = instance.get("metadata", {})
        if instance.get("id") != candidate_id or metadata.get("project") != project:
            raise RuntimeError(f"Candidate ComputeInstance {candidate_id} did not match the test project")
        return instance
    raise RuntimeError(f"Could not confirm ComputeInstance {candidate_id}")


def _compute_instance_cleanup_cr_name(k8s: K8sClient, *, uuid: str, current_name: str | None) -> str | None:
    if current_name is not None:
        return current_name
    try:
        return k8s.get_compute_instance_name(uuid=uuid, checked=False) or None
    except CommandTimedOut:
        return None


def _wait_for_compute_instance_cr_removal(k8s: K8sClient, *, uuid: str) -> None:
    _wait_for_labeled_resource_removal(
        k8s,
        resource="computeinstance",
        namespace=k8s.namespace,
        label=f"osac.openshift.io/computeinstance-uuid={uuid}",
        description=f"ComputeInstance CRs for {uuid} removal",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=uuid,
    )


def _delete_confirmed_compute_instance(
    grpc: GRPCClient, k8s: K8sClient, *, ci_id: str, current_name: str | None
) -> str | None:
    compute_instance_name = _compute_instance_cleanup_cr_name(k8s, uuid=ci_id, current_name=current_name)
    grpc.delete_compute_instance(ci_id=ci_id)
    _wait_for_compute_instance_cr_removal(k8s, uuid=ci_id)
    return compute_instance_name


def _wait_for_provider_vm_removal(k8s: K8sClient, *, vm_namespace: str, compute_instance_name: str) -> None:
    _wait_for_labeled_resource_removal(
        k8s,
        resource="virtualmachine",
        namespace=vm_namespace,
        label=f"osac.openshift.io/computeinstance={compute_instance_name}",
        description=f"{compute_instance_name} VirtualMachine removal",
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE,
        resource_id=compute_instance_name,
    )
    _wait_for_labeled_resource_removal(
        k8s,
        resource="virtualmachineinstance",
        namespace=vm_namespace,
        label=f"osac.openshift.io/computeinstance={compute_instance_name}",
        description=f"{compute_instance_name} VirtualMachineInstance removal",
        resource_kind=WaitResourceKind.VIRTUAL_MACHINE_INSTANCE,
        resource_id=compute_instance_name,
    )


def _assert_single_project_vm(
    admin: MCPClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    *,
    project: str,
    instance_id: str,
    compute_instance_name: str,
    vm_namespace: str,
) -> None:
    project_instances = _resource_items(admin, "compute_instance", field="metadata.project", value=project)
    assert [item["id"] for item in project_instances] == [instance_id]
    assert _compute_instance_cr_count(k8s_hub_client, uuid=instance_id) == 1
    assert (
        _provider_vm_count(k8s_virt_client, vm_namespace=vm_namespace, compute_instance_name=compute_instance_name) == 1
    )


def _current_compute_instance_version(grpc: GRPCClient, instance_id: str) -> int:
    instance = grpc.get_compute_instance(ci_id=instance_id)["object"]
    return instance["metadata"]["version"]


def _timestamp_at_least(actual: str, expected: str) -> bool:
    try:
        return datetime.fromisoformat(actual.replace("Z", "+00:00")) >= datetime.fromisoformat(
            expected.replace("Z", "+00:00")
        )
    except ValueError:
        return False


def _is_stale_version_error(error: MCPToolError) -> bool:
    return (
        error.envelope.get("category") == "conflict"
        and error.envelope.get("grpc_code") == "Aborted"
        and error.envelope.get("message") == "The resource version is stale. Retrieve the current version and retry."
    )


def _call_with_current_version(
    admin: MCPClient, grpc: GRPCClient, tool: str, arguments: dict[str, Any], instance_id: str
) -> dict[str, Any]:
    request = dict(arguments)
    for attempt in range(5):
        request["version"] = _current_compute_instance_version(grpc, instance_id)
        try:
            return admin.call_tool(tool, request)
        except MCPToolError as error:
            if attempt == 4 or not _is_stale_version_error(error):
                raise
    raise AssertionError("Compute instance version retry loop did not run")


def _matched_compute_instance_and_outcome(
    grpc: GRPCClient, fresh: MCPClient, instance_id: str, restart_requested_at: str
) -> tuple[dict[str, Any], dict[str, Any]]:
    def read_pair() -> tuple[dict[str, Any], dict[str, Any]] | None:
        public_instance = grpc.get_compute_instance(ci_id=instance_id)["object"]
        outcome = fresh.call_tool(
            "get_resource_outcome", {"resource_type": "compute_instance", "resource_id": instance_id}
        )
        public_last_restarted_at = public_instance.get("status", {}).get("lastRestartedAt", "")
        outcome_last_restarted_at = outcome.get("timing", {}).get("last_restarted_at", "")
        if (
            outcome["resource"]["version"] == public_instance["metadata"]["version"]
            and _timestamp_at_least(public_last_restarted_at, restart_requested_at)
            and _timestamp_at_least(outcome_last_restarted_at, restart_requested_at)
        ):
            return public_instance, outcome
        return None

    return poll_until(
        fn=read_pair,
        until=lambda pair: pair is not None,
        retries=60,
        delay=5,
        description=f"Compute instance {instance_id} matched public and outcome versions",
        resource_kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=instance_id,
    )


def test_deployed_vm_lifecycle_and_write_safety(
    request: pytest.FixtureRequest,
    mcp_client_factory: Callable[..., MCPClient],
    mcp_reader_credentials: dict[str, str],
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    k8s_virt_client: K8sClient,
    mcp_catalog_item: str,
    mcp_project: dict[str, str],
    mcp_networking: dict[str, str],
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
    networking_provisioning_enabled: bool,
) -> None:
    admin = mcp_client_factory()
    instance_id: str | None = None
    compute_instance_name: str | None = None
    provider_vm_namespace: str | None = None
    deleted_with_mcp = False
    guest_snapshot: dict[str, str] = {}

    def cleanup_lifecycle_vm() -> None:
        nonlocal compute_instance_name
        if instance_id is not None and not deleted_with_mcp:
            candidate = _confirmed_candidate_compute_instance(
                grpc, candidate_id=instance_id, project=mcp_project["name"]
            )
            if candidate is not None:
                compute_instance_name = _delete_confirmed_compute_instance(
                    grpc, k8s_hub_client, ci_id=instance_id, current_name=compute_instance_name
                )
            elif compute_instance_name is not None:
                _wait_for_compute_instance_cr_removal(k8s_hub_client, uuid=instance_id)
        if compute_instance_name is not None and provider_vm_namespace is not None:
            _wait_for_provider_vm_removal(
                k8s_virt_client, vm_namespace=provider_vm_namespace, compute_instance_name=compute_instance_name
            )
        if instance_id is not None:
            wait_for_grpc_removal(grpc=grpc, uuid=instance_id)

    request.addfinalizer(cleanup_lifecycle_vm)
    snapshot_name = unique_name("mcp-guest")
    stack.register_guest_snapshot(snapshot_name, [guest_snapshot], identity_file=None)
    request.addfinalizer(lambda: stack.unregister_guest_snapshot(snapshot_name))
    try:
        tool_names = {tool["name"] for tool in admin.list_tools()}
        assert tool_names >= _REQUIRED_TOOLS

        catalog_item_id = _discover_id(admin, "compute_instance_catalog_item", by_id=mcp_catalog_item)
        project_id = _discover_id(admin, "project", by_name=mcp_project["name"])
        disk_image_id = _discover_id(admin, "disk_image", by_name=default_disk_image)
        instance_type_id = _discover_id(admin, "instance_type", by_name=default_instance_type)
        storage_tier_id = _discover_id(admin, "storage_tier", by_name=default_storage_tier)
        subnet_id = _discover_id(admin, "subnet", by_id=mcp_networking["subnet_id"])
        security_group_id = _discover_id(admin, "security_group", by_id=mcp_networking["security_group_id"])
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
            denied_vm_id: str | None = None
            denied_vm_cr_name: str | None = None
            try:
                try:
                    denied_result = reader.call_tool(
                        "create_compute_instance", {"name": denied_name, **create_arguments}
                    )
                except MCPToolError as denied_write:
                    denied_vm_id = _candidate_compute_instance_id(denied_write)
                    _assert_authorization_error(denied_write)
                else:
                    denied_vm_id = denied_result["id"]
                    denied_vm_cr_name = wait_for_cr(k8s=k8s_hub_client, uuid=denied_vm_id)
                    raise AssertionError("Reader unexpectedly created a compute instance")
                assert _resource_items(admin, "compute_instance", field="metadata.name", value=denied_name) == []
            finally:
                if denied_vm_id is not None:
                    denied_candidate = _confirmed_candidate_compute_instance(
                        grpc, candidate_id=denied_vm_id, project=mcp_project["name"]
                    )
                    if denied_candidate is not None:
                        denied_vm_cr_name = _delete_confirmed_compute_instance(
                            grpc, k8s_hub_client, ci_id=denied_vm_id, current_name=denied_vm_cr_name
                        )
                    elif denied_vm_cr_name is not None:
                        _wait_for_compute_instance_cr_removal(k8s_hub_client, uuid=denied_vm_id)
                    wait_for_grpc_removal(grpc=grpc, uuid=denied_vm_id)

            blocked_subnet_name = unique_name("mcp-blocked-subnet")
            blocked_subnet_id: str | None = None
            try:
                try:
                    blocked_result = reader.call_tool(
                        "create_network_resource",
                        {
                            "resource_type": "subnet",
                            "name": blocked_subnet_name,
                            "virtual_network_id": mcp_networking["virtual_network_id"],
                            "ipv4_cidr": mcp_networking["blocked_subnet_cidr"],
                        },
                    )
                except MCPToolError as blocked_prerequisite:
                    _assert_authorization_error(blocked_prerequisite)
                else:
                    blocked_subnet_id = blocked_result["id"]
                    raise AssertionError("Reader unexpectedly created a subnet")
                assert _resource_items(admin, "subnet", field="metadata.name", value=blocked_subnet_name) == []
            finally:
                if blocked_subnet_id is not None:
                    grpc.delete_subnet(subnet_id=blocked_subnet_id)
                    wait_for_subnet_grpc_removal(grpc=grpc, subnet_id=blocked_subnet_id)
        finally:
            reader.close()

        try:
            instance_name = unique_name("mcp-lifecycle-vm")
            try:
                created = admin.call_tool("create_compute_instance", {"name": instance_name, **create_arguments})
            except MCPToolError as create_error:
                instance_id = _candidate_compute_instance_id(create_error)
                raise
            instance_id = created["id"]
            guest_snapshot.update(name=instance_id, cr="", vm_namespace="")
            version = created["version"]
            compute_instance_name = wait_for_cr(k8s=k8s_hub_client, uuid=instance_id)
            guest_snapshot["cr"] = compute_instance_name
            wait_for_provision(k8s=k8s_hub_client, name=compute_instance_name)
            wait_for_running(k8s=k8s_hub_client, name=compute_instance_name)
            vm_namespace = k8s_hub_client.get_compute_instance_vm_namespace(name=compute_instance_name)
            provider_vm_namespace = vm_namespace
            guest_snapshot["vm_namespace"] = vm_namespace
            original_vmi_timestamp = k8s_virt_client.get_vmi_creation_timestamp(
                vmi_namespace=vm_namespace, compute_instance_name=compute_instance_name
            )
            assert original_vmi_timestamp != ""
            assert (
                _provider_vm_count(
                    k8s_virt_client, vm_namespace=vm_namespace, compute_instance_name=compute_instance_name
                )
                == 1
            )
            _assert_single_project_vm(
                admin,
                k8s_hub_client,
                k8s_virt_client,
                project=mcp_project["name"],
                instance_id=instance_id,
                compute_instance_name=compute_instance_name,
                vm_namespace=vm_namespace,
            )
            assert (
                _vmi_count(k8s_virt_client, vm_namespace=vm_namespace, compute_instance_name=compute_instance_name) == 1
            )

            updated = _call_with_current_version(
                admin, grpc, "update_compute_instance", {"id": instance_id, "run_strategy": "HALTED"}, instance_id
            )
            assert updated["id"] == instance_id
            assert updated["version"] > version
            version = updated["version"]
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Stopped"
            )

            started = _call_with_current_version(
                admin, grpc, "set_compute_instance_power", {"id": instance_id, "action": "start"}, instance_id
            )
            assert started["run_strategy"] == "ALWAYS"
            assert started["version"] > version
            version = started["version"]
            wait_for_running(k8s=k8s_hub_client, name=compute_instance_name)
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Running"
            )

            stopped = _call_with_current_version(
                admin, grpc, "set_compute_instance_power", {"id": instance_id, "action": "stop"}, instance_id
            )
            assert stopped["run_strategy"] == "HALTED"
            assert stopped["version"] > version
            version = stopped["version"]
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Stopped"
            )

            started_again = _call_with_current_version(
                admin, grpc, "set_compute_instance_power", {"id": instance_id, "action": "start"}, instance_id
            )
            assert started_again["run_strategy"] == "ALWAYS"
            assert started_again["version"] > version
            version = started_again["version"]
            wait_for_running(k8s=k8s_hub_client, name=compute_instance_name)
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Running"
            )

            restart_vmi_timestamp = k8s_virt_client.get_vmi_creation_timestamp(
                vmi_namespace=vm_namespace, compute_instance_name=compute_instance_name
            )
            assert restart_vmi_timestamp != ""
            restarted = _call_with_current_version(
                admin, grpc, "restart_compute_instance", {"id": instance_id}, instance_id
            )
            assert restarted["restart_requested_at"] != ""
            version = restarted["version"]
            wait_for_new_vmi(
                k8s=k8s_virt_client,
                vmi_namespace=vm_namespace,
                compute_instance_name=compute_instance_name,
                initial_timestamp=restart_vmi_timestamp,
            )
            _wait_for_vm_status(
                k8s_virt_client, name=compute_instance_name, vm_namespace=vm_namespace, expected="Running"
            )
            assert (
                _vmi_count(k8s_virt_client, vm_namespace=vm_namespace, compute_instance_name=compute_instance_name) == 1
            )

            admin.close()
            fresh = mcp_client_factory()
            try:
                resource = fresh.call_tool("get_resource", {"resource_type": "compute_instance", "id": instance_id})
                assert resource["resource"]["id"] == instance_id

                public_instance, outcome = _matched_compute_instance_and_outcome(
                    grpc, fresh, instance_id, restarted["restart_requested_at"]
                )
                assert outcome["resource"] == {
                    "type": "compute_instance",
                    "id": instance_id,
                    "version": public_instance["metadata"]["version"],
                }
                assert outcome["lifecycle_state"] == "unknown"
                assert outcome["conditions"] == []
                assert outcome["timing"]["observed_at"] != ""
                assert outcome["timing"]["last_restarted_at"] != ""
                facts = {fact["name"]: fact["value"] for fact in outcome["facts"]}
                public_interfaces = public_instance.get("status", {}).get("interfaces", [])
                public_internal_ip = next(
                    (interface.get("ipAddress", "") for interface in public_interfaces if interface.get("ipAddress")),
                    "",
                )
                assert public_internal_ip != ""
                assert facts.get("internal_ip_address") == public_internal_ip
                assert facts.get("instance_type_id") == instance_type_id
                if networking_provisioning_enabled:
                    assert facts.get("network_attachment.0.subnet_id") == subnet_id
                else:
                    assert facts.get("network_attachment.0.subnet_id") is None
                assert "readiness_freshness" in outcome["unknowns"]
                assert (
                    "Call get_resource_outcome again when more evidence is needed; "
                    "this result does not indicate whether reconciliation is active."
                ) in outcome["next_actions"]

                deleted = fresh.call_tool("delete_compute_instance", {"id": instance_id})
                assert deleted["id"] == instance_id
                deleted_with_mcp = True
            finally:
                fresh.close()

            _wait_for_compute_instance_cr_removal(k8s_hub_client, uuid=instance_id)
            _wait_for_provider_vm_removal(
                k8s_virt_client, vm_namespace=vm_namespace, compute_instance_name=compute_instance_name
            )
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
            admin.close()
    finally:
        admin.close()
