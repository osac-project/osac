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
    subnet_calls: list[tuple[object, object, str, str | None]] = []

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_virtual_network_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", lambda *_, **__: ("subnet-id", "subnet-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_subnet_ready", lambda **_: None)

    def delete_subnet(client: object, hub_client: object, subnet_id: str, subnet_cr_name: str | None) -> None:
        subnet_calls.append((client, hub_client, subnet_id, subnet_cr_name))

    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", delete_subnet)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    grpc = _FakeGRPC(fail_security_group_create=True)
    k8s_hub_client = object()
    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=grpc, k8s_hub_client=k8s_hub_client, mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="security group create failed"):
        next(generator)

    assert subnet_calls == [(grpc, k8s_hub_client, "subnet-id", "subnet-cr")]
    assert deleted == ["vn"]


def test_create_and_wait_for_subnet_reports_failed_rollback(monkeypatch: pytest.MonkeyPatch) -> None:
    k8s_hub_client = object()
    rollback_calls: list[tuple[object, object, str, str | None]] = []

    class _FakeSubnetGRPC:
        def __init__(self) -> None:
            self.subnet_name = ""

        def create_subnet(self, *, name: str, **_: object) -> str:
            self.subnet_name = name
            return "subnet-id"

        def list_subnet_ids(self) -> list[str]:
            return ["subnet-id"]

        def get_subnet(self, subnet_id: str) -> dict[str, object]:
            return {"object": {"metadata": {"name": self.subnet_name}}}

    readiness_error = RuntimeError("subnet ready failed")

    def fail_subnet_ready(**_: object) -> None:
        raise readiness_error

    def fail_subnet_rollback(client: object, hub_client: object, subnet_id: str, subnet_cr_name: str | None) -> None:
        rollback_calls.append((client, hub_client, subnet_id, subnet_cr_name))
        raise RuntimeError("subnet rollback failed")

    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_cr", lambda **_: "subnet-cr")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_ready", fail_subnet_ready)
    monkeypatch.setattr(networking_lifecycle_helpers, "delete_and_wait_for_subnet", fail_subnet_rollback)

    fake_grpc = _FakeSubnetGRPC()
    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError) as raised:
        networking_lifecycle_helpers.create_and_wait_for_subnet(fake_grpc, k8s_hub_client, "vn-id", "192.0.2.0/24")

    assert rollback_calls == [(fake_grpc, k8s_hub_client, "subnet-id", "subnet-cr")]

    assert raised.value.subnet_id == "subnet-id"
    assert raised.value.subnet_cr_name == "subnet-cr"
    assert raised.value.rollback_confirmed is False
    assert raised.value.__cause__ is readiness_error
    assert raised.value.rollback_error is not None


def test_create_and_wait_for_virtual_network_retains_readiness_error_after_failed_rollback(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    class _FakeVirtualNetworkGRPC:
        def create_virtual_network(self, **_: object) -> str:
            return "vn-id"

    def fail_virtual_network_ready(**_: object) -> None:
        raise RuntimeError("virtual network ready failed")

    rollback_calls: list[tuple[object, object, str, str | None]] = []

    def fail_virtual_network_rollback(
        client: object, hub_client: object, vn_id: str, virtual_network_cr_name: str | None
    ) -> None:
        rollback_calls.append((client, hub_client, vn_id, virtual_network_cr_name))
        raise RuntimeError("virtual network rollback failed")

    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_virtual_network_cr", lambda **_: "vn-cr")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_virtual_network_ready", fail_virtual_network_ready)
    monkeypatch.setattr(
        networking_lifecycle_helpers, "delete_and_wait_for_virtual_network", fail_virtual_network_rollback
    )

    fake_grpc = _FakeVirtualNetworkGRPC()
    fake_hub_client = object()
    with pytest.raises(RuntimeError, match="virtual network ready failed") as raised:
        networking_lifecycle_helpers.create_and_wait_for_virtual_network(
            fake_grpc, fake_hub_client, "test-vn", "192.0.2.0/24"
        )

    assert raised.value.__notes__ == ["Virtual network rollback failed: virtual network rollback failed"]
    assert rollback_calls == [(fake_grpc, fake_hub_client, "vn-id", "vn-cr")]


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


def test_mcp_reader_credentials_uses_configured_ca_for_admin_calls(monkeypatch: pytest.MonkeyPatch) -> None:
    certificate = "/tmp/osac-ca-bundle.pem"
    token_calls: list[str] = []
    provisioning_calls: list[str] = []

    def fake_get_admin_token(**kwargs: object) -> str:
        assert kwargs["ca_certificate"] == certificate
        token_calls.append(str(kwargs["username"]))
        return "admin-token"

    def fake_wait_for_organization(**kwargs: object) -> str:
        assert kwargs["ca_certificate"] == certificate
        return "organization-id"

    def fake_provision_user(**kwargs: object) -> None:
        assert kwargs["ca_certificate"] == certificate
        provisioning_calls.append(str(kwargs["username"]))

    def fake_get_user_id(**kwargs: object) -> str:
        assert kwargs["ca_certificate"] == certificate
        return "user-id"

    def fake_assign_role(**kwargs: object) -> None:
        assert kwargs["ca_certificate"] == certificate

    def fake_delete_user(**kwargs: object) -> None:
        assert kwargs["ca_certificate"] == certificate

    class _FakePrivateGRPC:
        def call(self, **_: object) -> dict[str, object]:
            return {"object": {"id": "fulfillment-user-id"}}

    monkeypatch.setattr(mcp_conftest, "get_admin_token", fake_get_admin_token)
    monkeypatch.setattr(mcp_conftest, "wait_for_organization", fake_wait_for_organization)
    monkeypatch.setattr(mcp_conftest, "provision_organization_password_user", fake_provision_user)
    monkeypatch.setattr(mcp_conftest, "get_user_id", fake_get_user_id)
    monkeypatch.setattr(mcp_conftest, "_assign_tenant_reader_role", fake_assign_role)
    monkeypatch.setattr(mcp_conftest, "delete_user_by_username", fake_delete_user)

    fixture = mcp_conftest.mcp_reader_credentials.__wrapped__
    generator = fixture(
        keycloak_url="https://keycloak.example.test",
        keycloak_admin_password="password",
        jwt_tenant="tenant1",
        private_grpc=_FakePrivateGRPC(),
        mcp_ca_certificate=certificate,
    )
    credentials = next(generator)
    generator.close()

    assert credentials["username"].startswith("mcp-reader-")
    assert provisioning_calls == [credentials["username"]]
    assert token_calls == ["admin", "admin"]


def test_mcp_networking_preserves_parent_when_subnet_rollback_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    grpc = _FakeGRPC()
    k8s_hub_client = object()
    rollback_calls: list[tuple[object, object, str, str | None]] = []
    deleted: list[str] = []
    readiness_error = RuntimeError("subnet ready failed")
    creation_error = networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", False, readiness_error)

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_virtual_network_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)

    def fail_subnet_retry(client: object, hub_client: object, subnet_id: str, subnet_cr_name: str | None) -> None:
        rollback_calls.append((client, hub_client, subnet_id, subnet_cr_name))
        raise RuntimeError("subnet retry failed")

    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", fail_subnet_retry)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=grpc, k8s_hub_client=k8s_hub_client, mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="Subnet: RuntimeError"):
        next(generator)

    assert rollback_calls == [(grpc, k8s_hub_client, "subnet-id", "subnet-cr")]
    assert deleted == []


def test_mcp_networking_retries_unconfirmed_subnet_rollback(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    grpc = _FakeGRPC()
    k8s_hub_client = object()
    rollback_calls: list[tuple[object, object, str, str | None]] = []
    readiness_error = RuntimeError("subnet ready failed")
    creation_error = networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", False, readiness_error)

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_virtual_network_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)

    def delete_subnet(client: object, hub_client: object, subnet_id: str, subnet_cr_name: str | None) -> None:
        rollback_calls.append((client, hub_client, subnet_id, subnet_cr_name))

    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", delete_subnet)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=grpc, k8s_hub_client=k8s_hub_client, mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="subnet ready failed"):
        next(generator)

    assert rollback_calls == [(grpc, k8s_hub_client, "subnet-id", "subnet-cr")]
    assert deleted == ["vn"]
