from __future__ import annotations

from unittest.mock import Mock

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.networking.vmaas import stack


def _pool_item(pool_id: str, cidr: str) -> dict[str, object]:
    return {"id": pool_id, "spec": {"cidrs": [cidr]}, "status": {"state": "EXTERNAL_IP_POOL_STATE_READY"}}


def test_resolve_external_ip_pool_finds_matching_pool_beyond_first_page(monkeypatch: pytest.MonkeyPatch) -> None:
    private_grpc = Mock(spec=GRPCClient)
    k8s_hub_client = Mock(spec=K8sClient)
    first_page = [_pool_item(f"pool-{index}", f"10.0.{index}.0/24") for index in range(100)]
    second_page = [_pool_item("matching-pool", "192.0.2.0/24")]
    responses = [{"items": first_page, "size": 100, "total": 101}, {"items": second_page, "size": 1, "total": 101}]
    private_grpc.call.side_effect = responses
    monkeypatch.setattr(stack, "wait_for_external_ip_pool_cr", lambda **_: "matching-pool-cr")

    pool = stack.resolve_external_ip_pool(
        private_grpc=private_grpc, k8s_hub_client=k8s_hub_client, name="new-pool", cidr="192.0.2.0/24"
    )

    assert pool == {"id": "matching-pool", "cidr": "192.0.2.0/24", "owned": False, "cr": "matching-pool-cr"}
    assert private_grpc.call.call_args_list[0].kwargs["data"] == {"offset": 0, "limit": 100}
    assert private_grpc.call.call_args_list[1].kwargs["data"] == {"offset": 100, "limit": 100}
    private_grpc.create_external_ip_pool.assert_not_called()
