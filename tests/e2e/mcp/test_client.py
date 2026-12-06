from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from tests.e2e.mcp.client import get_mcp_token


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


def test_get_mcp_token_allows_same_origin_redirect_and_form(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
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
                    text='<form action="/realms/test/login-actions/authenticate"></form>',
                ),
            ]
        ),
        post=Mock(
            side_effect=[
                _response(
                    status_code=302,
                    url="https://keycloak.example/realms/test/login-actions/authenticate",
                    headers={"Location": "http://localhost:8091/callback?code=authorization-code"},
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


def test_get_mcp_token_uses_configured_ca_and_does_not_follow_token_redirect(monkeypatch: pytest.MonkeyPatch) -> None:
    authorization_url = "https://keycloak.example/realms/test/protocol/openid-connect/auth"
    session = SimpleNamespace(
        verify=None,
        get=Mock(
            return_value=_response(
                status_code=200,
                url=authorization_url,
                text='<form action="/realms/test/login-actions/authenticate"></form>',
            )
        ),
        post=Mock(
            side_effect=[
                _response(
                    status_code=302,
                    url="https://keycloak.example/realms/test/login-actions/authenticate",
                    headers={"Location": "http://localhost:8091/callback?code=authorization-code"},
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
        password="password",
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
            password="password",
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
            password="password",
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
            password="password",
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
            password="password",
            resource_url="https://mcp.example",
        )

    session.post.assert_not_called()
