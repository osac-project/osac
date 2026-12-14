# Copyright (c) 2026 Aviz Networks
# SPDX-License-Identifier: Apache-2.0
"""A small client for the ONES Fabric Manager (FM) tenant API.

Built on ansible.module_utils.urls so it needs nothing outside ansible-core.
What it knows about ONES (see the ONES GFX SDK, github.com/AvizNetworks/ones-gfx-sdk):

- Login: POST {url}/api/user/login {username, password}; the token is
  data.token and travels in a raw ``authorization`` header (no "Bearer").
  A 401 triggers one re-login and one retry.
- Most FM routes go through the gateway at {url}/api/fm/<path>. Some routes
  (ip-address, vf-interfaces, shared-services, ...) are not proxied and go to
  FM directly at {fm_direct_url}/<path>. The gateway answers an unproxied
  route with the UI's HTML and HTTP 200, so a non-JSON 200 is an error here.
- Success envelope: {"status": "success", "message", "data"}; data may be a
  JSON-encoded string. Errors: {"status": "error", "message",
  "error": {"code", "detail"}} or {"error": "<CODE>", "message"}.
- Aviz Service Gateway (FM direct routes of the Aviz Gateway API for OSAC):
  the tenant's internet access (NAT pool and
  elastic IPs) under /fabrics/{f}/tenants/{t}/gateway/internet-access, and
  external address pools with reservations under /fabrics/{f}/external-ip-pools.
- Async writes (Prefer: respond-async) return data.operationId; poll
  GET /api/fm/operations/{id} until SUCCESS or FAILED. Then poll the tenant
  until config_status is terminal: "1" PASS is the only success; "0" FAIL,
  "4" BROWN_FIELD and "5" SKIPPED are terminal; "2" and "3" are in progress.

Error messages never contain the password, the token, or a response body;
only the HTTP status, the ONES error code, and the ONES message (truncated).
"""

from __future__ import annotations

import json
import re
import time
import uuid
from typing import Any
from urllib.parse import quote, urlsplit, urlunsplit

from ansible.module_utils.six.moves.urllib.error import HTTPError, URLError
from ansible.module_utils.urls import open_url

CONFIG_PASS = "1"
CONFIG_NOT_STARTED = "2"
CONFIG_IN_PROGRESS = ("2", "3")
CONFIG_TERMINAL_BAD = {"0": "FAIL", "4": "BROWN_FIELD", "5": "SKIPPED"}

# HTTP statuses where the same request could succeed later.
RETRYABLE_STATUSES = {0, 401, 403, 404, 408, 409, 423, 425, 429, 500, 502, 503, 504}

CONNECTION_ARGS = dict(
    url=dict(type="str", required=True),
    username=dict(type="str", required=True),
    password=dict(type="str", required=True, no_log=True),
    fabric=dict(type="str", required=True),
    fm_direct_url=dict(type="str", default=""),
    validate_certs=dict(type="bool", default=True),
    ca_path=dict(type="str", default=""),
    request_timeout=dict(type="int", default=60),
    wait_timeout=dict(type="int", default=1200),
    poll_interval=dict(type="int", default=5),
)


class OnesError(Exception):
    """An ONES API failure: HTTP status (0 for transport), ONES code, message."""

    def __init__(self, status: int, code: str, message: str, retryable: bool | None = None):
        self.status = int(status or 0)
        self.code = str(code or "")
        self.message = str(message or "")[:300]
        # The untruncated text, for classifying the error; never shown whole.
        self.detail = str(message or "")[:4000]
        self.retryable = (self.status in RETRYABLE_STATUSES) if retryable is None else bool(retryable)
        super().__init__(self.describe())

    def describe(self) -> str:
        parts = []
        if self.status:
            parts.append(f"HTTP {self.status}")
        elif self.code == "UNREACHABLE":
            parts.append("no HTTP response")
        if self.code:
            parts.append(self.code)
        if self.message:
            parts.append(self.message)
        return ": ".join(parts)

    def result(self) -> dict:
        """Fields a module adds to fail_json so the caller can classify the error."""
        return {"ones_status": self.status, "ones_code": self.code, "retryable": self.retryable}


def _parse_json(raw: bytes) -> Any:
    if not raw:
        return None
    try:
        return json.loads(raw.decode("utf-8"))
    except (ValueError, UnicodeDecodeError):
        raise ValueError("not JSON")


def _unwrap(body: Any) -> Any:
    """Unwrap the ONES success envelope; data may be a JSON-encoded string."""
    if not isinstance(body, dict) or body.get("status") != "success":
        return body
    if "data" in body:
        data = body["data"]
        if isinstance(data, str):
            if not data:
                return {"message": body.get("message", "")}
            try:
                return json.loads(data)
            except ValueError:
                return {"message": data}
        return data
    return {"message": body.get("message", "")}


def _error_fields(body: Any) -> tuple[str, str]:
    if not isinstance(body, dict):
        return "", ""
    err = body.get("error")
    if isinstance(err, dict):
        code = err.get("code") or ""
    elif isinstance(err, str):
        code = err
    else:
        code = body.get("errorType") or body.get("code") or ""
    return str(code), str(body.get("message") or "")


def default_fm_direct_url(url: str) -> str:
    """https://host:<any>/... -> https://host:8443, as the ONES SDK does."""
    parts = urlsplit(url)
    host = parts.hostname or ""
    if ":" in host:
        host = f"[{host}]"
    return urlunsplit((parts.scheme or "https", f"{host}:8443", "", "", ""))


class OnesClient:
    def __init__(self, params: dict, sleep=time.sleep, clock=time.monotonic):
        self.url = params["url"].rstrip("/")
        self.username = params["username"]
        self.password = params["password"]
        self.fabric = params["fabric"]
        self.fm_direct_url = (params.get("fm_direct_url") or default_fm_direct_url(self.url)).rstrip("/")
        self.validate_certs = bool(params.get("validate_certs", True))
        self.ca_path = params.get("ca_path") or None
        self.request_timeout = int(params.get("request_timeout") or 60)
        self.wait_timeout = int(params.get("wait_timeout") or 1200)
        self.poll_interval = max(0, int(params.get("poll_interval") if params.get("poll_interval") is not None else 5))
        self.token = ""
        self._sleep = sleep
        self._clock = clock

    # ------------------------------------------------------------------ HTTP
    def _open(self, method: str, url: str, body: Any = None, headers: dict | None = None) -> tuple[int, Any]:
        data = json.dumps(body).encode() if body is not None else None
        hdrs = {"Accept": "application/json"}
        if data is not None:
            hdrs["Content-Type"] = "application/json"
        hdrs.update(headers or {})
        try:
            resp = open_url(
                url, data=data, method=method, headers=hdrs, timeout=self.request_timeout,
                validate_certs=self.validate_certs, ca_path=self.ca_path,
                follow_redirects="none", use_proxy=True,
            )
            status, raw = resp.getcode(), resp.read()
        except HTTPError as exc:
            status = exc.code
            try:
                raw = exc.read()
            except Exception:  # pragma: no cover - body already consumed
                raw = b""
            try:
                parsed = _parse_json(raw)
            except ValueError:
                parsed = None
            code, message = _error_fields(parsed)
            raise OnesError(status, code, message)
        except URLError as exc:
            raise OnesError(0, "UNREACHABLE", f"cannot reach ONES ({type(exc.reason).__name__})")
        except OSError as exc:
            raise OnesError(0, "UNREACHABLE", f"cannot reach ONES ({type(exc).__name__})")
        try:
            parsed = _parse_json(raw)
        except ValueError:
            # The gateway answers a route it does not proxy with the UI's HTML.
            # Retryable: it is a routing setting (ONES_FM_DIRECT_URL) the operator can fix.
            raise OnesError(status, "NOT_JSON", f"ONES answered {method} {urlsplit(url).path} with a non-JSON body",
                            retryable=True)
        # Only the error envelope: an operation record has its own status field
        # (PENDING/RUNNING/SUCCESS/FAILED) that wait_operation reads.
        if isinstance(parsed, dict) and parsed.get("status") == "error":
            code, message = _error_fields(parsed)
            raise OnesError(status, code, message)
        return status, parsed

    def login(self) -> None:
        _, body = self._open("POST", f"{self.url}/api/user/login",
                             {"username": self.username, "password": self.password})
        token = ((body or {}).get("data") or {}).get("token") if isinstance(body, dict) else None
        if not token:
            raise OnesError(0, "LOGIN_FAILED", "ONES login returned no token", retryable=True)
        self.token = token

    def request(self, method: str, path: str, body: Any = None, direct: bool = False,
                prefer: str | None = None, idempotency_key: str | None = None) -> tuple[int, Any]:
        """Call an FM route; returns (status, unwrapped body)."""
        if not self.token:
            self.login()
        base = self.fm_direct_url if direct else f"{self.url}/api/fm"
        url = f"{base}/{path.lstrip('/')}"
        headers = {}
        if prefer:
            headers["Prefer"] = prefer
        if idempotency_key:
            headers["Idempotency-Key"] = idempotency_key
        for attempt in (1, 2):
            headers["authorization"] = self.token
            try:
                status, parsed = self._open(method, url, body, headers)
                return status, _unwrap(parsed)
            except OnesError as exc:
                if exc.status == 401 and attempt == 1:
                    self.login()
                    continue
                raise
        raise AssertionError("unreachable")  # pragma: no cover

    # ------------------------------------------------------------- helpers
    def _fabric_path(self, *parts: str) -> str:
        return "/".join(["fabrics", quote(self.fabric, safe="")] + [quote(p, safe="") for p in parts])

    def _deadline(self) -> float:
        return self._clock() + self.wait_timeout

    def wait_operation(self, operation_id: str) -> dict:
        deadline = self._deadline()
        while True:
            _, op = self.request("GET", f"operations/{quote(operation_id, safe='')}")
            op = op if isinstance(op, dict) else {}
            status = str(op.get("status") or "").upper()
            if status == "SUCCESS":
                return op
            if status in ("FAILED", "FAILURE"):
                # The fabric did not apply the change; the request itself was
                # accepted, so the same request can succeed later.
                raise OnesError(0, "OPERATION_FAILED",
                                f"ONES operation {operation_id} failed: {op.get('errorMessage') or 'no reason given'}",
                                retryable=True)
            if self._clock() >= deadline:
                raise OnesError(0, "OPERATION_TIMEOUT",
                                f"ONES operation {operation_id} is still {status or 'unknown'} after {self.wait_timeout}s",
                                retryable=True)
            self._sleep(self.poll_interval)

    def _run_async(self, method: str, path: str, body: Any) -> Any:
        """Send an async write and wait for its operation; a sync answer is accepted too.

        Each write gets a fresh Idempotency-Key: ONES replays the original
        operation for a reused key, so a fixed key would turn a later re-add
        of the same server into a replay of an old result.
        """
        _, data = self.request(method, path, body, prefer="respond-async", idempotency_key=str(uuid.uuid4()))
        if isinstance(data, dict) and data.get("operationId"):
            return self.wait_operation(str(data["operationId"]))
        return data

    # -------------------------------------------------------------- tenants
    def list_tenants(self) -> list[dict]:
        _, data = self.request("GET", self._fabric_path("tenants"))
        tenants = data.get("tenants") if isinstance(data, dict) else data
        return [t for t in (tenants or []) if isinstance(t, dict)]

    def get_tenant(self, name: str) -> dict | None:
        try:
            _, data = self.request("GET", self._fabric_path("tenants", name))
        except OnesError as exc:
            if exc.status == 404:
                return None
            raise
        tenant = data.get("tenant") if isinstance(data, dict) and "tenant" in data else data
        return tenant if isinstance(tenant, dict) and tenant else None

    def create_tenant(self, body: dict) -> None:
        self._run_async("POST", self._fabric_path("tenants"), body)

    def delete_tenant(self, name: str) -> bool:
        """Delete a tenant; False when it was already gone."""
        try:
            self._run_async("DELETE", self._fabric_path("tenants", name), None)
        except OnesError as exc:
            if exc.status == 404 and exc.code in ("", "TENANT_NOT_FOUND"):
                return False
            raise
        return True

    def patch_servers(self, tenant: str, operation: str, servers: list[str]) -> None:
        body = {"operation": operation, "servers": [{"serverName": s, "shared": False} for s in servers]}
        self._run_async("PATCH", self._fabric_path("tenants", tenant), body)

    def wait_config(self, name: str, empty_ok: bool = False) -> dict:
        """Poll the tenant until config_status is terminal; PASS returns it.

        ONES pushes a tenant to the switches only once it holds servers: a
        tenant without servers stays at "2" NOT_STARTED (seen on ONES 4.4).
        With empty_ok, such a tenant is returned as it is.
        """
        deadline = self._deadline()
        while True:
            tenant = self.get_tenant(name)
            if tenant is None:
                raise OnesError(404, "TENANT_NOT_FOUND", f"ONES tenant {name} disappeared while it was configured")
            status = str(tenant.get("config_status", ""))
            if status == CONFIG_PASS:
                return tenant
            if empty_ok and status == CONFIG_NOT_STARTED and not tenant_servers(tenant):
                return tenant
            if status in CONFIG_TERMINAL_BAD:
                raise OnesError(0, "CONFIG_" + CONFIG_TERMINAL_BAD[status],
                                f"ONES tenant {name} configuration ended in {CONFIG_TERMINAL_BAD[status]}",
                                retryable=status == "0")
            if self._clock() >= deadline:
                raise OnesError(0, "CONFIG_TIMEOUT",
                                f"ONES tenant {name} is not configured after {self.wait_timeout}s (config_status {status or 'unknown'})",
                                retryable=True)
            self._sleep(self.poll_interval)

    def tenant_compute_ip(self, tenant: str, server: str) -> dict | None:
        """The IPAM allocation of a server in a tenant, or None when there is none yet.

        ONES answers 404 in two cases: IPAM_NOT_CONFIGURED (the tenant has no
        IPAM pool, for example IPAM is off on the fabric) can never yield an
        address, so it is final; SERVER_NOT_ALLOCATED_TO_TENANT means none yet.
        """
        try:
            _, data = self.request("GET", self._fabric_path("tenants", tenant, "computes", server, "ip-address"), direct=True)
        except OnesError as exc:
            if exc.status == 404 and exc.code == "IPAM_NOT_CONFIGURED":
                raise OnesError(404, exc.code,
                                f"ONES tenant {tenant} has no IPAM pool; enable IPAM on fabric {self.fabric}",
                                retryable=False)
            if exc.status == 404:
                return None
            raise
        return data if isinstance(data, dict) else None

    # ------------------------------------------------------------- gateways
    def get_gateway(self, name: str) -> dict | None:
        """An Aviz Service Gateway of the fabric, or None when ONES has none by that name.

        The gateway routes are not proxied by the ONES UI gateway; they go to
        FM directly.
        """
        try:
            _, data = self.request("GET", self._fabric_path("gateways", name), direct=True)
        except OnesError as exc:
            if exc.status == 404:
                return None
            raise
        return data if isinstance(data, dict) and data else None

    def set_internet_access(self, gateway: str, tenant: str, body: dict) -> Any:
        """PUT .../gateways/{g}/tenants/{t}/internet-access: the legacy NAT route.

        Takes {enabled, pool, sessionLimit, announcePool} only, no ExternalIPs.
        Used only when FM has no tenant-level route (FM builds before
        fmd-596bfe09).
        """
        _, data = self.request("PUT", self._fabric_path("gateways", gateway, "tenants", tenant, "internet-access"),
                               body, direct=True)
        return data

    # ----------------------------------------- tenant internet access (FM)
    # The tenant-level routes pass the gateway's InternetAccessSpec through
    # unchanged (snake_case): {enabled, pool, session_limit, announce_pool,
    # elastic_ips: [{external, local, inbound_only, ...}]}. A PUT merges: a
    # field left out keeps its value. Writes answer {outcome, revision,
    # converged, detail}; only converged true is done.
    def _internet_path(self, tenant: str, *more: str) -> str:
        return self._fabric_path("tenants", tenant, "gateway", "internet-access", *more)

    def get_tenant_internet(self, tenant: str) -> dict | None:
        """The tenant's InternetAccessSpec, or None when it has no internet access."""
        try:
            _, data = self.request("GET", self._internet_path(tenant), direct=True)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc):
                return None
            raise
        return data if isinstance(data, dict) else None

    def put_tenant_internet(self, tenant: str, body: dict) -> dict:
        _, data = self.request("PUT", self._internet_path(tenant), body, direct=True)
        return require_converged(data, f"internet access of tenant {tenant}")

    def delete_tenant_internet(self, tenant: str) -> bool:
        """Remove the tenant's internet access; False when there was none."""
        try:
            _, data = self.request("DELETE", self._internet_path(tenant), direct=True)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc):
                return False
            raise
        if isinstance(data, dict) and str(data.get("outcome") or "").upper() == "ALREADY_ABSENT":
            return False
        require_converged(data, f"internet access of tenant {tenant}")
        return True

    def add_elastic_ip(self, tenant: str, spec: dict) -> dict:
        _, data = self.request("POST", self._internet_path(tenant, "elastic-ips"), spec, direct=True)
        return require_converged(data, f"elastic IP {spec.get('external')} of tenant {tenant}")

    def remove_elastic_ip(self, tenant: str, external: str) -> bool:
        """Detach one elastic IP; False when it was not there."""
        try:
            _, data = self.request("DELETE", self._internet_path(tenant, "elastic-ips", external), direct=True)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc):
                return False
            raise
        require_converged(data, f"elastic IP {external} of tenant {tenant}")
        return True

    # ------------------------------------------- external address pools (FM)
    def get_pool(self, name: str) -> dict | None:
        try:
            _, data = self.request("GET", self._fabric_path("external-ip-pools", name), direct=True)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc):
                return None
            raise
        return data if isinstance(data, dict) else None

    def create_pool(self, name: str, cidrs: list[str]) -> Any:
        _, data = self.request("POST", self._fabric_path("external-ip-pools"), {"name": name, "cidrs": cidrs},
                               direct=True)
        return data

    def delete_pool(self, name: str) -> bool:
        """Delete a pool; False when it was already gone. 409 (addresses reserved) is raised."""
        try:
            self.request("DELETE", self._fabric_path("external-ip-pools", name), direct=True)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc):
                return False
            raise
        return True

    def reserve_address(self, pool: str, reservation_id: str) -> str:
        """Reserve one address of the pool under an ID; the same ID returns the same address."""
        _, data = self.request("POST", self._fabric_path("external-ip-pools", pool, "reservations"),
                               {"id": reservation_id}, direct=True)
        address = data.get("address") if isinstance(data, dict) else None
        if not isinstance(address, str) or not address:
            raise OnesError(0, "NO_ADDRESS", f"ONES returned no address for reservation {reservation_id}",
                            retryable=True)
        return address

    def release_address(self, pool: str, reservation_id: str) -> bool:
        """Release a reservation; False when there was none (or the pool is gone)."""
        try:
            self.request("DELETE", self._fabric_path("external-ip-pools", pool, "reservations", reservation_id),
                         direct=True)
        except OnesError as exc:
            if exc.status == 404 and not route_missing(exc):
                return False
            raise
        return True


def owned_tenant(client: "OnesClient", name: str, owner_marker: str) -> dict | None:
    """The tenant, None when it does not exist; FOREIGN_TENANT (final) when it is not ours."""
    tenant = client.get_tenant(name)
    if tenant is not None and owner_marker and owner_marker not in str(tenant.get("description") or ""):
        raise OnesError(0, "FOREIGN_TENANT",
                        f"ONES tenant {name} does not belong to this resource; refusing to change it.",
                        retryable=False)
    return tenant


def foreign_tenant(exc: OnesError) -> bool:
    """owned_tenant refused the tenant: on a delete that means our state is absent."""
    return exc.code == "FOREIGN_TENANT"


def gateway_last_address(exc: OnesError) -> bool:
    """The gateway refuses to drop the last elastic IP of a tenant with no NAT pool (422 via FM 502)."""
    return exc.status in (422, 502) and "last way to the internet" in exc.detail


def route_missing(exc: OnesError) -> bool:
    """True when FM has no such route at all (an older FM build), not a missing object.

    Spring answers an unknown route with {"status": 404, "error": "Not Found",
    "path": ...}: the client reads code "Not Found" and no message. FM's own
    404s carry an error code and a message.
    """
    return exc.status == 404 and exc.code == "Not Found" and not exc.message


def require_converged(data: Any, what: str) -> dict:
    """A gateway write is done only with converged true (HTTP 2xx alone is not)."""
    data = data if isinstance(data, dict) else {}
    if data.get("converged") is False:
        raise OnesError(0, "NOT_CONVERGED", f"the gateway has not applied the {what} yet "
                        f"(revision {data.get('revision')})", retryable=True)
    return data


def request_in_flight(exc: OnesError) -> bool:
    """FM refuses a second write to one gateway while one runs: 409, retry later."""
    return exc.status == 409 and "in flight" in exc.detail


def gateway_not_attached(exc: OnesError) -> bool:
    """FM has not put the tenant on the gateway yet (today: until its first server).

    FM answers 409 GATEWAY_CONFLICT "Tenant 't' is not attached on gateway
    ...", or the gateway's 404 "no tenant named" passes through.
    """
    return (exc.status == 409 and "not attached on gateway" in exc.detail) or gateway_unknown_tenant(exc)


def gateway_unknown_tenant(exc: OnesError) -> bool:
    """True when the gateway answered that it has no such tenant (nothing to disable).

    ONES reports it as 404 GATEWAY_NOT_FOUND with the gateway's detail
    "no tenant named '<tenant>'"; a missing gateway has the same code, so the
    detail decides.
    """
    return exc.status == 404 and "no tenant named" in exc.detail


def gateway_pool_conflict(exc: OnesError) -> str:
    """The tenant already holding a NAT address the gateway refused, or "".

    The gateway refuses an address another tenant uses (HTTP 422 "invalid
    intent", "<addr> already claimed by tenant '<other>'"), which ONES passes
    on as 502 GATEWAY_UPSTREAM_REJECTED (ONES 4.4).
    """
    if exc.status != 502 or "already claimed by tenant" not in exc.detail:
        return ""
    match = re.search(r"already claimed by tenant '([^']+)'", exc.detail)
    return match.group(1) if match else "another tenant"


def tenant_servers(tenant: dict) -> list[str]:
    """Server names of a tenant from allotedGpus (sic), a comma-separated list.

    An entry may carry a GPU suffix (``server:G0``); only the server name is kept.
    """
    raw = (tenant or {}).get("allotedGpus") or ""
    names = raw if isinstance(raw, list) else str(raw).split(",")
    out = []
    for item in names:
        name = str(item).strip().split(":")[0].strip()
        if name and name not in out:
            out.append(name)
    return out


def allocation_ip(alloc: dict | None) -> str:
    """The address of an IPAM allocation; ONES does not fix the field name."""
    alloc = alloc or {}
    for key in ("ipAddress", "ip", "address", "ip_address"):
        value = alloc.get(key)
        if isinstance(value, str) and value.strip():
            return value.split("/")[0].strip()
    return ""


def allocation_mac(alloc: dict | None) -> str:
    alloc = alloc or {}
    for key in ("macAddress", "mac", "mac_address"):
        value = alloc.get(key)
        if isinstance(value, str) and value.strip():
            return value.strip().lower()
    return ""
