"""Minimal Streamable HTTP MCP client used by deployed OSAC E2E tests."""

from __future__ import annotations

import base64
import hashlib
import html
import json
import re
import secrets
import urllib.parse
from collections.abc import Callable
from typing import Any

import requests

_CALLBACK_URI = "http://localhost:8091/callback"
_INITIALIZE_PROTOCOL_VERSION = "2025-11-25"
_REDIRECT_STATUSES = (301, 302, 303, 307, 308)


class MCPError(RuntimeError):
    """A sanitized MCP transport or tool failure."""


class MCPToolError(MCPError):
    """A tool result whose safe error envelope must be inspected by the test."""

    def __init__(self, tool_name: str, text: str) -> None:
        super().__init__(f"MCP tool {tool_name} returned an error result")
        self.tool_name = tool_name
        self.text = text


def _base64url(value: bytes) -> str:
    return base64.urlsafe_b64encode(value).rstrip(b"=").decode()


def _sanitized_url(raw_url: str) -> str:
    parsed = urllib.parse.urlsplit(raw_url)
    return urllib.parse.urlunsplit((parsed.scheme, parsed.netloc, parsed.path, "", ""))


def _login_form_action(body: str) -> str:
    match = re.search(r"<form[^>]+action=(['\"])(.*?)\1", body, re.IGNORECASE | re.DOTALL)
    if match is None:
        return ""
    return html.unescape(match.group(2))


def login_for_mcp(
    *, endpoint: str, issuer_url: str, client_id: str, username: str, password: str, ca_certificate: str
) -> str:
    """Complete the deployed MCP client's PKCE login and return its access token."""
    verifier = _base64url(secrets.token_bytes(64))
    challenge = _base64url(hashlib.sha256(verifier.encode()).digest())
    resource_url = endpoint.rstrip("/") + "/"
    authorization_url = issuer_url.rstrip("/") + "/protocol/openid-connect/auth"
    token_url = issuer_url.rstrip("/") + "/protocol/openid-connect/token"
    query = urllib.parse.urlencode(
        {
            "client_id": client_id,
            "response_type": "code",
            "redirect_uri": _CALLBACK_URI,
            "state": f"osac-e2e-{secrets.token_hex(8)}",
            "scope": "openid organization",
            "code_challenge": challenge,
            "code_challenge_method": "S256",
            "resource": resource_url,
        }
    )

    with requests.Session() as session:
        session.verify = ca_certificate
        method = "GET"
        url = f"{authorization_url}?{query}"
        form: dict[str, str] | None = None
        for _ in range(20):
            response = session.request(method, url, data=form, allow_redirects=False, timeout=30)
            if response.status_code in _REDIRECT_STATUSES:
                location = response.headers.get("Location", "")
                if not location:
                    raise MCPError(f"Keycloak redirect from {_sanitized_url(url)} had no Location header")
                next_url = urllib.parse.urljoin(url, location)
                if next_url.startswith(_CALLBACK_URI):
                    parsed = urllib.parse.urlsplit(next_url)
                    values = urllib.parse.parse_qs(parsed.query)
                    error = values.get("error", [""])[0]
                    if error:
                        raise MCPError(f"Keycloak login failed at callback with {error}")
                    code = values.get("code", [""])[0]
                    if not code:
                        raise MCPError("Keycloak callback had no authorization code")
                    return _exchange_authorization_code(
                        session=session,
                        token_url=token_url,
                        code=code,
                        verifier=verifier,
                        client_id=client_id,
                        resource_url=resource_url,
                    )
                method = "GET"
                url = next_url
                form = None
                continue
            if response.status_code != 200:
                raise MCPError(f"Keycloak login returned HTTP {response.status_code} from {_sanitized_url(url)}")
            action = _login_form_action(response.text)
            if not action:
                raise MCPError(f"Keycloak returned an unexpected page at {_sanitized_url(url)}")
            method = "POST"
            url = urllib.parse.urljoin(url, action)
            form = {"username": username, "password": password, "credentialId": ""}
        raise MCPError("Keycloak login exceeded the maximum redirect count")


def _exchange_authorization_code(
    *, session: requests.Session, token_url: str, code: str, verifier: str, client_id: str, resource_url: str
) -> str:
    response = session.post(
        token_url,
        data={
            "grant_type": "authorization_code",
            "code": code,
            "redirect_uri": _CALLBACK_URI,
            "client_id": client_id,
            "code_verifier": verifier,
            "resource": resource_url,
        },
        timeout=30,
    )
    if response.status_code != 200:
        raise MCPError(f"Keycloak token exchange returned HTTP {response.status_code}")
    try:
        token = response.json().get("access_token", "")
    except requests.JSONDecodeError as exc:
        raise MCPError("Keycloak token exchange returned malformed JSON") from exc
    if not token:
        raise MCPError("Keycloak token exchange returned no access token")
    return token


class MCPClient:
    """A small Streamable HTTP client for the OSAC MCP tool surface."""

    def __init__(
        self, *, endpoint: str, token_provider: Callable[[], str], ca_certificate: str, client_name: str
    ) -> None:
        self._endpoint = endpoint
        self._token_provider = token_provider
        self._session = requests.Session()
        self._session.verify = ca_certificate
        self._session.headers.update(
            {
                "Content-Type": "application/json",
                "Accept": "application/json, text/event-stream",
                "User-Agent": f"{client_name}/0.1.0",
            }
        )
        self._next_id = 1
        self._session_id = ""
        self._protocol_version = ""
        self._set_token(token_provider())
        self._initialize()

    def __enter__(self) -> MCPClient:
        return self

    def __exit__(self, exc_type: type[BaseException] | None, *_args: object) -> None:
        try:
            self.close()
        except Exception:
            if exc_type is None:
                raise

    def close(self) -> None:
        try:
            if self._session_id:
                self._session.delete(self._endpoint, headers={"Mcp-Session-Id": self._session_id}, timeout=30)
        finally:
            self._session.close()

    def list_tools(self) -> dict[str, Any]:
        result = self._request("tools/list", {})
        assert isinstance(result, dict)
        return result

    def call_tool(self, name: str, arguments: dict[str, Any]) -> dict[str, Any]:
        result = self._request("tools/call", {"name": name, "arguments": arguments})
        assert isinstance(result, dict)
        if result.get("isError"):
            content = result.get("content", [])
            text = next((item.get("text", "") for item in content if isinstance(item, dict) and "text" in item), "")
            raise MCPToolError(name, text)
        structured = result.get("structuredContent")
        if not isinstance(structured, dict):
            raise MCPError(f"MCP tool {name} returned no structured content")
        return structured

    def _initialize(self) -> None:
        result = self._request(
            "initialize",
            {
                "protocolVersion": _INITIALIZE_PROTOCOL_VERSION,
                "capabilities": {},
                "clientInfo": {"name": "osac-e2e-mcp", "version": "0.1.0"},
            },
        )
        assert isinstance(result, dict)
        self._protocol_version = str(result.get("protocolVersion", _INITIALIZE_PROTOCOL_VERSION))
        notification = {"jsonrpc": "2.0", "method": "notifications/initialized"}
        response = self._post(payload=notification, headers=self._mcp_headers(), timeout=30)
        if response.status_code not in (200, 202):
            raise MCPError(f"MCP initialize notification returned HTTP {response.status_code}")

    def _mcp_headers(self) -> dict[str, str]:
        headers: dict[str, str] = {}
        if self._session_id:
            headers["Mcp-Session-Id"] = self._session_id
        if self._protocol_version:
            headers["Mcp-Protocol-Version"] = self._protocol_version
        return headers

    def _set_token(self, token: str) -> None:
        if not token:
            raise MCPError("MCP token provider returned no access token")
        self._session.headers["Authorization"] = f"Bearer {token}"

    def _post(self, *, payload: dict[str, Any], headers: dict[str, str], timeout: int) -> requests.Response:
        response = self._session.post(self._endpoint, json=payload, headers=headers, timeout=timeout)
        if response.status_code == 401:
            self._set_token(self._token_provider())
            response = self._session.post(self._endpoint, json=payload, headers=headers, timeout=timeout)
        return response

    def _request(self, method: str, params: dict[str, Any]) -> object:
        message_id = self._next_id
        self._next_id += 1
        message = {"jsonrpc": "2.0", "id": message_id, "method": method, "params": params}
        response = self._post(payload=message, headers=self._mcp_headers(), timeout=300)
        if response.status_code != 200:
            raise MCPError(f"MCP {method} returned HTTP {response.status_code}")
        session_id = response.headers.get("Mcp-Session-Id", "")
        if session_id:
            self._session_id = session_id
        content_type = response.headers.get("Content-Type", "")
        if "text/event-stream" in content_type:
            payload = self._sse_payload(response.text, message_id)
        else:
            try:
                payload = response.json()
            except requests.JSONDecodeError as exc:
                raise MCPError(f"MCP {method} returned malformed JSON") from exc
        if not isinstance(payload, dict):
            raise MCPError(f"MCP {method} returned a non-object response")
        if "error" in payload:
            error = payload["error"]
            assert isinstance(error, dict)
            raise MCPError(f"MCP {method} failed: {error.get('message', 'unknown error')}")
        if payload.get("id") != message_id:
            raise MCPError(f"MCP {method} returned a mismatched response ID")
        return payload.get("result")

    @staticmethod
    def _sse_payload(body: str, message_id: int) -> dict[str, Any] | None:
        data_lines: list[str] = []
        events: list[str] = []
        for line in [*body.splitlines(), ""]:
            if line.startswith("data:"):
                data_lines.append(line.removeprefix("data:").strip())
                continue
            if line:
                continue
            if data_lines:
                events.append("\n".join(data_lines))
                data_lines = []
        for event in events:
            try:
                payload = json.loads(event)
            except json.JSONDecodeError:
                continue
            if isinstance(payload, dict) and payload.get("id") == message_id:
                return payload
        return None


def safe_error_envelope(error: MCPToolError) -> dict[str, Any]:
    """Decode the bounded error text returned by an OSAC MCP tool."""
    try:
        envelope = json.loads(error.text)
    except json.JSONDecodeError as exc:
        raise MCPError(f"MCP tool {error.tool_name} returned malformed error JSON") from exc
    if not isinstance(envelope, dict):
        raise MCPError(f"MCP tool {error.tool_name} returned a non-object error envelope")
    return envelope
