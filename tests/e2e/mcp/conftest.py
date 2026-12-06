from __future__ import annotations

import json
import re
import secrets
import subprocess
from collections.abc import Callable, Iterator
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_grpc_security_group_ready,
    wait_for_grpc_subnet_ready,
    wait_for_grpc_virtual_network_ready,
    wait_for_security_group_cr,
    wait_for_security_group_deletion,
    wait_for_security_group_ready,
    wait_for_subnet_cr,
    wait_for_subnet_deletion,
    wait_for_subnet_ready,
    wait_for_virtual_network_cr,
    wait_for_virtual_network_deletion,
    wait_for_virtual_network_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.keycloak_admin import (
    delete_user_by_username,
    get_admin_token,
    get_user_id,
    keycloak_admin_request,
    provision_organization_password_user,
    wait_for_organization,
)
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState, env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPClient, get_mcp_token
from tests.e2e.vmaas.conftest import (
    default_disk_image,
    default_instance_type,
    k8s_virt_client,
    test_run_id,
    vm_template,
)

__all__ = ["default_disk_image", "default_instance_type", "k8s_virt_client", "test_run_id", "vm_template"]

_GRPC_NOT_FOUND_RE = re.compile(r"(?m)^\s*Code:\s*NotFound\s*$")


def _is_grpc_not_found(exc: subprocess.CalledProcessError) -> bool:
    output = f"{exc.stdout or ''}\n{exc.stderr or ''}"
    return _GRPC_NOT_FOUND_RE.search(output) is not None


def _describe_cleanup_error(exc: BaseException) -> str:
    if isinstance(exc, CommandFailed | CommandTimedOut | StuckState):
        return f"{type(exc).__name__}: {exc}"
    return type(exc).__name__


def _wait_for_public_api_removal(
    grpc: GRPCClient, *, service: str, resource_id: str, resource_kind: WaitResourceKind
) -> None:
    def _is_removed() -> bool:
        try:
            grpc.call(service=service, data={"id": resource_id})
        except subprocess.CalledProcessError as exc:
            if _is_grpc_not_found(exc):
                return True
            raise
        return False

    poll_until(
        fn=_is_removed,
        until=lambda removed: removed is True,
        retry_on_error=True,
        retries=120,
        delay=5,
        description=f"{resource_kind.value} {resource_id} API removal",
        resource_kind=resource_kind,
        resource_id=resource_id,
    )


def _cleanup_networking_resource(
    grpc: GRPCClient,
    k8s: K8sClient,
    *,
    resource_id: str | None,
    cr_name: str | None,
    delete: Callable[[], None],
    wait_for_cr_deletion: Callable[..., None],
    get_service: str,
    resource_kind: WaitResourceKind,
    cleanup_errors: list[str],
) -> bool:
    if resource_id is None:
        return True
    try:
        try:
            delete()
        except subprocess.CalledProcessError as exc:
            if not _is_grpc_not_found(exc):
                raise
        if cr_name is not None:
            wait_for_cr_deletion(k8s=k8s, name=cr_name)
        _wait_for_public_api_removal(grpc, service=get_service, resource_id=resource_id, resource_kind=resource_kind)
    except Exception as exc:
        cleanup_errors.append(f"{resource_kind.value}: {_describe_cleanup_error(exc)}")
        return False
    return True


@pytest.fixture(scope="session")
def mcp_url(namespace: str, cluster_domain: str) -> str:
    return env("OSAC_MCP_URL", f"https://fulfillment-mcp-server-{namespace}.{cluster_domain}")


@pytest.fixture
def mcp_catalog_item(grpc: GRPCClient, vm_template: str) -> Iterator[str]:
    fields: dict[str, Any] = {
        "instance_type": {"editable": {}},
        "disk_image": {"editable": {}},
        "boot_disk": {"size_gib": {"editable": {}}, "storage_tier": {"editable": {}}},
        "run_strategy": {"editable": {}},
        "network_attachments": {"editable": {}},
    }
    catalog_item_id = grpc.create_compute_instance_catalog_item(
        name=unique_name("mcp-vm-catalog"), template=vm_template, published=True, fields=fields
    )
    yield catalog_item_id
    grpc.delete_compute_instance_catalog_item(catalog_item_id=catalog_item_id)


@pytest.fixture
def mcp_project(
    grpc: GRPCClient, private_grpc: GRPCClient, jwt_tenant: str, mcp_reader_credentials: dict[str, str]
) -> Iterator[dict[str, str]]:
    project_name = unique_name("mcp-vm-project")
    project_id = grpc.create_project(name=project_name)
    membership_id: str | None = None
    try:
        response = private_grpc.call(
            service=f"{PRIVATE_API}.ProjectMemberships/Create",
            data={
                "object": {
                    "metadata": {
                        "name": unique_name("mcp-reader-membership"),
                        "tenant": jwt_tenant,
                        "project": project_name,
                    },
                    "spec": {
                        "role": "PROJECT_MEMBERSHIP_ROLE_VIEWER",
                        "users": [{"name": mcp_reader_credentials["username"]}],
                    },
                }
            },
        )
        membership_id = response["object"]["id"]
        poll_until(
            fn=lambda: (
                private_grpc.call(service=f"{PRIVATE_API}.ProjectMemberships/Get", data={"id": membership_id})["object"]
                .get("status", {})
                .get("state", "")
            ),
            until=lambda state: state == "PROJECT_MEMBERSHIP_STATE_READY",
            retries=60,
            delay=2,
            description=f"Project membership {membership_id} ready",
            resource_kind=WaitResourceKind.PROJECT_MEMBERSHIP,
            resource_id=membership_id,
        )
        yield {"name": project_name, "id": project_id}
    finally:
        if membership_id is not None:
            try:
                private_grpc.call(service=f"{PRIVATE_API}.ProjectMemberships/Delete", data={"id": membership_id})
            finally:
                grpc.delete_project(project_id=project_id)
        else:
            grpc.delete_project(project_id=project_id)


@pytest.fixture
def mcp_networking(
    grpc: GRPCClient, k8s_hub_client: K8sClient, mcp_project: dict[str, str]
) -> Iterator[dict[str, str]]:
    project = mcp_project["name"]
    virtual_network_id: str | None = None
    virtual_network_cr_name: str | None = None
    subnet_id: str | None = None
    subnet_cr_name: str | None = None
    security_group_id: str | None = None
    security_group_cr_name: str | None = None

    try:
        virtual_network_id = grpc.create_virtual_network(
            name=unique_name("mcp-vn"), ipv4_cidr="172.21.0.0/16", project=project
        )
        virtual_network_cr_name = wait_for_virtual_network_cr(k8s=k8s_hub_client, uuid=virtual_network_id)
        wait_for_virtual_network_ready(k8s=k8s_hub_client, name=virtual_network_cr_name)
        wait_for_grpc_virtual_network_ready(grpc=grpc, vn_id=virtual_network_id)

        subnet_id = grpc.create_subnet(
            name=unique_name("mcp-subnet"),
            virtual_network=virtual_network_id,
            ipv4_cidr="172.21.100.0/24",
            project=project,
        )
        subnet_cr_name = wait_for_subnet_cr(k8s=k8s_hub_client, uuid=subnet_id)
        wait_for_subnet_ready(k8s=k8s_hub_client, name=subnet_cr_name)
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_id)

        security_group_id = grpc.create_security_group_with_rules(
            name=unique_name("mcp-sg"),
            virtual_network=virtual_network_id,
            ingress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            egress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            project=project,
        )
        security_group_cr_name = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=security_group_id)
        wait_for_security_group_ready(k8s=k8s_hub_client, name=security_group_cr_name)
        wait_for_grpc_security_group_ready(grpc=grpc, sg_id=security_group_id)

        yield {"virtual_network_id": virtual_network_id, "subnet_id": subnet_id, "security_group_id": security_group_id}
    finally:
        cleanup_errors: list[str] = []
        security_group_removed = _cleanup_networking_resource(
            grpc,
            k8s_hub_client,
            resource_id=security_group_id,
            cr_name=security_group_cr_name,
            delete=lambda: grpc.delete_security_group(sg_id=security_group_id),
            wait_for_cr_deletion=wait_for_security_group_deletion,
            get_service=f"{PUBLIC_API}.SecurityGroups/Get",
            resource_kind=WaitResourceKind.SECURITY_GROUP,
            cleanup_errors=cleanup_errors,
        )
        subnet_removed = _cleanup_networking_resource(
            grpc,
            k8s_hub_client,
            resource_id=subnet_id,
            cr_name=subnet_cr_name,
            delete=lambda: grpc.delete_subnet(subnet_id=subnet_id),
            wait_for_cr_deletion=wait_for_subnet_deletion,
            get_service=f"{PUBLIC_API}.Subnets/Get",
            resource_kind=WaitResourceKind.SUBNET,
            cleanup_errors=cleanup_errors,
        )
        if virtual_network_id is not None and security_group_removed and subnet_removed:
            _cleanup_networking_resource(
                grpc,
                k8s_hub_client,
                resource_id=virtual_network_id,
                cr_name=virtual_network_cr_name,
                delete=lambda: grpc.delete_virtual_network(vn_id=virtual_network_id),
                wait_for_cr_deletion=wait_for_virtual_network_deletion,
                get_service=f"{PUBLIC_API}.VirtualNetworks/Get",
                resource_kind=WaitResourceKind.VIRTUAL_NETWORK,
                cleanup_errors=cleanup_errors,
            )
        elif virtual_network_id is not None:
            cleanup_errors.append("VirtualNetwork: cleanup skipped because a child resource was not removed")
        if cleanup_errors:
            raise RuntimeError(f"MCP networking cleanup failed: {'; '.join(cleanup_errors)}")


def _assign_tenant_reader_role(*, keycloak_url: str, admin_token: str, user_id: str) -> None:
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url, admin_token=admin_token, method="GET", path="/roles/tenant-reader"
    )
    if status != 200:
        raise RuntimeError("Keycloak tenant-reader role is unavailable")
    role = json.loads(body)
    if not role.get("id"):
        raise RuntimeError("Keycloak tenant-reader role has no ID")
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="POST",
        path=f"/users/{user_id}/role-mappings/realm",
        data=[role],
    )
    if status not in {201, 204, 409}:
        raise RuntimeError("Failed to assign the Keycloak tenant-reader role")


@pytest.fixture
def mcp_reader_credentials(
    keycloak_url: str, keycloak_admin_password: str, jwt_tenant: str, private_grpc: GRPCClient
) -> Iterator[dict[str, str]]:
    username = unique_name("mcp-reader")
    password = secrets.token_urlsafe(24)
    admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
    organization_id = wait_for_organization(keycloak_url=keycloak_url, admin_token=admin_token, org_name=jwt_tenant)
    fulfillment_user_id: str | None = None
    try:
        provision_organization_password_user(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            org_id=organization_id,
            org_name=jwt_tenant,
            username=username,
            password=password,
        )
        user_id = get_user_id(keycloak_url=keycloak_url, admin_token=admin_token, username=username)
        _assign_tenant_reader_role(keycloak_url=keycloak_url, admin_token=admin_token, user_id=user_id)
        response = private_grpc.call(
            service=f"{PRIVATE_API}.Users/Create",
            data={
                "object": {
                    "metadata": {"name": username, "tenant": jwt_tenant},
                    "spec": {"username": username, "enabled": True},
                }
            },
        )
        fulfillment_user_id = response.get("object", {}).get("id")
        yield {"username": username, "password": password}
    finally:
        try:
            if fulfillment_user_id is not None:
                try:
                    private_grpc.call(service=f"{PRIVATE_API}.Users/Delete", data={"id": fulfillment_user_id})
                except subprocess.CalledProcessError as exc:
                    output = ((exc.stdout or "") + (exc.stderr or "")).lower()
                    if "not found" not in output:
                        raise
        finally:
            admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
            delete_user_by_username(keycloak_url=keycloak_url, admin_token=admin_token, username=username)


@pytest.fixture
def mcp_client_factory(
    mcp_url: str, keycloak_url: str, keycloak_realm: str, jwt_username: str, jwt_password: str
) -> Callable[..., MCPClient]:
    resource_url = f"{mcp_url.rstrip('/')}/"

    def factory(username: str = jwt_username, password: str = jwt_password) -> MCPClient:
        client = MCPClient(
            endpoint=mcp_url,
            token_factory=lambda: get_mcp_token(
                keycloak_url=keycloak_url,
                realm=keycloak_realm,
                username=username,
                password=password,
                resource_url=resource_url,
            ),
        )
        try:
            client.connect()
        except BaseException:
            client.close()
            raise
        return client

    return factory
