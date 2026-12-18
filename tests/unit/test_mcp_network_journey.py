from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.mcp import conftest as mcp_conftest
from tests.e2e.mcp import test_network_journey as journey
from tests.e2e.vmaas import networking_lifecycle_helpers


@pytest.mark.parametrize(
    ("resource_type", "resource_kind"),
    [
        ("external_ip_attachment", WaitResourceKind.EXTERNAL_IP_ATTACHMENT),
        ("nat_gateway", WaitResourceKind.NAT_GATEWAY),
        ("external_ip", WaitResourceKind.EXTERNAL_IP),
        ("subnet", WaitResourceKind.SUBNET),
        ("security_group", WaitResourceKind.SECURITY_GROUP),
        ("virtual_network", WaitResourceKind.VIRTUAL_NETWORK),
    ],
)
def test_foreign_removal_uses_correct_resource_kind(
    monkeypatch: pytest.MonkeyPatch, resource_type: str, resource_kind: WaitResourceKind
) -> None:
    client = Mock()
    monkeypatch.setattr(journey, "_mcp_list_ids", lambda *_, **__: [])
    poll_or_fail = Mock()
    monkeypatch.setattr(journey.stack, "poll_or_fail", poll_or_fail)

    journey._wait_mcp_foreign_removal(client, resource_type, "resource-id")

    assert poll_or_fail.call_args.kwargs["resource_kind"] is resource_kind


def test_create_and_wait_for_subnet_preserves_readiness_error_after_successful_rollback(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    class FakeSubnetGRPC:
        def __init__(self) -> None:
            self.subnet_name = ""

        def create_subnet(self, *, name: str, **_: object) -> str:
            self.subnet_name = name
            return "subnet-id"

        def list_subnet_ids(self) -> list[str]:
            return ["subnet-id"]

        def get_subnet(self, subnet_id: str) -> dict[str, object]:
            return {"object": {"metadata": {"name": self.subnet_name}}}

    grpc = FakeSubnetGRPC()
    k8s_hub_client = object()
    readiness_error = RuntimeError("subnet ready failed")
    rollback_calls: list[tuple[object, object, str, str | None]] = []

    def fail_subnet_ready(**_: object) -> None:
        raise readiness_error

    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_cr", lambda **_: "subnet-cr")
    monkeypatch.setattr(networking_lifecycle_helpers, "wait_for_subnet_ready", fail_subnet_ready)

    def delete_and_wait_for_subnet(
        client: object, hub_client: object, subnet_id: str, subnet_cr_name: str | None
    ) -> None:
        rollback_calls.append((client, hub_client, subnet_id, subnet_cr_name))

    monkeypatch.setattr(networking_lifecycle_helpers, "delete_and_wait_for_subnet", delete_and_wait_for_subnet)

    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError) as raised:
        networking_lifecycle_helpers.create_and_wait_for_subnet(grpc, k8s_hub_client, "vn-id", "192.0.2.0/24")

    assert raised.value.subnet_id == "subnet-id"
    assert raised.value.subnet_cr_name == "subnet-cr"
    assert raised.value.rollback_confirmed is True
    assert raised.value.__cause__ is readiness_error
    assert raised.value.rollback_error is None
    assert rollback_calls == [(grpc, k8s_hub_client, "subnet-id", "subnet-cr")]


def test_mcp_networking_skips_subnet_delete_after_confirmed_rollback(monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    readiness_error = RuntimeError("subnet ready failed")

    class FakeMCPNetworkGRPC:
        def create_security_group_with_rules(self, **_: object) -> str:
            return "sg-id"

    def fail_subnet_creation(*_: object, **__: object) -> tuple[str, str]:
        raise networking_lifecycle_helpers.SubnetCreationError("subnet-id", "subnet-cr", True, readiness_error)

    monkeypatch.setattr(mcp_conftest, "allocate_worker_subnet", lambda prefix=24: f"192.0.2.{prefix}.0/24")
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_virtual_network", lambda *_, **__: ("vn-id", "vn-cr"))
    monkeypatch.setattr(mcp_conftest, "wait_for_grpc_virtual_network_ready", lambda **_: None)
    monkeypatch.setattr(mcp_conftest, "create_and_wait_for_subnet", fail_subnet_creation)
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_subnet", lambda *_, **__: deleted.append("subnet"))
    monkeypatch.setattr(mcp_conftest, "delete_and_wait_for_virtual_network", lambda *_, **__: deleted.append("vn"))

    fixture = mcp_conftest.mcp_networking.__wrapped__
    generator = fixture(grpc=FakeMCPNetworkGRPC(), k8s_hub_client=object(), mcp_project={"name": "project"})

    with pytest.raises(networking_lifecycle_helpers.SubnetCreationError, match="rollback succeeded"):
        next(generator)

    assert deleted == ["vn"]
