from __future__ import annotations

import base64
import hashlib
import html
import json
import os
import re
import secrets
from collections.abc import Callable
from typing import Any
from urllib.parse import parse_qs, urljoin, urlparse

import requests

_LOGIN_FORM_ACTION = re.compile(r'<form[^>]+action="([^"]+)"', re.IGNORECASE)
_REDIRECT_STATUSES = {301, 302, 303, 307, 308}


def _tls_verify() -> str | bool:
    ca_bundle = os.environ.get("REQUESTS_CA_BUNDLE")
    return ca_bundle if ca_bundle else True


class MCPProtocolError(RuntimeError):
    pass


class MCPToolError(RuntimeError):
    def __init__(self, tool: str, envelope: dict[str, Any]) -> None:
        super().__init__(f"MCP tool {tool} failed")
        self.tool = tool
        self.envelope = envelope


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
        if self._closed or self._session_id is None:
            return
        for refresh in (False, True):
            response = self._session.delete(self._endpoint, headers=self._headers(refresh=refresh), timeout=30)
            if response.status_code == 401 and not refresh:
                continue
            if response.status_code not in {200, 202, 204, 404, 405}:
                response.raise_for_status()
            break
        self._closed = True

    def list_tools(self) -> list[dict[str, Any]]:
        result = self._request("tools/list", {})
        tools = result.get("tools", [])
        return tools

    def call_tool(self, name: str, arguments: dict[str, Any], *, require_structured: bool = False) -> dict[str, Any]:
        result = self._request("tools/call", {"name": name, "arguments": arguments})
        if result.get("isError"):
            text = next(
                (content.get("text", "") for content in result.get("content", []) if content.get("type") == "text"), ""
            )
            try:
                envelope = json.loads(text)
            except json.JSONDecodeError:
                envelope = {"message": text}
            raise MCPToolError(name, envelope)
        structured_content = result.get("structuredContent")
        if require_structured and not isinstance(structured_content, dict):
            raise MCPProtocolError(f"MCP tool {name} returned no structured content")
        return structured_content if isinstance(structured_content, dict) else {}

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
        for refresh in (False, True):
            response = self._session.post(
                self._endpoint, json=payload, headers=self._headers(refresh=refresh), timeout=30
            )
            if response.status_code == 401 and not refresh:
                continue
            response.raise_for_status()
            break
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
            for line in response.text.splitlines():
                if not line.startswith("data:"):
                    continue
                message = json.loads(line.removeprefix("data:").strip())
                if message.get("id") == request_id:
                    self._validate_response(message, request_id)
                    return message
        raise MCPProtocolError("MCP response used an unsupported content type")

    def _validate_response(self, message: dict[str, Any], request_id: object) -> None:
        if message.get("id") != request_id or ("result" not in message and "error" not in message):
            raise MCPProtocolError(f"MCP response did not match request {request_id}")


def get_mcp_token(*, keycloak_url: str, realm: str, username: str, password: str, resource_url: str) -> str:
    verifier = secrets.token_urlsafe(48)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
    callback_url = "http://localhost:8091/callback"
    session = requests.Session()
    session.verify = _tls_verify()
    authorization_url = f"{keycloak_url}/realms/{realm}/protocol/openid-connect/auth"
    response = session.get(
        authorization_url,
        params={
            "client_id": "osac-mcp-client",
            "response_type": "code",
            "redirect_uri": callback_url,
            "state": secrets.token_urlsafe(24),
            "scope": "openid organization",
            "code_challenge": challenge,
            "code_challenge_method": "S256",
            "resource": resource_url,
        },
        allow_redirects=False,
        timeout=30,
    )
    submitted_credentials = False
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
                break
            response = session.get(location, allow_redirects=False, timeout=30)
            continue
        if response.status_code == 200:
            if submitted_credentials:
                raise RuntimeError("Keycloak did not accept the MCP login")
            match = _LOGIN_FORM_ACTION.search(response.text)
            if match is None:
                raise RuntimeError("Keycloak did not present an MCP login form")
            action = urljoin(response.url, html.unescape(match.group(1)))
            if not _same_origin(action, keycloak_url):
                raise RuntimeError("Keycloak login form action targets an unexpected origin")
            response = session.post(
                action, data={"username": username, "password": password}, allow_redirects=False, timeout=30
            )
            submitted_credentials = True
            continue
        response.raise_for_status()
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
    )
    token_response.raise_for_status()
    token = token_response.json().get("access_token")
    if not isinstance(token, str) or not token:
        raise RuntimeError("Keycloak MCP token exchange returned no access token")
    return token


def _same_origin(url: str, origin: str) -> bool:
    parsed_url = urlparse(url)
    parsed_origin = urlparse(origin)
    if not parsed_url.scheme or not parsed_url.hostname or parsed_url.scheme != parsed_origin.scheme:
        return False
    url_port = parsed_url.port or (443 if parsed_url.scheme == "https" else 80)
    origin_port = parsed_origin.port or (443 if parsed_origin.scheme == "https" else 80)
    return parsed_url.hostname == parsed_origin.hostname and url_port == origin_port
