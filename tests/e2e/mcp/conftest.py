from __future__ import annotations

from collections.abc import Callable, Iterator
from pathlib import Path
from urllib.parse import urlsplit

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import env
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp.client import MCPClient, login_for_mcp
from tests.e2e.networking.teardown import wait_owned_gone
from tests.e2e.networking.vmaas import stack
from tests.e2e.vmaas.conftest import default_disk_image, default_instance_type, k8s_virt_client, vm_template

__all__ = ["default_disk_image", "default_instance_type", "k8s_virt_client", "vm_template"]


@pytest.fixture(scope="session")
def external_ip_pool_cidr() -> str:
    return env("OSAC_EXTERNAL_IP_POOL_CIDR", "198.51.100.24/29")


@pytest.fixture(scope="session")
def mcp_url() -> str:
    endpoint = env("OSAC_MCP_URL", "")
    if not endpoint:
        pytest.fail("Set OSAC_MCP_URL to the deployed MCP HTTPS endpoint")
    parsed_endpoint = urlsplit(endpoint)
    if parsed_endpoint.scheme != "https" or not parsed_endpoint.hostname:
        pytest.fail("OSAC_MCP_URL must be an HTTPS endpoint with a hostname")
    return endpoint.rstrip("/")


@pytest.fixture(scope="session")
def mcp_client_id() -> str:
    return env("OSAC_MCP_CLIENT_ID", "osac-mcp-client")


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
    yield str(path)


@pytest.fixture(scope="module")
def mcp_token_source_tenant1(
    mcp_url: str, keycloak_url: str, keycloak_realm: str, mcp_client_id: str, jwt_password: str, mcp_ca_certificate: str
) -> Callable[[], str]:
    def token_source() -> str:
        return login_for_mcp(
            endpoint=mcp_url,
            issuer_url=f"{keycloak_url.rstrip('/')}/realms/{keycloak_realm}",
            client_id=mcp_client_id,
            username="tenant1_admin",
            password=jwt_password,
            ca_certificate=mcp_ca_certificate,
        )

    return token_source


@pytest.fixture(scope="module")
def mcp_token_source_tenant2(
    mcp_url: str, keycloak_url: str, keycloak_realm: str, mcp_client_id: str, jwt_password: str, mcp_ca_certificate: str
) -> Callable[[], str]:
    def token_source() -> str:
        return login_for_mcp(
            endpoint=mcp_url,
            issuer_url=f"{keycloak_url.rstrip('/')}/realms/{keycloak_realm}",
            client_id=mcp_client_id,
            username="tenant2_admin",
            password=jwt_password,
            ca_certificate=mcp_ca_certificate,
        )

    return token_source


@pytest.fixture(scope="module")
def mcp_tenant1(
    mcp_url: str, mcp_token_source_tenant1: Callable[[], str], mcp_ca_certificate: str
) -> Iterator[MCPClient]:
    with MCPClient(
        endpoint=mcp_url,
        token_provider=mcp_token_source_tenant1,
        ca_certificate=mcp_ca_certificate,
        client_name="osac-e2e-mcp-tenant1",
    ) as client:
        yield client


@pytest.fixture(scope="module")
def mcp_tenant2(
    mcp_url: str, mcp_token_source_tenant2: Callable[[], str], mcp_ca_certificate: str
) -> Iterator[MCPClient]:
    with MCPClient(
        endpoint=mcp_url,
        token_provider=mcp_token_source_tenant2,
        ca_certificate=mcp_ca_certificate,
        client_name="osac-e2e-mcp-tenant2",
    ) as client:
        yield client


@pytest.fixture(scope="module")
def mcp_external_pool(
    private_grpc: GRPCClient, k8s_hub_client: K8sClient, external_ip_pool_cidr: str, test_run_id: str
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
            wait_owned_gone(
                description=f"ExternalIPPool {pool_id} gone",
                api_gone=lambda: pool_id not in private_grpc.list_external_ip_pool_ids(),
                cr_gone=lambda: not pool_cr or not k8s_hub_client.is_present(resource="externalippool", name=pool_cr),
                delete=lambda: private_grpc.delete_external_ip_pool(pool_id=pool_id),
                resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
                resource_id=pool_id,
            )
