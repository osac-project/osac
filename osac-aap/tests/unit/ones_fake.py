"""A small stateful ONES Fabric Manager double for the ONES role tests.

Models what the ONES GFX SDK documents (github.com/AvizNetworks/ones-gfx-sdk):

- POST /api/user/login -> {"data": {"token"}}; every other call needs the
  raw token in the ``authorization`` header ("Bearer ..." is refused).
- Gateway routes under /api/fm/: tenants list/get/create/patch/delete and
  operations. Writes with ``Prefer: respond-async`` answer 202 with an
  operationId that is RUNNING on the first poll and SUCCESS after.
  Without it they answer synchronously (create: data as a JSON string).
- A tenant's config_status is "3" (IN_PROGRESS) after a write and, after
  ``config_reads`` reads, "1" (PASS) when it holds servers or "2"
  (NOT_STARTED) when it holds none. A new tenant starts at "2": live ONES
  4.4 pushes nothing to the switches for a tenant without servers.
- The FM direct route /fabrics/{f}/tenants/{t}/computes/{s}/ip-address.
  Under /api/fm/ the same path answers the UI's HTML with 200, as the real
  gateway does.
- Aviz Service Gateway, FM direct only (ONES 4.4): GET
  /fabrics/{f}/gateways/{g} and PUT .../gateways/{g}/tenants/{t}/internet-access
  (no GET of it). Under /api/fm/ these answer the UI's HTML. The gateway
  knows an ONES tenant once it holds servers and is at config_status "1",
  unless ``gateway_syncs`` is False; for a tenant it
  does not know it answers 404 GATEWAY_NOT_FOUND "no tenant named '<t>'".
  A pool address another tenant holds answers 502 GATEWAY_UPSTREAM_REJECTED
  "... already claimed by tenant '<other>'". ``gateway_reject`` makes it
  answer 502 GATEWAY_UPSTREAM_REJECTED, as the live gateway does for an
  invalid NAT intent.
- The FM routes of the Aviz Gateway API for OSAC, FM direct only: the tenant's internet access (GET/PUT/DELETE
  /fabrics/{f}/tenants/{t}/gateway/internet-access, snake_case, PUT merges)
  with per-address elastic IPs (POST .../elastic-ips, DELETE
  .../elastic-ips/{external}), and external address pools with reservations
  (/fabrics/{f}/external-ip-pools[/{pool}[/reservations[/{id}]]]). Writes
  answer {outcome, revision, converged}. ``new_fm`` False answers them with
  Spring's 404 (an FM build without them). ``gateway_attach_on_server``
  True models ONES capability O7: a tenant is on the gateway only while it
  holds a server (409 GATEWAY_CONFLICT). ``in_flight`` > 0 answers that many writes
  with 409 "request in flight"; ``unconverged`` > 0 answers that many writes
  with converged false. The gateway refuses a CIDR in a pool, an empty pool
  with no elastic IP, an address another tenant holds, and dropping the last
  elastic IP of a tenant with no pool, each as FM's 502 wrapping its 422.
- Errors: {"status": "error", "message", "error": {"code"}}; 409
  TENANT_ALREADY_EXISTS, 409 GPUS_ALLOCATED, 404 TENANT_NOT_FOUND,
  404 SERVER_NOT_FOUND, 404 SERVER_NOT_ALLOCATED_TO_TENANT.

``responses`` maps "METHOD /path" to (status, body) overrides.
"""

from __future__ import annotations

import copy
import ipaddress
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

    def do_PUT(self) -> None:  # noqa: N802
        self._handle()

    def _handle(self) -> None:
        path = unquote(urlsplit(self.path).path)
        body = self._body() if self.command in ("POST", "PATCH", "PUT", "DELETE") else {}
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
        # False: IPAM is off on the fabric, so tenants have no pool (live g2).
        self.ipam = True
        self.responses: dict[str, tuple[int, object]] = {}
        self.gateways: dict[str, dict] = {"gw1": {"id": 6, "fabricName": fabric, "name": "gw1", "mode": "EVPN",
                                              "enabled": True, "lastStatus": "APPLIED",
                                              "lastAppliedRevision": "3", "lastRevision": "3"}}
        self.internet: dict[tuple[str, str], dict] = {}
        self.gateway_syncs = True
        self.gateway_reject = False
        # FM routes of the gateway API reference (tenant internet access, pools).
        self.new_fm = True
        self.gateway_attach_on_server = False
        self.access: dict[str, dict] = {}
        self.pools: dict[str, dict] = {}
        self.in_flight = 0
        self.unconverged = 0
        self._revision = itertools.count(10)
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
        return [(m, p) for m, p, _, _ in self.calls
                if m in ("POST", "PATCH", "PUT", "DELETE") and p != "/api/user/login"]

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
            "config_status": "2", "_reads_left": self.config_reads, "shared": False,
            "vnets": {"name": f"{name}-{self.fabric}-north-south", "tenant IP Pool": {"gateway": None, "subnet": None}},
        }

    def _public(self, tenant: dict) -> dict:
        return {k: v for k, v in copy.deepcopy(tenant).items() if not k.startswith("_")}

    def _read(self, tenant: dict) -> dict:
        if tenant["config_status"] == "3":
            if tenant["_reads_left"] <= 0:
                tenant["config_status"] = "1" if tenant["allotedGpus"] else "2"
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
        if re.fullmatch(rf"/api/fm/fabrics/{f}/gateways(/.*)?", path):
            return 200, "<!doctype html><html><body>ONES UI</body></html>", "text/html"
        if m := re.fullmatch(rf"/fabrics/{f}/gateways/([^/]+)", path):
            gw = self.gateways.get(m.group(1))
            if gw is None:
                return err(404, "GATEWAY_NOT_FOUND", f"Gateway '{m.group(1)}' not found in fabric '{self.fabric}'.")
            return 200, {"status": "success", "message": "Gateway retrieved.", "data": copy.deepcopy(gw)}
        if m := re.fullmatch(rf"/fabrics/{f}/gateways/([^/]+)/tenants/([^/]+)/internet-access", path):
            if method != "PUT":
                return 405, {"status": 405, "error": "Method Not Allowed", "path": path}
            return self._internet_access(m.group(1), m.group(2), body)
        if re.fullmatch(rf"/api/fm/fabrics/{f}/(tenants/[^/]+/gateway|external-ip-pools)(/.*)?", path):
            return 200, "<!doctype html><html><body>ONES UI</body></html>", "text/html"
        if m := re.fullmatch(rf"/fabrics/{f}/tenants/([^/]+)/gateway/internet-access(?:/elastic-ips(?:/([^/]+))?)?",
                             path):
            if not self.new_fm:
                return self._spring_404(path)
            return self._tenant_internet(method, m.group(1), path.split("/internet-access", 1)[1], m.group(2), body)
        if m := re.fullmatch(rf"/fabrics/{f}/external-ip-pools(?:/([^/]+)(?:/reservations(?:/([^/]+))?)?)?", path):
            if not self.new_fm:
                return self._spring_404(path)
            return self._pools(method, m.group(1), "/reservations" in path, m.group(2), body)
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
        if len(str(body.get("description") or "")) > 60:
            return err(400, "VALIDATION_ERROR", "description: Tenant description must not exceed 60 characters.")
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

    def _internet_access(self, gw_name: str, tenant: str, body: dict) -> tuple:
        if gw_name not in self.gateways:
            return err(404, "GATEWAY_NOT_FOUND", f"Gateway '{gw_name}' not found in fabric '{self.fabric}'.")
        prefix = f"Gateway {gw_name} could not set internet access for tenant {tenant}: "
        if self.gateway_reject:
            return err(502, "GATEWAY_UPSTREAM_REJECTED", prefix + f"{gw_name} PUT /api/v1/system/nat44 -> HTTP 422: "
                       "the gateway rejected the request. {\"title\":\"invalid intent\"}")
        known = self.tenants.get(tenant)
        if not self.gateway_syncs or not known or not known["allotedGpus"] or known["config_status"] != "1":
            return err(404, "GATEWAY_NOT_FOUND", prefix + f"{gw_name} PUT /api/v1/tenants/{tenant}/internet-access -> "
                       f"HTTP 404: the gateway has no such object. {{\"detail\":\"no tenant named '{tenant}'\"}}")
        if not isinstance(body.get("enabled"), bool):
            return err(400, "VALIDATION_ERROR", "enabled must be a boolean")
        if body["enabled"]:
            pool = body.get("pool")
            if not isinstance(pool, list) or not pool:
                return err(400, "VALIDATION_ERROR", "pool must hold at least one address")
            for (g, other), held in self.internet.items():
                taken = set(pool) & set(held["pool"])
                if g == gw_name and other != tenant and taken:
                    return err(502, "GATEWAY_UPSTREAM_REJECTED", prefix + f"{gw_name} PUT /api/v1/tenants/{tenant}/"
                               "internet-access -> HTTP 422: the gateway rejected the request. "
                               f"{{\"title\":\"invalid intent\",\"detail\":\"tenant '{tenant}' pool: "
                               f"{min(taken)} already claimed by tenant '{other}'\",\"errors\":[]}}")
            self.internet[(gw_name, tenant)] = copy.deepcopy(body)
        else:
            self.internet.pop((gw_name, tenant), None)
        return 200, {"status": "success", "message": "Internet access updated.", "data": {}}

    # ------------------------------------------- gateway API reference routes
    @staticmethod
    def _spring_404(path: str) -> tuple:
        return 404, {"timestamp": "2026-12-08T00:00:00.000+00:00", "status": 404, "error": "Not Found", "path": path}

    def _applied(self, status: int = 200, outcome: str = "APPLIED") -> tuple:
        converged = True
        if self.unconverged > 0:
            self.unconverged -= 1
            converged = False
        return status, {"status": "success", "message": "Gateway updated.",
                        "data": {"outcome": outcome, "revision": next(self._revision), "converged": converged,
                                 "detail": ""}}

    def _rejected(self, tenant: str, detail: str) -> tuple:
        return err(502, "GATEWAY_UPSTREAM_REJECTED",
                   f"gw1 PUT /api/v1/tenants/{tenant}/internet-access -> HTTP 422: the gateway rejected the request. "
                   f"{{\"title\":\"invalid intent\",\"detail\":\"{detail}\",\"errors\":[]}}")

    def _held_by_other(self, tenant: str, addresses: set) -> tuple[str, str]:
        for other, doc in self.access.items():
            if other == tenant:
                continue
            held = set(doc.get("pool") or []) | {e["external"] for e in doc.get("elastic_ips") or []}
            if addresses & held:
                return other, min(addresses & held)
        for (gw, other), doc in self.internet.items():
            if other != tenant and addresses & set(doc.get("pool") or []):
                return other, min(addresses & set(doc["pool"]))
        return "", ""

    def _tenant_internet(self, method: str, tenant: str, rest: str, external: str | None, body: dict) -> tuple:
        known = self.tenants.get(tenant)
        if known is None:
            return err(404, "TENANT_NOT_FOUND", f"Tenant '{tenant}' does not exist.")
        if self.gateway_attach_on_server and (not known["allotedGpus"] or known["config_status"] != "1"):
            return err(409, "GATEWAY_CONFLICT", f"Tenant '{tenant}' is not attached on gateway gw1. It is attached "
                       "when its first GPU server is allocated.")
        if method != "GET" and self.in_flight > 0:
            self.in_flight -= 1
            return err(409, "GATEWAY_CONFLICT", "Gateway gw1 already has a request in flight")
        doc = self.access.get(tenant)
        if rest == "":
            if method == "GET":
                if doc is None:
                    return err(404, "INTERNET_ACCESS_NOT_FOUND", f"tenant '{tenant}' has no internet_access")
                return 200, {"status": "success", "message": "ok", "data": copy.deepcopy(doc)}
            if method == "DELETE":
                if doc is None:
                    return self._applied(outcome="ALREADY_ABSENT")
                del self.access[tenant]
                return self._applied()
            if method == "PUT":
                new = copy.deepcopy(doc) if doc else {"enabled": True, "pool": [], "session_limit": 0,
                                                      "announce_pool": True, "elastic_ips": []}
                for key in ("enabled", "pool", "session_limit", "announce_pool", "elastic_ips"):
                    if key in body:
                        new[key] = copy.deepcopy(body[key])
                if any("/" in str(e) for e in new["pool"]):
                    return self._rejected(tenant, "Unexpected '/' in pool")
                if not new["pool"] and not new["elastic_ips"]:
                    return self._rejected(tenant, "pool may be empty only while the tenant has an elastic IP")
                wanted = set(new["pool"]) | {e["external"] for e in new["elastic_ips"]}
                other, addr = self._held_by_other(tenant, wanted)
                if other:
                    return self._rejected(tenant, f"tenant '{tenant}' pool: {addr} already claimed by tenant '{other}'")
                for e in new["elastic_ips"]:
                    e["inbound_only"] = e.get("inbound_only") is True
                self.access[tenant] = new
                return self._applied()
            return 405, {"status": 405, "error": "Method Not Allowed"}
        # .../elastic-ips[/{external}]
        if doc is None:
            return err(404, "INTERNET_ACCESS_NOT_FOUND", f"tenant '{tenant}' has no internet_access")
        if method == "POST" and external is None:
            ext = body.get("external")
            if any(e["external"] == ext for e in doc["elastic_ips"]):
                return err(409, "GATEWAY_CONFLICT", f"elastic IP {ext} already exists")
            other, addr = self._held_by_other(tenant, {ext})
            if other:
                return self._rejected(tenant, f"elastic IP {addr} already claimed by tenant '{other}'")
            doc["elastic_ips"].append({"external": ext, "local": body.get("local"),
                                       "inbound_only": body.get("inbound_only") is True})
            return self._applied(201)
        if method == "DELETE" and external is not None:
            if not any(e["external"] == external for e in doc["elastic_ips"]):
                return err(404, "ELASTIC_IP_NOT_FOUND", f"no elastic IP {external}")
            if not doc["pool"] and len(doc["elastic_ips"]) == 1:
                return self._rejected(tenant, f"elastic IP {external} is tenant '{tenant}''s last way to the internet")
            doc["elastic_ips"] = [e for e in doc["elastic_ips"] if e["external"] != external]
            return self._applied()
        return 405, {"status": 405, "error": "Method Not Allowed"}

    def _pools(self, method: str, name: str | None, reservations: bool, rid: str | None, body: dict) -> tuple:
        if name is None:
            if method != "POST":
                return 405, {"status": 405, "error": "Method Not Allowed"}
            if body.get("name") in self.pools:
                return err(409, "POOL_EXISTS", f"Pool '{body.get('name')}' already exists.")
            self.pools[body["name"]] = {"name": body["name"], "cidrs": list(body.get("cidrs") or []),
                                        "reservations": {}}
            return 201, {"status": "success", "message": "Pool created.", "data": self._pool_view(body["name"])}
        pool = self.pools.get(name)
        if pool is None:
            return err(404, "POOL_NOT_FOUND", f"Pool '{name}' does not exist.")
        if not reservations:
            if method == "GET":
                return 200, {"status": "success", "message": "ok", "data": self._pool_view(name)}
            if method == "DELETE":
                if pool["reservations"]:
                    return err(409, "POOL_IN_USE", f"Pool '{name}' has reserved addresses.")
                del self.pools[name]
                return 200, {"status": "success", "message": "Pool deleted."}
            return 405, {"status": 405, "error": "Method Not Allowed"}
        if method == "POST" and rid is None:
            key = str(body.get("id") or "")
            if key not in pool["reservations"]:
                taken = set(pool["reservations"].values())
                free = None
                for cidr in pool["cidrs"]:
                    net = ipaddress.IPv4Network(cidr)
                    hosts = list(net) if net.prefixlen >= 31 else list(net.hosts())
                    free = next((str(a) for a in hosts if str(a) not in taken), None)
                    if free:
                        break
                if free is None:
                    return err(409, "POOL_EXHAUSTED", f"Pool '{name}' has no free address.")
                pool["reservations"][key] = free
            return 201, {"status": "success", "message": "Reserved.",
                         "data": {"id": key, "address": pool["reservations"][key]}}
        if method == "DELETE" and rid is not None:
            if rid not in pool["reservations"]:
                return err(404, "RESERVATION_NOT_FOUND", f"No reservation '{rid}'.")
            del pool["reservations"][rid]
            return 200, {"status": "success", "message": "Released."}
        return 405, {"status": 405, "error": "Method Not Allowed"}

    def _pool_view(self, name: str) -> dict:
        pool = self.pools[name]
        return {"name": name, "cidrs": list(pool["cidrs"]), "reserved": len(pool["reservations"])}

    def _ip_address(self, tenant_name: str, server: str) -> tuple:
        tenant = self.tenants.get(tenant_name)
        if tenant is None:
            return err(404, "TENANT_NOT_FOUND", f"Tenant '{tenant_name}' does not exist.")
        if not self.ipam:
            return err(404, "IPAM_NOT_CONFIGURED", "No IPAM pool exists for the tenant.")
        if not self.ip_ready or server not in tenant["allotedGpus"].split(","):
            return err(404, "SERVER_NOT_ALLOCATED_TO_TENANT", f"Server '{server}' holds no address in '{tenant_name}'.")
        index = sorted(self.servers).index(server) + 10
        prefix = tenant["vlanSubnetCPU"].rsplit(".", 1)[0]
        return 200, {"fabricName": self.fabric, "tenantName": tenant_name, "serverName": server,
                     "ipAddress": f"{prefix}.{index}/27", "macAddress": self.macs.get(server, "").upper(),
                     "status": "ASSIGNED"}
