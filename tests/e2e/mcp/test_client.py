from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from tests.e2e.mcp.client import MCPClient, get_mcp_token


class _SessionStub(SimpleNamespace):
    def __enter__(self) -> _SessionStub:
        return self

    def __exit__(self, *_: object) -> None:
        getattr(self, "close", lambda: None)()


def _response(*, status_code: int, url: str, headers: dict[str, str] | None = None, text: str = "") -> SimpleNamespace:
    return SimpleNamespace(
        status_code=status_code, url=url, headers=headers or {}, text=text, raise_for_status=lambda: None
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


def _accepted_response() -> SimpleNamespace:
    return SimpleNamespace(status_code=202, headers={}, raise_for_status=lambda: None)


def _deleted_response() -> SimpleNamespace:
    return SimpleNamespace(status_code=204, raise_for_status=lambda: None)


def test_get_mcp_token_allows_same_origin_redirect_and_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = _SessionStub(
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
        password="password",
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
    session = _SessionStub(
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
        password="password",
        resource_url="https://mcp.example",
    )

    assert token == "test-token"
    assert session.post.call_args_list[0].kwargs["data"] == {"username": "reader"}
    assert session.post.call_args_list[1].kwargs["data"] == {"password": "password"}
    assert all(call.kwargs["allow_redirects"] is False for call in session.post.call_args_list)


def test_get_mcp_token_populates_username_in_combined_password_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = _SessionStub(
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
                    text=(
                        '<form action="/realms/test/login-actions/password">'
                        '<input name="username"><input name="password"></form>'
                    ),
                ),
                _response(
                    status_code=302,
                    url="https://keycloak.example/realms/test/login-actions/password",
                    headers={"Location": "http://localhost:8091/callback?code=code&state=expected-state"},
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
        password="password",
        resource_url="https://mcp.example",
    )

    assert token == "test-token"
    assert session.post.call_args_list[0].kwargs["data"] == {"username": "reader"}
    assert session.post.call_args_list[1].kwargs["data"] == {"username": "reader", "password": "password"}


def test_get_mcp_token_rejects_a_callback_state_mismatch(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = _SessionStub(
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
            password="password",
            resource_url="https://mcp.example",
        )


def test_get_mcp_token_uses_configured_ca_and_closes_its_session(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    monkeypatch.setattr(
        "tests.e2e.mcp.client.secrets.token_urlsafe", Mock(side_effect=["test-verifier", "expected-state"])
    )
    session = _SessionStub(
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
    session.close = Mock()
    monkeypatch.setenv("SSL_CERT_FILE", "/tmp/environment-ssl-ca.pem")
    monkeypatch.setenv("REQUESTS_CA_BUNDLE", "/tmp/environment-requests-ca.pem")
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)

    token = get_mcp_token(
        keycloak_url="https://keycloak.example",
        realm="test",
        username="reader",
        password="password",
        resource_url="https://mcp.example",
        ca_certificate="/tmp/osac-ca-bundle.pem",
    )

    assert token == "test-token"
    assert session.verify == "/tmp/osac-ca-bundle.pem"
    assert session.get.call_args.kwargs["verify"] == "/tmp/osac-ca-bundle.pem"
    assert all(call.kwargs["verify"] == "/tmp/osac-ca-bundle.pem" for call in session.post.call_args_list)
    assert session.post.call_args_list[-1].kwargs["allow_redirects"] is False
    session.close.assert_called_once()


def test_get_mcp_token_rejects_cross_origin_redirect(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = _SessionStub(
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
            password="password",
            resource_url="https://mcp.example",
        )


def test_get_mcp_token_rejects_cross_origin_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = _SessionStub(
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
            password="password",
            resource_url="https://mcp.example",
        )


def test_get_mcp_token_rejects_backslash_authority_redirect(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = _SessionStub(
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
            password="password",
            resource_url="https://mcp.example",
        )

    assert session.get.call_count == 1


def test_get_mcp_token_rejects_backslash_authority_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = _SessionStub(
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
            password="password",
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


def test_mcp_client_uses_explicit_ca_certificate(monkeypatch: pytest.MonkeyPatch) -> None:
    session = Mock()
    session.post.side_effect = [_initialize_response(), _accepted_response()]
    session.delete.return_value = _deleted_response()
    monkeypatch.setattr("tests.e2e.mcp.client.requests.Session", lambda: session)
    monkeypatch.setenv("SSL_CERT_FILE", "/tmp/environment-ssl-ca.pem")
    monkeypatch.setenv("REQUESTS_CA_BUNDLE", "/tmp/environment-requests-ca.pem")

    client = MCPClient(
        endpoint="https://mcp.example", token_factory=lambda: "test-token", ca_certificate="/tmp/osac-ca-bundle.pem"
    )
    client.connect()
    client.close()

    assert session.verify == "/tmp/osac-ca-bundle.pem"
    assert all(call.kwargs["verify"] == "/tmp/osac-ca-bundle.pem" for call in session.post.call_args_list)
    assert session.delete.call_args.kwargs["verify"] == "/tmp/osac-ca-bundle.pem"
    session.close.assert_called_once()
