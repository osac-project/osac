from __future__ import annotations

import json
import os
import secrets
import subprocess
from collections.abc import Callable, Iterator
from enum import StrEnum
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import (
    allocate_worker_subnet,
    unique_name,
    wait_for_grpc_security_group_ready,
    wait_for_grpc_subnet_ready,
    wait_for_grpc_virtual_network_ready,
    wait_for_project_membership_ready,
    wait_for_security_group_cr,
    wait_for_security_group_ready,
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
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState, env
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPClient, get_mcp_token
from tests.e2e.networking.teardown import wait_owned_gone
from tests.e2e.networking.vmaas import stack
from tests.e2e.vmaas.conftest import (
    default_disk_image,
    default_instance_type,
    k8s_virt_client,
    test_run_id,
    vm_template,
)
from tests.e2e.vmaas.networking_lifecycle_helpers import (
    SubnetCreationError,
    create_and_wait_for_subnet,
    create_and_wait_for_virtual_network,
    delete_and_wait_for_security_group,
    delete_and_wait_for_subnet,
    delete_and_wait_for_virtual_network,
)

__all__ = ["default_disk_image", "default_instance_type", "k8s_virt_client", "test_run_id", "vm_template"]


class ChildCleanupState(StrEnum):
    NOT_CREATED = "not_created"
    REMOVED = "removed"
    UNRESOLVED = "unresolved"


def _describe_cleanup_error(exc: BaseException) -> str:
    if isinstance(exc, CommandFailed | CommandTimedOut | StuckState):
        return f"{type(exc).__name__}: {exc}"
    return type(exc).__name__


def _require_https_url(url: str, label: str) -> None:
    parsed = urlsplit(url)
    if parsed.scheme != "https" or not parsed.hostname:
        pytest.fail(f"The {label} must be HTTPS with a hostname")


@pytest.fixture(scope="session")
def mcp_url(namespace: str, cluster_domain: str) -> str:
    url = env("OSAC_MCP_URL", f"https://fulfillment-mcp-server-{namespace}.{cluster_domain}")
    _require_https_url(url, "MCP endpoint URL")
    return url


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
        membership_id = grpc.create_project_membership(
            name=unique_name("mcp-reader-membership"),
            user_names=[mcp_reader_credentials["username"]],
            project=project_name,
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
        virtual_network_id, virtual_network_cr_name = create_and_wait_for_virtual_network(
            grpc, k8s_hub_client, virtual_network_name, str(virtual_network_cidr), project=project
        )
        wait_for_grpc_virtual_network_ready(grpc=grpc, vn_id=virtual_network_id)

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
                cleanup_errors.append(f"SecurityGroup: {_describe_cleanup_error(exc)}")
        if subnet_id is not None and subnet_cleanup != ChildCleanupState.REMOVED:
            try:
                delete_and_wait_for_subnet(grpc, k8s_hub_client, subnet_id, subnet_cr_name)
                subnet_cleanup = ChildCleanupState.REMOVED
            except Exception as exc:
                cleanup_errors.append(f"Subnet: {_describe_cleanup_error(exc)}")
        if (
            virtual_network_id is not None
            and security_group_cleanup != ChildCleanupState.UNRESOLVED
            and subnet_cleanup != ChildCleanupState.UNRESOLVED
        ):
            try:
                delete_and_wait_for_virtual_network(grpc, k8s_hub_client, virtual_network_id, virtual_network_cr_name)
            except Exception as exc:
                cleanup_errors.append(f"VirtualNetwork: {_describe_cleanup_error(exc)}")
        elif virtual_network_id is not None:
            cleanup_errors.append("VirtualNetwork: cleanup skipped because a child resource was not removed")
        if cleanup_errors:
            raise RuntimeError(f"MCP networking cleanup failed: {'; '.join(cleanup_errors)}")


def _assign_tenant_reader_role(*, keycloak_url: str, admin_token: str, user_id: str, ca_certificate: str) -> None:
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="GET",
        path="/roles/tenant-reader",
        ca_certificate=ca_certificate,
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
        ca_certificate=ca_certificate,
    )
    if status not in {201, 204, 409}:
        raise RuntimeError("Failed to assign the Keycloak tenant-reader role")


@pytest.fixture
def mcp_reader_credentials(
    keycloak_url: str, keycloak_admin_password: str, jwt_tenant: str, private_grpc: GRPCClient, mcp_ca_certificate: str
) -> Iterator[dict[str, str]]:
    _require_https_url(keycloak_url, "Keycloak issuer URL")
    username = unique_name("mcp-reader")
    password = secrets.token_urlsafe(24)
    admin_token = get_admin_token(
        keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password, ca_certificate=mcp_ca_certificate
    )
    organization_id = wait_for_organization(
        keycloak_url=keycloak_url, admin_token=admin_token, org_name=jwt_tenant, ca_certificate=mcp_ca_certificate
    )
    fulfillment_user_id: str | None = None
    try:
        provision_organization_password_user(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            org_id=organization_id,
            org_name=jwt_tenant,
            username=username,
            password=password,
            ca_certificate=mcp_ca_certificate,
        )
        user_id = get_user_id(
            keycloak_url=keycloak_url, admin_token=admin_token, username=username, ca_certificate=mcp_ca_certificate
        )
        _assign_tenant_reader_role(
            keycloak_url=keycloak_url, admin_token=admin_token, user_id=user_id, ca_certificate=mcp_ca_certificate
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
        try:
            if fulfillment_user_id is not None:
                try:
                    private_grpc.call(service=f"{PRIVATE_API}.Users/Delete", data={"id": fulfillment_user_id})
                except subprocess.CalledProcessError as exc:
                    output = ((exc.stdout or "") + (exc.stderr or "")).lower()
                    if "not found" not in output:
                        raise
        finally:
            admin_token = get_admin_token(
                keycloak_url=keycloak_url,
                username="admin",
                password=keycloak_admin_password,
                ca_certificate=mcp_ca_certificate,
            )
            delete_user_by_username(
                keycloak_url=keycloak_url, admin_token=admin_token, username=username, ca_certificate=mcp_ca_certificate
            )


@pytest.fixture
def mcp_client_factory(
    mcp_url: str, keycloak_url: str, keycloak_realm: str, jwt_username: str, jwt_password: str, mcp_ca_certificate: str
) -> Callable[..., MCPClient]:
    _require_https_url(keycloak_url, "Keycloak issuer URL")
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
                ca_certificate=mcp_ca_certificate,
            ),
            ca_certificate=mcp_ca_certificate,
        )
        try:
            client.connect()
        except BaseException:
            client.close()
            raise
        return client

    return factory


@pytest.fixture(scope="session")
def external_ip_pool_cidr() -> str:
    return env("OSAC_EXTERNAL_IP_POOL_CIDR", "198.51.100.24/29")


@pytest.fixture(scope="session")
def mcp_ca_certificate(k8s_hub_client: K8sClient, tmp_path_factory: pytest.TempPathFactory) -> Iterator[str]:
    configured = env("OSAC_MCP_CA_CERTIFICATE", "")
    if configured:
        path = Path(configured)
        if not path.is_file():
            pytest.fail(f"OSAC_MCP_CA_CERTIFICATE does not identify a CA file: {configured}")
        yield str(path)
        return

    bundle = k8s_hub_client.get_json(resource="configmap", name="ca-bundle").get("data", {}).get("bundle.pem", "")
    if "BEGIN CERTIFICATE" not in bundle:
        pytest.fail("The OSAC ca-bundle ConfigMap has no bundle.pem CA certificate")
    path = tmp_path_factory.mktemp("osac-mcp") / "ca-bundle.pem"
    path.write_text(bundle)

    previous = os.environ.get("REQUESTS_CA_BUNDLE")
    os.environ["REQUESTS_CA_BUNDLE"] = str(path)
    try:
        yield str(path)
    finally:
        if previous is None:
            os.environ.pop("REQUESTS_CA_BUNDLE", None)
        else:
            os.environ["REQUESTS_CA_BUNDLE"] = previous


def _mcp_token_source(
    *, mcp_url: str, keycloak_url: str, keycloak_realm: str, jwt_password: str, username: str, ca_certificate: str
) -> Callable[[], str]:
    resource_url = f"{mcp_url.rstrip('/')}/"
    _require_https_url(keycloak_url, "Keycloak issuer URL")

    def token_source() -> str:
        return get_mcp_token(
            keycloak_url=keycloak_url,
            realm=keycloak_realm,
            username=username,
            password=jwt_password,
            resource_url=resource_url,
            ca_certificate=ca_certificate,
        )

    return token_source


@pytest.fixture(scope="module")
def mcp_token_source_tenant1(
    mcp_url: str, keycloak_url: str, keycloak_realm: str, jwt_password: str, mcp_ca_certificate: str
) -> Callable[[], str]:
    return _mcp_token_source(
        mcp_url=mcp_url,
        keycloak_url=keycloak_url,
        keycloak_realm=keycloak_realm,
        jwt_password=jwt_password,
        username="tenant1_admin",
        ca_certificate=mcp_ca_certificate,
    )


@pytest.fixture(scope="module")
def mcp_token_source_tenant2(
    mcp_url: str, keycloak_url: str, keycloak_realm: str, jwt_password: str, mcp_ca_certificate: str
) -> Callable[[], str]:
    return _mcp_token_source(
        mcp_url=mcp_url,
        keycloak_url=keycloak_url,
        keycloak_realm=keycloak_realm,
        jwt_password=jwt_password,
        username="tenant2_admin",
        ca_certificate=mcp_ca_certificate,
    )


@pytest.fixture(scope="module")
def mcp_tenant1(
    mcp_url: str, mcp_token_source_tenant1: Callable[[], str], mcp_ca_certificate: str
) -> Iterator[MCPClient]:
    client = MCPClient(endpoint=mcp_url, token_factory=mcp_token_source_tenant1, ca_certificate=mcp_ca_certificate)
    try:
        client.connect()
        yield client
    finally:
        client.close()


@pytest.fixture(scope="module")
def mcp_tenant2(
    mcp_url: str, mcp_token_source_tenant2: Callable[[], str], mcp_ca_certificate: str
) -> Iterator[MCPClient]:
    client = MCPClient(endpoint=mcp_url, token_factory=mcp_token_source_tenant2, ca_certificate=mcp_ca_certificate)
    try:
        client.connect()
        yield client
    finally:
        client.close()


@pytest.fixture(scope="module")
def mcp_tenant1_guard(jwt_tenant: str) -> None:
    if jwt_tenant != "tenant1":
        pytest.fail("Set OSAC_JWT_USERNAME to a tenant1 user for the MCP network journey")


@pytest.fixture(scope="module")
def mcp_external_pool(
    mcp_tenant1_guard: None,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    external_ip_pool_cidr: str,
    test_run_id: str,
) -> Iterator[dict[str, object]]:
    pool: dict[str, object] = {}
    try:
        stack.resolve_external_ip_pool(
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            name=f"mcp-network-pool-{test_run_id}",
            cidr=external_ip_pool_cidr,
            record=pool,
        )
        stack.assert_pool_routed(external_ip_pool_cidr)
        stack.check_pool_ready(private_grpc, pool, cidr=external_ip_pool_cidr, needed=2)
        yield pool
    finally:
        if pool.get("owned"):
            pool_id = str(pool.get("id", ""))
            pool_cr = str(pool.get("cr", ""))

            def cr_gone() -> bool:
                return not pool_cr or k8s_hub_client.is_absent(
                    resource="externalippools.osac.openshift.io", name=pool_cr
                )

            wait_owned_gone(
                description=f"ExternalIPPool {pool_id} gone",
                api_gone=lambda: (
                    not private_grpc.list_with_filter(
                        service=f"{PRIVATE_API}.ExternalIPPools/List", filter_expr=f'this.id == "{pool_id}"'
                    )
                ),
                cr_gone=cr_gone,
                delete=lambda: private_grpc.delete_external_ip_pool(pool_id=pool_id),
                resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
                resource_id=pool_id,
            )
