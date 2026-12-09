from __future__ import annotations

from types import SimpleNamespace

import pytest

from tests.e2e.mcp import conftest as mcp_conftest
from tests.e2e.vmaas import networking_lifecycle_helpers


class _FakeGRPC:
    def __init__(self, *, fail_security_group_create: bool = False) -> None:
        self.fail_security_group_create = fail_security_group_create

    def create_security_group_with_rules(self, **_: object) -> str:
        if self.fail_security_group_create:
            raise RuntimeError("security group create failed")
        return "sg-id"


def test_mcp_networking_deletes_parent_when_ready_fails_before_children(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []

    def fail_virtual_network_ready(**_: object) -> None:
        raise RuntimeError("virtual network ready failed")

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_virtual_network_ready", fail_virtual_network_ready)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="virtual network ready failed"):
        next(generator)

    assert deleted == ["vn"]


def test_mcp_networking_deletes_parent_when_security_group_create_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_virtual_network_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", lambda *_, **__: ("subnet-id", "subnet-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_subnet_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", lambda *_, **__: deleted.append("subnet"))
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(
        grpc=_FakeGRPC(fail_security_group_create=True), k8s_hub_client=object(), mcp_project={"name": "project"}
    )

    with pytest.raises(RuntimeError, match="security group create failed"):
        next(generator)

    assert deleted == ["subnet", "vn"]


def test_create_and_wait_for_subnet_reports_failed_rollback(monkeypatch: pytest.MonkeyPatch) -> None:
    class _FakeSubnetGRPC:
        def create_subnet(self, **_: object) -> str:
            return "subnet-id"

        def list_subnet_ids(self) -> list[str]:
            return ["subnet-id"]

        def get_subnet(self, subnet_id: str) -> dict[str, object]:
            return {"object": {"metadata": {"name": "subnet-cr"}}}

    def fail_subnet_ready(**_: object) -> None:
        raise RuntimeError("subnet ready failed")

    def fail_subnet_rollback(*_: object, **__: object) -> None:
        raise RuntimeError("subnet rollback failed")

    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_cr", lambda **_: "subnet-cr")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_ready", fail_subnet_ready)
    monkeypatch.setattr(networking_lifecycle_helpers, "delete_and_wait_for_subnet", fail_subnet_rollback)

    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError) as raised:
        networking_lifecycle_helpers.create_and_wait_for_subnet(_FakeSubnetGRPC(), object(), "vn-id", "192.0.2.0/24")

    assert raised.value.subnet_id == "subnet-id"
    assert raised.value.subnet_cr_name == "subnet-cr"
    assert raised.value.rollback_confirmed is False


def test_create_and_wait_for_virtual_network_retains_readiness_error_after_failed_rollback(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    class _FakeVirtualNetworkGRPC:
        def create_virtual_network(self, **_: object) -> str:
            return "vn-id"

    def fail_virtual_network_ready(**_: object) -> None:
        raise RuntimeError("virtual network ready failed")

    def fail_virtual_network_rollback(*_: object, **__: object) -> None:
        raise RuntimeError("virtual network rollback failed")

    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_virtual_network_cr", lambda **_: "vn-cr")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_virtual_network_ready", fail_virtual_network_ready)
    monkeypatch.setattr(
        networking_lifecycle_helpers, "delete_and_wait_for_virtual_network", fail_virtual_network_rollback
    )

    with pytest.raises(RuntimeError, match="virtual network ready failed") as raised:
        networking_lifecycle_helpers.create_and_wait_for_virtual_network(
            _FakeVirtualNetworkGRPC(), object(), "test-vn", "192.0.2.0/24"
        )

    assert raised.value.__notes__ == ["Virtual network rollback failed: virtual network rollback failed"]


def test_mcp_url_requires_https(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_MCP_URL", "http://example.test/mcp")

    with pytest.raises(pytest.fail.Exception, match="MCP endpoint URL must be HTTPS with a hostname"):
        mcp_conftest.mcp_url.__wrapped__("osac", "apps.example.com")


def test_mcp_client_factory_validates_keycloak_and_passes_ca(monkeypatch: pytest.MonkeyPatch) -> None:
    captured_token_requests: list[dict[str, object]] = []
    captured_clients: list[dict[str, object]] = []

    def fake_get_mcp_token(**kwargs: object) -> str:
        captured_token_requests.append(kwargs)
        return "test-token"

    def fake_client(**kwargs: object) -> object:
        captured_clients.append(kwargs)
        return SimpleNamespace(connect=lambda: None, close=lambda: None)

    monkeypatch.setattr(mcp_conftest, "get_mcp_token", fake_get_mcp_token)
    monkeypatch.setattr(mcp_conftest, "MCPClient", fake_client)

    factory = mcp_conftest.mcp_client_factory.__wrapped__(
        mcp_url="https://mcp.example.test",
        keycloak_url="https://keycloak.example.test",
        keycloak_realm="osac",
        jwt_username="admin",
        jwt_password="password",
        mcp_ca_certificate="/tmp/osac-ca-bundle.pem",
    )
    factory()
    captured_clients[0]["token_factory"]()

    assert captured_clients[0]["ca_certificate"] == "/tmp/osac-ca-bundle.pem"
    assert captured_token_requests[0]["ca_certificate"] == "/tmp/osac-ca-bundle.pem"


def test_mcp_networking_preserves_parent_when_subnet_rollback_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("subnet ready failed")
    creation_error = networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", False, readiness_error)

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_virtual_network_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", lambda *_, **__: deleted.append("subnet"))
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="cleanup skipped because a child resource was not removed"):
        next(generator)

    assert deleted == []
