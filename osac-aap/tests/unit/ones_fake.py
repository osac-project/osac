"""A small stateful ONES Fabric Manager double for the ONES role tests.

Models what the ONES GFX SDK documents (github.com/AvizNetworks/ones-gfx-sdk):

- POST /api/user/login -> {"data": {"token"}}; every other call needs the
  raw token in the ``authorization`` header ("Bearer ..." is refused).
- Gateway routes under /api/fm/: tenants list/get/create/patch/delete and
  operations. Writes with ``Prefer: respond-async`` answer 202 with an
  operationId that is RUNNING on the first poll and SUCCESS after.
  Without it they answer synchronously (create: data as a JSON string).
- A tenant's config_status is "3" (IN_PROGRESS) after a write and "1" (PASS)
  after ``config_reads`` reads.
- The FM direct route /fabrics/{f}/tenants/{t}/computes/{s}/ip-address.
  Under /api/fm/ the same path answers the UI's HTML with 200, as the real
  gateway does.
- Errors: {"status": "error", "message", "error": {"code"}}; 409
  TENANT_ALREADY_EXISTS, 409 GPUS_ALLOCATED, 404 TENANT_NOT_FOUND,
  404 SERVER_NOT_FOUND, 404 SERVER_NOT_ALLOCATED_TO_TENANT.

``responses`` maps "METHOD /path" to (status, body) overrides.
"""

from __future__ import annotations

import copy
import itertools
import json
import re
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import unquote, urlsplit

USER, PASSWORD = "osac", "fake-ones-password"


def err(status: int, code: str, message: str) -> tuple[int, dict]:
    return status, {"status": "error", "message": message, "error": {"code": code, "detail": message}}


class Handler(BaseHTTPRequestHandler):
    def _send(self, status: int, payload: object, content_type: str = "application/json") -> None:
        body = payload.encode() if isinstance(payload, str) else json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _body(self) -> dict:
        size = int(self.headers.get("Content-Length", "0") or 0)
        try:
            value = json.loads(self.rfile.read(size) or b"{}")
        except ValueError:
            return {}
        return value if isinstance(value, dict) else {}

    def do_GET(self) -> None:  # noqa: N802
        self._handle()

    def do_POST(self) -> None:  # noqa: N802
        self._handle()

    def do_PATCH(self) -> None:  # noqa: N802
        self._handle()

    def do_DELETE(self) -> None:  # noqa: N802
        self._handle()

    def _handle(self) -> None:
        path = unquote(urlsplit(self.path).path)
        body = self._body() if self.command in ("POST", "PATCH", "DELETE") else {}
        srv: Ones = self.server  # type: ignore[assignment]
        with srv.lock:
            srv.calls.append((self.command, path, body, dict(self.headers)))
            result = srv.route(self.command, path, body, self.headers)
        if isinstance(result, tuple) and len(result) == 3:
            return self._send(*result)
        return self._send(*result)

    def log_message(self, *args) -> None:
        pass


class Ones(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, fabric: str = "fab1") -> None:
        super().__init__(("127.0.0.1", 0), Handler)
        self.lock = threading.Lock()
        self.fabric = fabric
        self.calls: list = []
        self.tokens: set[str] = set()
        self._token_seq = itertools.count(1)
        self._id_seq = itertools.count(1)
        self._op_seq = itertools.count(1)
        self.tenants: dict[str, dict] = {}
        self.operations: dict[str, dict] = {}
        self.servers: set[str] = {"bm-host-1", "bm-host-2"}
        self.macs: dict[str, str] = {"bm-host-1": "aa:bb:cc:00:00:01", "bm-host-2": "aa:bb:cc:00:00:02"}
        self.config_reads = 1
        self.op_polls = 1
        self.ip_ready = True
        self.fail_operations = False
        self.responses: dict[str, tuple[int, object]] = {}
        self._thread = threading.Thread(target=self.serve_forever, daemon=True)

    # -------------------------------------------------------------- control
    def __enter__(self) -> "Ones":
        self._thread.start()
        return self

    def __exit__(self, *exc) -> None:
        self.shutdown()
        self.server_close()

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self.server_address[1]}"

    def writes(self) -> list[tuple[str, str]]:
        return [(m, p) for m, p, _, _ in self.calls if m in ("POST", "PATCH", "DELETE") and p != "/api/user/login"]

    def add_tenant(self, name: str, description: str = "", servers: list[str] | None = None) -> dict:
        tenant = self._new_tenant(name, description)
        tenant["allotedGpus"] = ",".join(servers or [])
        tenant["config_status"] = "1"
        self.tenants[name] = tenant
        return tenant

    def expire_tokens(self) -> None:
        self.tokens.clear()

    # --------------------------------------------------------------- model
    def _new_tenant(self, name: str, description: str, max_gpus: int = -1) -> dict:
        tid = next(self._id_seq)
        return {
            "id": tid, "name": name, "description": description, "fabricName": self.fabric,
            "maxGpusAllowed": max_gpus, "gpusAllocated": 0, "allotedGpus": "",
            "vniId": 4000 + tid, "vlanId": 100 + tid, "transitVlanId": 500 + tid, "vlanVniId": 8000 + tid,
            "nsVniId": 6000 + tid, "vlanSubnetCPU": f"10.2.{tid}.0/27", "vlanSubnetStorage": f"10.3.{tid}.0/27",
            "config_status": "3", "_reads_left": self.config_reads, "shared": False,
            "vnets": {"name": f"{name}-{self.fabric}-north-south", "tenant IP Pool": {"gateway": None, "subnet": None}},
        }

    def _public(self, tenant: dict) -> dict:
        return {k: v for k, v in copy.deepcopy(tenant).items() if not k.startswith("_")}

    def _read(self, tenant: dict) -> dict:
        if tenant["config_status"] == "3":
            if tenant["_reads_left"] <= 0:
                tenant["config_status"] = "1"
            tenant["_reads_left"] -= 1
        return self._public(tenant)

    def _touch(self, tenant: dict) -> None:
        tenant["config_status"] = "3"
        tenant["_reads_left"] = self.config_reads

    def _operation(self, kind: str, tenant: str, result: object, http_status: int) -> tuple[int, dict]:
        op_id = f"{kind.split('_')[0]}_{next(self._op_seq)}"
        self.operations[op_id] = {
            "id": op_id, "type": kind, "status": "FAILED" if self.fail_operations else "PENDING",
            "_polls_left": self.op_polls, "progress": 0, "fabricName": self.fabric, "tenantName": tenant,
            "result": json.dumps(result) if result is not None else None, "httpStatusCode": http_status,
            "errorMessage": "fabric rejected the change" if self.fail_operations else None,
        }
        return 202, {"status": "success", "message": f"{kind} accepted.", "data": {"operationId": op_id, "status": "PENDING"}}

    def route(self, method: str, path: str, body: dict, headers) -> tuple:
        override = self.responses.get(f"{method} {path}")
        if override:
            return override
        if path == "/api/user/login" and method == "POST":
            if body.get("username") == USER and body.get("password") == PASSWORD:
                token = f"tok-{next(self._token_seq)}"
                self.tokens.add(token)
                return 200, {"data": {"message": "Login Successful", "token": token, "isPwdResetNeeded": False}}
            return err(401, "INVALID_CREDENTIALS", "Invalid credentials")
        if headers.get("authorization") not in self.tokens:
            return err(401, "UNAUTHORIZED", "missing or expired token")

        asynchronous = (headers.get("Prefer") or "") == "respond-async"
        f = re.escape(self.fabric)
        if re.fullmatch(rf"/api/fm/fabrics/{f}/tenants/[^/]+/computes/[^/]+/ip-address", path):
            return 200, "<!doctype html><html><body>ONES UI</body></html>", "text/html"
        if m := re.fullmatch(rf"/fabrics/{f}/tenants/([^/]+)/computes/([^/]+)/ip-address", path):
            return self._ip_address(*m.groups())
        if m := re.fullmatch(r"/api/fm/operations/([^/]+)", path):
            op = self.operations.get(m.group(1))
            if not op:
                return err(404, "OPERATION_NOT_FOUND", "no such operation")
            if op["status"] == "PENDING":
                op["status"] = "RUNNING"
            elif op["status"] == "RUNNING":
                op["_polls_left"] -= 1
                if op["_polls_left"] <= 0:
                    op["status"], op["progress"] = "SUCCESS", 100
            return 200, {k: v for k, v in op.items() if not k.startswith("_")}
        if re.fullmatch(rf"/api/fm/fabrics/{f}/tenants", path):
            if method == "GET":
                return 200, {"tenants": [self._read(t) for t in self.tenants.values()]}
            if method == "POST":
                return self._create(body, asynchronous)
        if m := re.fullmatch(rf"/api/fm/fabrics/{f}/tenants/([^/]+)", path):
            name = m.group(1)
            tenant = self.tenants.get(name)
            if tenant is None:
                return err(404, "TENANT_NOT_FOUND", f"Tenant '{name}' does not exist in fabric '{self.fabric}'.")
            if method == "GET":
                return 200, {"tenant": self._read(tenant)}
            if method == "PATCH":
                return self._patch(tenant, body, asynchronous)
            if method == "DELETE":
                if tenant["allotedGpus"]:
                    return err(409, "GPUS_ALLOCATED", f"Tenant '{name}' still has servers allocated.")
                del self.tenants[name]
                if asynchronous:
                    return self._operation("TENANT_DELETE", name, None, 200)
                return 200, {"status": "success", "message": "Tenant deleted successfully."}
        if path.startswith("/api/fm/fabrics/") or path.startswith("/fabrics/"):
            return err(404, "FABRIC_NOT_FOUND", "unknown fabric or route")
        return err(404, "NOT_FOUND", "unknown route")

    def _create(self, body: dict, asynchronous: bool) -> tuple:
        name = body.get("tenantName")
        if not isinstance(name, str) or not re.fullmatch(r"[A-Za-z][A-Za-z0-9_-]{0,15}", name):
            return err(400, "INVALID_TENANT_NAME", "tenantName must start with a letter, at most 16 characters")
        if body.get("maxGpusAllowed") == 0:
            return err(400, "INVALID_MAX_GPUS", "maxGpusAllowed must be positive or -1")
        if name in self.tenants:
            return err(409, "TENANT_ALREADY_EXISTS", f"Tenant '{name}' already exists.")
        tenant = self._new_tenant(name, str(body.get("description") or ""), int(body.get("maxGpusAllowed") or -1))
        if not self.fail_operations:
            self.tenants[name] = tenant
        if asynchronous:
            return self._operation("TENANT_CREATE", name, {"tenant": self._public(tenant)}, 201)
        return 201, {"status": "success", "message": "Tenant created successfully.",
                     "data": json.dumps({"tenant": self._public(tenant)})}

    def _patch(self, tenant: dict, body: dict, asynchronous: bool) -> tuple:
        op = body.get("operation")
        servers = [s.get("serverName") for s in body.get("servers") or [] if isinstance(s, dict)]
        if op not in ("ADD", "DELETE") or not servers:
            return err(400, "INVALID_OPERATION", "operation must be ADD or DELETE with at least one server")
        current = [s for s in tenant["allotedGpus"].split(",") if s]
        for server in servers:
            if server not in self.servers:
                return err(404, "SERVER_NOT_FOUND", f"Server '{server}' is not in fabric '{self.fabric}'.")
            if op == "ADD":
                owner = next((t["name"] for t in self.tenants.values()
                              if t is not tenant and server in t["allotedGpus"].split(",")), None)
                if owner:
                    return err(409, "SERVER_ALREADY_ALLOCATED", f"Server '{server}' is allocated to '{owner}'.")
        if not self.fail_operations:
            if op == "ADD":
                current += [s for s in servers if s not in current]
            else:
                current = [s for s in current if s not in servers]
            tenant["allotedGpus"] = ",".join(current)
            self._touch(tenant)
        if asynchronous:
            return self._operation("GPU_ALLOCATE" if op == "ADD" else "GPU_DEALLOCATE", tenant["name"], None, 200)
        return 200, {"status": "success", "message": "GPU update processed successfully."}

    def _ip_address(self, tenant_name: str, server: str) -> tuple:
        tenant = self.tenants.get(tenant_name)
        if tenant is None:
            return err(404, "TENANT_NOT_FOUND", f"Tenant '{tenant_name}' does not exist.")
        if not self.ip_ready or server not in tenant["allotedGpus"].split(","):
            return err(404, "SERVER_NOT_ALLOCATED_TO_TENANT", f"Server '{server}' holds no address in '{tenant_name}'.")
        index = sorted(self.servers).index(server) + 10
        prefix = tenant["vlanSubnetCPU"].rsplit(".", 1)[0]
        return 200, {"fabricName": self.fabric, "tenantName": tenant_name, "serverName": server,
                     "ipAddress": f"{prefix}.{index}/27", "macAddress": self.macs.get(server, "").upper(),
                     "status": "ASSIGNED"}
