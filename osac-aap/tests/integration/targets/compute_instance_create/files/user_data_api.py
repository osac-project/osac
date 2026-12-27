"""Run the VM role with a real Kubernetes API and synthetic OIDC and Secret responses."""

from __future__ import annotations

import base64
import hmac
import json
import os
from pathlib import Path
import secrets
import ssl
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

CLIENT_SECRET = secrets.token_urlsafe(32)
ACCESS_TOKEN = secrets.token_urlsafe(32)
USERDATA = "synthetic-test-userdata"
CLOUD_CONFIG = f"#cloud-config\nhostname: {USERDATA}"
SYSPREP = f"<unattend><!-- {USERDATA} --></unattend>"
DISCOVERY = "/realm/.well-known/openid-configuration"
TOKEN = "/realm/token"
SECRET = "/api/private/v1/secrets/canonical-fixture-id"

PLAYBOOK = Path(__file__).resolve().parents[1] / "tasks/user_data_sources.yml"


class AuthAndSecretAPI(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def reply(self, status, response):
        body = json.dumps(response).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        self.server.calls.append(self.path)
        if self.path == DISCOVERY:
            self.reply(200, {"issuer": self.server.origin + "/realm", "token_endpoint": self.server.origin + TOKEN})
        elif self.path == SECRET and hmac.compare_digest(
            self.headers.get("Authorization", "").encode("latin-1"),
            f"Bearer {ACCESS_TOKEN}".encode("ascii"),
        ):
            if self.server.source_deleted:
                self.reply(404, {"error": "not found"})
            else:
                self.reply(200, {"metadata": self.server.secret_metadata, "data": {"userdata": self.server.payload}})
        else:
            self.reply(404, {"error": "unknown test request"})

    def do_POST(self):
        self.server.calls.append(self.path)
        expected = b"Basic " + base64.b64encode(f"fixture:{CLIENT_SECRET}".encode("ascii"))
        if self.path == TOKEN and hmac.compare_digest(
            self.headers.get("Authorization", "").encode("latin-1"), expected
        ):
            self.reply(200, {"access_token": ACCESS_TOKEN, "expires_in": 300})
        else:
            self.reply(401, {"error": "unexpected test credentials"})


def exercise(server, directory):
    credential = directory / "client-secret"
    credential.write_text(CLIENT_SECRET, encoding="utf-8")
    env = {
        **os.environ,
        "no_proxy": "127.0.0.1",
        "OSAC_FULFILLMENT_ISSUER_URL": server.origin + "/realm",
        "OSAC_FULFILLMENT_INTERNAL_API_URL": server.origin,
        "OSAC_FULFILLMENT_CA_FILE": str(directory / "tls.crt"),
        "OSAC_FULFILLMENT_CLIENT_ID": "fixture",
        "OSAC_FULFILLMENT_CLIENT_SECRET_FILE": str(credential),
    }
    scenarios = [
        ("linux", "none", CLOUD_CONFIG),
        ("linux", "inline", CLOUD_CONFIG),
        ("windows", "inline", SYSPREP),
        ("linux", "direct", CLOUD_CONFIG),
        ("windows", "direct", SYSPREP),
        ("linux", "migrate-inline", CLOUD_CONFIG),
        ("linux", "source-deleted", CLOUD_CONFIG),
        ("linux", "wrong-tenant", CLOUD_CONFIG),
        ("linux", "missing-secret-tenant", CLOUD_CONFIG),
        ("linux", "missing-instance-tenant", CLOUD_CONFIG),
        ("linux", "ambiguous", CLOUD_CONFIG),
        ("linux", "empty-id", CLOUD_CONFIG),
        ("linux", "empty-name", CLOUD_CONFIG),
    ]
    def run_playbook(guest, scenario, payload, *, rerun=False):
        server.source_deleted = rerun or scenario == "source-deleted"
        server.calls.clear()
        result = subprocess.run(
            [
                str(Path(sys.executable).with_name("ansible-playbook")),
                "-v",
                str(PLAYBOOK),
                "-e",
                json.dumps({
                    "scenario": scenario,
                    "guest_os_family": guest,
                    "ansible_python_interpreter": sys.executable,
                    "keep_workload_secret": scenario == "direct" and not rerun,
                }),
            ],
            env={**env, "OSAC_TEST_USERDATA": payload},
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            timeout=90,
        )
        forbidden = (CLIENT_SECRET, ACCESS_TOKEN, USERDATA, server.payload)
        if any(value in result.stdout for value in forbidden):
            raise AssertionError(f"{guest} {scenario} exposed sensitive test data in Ansible output")
        if scenario in {"none", "inline", "direct", "migrate-inline"}:
            assert result.returncode == 0, result.stdout
        else:
            expected_error = {
                "wrong-tenant": "The Fulfillment Secret does not belong to the expected tenant.",
                "missing-secret-tenant": "The Fulfillment Secret does not belong to the expected tenant.",
                "missing-instance-tenant": "An expected tenant is required for this Fulfillment Secret read.",
                "source-deleted": "The Fulfillment Secret is unavailable.",
            }.get(scenario, "a single Secret reference")
            assert result.returncode != 0 and expected_error in result.stdout, result.stdout
        reads_secret = not rerun and scenario in {
            "direct", "migrate-inline", "source-deleted", "wrong-tenant", "missing-secret-tenant",
        }
        assert server.calls == ([DISCOVERY, TOKEN, SECRET] if reads_secret else []), server.calls
        print(f"Verified {guest} {scenario}{' after source deletion' if rerun else ''}")

    for guest, scenario, payload in scenarios:
        server.payload = base64.b64encode(payload.encode()).decode()
        server.secret_metadata = {"tenant": "integration-tenant"}
        if scenario == "wrong-tenant":
            server.secret_metadata = {"tenant": "other-tenant"}
        elif scenario == "missing-secret-tenant":
            server.secret_metadata = {}
        run_playbook(guest, scenario, payload)
        if scenario == "direct":
            run_playbook(guest, scenario, payload, rerun=True)


def main():
    with tempfile.TemporaryDirectory() as tmp, HTTPServer(("127.0.0.1", 0), AuthAndSecretAPI) as server:
        directory = Path(tmp)
        certificate, key = directory / "tls.crt", directory / "tls.key"
        subprocess.run(
            [
                "openssl", "req", "-x509", "-newkey", "rsa:2048", "-noenc", "-days", "1",
                "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1",
                "-keyout", str(key), "-out", str(certificate),
            ],
            check=True,
            capture_output=True,
            timeout=30,
        )
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certificate, key)
        server.socket = context.wrap_socket(server.socket, server_side=True)
        server.origin = f"https://127.0.0.1:{server.server_port}"
        server.calls = []
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            exercise(server, directory)
        finally:
            server.shutdown()
            worker.join(timeout=5)


if __name__ == "__main__":
    main()
