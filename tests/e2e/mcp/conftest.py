from __future__ import annotations

import contextlib
import json
import secrets
import subprocess
from collections.abc import Callable, Iterator
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import unique_name
from tests.e2e.core.keycloak_admin import (
    delete_user_by_username,
    ensure_realm_user,
    get_admin_token,
    get_user_id,
    keycloak_admin_request,
    provision_organization_password_user,
    set_user_password,
    wait_for_organization,
)
from tests.e2e.core.runner import env
from tests.e2e.mcp.client import MCPClient, get_mcp_token
from tests.e2e.vmaas.conftest import default_disk_image, default_instance_type, default_networking, vm_template

__all__ = ["default_disk_image", "default_instance_type", "default_networking", "vm_template"]


@pytest.fixture(scope="session")
def mcp_url(namespace: str, request: pytest.FixtureRequest) -> str:
    override = env("OSAC_MCP_URL", "")
    if override:
        return override
    cluster_domain = request.getfixturevalue("cluster_domain")
    return f"https://fulfillment-mcp-server-{namespace}.{cluster_domain}"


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
def mcp_project(grpc: GRPCClient) -> Iterator[dict[str, str]]:
    project_name = unique_name("mcp-vm-project")
    project_id = grpc.create_project(name=project_name)
    yield {"name": project_name, "id": project_id}
    grpc.delete_project(project_id=project_id)


def _assign_realm_role(*, keycloak_url: str, admin_token: str, user_id: str, role_name: str) -> None:
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url, admin_token=admin_token, method="GET", path=f"/roles/{role_name}"
    )
    if status != 200:
        raise RuntimeError(f"Keycloak {role_name} role is unavailable")
    role = json.loads(body)
    if not role.get("id"):
        raise RuntimeError(f"Keycloak {role_name} role has no ID")
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="POST",
        path=f"/users/{user_id}/role-mappings/realm",
        data=[role],
    )
    if status not in {201, 204, 409}:
        raise RuntimeError(f"Failed to assign the Keycloak {role_name} role")


@pytest.fixture
def mcp_reader_credentials(
    keycloak_url: str, keycloak_admin_password: str, jwt_tenant: str, private_grpc: GRPCClient
) -> Iterator[dict[str, str]]:
    username = unique_name("mcp-reader")
    password = secrets.token_urlsafe(24)
    admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
    organization_id = wait_for_organization(keycloak_url=keycloak_url, admin_token=admin_token, org_name=jwt_tenant)
    provision_organization_password_user(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        org_id=organization_id,
        org_name=jwt_tenant,
        username=username,
        password=password,
    )
    user_id = get_user_id(keycloak_url=keycloak_url, admin_token=admin_token, username=username)
    _assign_realm_role(keycloak_url=keycloak_url, admin_token=admin_token, user_id=user_id, role_name="tenant-reader")
    fulfillment_user_id: str | None = None
    try:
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
    except subprocess.CalledProcessError as exc:
        output = ((exc.stdout or "") + (exc.stderr or "")).lower()
        if "already exist" not in output:
            raise
    try:
        yield {"username": username, "password": password}
    finally:
        if fulfillment_user_id is not None:
            with contextlib.suppress(subprocess.CalledProcessError):
                private_grpc.call(service=f"{PRIVATE_API}.Users/Delete", data={"id": fulfillment_user_id})
        admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
        delete_user_by_username(keycloak_url=keycloak_url, admin_token=admin_token, username=username)


@pytest.fixture
def mcp_cloud_provider_admin_credentials(
    keycloak_url: str, keycloak_admin_password: str, private_grpc: GRPCClient
) -> Iterator[dict[str, str]]:
    username = unique_name("mcp-provider-admin")
    password = secrets.token_urlsafe(24)
    admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
    user_id = ensure_realm_user(
        keycloak_url=keycloak_url, admin_token=admin_token, username=username, email=f"{username}@osac-e2e.test"
    )
    set_user_password(keycloak_url=keycloak_url, admin_token=admin_token, user_id=user_id, password=password)
    _assign_realm_role(
        keycloak_url=keycloak_url, admin_token=admin_token, user_id=user_id, role_name="cloud-provider-admin"
    )
    fulfillment_user_id: str | None = None
    try:
        response = private_grpc.call(
            service=f"{PRIVATE_API}.Users/Create",
            data={"object": {"metadata": {"name": username}, "spec": {"username": username, "enabled": True}}},
        )
        fulfillment_user_id = response.get("object", {}).get("id")
        yield {"username": username, "password": password}
    finally:
        if fulfillment_user_id is not None:
            with contextlib.suppress(subprocess.CalledProcessError):
                private_grpc.call(service=f"{PRIVATE_API}.Users/Delete", data={"id": fulfillment_user_id})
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
        client.connect()
        return client

    return factory
