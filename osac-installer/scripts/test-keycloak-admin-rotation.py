#!/usr/bin/env python3
"""Test the Keycloak admin-password upgrade contract and rotation script."""

from __future__ import annotations

import base64
import json
import os
import pathlib
import secrets
import shutil
import subprocess
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from typing import Any
from urllib.parse import urlparse

import yaml

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
CHART = INSTALLER / "charts/osac-infra"
ROTATION_SCRIPT = CHART / "files/hooks/rotate-keycloak-admin.sh"
TEST_OLD_PASSWORD = secrets.token_urlsafe(32)
TEST_NEW_PASSWORD = secrets.token_urlsafe(32)
TEST_DEFAULT_USER_PASSWORD = secrets.token_urlsafe(32)
# This known legacy value is required to verify the chart's default rejection.
TEST_LEGACY_ADMIN_PASSWORD = "admin"
API_GROUPS = {
    "apps": "v1",
    "rbac.authorization.k8s.io": "v1",
    "admissionregistration.k8s.io": "v1",
    "cert-manager.io": "v1",
}
API_RESOURCES = {
    "/api/v1": [
        ("namespaces", "Namespace", False),
        ("serviceaccounts", "ServiceAccount", True),
        ("configmaps", "ConfigMap", True),
        ("secrets", "Secret", True),
        ("services", "Service", True),
        ("persistentvolumeclaims", "PersistentVolumeClaim", True),
    ],
    "/apis/apps/v1": [
        ("deployments", "Deployment", True),
        ("statefulsets", "StatefulSet", True),
    ],
    "/apis/rbac.authorization.k8s.io/v1": [
        ("clusterroles", "ClusterRole", False),
        ("clusterrolebindings", "ClusterRoleBinding", False),
        ("roles", "Role", True),
        ("rolebindings", "RoleBinding", True),
    ],
    "/apis/admissionregistration.k8s.io/v1": [
        ("validatingwebhookconfigurations", "ValidatingWebhookConfiguration", False),
    ],
    "/apis/cert-manager.io/v1": [
        ("certificates", "Certificate", True),
        ("clusterissuers", "ClusterIssuer", False),
        ("issuers", "Issuer", True),
    ],
}


class FakeKubernetesHandler(BaseHTTPRequestHandler):
    """Serve discovery and the existing Secret needed by Helm lookup."""

    current_password = TEST_OLD_PASSWORD
    pending_rotation_password: str | None = None
    admin_secret_exists = True
    database_service_exists = False
    database_pvc_exists = False

    def log_message(self, _format: str, *_args: object) -> None:
        """Keep fixture HTTP requests out of the test output."""
        return

    def send_json(self, status: int, value: dict[str, Any]) -> None:
        """Send a JSON response through the fake Kubernetes API."""
        body = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:
        """Serve discovery and Secret responses needed by Helm's upgrade lookup."""
        path = urlparse(self.path).path
        if path == "/version":
            self.send_json(200, {"major": "1", "minor": "31", "gitVersion": "v1.31.0"})
        elif path == "/api":
            self.send_json(200, {"kind": "APIVersions", "versions": ["v1"], "serverAddressByClientCIDRs": []})
        elif path == "/apis":
            self.send_json(
                200,
                {
                    "kind": "APIGroupList",
                    "groups": [
                        {
                            "name": group,
                            "versions": [{"groupVersion": f"{group}/{version}", "version": version}],
                            "preferredVersion": {"groupVersion": f"{group}/{version}", "version": version},
                        }
                        for group, version in API_GROUPS.items()
                    ],
                },
            )
        elif path in API_RESOURCES:
            api_version = path.removeprefix("/apis/") if path.startswith("/apis/") else "v1"
            self.send_json(
                200,
                {
                    "kind": "APIResourceList",
                    "groupVersion": api_version,
                    "resources": [
                        {
                            "name": name,
                            "singularName": kind.lower(),
                            "namespaced": namespaced,
                            "kind": kind,
                            "verbs": ["get", "list", "watch", "create", "update", "patch", "delete"],
                        }
                        for name, kind, namespaced in API_RESOURCES[path]
                    ],
                },
            )
        elif path == "/api/v1/namespaces/keycloak/secrets/keycloak-admin-credentials":
            if not self.admin_secret_exists:
                self.send_json(404, {"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})
                return
            self.send_json(
                200,
                {
                    "apiVersion": "v1",
                    "kind": "Secret",
                    "metadata": {"name": "keycloak-admin-credentials", "namespace": "keycloak"},
                    "data": {
                        "admin-username": base64.b64encode(b"admin").decode(),
                        "admin-password": base64.b64encode(self.current_password.encode()).decode(),
                        "default-user-password": base64.b64encode(TEST_DEFAULT_USER_PASSWORD.encode()).decode(),
                    },
                },
            )
        elif path == "/api/v1/namespaces/keycloak/services/keycloak-database":
            if not self.database_service_exists:
                self.send_json(404, {"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})
                return
            self.send_json(
                200,
                {
                    "apiVersion": "v1",
                    "kind": "Service",
                    "metadata": {"name": "keycloak-database", "namespace": "keycloak"},
                },
            )
        elif path == "/api/v1/namespaces/keycloak/persistentvolumeclaims/keycloak-database":
            if not self.database_pvc_exists:
                self.send_json(404, {"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})
                return
            self.send_json(
                200,
                {
                    "apiVersion": "v1",
                    "kind": "PersistentVolumeClaim",
                    "metadata": {"name": "keycloak-database", "namespace": "keycloak"},
                },
            )
        elif path == "/api/v1/namespaces/keycloak/secrets/keycloak-admin-password-rotation":
            if self.pending_rotation_password is None:
                self.send_json(404, {"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})
            else:
                self.send_json(
                    200,
                    {
                        "apiVersion": "v1",
                        "kind": "Secret",
                        "metadata": {"name": "keycloak-admin-password-rotation", "namespace": "keycloak"},
                        "data": {"admin-password": base64.b64encode(self.pending_rotation_password.encode()).decode()},
                    },
                )
        else:
            self.send_json(404, {"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})


def run_upgrade_render(
    helm: str,
    *,
    admin_password: str | None,
    admin_username: str = "admin",
    current_password: str = TEST_OLD_PASSWORD,
    pending_rotation_password: str | None = None,
    dev_fixtures: bool = False,
    admin_secret_exists: bool = True,
    database_service_exists: bool = False,
    database_pvc_exists: bool = False,
) -> subprocess.CompletedProcess[str]:
    """Render upgrade resources against a fake API and selected credential state."""
    FakeKubernetesHandler.current_password = current_password
    FakeKubernetesHandler.pending_rotation_password = pending_rotation_password
    FakeKubernetesHandler.admin_secret_exists = admin_secret_exists
    FakeKubernetesHandler.database_service_exists = database_service_exists
    FakeKubernetesHandler.database_pvc_exists = database_pvc_exists
    server = HTTPServer(("127.0.0.1", 0), FakeKubernetesHandler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        command = [
            helm,
            "template",
            "rotation-test",
            str(CHART),
            "--namespace",
            "osac-infra",
            "--is-upgrade",
            "--disable-openapi-validation",
            "--dry-run=server",
            "--kube-apiserver",
            f"http://127.0.0.1:{server.server_port}",
            "--kube-insecure-skip-tls-verify",
            "--set-string",
            f"keycloak.adminUsername={admin_username}",
        ]
        if admin_password is not None:
            command.extend(("--set-string", f"keycloak.adminPassword={admin_password}"))
        if dev_fixtures:
            command.extend(("--set", "keycloak.devFixtures.enabled=true"))
        return subprocess.run(command, capture_output=True, text=True, check=False, timeout=60)
    finally:
        server.shutdown()
        thread.join(timeout=5)
        server.server_close()


def named_document(documents: list[dict[str, Any]], kind: str, name: str) -> dict[str, Any]:
    """Return the unique rendered object with the requested kind and name."""
    matches = [doc for doc in documents if doc.get("kind") == kind and doc.get("metadata", {}).get("name") == name]
    assert len(matches) == 1, f"expected one {kind}/{name}, found {len(matches)}"
    return matches[0]


def test_upgrade_render(helm: str) -> None:
    """Check staged passwords, rotation ordering, and legacy upgrade behavior."""
    result = run_upgrade_render(helm, admin_password=TEST_NEW_PASSWORD)
    if result.returncode:
        raise RuntimeError(f"upgrade render failed: {result.stderr}")
    documents = [doc for doc in yaml.safe_load_all(result.stdout) if isinstance(doc, dict)]

    credentials = named_document(documents, "Secret", "keycloak-admin-credentials")
    assert credentials["stringData"]["admin-password"] == TEST_OLD_PASSWORD, (
        "the canonical Secret must keep the current password until rotation succeeds"
    )

    staged = named_document(documents, "Secret", "keycloak-admin-password-rotation")
    assert staged["stringData"]["admin-password"] == TEST_NEW_PASSWORD
    assert staged["metadata"]["annotations"]["helm.sh/hook"] == "post-upgrade"

    job = named_document(documents, "Job", "keycloak-admin-password-rotation")
    assert job["metadata"]["annotations"]["helm.sh/hook"] == "post-upgrade"
    assert int(job["metadata"]["annotations"]["helm.sh/hook-weight"]) > int(
        staged["metadata"]["annotations"]["helm.sh/hook-weight"]
    )
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "keycloak-admin-rotation"
    container = pod["containers"][0]
    env = {entry["name"]: entry for entry in container["env"]}
    assert env["CURRENT_ADMIN_PASSWORD"]["valueFrom"]["secretKeyRef"] == {
        "name": "keycloak-admin-credentials",
        "key": "admin-password",
    }
    assert env["NEW_ADMIN_PASSWORD"]["valueFrom"]["secretKeyRef"] == {
        "name": "keycloak-admin-password-rotation",
        "key": "admin-password",
    }
    assert TEST_NEW_PASSWORD not in json.dumps(job), "the new password must not be in the Job spec"

    role = named_document(documents, "Role", "keycloak-admin-rotation")
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["keycloak-admin-credentials"],
            "verbs": ["patch"],
        },
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["keycloak-admin-password-rotation"],
            "verbs": ["delete"],
        },
    ]

    unchanged = run_upgrade_render(helm, admin_password=TEST_OLD_PASSWORD)
    if unchanged.returncode:
        raise RuntimeError(f"unchanged-password render failed: {unchanged.stderr}")
    unchanged_docs = [doc for doc in yaml.safe_load_all(unchanged.stdout) if isinstance(doc, dict)]
    assert not any(
        doc.get("metadata", {}).get("name") == "keycloak-admin-password-rotation" for doc in unchanged_docs
    ), "an unchanged admin password must not render a rotation hook"

    renamed = run_upgrade_render(helm, admin_password=TEST_NEW_PASSWORD, admin_username="renamed-admin")
    assert renamed.returncode != 0 and "cannot be changed on upgrade" in renamed.stderr, (
        "changing the admin username must fail with migration guidance"
    )

    legacy_password = run_upgrade_render(helm, admin_password=TEST_LEGACY_ADMIN_PASSWORD)
    assert legacy_password.returncode != 0 and "must not use the legacy default 'admin'" in legacy_password.stderr

    legacy_default = run_upgrade_render(
        helm, admin_password=TEST_NEW_PASSWORD, current_password=TEST_LEGACY_ADMIN_PASSWORD
    )
    if legacy_default.returncode:
        raise RuntimeError(f"legacy-default upgrade render failed: {legacy_default.stderr}")
    legacy_docs = [doc for doc in yaml.safe_load_all(legacy_default.stdout) if isinstance(doc, dict)]
    legacy_secret = named_document(legacy_docs, "Secret", "keycloak-admin-credentials")
    legacy_rotation = named_document(legacy_docs, "Secret", "keycloak-admin-password-rotation")
    assert legacy_secret["stringData"]["admin-password"] == TEST_LEGACY_ADMIN_PASSWORD
    assert legacy_rotation["stringData"]["admin-password"] == TEST_NEW_PASSWORD

    legacy_dev = run_upgrade_render(
        helm, admin_password=None, current_password=TEST_LEGACY_ADMIN_PASSWORD, dev_fixtures=True
    )
    if legacy_dev.returncode:
        raise RuntimeError(f"dev legacy-default upgrade render failed: {legacy_dev.stderr}")
    legacy_dev_docs = [doc for doc in yaml.safe_load_all(legacy_dev.stdout) if isinstance(doc, dict)]
    legacy_dev_rotation = named_document(legacy_dev_docs, "Secret", "keycloak-admin-password-rotation")
    generated_password = legacy_dev_rotation["stringData"]["admin-password"]
    assert len(generated_password) >= 32 and generated_password != "admin"

    retried_dev = run_upgrade_render(
        helm,
        admin_password=None,
        current_password="admin",
        pending_rotation_password=generated_password,
        dev_fixtures=True,
    )
    if retried_dev.returncode:
        raise RuntimeError(f"dev legacy-default retry render failed: {retried_dev.stderr}")
    retried_dev_docs = [doc for doc in yaml.safe_load_all(retried_dev.stdout) if isinstance(doc, dict)]
    retried_rotation = named_document(retried_dev_docs, "Secret", "keycloak-admin-password-rotation")
    assert retried_rotation["stringData"]["admin-password"] == generated_password, (
        "a retry must reuse the staged random password"
    )


def run_master_realm_check(*, realm_table_exists: bool, master_realm_exists: bool, query_fails: bool = False) -> str:
    """Run the pre-upgrade database check with a stubbed PostgreSQL client."""
    script = CHART / "files/hooks/check-keycloak-master-realm.sh"
    with tempfile.TemporaryDirectory(prefix="osac-keycloak-master-check-") as temp_dir:
        temp = pathlib.Path(temp_dir)
        cert_dir = temp / "cert"
        cert_dir.mkdir()
        (cert_dir / "tls.key").write_text("test-key\n", encoding="utf-8")
        (cert_dir / "tls.crt").write_text("test-cert\n", encoding="utf-8")
        (cert_dir / "ca.crt").write_text("test-ca\n", encoding="utf-8")
        bin_dir = temp / "bin"
        bin_dir.mkdir()
        write_executable(
            bin_dir / "psql",
            """#!/usr/bin/env python3
import os
import pathlib
import sys

calls_path = pathlib.Path(os.environ["PSQL_CALLS_FILE"])
calls = int(calls_path.read_text(encoding="utf-8")) if calls_path.exists() else 0
calls_path.write_text(str(calls + 1), encoding="utf-8")
if os.environ.get("PSQL_FAIL") == "1":
    raise SystemExit(1)
query = sys.argv[sys.argv.index("--command") + 1]
if "to_regclass" in query:
    print("t" if os.environ["REALM_TABLE_EXISTS"] == "1" else "f")
elif "name = 'master'" in query:
    print("t" if os.environ["MASTER_REALM_EXISTS"] == "1" else "f")
else:
    raise SystemExit(2)
""",
        )
        write_executable(bin_dir / "sleep", "#!/usr/bin/env bash\nexit 0\n")
        env = os.environ.copy()
        env.update(
            {
                "PATH": f"{bin_dir}{os.pathsep}{env['PATH']}",
                "KEYCLOAK_DATABASE_CERT_DIR": str(cert_dir),
                "REALM_TABLE_EXISTS": "1" if realm_table_exists else "0",
                "MASTER_REALM_EXISTS": "1" if master_realm_exists else "0",
                "PSQL_FAIL": "1" if query_fails else "0",
                "PSQL_CALLS_FILE": str(temp / "psql-calls"),
            }
        )
        result = subprocess.run(
            ["bash", str(script)], capture_output=True, text=True, check=False, env=env, timeout=20
        )
        calls = (temp / "psql-calls").read_text(encoding="utf-8") if (temp / "psql-calls").exists() else "0"
        return f"{result.returncode}\n{result.stdout}{result.stderr}\npsql_calls={calls}"


def test_missing_admin_credential_guard(helm: str) -> None:
    """Require a database guard before a missing credential can be replaced."""
    guarded = run_upgrade_render(
        helm,
        admin_password=None,
        dev_fixtures=True,
        admin_secret_exists=False,
        database_service_exists=True,
    )
    if guarded.returncode:
        raise RuntimeError(f"missing-credential upgrade render failed: {guarded.stderr}")
    documents = [doc for doc in yaml.safe_load_all(guarded.stdout) if isinstance(doc, dict)]
    check_config = named_document(documents, "ConfigMap", "keycloak-admin-credential-check")
    assert "check-keycloak-master-realm.sh" in check_config["data"]
    check_job = named_document(documents, "Job", "keycloak-admin-credential-check")
    assert check_job["metadata"]["annotations"]["helm.sh/hook"] == "pre-upgrade"
    check_pod = check_job["spec"]["template"]["spec"]
    assert check_pod["serviceAccountName"] == "keycloak-database"
    assert check_pod["automountServiceAccountToken"] is False

    persisted_db_without_service = run_upgrade_render(
        helm,
        admin_password=None,
        dev_fixtures=True,
        admin_secret_exists=False,
        database_service_exists=False,
        database_pvc_exists=True,
    )
    if persisted_db_without_service.returncode == 0:
        raise AssertionError("upgrade unexpectedly rendered without the database Service")
    if "keycloak-database Service is missing" not in persisted_db_without_service.stderr:
        raise AssertionError(
            "missing database Service did not fail with a recovery instruction: "
            f"{persisted_db_without_service.stderr}"
        )

    fresh_install_retry = run_upgrade_render(
        helm,
        admin_password=None,
        dev_fixtures=True,
        admin_secret_exists=False,
        database_service_exists=False,
    )
    if fresh_install_retry.returncode:
        raise RuntimeError(f"first-install retry render failed: {fresh_install_retry.stderr}")
    retry_docs = [doc for doc in yaml.safe_load_all(fresh_install_retry.stdout) if isinstance(doc, dict)]
    assert not any(doc.get("metadata", {}).get("name") == "keycloak-admin-credential-check" for doc in retry_docs)

    empty_database = run_master_realm_check(realm_table_exists=False, master_realm_exists=False)
    assert empty_database.startswith("0\n") and "allowing first-install retry" in empty_database
    no_master_realm = run_master_realm_check(realm_table_exists=True, master_realm_exists=False)
    assert no_master_realm.startswith("0\n") and "allowing first-install retry" in no_master_realm
    existing_master_realm = run_master_realm_check(realm_table_exists=True, master_realm_exists=True)
    assert existing_master_realm.startswith("1\n") and "master realm exists" in existing_master_realm
    unknown_database = run_master_realm_check(realm_table_exists=False, master_realm_exists=False, query_fails=True)
    assert unknown_database.startswith("1\n") and "refusing to publish" in unknown_database
    assert "psql_calls=24" in unknown_database, "the database check should exhaust its configured attempts"


def write_executable(path: pathlib.Path, content: str) -> None:
    """Write a test double and mark it executable for the hook subprocess."""
    path.write_text(content, encoding="utf-8")
    path.chmod(0o755)


def run_rotation_script(*, mode: str, new_password: str) -> tuple[bool, str]:
    """Run the rotation hook against fake Keycloak HTTP and kubectl commands."""
    with tempfile.TemporaryDirectory(prefix="osac-keycloak-rotation-") as temp_dir:
        temp = pathlib.Path(temp_dir)
        current_password = secrets.token_urlsafe(32)
        current_token = secrets.token_urlsafe(32)
        new_token = secrets.token_urlsafe(32)
        bin_dir = temp / "bin"
        bin_dir.mkdir()
        reset_capture = temp / "reset.json"
        patch_capture = temp / "patch.json"
        delete_capture = temp / "delete.txt"

        write_executable(
            bin_dir / "curl",
            """#!/usr/bin/env python3
import json
import os
import pathlib
import sys

args = sys.argv[1:]
if "--cacert" not in args or args[args.index("--cacert") + 1] != "/etc/keycloak/ca/ca.crt":
    raise SystemExit(91)
if "-k" in args or "--insecure" in args:
    raise SystemExit(92)
url = next((arg for arg in args if arg.startswith("https://")), "")
if "/protocol/openid-connect/token" in url:
    passwords = [arg.removeprefix("password=") for arg in args if arg.startswith("password=")]
    password = passwords[-1] if passwords else ""
    mode = os.environ["ROTATION_MODE"]
    valid = (
        password == os.environ["CURRENT_ADMIN_PASSWORD"]
        if mode == "normal"
        else password == os.environ["NEW_ADMIN_PASSWORD"]
    )
    if not valid:
        raise SystemExit(22)
    token = (
        os.environ["CURRENT_ADMIN_TOKEN"]
        if password == os.environ["CURRENT_ADMIN_PASSWORD"]
        else os.environ["NEW_ADMIN_TOKEN"]
    )
    print(json.dumps({"access_token": token}))
elif "/admin/realms/master/users" in url and "reset-password" not in url:
    print(json.dumps([{"id": "admin-id", "username": "admin"}]))
elif "reset-password" in url:
    payload = args[args.index("-d") + 1]
    pathlib.Path(os.environ["RESET_CAPTURE"]).write_text(payload, encoding="utf-8")
elif "/realms/master" in url:
    pass
else:
    raise SystemExit(93)
""",
        )
        write_executable(
            bin_dir / "oc",
            """#!/usr/bin/env python3
import os
import pathlib
import sys

args = sys.argv[1:]
if args[:2] == ["patch", "secret"]:
    pathlib.Path(os.environ["PATCH_CAPTURE"]).write_text(args[args.index("-p") + 1], encoding="utf-8")
elif args[:2] == ["delete", "secret"]:
    pathlib.Path(os.environ["DELETE_CAPTURE"]).write_text(" ".join(args), encoding="utf-8")
else:
    raise SystemExit(94)
""",
        )
        write_executable(bin_dir / "sleep", "#!/usr/bin/env bash\nexit 0\n")

        env = os.environ.copy()
        env.update(
            {
                "PATH": f"{bin_dir}{os.pathsep}{env['PATH']}",
                "CURRENT_ADMIN_USERNAME": "admin",
                "CURRENT_ADMIN_PASSWORD": current_password,
                "NEW_ADMIN_PASSWORD": new_password,
                "CURRENT_ADMIN_TOKEN": current_token,
                "NEW_ADMIN_TOKEN": new_token,
                "KEYCLOAK_URL": "https://keycloak:443",
                "ROTATION_MODE": mode,
                "RESET_CAPTURE": str(reset_capture),
                "PATCH_CAPTURE": str(patch_capture),
                "DELETE_CAPTURE": str(delete_capture),
            }
        )
        result = subprocess.run(
            ["bash", str(ROTATION_SCRIPT)], capture_output=True, text=True, check=False, env=env, timeout=20
        )
        if result.returncode:
            raise AssertionError(f"rotation script failed: {result.stderr}")
        patch = json.loads(patch_capture.read_text(encoding="utf-8"))
        patched_password = base64.b64decode(patch["data"]["admin-password"]).decode()
        assert patched_password == new_password
        assert "keycloak-admin-password-rotation" in delete_capture.read_text(encoding="utf-8")
        reset = reset_capture.exists()
        if reset:
            reset_payload = json.loads(reset_capture.read_text(encoding="utf-8"))
            assert reset_payload["value"] == new_password
            assert reset_payload["type"] == "password"
            assert reset_payload["temporary"] is False
        return reset, result.stdout


def test_rotation_script() -> None:
    """Check password rotation and safe recovery after an already-rotated retry."""
    new_password = f'{secrets.token_urlsafe(16)} "quoted" \\ password'
    reset, output = run_rotation_script(mode="normal", new_password=new_password)
    assert reset, "the script must reset an account authenticated with the current password"
    assert "rotation completed" in output

    reset, _ = run_rotation_script(mode="already-rotated", new_password=new_password)
    assert not reset, "retries must not reset the password twice"


def main() -> None:
    """Run Keycloak admin credential render and hook contracts."""
    helm = os.environ.get("HELM_BIN", "helm")
    if shutil.which(helm) is None:
        raise RuntimeError("helm executable is required for the Keycloak admin rotation contract")
    test_upgrade_render(helm)
    test_missing_admin_credential_guard(helm)
    test_rotation_script()
    print("Keycloak admin password rotation contract passed.")


if __name__ == "__main__":
    main()
