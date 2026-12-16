"""Focused unit tests for the JWT SecurityGroup cleanup lifecycle."""

from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.vmaas.sanity import test_jwt_auth_smoke as jwt_smoke


@pytest.fixture
def lifecycle_clients(monkeypatch: pytest.MonkeyPatch) -> tuple[Mock, Mock, Mock, list[str]]:
    """Create lifecycle mocks and record the SecurityGroup/subnet/virtual-network cleanup order."""
    grpc = Mock(spec=GRPCClient)
    k8s = Mock(spec=K8sClient)
    cleanup_order: list[str] = []
    security_cleanup = Mock(side_effect=lambda *_args: cleanup_order.append("security-group"))
    monkeypatch.setattr(jwt_smoke, "delete_and_wait_for_security_group", security_cleanup)

    grpc.create_virtual_network.return_value = "vn-id"
    grpc.get_virtual_network.return_value = {"object": {"status": {"state": "VIRTUAL_NETWORK_STATE_READY"}}}
    grpc.create_subnet.return_value = "subnet-id"
    grpc.get_subnet.return_value = {"object": {"status": {"state": "SUBNET_STATE_READY"}}}
    grpc.create_security_group.return_value = "sg-id"
    grpc.list_security_group_ids.return_value = ["sg-id"]
    grpc.list_subnet_ids.return_value = []
    grpc.delete_subnet.side_effect = lambda **_kwargs: cleanup_order.append("subnet")
    grpc.delete_virtual_network.side_effect = lambda **_kwargs: cleanup_order.append("virtual-network")

    k8s.get_virtual_network_name.return_value = "vn-cr"
    k8s.get_subnet_name.return_value = "subnet-cr"
    k8s.get_security_group_name.return_value = "sg-cr"
    k8s.is_absent.return_value = True

    return grpc, k8s, security_cleanup, cleanup_order


def test_jwt_security_group_cleanup_runs_before_parent_cleanup(
    lifecycle_clients: tuple[Mock, Mock, Mock, list[str]],
) -> None:
    """Delete the SecurityGroup, then its Subnet, then the VirtualNetwork."""
    grpc, k8s, security_cleanup, cleanup_order = lifecycle_clients

    jwt_smoke.test_jwt_security_group_lifecycle(grpc, k8s)

    security_cleanup.assert_called_once_with(grpc, k8s, "sg-id", "sg-cr")
    grpc.delete_subnet.assert_called_once_with(subnet_id="subnet-id")
    grpc.delete_virtual_network.assert_called_once_with(vn_id="vn-id")
    assert cleanup_order == ["security-group", "subnet", "virtual-network"]


def test_jwt_security_group_cleanup_failure_preserves_parents(
    lifecycle_clients: tuple[Mock, Mock, Mock, list[str]],
) -> None:
    """Do not delete parents when SecurityGroup cleanup fails."""
    grpc, k8s, security_cleanup, cleanup_order = lifecycle_clients
    error = RuntimeError("SecurityGroup cleanup failed")
    security_cleanup.side_effect = error

    with pytest.raises(RuntimeError, match="SecurityGroup cleanup failed"):
        jwt_smoke.test_jwt_security_group_lifecycle(grpc, k8s)

    security_cleanup.assert_called_once_with(grpc, k8s, "sg-id", "sg-cr")
    assert cleanup_order == []
    grpc.delete_subnet.assert_not_called()
    grpc.delete_virtual_network.assert_not_called()
