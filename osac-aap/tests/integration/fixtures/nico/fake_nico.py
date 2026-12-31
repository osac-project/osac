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
import time
import uuid
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, quote_plus, urlsplit

import jsonpatch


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
CREATE_ATTEMPT = "osac.openshift.io/nico-create-attempt"
CLAIM_LABEL = "osac.openshift.io/bmi-uid"
VPC = "8436a7c2-d12e-4b8f-bcb9-7bc993ae4eae"
NAMESPACE = "nico-test"
BMI_NAME = "nico-test-bmi"
BMI_API_VERSION = "osac.openshift.io/v1alpha1"


def claimed_machine(machine_id=MACHINE, uid=BMI_UID):
    return {"id": machine_id, "siteId": SITE, "labels": {CLAIM_LABEL: uid}, "status": "Ready"}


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
        "infrastructureProviderId": None,
        "status": "Ready",
        "siteAssociations": [site_association(site, "Synced") for site in payload["siteIds"]],
        **overrides,
    }


def flat_vpc(**overrides):
    return {
        "id": VPC,
        "name": "osac-provisioning",
        "siteId": SITE,
        "tenantId": TENANT,
        "networkVirtualizationType": "FLAT",
        **overrides,
    }


def instance(**overrides):
    return {
        "id": str(uuid.uuid4()),
        "machineId": MACHINE,
        "siteId": SITE,
        "tenantId": TENANT,
        "labels": {CLAIM_LABEL: BMI_UID},
        "status": "Ready",
        **overrides,
    }


def bare_metal_instance(params=None):
    return {
        "apiVersion": BMI_API_VERSION,
        "kind": "BareMetalInstance",
        "metadata": {
            "namespace": NAMESPACE, "name": BMI_NAME, "uid": BMI_UID, "resourceVersion": "1",
            "annotations": {"osac.openshift.io/tenant": "fixture", "osac.openshift.io/owner-reference": "fixture-bmi"},
        },
        "spec": {
            "externalHostID": MACHINE,
            "hostClass": "nico",
            "templateID": "osac.templates.bm_host_provisioning",
            "templateParameters": json.dumps({
                "imageURL": IMAGE_URL, "imageChecksum": CHECKSUM,
                **(params or {}),
            }),
        },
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
        self.concurrent_definition = None
        self.vpcs = [flat_vpc()]
        self.instances = {}
        self.instance_create_outcome = None
        self.instance_statuses = []
        self.sanitize_states = []
        self.instance_lock = threading.Lock()
        self.withhold_instance_association = False
        self.before_os_create = None
        self.before_instance_create = None
        self.machine_recovery_failures = []
        self.tenant_id = TENANT
        self.os_read_failures = []
        self.retry_after = None
        self.fail_machine_read_after_os_preparation = False
        self.token_lifetimes = []
        self.token_expires_at = None

    def add_instance(self, allocation):
        self.instances[allocation["id"]] = allocation
        if self.withhold_instance_association:
            return
        for machine in self.machines:
            if machine["id"] == allocation["machineId"]:
                machine["instanceId"] = allocation["id"]
                machine["status"] = "InUse"

    @property
    def writes(self):
        return [call for call in self.calls if call[0] != "GET" and call[1] != "/oauth/token"]

    def request(self, method, path, query, auth, body):
        self.calls.append((method, path, query, body if path != "/oauth/token" else None))
        auth_bytes = (auth or "").encode()
        if path == "/oauth/token":
            basic = base64.b64encode(f"test-client:{quote_plus(self.secret)}".encode())
            if (
                method == "POST"
                and hmac.compare_digest(auth_bytes, b"Basic " + basic)
                and parse_qs(body) == {"grant_type": ["client_credentials"]}
            ):
                result = {"access_token": self.token}
                self.token_expires_at = None
                if self.token_lifetimes:
                    result["expires_in"] = self.token_lifetimes.pop(0)
                    self.token_expires_at = time.monotonic() + result["expires_in"]
                return 200, result
            return 401, {"message": self.error_detail}
        if not hmac.compare_digest(auth_bytes, f"Bearer {self.token}".encode()):
            return 401, {"message": self.error_detail}
        if self.token_expires_at is not None and time.monotonic() >= self.token_expires_at:
            return 401, {"message": self.error_detail}
        if method == "GET" and path == f"{API_PATH}/machine":
            if self.definitions and self.fail_machine_read_after_os_preparation:
                self.fail_machine_read_after_os_preparation = False
                return 503, {"message": self.error_detail}
            if self.instances and self.machine_recovery_failures:
                return self.machine_recovery_failures.pop(0), {"message": self.error_detail}
            for machine in self.machines:
                allocation = self.instances.get(machine.get("instanceId"), {})
                if self.sanitize_states and (not allocation or allocation["status"] == "Terminating"):
                    machine["status"] = self.sanitize_states.pop(0)
                    if machine["status"] in ("Cleaning", "Ready"):
                        self.instances.pop(machine.pop("instanceId", None), None)
            return 200, self.machines
        if method == "GET" and path == f"{API_PATH}/ipxe-template":
            return 200, [template for site in query.get("siteId", self.templates) for template in self.templates.get(site, [])]
        if method == "GET" and path == f"{API_PATH}/tenant/current":
            return 200, {"id": self.tenant_id, "org": "test-org"}
        if method == "GET" and path == f"{API_PATH}/vpc":
            return 200, self.vpcs
        if method == "POST" and path == f"{API_PATH}/instance":
            with self.instance_lock:
                if self.before_instance_create is not None:
                    self.before_instance_create()
                if self.instance_create_outcome in (400, 401, 403, 404, 412, 422, 429, 500, 503):
                    return self.instance_create_outcome, {"message": self.error_detail}
                if self.instance_create_outcome == "unknown":
                    return None, None
                machine = next((item for item in self.machines if item["id"] == body["machineId"]), None)
                selector = body.get("machineLabelSelector", {})
                if machine is None or any(machine["labels"].get(key) != value for key, value in selector.items()):
                    return 400, {"message": self.error_detail}
                if any(item["machineId"] == body["machineId"] for item in self.instances.values()):
                    return 409, {"message": self.error_detail}
                result = instance(
                    machineId=body["machineId"], tenantId=body["tenantId"], labels=body["labels"],
                    operatingSystemId=body["operatingSystemId"],
                )
                self.add_instance(result)
                if self.instance_create_outcome == "lost":
                    return None, None
                if self.instance_create_outcome == "conflict":
                    return 409, {"message": self.error_detail}
                return 201, result
        if method == "DELETE" and path.startswith(f"{API_PATH}/instance/"):
            allocation = self.instances.get(path.rsplit("/", 1)[1])
            if allocation is not None:
                allocation["status"] = "Terminating"
                if not self.sanitize_states:
                    self.sanitize_states = ["Ready"]
                return 202, {}
        if method == "GET" and path.startswith(f"{API_PATH}/instance/"):
            allocation = self.instances.get(path.rsplit("/", 1)[1])
            if allocation is not None:
                if self.instance_statuses:
                    return 200, {**allocation, "status": self.instance_statuses.pop(0)}
                return 200, allocation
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
            if self.before_os_create is not None:
                self.before_os_create()
            if self.fail_create == "before":
                return 500, {"message": self.error_detail}
            if self.concurrent_definition is not None:
                self.definitions.append(self.concurrent_definition)
                self.concurrent_definition = None
            if any(item["name"] == body["name"] and item["tenantId"] == TENANT for item in self.definitions):
                return 409, {"message": self.error_detail}
            result = definition(body)
            self.definitions.append(result)
            if self.fail_create == "after":
                return 500, {"message": self.error_detail}
            return 201, result
        if method == "DELETE" and path.startswith(f"{API_PATH}/operating-system/"):
            assert all(m["status"] == "Ready" and not m.get("instanceId") for m in self.machines)
            for item in self.definitions:
                if item["id"] == path.rsplit("/", 1)[1]:
                    self.definitions.remove(item)
                    return 202, {}
        if method == "GET" and path.startswith(f"{API_PATH}/operating-system/"):
            if self.os_read_failures:
                return self.os_read_failures.pop(0), {"message": self.error_detail}
            resource_id = path.rsplit("/", 1)[1]
            for item in self.definitions:
                if item["id"] == resource_id:
                    result = copy.deepcopy(item)
                    if self.poll_associations:
                        result["siteAssociations"] = self.poll_associations.pop(0)
                    return 200, result
        return 404, {"message": self.error_detail}


class FakeKube:
    bmi_path = f"/apis/{BMI_API_VERSION}/namespaces/{NAMESPACE}/baremetalinstances/{BMI_NAME}"

    def __init__(self):
        self.bmi = bare_metal_instance()
        self.secrets = {}
        self.calls = []

    def request(self, method, path, body):
        self.calls.append((method, path))
        group, version = BMI_API_VERSION.split("/")
        group_version = {"groupVersion": BMI_API_VERSION, "version": version}
        discovery = {
            "/version": {"major": "1", "minor": "31", "gitVersion": "v1.31.0"},
            "/api": {"kind": "APIVersions", "versions": ["v1"], "serverAddressByClientCIDRs": []},
            "/apis": {"kind": "APIGroupList", "groups": [{
                "name": group, "versions": [group_version], "preferredVersion": group_version,
            }]},
            "/api/v1": {"kind": "APIResourceList", "groupVersion": "v1", "resources": [
                {"name": "secrets", "singularName": "secret", "namespaced": True, "kind": "Secret", "verbs": ["list", "get"]},
            ]},
            f"/apis/{BMI_API_VERSION}": {"kind": "APIResourceList", "groupVersion": BMI_API_VERSION, "resources": [
                {"name": "baremetalinstances", "singularName": "baremetalinstance", "namespaced": True,
                 "kind": "BareMetalInstance", "verbs": ["list", "get", "patch"]},
            ]},
        }
        if method == "PATCH" and path == self.bmi_path and self.bmi is not None:
            try:
                self.bmi = jsonpatch.apply_patch(self.bmi, body)
            except jsonpatch.JsonPatchException:
                return 422, {"kind": "Status", "status": "Failure", "reason": "Invalid", "code": 422}
            metadata = self.bmi["metadata"]
            metadata["resourceVersion"] = str(int(metadata["resourceVersion"]) + 1)
            return 200, self.bmi
        if method == "GET":
            if path in discovery:
                return 200, discovery[path]
            if path == self.bmi_path and self.bmi is not None:
                return 200, self.bmi
            if path in self.secrets:
                return 200, self.secrets[path]
        return 404, {"apiVersion": "v1", "kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404}

    def add_secret(self, name, data, namespace=NAMESPACE, owner=BMI_UID):
        reference = {
            "apiVersion": BMI_API_VERSION, "kind": "BareMetalInstance", "name": BMI_NAME,
            "uid": owner, "controller": True,
        }
        self.secrets[f"/api/v1/namespaces/{namespace}/secrets/{name}"] = {
            "kind": "Secret", "apiVersion": "v1", "data": data,
            "metadata": {"namespace": namespace, "name": name, "ownerReferences": [reference]},
        }


@contextmanager
def serve_nico(directory, kube=None):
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
            if self.headers.get_content_type() in ("application/json", "application/json-patch+json") and body:
                body = json.loads(body)
            elif body:
                body = body.decode()
            if kube is not None and (url.path.startswith("/api") or url.path == "/version"):
                status, response = kube.request(self.command, url.path, body)
            else:
                status, response = nico.request(
                    self.command, url.path, query, self.headers.get("Authorization"), body,
                )
            if status is None:
                self.close_connection = True
                return
            self.send_response(status)
            if status == 429 and nico.retry_after is not None:
                self.send_header("Retry-After", str(nico.retry_after))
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
        if kube is not None:
            kubeconfig = directory / "kubeconfig.json"
            kubeconfig.write_text(json.dumps({
                "apiVersion": "v1", "kind": "Config", "current-context": "test",
                "clusters": [{"name": "test", "cluster": {"server": url, "certificate-authority": str(cert)}}],
                "contexts": [{"name": "test", "context": {"cluster": "test", "user": "test"}}],
                "users": [{"name": "test", "user": {}}],
            }), encoding="utf-8")
            nico.environment["KUBECONFIG"] = str(kubeconfig)
            nico.environment["K8S_AUTH_KUBECONFIG"] = str(kubeconfig)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield nico
        finally:
            server.shutdown()
            thread.join()


def run_preparation(directory, nico, *, uid=BMI_UID, machine=MACHINE, params=None, environment=None):
    result = run_playbook(directory, nico, Path(__file__).with_name("prepare.yml"), {
        "bare_metal_instance": {"metadata": {"uid": uid}, "spec": {"externalHostID": machine}},
        "template_params": {"imageURL": IMAGE_URL, "imageChecksum": CHECKSUM} if params is None else params,
        "prepared_id_file": str(directory / "prepared-id"),
    }, environment)
    prepared = directory / "prepared-id"
    os_id = prepared.read_text(encoding="utf-8") if prepared.exists() else None
    return result, os_id


def run_provisioning(directory, nico, *, resource=None, environment=None, readiness_timeout=10):
    return run_playbook(directory, nico, AAP / "playbook_osac_create_bare_metal_instance.yml", {
        "osac_job_vars": {"resource": bare_metal_instance() if resource is None else resource},
        "nico_instance_ready_timeout": readiness_timeout,
        "nico_instance_poll_interval": 1,
    }, environment)


def run_cleanup(directory, nico, *, resource=None, environment=None, readiness_timeout=15):
    return run_playbook(directory, nico, AAP / "playbook_osac_delete_bare_metal_instance.yml", {
        "osac_job_vars": {"resource": resource or bare_metal_instance()},
        "nico_os_delete_timeout": readiness_timeout,
        "nico_instance_ready_timeout": readiness_timeout,
        "nico_instance_poll_interval": 1,
    }, environment)


def run_playbook(directory, nico, playbook, variables, environment):
    directory.mkdir()
    vars_file = directory / "vars.json"
    vars_file.write_text(json.dumps({
        "ansible_connection": "local",
        "ansible_python_interpreter": sys.executable,
        "nico_os_sync_retries": 2,
        "nico_os_sync_delay": 0,
        **variables,
    }), encoding="utf-8")
    env = {
        **os.environ,
        **nico.environment,
        "ANSIBLE_CONFIG": str(AAP / "ansible.cfg"),
        "ANSIBLE_COLLECTIONS_PATH": os.pathsep.join(str(AAP / name) for name in ("vendor", "collections")),
        "ANSIBLE_HOME": str(directory / "ansible"),
        "ANSIBLE_REMOTE_TEMP": str(directory / "ansible-remote"),
        "ANSIBLE_NOCOLOR": "1",
        **(environment or {}),
    }
    command = ["ansible-playbook", "-i", "localhost,", str(playbook), "-e", f"@{vars_file}"]
    return subprocess.run(
        command, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=90,
    )
