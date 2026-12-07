from __future__ import annotations

import pytest

from tests.e2e.mcp import conftest as mcp_conftest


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
