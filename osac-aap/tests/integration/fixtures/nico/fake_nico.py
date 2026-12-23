"""Run NICo and its OAuth issuer on a loopback TLS endpoint."""

import base64
import copy
import hmac
import json
import os
import secrets
import ssl
import subprocess
import sys
import threading
import uuid
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit


AAP = Path(__file__).resolve().parents[4]
API_PATH = "/v2/org/test-org/nico"
BMI_UID = "cb95455a-af8f-4aab-9744-424a4e80a602"
MACHINE = "machine-test-001"
SITE = "1da8152b-95d4-4239-9ed9-1edb8fbdc825"
OTHER_SITE = "63773c0e-080a-4492-b4ed-c81c45bbb031"
TEMPLATE = "19c9a389-8dc3-4192-813d-df848a8d3067"
TENANT = "4048601a-b0f1-4073-b425-1fd6fac2c666"
IMAGE_URL = "https://images.example.test/os.qcow2"
CHECKSUM = "abcd" * 16
CLAIM_LABEL = "osac.openshift.io/bmi-uid"


def claimed_machine(machine_id=MACHINE, uid=BMI_UID):
    return {"id": machine_id, "siteId": SITE, "labels": {CLAIM_LABEL: uid}}


def expected_payload(uid=BMI_UID):
    return {
        "name": f"osac-bmi-{uid}",
        "siteIds": [SITE],
        "ipxeTemplateId": TEMPLATE,
        "allowOverride": True,
        "ipxeTemplateParameters": [
            {"name": "image_url", "value": IMAGE_URL},
            {"name": "image_sha", "value": CHECKSUM},
            {"name": "ds", "value": "nocloud-net;s=${tenant-cloudinit-url}"},
        ],
    }


def site_association(site, status):
    return {"site": {"id": site}, "status": status}


def definition(payload, **overrides):
    data = {name: value for name, value in payload.items() if name != "siteIds"}
    return {
        **data,
        "id": str(uuid.uuid4()),
        "tenantId": TENANT,
        "status": "Ready",
        "siteAssociations": [site_association(site, "Synced") for site in payload["siteIds"]],
        **overrides,
    }


class FakeNico:
    def __init__(self):
        self.secret = secrets.token_urlsafe(24)
        self.token = secrets.token_urlsafe(24)
        self.error_detail = secrets.token_urlsafe(24)
        self.machines = [claimed_machine()]
        self.templates = {SITE: [{"id": TEMPLATE, "name": "qcow-image"}]}
        self.definitions = []
        self.calls = []
        self.pagination_headers = {}
        self.poll_associations = []
        self.poll_failures = {}
        self.fail_create = None

    @property
    def writes(self):
        return [call for call in self.calls if call[0] != "GET" and call[1] != "/oauth/token"]

    def request(self, method, path, query, auth, body):
        self.calls.append((method, path, query, body if path != "/oauth/token" else None))
        auth_bytes = (auth or "").encode()
        if path == "/oauth/token":
            basic = base64.b64encode(f"test-client:{self.secret}".encode())
            if (
                method == "POST"
                and hmac.compare_digest(auth_bytes, b"Basic " + basic)
                and parse_qs(body) == {"grant_type": ["client_credentials"]}
            ):
                return 200, {"access_token": self.token}
            return 401, {"message": self.error_detail}
        if not hmac.compare_digest(auth_bytes, f"Bearer {self.token}".encode()):
            return 401, {"message": self.error_detail}
        if method == "GET" and path == f"{API_PATH}/machine":
            return 200, self.machines
        if method == "GET" and path == f"{API_PATH}/ipxe-template":
            return 200, [template for site in query.get("siteId", self.templates) for template in self.templates.get(site, [])]
        if method == "GET" and path == f"{API_PATH}/tenant/current":
            return 200, {"id": TENANT, "org": "test-org"}
        if method == "GET" and path == f"{API_PATH}/operating-system":
            search = query.get("query", [""])[0]
            items = [item for item in self.definitions if search in item["name"]]
            if query.get("orderBy", [""])[0] == "NAME_ASC":
                items = sorted(items, key=lambda item: item["name"])
            site_ids = query.get("siteId", [])
            if site_ids:
                page = int(query.get("pageNumber", ["1"])[0])
                failures = self.poll_failures.get(page)
                if failures:
                    return failures.pop(0), {"message": self.error_detail}
                items = [
                    item for item in items
                    if any(
                        association["site"]["id"] in site_ids
                        for association in item.get("siteAssociations", [])
                    )
                ]
                if self.poll_associations and items:
                    polled = copy.deepcopy(items[0])
                    polled["siteAssociations"] = self.poll_associations.pop(0)
                    return 200, [polled]
            return 200, items
        if method == "POST" and path == f"{API_PATH}/operating-system":
            if self.fail_create == "before":
                return 500, {"message": self.error_detail}
            if any(item["name"] == body["name"] and item["tenantId"] == TENANT for item in self.definitions):
                return 409, {"message": self.error_detail}
            result = definition(body)
            self.definitions.append(result)
            if self.fail_create == "after":
                return 500, {"message": self.error_detail}
            return 201, result
        if method == "GET" and path.startswith(f"{API_PATH}/operating-system/"):
            resource_id = path.rsplit("/", 1)[1]
            for item in self.definitions:
                if item["id"] == resource_id:
                    result = copy.deepcopy(item)
                    if self.poll_associations:
                        result["siteAssociations"] = self.poll_associations.pop(0)
                    return 200, result
        return 404, {"message": self.error_detail}


@contextmanager
def serve_nico(directory):
    directory.mkdir()
    cert = directory / "cert.pem"
    key = directory / "key.pem"
    subprocess.run(
        [
            "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1",
            "-keyout", str(key), "-out", str(cert),
        ],
        check=True,
        capture_output=True,
    )
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.load_cert_chain(cert, key)
    nico = FakeNico()

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def handle_request(self):
            url = urlsplit(self.path)
            query = parse_qs(url.query)
            body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            if self.headers.get_content_type() == "application/json" and body:
                body = json.loads(body)
            elif body:
                body = body.decode()
            status, response = nico.request(
                self.command, url.path, query, self.headers.get("Authorization"), body,
            )
            if status is None:
                self.close_connection = True
                return
            self.send_response(status)
            if isinstance(response, list):
                page_number = int(query.get("pageNumber", ["1"])[0])
                page_size = int(query.get("pageSize", ["20"])[0])
                pagination_header = nico.pagination_headers.get(url.path, json.dumps({
                    "pageNumber": page_number, "pageSize": page_size, "total": len(response),
                }))
                if pagination_header is not None:
                    self.send_header("X-Pagination", pagination_header)
                start = (page_number - 1) * page_size
                response = response[start:start + page_size]
            data = json.dumps(response).encode()
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        do_GET = do_POST = do_PATCH = do_DELETE = handle_request

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        url = f"https://127.0.0.1:{server.server_port}"
        secret_file = directory / "client-secret"
        secret_file.write_text(nico.secret, encoding="utf-8")
        nico.environment = {
            "SSL_CERT_FILE": str(cert),
            "NVIDIA_NICO_API_URL": url,
            "NVIDIA_NICO_ORG": "test-org",
            "NVIDIA_NICO_TOKEN_URL": f"{url}/oauth/token",
            "NVIDIA_NICO_CLIENT_ID": "test-client",
            "NVIDIA_NICO_CLIENT_SECRET_FILE": str(secret_file),
        }
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield nico
        finally:
            server.shutdown()
            thread.join()


def run_preparation(directory, nico, *, uid=BMI_UID, machine=MACHINE, params=None, environment=None):
    directory.mkdir()
    vars_file = directory / "vars.json"
    vars_file.write_text(json.dumps({
        "ansible_python_interpreter": sys.executable,
        "bare_metal_instance": {"metadata": {"uid": uid}, "spec": {"externalHostID": machine}},
        "template_params": {"imageURL": IMAGE_URL, "imageChecksum": CHECKSUM} if params is None else params,
        "nico_os_sync_retries": 2,
        "nico_os_sync_delay": 0,
        "prepared_id_file": str(directory / "prepared-id"),
    }), encoding="utf-8")
    env = {
        **os.environ,
        **nico.environment,
        "ANSIBLE_CONFIG": str(AAP / "ansible.cfg"),
        "ANSIBLE_COLLECTIONS_PATH": str(AAP / "collections"),
        "ANSIBLE_HOME": str(directory / "ansible"),
        "ANSIBLE_REMOTE_TEMP": str(directory / "ansible-remote"),
        "ANSIBLE_NOCOLOR": "1",
        **(environment or {}),
    }
    command = ["ansible-playbook", "-i", "localhost,", str(Path(__file__).with_name("prepare.yml")), "-e", f"@{vars_file}"]
    result = subprocess.run(
        command, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=45,
    )
    prepared = directory / "prepared-id"
    os_id = prepared.read_text(encoding="utf-8") if prepared.exists() else None
    return result, os_id
