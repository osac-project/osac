from __future__ import annotations

import subprocess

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


class _FakeFixtureRequest:
    def __init__(self, cluster_domain: str | None = None) -> None:
        self.cluster_domain = cluster_domain

    def getfixturevalue(self, name: str) -> str:
        assert name == "cluster_domain"
        if self.cluster_domain is None:
            raise AssertionError("cluster_domain must not resolve when OSAC_MCP_URL is set")
        return self.cluster_domain


def test_mcp_url_override_skips_cluster_domain(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_MCP_URL", "https://mcp.example.test")

    fixture = mcp_conftest.mcp_url.__wrapped__
    result = fixture(namespace="osac", request=_FakeFixtureRequest())

    assert result == "https://mcp.example.test"


def test_mcp_url_default_resolves_cluster_domain(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_MCP_URL", raising=False)

    fixture = mcp_conftest.mcp_url.__wrapped__
    result = fixture(namespace="osac", request=_FakeFixtureRequest(cluster_domain="cluster.example.test"))

    assert result == "https://fulfillment-mcp-server-osac.cluster.example.test"


def test_mcp_networking_stops_before_children_when_network_setup_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    subnet_created = False

    def fail_virtual_network_setup(*_: object, **__: object) -> tuple[str, str]:
        raise RuntimeError("virtual network setup failed")

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        nonlocal subnet_created
        subnet_created = True
        raise AssertionError("subnet creation must not run")

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", fail_virtual_network_setup)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="virtual network setup failed"):
        next(generator)

    assert subnet_created is False


def test_mcp_networking_retries_failed_network_rollback(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("virtual network ready failed")
    creation_error = networking_lifecycle_helpers.VirtualNetworkCreationError(
        "vn-id", "vn-cr", False, readiness_error, RuntimeError("virtual network rollback failed")
    )

    def fail_virtual_network_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise AssertionError("subnet creation must not run")

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", fail_virtual_network_creation)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(networking_lifecycle_helpers.VirtualNetworkCreationError, match="virtual network ready failed"):
        next(generator)

    assert deleted == ["vn"]


def test_mcp_networking_deletes_parent_when_security_group_create_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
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
        def __init__(self) -> None:
            self.subnet_name = ""

        def create_subnet(self, *, name: str, **_: object) -> str:
            self.subnet_name = name
            return "subnet-id"

        def list_subnet_ids(self) -> list[str]:
            return ["subnet-id"]

        def get_subnet(self, subnet_id: str) -> dict[str, object]:
            return {"object": {"metadata": {"name": self.subnet_name}}}

    def fail_subnet_ready(**_: object) -> None:
        raise readiness_error

    def fail_subnet_rollback(*_: object, **__: object) -> None:
        raise RuntimeError("subnet rollback failed")

    fake_grpc = _FakeSubnetGRPC()
    readiness_error = RuntimeError("subnet ready failed")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_cr", lambda **_: "subnet-cr")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_ready", fail_subnet_ready)
    monkeypatch.setattr(networking_lifecycle_helpers, "delete_and_wait_for_subnet", fail_subnet_rollback)

    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError) as raised:
        networking_lifecycle_helpers.create_and_wait_for_subnet(fake_grpc, object(), "vn-id", "192.0.2.0/24")

    assert raised.value.subnet_id == "subnet-id"
    assert raised.value.subnet_cr_name == "subnet-cr"
    assert raised.value.rollback_confirmed is False
    assert raised.value.__cause__ is readiness_error


def test_delete_and_wait_for_subnet_confirms_absence_after_delete_not_found(monkeypatch: pytest.MonkeyPatch) -> None:
    class _FakeSubnetGRPC:
        def __init__(self) -> None:
            self.get_calls: list[str] = []

        def delete_subnet(self, *, subnet_id: str) -> None:
            assert subnet_id == "subnet-id"
            raise subprocess.CalledProcessError(69, ["grpcurl"])

        def get_subnet(self, *, subnet_id: str) -> dict[str, object]:
            self.get_calls.append(subnet_id)
            assert subnet_id == "subnet-id"
            raise subprocess.CalledProcessError(69, ["grpcurl"])

    fake_grpc = _FakeSubnetGRPC()
    cr_deletions: list[str] = []
    monkeypatch.setattr(
        networking_lifecycle_helpers,
        "wait_for_subnet_deletion",
        lambda **kwargs: cr_deletions.append(str(kwargs["name"])),
    )

    networking_lifecycle_helpers.delete_and_wait_for_subnet(fake_grpc, object(), "subnet-id", "subnet-cr")

    assert cr_deletions == ["subnet-cr"]
    assert fake_grpc.get_calls == ["subnet-id"]


def test_mcp_networking_retries_subnet_and_deletes_parent_when_subnet_rollback_fails(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("subnet ready failed")
    creation_error = networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", False, readiness_error)

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", lambda *_, **__: deleted.append("subnet"))
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError, match="subnet ready failed"):
        next(generator)

    assert deleted == ["subnet", "vn"]


def test_mcp_networking_preserves_parent_when_subnet_retry_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("subnet ready failed")
    creation_error = networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", False, readiness_error)

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise creation_error

    def fail_subnet_retry(*_: object, **__: object) -> None:
        deleted.append("subnet")
        raise RuntimeError("subnet retry failed")

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", fail_subnet_retry)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=_FakeGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(RuntimeError, match="Subnet: RuntimeError"):
        next(generator)

    assert deleted == ["subnet"]
