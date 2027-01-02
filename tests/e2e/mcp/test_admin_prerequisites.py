from __future__ import annotations

import json
from collections.abc import Callable
from contextlib import ExitStack, suppress
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_provision,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPClient, MCPToolError
from tests.e2e.mcp.helpers import describe_cleanup_error, discover_id

pytestmark = [pytest.mark.mcp, pytest.mark.regression, pytest.mark.requires_vmaas]

_REQUIRED_TOOLS = {
    "list_resources",
    "get_resource",
    "create_project",
    "update_project",
    "create_catalog_offering",
    "update_catalog_offering",
    "publish_catalog_offering",
    "create_compute_instance",
    "delete_compute_instance",
}


def _resource_items(
    client: MCPClient, resource_type: str, *, by_id: str | None = None, by_name: str | None = None
) -> list[dict[str, Any]]:
    if (by_id is None) == (by_name is None):
        raise ValueError("Look up exactly one resource by ID or name")
    field = "this.id" if by_id is not None else "this.metadata.name"
    value = by_id if by_id is not None else by_name
    result = client.call_tool(
        "list_resources",
        {"resource_type": resource_type, "filter": f"{field} == {json.dumps(value)}"},
        require_structured=True,
    )
    return result.get("items", [])


def _assert_authorization_error(error: MCPToolError) -> None:
    assert error.envelope["category"] == "authorization"
    assert error.envelope["grpc_code"] == "PermissionDenied"
    assert error.envelope["retryable"] is False


def _assert_not_found_error(error: MCPToolError) -> None:
    assert error.envelope["category"] == "not_found"
    assert error.envelope["grpc_code"] == "NotFound"
    assert error.envelope["retryable"] is False


def _assert_invalid_request_error(error: MCPToolError) -> None:
    assert error.envelope["category"] == "invalid_request"
    assert error.envelope["grpc_code"] == "InvalidArgument"
    assert error.envelope["retryable"] is False


def _assert_stale_version_error(error: MCPToolError) -> None:
    assert error.envelope["category"] == "conflict"
    assert error.envelope["grpc_code"] == "Aborted"
    assert error.envelope["retryable"] is False


def _wait_for_project_active(grpc: GRPCClient, project_id: str) -> None:
    poll_until(
        fn=lambda: grpc.get_project(project_id=project_id)["object"].get("status", {}).get("state", ""),
        until=lambda state: state == "PROJECT_STATE_ACTIVE",
        retries=60,
        delay=2,
        description=f"Project {project_id} active",
        resource_kind=WaitResourceKind.PROJECT,
        resource_id=project_id,
    )


def _private_catalog_item(private_grpc: GRPCClient, catalog_item_id: str) -> dict[str, Any]:
    response = private_grpc.call(service=f"{PRIVATE_API}.ComputeInstanceCatalogItems/Get", data={"id": catalog_item_id})
    return response["object"]


def _delete_private_catalog_item(private_grpc: GRPCClient, catalog_item_id: str) -> None:
    private_grpc.call(service=f"{PRIVATE_API}.ComputeInstanceCatalogItems/Delete", data={"id": catalog_item_id})


def _attempt_cleanup(label: str, action: Callable[[], None], failures: list[str]) -> None:
    try:
        action()
    except Exception as exc:
        failures.append(f"{label}: {describe_cleanup_error(exc)}")


def _cleanup_administration_test(
    *,
    clients: list[MCPClient],
    compute_instance_id: str | None,
    compute_instance_name: str | None,
    unexpected_compute_instance_id: str | None,
    deleted_with_mcp: bool,
    offering_ids: tuple[str | None, ...],
    project_ids: tuple[str | None, ...],
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    private_grpc: GRPCClient,
) -> list[str]:
    failures: list[str] = []
    for client in clients:
        _attempt_cleanup("MCP session close", client.close, failures)
    if compute_instance_id is not None and not deleted_with_mcp:
        _attempt_cleanup("VM deletion", lambda: grpc.delete_compute_instance(ci_id=compute_instance_id), failures)
    if compute_instance_name is not None:
        _attempt_cleanup(
            "VM CR deletion wait", lambda: wait_for_deletion(k8s=k8s_hub_client, name=compute_instance_name), failures
        )
    if compute_instance_id is not None:
        _attempt_cleanup(
            "VM Fulfillment removal wait", lambda: wait_for_grpc_removal(grpc=grpc, uuid=compute_instance_id), failures
        )
    if unexpected_compute_instance_id is not None:
        _attempt_cleanup(
            "Unexpected VM deletion",
            lambda: grpc.delete_compute_instance(ci_id=unexpected_compute_instance_id),
            failures,
        )
        _attempt_cleanup(
            "Unexpected VM Fulfillment removal wait",
            lambda: wait_for_grpc_removal(grpc=grpc, uuid=unexpected_compute_instance_id),
            failures,
        )
    for offering_id in offering_ids:
        if offering_id is not None:
            _attempt_cleanup(
                f"offering {offering_id} deletion",
                lambda offering_id=offering_id: _delete_private_catalog_item(private_grpc, offering_id),
                failures,
            )
    for project_id in project_ids:
        if project_id is not None:
            _attempt_cleanup(
                f"Project {project_id} deletion",
                lambda project_id=project_id: grpc.delete_project(project_id=project_id),
                failures,
            )
    return failures


def test_project_and_catalog_administration_across_roles(
    request: pytest.FixtureRequest,
    mcp_client_factory: Callable[..., MCPClient],
    jwt_tenant: str,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    mcp_project: dict[str, str],
    mcp_networking: dict[str, str],
    default_instance_type: str,
    default_disk_image: str,
    default_storage_tier: str,
) -> None:
    jwt_password = request.getfixturevalue("jwt_password")
    reader_credentials = request.getfixturevalue("mcp_reader_credentials")
    provider_credentials = request.getfixturevalue("mcp_cloud_provider_admin_credentials")
    client_cleanup = ExitStack()
    try:
        tenant1_admin = mcp_client_factory()
        client_cleanup.callback(tenant1_admin.close)
        tenant2_admin = mcp_client_factory(username="tenant2_admin", password_provider=lambda: jwt_password)
        client_cleanup.callback(tenant2_admin.close)
        provider_admin = mcp_client_factory(
            username=provider_credentials["username"], password_provider=lambda: provider_credentials["password"]
        )
        client_cleanup.callback(provider_admin.close)
        reader = mcp_client_factory(
            username=reader_credentials["username"], password_provider=lambda: reader_credentials["password"]
        )
        client_cleanup.callback(reader.close)
    except BaseException:
        with suppress(BaseException):
            client_cleanup.close()
        raise
    clients = [tenant1_admin, tenant2_admin, provider_admin, reader]

    project_id: str | None = None
    tenant1_offering_id: str | None = None
    tenant2_offering_id: str | None = None
    provider_offering_id: str | None = None
    compute_instance_id: str | None = None
    compute_instance_name: str | None = None
    unexpected_offering_id: str | None = None
    unexpected_project_id: str | None = None
    unexpected_compute_instance_id: str | None = None
    deleted_with_mcp = False

    test_error: BaseException | None = None
    try:
        tools = {tool["name"]: tool for tool in tenant1_admin.list_tools()}
        assert set(tools) >= _REQUIRED_TOOLS
        publish_annotations = tools["publish_catalog_offering"].get("annotations", {})
        assert publish_annotations["readOnlyHint"] is False
        assert publish_annotations["destructiveHint"] is True
        assert publish_annotations["idempotentHint"] is False

        template_id = discover_id(tenant1_admin, "compute_instance_template", by_name=vm_template)
        with pytest.raises(MCPToolError) as missing_template:
            unexpected_offering_id = tenant1_admin.call_tool(
                "create_catalog_offering",
                {
                    "kind": "compute_instance",
                    "name": unique_name("mcp-missing-template"),
                    "template_id": unique_name("missing-template"),
                },
            )["id"]
        _assert_invalid_request_error(missing_template.value)

        project_name = unique_name("mcp-admin-project")
        created_project = tenant1_admin.call_tool(
            "create_project", {"name": project_name, "title": "Original title", "description": "Original description"}
        )
        project_id = created_project["id"]
        assert created_project["name"] == project_name
        assert created_project["state"] != ""
        _wait_for_project_active(grpc, project_id)

        initial_project = grpc.get_project(project_id=project_id)["object"]
        assert initial_project["metadata"]["tenant"] == jwt_tenant
        assert initial_project["spec"]["title"] == "Original title"
        assert initial_project["spec"]["description"] == "Original description"

        updated_title = tenant1_admin.call_tool("update_project", {"id": project_id, "title": "Updated title"})
        assert updated_title["version"] > initial_project["metadata"]["version"]
        after_title = grpc.get_project(project_id=project_id)["object"]
        assert after_title["spec"]["title"] == "Updated title"
        assert after_title["spec"]["description"] == "Original description"

        updated_description = tenant1_admin.call_tool(
            "update_project", {"id": project_id, "description": "Updated description"}
        )
        assert updated_description["version"] > after_title["metadata"]["version"]
        after_description = grpc.get_project(project_id=project_id)["object"]
        assert after_description["spec"]["title"] == "Updated title"
        assert after_description["spec"]["description"] == "Updated description"

        updated_title_again = tenant1_admin.call_tool("update_project", {"id": project_id, "title": "Final title"})
        assert updated_title_again["version"] > after_description["metadata"]["version"]
        final_project = grpc.get_project(project_id=project_id)["object"]
        assert final_project["spec"]["title"] == "Final title"
        assert final_project["spec"]["description"] == "Updated description"

        denied_project_name = unique_name("mcp-denied-project")
        with pytest.raises(MCPToolError) as denied_project:
            unexpected_project_id = reader.call_tool(
                "create_project", {"name": denied_project_name, "title": "Denied title"}
            )["id"]
        _assert_authorization_error(denied_project.value)
        assert _resource_items(tenant1_admin, "project", by_name=denied_project_name) == []

        with pytest.raises(MCPToolError) as denied_project_update:
            reader.call_tool("update_project", {"id": project_id, "title": "Reader title"})
        _assert_authorization_error(denied_project_update.value)
        after_reader_denial = grpc.get_project(project_id=project_id)["object"]
        assert after_reader_denial["spec"]["title"] == "Final title"
        assert after_reader_denial["metadata"]["version"] == final_project["metadata"]["version"]

        with pytest.raises(MCPToolError) as cross_tenant_project:
            tenant2_admin.call_tool("update_project", {"id": project_id, "title": "Tenant 2 title"})
        _assert_authorization_error(cross_tenant_project.value)
        after_cross_tenant_project = grpc.get_project(project_id=project_id)["object"]
        assert after_cross_tenant_project["spec"]["title"] == "Final title"
        assert after_cross_tenant_project["metadata"]["version"] == final_project["metadata"]["version"]

        tenant1_offering = tenant1_admin.call_tool(
            "create_catalog_offering",
            {
                "kind": "compute_instance",
                "name": unique_name("mcp-tenant1-offering"),
                "title": "Tenant 1 original",
                "description": "Tenant 1 original description",
                "template_id": template_id,
            },
        )
        tenant1_offering_id = tenant1_offering["id"]
        assert tenant1_offering["kind"] == "compute_instance"
        assert tenant1_offering["published"] is False
        assert tenant1_offering["request_id"] != ""

        tenant1_updated = tenant1_admin.call_tool(
            "update_catalog_offering",
            {
                "kind": "compute_instance",
                "id": tenant1_offering_id,
                "version": tenant1_offering["version"],
                "title": "Tenant 1 updated",
            },
        )
        assert tenant1_updated["version"] > tenant1_offering["version"]
        with pytest.raises(MCPToolError) as stale_offering:
            tenant1_admin.call_tool(
                "update_catalog_offering",
                {
                    "kind": "compute_instance",
                    "id": tenant1_offering_id,
                    "version": tenant1_offering["version"],
                    "title": "Stale title",
                },
            )
        _assert_stale_version_error(stale_offering.value)
        tenant1_version = tenant1_updated["version"]

        with pytest.raises(MCPToolError) as reader_offering_update:
            reader.call_tool(
                "update_catalog_offering",
                {
                    "kind": "compute_instance",
                    "id": tenant1_offering_id,
                    "version": tenant1_version,
                    "title": "Reader offering",
                },
            )
        _assert_authorization_error(reader_offering_update.value)
        with pytest.raises(MCPToolError) as cross_tenant_update:
            tenant2_admin.call_tool(
                "update_catalog_offering",
                {
                    "kind": "compute_instance",
                    "id": tenant1_offering_id,
                    "version": tenant1_version,
                    "title": "Tenant 2 offering",
                },
            )
        _assert_authorization_error(cross_tenant_update.value)
        with pytest.raises(MCPToolError) as cross_tenant_publish:
            tenant2_admin.call_tool(
                "publish_catalog_offering",
                {"kind": "compute_instance", "id": tenant1_offering_id, "version": tenant1_version},
            )
        _assert_authorization_error(cross_tenant_publish.value)
        tenant1_before_owner_publish = tenant1_admin.call_tool(
            "get_resource", {"resource_type": "compute_instance_catalog_item", "id": tenant1_offering_id}
        )
        assert tenant1_before_owner_publish["resource"]["version"] == tenant1_updated["version"]
        assert tenant1_before_owner_publish["resource"]["state"] == "unpublished"

        tenant1_published = tenant1_admin.call_tool(
            "publish_catalog_offering",
            {"kind": "compute_instance", "id": tenant1_offering_id, "version": tenant1_updated["version"]},
        )
        assert tenant1_published["published"] is True

        tenant2_offering = tenant2_admin.call_tool(
            "create_catalog_offering",
            {
                "kind": "compute_instance",
                "name": unique_name("mcp-tenant2-offering"),
                "title": "Tenant 2 offering",
                "description": "Tenant 2 description",
                "template_id": template_id,
            },
        )
        tenant2_offering_id = tenant2_offering["id"]
        tenant2_updated = tenant2_admin.call_tool(
            "update_catalog_offering",
            {
                "kind": "compute_instance",
                "id": tenant2_offering_id,
                "version": tenant2_offering["version"],
                "description": "Tenant 2 updated description",
            },
        )
        tenant2_published = tenant2_admin.call_tool(
            "publish_catalog_offering",
            {"kind": "compute_instance", "id": tenant2_offering_id, "version": tenant2_updated["version"]},
        )
        assert tenant2_published["published"] is True

        provider_offering = provider_admin.call_tool(
            "create_catalog_offering",
            {
                "kind": "compute_instance",
                "name": unique_name("mcp-provider-offering"),
                "title": "Provider offering",
                "description": "Provider description",
                "template_id": template_id,
            },
        )
        provider_offering_id = provider_offering["id"]
        provider_updated = provider_admin.call_tool(
            "update_catalog_offering",
            {
                "kind": "compute_instance",
                "id": provider_offering_id,
                "version": provider_offering["version"],
                "title": "Provider updated offering",
            },
        )
        provider_published = provider_admin.call_tool(
            "publish_catalog_offering",
            {"kind": "compute_instance", "id": provider_offering_id, "version": provider_updated["version"]},
        )
        assert provider_published["published"] is True

        tenant1_private = _private_catalog_item(private_grpc, tenant1_offering_id)
        tenant2_private = _private_catalog_item(private_grpc, tenant2_offering_id)
        provider_private = _private_catalog_item(private_grpc, provider_offering_id)
        assert tenant1_private["metadata"].get("tenant", "") == jwt_tenant
        assert tenant2_private["metadata"].get("tenant", "") == "tenant2"
        assert provider_private["metadata"].get("tenant", "") == "shared"

        assert _resource_items(tenant1_admin, "compute_instance_catalog_item", by_id=tenant1_offering_id)
        assert not _resource_items(tenant2_admin, "compute_instance_catalog_item", by_id=tenant1_offering_id)
        assert _resource_items(tenant2_admin, "compute_instance_catalog_item", by_id=tenant2_offering_id)
        assert not _resource_items(tenant1_admin, "compute_instance_catalog_item", by_id=tenant2_offering_id)
        assert _resource_items(tenant1_admin, "compute_instance_catalog_item", by_id=provider_offering_id)
        assert _resource_items(tenant2_admin, "compute_instance_catalog_item", by_id=provider_offering_id)
        assert _resource_items(reader, "compute_instance_catalog_item", by_id=tenant1_offering_id)
        assert _resource_items(reader, "compute_instance_catalog_item", by_id=provider_offering_id)

        disk_image_id = discover_id(tenant1_admin, "disk_image", by_name=default_disk_image)
        instance_type_id = discover_id(tenant1_admin, "instance_type", by_name=default_instance_type)
        storage_tier_id = discover_id(tenant1_admin, "storage_tier", by_name=default_storage_tier)
        subnet_id = discover_id(tenant1_admin, "subnet", by_id=mcp_networking["subnet_id"])
        security_group_id = discover_id(tenant1_admin, "security_group", by_id=mcp_networking["security_group_id"])
        create_arguments = {
            "catalog_item": tenant1_offering_id,
            "project_id": mcp_project["id"],
            "disk_image_id": disk_image_id,
            "instance_type_id": instance_type_id,
            "boot_disk": {"size_gib": 20, "storage_tier_id": storage_tier_id},
            "network_attachments": [{"subnet_id": subnet_id, "security_group_ids": [security_group_id]}],
        }
        missing_prerequisite_vm_name = unique_name("mcp-missing-project-vm")
        with pytest.raises(MCPToolError) as missing_project:
            unexpected_compute_instance_id = tenant1_admin.call_tool(
                "create_compute_instance",
                {
                    "name": missing_prerequisite_vm_name,
                    **create_arguments,
                    "project_id": unique_name("missing-project"),
                },
            )["id"]
        _assert_not_found_error(missing_project.value)
        assert _resource_items(tenant1_admin, "compute_instance", by_name=missing_prerequisite_vm_name) == []

        compute_instance_request_name = unique_name("mcp-admin-dependent-vm")
        created_instance = tenant1_admin.call_tool(
            "create_compute_instance", {"name": compute_instance_request_name, **create_arguments}
        )
        compute_instance_id = created_instance["id"]
        assert created_instance["state"] != "COMPUTE_INSTANCE_STATE_RUNNING"
        public_instance = grpc.get_compute_instance(ci_id=compute_instance_id)["object"]
        public_spec = public_instance["spec"]
        catalog_reference = public_spec.get("catalogItem", public_spec.get("catalog_item", {}))
        assert catalog_reference["id"] == tenant1_offering_id
        assert public_instance["metadata"]["project"] == mcp_project["name"]

        compute_instance_name = wait_for_cr(k8s=k8s_hub_client, uuid=compute_instance_id)
        wait_for_provision(k8s=k8s_hub_client, name=compute_instance_name)
        wait_for_running(k8s=k8s_hub_client, name=compute_instance_name)

        deleted_instance = tenant1_admin.call_tool("delete_compute_instance", {"id": compute_instance_id})
        assert deleted_instance["id"] == compute_instance_id
        assert deleted_instance["request_id"] != ""
        deleted_with_mcp = True
        wait_for_deletion(k8s=k8s_hub_client, name=compute_instance_name)
        wait_for_grpc_removal(grpc=grpc, uuid=compute_instance_id)
    except BaseException as exc:
        test_error = exc
    finally:
        cleanup_failures = _cleanup_administration_test(
            clients=clients,
            compute_instance_id=compute_instance_id,
            compute_instance_name=compute_instance_name,
            unexpected_compute_instance_id=unexpected_compute_instance_id,
            deleted_with_mcp=deleted_with_mcp,
            offering_ids=(tenant1_offering_id, tenant2_offering_id, provider_offering_id, unexpected_offering_id),
            project_ids=(project_id, unexpected_project_id),
            grpc=grpc,
            k8s_hub_client=k8s_hub_client,
            private_grpc=private_grpc,
        )
        try:
            client_cleanup.close()
        except BaseException as exc:
            cleanup_failures.append(f"MCP session close: {describe_cleanup_error(exc)}")
    if cleanup_failures:
        cleanup_error = RuntimeError(f"Administration test cleanup failed: {cleanup_failures}")
        if test_error is not None:
            raise cleanup_error from test_error
        raise cleanup_error
    if test_error is not None:
        raise test_error
