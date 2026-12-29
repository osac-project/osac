"""Qualify provider sign-in using a second realm on the deployed Keycloak.

The fixture registers a unique email domain on the system tenant and removes it
during teardown. Run serially on a qualification hub with a system grantor.
For unattended runs, mount the authorized grantor's client-id and client-secret
files in /run/secrets/osac/provider-grantor or set OSAC_PROVIDER_GRANTOR_CREDENTIALS_DIR.
OSAC_PROVIDER_GRANTOR_CONFIG selects an existing CLI session instead. This module
provisions its own provider identity in the system tenant.
Keycloak HTTPS uses the configured CA bundle or the public CA from the installation.
"""

from __future__ import annotations

import base64
import hashlib
import json
import os
import re
import secrets
from collections.abc import Iterator
from contextlib import ExitStack
from dataclasses import dataclass, field
from html.parser import HTMLParser
from pathlib import Path
from typing import Any
from urllib.parse import parse_qs, urljoin, urlsplit
from uuid import uuid4

import pytest
import requests

from tests.e2e.core.conformance import finish, grpc_status
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.helpers import fulfillment_users_for_username, unique_name
from tests.e2e.core.runner import CommandFailed, poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind

pytestmark = [pytest.mark.regression, pytest.mark.iam]


def _request(
    session: requests.Session,
    method: str,
    url: str,
    *,
    data: dict[str, str] | None = None,
    headers: dict[str, str] | None = None,
    params: dict[str, str] | None = None,
    json: dict[str, Any] | None = None,
) -> requests.Response:
    """Keep credentials, login forms and redirect query parameters out of errors."""
    __tracebackhide__ = True
    try:
        response = session.request(
            method, url, allow_redirects=False, timeout=15, data=data, headers=headers, params=params, json=json
        )
    except requests.RequestException:
        raise RuntimeError("Keycloak HTTPS request failed") from None
    if response.status_code >= 400 or (response.is_redirect and headers and "Authorization" in headers):
        raise RuntimeError(f"Keycloak {method} returned HTTP {response.status_code}")
    return response


class _LoginForm(HTMLParser):
    def __init__(self) -> None:
        super().__init__()
        self.action = ""
        self.fields: set[str] = set()
        self.hidden: dict[str, str] = {}
        self.in_form = False

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        values = dict(attrs)
        if tag == "form":
            self.in_form = (values.get("method") or "").lower() == "post" and not self.action
            if self.in_form:
                self.action = values.get("action") or ""
        if self.in_form and tag == "input" and (name := values.get("name")):
            self.fields.add(name)
            if values.get("type") == "hidden":
                self.hidden[name] = values.get("value") or ""

    def handle_endtag(self, tag: str) -> None:
        if tag == "form":
            self.in_form = False


@dataclass
class ProviderRealm:
    base: str
    broker: str
    name: str
    domain: str
    password: str = field(repr=False)
    alias: str = ""

    @property
    def issuer(self) -> str:
        return f"{self.base}/realms/{self.name}"

    @property
    def email(self) -> str:
        return f"{self.name}@{self.domain}"

    def login(self, cli_client: str) -> str:
        """Follow the broker authorization-code flow with a fresh cookie jar."""
        __tracebackhide__ = True
        callback = "http://localhost"
        verifier = secrets.token_urlsafe(48)
        challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).decode().rstrip("=")
        state = secrets.token_urlsafe()
        oidc = f"{self.base}/realms/{self.broker}/protocol/openid-connect"
        upstream_auth = f"{self.issuer}/protocol/openid-connect/auth"
        upstream_visited = authenticated = False
        with requests.Session() as session:
            response = _request(
                session,
                "GET",
                f"{oidc}/auth",
                params={
                    "client_id": cli_client,
                    "redirect_uri": callback,
                    "response_type": "code",
                    "scope": "openid organization",
                    "kc_idp_hint": self.alias,
                    "state": state,
                    "code_challenge": challenge,
                    "code_challenge_method": "S256",
                },
            )
            for _ in range(24):
                if response.is_redirect:
                    dest = urljoin(response.url, response.headers["Location"])
                    parsed = urlsplit(dest)
                    if (parsed.scheme, parsed.netloc, parsed.path) in {
                        ("http", "localhost", ""),
                        ("http", "localhost", "/"),
                    }:
                        query = parse_qs(parsed.query)
                        if query.get("state") != [state] or len(query.get("code", [])) != 1 or not authenticated:
                            raise RuntimeError("Broker did not complete the expected test realm login")
                        return _request(
                            session,
                            "POST",
                            f"{oidc}/token",
                            data={
                                "client_id": cli_client,
                                "grant_type": "authorization_code",
                                "code": query["code"][0],
                                "redirect_uri": callback,
                                "code_verifier": verifier,
                            },
                        ).json()["access_token"]
                    if not dest.startswith(f"{self.base}/realms/"):
                        raise RuntimeError("Unexpected redirect outside the Keycloak realms")
                    upstream_visited |= dest.split("?", 1)[0] == upstream_auth
                    response = _request(session, "GET", dest)
                    continue

                form = _LoginForm()
                form.feed(response.text)
                action = urljoin(response.url, form.action)
                data = dict(form.hidden)
                if (
                    upstream_visited
                    and action.startswith(f"{self.issuer}/login-actions/")
                    and "password" in form.fields
                ):
                    if authenticated:
                        raise RuntimeError("Test realm requested credentials again")
                    data.update(username=self.name, password=self.password)
                    authenticated = True
                elif (
                    authenticated
                    and action.startswith(f"{self.base}/realms/{self.broker}/login-actions/")
                    and ("firstName" in form.fields and "lastName" in form.fields)
                ):
                    profile = {"firstName": "Provider", "lastName": "Test", "email": self.email, "username": self.name}
                    data.update({k: v for k, v in profile.items() if k in form.fields})
                else:
                    raise RuntimeError("Unexpected form in provider login flow")
                response = _request(session, "POST", action, data=data)
        raise RuntimeError("Provider login exceeded the redirect limit")


def _delete_object(
    client: GRPCClient, api: str, kind: WaitResourceKind, identity: str, *, tracked: bool = True
) -> None:
    try:
        client.call(service=f"{api}.{kind.value}s/Delete", data={"id": identity})
    except CommandFailed as exc:
        if not grpc_status(exc, "NotFound"):
            raise
    poll_until(
        fn=lambda: client.resource_absent(kind.value, identity, api=api),
        until=bool,
        resource_kind=kind,
        resource_id=identity,
        description=f"{kind} deleted",
    )
    if tracked:
        finish(kind.value, identity)


def _ready(client: GRPCClient, kind: WaitResourceKind, identity: str, key: str, expected: str) -> dict[str, Any]:
    def observe() -> dict[str, Any]:
        __tracebackhide__ = True
        status = client.call(service=f"{PUBLIC_API}.{kind.value}s/Get", data={"id": identity})["object"].get(
            "status", {}
        )
        if status.get(key, "").endswith(("_ERROR", "_FAILED")):
            # Reconciliation errors can include the raw Keycloak response body.
            message = status.get("message", "")
            detail = f"{kind} entered {status[key]}"
            if "failed to configure identity provider organization membership" in message:
                detail += " while configuring Keycloak organization membership"
            http_error = re.search(r"API error: status=([45][0-9]{2})\b", message)
            if http_error:
                detail += f" (HTTP {http_error[1]})"
            raise RuntimeError(detail)
        return status

    return poll_until(
        fn=observe,
        until=lambda status: status.get(key) == expected,
        description=f"{kind} ready",
        resource_kind=kind,
        resource_id=identity,
    )


def _allowed_in_system(client: GRPCClient, service: str, method: str) -> bool:
    review = client.call(
        service=f"{PUBLIC_API}.SelfSubjectAccessReviews/Create",
        data={
            "object": {
                "metadata": {"tenant": "system", "name": unique_name("ssar")},
                "spec": {"service": f"{PUBLIC_API}.{service}", "method": method},
            }
        },
    )
    return review["object"]["status"].get("allowed", False)


def _set_test_domain(client: GRPCClient, tenant_id: str, domain: str, *, add: bool) -> None:
    def update() -> bool:
        tenant = client.call(service=f"{PRIVATE_API}.Tenants/Get", data={"id": tenant_id})["object"]
        domains = tenant.get("spec", {}).get("domains", [])
        if (domain in domains) == add:
            return True
        updated = [*domains, domain] if add else [entry for entry in domains if entry != domain]
        try:
            client.call(
                service=f"{PRIVATE_API}.Tenants/Update",
                data={
                    "object": {
                        "id": tenant_id,
                        "metadata": {"version": tenant["metadata"]["version"]},
                        "spec": {"domains": updated},
                    },
                    "updateMask": {"paths": ["spec.domains"]},
                    "lock": True,
                },
            )
        except CommandFailed as exc:
            if grpc_status(exc, "Aborted"):
                return False
            raise
        return True

    poll_until(
        fn=update,
        until=bool,
        retries=8,
        delay=1,
        description="Update fixture email domain",
        resource_kind=WaitResourceKind.TENANT,
        resource_id=tenant_id,
    )


@pytest.fixture
def provider_keycloak_url(keycloak_url: str, tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> str:
    if not os.getenv("REQUESTS_CA_BUNDLE") and not os.getenv("CURL_CA_BUNDLE"):
        bundle = run(
            "kubectl",
            "get",
            "configmap",
            "ca-bundle",
            "-n",
            os.getenv("OSAC_KEYCLOAK_NAMESPACE", "keycloak"),
            "--ignore-not-found",
            "-o",
            r"jsonpath={.data.bundle\.pem}",
        )
        if bundle:
            bundle_file = tmp_path / "keycloak-ca.pem"
            bundle_file.write_text(bundle + "\n")
            monkeypatch.setenv("REQUESTS_CA_BUNDLE", str(bundle_file))
    base = keycloak_url.rstrip("/")
    if not base.startswith("https://"):
        pytest.fail("The deployed Keycloak issuer requires HTTPS")
    return base


def _grantor_access_token(mount: Path, token_url: str) -> str:
    __tracebackhide__ = True
    try:
        client_id = (mount / "client-id").read_text().strip()
        secret = (mount / "client-secret").read_text().rstrip("\r\n")
    except (OSError, UnicodeError):
        pytest.fail("Cannot read client-id and client-secret from the provider grantor credential mount")
    if not client_id or not secret:
        pytest.fail("The provider grantor credential mount contains an empty credential")
    with requests.Session() as session:
        response = _request(
            session,
            "POST",
            token_url,
            data={"grant_type": "client_credentials", "client_id": client_id, "client_secret": secret},
        )
        if response.status_code != 200:
            pytest.fail(f"Grantor token endpoint returned HTTP {response.status_code}")
        token = response.json().get("access_token")
        if not isinstance(token, str) or not token:
            pytest.fail("Grantor token endpoint returned no access token")
        return token


@pytest.fixture
def system_grantor(grpc: GRPCClient, provider_keycloak_url: str, keycloak_realm: str) -> GRPCClient:
    """Use the selected grantor session for system operations on this hub."""
    __tracebackhide__ = True
    config_dir = os.getenv("OSAC_PROVIDER_GRANTOR_CONFIG")
    credentials_dir = os.getenv("OSAC_PROVIDER_GRANTOR_CREDENTIALS_DIR")
    mount = Path(credentials_dir or "/run/secrets/osac/provider-grantor")
    if credentials_dir or mount.is_dir():
        token_url = f"{provider_keycloak_url}/realms/{keycloak_realm}/protocol/openid-connect/token"

        return GRPCClient(
            address=grpc.address, token_factory=lambda: _grantor_access_token(mount, token_url), token_ttl=0.0
        )
    if not config_dir:
        if not (os.getenv("OSAC_CONFORMANCE_PUBLIC_TOKEN_FILE") or os.getenv("OSAC_JWT_USERNAME")):
            pytest.fail("No system grantor configured: mount its client-id and client-secret or select its CLI profile")
        return grpc
    settings = json.loads((Path(config_dir) / "config.json").read_text())
    address = settings.get("address", "")
    endpoint = urlsplit(address if "://" in address else f"https://{address}")
    target = urlsplit(f"//{grpc.address}")
    if (
        settings.get("private")
        or endpoint.scheme != "https"
        or (endpoint.hostname, endpoint.port or 443) != (target.hostname, target.port or 443)
    ):
        pytest.fail("The grantor CLI profile must use the qualification hub's public HTTPS endpoint")
    return GRPCClient(
        address=grpc.address, token_factory=lambda: run("osac", "--config", config_dir, "get", "token"), token_ttl=0.0
    )


@pytest.fixture(name="tenant_environment")
def provider_realm(
    provider_keycloak_url: str,
    keycloak_realm: str,
    keycloak_admin_password: str,
    system_grantor: GRPCClient,
    private_grpc: GRPCClient,
) -> Iterator[ProviderRealm]:
    __tracebackhide__ = True
    for service in ("IdentityProviders", "RoleBindings"):
        if not _allowed_in_system(system_grantor, service, "Create"):
            pytest.fail(f"The qualification grantor lacks {service}/Create in the system tenant")
    domain = f"qe-{uuid4().hex}.example.test"
    tenant = private_grpc.get_tenant_by_name(name="system")
    if not tenant or domain in tenant.get("spec", {}).get("domains", []):
        pytest.fail("Expected an existing system tenant and an unused fixture email domain")
    base = provider_keycloak_url
    realm = ProviderRealm(base, keycloak_realm, unique_name("qe-provider"), domain, secrets.token_urlsafe())
    secret = secrets.token_urlsafe()
    metadata = {"name": realm.name, "tenant": "system"}
    client_id = "osac-broker"
    expected_alias = f"system-{realm.name}"
    callback = f"{base}/realms/{keycloak_realm}/broker/{expected_alias}/endpoint"
    with requests.Session() as session, ExitStack() as cleanup:

        def admin(
            method: str, path: str, *, json: dict[str, Any] | None = None, params: dict[str, str] | None = None
        ) -> requests.Response:
            __tracebackhide__ = True
            token = _request(
                session,
                "POST",
                f"{base}/realms/master/protocol/openid-connect/token",
                data={
                    "grant_type": "password",
                    "client_id": "admin-cli",
                    "username": "admin",
                    "password": keycloak_admin_password,
                },
            ).json()["access_token"]
            return _request(
                session,
                method,
                f"{base}/admin/realms{path}",
                headers={"Authorization": f"Bearer {token}"},
                json=json,
                params=params,
            )

        # Register cleanup first so a lost Update response cannot leave the domain behind.
        cleanup.callback(_set_test_domain, private_grpc, tenant["id"], domain, add=False)
        _set_test_domain(private_grpc, tenant["id"], domain, add=True)
        created = admin(
            "POST",
            "",
            json={
                "realm": realm.name,
                "enabled": True,
                "clients": [
                    {
                        "clientId": client_id,
                        "enabled": True,
                        "protocol": "openid-connect",
                        "publicClient": False,
                        "secret": secret,
                        "standardFlowEnabled": True,
                        "redirectUris": [callback],
                    }
                ],
                "users": [
                    {
                        "username": realm.name,
                        "enabled": True,
                        "emailVerified": True,
                        "email": realm.email,
                        "firstName": "Provider",
                        "lastName": "Test",
                        "credentials": [{"type": "password", "value": realm.password, "temporary": False}],
                    }
                ],
            },
        )
        if created.status_code != 201:
            pytest.fail("Keycloak did not create the qualification realm")
        cleanup.callback(admin, "DELETE", f"/{realm.name}")
        try:
            secret_id = private_grpc.create_resource(
                "Secret",
                api=PRIVATE_API,
                data={
                    "object": {
                        "metadata": metadata,
                        "type": "SECRET_TYPE_VALUE",
                        "data": {"value": base64.b64encode(secret.encode()).decode()},
                    }
                },
            )
        except Exception:
            # The shared creation helper carries the RPC payload in its stack frames.
            raise RuntimeError("Failed to create the fixture-owned OIDC client Secret") from None
        cleanup.callback(_delete_object, private_grpc, PRIVATE_API, WaitResourceKind.SECRET, secret_id)
        oidc = f"{realm.issuer}/protocol/openid-connect"
        provider_id = system_grantor.create_resource(
            "IdentityProvider",
            data={
                "object": {
                    "metadata": metadata,
                    "spec": {
                        "enabled": True,
                        "title": realm.name,
                        "oidc": {
                            "issuer": realm.issuer,
                            "authorizationUrl": f"{oidc}/auth",
                            "tokenUrl": f"{oidc}/token",
                            "clientId": client_id,
                            "clientSecretSecret": {"id": secret_id},
                        },
                    },
                }
            },
        )
        cleanup.callback(_delete_object, system_grantor, PUBLIC_API, WaitResourceKind.IDENTITY_PROVIDER, provider_id)
        status = _ready(
            system_grantor, WaitResourceKind.IDENTITY_PROVIDER, provider_id, "phase", "IDENTITY_PROVIDER_PHASE_READY"
        )
        if not status.get("message", "").endswith(f"alias: {expected_alias}"):
            pytest.fail("Ready IdentityProvider did not report the registered callback alias")
        realm.alias = expected_alias
        broker_users = f"/{keycloak_realm}/users"
        lookup = {"email": realm.email, "exact": "true"}
        if admin("GET", broker_users, params=lookup).json() or fulfillment_users_for_username(
            private_grpc, username=realm.name
        ):
            pytest.fail("Generated provider identity already exists")

        def remove_broker_user() -> None:
            # A failed first login can import a broker account before the first OSAC RPC.
            for account in admin("GET", broker_users, params=lookup).json():
                if account.get("email") != realm.email:
                    continue
                account_path = f"{broker_users}/{account['id']}"
                links = admin("GET", f"{account_path}/federated-identity").json()
                if any(link["identityProvider"] == expected_alias for link in links):
                    admin("DELETE", account_path)

        def remove_jit_user() -> None:
            for user in fulfillment_users_for_username(private_grpc, username=realm.name):
                if user["metadata"]["tenant"] == "system" and user["spec"].get("email") == realm.email:
                    _delete_object(private_grpc, PRIVATE_API, WaitResourceKind.USER, user["id"], tracked=False)

        cleanup.callback(remove_broker_user)
        cleanup.callback(remove_jit_user)
        yield realm


def test_provider_user_gains_admin_access_after_role_assignment(
    tenant_environment: ProviderRealm, system_grantor: GRPCClient, private_grpc: GRPCClient, keycloak_client_id: str
) -> None:
    __tracebackhide__ = True
    realm = tenant_environment

    def sign_in() -> tuple[GRPCClient, dict[str, Any]]:
        __tracebackhide__ = True
        token = realm.login(keycloak_client_id)
        payload = token.split(".")[1]
        claims = json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))
        username = claims.get("preferred_username") or claims.get("username")
        if username != realm.name or "system" not in claims.get("organization", {}):
            pytest.fail("Brokered login did not establish the expected system identity")
        return GRPCClient(address=system_grantor.address, token=token), claims

    user, claims = sign_in()
    if "cloud-provider-admin" in claims.get("realm_access", {}).get("roles", []):
        pytest.fail("Fresh fixture identity already has a provider-admin role")
    users_service = f"{PUBLIC_API}.Users/List"
    query = {"filter": f"this.spec.username == {json.dumps(realm.name)}"}
    with ExitStack() as cleanup:
        default_access = _allowed_in_system(user, "Projects", "List")
        users = fulfillment_users_for_username(private_grpc, username=realm.name)
        assert len(users) == 1 and users[0]["metadata"]["tenant"] == "system", "Expected a JIT user in system"
        user_id = users[0]["id"]
        assert default_access, "Default system access should allow Projects/List"
        with pytest.raises(CommandFailed) as denied:
            user.call(service=users_service, data=query)
        assert grpc_status(denied.value, "PermissionDenied"), "Expected an authorization denial before the role grant"

        def broker_subject_linked() -> bool:
            status = private_grpc.call(service=f"{PRIVATE_API}.Users/Get", data={"id": user_id})["object"].get(
                "status", {}
            )
            return (status.get("keycloakUserId") or status.get("keycloak_user_id")) == claims["sub"]

        poll_until(
            fn=broker_subject_linked,
            until=bool,
            description="JIT user linked to broker subject",
            resource_kind=WaitResourceKind.USER,
            resource_id=user_id,
        )
        binding_id = system_grantor.create_resource(
            "RoleBinding",
            data={
                "object": {
                    "metadata": {"name": unique_name("provider-admin"), "tenant": "system"},
                    "spec": {"role": {"name": "cloud-provider-admin"}, "users": [{"id": user_id}]},
                }
            },
        )
        cleanup.callback(_delete_object, system_grantor, PUBLIC_API, WaitResourceKind.ROLE_BINDING, binding_id)
        _ready(system_grantor, WaitResourceKind.ROLE_BINDING, binding_id, "state", "ROLE_BINDING_STATE_READY")
        promoted, fresh = sign_in()
        assert claims["sub"] == fresh["sub"], "Expected the same broker subject on the second login"
        assert "cloud-provider-admin" in fresh["realm_access"]["roles"], "Fresh session is missing the assigned role"
        matches = promoted.call(service=users_service, data=query).get("items", [])
        assert [item["id"] for item in matches] == [user_id], "Expected the brokered user's record after the role grant"
