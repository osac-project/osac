from __future__ import annotations

import json
from unittest.mock import Mock

import pytest

from tests.e2e.core import keycloak_admin


def test_keycloak_admin_curl_calls_use_configured_ca(monkeypatch: pytest.MonkeyPatch) -> None:
    run = Mock(side_effect=[json.dumps({"access_token": "admin-token"}), "{}\n204"])
    monkeypatch.setattr(keycloak_admin, "run", run)

    token = keycloak_admin.get_admin_token(
        keycloak_url="https://keycloak.example.test",
        username="admin",
        password="password",
        ca_certificate="/tmp/osac-ca-bundle.pem",
    )
    status, _ = keycloak_admin.keycloak_admin_request(
        keycloak_url="https://keycloak.example.test",
        admin_token=token,
        method="GET",
        path="/users",
        ca_certificate="/tmp/osac-ca-bundle.pem",
    )

    assert token == "admin-token"
    assert status == 204
    for call in run.call_args_list:
        arguments = call.args
        assert "-k" not in arguments
        assert arguments[arguments.index("--cacert") + 1] == "/tmp/osac-ca-bundle.pem"


def test_keycloak_user_provisioning_propagates_configured_ca(monkeypatch: pytest.MonkeyPatch) -> None:
    captured: list[str] = []
    functions = {
        "ensure_realm_user": lambda **kwargs: (captured.append(kwargs["ca_certificate"]), "user-id")[1],
        "set_user_password": lambda **kwargs: captured.append(kwargs["ca_certificate"]),
        "add_user_to_organization": lambda **kwargs: captured.append(kwargs["ca_certificate"]),
        "ensure_organization_group": lambda **kwargs: (captured.append(kwargs["ca_certificate"]), "group-id")[1],
        "add_user_to_organization_group": lambda **kwargs: captured.append(kwargs["ca_certificate"]),
    }
    for name, function in functions.items():
        monkeypatch.setattr(keycloak_admin, name, function)

    keycloak_admin.provision_organization_password_user(
        keycloak_url="https://keycloak.example.test",
        admin_token="admin-token",
        org_id="organization-id",
        org_name="tenant1",
        username="reader",
        password="password",
        ca_certificate="/tmp/osac-ca-bundle.pem",
    )

    assert captured == ["/tmp/osac-ca-bundle.pem"] * 5


def test_keycloak_user_cleanup_propagates_configured_ca(monkeypatch: pytest.MonkeyPatch) -> None:
    captured: list[str] = []

    def fake_get_user_id(**kwargs: object) -> str:
        captured.append(str(kwargs["ca_certificate"]))
        return "user-id"

    def fake_admin_request(**kwargs: object) -> tuple[int, bytes]:
        captured.append(str(kwargs["ca_certificate"]))
        return 204, b""

    monkeypatch.setattr(keycloak_admin, "get_user_id", fake_get_user_id)
    monkeypatch.setattr(keycloak_admin, "keycloak_admin_request", fake_admin_request)

    keycloak_admin.delete_user_by_username(
        keycloak_url="https://keycloak.example.test",
        admin_token="admin-token",
        username="reader",
        ca_certificate="/tmp/osac-ca-bundle.pem",
    )

    assert captured == ["/tmp/osac-ca-bundle.pem"] * 2
