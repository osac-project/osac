from __future__ import annotations

import base64
import contextlib
import os
import re
import secrets
import subprocess
import tempfile
from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core.grpc_client import PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import unique_name
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import env
from tests.e2e.core.sanitize import REDACTED, register_endpoint, sanitize_text
from tests.e2e.mcp.client import MCPClient
from tests.e2e.mcp.helpers import discover_id

pytestmark = [pytest.mark.mcp, pytest.mark.regression, pytest.mark.requires_vmaas]

_REPO_ROOT = Path(__file__).resolve().parents[3]
_UI_ROOT = _REPO_ROOT / "osac-ui"
_BROWSER_TIMEOUT_SECONDS = 300
_SECRET_ID_PATTERN = re.compile(r"^OSAC_SECRET_RESUME_ID=(\S+)$", re.MULTILINE)
_BROWSER_JOURNEY_ENABLED = env("OSAC_ENABLE_MCP_BROWSER", "false").lower() in {"1", "true", "yes"}
_BROWSER_JOURNEY_SKIP_REASON = "Set OSAC_ENABLE_MCP_BROWSER=1 on a runner with the UI checkout, pnpm, and Chromium"


def _browser_command() -> list[str]:
    return ["corepack", "pnpm", "--filter", "@osac/playwright", "exec", "playwright", "test", "--project=mcp-secret"]


def _browser_environment(
    *,
    secret_name: str,
    secret_value_provider: Callable[[], str],
    username: str,
    password_provider: Callable[[], str],
    ui_url: str,
) -> dict[str, str]:
    environment = os.environ.copy()
    environment.update(
        {
            "OSAC_SECRET_RESUME_NAME": secret_name,
            "OSAC_SECRET_RESUME_VALUE": secret_value_provider(),
            "OSAC_SECRET_RESUME_USERNAME": username,
            "OSAC_SECRET_RESUME_PASSWORD": password_provider(),
            "OSAC_UI_BASE_URL": ui_url,
            "PLAYWRIGHT_NO_COPY_PROMPT": "1",
        }
    )
    return environment


def _run_browser_secret_wizard(
    *,
    secret_name: str,
    secret_value_provider: Callable[[], str],
    username: str,
    password_provider: Callable[[], str],
    ui_url: str,
) -> str:
    try:
        result = subprocess.run(
            _browser_command(),
            cwd=_UI_ROOT,
            env=_browser_environment(
                secret_name=secret_name,
                secret_value_provider=secret_value_provider,
                username=username,
                password_provider=password_provider,
                ui_url=ui_url,
            ),
            text=True,
            capture_output=True,
            timeout=_BROWSER_TIMEOUT_SECONDS,
            check=False,
        )
    except subprocess.TimeoutExpired:
        raise AssertionError("Browser Secret creation timed out") from None
    except OSError:
        raise AssertionError("Browser Secret creation failed to start") from None
    secret_value = secret_value_provider()
    password = password_provider()
    output = result.stdout + result.stderr
    if secret_value in output:
        raise AssertionError("Browser output contained the Secret value")
    if result.returncode != 0:
        register_endpoint(ui_url)
        sanitized_output = sanitize_text(output.replace(secret_value, REDACTED).replace(password, REDACTED))
        raise AssertionError(f"Browser Secret creation failed:\n{sanitized_output}")
    secret_ids = set(_SECRET_ID_PATTERN.findall(output))
    if len(secret_ids) != 1:
        raise AssertionError("Browser Secret creation did not return exactly one resource ID")
    return secret_ids.pop()


def _secret_leak_exists(value: object, secret_value: str) -> bool:
    encoded_value = base64.b64encode(secret_value.encode()).decode()
    if isinstance(value, str):
        return secret_value in value or encoded_value in value
    if isinstance(value, list):
        return any(_secret_leak_exists(item, secret_value) for item in value)
    if isinstance(value, dict):
        return any(_secret_leak_exists(item, secret_value) for item in value.values())
    return False


def _secret_items(
    client: MCPClient, secret_name: str, secret_value_provider: Callable[[], str]
) -> list[dict[str, Any]]:
    secret_value = secret_value_provider()
    result = client.call_tool_result(
        "list_resources",
        {"resource_type": "secret_reference", "filter": f'this.metadata.name == "{secret_name}"'},
        require_structured=True,
    )
    if _secret_leak_exists(result, secret_value):
        pytest.fail("MCP Secret discovery returned the Secret value")
    return result["structuredContent"].get("items", [])


def _secret_id_by_name(grpc: GRPCClient, secret_name: str) -> str | None:
    result = grpc.call(service=f"{PUBLIC_API}.Secrets/List", data={"filter": f'this.metadata.name == "{secret_name}"'})
    items = result.get("items", [])
    if len(items) == 1:
        return items[0].get("id")
    return None


@pytest.fixture
def api_secret(
    cli: OsacCLI, grpc: GRPCClient, mcp_client_factory: Callable[..., MCPClient]
) -> Iterator[dict[str, str]]:
    secret_name = unique_name("mcp-secret-resume")
    secret_value = secrets.token_urlsafe(32)
    secret_id: str | None = None
    owner = mcp_client_factory()
    try:
        with tempfile.NamedTemporaryFile("w", encoding="utf-8") as secret_file:
            secret_file.write(secret_value)
            secret_file.flush()
            cli.create_secret(name=secret_name, from_files={"value": secret_file.name})
        secret_id = _secret_id_by_name(grpc, secret_name)
        if secret_id is None:
            raise AssertionError("Public API did not return the created Secret")
        discovered_id = discover_id(owner, "secret_reference", by_name=secret_name)
        if discovered_id != secret_id:
            raise AssertionError("MCP discovered an unexpected Secret resource")
        yield {"id": secret_id, "name": secret_name, "value": secret_value}
    finally:
        try:
            if secret_id is None:
                secret_id = _secret_id_by_name(grpc, secret_name)
            if secret_id is not None:
                grpc.call(service=f"{PUBLIC_API}.Secrets/Delete", data={"id": secret_id})
        finally:
            owner.close()


@pytest.fixture
def browser_secret(
    mcp_client_factory: Callable[..., MCPClient],
    grpc: GRPCClient,
    jwt_username: str,
    namespace: str,
    request: pytest.FixtureRequest,
) -> Iterator[dict[str, str]]:
    jwt_password = request.getfixturevalue("jwt_password")
    secret_name = unique_name("mcp-secret-resume")
    secret_value = secrets.token_urlsafe(32)
    ui_url = env("OSAC_UI_BASE_URL", "")
    if not ui_url:
        cluster_domain = request.getfixturevalue("cluster_domain")
        ui_url = f"https://osac-ui-{namespace}.{cluster_domain}"

    secret_id: str | None = None
    owner = mcp_client_factory()
    try:
        try:
            browser_secret_id = _run_browser_secret_wizard(
                secret_name=secret_name,
                secret_value_provider=lambda: secret_value,
                username=jwt_username,
                password_provider=lambda: jwt_password,
                ui_url=ui_url,
            )
        except BaseException:
            with contextlib.suppress(Exception):
                secret_id = _secret_id_by_name(grpc, secret_name)
            raise
        secret_id = browser_secret_id
        discovered_id = discover_id(owner, "secret_reference", by_name=secret_name)
        if discovered_id != browser_secret_id:
            raise AssertionError("MCP discovered an unexpected Secret resource")
        yield {"id": secret_id, "name": secret_name, "value": secret_value}
    finally:
        try:
            if secret_id is not None:
                grpc.call(service=f"{PUBLIC_API}.Secrets/Delete", data={"id": secret_id})
        finally:
            owner.close()


def _assert_secret_reference_discovery(
    *,
    secret_name: str,
    secret_id: str,
    secret_value_provider: Callable[[], str],
    owner_tenant: str,
    mcp_client_factory: Callable[..., MCPClient],
    jwt_password_provider: Callable[[], str],
) -> None:
    def close_client(client: MCPClient) -> None:
        with contextlib.suppress(Exception):
            client.close()

    with contextlib.ExitStack() as stack:
        owner = mcp_client_factory()
        stack.callback(close_client, owner)
        foreign_username = "tenant1_admin" if owner_tenant == "tenant2" else "tenant2_admin"
        foreign_tenant = mcp_client_factory(username=foreign_username, password_provider=jwt_password_provider)
        stack.callback(close_client, foreign_tenant)
        items = _secret_items(owner, secret_name, secret_value_provider)
        assert len(items) == 1
        assert items[0]["id"] == secret_id
        assert set(items[0]) <= {"id", "name", "version", "type"}

        foreign_items = _secret_items(foreign_tenant, secret_name, secret_value_provider)
        if foreign_items != []:
            pytest.fail("MCP Secret discovery returned items to a foreign tenant")


def test_secret_reference_discovery(
    request: pytest.FixtureRequest, mcp_client_factory: Callable[..., MCPClient]
) -> None:
    api_secret = request.getfixturevalue("api_secret")
    jwt_password = request.getfixturevalue("jwt_password")
    jwt_tenant = request.getfixturevalue("jwt_tenant")
    _assert_secret_reference_discovery(
        secret_name=api_secret["name"],
        secret_id=api_secret["id"],
        secret_value_provider=lambda: api_secret["value"],
        owner_tenant=jwt_tenant,
        mcp_client_factory=mcp_client_factory,
        jwt_password_provider=lambda: jwt_password,
    )


@pytest.mark.skipif(not _BROWSER_JOURNEY_ENABLED, reason=_BROWSER_JOURNEY_SKIP_REASON)
def test_secret_wizard_and_reference_discovery(
    request: pytest.FixtureRequest, mcp_client_factory: Callable[..., MCPClient]
) -> None:
    browser_secret = request.getfixturevalue("browser_secret")
    jwt_password = request.getfixturevalue("jwt_password")
    jwt_tenant = request.getfixturevalue("jwt_tenant")
    _assert_secret_reference_discovery(
        secret_name=browser_secret["name"],
        secret_id=browser_secret["id"],
        secret_value_provider=lambda: browser_secret["value"],
        owner_tenant=jwt_tenant,
        mcp_client_factory=mcp_client_factory,
        jwt_password_provider=lambda: jwt_password,
    )


@pytest.mark.skipif(not _BROWSER_JOURNEY_ENABLED, reason=_BROWSER_JOURNEY_SKIP_REASON)
def test_cluster_resume_uses_secret_reference(
    request: pytest.FixtureRequest, mcp_client_factory: Callable[..., MCPClient]
) -> None:
    owner = mcp_client_factory()
    try:
        tool_names = {tool["name"] for tool in owner.list_tools()}
        if "create_cluster" not in tool_names:
            pytest.skip("OSAC-5862 has not registered create_cluster")

        request.getfixturevalue("browser_secret")
        pytest.fail("Update the create_cluster arguments after OSAC-5862 lands")
    finally:
        owner.close()
