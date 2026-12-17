from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e import conftest as e2e_conftest
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.networking import setup
from tests.e2e.networking.vmaas import stack


def _no_pool_grpc() -> Mock:
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.call.return_value = {"items": []}
    return private_grpc


def test_conformance_requires_precreated_external_ip_pool() -> None:
    private_grpc = _no_pool_grpc()
    k8s_hub_client = Mock(spec=K8sClient)

    with pytest.raises(RuntimeError, match=r"READY ExternalIPPool with CIDRs"):
        stack.resolve_external_ip_pool(
            private_grpc=private_grpc,
            k8s_hub_client=k8s_hub_client,
            name="tenant-external-pool",
            cidr="198.51.100.24/29",
            require_existing=True,
        )

    private_grpc.create_external_ip_pool.assert_not_called()


def test_conformance_adopts_ready_external_ip_pool(monkeypatch: pytest.MonkeyPatch) -> None:
    private_grpc = Mock(spec=GRPCClient)
    private_grpc.call.return_value = {
        "items": [
            {
                "id": "pool-id",
                "spec": {"cidrs": ["198.51.100.24/29"]},
                "status": {"state": "EXTERNAL_IP_POOL_STATE_READY"},
            }
        ]
    }
    k8s_hub_client = Mock(spec=K8sClient)
    monkeypatch.setattr(stack, "wait_for_external_ip_pool_cr", lambda **kwargs: "pool-cr")

    pool = stack.resolve_external_ip_pool(
        private_grpc=private_grpc,
        k8s_hub_client=k8s_hub_client,
        name="tenant-external-pool",
        cidr="198.51.100.24/29",
        require_existing=True,
    )

    assert pool == {"id": "pool-id", "cidr": "198.51.100.24/29", "owned": False, "cr": "pool-cr"}
    private_grpc.create_external_ip_pool.assert_not_called()


def test_conformance_requires_precreated_shared_external_ip_pool(monkeypatch: pytest.MonkeyPatch) -> None:
    private_grpc = _no_pool_grpc()

    with pytest.raises(RuntimeError, match=r"conformance requires a READY ExternalIPPool"):
        setup.ensure_external_ip_pool(
            private_grpc, name="tenant-external-pool", cidr="198.51.100.24/29", require_existing=True
        )

    private_grpc.create_external_ip_pool.assert_not_called()


def test_normal_e2e_creates_missing_shared_external_ip_pool(monkeypatch: pytest.MonkeyPatch) -> None:
    private_grpc = _no_pool_grpc()
    private_grpc.create_external_ip_pool.return_value = "new-pool-id"
    monkeypatch.setattr(setup, "poll_until", lambda **kwargs: None)

    pool_id = setup.ensure_external_ip_pool(private_grpc, name="tenant-external-pool", cidr="198.51.100.24/29")

    assert pool_id == "new-pool-id"
    private_grpc.create_external_ip_pool.assert_called_once_with(
        name="tenant-external-pool", cidrs=["198.51.100.24/29"]
    )


def test_conformance_session_setup_uses_read_only_pool_policy(monkeypatch: pytest.MonkeyPatch) -> None:
    private_grpc = Mock(spec=GRPCClient)
    recorded: dict[str, object] = {}

    def record(_grpc: object, *, name: str, cidr: str, require_existing: bool) -> str:
        recorded.update(name=name, cidr=cidr, require_existing=require_existing)
        return "pool-id"

    monkeypatch.setenv("OSAC_CONFORMANCE_TARGET", "1")
    monkeypatch.setenv("OSAC_EXTERNAL_IP_POOL", "tenant-external-pool")
    monkeypatch.setenv("OSAC_EXTERNAL_IP_POOL_CIDR", "198.51.100.24/29")
    monkeypatch.setattr(e2e_conftest, "ensure_external_ip_pool", record)

    assert e2e_conftest.shared_external_ip_pool.__wrapped__(private_grpc) == "pool-id"  # type: ignore[attr-defined]
    assert recorded == {"name": "tenant-external-pool", "cidr": "198.51.100.24/29", "require_existing": True}


def test_normal_e2e_creates_missing_external_ip_pool(monkeypatch: pytest.MonkeyPatch) -> None:
    private_grpc = _no_pool_grpc()
    private_grpc.create_external_ip_pool.return_value = "new-pool-id"
    k8s_hub_client = Mock(spec=K8sClient)
    monkeypatch.setattr(stack, "wait_for_external_ip_pool_cr", lambda **kwargs: "new-pool-cr")
    monkeypatch.setattr(stack, "wait_for_external_ip_pool_ready", lambda **kwargs: None)
    monkeypatch.setattr(stack, "wait_for_external_ip_pool_grpc_ready", lambda **kwargs: None)

    pool = stack.resolve_external_ip_pool(
        private_grpc=private_grpc,
        k8s_hub_client=k8s_hub_client,
        name="tenant-external-pool",
        cidr="198.51.100.24/29",
        record={},
    )

    assert pool == {"id": "new-pool-id", "cidr": "198.51.100.24/29", "owned": True, "cr": "new-pool-cr"}
    private_grpc.create_external_ip_pool.assert_called_once_with(
        name="tenant-external-pool", cidrs=["198.51.100.24/29"]
    )
