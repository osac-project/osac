#!/usr/bin/env python3
"""Test the Keycloak MCP reconciliation contract against a local fake Admin API."""

from __future__ import annotations

import base64
import importlib.util
import json
import os
import pathlib
import shutil
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

INSTALLER = pathlib.Path(__file__).resolve().parents[1]
RECONCILER_PATH = INSTALLER / "charts/osac-infra/files/hooks/reconcile_mcp_exchange_client.py"
SPEC = importlib.util.spec_from_file_location("mcp_reconciler", RECONCILER_PATH)
assert SPEC is not None and SPEC.loader is not None
RECONCILER = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(RECONCILER)
PREPARATION_PATH = INSTALLER / "scripts/prepare-mcp-scope-regression.py"
PREPARATION_SPEC = importlib.util.spec_from_file_location("mcp_scope_preparation", PREPARATION_PATH)
assert PREPARATION_SPEC is not None and PREPARATION_SPEC.loader is not None
PREPARATION = importlib.util.module_from_spec(PREPARATION_SPEC)
PREPARATION_SPEC.loader.exec_module(PREPARATION)

API_CLIENT_IDS = (
    "osac-cli",
    "osac-ui",
    "osac-controller",
    "osac-admin",
    "osac-ui-backend",
    "osac-csi-driver",
    "osac-mcp-client",
)
KEYCLOAK_SECRET_GET_COMMAND = (
    "get secret keycloak-client-secrets -n keycloak "
    "-o jsonpath=resourceVersion={.metadata.resourceVersion} "
    "osac-mcp-exchange={.data.osac-mcp-exchange}"
)


class FakeKeycloak(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self) -> None:
        super().__init__(("127.0.0.1", 0), FakeKeycloakHandler)
        self.scopes: list[dict[str, Any]] = []
        self.builtin_scopes: list[dict[str, Any]] = [{"id": "scope-kc-admin-api", "name": "kc-admin-api"}]
        self.clients: list[dict[str, Any]] = [
            {
                "id": "exchange-client-id",
                "clientId": "https://mcp.example.test/",
                "defaultClientScopeIds": [],
                "optionalClientScopeIds": [],
            }
        ] + [
            {"id": f"{client_id}-id", "clientId": client_id, "defaultClientScopeIds": [], "optionalClientScopeIds": []}
            for client_id in API_CLIENT_IDS
        ]
        self.fail_scope_assignment: str | None = None
        self.scope_creates = 0
        self.scope_updates = 0
        self.mapper_creates = 0
        self.mapper_deletes = 0
        self.client_creates = 0
        self.scope_assignment_puts = 0
        self.optional_scope_deletes = 0


class FakeKeycloakHandler(BaseHTTPRequestHandler):
    def log_message(self, _format: str, *_args: Any) -> None:  # noqa: ANN401
        return

    @property
    def state(self) -> FakeKeycloak:
        return self.server  # type: ignore[return-value]

    def _body(self) -> dict[str, Any]:
        length = int(self.headers.get("Content-Length", "0"))
        return json.loads(self.rfile.read(length)) if length else {}

    def _reply(self, status: int, payload: Any = None) -> None:  # noqa: ANN401
        body = json.dumps(payload).encode() if payload is not None else b""
        self.send_response(status)
        if body:
            self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if body:
            self.wfile.write(body)

    def do_POST(self) -> None:
        path = urlsplit(self.path).path
        if path == "/realms/master/protocol/openid-connect/token":
            length = int(self.headers.get("Content-Length", "0"))
            form = parse_qs(self.rfile.read(length).decode())
            if form.get("username") != ["admin"] or form.get("password") != ["password"]:
                self._reply(401, {"error": "unauthorized"})
                return
            self._reply(200, {"access_token": "fake-admin-token"})
            return

        payload = self._body()
        if path == "/admin/realms/osac/client-scopes":
            self.state.scope_creates += 1
            scope = dict(payload, id="scope-osac-api", protocolMappers=[])
            self.state.scopes.append(scope)
            self._reply(201)
        elif path == "/admin/realms/osac/client-scopes/scope-osac-api/protocol-mappers/models":
            self.state.mapper_creates += 1
            self.state.scopes[0]["protocolMappers"].append(dict(payload, id="audience-mapper"))
            self._reply(201)
        elif path == "/admin/realms/osac/clients":
            self.state.client_creates += 1
            self.state.clients.append(
                dict(payload, id="new-exchange-client", defaultClientScopeIds=[], optionalClientScopeIds=[])
            )
            self._reply(201)
        else:
            self._reply(404)

    def do_GET(self) -> None:
        parsed = urlsplit(self.path)
        path = parsed.path
        parts = path.strip("/").split("/")
        if path == "/admin/realms/osac/client-scopes":
            self._reply(200, self.state.scopes + self.state.builtin_scopes)
        elif len(parts) == 7 and parts[3] == "client-scopes" and parts[5:] == ["protocol-mappers", "models"]:
            scope = next(
                (item for item in self.state.scopes + self.state.builtin_scopes if item.get("id") == parts[4]), None
            )
            self._reply(200, scope.get("protocolMappers", []) if scope else [])
        elif path == "/admin/realms/osac/clients":
            client_id = parse_qs(parsed.query).get("clientId", [""])[0]
            clients = [item for item in self.state.clients if item.get("clientId") == client_id]
            self._reply(200, clients)
        elif len(parts) == 6 and parts[3] == "clients" and parts[5:] == ["default-client-scopes"]:
            client = next((item for item in self.state.clients if item.get("id") == parts[4]), None)
            scope_ids = client.get("defaultClientScopeIds", []) if client else []
            scopes = [item for item in self.state.scopes + self.state.builtin_scopes if item.get("id") in scope_ids]
            self._reply(200, scopes)
        elif len(parts) == 6 and parts[3] == "clients" and parts[5:] == ["optional-client-scopes"]:
            client = next((item for item in self.state.clients if item.get("id") == parts[4]), None)
            scope_ids = client.get("optionalClientScopeIds", []) if client else []
            scopes = [item for item in self.state.scopes + self.state.builtin_scopes if item.get("id") in scope_ids]
            self._reply(200, scopes)
        else:
            self._reply(404)

    def do_PUT(self) -> None:
        path = urlsplit(self.path).path
        parts = path.strip("/").split("/")
        payload = self._body()
        if len(parts) == 5 and parts[3] == "client-scopes":
            scope = next((item for item in self.state.scopes if item.get("id") == parts[4]), None)
            if scope:
                scope.update(payload)
                self.state.scope_updates += 1
                self._reply(204)
            else:
                self._reply(404)
        elif len(parts) == 8 and parts[3] == "client-scopes" and parts[5:7] == ["protocol-mappers", "models"]:
            scope = next((item for item in self.state.scopes if item.get("id") == parts[4]), None)
            if scope:
                scope["protocolMappers"] = [
                    dict(payload) if item.get("id") == parts[7] else item for item in scope["protocolMappers"]
                ]
                self._reply(204)
            else:
                self._reply(404)
        elif len(parts) == 5 and parts[3] == "clients":
            client = next((item for item in self.state.clients if item.get("id") == parts[4]), None)
            if client:
                client.update(payload)
                self._reply(204)
            else:
                self._reply(404)
        elif len(parts) == 7 and parts[3] == "clients" and parts[5] == "default-client-scopes":
            client = next((item for item in self.state.clients if item.get("id") == parts[4]), None)
            if client:
                self.state.scope_assignment_puts += 1
            if client and client.get("clientId") == self.state.fail_scope_assignment:
                self._reply(403, {"error": "forbidden"})
                return
            if client and parts[6] not in client["defaultClientScopeIds"]:
                client["defaultClientScopeIds"].append(parts[6])
            self._reply(204 if client else 404)
        else:
            self._reply(404)

    def do_DELETE(self) -> None:
        path = urlsplit(self.path).path
        parts = path.strip("/").split("/")
        if len(parts) == 8 and parts[3] == "client-scopes" and parts[5:7] == ["protocol-mappers", "models"]:
            scope = next((item for item in self.state.scopes if item.get("id") == parts[4]), None)
            if scope:
                before = len(scope["protocolMappers"])
                scope["protocolMappers"] = [item for item in scope["protocolMappers"] if item.get("id") != parts[7]]
                self.state.mapper_deletes += before - len(scope["protocolMappers"])
                self._reply(204)
            else:
                self._reply(404)
        elif len(parts) == 7 and parts[3] == "clients" and parts[5] == "optional-client-scopes":
            client = next((item for item in self.state.clients if item.get("id") == parts[4]), None)
            if client and parts[6] in client["optionalClientScopeIds"]:
                client["optionalClientScopeIds"].remove(parts[6])
                self.state.optional_scope_deletes += 1
                self._reply(204)
            else:
                self._reply(404)
        else:
            self._reply(404)


class KeycloakReconciliationTest(unittest.TestCase):
    def start_keycloak(self, *, fail_scope_assignment: str | None = None) -> tuple[FakeKeycloak, str]:
        server = FakeKeycloak()
        server.fail_scope_assignment = fail_scope_assignment
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()

        def stop_server() -> None:
            server.shutdown()
            thread.join(timeout=5)
            server.server_close()

        self.addCleanup(stop_server)
        return server, f"http://127.0.0.1:{server.server_port}"

    def assert_api_clients_have_scope(self, server: FakeKeycloak) -> None:
        for client_id in API_CLIENT_IDS:
            client = next(item for item in server.clients if item["clientId"] == client_id)
            expected = ["scope-osac-api"]
            if client_id == "osac-controller":
                expected.append("scope-kc-admin-api")
            self.assertEqual(client["defaultClientScopeIds"], expected, client_id)

    def assert_controller_has_admin_scope(self, server: FakeKeycloak) -> None:
        controller = next(item for item in server.clients if item["clientId"] == "osac-controller")
        self.assertIn("scope-kc-admin-api", controller["defaultClientScopeIds"])

    def reconcile(self, keycloak_url: str, *, client_id: str = "https://mcp.example.test/") -> None:
        RECONCILER.reconcile(keycloak_url, "admin", "password", client_id, "exchange-secret")

    def test_missing_scope_and_mapper_are_created_and_exchange_client_requests_scope(self) -> None:
        server, keycloak_url = self.start_keycloak()

        self.reconcile(keycloak_url)
        self.reconcile(keycloak_url)

        self.assertEqual(server.scope_creates, 1)
        self.assertEqual(server.mapper_creates, 1)
        self.assertEqual(len(server.scopes), 1)
        self.assertEqual(len(server.scopes[0]["protocolMappers"]), 1)
        mapper = server.scopes[0]["protocolMappers"][0]
        self.assertEqual(mapper["name"], RECONCILER.AUDIENCE_MAPPER["name"])
        self.assertEqual(mapper["config"]["included.custom.audience"], "osac-api")
        self.assertEqual(server.clients[0]["defaultClientScopeIds"], ["scope-osac-api"])
        self.assert_api_clients_have_scope(server)
        self.assert_controller_has_admin_scope(server)

    def test_missing_exchange_client_is_created_and_assigned_scope(self) -> None:
        server, keycloak_url = self.start_keycloak()
        server.clients = [client for client in server.clients if client["clientId"] in API_CLIENT_IDS]

        self.reconcile(keycloak_url)

        self.assertEqual(server.client_creates, 1)
        exchange_client = next(item for item in server.clients if item["clientId"] == "https://mcp.example.test/")
        self.assertEqual(exchange_client["defaultClientScopeIds"], ["scope-osac-api"])
        self.assertEqual(exchange_client["clientAuthenticatorType"], "client-secret")
        self.assert_api_clients_have_scope(server)

    def test_missing_optional_api_clients_do_not_block_exchange_reconciliation(self) -> None:
        server, keycloak_url = self.start_keycloak()
        server.clients = [
            client
            for client in server.clients
            if client["clientId"] not in {"osac-csi-driver", "osac-mcp-client", "https://mcp.example.test/"}
        ]

        self.reconcile(keycloak_url)

        self.assertNotIn("osac-csi-driver", [client["clientId"] for client in server.clients])
        self.assertNotIn("osac-mcp-client", [client["clientId"] for client in server.clients])
        exchange_client = next(item for item in server.clients if item["clientId"] == "https://mcp.example.test/")
        self.assertEqual(exchange_client["defaultClientScopeIds"], ["scope-osac-api"])
        self.assertEqual(exchange_client["clientAuthenticatorType"], "client-secret")
        for client_id in API_CLIENT_IDS:
            if client_id in {"osac-csi-driver", "osac-mcp-client"}:
                continue
            client = next(item for item in server.clients if item["clientId"] == client_id)
            expected = ["scope-osac-api"]
            if client_id == "osac-controller":
                expected.append("scope-kc-admin-api")
            self.assertEqual(client["defaultClientScopeIds"], expected, client_id)

    def test_missing_first_party_clients_do_not_block_scope_only_upgrade(self) -> None:
        server, keycloak_url = self.start_keycloak()
        server.clients = [client for client in server.clients if client["clientId"] == "https://mcp.example.test/"]

        RECONCILER.reconcile(keycloak_url, "admin", "password", None, None)

        self.assertEqual(len(server.scopes), 1)
        self.assertEqual(len(server.scopes[0]["protocolMappers"]), 1)
        self.assertEqual(server.client_creates, 0)
        self.assertEqual([client["clientId"] for client in server.clients], ["https://mcp.example.test/"])

    def test_configured_exchange_client_assignment_remains_required(self) -> None:
        server, keycloak_url = self.start_keycloak()
        server.clients = [client for client in server.clients if client["clientId"] in API_CLIENT_IDS]

        with self.assertRaisesRegex(
            RECONCILER.KeycloakError, "Keycloak did not expose MCP exchange client 'https://mcp.example.test/'"
        ):
            RECONCILER.reconcile(keycloak_url, "admin", "password", "https://mcp.example.test/", None)

    def test_existing_exchange_client_authenticator_is_repaired(self) -> None:
        server, keycloak_url = self.start_keycloak()
        exchange_client = next(item for item in server.clients if item["clientId"] == "https://mcp.example.test/")
        exchange_client["clientAuthenticatorType"] = "client-jwt"
        exchange_client["bearerOnly"] = True
        exchange_client["secret"] = "stale-exchange-secret"

        self.reconcile(keycloak_url)

        self.assertEqual(exchange_client["clientAuthenticatorType"], "client-secret")
        self.assertIs(exchange_client["bearerOnly"], False)
        self.assertEqual(exchange_client["secret"], "exchange-secret")

    def test_scope_regression_preparation_can_resume_when_scope_is_absent(self) -> None:
        with (
            patch.object(PREPARATION.reconciler, "get_admin_token", return_value="token"),
            patch.object(PREPARATION.reconciler, "admin_request", return_value=[]),
        ):
            self.assertFalse(PREPARATION.remove_scope("https://keycloak.test", "admin", "password"))

    def test_scope_only_installation_restores_api_client_assignments(self) -> None:
        server, keycloak_url = self.start_keycloak()

        RECONCILER.reconcile(keycloak_url, "admin", "password")

        self.assertEqual(server.scope_creates, 1)
        self.assertEqual(server.clients[0]["defaultClientScopeIds"], [])
        self.assert_api_clients_have_scope(server)

    def test_existing_exchange_client_scope_is_repaired_without_credentials(self) -> None:
        server, keycloak_url = self.start_keycloak()
        exchange_client = next(item for item in server.clients if item["clientId"] == "https://mcp.example.test/")
        exchange_client["secret"] = "existing-exchange-secret"

        RECONCILER.reconcile(keycloak_url, "admin", "password", "https://mcp.example.test/", None)

        self.assertEqual(server.client_creates, 0)
        self.assertEqual(exchange_client["secret"], "existing-exchange-secret")
        self.assertEqual(exchange_client["defaultClientScopeIds"], ["scope-osac-api"])
        self.assert_api_clients_have_scope(server)

    def test_existing_scope_assignments_are_not_rewritten(self) -> None:
        server, keycloak_url = self.start_keycloak()

        self.reconcile(keycloak_url)
        self.reconcile(keycloak_url)

        self.assertEqual(server.scope_assignment_puts, len(API_CLIENT_IDS) + 2)

    def test_https_requires_a_configured_ca(self) -> None:
        with (
            patch.dict(os.environ, {"KEYCLOAK_CA_PATH": ""}),
            self.assertRaisesRegex(RECONCILER.KeycloakError, "KEYCLOAK_CA_PATH is required"),
        ):
            self.reconcile("https://keycloak:443")

    def test_existing_bundled_scope_mapper_is_not_duplicated(self) -> None:
        server, keycloak_url = self.start_keycloak()
        realm = json.loads((INSTALLER / "charts/osac-infra/files/realm.json").read_text(encoding="utf-8"))
        scope = next(item for item in realm["clientScopes"] if item["name"] == RECONCILER.SCOPE_NAME)
        scope["id"] = "scope-osac-api"
        server.scopes.append(scope)

        self.reconcile(keycloak_url)

        self.assertEqual(server.mapper_creates, 0)
        self.assertEqual(len(scope["protocolMappers"]), 1)
        self.assertEqual(scope["protocolMappers"][0]["name"], RECONCILER.AUDIENCE_MAPPER["name"])

    def test_keycloak_omitted_empty_scope_attributes_are_current(self) -> None:
        server, keycloak_url = self.start_keycloak()
        scope = {
            "id": "scope-osac-api",
            "name": RECONCILER.SCOPE_NAME,
            "protocol": "openid-connect",
            "attributes": {
                key: value for key, value in RECONCILER.SCOPE_ATTRIBUTES.items() if value
            },
            "protocolMappers": [dict(RECONCILER.AUDIENCE_MAPPER)],
        }
        server.scopes.append(scope)

        self.reconcile(keycloak_url)

        self.assertEqual(server.scope_updates, 0)
        self.assertEqual(server.mapper_creates, 0)

    def test_existing_incorrect_audience_mapper_is_repaired(self) -> None:
        server, keycloak_url = self.start_keycloak()
        server.scopes.append(
            {
                "id": "scope-osac-api",
                "name": "osac-api",
                "protocol": "openid-connect",
                "attributes": RECONCILER.SCOPE_ATTRIBUTES,
                "protocolMappers": [
                    {
                        "id": "audience-mapper",
                        "name": RECONCILER.AUDIENCE_MAPPER["name"],
                        "protocol": "openid-connect",
                        "protocolMapper": "oidc-audience-mapper",
                        "consentRequired": False,
                        "config": {"included.custom.audience": "wrong-audience"},
                    }
                ],
            }
        )

        self.reconcile(keycloak_url)

        self.assertEqual(server.mapper_creates, 0)
        self.assertEqual(server.scopes[0]["protocolMappers"][0]["config"]["included.custom.audience"], "osac-api")
        self.assert_api_clients_have_scope(server)

    def test_wrong_protocol_audience_mapper_is_replaced(self) -> None:
        server, keycloak_url = self.start_keycloak()
        server.scopes.append(
            {
                "id": "scope-osac-api",
                "name": "osac-api",
                "protocol": "openid-connect",
                "attributes": RECONCILER.SCOPE_ATTRIBUTES,
                "protocolMappers": [
                    {
                        "id": "audience-mapper",
                        "name": RECONCILER.AUDIENCE_MAPPER["name"],
                        "protocol": "saml",
                        "protocolMapper": "saml-audience-mapper",
                        "consentRequired": False,
                        "config": {"included.custom.audience": "osac-api"},
                    }
                ],
            }
        )

        self.reconcile(keycloak_url)

        self.assertEqual(server.mapper_deletes, 1)
        self.assertEqual(server.mapper_creates, 1)
        mapper = server.scopes[0]["protocolMappers"][0]
        self.assertEqual(mapper["protocol"], "openid-connect")
        self.assertEqual(mapper["protocolMapper"], "oidc-audience-mapper")
        self.assertEqual(mapper["config"]["included.custom.audience"], "osac-api")
        self.assert_api_clients_have_scope(server)

    def test_optional_scope_assignment_is_promoted_to_default(self) -> None:
        server, keycloak_url = self.start_keycloak()
        self.reconcile(keycloak_url)
        scope_id = server.scopes[0]["id"]
        osac_cli = next(client for client in server.clients if client["clientId"] == "osac-cli")
        osac_cli["defaultClientScopeIds"] = []
        osac_cli["optionalClientScopeIds"] = [scope_id]

        self.reconcile(keycloak_url)

        self.assertEqual(server.optional_scope_deletes, 1)
        self.assertEqual(osac_cli["optionalClientScopeIds"], [])
        self.assertEqual(osac_cli["defaultClientScopeIds"], [scope_id])

    def test_optional_admin_scope_assignment_is_promoted_to_default(self) -> None:
        server, keycloak_url = self.start_keycloak()
        self.reconcile(keycloak_url)
        controller = next(client for client in server.clients if client["clientId"] == "osac-controller")
        controller["defaultClientScopeIds"].remove("scope-kc-admin-api")
        controller["optionalClientScopeIds"] = ["scope-kc-admin-api"]

        self.reconcile(keycloak_url)

        self.assertEqual(server.optional_scope_deletes, 1)
        self.assertEqual(controller["optionalClientScopeIds"], [])
        self.assertIn("scope-kc-admin-api", controller["defaultClientScopeIds"])

    def test_existing_incorrect_scope_is_repaired(self) -> None:
        server, keycloak_url = self.start_keycloak()
        server.scopes.append(
            {
                "id": "scope-osac-api",
                "name": "osac-api",
                "protocol": "saml",
                "attributes": {"display.on.consent.screen": "true"},
                "protocolMappers": [],
            }
        )

        self.reconcile(keycloak_url)

        self.assertEqual(server.scopes[0]["id"], "scope-osac-api")
        self.assertEqual(server.scopes[0]["protocol"], "openid-connect")
        self.assertEqual(server.scopes[0]["attributes"], RECONCILER.SCOPE_ATTRIBUTES)
        self.assert_api_clients_have_scope(server)

    def test_assignment_failure_is_actionable(self) -> None:
        _, keycloak_url = self.start_keycloak(fail_scope_assignment="https://mcp.example.test/")

        with self.assertRaisesRegex(
            RECONCILER.KeycloakError, "could not assign osac-api.*MCP exchange client.*HTTP 403"
        ):
            self.reconcile(keycloak_url)

    def test_keycloak_chart_embeds_and_runs_the_reconciler(self) -> None:
        template = (INSTALLER / "charts/osac-infra/templates/keycloak/resources.yaml").read_text(encoding="utf-8")
        self.assertIn('.Files.Get "files/hooks/reconcile_mcp_exchange_client.py"', template)
        self.assertIn('command: ["python3", "/mcp-reconciler/reconcile_mcp_exchange_client.py"]', template)
        self.assertIn("python3 /mcp-reconciler/reconcile_mcp_exchange_client.py", template)
        self.assertIn("{{- if not .Values.keycloak.devFixtures.enabled }}", template)

    def run_credential_copy_hook(self, mcp_resource_url: str) -> str:
        with tempfile.TemporaryDirectory() as temporary_directory:
            temporary_path = pathlib.Path(temporary_directory)
            command_log = temporary_path / "oc.log"
            fake_oc = temporary_path / "oc"
            fake_oc.write_text(
                """#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "$OC_LOG"
if [[ "$1" == "get" ]]; then
    for argument in "$@"; do
        case "$argument" in
            *osac-ui-backend*) printf 'dWktY2xpZW50LXNlY3JldA=='; exit 0;;
            *osac-mcp-exchange*) printf 'bWNwLWNsaWVudC1zZWNyZXQ='; exit 0;;
        esac
    done
fi
if [[ "$1" == "create" ]]; then
    printf 'rendered-secret'
fi
if [[ "$1" == "apply" ]]; then
    cat >/dev/null
fi
""",
                encoding="utf-8",
            )
            fake_oc.chmod(0o755)
            environment = os.environ.copy()
            environment.update(
                {
                    "PATH": f"{temporary_path}:{environment['PATH']}",
                    "OC_LOG": str(command_log),
                    "OSAC_NAMESPACE": "osac",
                    "MCP_RESOURCE_URL": mcp_resource_url,
                }
            )
            hook_path = INSTALLER / "charts/osac-infra/files/hooks/create-ui-backend-credentials.sh"
            result = subprocess.run(
                ["bash", str(hook_path)], check=False, capture_output=True, text=True, env=environment
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            return command_log.read_text(encoding="utf-8")

    def test_credential_copy_skips_unconfigured_mcp_exchange_client(self) -> None:
        command_log = self.run_credential_copy_hook("")

        self.assertEqual(command_log.count("get secret keycloak-client-secrets"), 1)
        self.assertNotIn("osac-mcp-exchange-credentials", command_log)

    def test_credential_copy_updates_configured_mcp_exchange_client(self) -> None:
        command_log = self.run_credential_copy_hook("https://mcp.example.test/")

        self.assertEqual(command_log.count("get secret keycloak-client-secrets"), 2)
        self.assertIn("create secret generic osac-mcp-exchange-credentials", command_log)

    def run_realm_secret_resolver(self, *, mcp_enabled: bool, existing_secret: bool) -> str:
        with tempfile.TemporaryDirectory() as temporary_directory:
            temporary_path = pathlib.Path(temporary_directory)
            command_log = temporary_path / "oc.log"
            resolved_realm = temporary_path / "realm.json"
            fake_oc = temporary_path / "oc"
            fake_oc.write_text(
                """#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "$OC_LOG"
if [[ "$1" == "get" ]]; then
    has_jsonpath=false
    for argument in "$@"; do
        if [[ "$argument" == "-o" || "$argument" == -o* ]]; then
            has_jsonpath=true
        fi
    done
    if [[ "$has_jsonpath" == false ]]; then
        if [[ "$EXISTING_SECRET" == "true" ]]; then
            exit 0
        fi
        exit 1
    fi
    for argument in "$@"; do
        case "$argument" in
            *osac-aap-secret-reader*) printf '1|%s' "$(printf 'aap-reader-secret' | base64)"; exit 0;;
            *osac-controller*) printf '%s' "$(printf 'controller-secret' | base64)"; exit 0;;
            *osac-admin*) printf '%s' "$(printf 'admin-secret' | base64)"; exit 0;;
            *osac-csi-driver*) printf '%s' "$(printf 'csi-driver-secret' | base64)"; exit 0;;
            *osac-ui-backend*) printf '%s' "$(printf 'ui-backend-secret' | base64)"; exit 0;;
            *osac-notifications*) printf '%s' "$(printf 'notifications-secret' | base64)"; exit 0;;
            *osac-mcp-exchange*) exit 0;;
        esac
    done
fi
if [[ "$1" == "create" ]]; then
    keys=()
    for argument in "$@"; do
        if [[ "$argument" == --from-literal=* ]]; then
            key="${argument#--from-literal=}"
            key="${key%%=*}"
            for existing_key in ${keys[@]+"${keys[@]}"}; do
                if [[ "$existing_key" == "$key" ]]; then
                    echo "error: cannot add key ${key}, another key by that name already exists" >&2
                    exit 1
                fi
            done
            keys+=("$key")
        fi
    done
fi
exit 0
""",
                encoding="utf-8",
            )
            fake_oc.chmod(0o755)
            environment = os.environ.copy()
            environment.update(
                {
                    "PATH": f"{temporary_path}:{environment['PATH']}",
                    "OC_LOG": str(command_log),
                    "EXISTING_SECRET": "true" if existing_secret else "false",
                    "MCP_ENABLED": "true" if mcp_enabled else "false",
                    "REALM_RAW_PATH": str(INSTALLER / "charts/osac-infra/files/realm.json"),
                    "REALM_OUTPUT_PATH": str(resolved_realm),
                    "REALM_ADMIN_USERNAME": "admin",
                    "REALM_ADMIN_PASSWORD": "admin",
                    "OSAC_UI_URL": "http://ui.osac.localhost:8080",
                }
            )
            hook_path = INSTALLER / "charts/osac-infra/files/hooks/resolve-realm-secrets.sh"
            result = subprocess.run(
                ["bash", str(hook_path)], check=False, capture_output=True, text=True, env=environment
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertTrue(resolved_realm.is_file())
            return command_log.read_text(encoding="utf-8")

    def test_realm_secret_resolver_creates_unique_keys_for_enabled_mcp(self) -> None:
        command_log = self.run_realm_secret_resolver(mcp_enabled=True, existing_secret=False)

        self.assertEqual(command_log.count("--from-literal=osac-ui-backend="), 1)
        self.assertIn("osac-mcp-exchange", command_log)

    def test_realm_secret_resolver_omits_mcp_exchange_when_disabled(self) -> None:
        command_log = self.run_realm_secret_resolver(mcp_enabled=False, existing_secret=False)

        self.assertNotIn("osac-mcp-exchange", command_log)

    def test_realm_secret_resolver_upgrade_omits_mcp_exchange_when_disabled(self) -> None:
        command_log = self.run_realm_secret_resolver(mcp_enabled=False, existing_secret=True)

        self.assertNotIn("osac-mcp-exchange", command_log)

    def test_realm_secret_resolver_upgrade_repairs_mcp_exchange_when_enabled(self) -> None:
        command_log = self.run_realm_secret_resolver(mcp_enabled=True, existing_secret=True)

        self.assertIn("osac-mcp-exchange", command_log)
        self.assertIn("patch secret keycloak-client-secrets", command_log)

    def run_keycloak_wait_hook(self, existing_key: str, *, simulate_conflict: bool = False) -> tuple[str, str | None]:
        with tempfile.TemporaryDirectory() as temporary_directory:
            temporary_path = pathlib.Path(temporary_directory)
            command_log = temporary_path / "oc.log"
            patch_log = temporary_path / "patch.json"
            resource_version_log = temporary_path / "resource-version"
            get_count_log = temporary_path / "get-count"
            patch_count_log = temporary_path / "patch-count"
            current_key_log = temporary_path / "current-key"
            resource_version_log.write_text("1\n", encoding="utf-8")
            get_count_log.write_text("0\n", encoding="utf-8")
            patch_count_log.write_text("0\n", encoding="utf-8")
            current_key_log.write_text(existing_key, encoding="utf-8")
            fake_oc = temporary_path / "oc"
            fake_oc.write_text(
                """#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == "wait" ]]; then
    printf '%s\\n' "$*" >> "$OC_LOG"
    exit 0
fi
if [[ "$1" == "get" && "$*" == *osac-mcp-exchange* ]]; then
    get_count="$(( $(cat "$GET_COUNT_LOG") + 1 ))"
    printf '%s\\n' "$get_count" > "$GET_COUNT_LOG"
    printf '%s\\n' "$*" >> "$OC_LOG"
    printf 'resourceVersion=%s osac-mcp-exchange=%s' \\
        "$(cat "$RESOURCE_VERSION_LOG")" "$(cat "$CURRENT_KEY_LOG")"
    exit 0
fi
if [[ "$1" == "patch" ]]; then
    patch_count="$(( $(cat "$PATCH_COUNT_LOG") + 1 ))"
    printf '%s\\n' "$patch_count" > "$PATCH_COUNT_LOG"
    printf '%s\\n' "patch secret keycloak-client-secrets" >> "$OC_LOG"
    while (($#)); do
        if [[ "$1" == "-p" ]]; then
            printf '%s' "$2" > "$PATCH_LOG"
            break
        fi
        shift
    done
    if [[ "$SIMULATE_CONFLICT" == "true" && "$patch_count" == "1" ]]; then
        printf '2\\n' > "$RESOURCE_VERSION_LOG"
        printf 'Y29uY3VycmVudA==' > "$CURRENT_KEY_LOG"
        echo 'Error from server (Conflict)' >&2
        exit 1
    fi
    printf '2\\n' > "$RESOURCE_VERSION_LOG"
    exit 0
fi
printf '%s\\n' "$*" >> "$OC_LOG"
""",
                encoding="utf-8",
            )
            fake_oc.chmod(0o755)
            environment = os.environ.copy()
            environment.update(
                {
                    "PATH": f"{temporary_path}:{environment['PATH']}",
                    "OC_LOG": str(command_log),
                    "PATCH_LOG": str(patch_log),
                    "RESOURCE_VERSION_LOG": str(resource_version_log),
                    "GET_COUNT_LOG": str(get_count_log),
                    "PATCH_COUNT_LOG": str(patch_count_log),
                    "CURRENT_KEY_LOG": str(current_key_log),
                    "SIMULATE_CONFLICT": "true" if simulate_conflict else "false",
                }
            )
            hook_path = INSTALLER / "charts/osac-infra/files/hooks/wait-keycloak.sh"
            result = subprocess.run(
                ["bash", str(hook_path)], check=False, capture_output=True, text=True, env=environment
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            patch_payload = patch_log.read_text(encoding="utf-8") if patch_log.exists() else None
            return command_log.read_text(encoding="utf-8"), patch_payload

    def test_keycloak_wait_hook_repairs_missing_exchange_secret(self) -> None:
        command_log, patch_payload = self.run_keycloak_wait_hook("")

        self.assertEqual(
            command_log.splitlines(),
            [
                "wait --for=condition=Available deploy/keycloak-service -n keycloak --timeout=600s",
                KEYCLOAK_SECRET_GET_COMMAND,
                "patch secret keycloak-client-secrets",
            ],
        )
        assert patch_payload is not None
        patch = json.loads(patch_payload)
        self.assertEqual(patch["metadata"]["resourceVersion"], "1")
        encoded_secret = patch["data"]["osac-mcp-exchange"]
        self.assertRegex(encoded_secret, r"^[A-Za-z0-9+/]+={0,2}$")
        self.assertTrue(base64.b64decode(encoded_secret, validate=True))

    def test_keycloak_wait_hook_preserves_existing_exchange_secret(self) -> None:
        command_log, patch_payload = self.run_keycloak_wait_hook("ZXhpc3Rpbmc=")

        self.assertEqual(
            command_log.splitlines(),
            [
                "wait --for=condition=Available deploy/keycloak-service -n keycloak --timeout=600s",
                KEYCLOAK_SECRET_GET_COMMAND,
            ],
        )
        self.assertIsNone(patch_payload)

    def test_keycloak_wait_hook_retries_after_concurrent_exchange_secret_repair(self) -> None:
        command_log, patch_payload = self.run_keycloak_wait_hook("", simulate_conflict=True)

        self.assertEqual(
            command_log.splitlines(),
            [
                "wait --for=condition=Available deploy/keycloak-service -n keycloak --timeout=600s",
                KEYCLOAK_SECRET_GET_COMMAND,
                "patch secret keycloak-client-secrets",
                KEYCLOAK_SECRET_GET_COMMAND,
            ],
        )
        assert patch_payload is not None
        patch = json.loads(patch_payload)
        self.assertEqual(patch["metadata"]["resourceVersion"], "1")
        resolver = (INSTALLER / "charts/osac-infra/files/hooks/resolve-realm-secrets.sh").read_text(encoding="utf-8")
        self.assertIn("ensure-mcp-exchange-secret.sh", resolver)
        self.assertIn("ensure_mcp_exchange_secret", resolver)

    def test_chart_mounts_the_reconciler_and_orders_scope_before_client_assignment(self) -> None:
        if not shutil.which("helm"):
            self.skipTest("helm is required to render the chart contract")
        try:
            import yaml
        except ImportError:
            self.skipTest("PyYAML is required to inspect rendered chart resources")
        command = [
            "helm",
            "template",
            "osac-infra",
            str(INSTALLER / "charts/osac-infra"),
            "--values",
            str(INSTALLER / "values/dev/kind-infra.yaml"),
            "--values",
            str(INSTALLER / "values/dev/mcp.yaml"),
        ]

        def render_documents(extra_args: list[str] | None = None) -> list[dict[str, Any]]:
            rendered = subprocess.run([*command, *(extra_args or [])], check=False, capture_output=True, text=True)
            self.assertEqual(rendered.returncode, 0, rendered.stderr)
            return [doc for doc in yaml.safe_load_all(rendered.stdout) if isinstance(doc, dict)]

        documents = render_documents()
        hook_script = (INSTALLER / "charts/osac-infra/files/hooks/create-ui-backend-credentials.sh").read_text(
            encoding="utf-8"
        )
        self.assertNotIn("MCP_DEV_FIXTURES", hook_script)
        self.assertIn("osac-mcp-exchange-credentials", hook_script)
        self.assertTrue(
            any(
                doc.get("kind") == "Secret" and doc.get("metadata", {}).get("name") == "osac-mcp-exchange-credentials"
                for doc in documents
            )
        )
        config_map = next(
            doc
            for doc in documents
            if doc.get("kind") == "ConfigMap" and doc.get("metadata", {}).get("name") == "keycloak-mcp-reconciler"
        )
        init_config_map = next(
            doc
            for doc in documents
            if doc.get("kind") == "ConfigMap" and doc.get("metadata", {}).get("name") == "keycloak-init-scripts"
        )
        self.assertEqual(
            config_map["data"]["reconcile_mcp_exchange_client.py"], RECONCILER_PATH.read_text(encoding="utf-8")
        )
        self.assertIn("ensure_mcp_exchange_secret", init_config_map["data"]["ensure-mcp-exchange-secret.sh"])
        jobs = {doc.get("metadata", {}).get("name"): doc for doc in documents if doc.get("kind") == "Job"}
        self.assertNotIn("keycloak-reconcile-mcp-scope", jobs)
        password_job = jobs["keycloak-set-passwords"]
        self.assertEqual(password_job["metadata"]["annotations"]["helm.sh/hook-weight"], "16")
        password_config = next(
            doc
            for doc in documents
            if doc.get("kind") == "ConfigMap" and doc.get("metadata", {}).get("name") == "keycloak-password-setup"
        )
        password_script = password_config["data"]["set-passwords.sh"]
        curl_commands = [line.strip() for line in password_script.splitlines() if line.lstrip().startswith("curl ")]
        self.assertEqual(curl_commands, ['curl --cacert "${KEYCLOAK_CA_FILE}" "$@"'])
        for curl_command in curl_commands:
            self.assertNotRegex(curl_command, r"(^|\s)-k(\s|$)")
            self.assertNotIn("--insecure", curl_command)
        self.assertIn("python3 /mcp-reconciler/reconcile_mcp_exchange_client.py", password_script)
        self.assertEqual(password_job["spec"]["template"]["spec"]["automountServiceAccountToken"], False)
        self.assertIn("runAsNonRoot", password_job["spec"]["template"]["spec"]["securityContext"])
        password_container = password_job["spec"]["template"]["spec"]["containers"][0]
        self.assertIn("KEYCLOAK_CA_PATH", {item["name"] for item in password_container["env"]})
        self.assertIn("keycloak-ca", {item["name"] for item in password_container["volumeMounts"]})
        self.assertIn("mcp-reconciler", {item["name"] for item in password_container["volumeMounts"]})
        credential_job = jobs["osac-infra-create-ui-backend-creds"]
        credential_container = credential_job["spec"]["template"]["spec"]["containers"][0]
        credential_environment = {item["name"]: item["value"] for item in credential_container["env"]}
        self.assertEqual(credential_environment["MCP_RESOURCE_URL"], "https://mcp.osac.localhost:8443/")

        no_fixture_documents = render_documents(["--set", "keycloak.devFixtures.enabled=false"])
        self.assertTrue(
            any(
                doc.get("kind") == "Secret" and doc.get("metadata", {}).get("name") == "osac-mcp-exchange-credentials"
                for doc in no_fixture_documents
            )
        )
        no_fixture_jobs = {
            doc.get("metadata", {}).get("name"): doc for doc in no_fixture_documents if doc.get("kind") == "Job"
        }
        wait_job = no_fixture_jobs["osac-infra-wait-keycloak"]
        self.assertEqual(wait_job["metadata"]["annotations"]["helm.sh/hook-weight"], "15")
        wait_container = wait_job["spec"]["template"]["spec"]["containers"][0]
        self.assertEqual(wait_container["command"], ["/bin/bash", "/scripts/wait-keycloak.sh"])
        wait_secret_role = next(
            doc
            for doc in no_fixture_documents
            if doc.get("kind") == "Role"
            and doc.get("metadata", {}).get("name") == "osac-infra-wait-keycloak"
            and doc.get("metadata", {}).get("namespace") == "keycloak"
        )
        self.assertEqual(
            wait_secret_role["rules"],
            [
                {
                    "apiGroups": [""],
                    "resources": ["secrets"],
                    "resourceNames": ["keycloak-client-secrets"],
                    "verbs": ["get", "patch"],
                }
            ],
        )
        wait_secret_role_binding = next(
            doc
            for doc in no_fixture_documents
            if doc.get("kind") == "RoleBinding"
            and doc.get("metadata", {}).get("name") == "osac-infra-wait-keycloak"
            and doc.get("metadata", {}).get("namespace") == "keycloak"
        )
        self.assertEqual(wait_secret_role_binding["roleRef"]["kind"], "Role")
        self.assertEqual(
            wait_secret_role_binding["subjects"],
            [
                {
                    "kind": "ServiceAccount",
                    "name": "osac-infra-wait-keycloak",
                    "namespace": wait_job["metadata"]["namespace"],
                }
            ],
        )
        credential_job = no_fixture_jobs["osac-infra-create-ui-backend-creds"]
        credential_container = credential_job["spec"]["template"]["spec"]["containers"][0]
        credential_env = {item["name"] for item in credential_container["env"]}
        self.assertNotIn("MCP_DEV_FIXTURES", credential_env)
        credential_environment = {item["name"]: item["value"] for item in credential_container["env"]}
        self.assertEqual(credential_environment["MCP_RESOURCE_URL"], "https://mcp.osac.localhost:8443/")
        self.assertTrue(
            any(
                doc.get("kind") == "Job" and doc.get("metadata", {}).get("name") == "keycloak-reconcile-mcp-scope"
                for doc in no_fixture_documents
            )
        )
        scope_job = next(
            doc
            for doc in no_fixture_documents
            if doc.get("kind") == "Job" and doc.get("metadata", {}).get("name") == "keycloak-reconcile-mcp-scope"
        )
        self.assertEqual(scope_job["metadata"]["annotations"]["helm.sh/hook-weight"], "16")
        scope_pod = scope_job["spec"]["template"]["spec"]
        self.assertEqual(scope_pod["automountServiceAccountToken"], False)
        self.assertIn("runAsNonRoot", scope_pod["securityContext"])
        scope_container = scope_pod["containers"][0]
        local_process_probe = ["python3", "-c", "import os; os.kill(1, 0)"]
        self.assertEqual(scope_container["readinessProbe"]["exec"]["command"], local_process_probe)
        self.assertEqual(scope_container["livenessProbe"]["exec"]["command"], local_process_probe)
        scope_environment = {item["name"]: item for item in scope_container["env"]}
        self.assertIn("KEYCLOAK_CA_PATH", scope_environment)
        self.assertIn("MCP_RESOURCE_URL", scope_environment)
        self.assertIn("MCP_EXCHANGE_SECRET", scope_environment)
        self.assertEqual(
            scope_environment["MCP_EXCHANGE_SECRET"]["valueFrom"]["secretKeyRef"],
            {"name": "keycloak-client-secrets", "key": "osac-mcp-exchange"},
        )
        mcp_resource_url = scope_environment["MCP_RESOURCE_URL"]["value"]
        self.assertEqual(mcp_resource_url, "https://mcp.osac.localhost:8443/")
        unconfigured_documents = render_documents(
            [
                "--set",
                "keycloak.devFixtures.enabled=false",
                "--set",
                "global.mcp.enabled=false",
                "--set-string",
                "global.mcp.publicURL=",
                "--set-string",
                "global.mcp.exchangeClientID=",
            ]
        )
        unconfigured_job = next(
            doc
            for doc in unconfigured_documents
            if doc.get("kind") == "Job" and doc.get("metadata", {}).get("name") == "keycloak-reconcile-mcp-scope"
        )
        unconfigured_container = unconfigured_job["spec"]["template"]["spec"]["containers"][0]
        unconfigured_resource_url = next(
            item["value"] for item in unconfigured_container["env"] if item["name"] == "MCP_RESOURCE_URL"
        )
        self.assertEqual(unconfigured_resource_url, "")
        unconfigured_environment = {item["name"] for item in unconfigured_container["env"]}
        self.assertNotIn("MCP_EXCHANGE_SECRET", unconfigured_environment)
        self.assertFalse(
            any(
                doc.get("kind") == "Secret" and doc.get("metadata", {}).get("name") == "osac-mcp-exchange-credentials"
                for doc in unconfigured_documents
            )
        )
        unconfigured_credential_job = next(
            doc
            for doc in unconfigured_documents
            if doc.get("kind") == "Job" and doc.get("metadata", {}).get("name") == "osac-infra-create-ui-backend-creds"
        )
        unconfigured_credential_container = unconfigured_credential_job["spec"]["template"]["spec"]["containers"][0]
        unconfigured_credential_environment = {
            item["name"]: item["value"] for item in unconfigured_credential_container["env"]
        }
        self.assertNotIn("MCP_RESOURCE_URL", unconfigured_credential_environment)
        self.assertIn("keycloak-ca", {item["name"] for item in scope_container["volumeMounts"]})
        self.assertIn("keycloak-ca", {item["name"] for item in scope_pod["volumes"]})
        self.assertFalse(
            any(
                doc.get("kind") == "Job" and doc.get("metadata", {}).get("name") == "keycloak-set-passwords"
                for doc in no_fixture_documents
            )
        )


if __name__ == "__main__":
    unittest.main(verbosity=2)
