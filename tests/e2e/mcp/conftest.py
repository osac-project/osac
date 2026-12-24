from __future__ import annotations

import json
import secrets
import subprocess
from collections.abc import Callable, Iterator
from contextlib import suppress
from enum import StrEnum
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import (
    allocate_worker_subnet,
    unique_name,
    wait_for_grpc_security_group_ready,
    wait_for_grpc_subnet_ready,
    wait_for_project_membership_ready,
    wait_for_security_group_cr,
    wait_for_security_group_ready,
)
from tests.e2e.core.k8s_client import K8sClient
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
from tests.e2e.mcp.helpers import describe_cleanup_error
from tests.e2e.vmaas.conftest import (
    default_disk_image,
    default_instance_type,
    default_networking,
    k8s_virt_client,
    test_run_id,
    vm_template,
)
from tests.e2e.vmaas.networking_lifecycle_helpers import (
    SubnetCreationError,
    VirtualNetworkCreationError,
    create_and_wait_for_subnet,
    create_and_wait_for_virtual_network,
    delete_and_wait_for_security_group,
    delete_and_wait_for_subnet,
    delete_and_wait_for_virtual_network,
)

__all__ = [
    "default_disk_image",
    "default_instance_type",
    "default_networking",
    "k8s_virt_client",
    "test_run_id",
    "vm_template",
]


class ChildCleanupState(StrEnum):
    NOT_CREATED = "not_created"
    REMOVED = "removed"
    UNRESOLVED = "unresolved"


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
def mcp_project(
    grpc: GRPCClient, private_grpc: GRPCClient, jwt_tenant: str, request: pytest.FixtureRequest
) -> Iterator[dict[str, str]]:
    reader_credentials = request.getfixturevalue("mcp_reader_credentials")
    project_name = unique_name("mcp-vm-project")
    project_id = grpc.create_project(name=project_name)
    membership_id: str | None = None
    try:
        membership_id = grpc.create_project_membership(
            name=unique_name("mcp-reader-membership"), user_names=[reader_credentials["username"]], project=project_name
        )
        wait_for_project_membership_ready(grpc=private_grpc, membership_id=membership_id)
        yield {"name": project_name, "id": project_id}
    finally:
        if membership_id is not None:
            try:
                grpc.delete_project_membership(membership_id=membership_id)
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
    security_group_cleanup = ChildCleanupState.NOT_CREATED
    subnet_cleanup = ChildCleanupState.NOT_CREATED

    try:
        virtual_network_cidr = allocate_worker_subnet()
        blocked_subnet_cidr = allocate_worker_subnet()
        virtual_network_name = unique_name("mcp-vn")
        try:
            virtual_network_id, virtual_network_cr_name = create_and_wait_for_virtual_network(
                grpc, k8s_hub_client, virtual_network_name, str(virtual_network_cidr), project=project
            )
        except VirtualNetworkCreationError as exc:
            if not exc.rollback_confirmed:
                virtual_network_id = exc.virtual_network_id
                virtual_network_cr_name = exc.virtual_network_cr_name
            raise

        subnet_name = unique_name("mcp-subnet")
        try:
            subnet_id, subnet_cr_name = create_and_wait_for_subnet(
                grpc,
                k8s_hub_client,
                virtual_network_id,
                str(virtual_network_cidr),
                name_prefix=subnet_name,
                project=project,
            )
        except SubnetCreationError as exc:
            if not exc.rollback_confirmed:
                subnet_id = exc.subnet_id
                subnet_cr_name = exc.subnet_cr_name
            subnet_cleanup = ChildCleanupState.REMOVED if exc.rollback_confirmed else ChildCleanupState.UNRESOLVED
            raise
        subnet_cleanup = ChildCleanupState.UNRESOLVED
        wait_for_grpc_subnet_ready(grpc=grpc, subnet_id=subnet_id)

        security_group_id = grpc.create_security_group_with_rules(
            name=unique_name("mcp-sg"),
            virtual_network=virtual_network_id,
            ingress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            egress=[{"protocol": "PROTOCOL_ALL", "ipv4_cidr": "0.0.0.0/0"}],
            project=project,
        )
        security_group_cleanup = ChildCleanupState.UNRESOLVED
        security_group_cr_name = wait_for_security_group_cr(k8s=k8s_hub_client, uuid=security_group_id)
        wait_for_security_group_ready(k8s=k8s_hub_client, name=security_group_cr_name)
        wait_for_grpc_security_group_ready(grpc=grpc, sg_id=security_group_id)

        yield {
            "virtual_network_id": virtual_network_id,
            "subnet_id": subnet_id,
            "security_group_id": security_group_id,
            "blocked_subnet_cidr": str(blocked_subnet_cidr),
        }
    finally:
        cleanup_errors: list[str] = []
        if security_group_id is not None:
            try:
                delete_and_wait_for_security_group(grpc, k8s_hub_client, security_group_id, security_group_cr_name)
                security_group_cleanup = ChildCleanupState.REMOVED
            except Exception as exc:
                cleanup_errors.append(f"SecurityGroup: {describe_cleanup_error(exc)}")
        if subnet_id is not None:
            try:
                delete_and_wait_for_subnet(grpc, k8s_hub_client, subnet_id, subnet_cr_name)
                subnet_cleanup = ChildCleanupState.REMOVED
            except Exception as exc:
                cleanup_errors.append(f"Subnet: {describe_cleanup_error(exc)}")
        if (
            virtual_network_id is not None
            and security_group_cleanup != ChildCleanupState.UNRESOLVED
            and subnet_cleanup != ChildCleanupState.UNRESOLVED
        ):
            try:
                delete_and_wait_for_virtual_network(grpc, k8s_hub_client, virtual_network_id, virtual_network_cr_name)
            except Exception as exc:
                cleanup_errors.append(f"VirtualNetwork: {describe_cleanup_error(exc)}")
        elif virtual_network_id is not None:
            cleanup_errors.append("VirtualNetwork: cleanup skipped because a child resource was not removed")
        if cleanup_errors:
            raise RuntimeError(f"MCP networking cleanup failed: {'; '.join(cleanup_errors)}")


def _assign_realm_role(*, keycloak_url: str, token_provider: Callable[[], str], user_id: str, role_name: str) -> None:
    try:
        admin_token = token_provider()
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
    except Exception:
        raise RuntimeError(f"Keycloak {role_name} role assignment failed") from None


def _get_admin_token(*, keycloak_url: str, password_provider: Callable[[], str]) -> str:
    try:
        return get_admin_token(keycloak_url=keycloak_url, username="admin", password=password_provider())
    except Exception:
        raise RuntimeError("Keycloak admin authentication failed") from None


def _wait_for_organization(*, keycloak_url: str, token_provider: Callable[[], str], org_name: str) -> str:
    try:
        return wait_for_organization(keycloak_url=keycloak_url, admin_token=token_provider(), org_name=org_name)
    except Exception:
        raise RuntimeError("Keycloak organization readiness check failed") from None


def _get_user_id(*, keycloak_url: str, token_provider: Callable[[], str], username: str) -> str:
    try:
        return get_user_id(keycloak_url=keycloak_url, admin_token=token_provider(), username=username)
    except Exception:
        raise RuntimeError("Keycloak user lookup failed") from None


def _provision_organization_password_user(
    *,
    keycloak_url: str,
    token_provider: Callable[[], str],
    org_id: str,
    org_name: str,
    username: str,
    password_provider: Callable[[], str],
) -> None:
    try:
        provision_organization_password_user(
            keycloak_url=keycloak_url,
            admin_token=token_provider(),
            org_id=org_id,
            org_name=org_name,
            username=username,
            password=password_provider(),
        )
    except Exception:
        raise RuntimeError("Keycloak organization user provisioning failed") from None


def _ensure_realm_user(*, keycloak_url: str, token_provider: Callable[[], str], username: str, email: str) -> str:
    try:
        return ensure_realm_user(
            keycloak_url=keycloak_url, admin_token=token_provider(), username=username, email=email
        )
    except Exception:
        raise RuntimeError("Keycloak user creation failed") from None


def _set_user_password(
    *, keycloak_url: str, token_provider: Callable[[], str], user_id: str, password_provider: Callable[[], str]
) -> None:
    try:
        set_user_password(
            keycloak_url=keycloak_url, admin_token=token_provider(), user_id=user_id, password=password_provider()
        )
    except Exception:
        raise RuntimeError("Keycloak user password update failed") from None


def _delete_user_by_username(*, keycloak_url: str, token_provider: Callable[[], str], username: str) -> None:
    try:
        delete_user_by_username(keycloak_url=keycloak_url, admin_token=token_provider(), username=username)
    except Exception:
        raise RuntimeError("Keycloak user deletion failed") from None


def _is_not_found(exc: subprocess.CalledProcessError) -> bool:
    output = f"{exc.stdout or ''}\n{exc.stderr or ''}".lower()
    return "not found" in output or "notfound" in output or "not_found" in output


def _delete_fulfillment_user(*, private_grpc: GRPCClient, user_id: str) -> None:
    try:
        private_grpc.call(service=f"{PRIVATE_API}.Users/Delete", data={"id": user_id})
    except subprocess.CalledProcessError as exc:
        if not _is_not_found(exc):
            raise


def _cleanup_e2e_user(
    *,
    keycloak_url: str,
    password_provider: Callable[[], str],
    private_grpc: GRPCClient,
    username: str,
    fulfillment_user_id: str | None,
) -> None:
    try:
        if fulfillment_user_id is not None:
            _delete_fulfillment_user(private_grpc=private_grpc, user_id=fulfillment_user_id)
    finally:
        admin_token = _get_admin_token(keycloak_url=keycloak_url, password_provider=password_provider)
        _delete_user_by_username(keycloak_url=keycloak_url, token_provider=lambda: admin_token, username=username)


@pytest.fixture
def mcp_reader_credentials(
    keycloak_url: str, jwt_tenant: str, private_grpc: GRPCClient, request: pytest.FixtureRequest
) -> Iterator[dict[str, str]]:
    keycloak_admin_password = request.getfixturevalue("keycloak_admin_password")

    def admin_password_provider() -> str:
        return keycloak_admin_password

    username = unique_name("mcp-reader")
    password = secrets.token_urlsafe(24)
    admin_token = _get_admin_token(keycloak_url=keycloak_url, password_provider=admin_password_provider)

    def admin_token_provider() -> str:
        return admin_token

    organization_id = _wait_for_organization(
        keycloak_url=keycloak_url, token_provider=admin_token_provider, org_name=jwt_tenant
    )
    fulfillment_user_id: str | None = None
    try:
        _provision_organization_password_user(
            keycloak_url=keycloak_url,
            token_provider=admin_token_provider,
            org_id=organization_id,
            org_name=jwt_tenant,
            username=username,
            password_provider=lambda: password,
        )
        user_id = _get_user_id(keycloak_url=keycloak_url, token_provider=admin_token_provider, username=username)
        _assign_realm_role(
            keycloak_url=keycloak_url, token_provider=admin_token_provider, user_id=user_id, role_name="tenant-reader"
        )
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
        _cleanup_e2e_user(
            keycloak_url=keycloak_url,
            password_provider=admin_password_provider,
            private_grpc=private_grpc,
            username=username,
            fulfillment_user_id=fulfillment_user_id,
        )


@pytest.fixture
def mcp_cloud_provider_admin_credentials(
    keycloak_url: str, private_grpc: GRPCClient, request: pytest.FixtureRequest
) -> Iterator[dict[str, str]]:
    keycloak_admin_password = request.getfixturevalue("keycloak_admin_password")

    def admin_password_provider() -> str:
        return keycloak_admin_password

    username = unique_name("mcp-provider-admin")
    password = secrets.token_urlsafe(24)
    admin_token = _get_admin_token(keycloak_url=keycloak_url, password_provider=admin_password_provider)

    def admin_token_provider() -> str:
        return admin_token

    fulfillment_user_id: str | None = None
    try:
        user_id = _ensure_realm_user(
            keycloak_url=keycloak_url,
            token_provider=admin_token_provider,
            username=username,
            email=f"{username}@osac-e2e.test",
        )
        _set_user_password(
            keycloak_url=keycloak_url,
            token_provider=admin_token_provider,
            user_id=user_id,
            password_provider=lambda: password,
        )
        _assign_realm_role(
            keycloak_url=keycloak_url,
            token_provider=admin_token_provider,
            user_id=user_id,
            role_name="cloud-provider-admin",
        )
        response = private_grpc.call(
            service=f"{PRIVATE_API}.Users/Create",
            data={"object": {"metadata": {"name": username}, "spec": {"username": username, "enabled": True}}},
        )
        fulfillment_user_id = response.get("object", {}).get("id")
        yield {"username": username, "password": password}
    finally:
        _cleanup_e2e_user(
            keycloak_url=keycloak_url,
            password_provider=admin_password_provider,
            private_grpc=private_grpc,
            username=username,
            fulfillment_user_id=fulfillment_user_id,
        )


@pytest.fixture
def mcp_client_factory(
    mcp_url: str, keycloak_url: str, keycloak_realm: str, jwt_username: str, request: pytest.FixtureRequest
) -> Callable[..., MCPClient]:
    jwt_password = request.getfixturevalue("jwt_password")
    resource_url = f"{mcp_url.rstrip('/')}/"

    def factory(username: str = jwt_username, password_provider: Callable[[], str] = lambda: jwt_password) -> MCPClient:
        client = MCPClient(
            endpoint=mcp_url,
            token_factory=lambda: get_mcp_token(
                keycloak_url=keycloak_url,
                realm=keycloak_realm,
                username=username,
                password_provider=password_provider,
                resource_url=resource_url,
            ),
        )
        try:
            client.connect()
        except BaseException:
            with suppress(BaseException):
                client.close()
            raise
        return client

    return factory
