from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import Mock, call

import pytest

from tests.e2e import conftest
from tests.e2e.core import grpc_client


def test_private_grpc_mints_and_renews_tokens_on_demand(monkeypatch: pytest.MonkeyPatch) -> None:
    mint = Mock(side_effect=["fake-first-token", "fake-renewed-token"])
    rpc = Mock(return_value="{}")
    clock = Mock(return_value=100.0)
    monkeypatch.delenv("OSAC_CONFORMANCE_TOKEN_FILE", raising=False)
    monkeypatch.setenv("OSAC_SERVICE_ACCOUNT", "test-sa")
    monkeypatch.setattr(conftest, "run", mint)
    monkeypatch.setattr(grpc_client, "run", rpc)
    monkeypatch.setattr(grpc_client, "time", SimpleNamespace(monotonic=clock))

    # Exercise the fixture body without its cluster-dependent fixture graph.
    client = conftest.private_grpc.__wrapped__("private.example.test:443", "test-ns")
    mint.assert_not_called()

    service = f"{grpc_client.PRIVATE_API}.Tenants/List"
    mint_command = call(
        "oc", "create", "token", "test-sa", "-n", "test-ns", "--duration", "10m", "--as", "system:admin"
    )

    client.call(service=service)
    assert mint.call_args_list == [mint_command]
    assert "Authorization: Bearer fake-first-token" in rpc.call_args.args

    clock.return_value += 59
    client.call(service=service)
    assert mint.call_args_list == [mint_command]
    assert "Authorization: Bearer fake-first-token" in rpc.call_args.args

    clock.return_value += 1
    client.call(service=service)
    assert mint.call_args_list == [mint_command, mint_command]
    assert "Authorization: Bearer fake-renewed-token" in rpc.call_args.args
