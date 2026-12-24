from __future__ import annotations

import base64
import hashlib
import hmac
import json
import os
import secrets
from collections.abc import Callable
from html.parser import HTMLParser
from typing import Any
from urllib.parse import parse_qs, urljoin, urlparse

import requests

_REDIRECT_STATUSES = {301, 302, 303, 307, 308}
_DEFAULT_PORTS = {"http": 80, "https": 443}


def _tls_verify() -> str | bool:
    return os.environ.get("SSL_CERT_FILE") or os.environ.get("REQUESTS_CA_BUNDLE") or True


def _same_keycloak_origin(destination: str, keycloak_url: str) -> bool:
    if "\\" in destination:
        return False
    destination_url = urlparse(urljoin(keycloak_url, destination))
    keycloak = urlparse(keycloak_url)
    destination_port = destination_url.port or _DEFAULT_PORTS.get(destination_url.scheme)
    keycloak_port = keycloak.port or _DEFAULT_PORTS.get(keycloak.scheme)
    return (
        destination_url.scheme != ""
        and destination_url.hostname is not None
        and destination_url.scheme == keycloak.scheme
        and destination_url.hostname == keycloak.hostname
        and destination_port == keycloak_port
    )


class MCPProtocolError(RuntimeError):
    pass


class MCPToolError(RuntimeError):
    def __init__(self, tool: str, envelope: dict[str, Any]) -> None:
        super().__init__(f"MCP tool {tool} failed")
        self.tool = tool
        self.envelope = envelope


class _LoginFormParser(HTMLParser):
    def __init__(self) -> None:
        super().__init__(convert_charrefs=True)
        self.action: str | None = None
        self.inputs: dict[str, str] = {}
        self._in_first_form = False

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        attributes = dict(attrs)
        if tag == "form":
            if self.action is None:
                self._in_first_form = True
                self.action = attributes.get("action")
            return
        if not self._in_first_form or tag != "input":
            return
        name = attributes.get("name")
        if name:
            self.inputs[name] = attributes.get("value") or ""

    def handle_endtag(self, tag: str) -> None:
        if tag == "form" and self._in_first_form:
            self._in_first_form = False


def _login_form(text: str) -> tuple[str, dict[str, str]]:
    parser = _LoginFormParser()
    parser.feed(text)
    parser.close()
    if parser.action is None:
        raise RuntimeError("Keycloak did not present an MCP login form")
    return parser.action, parser.inputs


class MCPClient:
    def __init__(self, *, endpoint: str, token_factory: Callable[[], str]) -> None:
        self._endpoint = endpoint.rstrip("/")
        self._token_factory = token_factory
        self._token: str | None = None
        self._session = requests.Session()
        self._session.verify = _tls_verify()
        self._request_id = 0
        self._session_id: str | None = None
        self._protocol_version = "2025-11-25"
        self._closed = False

    def connect(self) -> None:
        result = self._request(
            "initialize",
            {
                "protocolVersion": self._protocol_version,
                "capabilities": {},
                "clientInfo": {"name": "osac-e2e-mcp-client", "version": "1.0.0"},
            },
        )
        self._protocol_version = result["protocolVersion"]
        self._notify("notifications/initialized", {})

    def close(self) -> None:
        if self._closed:
            return
        try:
            if self._session_id is not None:
                response = self._session.delete(
                    self._endpoint, headers=self._headers(), timeout=30, allow_redirects=False
                )
                if response.status_code == 401:
                    response = self._session.delete(
                        self._endpoint, headers=self._headers(refresh=True), timeout=30, allow_redirects=False
                    )
                if response.status_code not in {200, 202, 204, 404, 405}:
                    raise MCPProtocolError(f"MCP session close failed with HTTP status {response.status_code}")
        except requests.RequestException:
            raise MCPProtocolError("MCP session close request failed") from None
        finally:
            self._session.close()
            self._closed = True

    def list_tools(self) -> list[dict[str, Any]]:
        result = self._request("tools/list", {})
        tools = result.get("tools", [])
        return tools

    def call_tool(self, name: str, arguments: dict[str, Any], *, require_structured: bool = False) -> dict[str, Any]:
        result = self.call_tool_result(name, arguments, require_structured=require_structured)
        structured_content = result.get("structuredContent")
        return structured_content if isinstance(structured_content, dict) else {}

    def call_tool_result(
        self, name: str, arguments: dict[str, Any], *, require_structured: bool = False
    ) -> dict[str, Any]:
        result = self._request("tools/call", {"name": name, "arguments": arguments})
        if result.get("isError"):
            text = next(
                (content.get("text", "") for content in result.get("content", []) if content.get("type") == "text"), ""
            )
            try:
                envelope = json.loads(text)
            except json.JSONDecodeError:
                envelope = {"message": text}
            if not isinstance(envelope, dict):
                envelope = {"message": text}
            missing_fields = {"category", "grpc_code", "retryable"} - envelope.keys()
            if missing_fields:
                raise MCPProtocolError(f"MCP tool {name} returned an invalid error envelope: {sorted(missing_fields)}")
            raise MCPToolError(name, envelope)
        structured_content = result.get("structuredContent")
        if require_structured and not isinstance(structured_content, dict):
            raise MCPProtocolError(f"MCP tool {name} returned no structured content")
        return result

    def _headers(self, *, refresh: bool = False) -> dict[str, str]:
        if refresh or self._token is None:
            self._token = self._token_factory()
        headers = {
            "Authorization": f"Bearer {self._token}",
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
        }
        if self._session_id is not None:
            headers["Mcp-Session-Id"] = self._session_id
        if self._protocol_version is not None:
            headers["Mcp-Protocol-Version"] = self._protocol_version
        return headers

    def _request(self, method: str, params: dict[str, Any]) -> dict[str, Any]:
        self._request_id += 1
        request_id = self._request_id
        payload = {"jsonrpc": "2.0", "id": request_id, "method": method, "params": params}
        message, _ = self._post(payload)
        if message is None:
            raise MCPProtocolError(f"MCP request {method} returned no JSON-RPC response")
        if "error" in message:
            raise MCPProtocolError(f"MCP request {method} failed")
        return message.get("result", {})

    def _notify(self, method: str, params: dict[str, Any]) -> None:
        payload = {"jsonrpc": "2.0", "method": method, "params": params}
        _, response = self._post(payload, notification=True)
        if response.status_code not in {200, 202, 204}:
            raise MCPProtocolError(f"MCP notification {method} was not accepted")

    def _post(
        self, payload: dict[str, Any], *, notification: bool = False
    ) -> tuple[dict[str, Any] | None, requests.Response]:
        response: requests.Response | None = None
        try:
            for refresh in (False, True):
                response = self._session.post(
                    self._endpoint,
                    json=payload,
                    headers=self._headers(refresh=refresh),
                    timeout=30,
                    allow_redirects=False,
                )
                if response.status_code == 401 and not refresh:
                    continue
                if response.status_code >= 400:
                    raise MCPProtocolError(f"MCP request failed with HTTP status {response.status_code}")
                break
        except requests.RequestException:
            raise MCPProtocolError("MCP request failed") from None
        if response is None:
            raise MCPProtocolError("MCP request did not run")
        session_id = response.headers.get("Mcp-Session-Id")
        if session_id and self._session_id is None:
            self._session_id = session_id
        if notification:
            return None, response
        return self._decode_response(response, payload.get("id")), response

    def _decode_response(self, response: requests.Response, request_id: object) -> dict[str, Any]:
        content_type = response.headers.get("Content-Type", "")
        if "application/json" in content_type:
            message: dict[str, Any] = response.json()
            self._validate_response(message, request_id)
            return message
        if "text/event-stream" in content_type:
            events: list[str] = []
            data_lines: list[str] = []
            for line in response.content.decode("utf-8").splitlines():
                if line.startswith("data:"):
                    payload = line.removeprefix("data:")
                    if payload.startswith(" "):
                        payload = payload[1:]
                    data_lines.append(payload)
                    continue
                if line:
                    continue
                if data_lines:
                    events.append("\n".join(data_lines))
                    data_lines.clear()
            if data_lines:
                events.append("\n".join(data_lines))

            received_message = False
            for payload in events:
                if not payload:
                    continue
                message = json.loads(payload)
                received_message = True
                if message.get("id") == request_id:
                    self._validate_response(message, request_id)
                    return message
            if received_message:
                raise MCPProtocolError("MCP response stream did not match the request ID")
        raise MCPProtocolError("MCP response used an unsupported content type")

    def _validate_response(self, message: dict[str, Any], request_id: object) -> None:
        if message.get("id") != request_id or ("result" not in message and "error" not in message):
            raise MCPProtocolError(f"MCP response did not match request {request_id}")


def get_mcp_token(
    *, keycloak_url: str, realm: str, username: str, password_provider: Callable[[], str], resource_url: str
) -> str:
    __tracebackhide__ = True
    try:
        return _get_mcp_token(
            keycloak_url=keycloak_url,
            realm=realm,
            username=username,
            password_provider=password_provider,
            resource_url=resource_url,
        )
    except requests.RequestException:
        raise RuntimeError("Keycloak MCP login request failed") from None


def _get_mcp_token(
    *, keycloak_url: str, realm: str, username: str, password_provider: Callable[[], str], resource_url: str
) -> str:
    verifier = secrets.token_urlsafe(48)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
    callback_url = "http://localhost:8091/callback"
    state = secrets.token_urlsafe(24)
    session = requests.Session()
    session.verify = _tls_verify()
    authorization_url = f"{keycloak_url}/realms/{realm}/protocol/openid-connect/auth"
    response = session.get(
        authorization_url,
        params={
            "client_id": "osac-mcp-client",
            "response_type": "code",
            "redirect_uri": callback_url,
            "state": state,
            "scope": "openid organization",
            "code_challenge": challenge,
            "code_challenge_method": "S256",
            "resource": resource_url,
        },
        allow_redirects=False,
        timeout=30,
    )
    submitted_credentials = False
    username_submitted = False
    authorization_code: str | None = None
    for _ in range(12):
        if response.status_code in _REDIRECT_STATUSES:
            location = response.headers.get("Location", "")
            if location.startswith(callback_url):
                query = parse_qs(urlparse(location).query)
                if query.get("error"):
                    raise RuntimeError("Keycloak rejected the MCP login")
                authorization_code = query.get("code", [None])[0]
                if authorization_code is None:
                    raise RuntimeError("Keycloak callback returned no authorization code")
                if not hmac.compare_digest(query.get("state", [None])[0] or "", state):
                    raise RuntimeError("Keycloak callback state did not match the MCP login")
                break
            redirect_destination = urljoin(response.url, location)
            if not _same_keycloak_origin(redirect_destination, keycloak_url):
                raise RuntimeError("Keycloak MCP login redirected outside the configured origin")
            response = session.get(redirect_destination, allow_redirects=False, timeout=30)
            continue
        if response.status_code == 200:
            action, fields = _login_form(response.text)
            data = dict(fields)
            action_url = urljoin(response.url, action)
            if not _same_keycloak_origin(action_url, keycloak_url):
                raise RuntimeError("Keycloak MCP login form targets a different origin")
            if "username" in fields:
                if username_submitted:
                    raise RuntimeError("Keycloak did not accept the MCP login")
                data["username"] = username
                username_submitted = True
            if "password" in fields:
                if submitted_credentials:
                    raise RuntimeError("Keycloak did not accept the MCP login")
                data["password"] = password_provider()
                submitted_credentials = True
            if "username" not in fields and "password" not in fields:
                raise RuntimeError("Keycloak did not present an MCP login form")
            response = session.post(action_url, data=data, allow_redirects=False, timeout=30)
            continue
        if response.status_code >= 400:
            raise RuntimeError(f"Keycloak MCP login failed with HTTP status {response.status_code}")
        raise RuntimeError("Keycloak MCP login ended unexpectedly")
    if authorization_code is None:
        raise RuntimeError("Keycloak MCP login did not return an authorization code")
    token_url = f"{keycloak_url}/realms/{realm}/protocol/openid-connect/token"
    token_response = session.post(
        token_url,
        data={
            "grant_type": "authorization_code",
            "code": authorization_code,
            "redirect_uri": callback_url,
            "client_id": "osac-mcp-client",
            "code_verifier": verifier,
            "resource": resource_url,
        },
        timeout=30,
        allow_redirects=False,
    )
    if token_response.status_code >= 400:
        raise RuntimeError(f"Keycloak MCP token exchange failed with HTTP status {token_response.status_code}")
    token = token_response.json().get("access_token")
    if not isinstance(token, str) or not token:
        raise RuntimeError("Keycloak MCP token exchange returned no access token")
    return token
