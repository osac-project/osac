"""Suite-local CLI/API observations for generated tenant onboarding credentials."""

from __future__ import annotations

import base64
import json
import os
import re
import ssl
import time
from collections.abc import Callable
from pathlib import Path
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, HTTPSHandler, Request, build_opener

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.helpers import fulfillment_users_for_username
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

CLI_PASSWORD_CHANGE_GAP = (
    "OSAC-9495: mandatory first-login password change through CLI/API is not implemented. "
    "Skipped coverage: completing the change, successful login with the new password, "
    "old-password rejection, authenticated tenant identity and effective access. "
    "Backend and initial-login enforcement checks do not establish a full onboarding pass. "
    "https://redhat.atlassian.net/browse/OSAC-9495"
)


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl) -> None:  # noqa: ANN001
        raise RuntimeError("Onboarding API refuses redirects")


def api_request(url: str, *, headers: dict[str, str], data: bytes | None = None) -> tuple[int, dict | list]:
    __tracebackhide__ = True
    parsed = urlsplit(url)
    if parsed.scheme != "https" or parsed.username or parsed.password or parsed.fragment:
        raise RuntimeError("Onboarding API endpoints require HTTPS without embedded credentials")
    context = ssl.create_default_context(cafile=os.environ.get("OSAC_E2E_CA_FILE") or None)
    request = Request(url, headers=headers, data=data)
    try:
        response = build_opener(HTTPSHandler(context=context), _NoRedirect()).open(request, timeout=20)
    except HTTPError as exc:
        response = exc
    except (URLError, TimeoutError):
        raise RuntimeError("Onboarding API transport/TLS failure; response withheld") from None
    with response:
        try:
            return response.code, json.load(response)
        except (ValueError, OSError):
            raise RuntimeError(f"Onboarding API returned invalid JSON (HTTP {response.code})") from None


class OnboardingGRPC(GRPCClient):
    def _build_args(
        self, *, service: str, data: dict[str, Any] | None = None, emit_defaults: bool = False
    ) -> list[str]:
        __tracebackhide__ = True
        args = super()._build_args(service=service, data=data, emit_defaults=emit_defaults)
        args.remove("-insecure")
        if ca_file := os.environ.get("OSAC_E2E_CA_FILE"):
            args[1:1] = ["-cacert", ca_file]
        return args


class OnboardingCLI(OsacCLI):
    def _run(self, *args: str, timeout: int = 300) -> str:
        __tracebackhide__ = True
        command = [arg for arg in args if arg != "--insecure"]
        if command[0] == "login" and (ca_file := os.environ.get("OSAC_E2E_CA_FILE")):
            command += ["--ca-file", ca_file]
        try:
            return super()._run("--cache", str(Path(self.config_dir) / "cache"), *command, timeout=timeout)
        except BaseException:
            if command[0] == "login":
                self.close()
            raise


class OnboardingAPI:
    def __init__(self, *, grpc: GRPCClient, k8s: K8sClient, keycloak_url: str) -> None:
        __tracebackhide__ = True
        self.grpc, self.k8s = grpc, k8s
        self.keycloak_url = keycloak_url.rstrip("/")
        self.realm = os.environ.get("OSAC_KEYCLOAK_REALM", "osac")
        self.vault_url = os.environ["OSAC_ONBOARDING_VAULT_URL"].rstrip("/")
        token_file = Path(os.environ["OSAC_ONBOARDING_VAULT_TOKEN_FILE"])
        if not token_file.is_file() or token_file.stat().st_mode & 0o077:
            raise RuntimeError("Vault observer token file must exist and be owner-private")
        self.vault_token = token_file.read_text().strip()
        if not self.vault_token:
            raise RuntimeError("Vault observer token file is empty")
        settings: dict[str, str] = {}
        flags = ("--vault-namespace", "--vault-kv-mount-path", "--vault-transit-mount-path")
        for name in ("fulfillment-grpc-server", "fulfillment-controller"):
            deployment = k8s.get_json(resource="deployment", name=name)
            for container in deployment["spec"]["template"]["spec"]["containers"]:
                args = [*container.get("command", []), *container.get("args", [])]
                for index, arg in enumerate(args):
                    for flag in flags:
                        if arg == flag and index + 1 < len(args):
                            settings[flag] = args[index + 1]
                        elif arg.startswith(flag + "="):
                            settings[flag] = arg.split("=", 1)[1]
        self.parent_namespace = os.environ.get(
            "OSAC_ONBOARDING_VAULT_PARENT_NAMESPACE", settings.get("--vault-namespace", "")
        ).strip("/")
        self.kv_mount = os.environ.get(
            "OSAC_ONBOARDING_VAULT_KV_MOUNT", settings.get("--vault-kv-mount-path", "secret")
        ).strip("/")
        self.transit_mount = os.environ.get(
            "OSAC_ONBOARDING_VAULT_TRANSIT_MOUNT", settings.get("--vault-transit-mount-path", "transit")
        ).strip("/")
        self.credential_secret_id: str | None = None
        self.osac_user_observed = False
        self.admin_token = ""
        self.admin_expires = 0.0

    def keycloak(self, path: str) -> dict | list:
        __tracebackhide__ = True
        if time.monotonic() >= self.admin_expires:
            status, response = api_request(
                self.keycloak_url + "/realms/master/protocol/openid-connect/token",
                headers={"Content-Type": "application/x-www-form-urlencoded"},
                data=urlencode(
                    {
                        "grant_type": "password",
                        "client_id": "admin-cli",
                        "username": os.environ.get("OSAC_KEYCLOAK_ADMIN_USERNAME", "admin"),
                        "password": os.environ["OSAC_KEYCLOAK_ADMIN_PASSWORD"],
                    }
                ).encode(),
            )
            if status != 200 or not response.get("access_token"):
                raise RuntimeError(f"Keycloak observer authentication failed (HTTP {status})")
            self.admin_token = response["access_token"]
            self.admin_expires = time.monotonic() + max(1, int(response.get("expires_in", 30)) - 10)
        status, response = api_request(
            self.keycloak_url + "/admin/realms/" + quote(self.realm, safe="") + path,
            headers={"Authorization": "Bearer " + self.admin_token},
        )
        if status != 200:
            raise RuntimeError(f"Keycloak observation failed (HTTP {status}); body withheld")
        return response

    def organizations(self, name: str) -> list[dict]:
        return self.keycloak("/organizations?" + urlencode({"search": name, "exact": "true"}))

    def users(self, username: str) -> list[dict]:
        return self.keycloak("/users?" + urlencode({"username": username, "exact": "true"}))

    def vault_namespace(self, name: str) -> tuple[int, dict]:
        __tracebackhide__ = True
        headers = {"X-Vault-Token": self.vault_token}
        if self.parent_namespace:
            headers["X-Vault-Namespace"] = self.parent_namespace
        return api_request(self.vault_url + "/v1/sys/namespaces/" + quote(name, safe=""), headers=headers)

    def vault_ready(self, name: str) -> bool:
        __tracebackhide__ = True
        status, response = self.vault_namespace(name)
        if status == 404:
            return False
        namespace = "/".join(part for part in (self.parent_namespace, name) if part)
        if status != 200:
            raise RuntimeError(f"Vault namespace observation failed (HTTP {status})")
        if response.get("data", {}).get("path", "").strip("/") not in (name, namespace):
            return False
        status, response = api_request(
            self.vault_url + "/v1/sys/mounts",
            headers={"X-Vault-Token": self.vault_token, "X-Vault-Namespace": namespace},
        )
        if status != 200:
            raise RuntimeError(f"Vault mount observation failed (HTTP {status})")
        mounts = response.get("data", response)
        kv, transit = mounts.get(self.kv_mount + "/", {}), mounts.get(self.transit_mount + "/", {})
        return (
            kv.get("type") == "kv"
            and str(kv.get("options", {}).get("version")) == "2"
            and transit.get("type") == "transit"
        )

    def wait(self, name: str, boundary: str, check: Callable[[], bool]) -> None:
        poll_until(
            fn=check,
            until=bool,
            description=f"generated onboarding {boundary}",
            resource_kind=WaitResourceKind.TENANT,
            resource_id=name,
        )

    def tenant(self, name: str) -> dict:
        return self.grpc.call(service=f"{PRIVATE_API}.Tenants/Get", data={"id": name})["object"]

    def observe(self, name: str) -> dict[str, bool]:
        __tracebackhide__ = True
        self.wait(name, "reconciled", lambda: self.tenant(name).get("status", {}).get("state") == "TENANT_STATE_SYNCED")
        obj = self.tenant(name)
        if obj.get("id") != name or obj.get("metadata", {}).get("name") != name:
            raise AssertionError("Generated tenant identity does not match the run")

        def organization_ready() -> bool:
            orgs = self.organizations(name)
            return len(orgs) == 1 and orgs[0].get("name") == name and orgs[0].get("enabled") is True

        self.wait(name, "organization", organization_ready)

        def namespace_ready() -> bool:
            output, code = self.k8s._get("get", "namespace", name, "-o", "json", checked=False)
            if code:
                if "NotFound" in output:
                    return False
                raise RuntimeError("Tenant namespace observation failed; output withheld")
            ns = json.loads(output)
            return (
                ns.get("status", {}).get("phase") == "Active"
                and ns["metadata"].get("labels", {}).get("osac.openshift.io/tenant-ref") == name
            )

        self.wait(name, "namespace", namespace_ready)
        self.wait(name, "Vault storage", lambda: self.vault_ready(name))
        return dict.fromkeys(("tenant", "organization", "namespace", "vault"), True)

    def credentials(self, name: str) -> tuple[str, str, dict]:
        __tracebackhide__ = True
        obj = self.tenant(name)
        reference = obj.get("spec", {}).get("breakGlassCredentialsSecret", {})
        if not reference.get("id"):
            raise AssertionError("Generated credential reference is missing")
        self.credential_secret_id = reference["id"]
        secret = self.grpc.call(service=f"{PRIVATE_API}.Secrets/Get", data={"id": reference["id"]})["object"]
        if secret.get("metadata", {}).get("tenant") != name:
            raise AssertionError("Generated credential Secret belongs to another tenant")
        try:
            username, password = (
                base64.b64decode(secret["data"][key], validate=True).decode() for key in ("username", "password")
            )
        except (KeyError, ValueError, UnicodeError):
            raise RuntimeError("Generated credentials are missing or malformed; values withheld") from None
        if username != name + "-osac-break-glass" or not password:
            raise AssertionError("Generated breakglass credentials have an unexpected identity or empty password")
        user_id = obj.get("status", {}).get("breakGlassUserId")

        def user_ready() -> bool:
            users = fulfillment_users_for_username(self.grpc, username=username)
            user = users[0] if len(users) == 1 else {}
            return bool(
                user_id
                and user.get("metadata", {}).get("tenant") == name
                and user.get("spec", {}).get("username") == username
                and user.get("spec", {}).get("enabled") is True
                and user.get("status", {}).get("keycloakUserId") == user_id
            )

        if not user_id:
            raise AssertionError("Tenant has no generated Keycloak account reference")
        # Some releases create the OSAC User only on the first authenticated API
        # call. The Keycloak account is the creation-time contract in all cases.
        self.osac_user_observed = bool(fulfillment_users_for_username(self.grpc, username=username))
        if self.osac_user_observed:
            self.wait(name, "existing OSAC User identity correlation", user_ready)
        identity = self.keycloak("/users/" + quote(user_id, safe=""))
        if identity.get("id") != user_id or identity.get("username") != username or identity.get("enabled") is not True:
            raise AssertionError("Generated Keycloak account is missing or disabled")
        organization_id = self.organizations(name)[0]["id"]
        self.wait(
            name,
            "breakglass organization membership",
            lambda: any(
                member.get("id") == user_id
                for member in self.keycloak("/organizations/" + quote(organization_id, safe="") + "/members")
            ),
        )

        def grant_ready() -> bool:
            # Older releases grant directly in Keycloak; newer ones use an OSAC
            # User and RoleBinding. Neither representation alone proves access.
            if any(
                role.get("name") == "tenant-idp-manager"
                for role in self.keycloak("/users/" + quote(user_id, safe="") + "/role-mappings/realm/composite")
            ):
                return True
            users = fulfillment_users_for_username(self.grpc, username=username)
            if len(users) != 1:
                return False
            roles = self.grpc.call(
                service=f"{PRIVATE_API}.Roles/List", data={"filter": 'this.metadata.name == "tenant-idp-manager"'}
            ).get("items", [])
            role_ids = {role["id"] for role in roles}
            bindings = self.grpc.call(
                service=f"{PRIVATE_API}.RoleBindings/List",
                data={"filter": "this.metadata.tenant == " + json.dumps(name)},
            ).get("items", [])
            for binding in bindings:
                spec = binding.get("spec", {})
                role = spec.get("role", {})
                if (role.get("id") in role_ids or role.get("name") == "tenant-idp-manager") and any(
                    member.get("id") == users[0]["id"] for member in spec.get("users", [])
                ):
                    return True
            return False

        self.wait(name, "generated IdP-manager grant (not effective-access proof)", grant_ready)
        return username, password, identity

    def cleanup(self, name: str, owner: str) -> None:
        __tracebackhide__ = True
        output, code = self.grpc.call_unchecked(service=f"{PRIVATE_API}.Tenants/Get", data={"id": name})
        secret_id = self.credential_secret_id
        if code:
            if not re.search(r"Code:\s*NotFound\b", output):
                raise RuntimeError("Could not verify run-owned tenant during cleanup; output withheld")
        else:
            obj = json.loads(output)["object"]
            if obj.get("metadata", {}).get("name") != name or obj.get("spec", {}).get("externalBillingId") != owner:
                raise RuntimeError("Onboarding cleanup refused a tenant without the run ownership marker")
            secret_id = obj.get("spec", {}).get("breakGlassCredentialsSecret", {}).get("id") or secret_id
            self.grpc.call(service=f"{PRIVATE_API}.Tenants/Delete", data={"id": name})

        def gone() -> bool:
            output, code = self.grpc.call_unchecked(service=f"{PRIVATE_API}.Tenants/Get", data={"id": name})
            if not code or not re.search(r"Code:\s*NotFound\b", output):
                return False
            ns_output, ns_code = self.k8s._get("get", "namespace", name, checked=False)
            if not ns_code or "NotFound" not in ns_output:
                return False
            if self.organizations(name) or self.users(name + "-osac-break-glass"):
                return False
            if fulfillment_users_for_username(self.grpc, username=name + "-osac-break-glass"):
                return False
            if secret_id:
                secret_output, secret_code = self.grpc.call_unchecked(
                    service=f"{PRIVATE_API}.Secrets/Get", data={"id": secret_id}
                )
                if not secret_code or not re.search(r"Code:\s*NotFound\b", secret_output):
                    return False
            vault_status, _ = self.vault_namespace(name)
            if vault_status not in (200, 404):
                raise RuntimeError(f"Vault deletion observation failed (HTTP {vault_status})")
            return vault_status == 404

        self.wait(name, "natural deletion (tenant/namespace/organization/user/Vault)", gone)
