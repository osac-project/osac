from __future__ import annotations

import json
from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import requests

from tests.e2e.mcp.client import MCPClient, MCPProtocolError, MCPToolError


def _client() -> MCPClient:
    return MCPClient(endpoint="https://mcp.example.test", token_factory=lambda: "token")


@pytest.mark.parametrize("has_session", [False, True])
def test_close_closes_local_session(has_session: bool) -> None:
    client = _client()
    session = Mock()
    client._session = session
    if has_session:
        client._session_id = "session-id"
        session.delete.side_effect = requests.HTTPError("remote termination failed")

    if has_session:
        with pytest.raises(requests.HTTPError, match="remote termination failed"):
            client.close()
    else:
        client.close()

    session.close.assert_called_once_with()


def test_call_tool_rejects_non_object_error_envelope(monkeypatch: pytest.MonkeyPatch) -> None:
    client = _client()
    response = {"isError": True, "content": [{"type": "text", "text": "null"}]}
    monkeypatch.setattr(client, "_request", Mock(return_value=response))

    with pytest.raises(MCPProtocolError, match="invalid error envelope"):
        client.call_tool("test_tool", {})


def test_call_tool_returns_structured_success(monkeypatch: pytest.MonkeyPatch) -> None:
    client = _client()
    response = {"isError": False, "structuredContent": {"items": [{"id": "resource-id"}]}}
    monkeypatch.setattr(client, "_request", Mock(return_value=response))

    result = client.call_tool("test_tool", {}, require_structured=True)

    assert result == response["structuredContent"]


def test_call_tool_raises_valid_tool_error(monkeypatch: pytest.MonkeyPatch) -> None:
    client = _client()
    envelope = {"category": "invalid_input", "grpc_code": "InvalidArgument", "retryable": False, "message": "rejected"}
    response = {"isError": True, "content": [{"type": "text", "text": json.dumps(envelope)}]}
    monkeypatch.setattr(client, "_request", Mock(return_value=response))

    with pytest.raises(MCPToolError) as error:
        client.call_tool("test_tool", {})

    assert error.value.tool == "test_tool"
    assert error.value.envelope == envelope


def test_decode_response_rejects_another_request_id() -> None:
    client = _client()
    response = SimpleNamespace(headers={"Content-Type": "application/json"}, json=lambda: {"id": 2, "result": {}})

    with pytest.raises(MCPProtocolError, match="did not match request 1"):
        client._decode_response(response, 1)
