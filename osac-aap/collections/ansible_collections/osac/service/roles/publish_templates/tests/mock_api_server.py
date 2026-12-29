"""Minimal mock HTTP server for publish_templates role tests.

Simulates the fulfillment-service private API list/create/update endpoints
for cluster_templates, compute_instance_templates, bare_metal_instance_templates,
and add_on_operators. Only explicitly known collection routes are treated as
collections; unknown routes return 404. Known member routes are accepted only
for PATCH requests so incorrect URLs do not pass as successful API calls.

Usage:
    python mock_api_server.py [port] [scenario]

Scenarios:
    empty    - All endpoints return {"items": []} with no size field (proto3 omit)
    populated - Endpoints return items with size field present
    no_items_key - Response is {} (edge case: no items key at all)
    disabled - Collection endpoints return 404, except AddOnOperators return 503
    not_found - All known collection endpoints return 404
"""

import json
import ssl
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SCENARIO = "empty"
# Track API calls for test verification
CALL_LOG = []

POPULATED_RESPONSES = {
    "/api/private/v1/cluster_templates": {
        "size": 1,
        "total": 1,
        "items": [{"id": "existing-cluster-template", "title": "Test Cluster"}],
    },
    "/api/private/v1/compute_instance_templates": {
        "size": 1,
        "total": 1,
        "items": [{"id": "existing-ci-template", "title": "Test CI"}],
    },
    "/api/private/v1/bare_metal_instance_templates": {
        "size": 1,
        "total": 1,
        "items": [{"id": "existing-bm-template", "title": "Test BM"}],
    },
    "/api/private/v1/add_on_operators": {
        "size": 1,
        "total": 1,
        "items": [{"id": "existing-addon-operator", "title": "Test AddOnOperator"}],
    },
}

KNOWN_MEMBER_PATHS = {
    f"{endpoint}/{item['id']}"
    for endpoint, response in POPULATED_RESPONSES.items()
    for item in response["items"]
}


def _is_member_path(path):
    return path in KNOWN_MEMBER_PATHS


def _authorization_fields(headers):
    """Return safe authorization metadata without retaining credentials."""
    authorization = headers.get("Authorization", "")
    scheme = authorization.split(" ", 1)[0] if authorization else None
    return {
        "authorization_present": bool(authorization),
        "authorization_scheme": scheme,
    }


class MockHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        path = self.path.split("?")[0]

        if path == "/_calls":
            self._respond(200, CALL_LOG)
            return

        if path == "/_reset":
            CALL_LOG.clear()
            self._respond(200, {"status": "reset"})
            return

        if path == "/_shutdown":
            self._respond(200, {"status": "shutting down"})
            threading.Thread(target=self.server.shutdown, daemon=True).start()
            return

        CALL_LOG.append(
            {
                "method": "GET",
                "path": path,
                **_authorization_fields(self.headers),
            }
        )

        known_collection = path in POPULATED_RESPONSES
        known_member = _is_member_path(path)
        if not known_collection and not known_member:
            CALL_LOG[-1]["status"] = 404
            self._respond(404, {"error": "not found"})
        elif known_member:
            CALL_LOG[-1]["status"] = 404
            self._respond(404, {"error": "not found"})
        elif SCENARIO in ["disabled", "not_found"]:
            if path == "/api/private/v1/add_on_operators":
                status = 503 if SCENARIO == "disabled" else 404
                CALL_LOG[-1]["status"] = status
                error = "service disabled" if SCENARIO == "disabled" else "not found"
                self._respond(status, {"error": error})
            else:
                CALL_LOG[-1]["status"] = 404
                self._respond(404, {"error": "service disabled" if SCENARIO == "disabled" else "not found"})
        elif SCENARIO == "empty":
            self._respond(200, {"items": []})
        elif SCENARIO == "no_items_key":
            self._respond(200, {})
        elif SCENARIO == "populated":
            for endpoint, data in POPULATED_RESPONSES.items():
                if path == endpoint:
                    self._respond(200, data)
                    return
            self._respond(200, {"items": []})
        else:
            self._respond(200, {"items": []})

    def do_POST(self):
        path = self.path.split("?")[0]
        content_length = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(content_length) if content_length else b""
        call = {
            "method": "POST",
            "path": path,
            "body": json.loads(body) if body else None,
        }
        call.update(_authorization_fields(self.headers))
        if SCENARIO == "disabled" or path not in POPULATED_RESPONSES:
            call["status"] = 404
            CALL_LOG.append(call)
            self._respond(404, {"error": "not found"})
            return
        CALL_LOG.append(call)
        self._respond(200, {"id": "new-item", "status": "created"})

    def do_PATCH(self):
        path = self.path.split("?")[0]
        content_length = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(content_length) if content_length else b""
        call = {
            "method": "PATCH",
            "path": path,
            "request_uri": self.path,
            "body": json.loads(body) if body else None,
        }
        call.update(_authorization_fields(self.headers))
        if SCENARIO == "disabled" or not _is_member_path(path):
            call["status"] = 404
            CALL_LOG.append(call)
            self._respond(404, {"error": "not found"})
            return
        CALL_LOG.append(call)
        self._respond(200, {"id": "updated-item", "status": "updated"})

    def _respond(self, status, data):
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(data).encode())

    def log_message(self, format, *args):
        pass  # Suppress request logging


if __name__ == "__main__":
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 18080
    SCENARIO = sys.argv[2] if len(sys.argv) > 2 else "empty"
    ThreadingHTTPServer.allow_reuse_address = True
    server = ThreadingHTTPServer(("127.0.0.1", port), MockHandler)
    if len(sys.argv) > 4:
        tls_context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls_context.minimum_version = ssl.TLSVersion.TLSv1_2
        tls_context.load_cert_chain(sys.argv[3], sys.argv[4])
        server.socket = tls_context.wrap_socket(server.socket, server_side=True)
    print(f"Mock API server running on port {port} (scenario: {SCENARIO})")
    sys.stdout.flush()
    try:
        server.serve_forever()
    finally:
        server.server_close()
