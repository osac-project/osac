"""Mock Pure Storage FlashBlade API server for integration tests.

Simulates FlashBlade REST API v2.26 endpoints for realms, file-systems,
servers, nfs-export-policies, and other resources.

Usage:
    python3 mock_flashblade_server.py --port 18444 --tls --cert certs/mock.pem --key certs/mock.key
"""

import argparse
import copy
import hmac
import json
import secrets
import ssl
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from socketserver import ThreadingMixIn
from urllib.parse import parse_qs, urlparse, unquote

CALL_LOG = []
_INJECTED_FAILURES = []

_NEXT_ID = {r: 1 for r in (
    "realms", "file-systems", "servers", "nfs-export-policies",
    "network-interfaces", "dns", "resource-accesses", "subnets",
    "certificates", "management-access-policies", "admins", "tls-policies",
    "hardware", "link-aggregation-groups"
)}
_STORE = {r: {} for r in _NEXT_ID}
_LOCK = threading.Lock()

# Maps realm name to its API token for per-realm authorization.
# Populated when API tokens are issued for realm admins.
_REALM_TOKENS = {}

# Maps a login-issued session token to the Realm of the credential that opened
# it. Sessions are bound so one Realm's session cannot read another Realm's
# filesystems, unlike the former shared constant.
_SESSIONS = {}

# Maps file-system name to its parent realm name for token authorization.
_FILESYSTEM_REALMS = {}

CANNED_DEFAULTS = {
    "realms": {"name": "", "destroyed": False, "created": 0},
    "file-systems": {"name": "", "provisioned": 0, "destroyed": False},
    "servers": {"name": "", "enabled": True},
    "nfs-export-policies": {"name": "", "enabled": True},
    "network-interfaces": {"name": "", "address": ""},
    "dns": {"name": "", "domain": ""},
    "resource-accesses": {"resource": {}, "scope": {}},
    "subnets": {"name": "", "prefix": "", "vlan": 0, "gateway": "", "mtu": 1500, "lag": ""},
    "certificates": {"name": "", "certificate": "", "status": "valid"},
    "management-access-policies": {"name": "", "rules": []},
    "admins": {"name": "", "admin_type": "service-account"},
    "tls-policies": {"name": "", "enabled": True},
    "hardware": {"name": "", "model": "FA-m", "status": "healthy"},
    "link-aggregation-groups": {"name": "", "ports": []},
}

# Objects the array always has. The purefb_* modules read the LAG named by
# pure_realm_subnet_lag before creating a subnet and fail when it is absent.
_DEFAULT_OBJECTS = {
    "link-aggregation-groups": ["lag-01"],
}

_LIST_FILTER_FIELDS = {
    "realms": ["name", "names"],
    "file-systems": ["name", "names"],
    "servers": ["name", "names"],
    "nfs-export-policies": ["name", "names"],
}


def _seed_defaults():
    """Install the objects a bare array always has on top of _STORE."""
    for resource, names in _DEFAULT_OBJECTS.items():
        for name in names:
            if name in _STORE[resource]:
                continue
            item = copy.deepcopy(CANNED_DEFAULTS[resource])
            item["id"] = str(_NEXT_ID[resource])
            _NEXT_ID[resource] += 1
            item["name"] = name
            _STORE[resource][name] = item


_seed_defaults()


def _get_filesystem_realm(fs_name):
    """Look up the parent realm of a file system."""
    return _FILESYSTEM_REALMS.get(fs_name)


def _realm_from_management_policy(admin):
    """Resolve a service account's Realm from its management access policy.

    The policy's rule scope is authoritative: the role may use a custom policy
    name, so the Realm cannot be inferred from a name suffix. The suffix
    fallback only serves older fixtures that reference a policy they never
    created.
    """
    for policy_ref in admin.get("management_access_policies") or []:
        policy_name = policy_ref.get("name", "")
        policy = _STORE.get("management-access-policies", {}).get(policy_name)
        if policy:
            for rule in policy.get("rules") or []:
                scope = rule.get("scope") or {}
                if scope.get("resource_type") == "realms" and scope.get("name"):
                    return scope["name"]
        if policy_name.endswith("-mgmt-access"):
            return policy_name[: -len("-mgmt-access")]
    return ""


def _authorize_realm_access(auth_token, realm_name):
    """Check if the given credential is authorized for the given realm.

    Accepts either the Realm's API token or a login session bound to that
    Realm. Returns True if authorized, False otherwise.
    """
    if not realm_name:
        # No realm constraint means allow access (backward compat for tests)
        return True
    token = auth_token or ""
    expected_token = _REALM_TOKENS.get(realm_name)
    if expected_token and hmac.compare_digest(token, expected_token):
        return True
    if token in _SESSIONS:
        # Sessions carry exactly the Realm of the credential used to log in.
        return _SESSIONS[token] == realm_name
    if not expected_token:
        # Realm has no token yet (e.g., during setup) - allow
        return True
    return False


class ThreadedHTTPServer(ThreadingMixIn, HTTPServer):
    """Multi-threaded HTTP server."""
    daemon_threads = True


class MockFlashBladeHandler(BaseHTTPRequestHandler):
    """HTTP request handler for mock FlashBlade API."""

    protocol_version = "HTTP/1.1"

    def _set_headers(self, status=200, content_type="application/json"):
        """Set response headers."""
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Connection", "close")
        self.end_headers()

    def _send_json(self, data, status=200):
        """Send JSON response."""
        body = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(body)

    def _log_call(self):
        """Log the API call for verification, redacting credentials."""
        headers = {
            key: ("<redacted>" if key.lower() in
                  ("x-auth-token", "api-token", "authorization") else value)
            for key, value in self.headers.items()
        }
        with _LOCK:
            CALL_LOG.append({
                "method": self.command,
                "path": self.path,
                "headers": headers,
            })

    def _check_injected_failure(self, resource, method):
        """Check if a failure should be injected for this call."""
        with _LOCK:
            for idx, failure in enumerate(_INJECTED_FAILURES):
                if (failure.get("resource") == resource and
                    failure.get("method") == method):
                    _INJECTED_FAILURES.pop(idx)
                    return failure
        return None

    def _get_resource_type(self, path):
        """Extract a known resource type from the API path, else None."""
        # /api/2.26/file-systems -> file-systems
        parts = path.split("/")
        if len(parts) >= 4 and parts[1] == "api":
            resource = parts[3].split("?")[0]
            if resource in _STORE:
                return resource
        return None

    def _parse_query_params(self):
        """Parse query parameters from path."""
        parsed = urlparse(self.path)
        return parse_qs(parsed.query)

    def _login_realm(self):
        """Resolve the Realm a login belongs to.

        The role authenticates with an API token in the api-token header;
        pypureclient-style clients send a username and password instead. A
        login without a recognized credential is unscoped and cannot act on a
        Realm that has its own token.
        """
        presented = self.headers.get("api-token") or self.headers.get("x-auth-token") or ""
        body = {}
        content_length = int(self.headers.get("Content-Length") or 0)
        if content_length > 0:
            raw = self.rfile.read(content_length)
            try:
                parsed = json.loads(raw)
            except (TypeError, ValueError):
                parsed = {}
            if isinstance(parsed, dict):
                body = parsed
        username = str(body.get("username") or "")
        with _LOCK:
            for realm, token in _REALM_TOKENS.items():
                if presented and hmac.compare_digest(presented, token):
                    return realm
            admin = _STORE["admins"].get(username) if username else None
            if admin is not None:
                return _realm_from_management_policy(admin)
        return ""

    def do_POST(self):
        """Handle POST requests."""
        self._log_call()
        path_only = self.path.split("?", 1)[0]

        if self.path == "/_inject_failure":
            # Test control endpoint
            content_length = int(self.headers.get("Content-Length", 0))
            body = json.loads(self.rfile.read(content_length)) if content_length > 0 else {}
            with _LOCK:
                _INJECTED_FAILURES.append(body)
            self._send_json({"status": "injected"})
            return

        if self.path == "/_seed":
            # Test control endpoint - pre-populate resources
            content_length = int(self.headers.get("Content-Length", 0))
            body = json.loads(self.rfile.read(content_length)) if content_length > 0 else {}
            resource = body.get("resource")
            name = body.get("name")

            with _LOCK:
                if resource in _STORE:
                    item_id = str(_NEXT_ID[resource])
                    _NEXT_ID[resource] += 1
                    item = copy.deepcopy(CANNED_DEFAULTS.get(resource, {}))
                    item["id"] = item_id
                    item["name"] = name
                    _STORE[resource][name] = item

            self._send_json({"status": "seeded", "resource": resource, "name": name})
            return

        # Login endpoint. pypureclient logs in under the negotiated version
        # prefix (/api/2.26/login), while the role's raw calls use /api/login.
        if path_only == "/api/login" or path_only.endswith("/login"):
            # Issue a session token bound to the Realm of the presented
            # credential. Per-run and per-Realm, so no shared constant can
            # authorize across Realms.
            realm_name = self._login_realm()
            session_token = secrets.token_urlsafe(24)
            with _LOCK:
                _SESSIONS[session_token] = realm_name
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("x-auth-token", session_token)
            self.send_header("Connection", "close")
            self.end_headers()
            return

        # API resource creation
        resource = self._get_resource_type(self.path)
        if not resource:
            self._send_json({"errors": [{"message": "Unknown endpoint"}]}, status=404)
            return

        # Check for injected failure
        failure = self._check_injected_failure(resource, "POST")
        if failure:
            self._send_json(
                failure.get("body", {"errors": [{"message": "Injected failure"}]}),
                status=failure.get("status", 400)
            )
            return

        # Parse request body
        content_length = int(self.headers.get("Content-Length", 0))
        body = json.loads(self.rfile.read(content_length)) if content_length > 0 else {}

        # API tokens are issued once per admin; the role reads
        # items[0].api_token.token and tolerates a 400 on a re-run.
        if path_only.endswith("/admins/api-tokens"):
            admin_name = (self._parse_query_params().get("admin_names") or [""])[0]
            with _LOCK:
                admin = _STORE["admins"].get(admin_name)
                if admin is None:
                    self._send_json(
                        {"errors": [{"message": f"admins '{admin_name}' not found"}]},
                        status=400
                    )
                    return
                if admin.get("api_token_issued"):
                    self._send_json(
                        {"errors": [{"message": "API token already exists"}]},
                        status=400
                    )
                    return
                admin["api_token_issued"] = True

                # Map realm to token for authorization. The policy scope is
                # authoritative: the role may use a custom admin name, so a name
                # suffix must not override the Realm the policy grants.
                realm_name = _realm_from_management_policy(admin)
                if not realm_name and admin_name.startswith("realm_") and admin_name.endswith("_admin"):
                    # Legacy mock-only naming kept for older fixtures.
                    realm_name = admin_name[6:-6]
                elif not realm_name and admin_name.endswith("-osac-admin"):
                    realm_name = admin_name[: -len("-osac-admin")]
                if realm_name:
                    # Generated per run so the fixture holds no token literal.
                    token = secrets.token_urlsafe(24)
                    _REALM_TOKENS[realm_name] = token
                else:
                    token = secrets.token_urlsafe(24)
            self._send_json(
                {"items": [{"api_token": {"token": token}}]},
                status=200
            )
            return

        # Binding members to a TLS policy carries both names in the query.
        if path_only.endswith("/tls-policies/network-interfaces"):
            self._send_json({"items": []}, status=200)
            return

        # Batch endpoints such as /resource-accesses/batch take an array body
        # and answer with one {"items": [...]} document.
        if isinstance(body, list):
            self._create_batch(resource, body)
            return

        # Extract name from query params or body
        query_params = self._parse_query_params()
        name = query_params.get("names", [None])[0] or body.get("name", f"test-{resource}-1")

        # Check if already exists (idempotency)
        with _LOCK:
            if name in _STORE[resource]:
                self._send_json(
                    {"errors": [{"message": f"{resource} '{name}' already exists"}]},
                    status=400
                )
                return

            # Create new resource
            item_id = str(_NEXT_ID[resource])
            _NEXT_ID[resource] += 1

            item = copy.deepcopy(CANNED_DEFAULTS.get(resource, {}))
            item.update(body)
            item["id"] = item_id
            item["name"] = name

            _STORE[resource][name] = item

            # Track filesystem -> realm mapping for token authorization.
            # The AAP role creates file-systems with realm=<realm_name> in the body.
            if resource == "file-systems" and "realm" in body:
                realm_ref = body["realm"]
                # realm_ref is typically {"name": "realm-name"}
                realm_name = realm_ref.get("name") if isinstance(realm_ref, dict) else realm_ref
                if realm_name:
                    _FILESYSTEM_REALMS[name] = realm_name

        self._send_json({"items": [item]}, status=200)

    def _create_batch(self, resource, entries):
        """Create every entry of a batch request or fail the whole batch."""
        items = []
        staged = set()
        with _LOCK:
            for entry in entries:
                if not isinstance(entry, dict):
                    self._send_json(
                        {"errors": [{"message": "batch entries must be objects"}]},
                        status=400
                    )
                    return
                name = self._batch_item_name(resource, entry)
                if name in _STORE[resource] or name in staged:
                    self._send_json(
                        {"errors": [{"message": f"{resource} {name} already exists"}]},
                        status=400
                    )
                    return
                staged.add(name)
                item_id = str(_NEXT_ID[resource])
                _NEXT_ID[resource] += 1
                item = copy.deepcopy(CANNED_DEFAULTS.get(resource, {}))
                item.update(entry)
                item["id"] = item_id
                item["name"] = name
                items.append(item)
            for item in items:
                _STORE[resource][item["name"]] = item
        self._send_json({"items": items}, status=200)

    @staticmethod
    def _batch_item_name(resource, entry):
        """Name a batch entry by the access it grants, or by its name field."""
        scope = entry.get("scope") or {}
        target = entry.get("resource") or {}
        if scope.get("name") and target.get("name"):
            scope_type = scope.get("resource_type", "scope")
            target_type = target.get("resource_type", resource)
            return f"{target_type} '{target['name']}' for {scope_type} '{scope['name']}'"
        return entry.get("name", f"test-{resource}-{_NEXT_ID[resource]}")

    def do_GET(self):
        """Handle GET requests."""
        self._log_call()

        # Test control endpoints
        if self.path == "/_reset":
            with _LOCK:
                CALL_LOG.clear()
                _INJECTED_FAILURES.clear()
                for resource in _STORE:
                    _STORE[resource].clear()
                for resource in _NEXT_ID:
                    _NEXT_ID[resource] = 1
                _REALM_TOKENS.clear()
                _SESSIONS.clear()
                _FILESYSTEM_REALMS.clear()
                _seed_defaults()
            self._send_json({"status": "reset"})
            return

        if self.path == "/_calls":
            with _LOCK:
                calls = copy.deepcopy(CALL_LOG)
            self._send_json(calls)
            return

        # pypureclient negotiates the REST version before any versioned call.
        if self.path.split("?", 1)[0].rstrip("/").endswith("/api_version"):
            self._send_json({"versions": ["2.26"]})
            return

        # API resource listing
        resource = self._get_resource_type(self.path)
        if not resource:
            self._send_json({"errors": [{"message": "Unknown endpoint"}]}, status=404)
            return

        query_params = self._parse_query_params()
        auth_token = self.headers.get("x-auth-token", "")
        unexpected = []
        denied = None

        # Take the record snapshot, the existence check and the realm lookup in
        # the same critical section so a concurrent reset cannot split them.
        with _LOCK:
            items = list(_STORE[resource].values())
            if "names" in query_params:
                filter_names = [unquote(n) for n in query_params["names"][0].split(",")]
                unexpected = [
                    name for name in filter_names
                    if name not in {item["name"] for item in items}
                ]
                if not unexpected:
                    items = [item for item in items if item["name"] in filter_names]
                    # For file-systems with specific names requested, enforce
                    # realm authorization. List-all is allowed for discovery.
                    if resource == "file-systems":
                        for fs_name in filter_names:
                            realm_name = _FILESYSTEM_REALMS.get(fs_name)
                            if realm_name and not _authorize_realm_access(auth_token, realm_name):
                                denied = (fs_name, realm_name)
                                break

        if denied:
            self._send_json(
                {"errors": [{"message": f"Access denied to file-system '{denied[0]}' in realm '{denied[1]}'"}]},
                status=403
            )
            return
        # The real API answers a filtered GET for a name it does not hold with
        # 400, not an empty 200 -- the purefb_* modules check the status code to
        # decide whether a resource exists.
        if unexpected:
            self._send_json(
                {"errors": [{"message": f"{resource} {unexpected[0]!r} does not exist."}]},
                status=400
            )
            return

        self._send_json({
            "items": items,
            "total_item_count": len(items),
            "continuation_token": None
        })

    def do_PATCH(self):
        """Handle PATCH requests (updates/deletes)."""
        self._log_call()

        resource = self._get_resource_type(self.path)
        if not resource:
            self._send_json({"errors": [{"message": "Unknown endpoint"}]}, status=404)
            return

        # Parse request body
        content_length = int(self.headers.get("Content-Length", 0))
        body = json.loads(self.rfile.read(content_length)) if content_length > 0 else {}

        # Extract name from query params
        query_params = self._parse_query_params()
        names = query_params.get("names", [None])

        if not names[0]:
            self._send_json({"errors": [{"message": "names parameter required"}]}, status=400)
            return

        name = unquote(names[0])
        auth_token = self.headers.get("x-auth-token", "")
        error = None
        updated = None

        with _LOCK:
            if name not in _STORE[resource]:
                error = (404, f"{resource} '{name}' not found")
            else:
                item = _STORE[resource][name]
                if resource == "file-systems":
                    realm_name = _FILESYSTEM_REALMS.get(name)
                    if realm_name and not _authorize_realm_access(auth_token, realm_name):
                        error = (
                            403,
                            f"Access denied to file-system '{name}' in realm '{realm_name}'"
                        )
                if error is None:
                    item.update(body)
                    if body.get("destroyed") is True:
                        item["destroyed"] = True
                    updated = copy.deepcopy(item)

        if error:
            self._send_json({"errors": [{"message": error[1]}]}, status=error[0])
            return
        self._send_json({"items": [updated]})

    def do_DELETE(self):
        """Handle DELETE requests."""
        self._log_call()

        resource = self._get_resource_type(self.path)
        query_params = self._parse_query_params()

        if not resource:
            self._send_json({"errors": [{"message": "Unknown endpoint"}]}, status=404)
            return

        if "ids" in query_params:
            # Delete by ID (resource-accesses). File systems are also guarded
            # here so the ID selector cannot bypass realm authorization.
            item_id = query_params["ids"][0]
            auth_token = self.headers.get("x-auth-token", "")
            denied = None
            with _LOCK:
                for name, item in list(_STORE[resource].items()):
                    if item.get("id") == item_id:
                        if resource == "file-systems":
                            realm_name = _FILESYSTEM_REALMS.get(name)
                            if realm_name and not _authorize_realm_access(
                                auth_token, realm_name
                            ):
                                denied = (name, realm_name)
                                break
                        del _STORE[resource][name]
                        if resource == "file-systems":
                            _FILESYSTEM_REALMS.pop(name, None)
                        break
            if denied:
                self._send_json(
                    {"errors": [{"message": f"Access denied to file-system '{denied[0]}' in realm '{denied[1]}'"}]},
                    status=403
                )
                return
            self._send_json({"items": []})
        elif "names" in query_params:
            # Delete by name (file-systems, realms, servers, policies, etc.)
            names = list(dict.fromkeys(
                unquote(n) for n in query_params["names"][0].split(",")
            ))
            auth_token = self.headers.get("x-auth-token", "")
            denied = None
            missing = []

            with _LOCK:
                # Check all names exist and are owned by the caller before
                # deleting any, so a multi-name request stays all-or-none.
                missing = [n for n in names if n not in _STORE[resource]]
                if not missing and resource == "file-systems":
                    for name in names:
                        realm_name = _FILESYSTEM_REALMS.get(name)
                        if realm_name and not _authorize_realm_access(auth_token, realm_name):
                            denied = (name, realm_name)
                            break

                if not missing and not denied:
                    for name in names:
                        del _STORE[resource][name]
                        if resource == "file-systems":
                            _FILESYSTEM_REALMS.pop(name, None)

            if denied:
                self._send_json(
                    {"errors": [{"message": f"Access denied to file-system '{denied[0]}' in realm '{denied[1]}'"}]},
                    status=403
                )
                return
            if missing:
                self._send_json(
                    {"errors": [{"message": f"{resource} '{missing[0]}' not found"}]},
                    status=404
                )
                return

            self._send_json({"items": []})
        else:
            self._send_json({"errors": [{"message": "DELETE requires 'ids' or 'names' parameter"}]}, status=400)

    def log_message(self, format, *args):
        """Suppress default logging."""
        pass


def main():
    parser = argparse.ArgumentParser(description="Mock FlashBlade API server")
    parser.add_argument("--port", type=int, default=18444, help="Port to listen on")
    parser.add_argument("--tls", action="store_true", help="Enable TLS")
    parser.add_argument("--cert", default="certs/mock.pem", help="TLS certificate path")
    parser.add_argument("--key", default="certs/mock.key", help="TLS key path")
    args = parser.parse_args()

    server_address = ("127.0.0.1", args.port)
    httpd = ThreadedHTTPServer(server_address, MockFlashBladeHandler)
    bound_port = httpd.server_address[1]
    print(f"MOCK_PORT={bound_port}", flush=True)

    if args.tls:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(args.cert, args.key)
        httpd.socket = context.wrap_socket(httpd.socket, server_side=True)
        print(f"Mock FlashBlade API server running on https://127.0.0.1:{bound_port}", flush=True)
    else:
        print(f"Mock FlashBlade API server running on http://127.0.0.1:{bound_port}", flush=True)

    try:
        httpd.serve_forever()
    except KeyboardInterrupt:
        print("\nShutting down mock server")
        httpd.shutdown()


if __name__ == "__main__":
    main()
