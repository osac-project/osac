from __future__ import annotations

import importlib
import inspect
from typing import Any
from unittest.mock import Mock

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.lab_setup import POOL_READY_STATES, ensure_external_ip_pool

NAME = "netris-lab-public"
CIDR = "198.51.100.24/29"
LIST_SERVICE = f"{PRIVATE_API}.ExternalIPPools/List"


def _pool(pool_id: str, name: str, cidrs: list[str], state: str = "EXTERNAL_IP_POOL_STATE_READY") -> dict[str, Any]:
    return {"id": pool_id, "metadata": {"name": name}, "spec": {"cidrs": cidrs}, "status": {"state": state}}


def _grpc(items: list[dict[str, Any]]) -> Mock:
    grpc = Mock(spec=GRPCClient)

    def call(*, service: str, data: dict[str, Any] | None = None) -> dict[str, Any]:
        assert service == LIST_SERVICE
        return {"items": items}

    grpc.call.side_effect = call
    return grpc


def test_ready_states_is_only_ready() -> None:
    assert frozenset({"EXTERNAL_IP_POOL_STATE_READY"}) == POOL_READY_STATES


def test_pool_created_when_absent() -> None:
    grpc = _grpc([])
    grpc.create_external_ip_pool.return_value = "new-id"
    grpc.get_external_ip_pool.side_effect = [
        {"object": _pool("new-id", NAME, [CIDR], "EXTERNAL_IP_POOL_STATE_PENDING")},
        {"object": _pool("new-id", NAME, [CIDR])},
    ]

    assert ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=5, delay=0) == "new-id"

    grpc.create_external_ip_pool.assert_called_once_with(name=NAME, cidrs=[CIDR])
    assert grpc.get_external_ip_pool.call_count == 2
    grpc.get_external_ip_pool.assert_called_with(pool_id="new-id")


def test_pool_adopted_by_cidr() -> None:
    grpc = _grpc([_pool("p1", "other", [CIDR])])
    grpc.get_external_ip_pool.return_value = {"object": _pool("p1", "other", [CIDR])}

    assert ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0) == "p1"

    grpc.create_external_ip_pool.assert_not_called()


def test_pool_name_conflict_fails() -> None:
    grpc = _grpc([_pool("p2", NAME, ["10.0.0.0/29"])])

    with pytest.raises(RuntimeError) as exc_info:
        ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0)

    assert "10.0.0.0/29" in str(exc_info.value)
    assert CIDR in str(exc_info.value)
    grpc.create_external_ip_pool.assert_not_called()


def test_pool_never_ready_times_out() -> None:
    grpc = _grpc([_pool("p3", NAME, [CIDR], "EXTERNAL_IP_POOL_STATE_PENDING")])
    grpc.get_external_ip_pool.return_value = {"object": _pool("p3", NAME, [CIDR], "EXTERNAL_IP_POOL_STATE_PENDING")}

    with pytest.raises(Exception, match="p3"):
        ensure_external_ip_pool(grpc, name=NAME, cidr=CIDR, retries=2, delay=0)

    assert grpc.get_external_ip_pool.call_count == 2


def test_ensure_tenants_depends_on_lab_pool() -> None:
    conftest = importlib.import_module("tests.e2e.conftest")

    parameters = inspect.signature(conftest.ensure_tenants.__wrapped__).parameters
    assert "lab_external_ip_pool" in parameters
