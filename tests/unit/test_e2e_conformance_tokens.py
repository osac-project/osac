from __future__ import annotations

from pathlib import Path

from tests.e2e.conftest import _file_token_factory
from tests.e2e.core.grpc_client import GRPCClient


def test_file_token_factory_rereads_the_token_file(tmp_path: Path) -> None:
    token_file = tmp_path / "token"
    token_file.write_text("token-one\n")

    factory = _file_token_factory(str(token_file))

    assert factory() == "token-one"
    token_file.write_text("token-two\n")
    assert factory() == "token-two"


def test_file_backed_grpc_client_rereads_the_token_on_every_call(tmp_path: Path) -> None:
    token_file = tmp_path / "token"
    token_file.write_text("token-one\n")
    client = GRPCClient(
        address="fulfillment.example.test:443", token_factory=_file_token_factory(str(token_file)), token_ttl=0.0
    )

    assert client.token == "token-one"
    token_file.write_text("token-two\n")
    assert client.token == "token-two"
