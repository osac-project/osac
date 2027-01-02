from __future__ import annotations

import traceback
from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import requests

from tests.e2e.mcp.client import MCPClient, MCPProtocolError, get_mcp_token


def _response(*, status_code: int, url: str, headers: dict[str, str] | None = None, text: str = "") -> SimpleNamespace:
    return SimpleNamespace(
        status_code=status_code,
        url=url,
        headers=headers or {},
        text=text,
        content=text.encode("utf-8"),
        raise_for_status=lambda: None,
    )


def _token_response() -> SimpleNamespace:
    return SimpleNamespace(
        status_code=200,
        url="https://keycloak.example/realms/test/protocol/openid-connect/token",
        headers={},
        text="",
        raise_for_status=lambda: None,
        json=lambda: {"access_token": "test-token"},
    )


def _initialize_response() -> SimpleNamespace:
    return SimpleNamespace(
        status_code=200,
        headers={"Content-Type": "application/json", "Mcp-Session-Id": "session-id"},
        json=lambda: {"jsonrpc": "2.0", "id": 1, "result": {"protocolVersion": "2025-11-25"}},
        raise_for_status=lambda: None,
    )


def _stream_initialize_response() -> SimpleNamespace:
    return _response(
        status_code=200,
        url="https://mcp.example",
        headers={"Content-Type": "text/event-stream", "Mcp-Session-Id": "session-id"},
        text=(
            "event: message\n"
            "id: 1\n"
            "data:\n"
            "\n"
            "event: message\n"
            "id: 1\n"
            'data: {"jsonrpc": "2.0", "id": 1, "result": {"protocolVersion": "2025-11-25"}}\n'
        ),
    )


def _accepted_response() -> SimpleNamespace:
    return SimpleNamespace(status_code=202, headers={}, raise_for_status=lambda: None)


def _deleted_response() -> SimpleNamespace:
    return SimpleNamespace(status_code=204, raise_for_status=lambda: None)


def _tool_call_response(result: dict[str, object], request_id: int) -> SimpleNamespace:
    return SimpleNamespace(
        status_code=200,
        url="https://mcp.example",
        headers={"Content-Type": "application/json"},
        text="",
        raise_for_status=lambda: None,
        json=lambda: {"jsonrpc": "2.0", "id": request_id, "result": result},
    )


def test_get_mcp_token_allows_same_origin_redirect_and_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = SimpleNamespace(
        verify=True,
        get=Mock(
            side_effect=[
                _response(
                    status_code=302,
                    url=authorization_url,
                    headers={"Location": "/realms/test/login-actions/authenticate"},
                ),
                _response(
                    status_code=200,
                    url="https://keycloak.example/realms/test/login-actions/authenticate",
                    text=(
                        '<form action="/realms/test/login-actions/authenticate">'
                        '<input name="username"><input name="password"></form>'
                    ),
                ),
            ]
        ),
        post=Mock(
            side_effect=[
                _response(
                    status_code=302,
                    url="https://keycloak.example/realms/test/login-actions/authenticate",
                    headers={"Location": "http://localhost:8091/callback?code=authorization-code&state=expected-state"},
                ),
                _token_response(),
            ]
        ),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    token = get_mcp_token(
        keycloak_url="https://keycloak.example",
        realm="test",
        username="reader",
        password_provider=lambda: "password",
        resource_url="https://mcp.example",
    )

    assert token == "test-token"
    assert session.post.call_args_list[0].args == ("https://keycloak.example/realms/test/login-actions/authenticate",)
    assert session.post.call_args_list[0].kwargs["data"] == {"username": "reader", "password": "password"}


def test_get_mcp_token_handles_split_login_forms_and_verifies_state(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = SimpleNamespace(
        verify=True,
        get=Mock(
            return_value=_response(
                status_code=200,
                url=authorization_url,
                text='<form action="/realms/test/login-actions/username"><input name="username"></form>',
            )
        ),
        post=Mock(
            side_effect=[
                _response(
                    status_code=200,
                    url="https://keycloak.example/realms/test/login-actions/username",
                    text='<form action="/realms/test/login-actions/password"><input name="password"></form>',
                ),
                _response(
                    status_code=302,
                    url="https://keycloak.example/realms/test/login-actions/password",
                    headers={"Location": "http://localhost:8091/callback?code=authorization-code&state=expected-state"},
                ),
                _token_response(),
            ]
        ),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    token = get_mcp_token(
        keycloak_url="https://keycloak.example",
        realm="test",
        username="reader",
        password_provider=lambda: "password",
        resource_url="https://mcp.example",
    )

    assert token == "test-token"
    assert session.post.call_args_list[0].kwargs["data"] == {"username": "reader"}
    assert session.post.call_args_list[1].kwargs["data"] == {"password": "password"}
    assert all(call.kwargs["allow_redirects"] is False for call in session.post.call_args_list)


def test_get_mcp_token_rejects_a_callback_state_mismatch(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = SimpleNamespace(
        verify=True,
        get=Mock(
            return_value=_response(
                status_code=200,
                url=authorization_url,
                text='<form action="/realms/test/login-actions/username"><input name="username"></form>',
            )
        ),
        post=Mock(
            side_effect=[
                _response(
                    status_code=200,
                    url="https://keycloak.example/realms/test/login-actions/username",
                    text='<form action="/realms/test/login-actions/password"><input name="password"></form>',
                ),
                _response(
                    status_code=302,
                    url="https://keycloak.example/realms/test/login-actions/password",
                    headers={"Location": "http://localhost:8091/callback?code=authorization-code&state=other"},
                ),
            ]
        ),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    with pytest.raises(RuntimeError, match="callback state did not match"):
        get_mcp_token(
            keycloak_url="https://keycloak.example",
            realm="test",
            username="reader",
            password_provider=lambda: "password",
            resource_url="https://mcp.example",
        )


def test_get_mcp_token_uses_configured_ca_and_does_not_follow_token_redirect(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = SimpleNamespace(
        verify=None,
        get=Mock(
            return_value=_response(
                status_code=200,
                url=authorization_url,
                text=(
                    '<form action="/realms/test/login-actions/authenticate">'
                    '<input name="username"><input name="password"></form>'
                ),
            )
        ),
        post=Mock(
            side_effect=[
                _response(
                    status_code=302,
                    url="https://keycloak.example/realms/test/login-actions/authenticate",
                    headers={"Location": "http://localhost:8091/callback?code=authorization-code&state=expected-state"},
                ),
                _token_response(),
            ]
        ),
    )
    monkeypatch.setenv("SSL_CERT_FILE", "/tmp/osac-ca-bundle.pem")
    monkeypatch.delenv("REQUESTS_CA_BUNDLE", raising=False)
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    token = get_mcp_token(
        keycloak_url="https://keycloak.example",
        realm="test",
        username="reader",
        password_provider=lambda: "password",
        resource_url="https://mcp.example",
    )

    assert token == "test-token"
    assert session.verify == "/tmp/osac-ca-bundle.pem"
    assert session.post.call_args_list[-1].kwargs["allow_redirects"] is False


def test_get_mcp_token_rejects_cross_origin_redirect(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = SimpleNamespace(
        verify=True,
        get=Mock(
            side_effect=[
                _response(
                    status_code=302, url=authorization_url, headers={"Location": "https://attacker.example/login"}
                )
            ]
        ),
        post=Mock(side_effect=[]),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    with pytest.raises(RuntimeError, match="redirected outside the configured origin"):
        get_mcp_token(
            keycloak_url="https://keycloak.example",
            realm="test",
            username="reader",
            password_provider=lambda: "password",
            resource_url="https://mcp.example",
        )


def test_get_mcp_token_rejects_cross_origin_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = SimpleNamespace(
        verify=True,
        get=Mock(
            side_effect=[
                _response(
                    status_code=200, url=authorization_url, text='<form action="https://attacker.example/login"></form>'
                )
            ]
        ),
        post=Mock(side_effect=[]),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    with pytest.raises(RuntimeError, match="login form targets a different origin"):
        get_mcp_token(
            keycloak_url="https://keycloak.example",
            realm="test",
            username="reader",
            password_provider=lambda: "password",
            resource_url="https://mcp.example",
        )


def test_get_mcp_token_rejects_backslash_authority_redirect(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = SimpleNamespace(
        verify=True,
        get=Mock(
            side_effect=[
                _response(
                    status_code=302,
                    url=authorization_url,
                    headers={"Location": "https://attacker.example\\@keycloak.example/login"},
                )
            ]
        ),
        post=Mock(side_effect=[]),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    with pytest.raises(RuntimeError, match="redirected outside the configured origin"):
        get_mcp_token(
            keycloak_url="https://keycloak.example",
            realm="test",
            username="reader",
            password_provider=lambda: "password",
            resource_url="https://mcp.example",
        )

    assert session.get.call_count == 1


def test_get_mcp_token_rejects_backslash_authority_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = SimpleNamespace(
        verify=True,
        get=Mock(
            side_effect=[
                _response(
                    status_code=200,
                    url=authorization_url,
                    text='<form action="https://attacker.example\\@keycloak.example/login"></form>',
                )
            ]
        ),
        post=Mock(side_effect=[]),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    with pytest.raises(RuntimeError, match="login form targets a different origin"):
        get_mcp_token(
            keycloak_url="https://keycloak.example",
            realm="test",
            username="reader",
            password_provider=lambda: "password",
            resource_url="https://mcp.example",
        )

    session.post.assert_not_called()


def test_mcp_client_disables_redirects_and_closes_its_http_session(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    session.post.side_effect = [_initialize_response(), _accepted_response()]
    session.delete.return_value = _deleted_response()
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")
    client.connect()
    client.close()

    assert all(call.kwargs["allow_redirects"] is False for call in session.post.call_args_list)
    assert session.delete.call_args.kwargs["allow_redirects"] is False
    session.close.assert_called_once()


def test_mcp_client_closes_the_http_session_when_no_mcp_session_was_issued(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")
    client.close()

    session.delete.assert_not_called()
    session.close.assert_called_once()


def test_mcp_client_accepts_http_405_session_close(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    session.post.side_effect = [_initialize_response(), _accepted_response()]
    session.delete.return_value = _response(status_code=405, url="https://mcp.example")
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")
    client.connect()
    client.close()

    session.close.assert_called_once()


def test_mcp_client_returns_the_complete_tool_result(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    tool_result = {
        "content": [{"type": "text", "text": "discovery completed"}],
        "structuredContent": {"items": [{"id": "secret-id", "name": "secret-name"}]},
    }
    session.post.side_effect = [
        _initialize_response(),
        _accepted_response(),
        _tool_call_response(tool_result, 2),
        _tool_call_response(tool_result, 3),
    ]
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")
    client.connect()

    assert client.call_tool_result("list_resources", {}, require_structured=True) == tool_result
    assert client.call_tool("list_resources", {}, require_structured=True) == tool_result["structuredContent"]


def test_mcp_client_accepts_empty_sse_priming_events(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    session.post.side_effect = [_stream_initialize_response(), _accepted_response()]
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")
    client.connect()

    assert client._protocol_version == "2025-11-25"


def test_mcp_client_accepts_multiline_sse_data_events(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    session.post.side_effect = [
        _response(
            status_code=200,
            url="https://mcp.example",
            headers={"Content-Type": "text/event-stream", "Mcp-Session-Id": "session-id"},
            text=(
                "event: message\n"
                'data: {"jsonrpc": "2.0",\n'
                'data: "id": 1, "result": {"protocolVersion": "2025-11-25"}}\n'
            ),
        ),
        _accepted_response(),
    ]
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")
    client.connect()

    assert client._protocol_version == "2025-11-25"


def test_mcp_client_decodes_sse_as_utf_8_without_charset() -> None:
    response = requests.Response()
    response.status_code = 200
    response.headers["Content-Type"] = "text/event-stream"
    response._content = (
        b'data: {"jsonrpc": "2.0", "id": 1, "result": {"protocolVersion": "2025-11-25", "label": "caf\xc3\xa9"}}\n\n'
    )
    response.encoding = requests.utils.get_encoding_from_headers(response.headers)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")
    message = client._decode_response(response, 1)

    assert message["result"]["label"] == "café"


def test_mcp_client_transport_failure_uses_safe_diagnostics(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    session.post.side_effect = requests.ConnectionError("connection to https://internal-mcp.example failed")
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    client = MCPClient(endpoint="https://mcp.example", token_factory=lambda: "test-token")

    with pytest.raises(MCPProtocolError, match=r"^MCP request failed$") as excinfo:
        client.connect()

    assert excinfo.value.__cause__ is None
    assert excinfo.value.__suppress_context__
    assert "internal-mcp.example" not in str(excinfo.value)
    assert "internal-mcp.example" not in "".join(traceback.format_exception(excinfo.value))


def test_get_mcp_token_transport_failure_hides_details_in_a_long_traceback(monkeypatch: pytest.MonkeyPatch) -> None:
    session = SimpleNamespace(
        verify=True,
        get=Mock(side_effect=requests.ConnectTimeout("https://keycloak.example?credential=REDACTED timed out")),
        post=Mock(side_effect=[]),
    )
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    def call_get_mcp_token(depth: int) -> str:
        if depth == 0:
            return get_mcp_token(
                keycloak_url="https://keycloak.example",
                realm="test",
                username="reader",
                password_provider=lambda: "password",
                resource_url="https://mcp.example",
            )
        return call_get_mcp_token(depth - 1)

    with pytest.raises(RuntimeError, match=r"^Keycloak MCP login request failed$") as excinfo:
        call_get_mcp_token(24)

    traceback_text = "".join(traceback.format_exception(excinfo.value))
    assert excinfo.value.__cause__ is None
    assert excinfo.value.__suppress_context__
    assert "keycloak.example?credential=REDACTED" not in traceback_text
    assert "Keycloak MCP login request failed" in excinfo.exconly()
