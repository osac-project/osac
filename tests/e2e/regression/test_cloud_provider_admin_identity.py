from __future__ import annotations

import json
import re
import sys
import time
from typing import Any
from uuid import uuid4

import pytest

from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient
from tests.e2e.core.keycloak import get_jwt
from tests.e2e.core.keycloak_admin import (
    add_user_to_organization,
    add_user_to_organization_group,
    delete_user_by_username,
    ensure_organization_group,
    ensure_realm_user,
    get_admin_token,
    set_user_password,
    wait_for_organization,
)
from tests.e2e.core.runner import CommandFailed, StuckState, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

# This covers the authorization contract with the installed Keycloak realm. It
# intentionally does not create an external broker: broker routing and
# IdentityProvider reconciliation are covered separately by the IdP lifecycle
# coverage, while this test keeps the role-assignment journey maintainable.

pytestmark = [pytest.mark.regression, pytest.mark.iam]

SYSTEM_TENANT = "system"
CLOUD_PROVIDER_ADMIN_ROLE = "cloud-provider-admin"
ADMIN_ONLY_SERVICE = f"{PUBLIC_API}.Users"
ADMIN_ONLY_METHOD = "List"
_GRPC_STATUS_RE = re.compile(r"(?m)^\s*Code:\s*([A-Za-z]+)\s*$")


def _grpc_status(output: str) -> str | None:
    match = _GRPC_STATUS_RE.search(output)
    return match.group(1) if match else None


def _permission_request(*, tenant: str, name: str) -> dict[str, Any]:
    return {
        "object": {
            "metadata": {"tenant": tenant, "name": name},
            "spec": {"service": ADMIN_ONLY_SERVICE, "method": ADMIN_ONLY_METHOD},
        }
    }


def _assert_permission(client: GRPCClient, *, tenant: str, expected: bool) -> None:
    response = client.call(
        service=f"{PUBLIC_API}.SelfSubjectAccessReviews/Create",
        data=_permission_request(tenant=tenant, name=f"provider-admin-ssar-{uuid4().hex[:8]}"),
    )
    obj = response.get("object")
    assert isinstance(obj, dict) and isinstance(obj.get("status"), dict), "Access review response has no status"
    status = obj["status"]
    allowed = status.get("allowed", False)
    assert allowed is expected, (
        f"SelfSubjectAccessReviews/Create returned allowed={allowed}, expected {expected} "
        f"for {ADMIN_ONLY_SERVICE}/{ADMIN_ONLY_METHOD}"
    )


def _assert_users_list_denied(client: GRPCClient) -> None:
    output, returncode = client.call_unchecked(service=f"{ADMIN_ONLY_SERVICE}/{ADMIN_ONLY_METHOD}")
    assert returncode != 0, "A user without cloud-provider-admin must not list users"
    assert _grpc_status(output) == "PermissionDenied", "Users/List did not return PermissionDenied"


def _assert_projects_list_allowed(client: GRPCClient, project_id: str) -> None:
    response = client.call(service=f"{PUBLIC_API}.Projects/List")
    items = response.get("items")
    assert isinstance(items, list), "Projects/List did not return items"
    assert any(item.get("id") == project_id for item in items), "System project was not visible to the system login"


def _assert_project_not_visible(client: GRPCClient, project_id: str) -> None:
    output, returncode = client.call_unchecked(service=f"{PUBLIC_API}.Projects/List")
    if returncode != 0:
        assert _grpc_status(output) == "PermissionDenied", "Projects/List failed with an unexpected gRPC status"
        return
    response = json.loads(output)
    assert not any(item.get("id") == project_id for item in response.get("items", []))


def _wait_for_role_binding_ready(private_grpc: GRPCClient, role_binding_id: str) -> None:
    def _state() -> str:
        response = private_grpc.call(service=f"{PRIVATE_API}.RoleBindings/Get", data={"id": role_binding_id})
        status = response.get("object", {}).get("status", {})
        return str(status.get("state", ""))

    poll_until(
        fn=_state,
        until=lambda state: state == "ROLE_BINDING_STATE_READY",
        retries=36,
        delay=5,
        description="system cloud-provider-admin RoleBinding READY",
        resource_kind=WaitResourceKind.ROLE_BINDING,
        resource_id=role_binding_id,
    )


def test_system_user_gains_cloud_provider_admin_access_after_role_binding(
    private_grpc: GRPCClient,
    fulfillment_address: str,
    keycloak_url: str,
    keycloak_admin_password: str,
    jwt_password: str,
) -> None:
    """A system-tenant login is authenticated before RoleBinding grants admin access."""
    tag = uuid4().hex[:8]
    username = f"provider-admin-{tag}"
    user_name = username
    role_binding_name = f"{username}-binding"
    project_name = f"{username}-system-project"
    role_binding_id = ""
    user_id = ""
    project_id = ""
    unscoped_username = f"{username}-without-system"
    keycloak_user_attempted = False
    unscoped_user_attempted = False

    admin_token = get_admin_token(keycloak_url=keycloak_url, username="admin", password=keycloak_admin_password)
    try:
        keycloak_user_attempted = True
        keycloak_user_id = ensure_realm_user(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            username=username,
            email=f"{username}@e2e.osac.test",
        )
        set_user_password(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            user_id=keycloak_user_id,
            password=jwt_password,
        )
        system_org_id = wait_for_organization(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            org_name=SYSTEM_TENANT,
        )
        add_user_to_organization(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            org_id=system_org_id,
            user_id=keycloak_user_id,
            username=username,
            org_name=SYSTEM_TENANT,
        )
        system_group_id = ensure_organization_group(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            org_id=system_org_id,
            org_name=SYSTEM_TENANT,
        )
        add_user_to_organization_group(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            org_id=system_org_id,
            group_id=system_group_id,
            user_id=keycloak_user_id,
            username=username,
            org_name=SYSTEM_TENANT,
        )

        user = private_grpc.call(
            service=f"{PRIVATE_API}.Users/Create",
            data={
                "object": {
                    "metadata": {"name": user_name, "tenant": SYSTEM_TENANT},
                    "spec": {"username": username, "enabled": True},
                }
            },
        )
        user_id = str(user.get("object", {}).get("id", ""))
        if not user_id:
            raise RuntimeError("Users/Create returned no user ID")

        project = private_grpc.call(
            service=f"{PRIVATE_API}.Projects/Create",
            data={"object": {"metadata": {"name": project_name, "tenant": SYSTEM_TENANT}}},
        )
        project_id = str(project.get("object", {}).get("id", ""))
        if not project_id:
            raise RuntimeError("Projects/Create returned no project ID")

        token_without_role = get_jwt(
            keycloak_url=keycloak_url,
            realm="osac",
            client_id="osac-cli",
            username=username,
            password=jwt_password,
        )
        client_without_role = GRPCClient(address=fulfillment_address, token=token_without_role)

        # Ordinary client authorization remains available before the provider
        # admin role is assigned and can see the system project.
        _assert_projects_list_allowed(client_without_role, project_id)
        _assert_permission(client_without_role, tenant=SYSTEM_TENANT, expected=False)
        _assert_users_list_denied(client_without_role)

        unscoped_user_attempted = True
        unscoped_user_id = ensure_realm_user(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            username=unscoped_username,
            email=f"{unscoped_username}@e2e.osac.test",
        )
        set_user_password(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            user_id=unscoped_user_id,
            password=jwt_password,
        )
        unscoped_token = get_jwt(
            keycloak_url=keycloak_url,
            realm="osac",
            client_id="osac-cli",
            username=unscoped_username,
            password=jwt_password,
        )
        _assert_project_not_visible(GRPCClient(address=fulfillment_address, token=unscoped_token), project_id)

        role_binding = private_grpc.call(
            service=f"{PRIVATE_API}.RoleBindings/Create",
            data={
                "object": {
                    "metadata": {"name": role_binding_name, "tenant": SYSTEM_TENANT},
                    "spec": {"role": {"name": CLOUD_PROVIDER_ADMIN_ROLE}, "users": [{"name": user_name}]},
                }
            },
        )
        role_binding_id = str(role_binding.get("object", {}).get("id", ""))
        if not role_binding_id:
            raise RuntimeError("RoleBindings/Create returned no role binding ID")
        _wait_for_role_binding_ready(private_grpc, role_binding_id)

        # The original token must remain denied: RoleBinding synchronization only
        # affects newly issued or refreshed tokens.
        _assert_permission(client_without_role, tenant=SYSTEM_TENANT, expected=False)
        _assert_users_list_denied(client_without_role)

        poll_deadline = time.monotonic() + 36 * 5
        last_refresh_status = "not attempted"

        def _users_list_after_refresh() -> bool:
            nonlocal last_refresh_status
            remaining = poll_deadline - time.monotonic()
            if remaining <= 0:
                last_refresh_status = "poll deadline exceeded"
                return False
            token_with_role = get_jwt(
                keycloak_url=keycloak_url,
                realm="osac",
                client_id="osac-cli",
                username=username,
                password=jwt_password,
            )
            client_with_role = GRPCClient(address=fulfillment_address, token=token_with_role)
            response, returncode = client_with_role.call_unchecked(
                service=f"{ADMIN_ONLY_SERVICE}/{ADMIN_ONLY_METHOD}",
                timeout=max(1, min(5, int(remaining))),
            )
            if returncode != 0:
                last_refresh_status = _grpc_status(response) or "RPC failure"
                return False
            last_refresh_status = "success" if response.strip() else "empty response"
            return bool(response.strip())

        try:
            poll_until(
                fn=_users_list_after_refresh,
                until=lambda succeeded: succeeded is True,
                retries=36,
                delay=5,
                description="cloud-provider-admin Users/List after token refresh",
                retry_on_error=True,
                resource_kind=WaitResourceKind.ROLE_BINDING,
                resource_id=role_binding_id,
            )
        except StuckState as exc:
            raise AssertionError(f"Users/List did not become authorized; last status: {last_refresh_status}") from exc

        # Recheck the old token before its expiry: synchronization must not
        # mutate the authorization represented by that token.
        _assert_permission(client_without_role, tenant=SYSTEM_TENANT, expected=False)
        _assert_users_list_denied(client_without_role)

        token_with_role = get_jwt(
            keycloak_url=keycloak_url,
            realm="osac",
            client_id="osac-cli",
            username=username,
            password=jwt_password,
        )
        client_with_role = GRPCClient(address=fulfillment_address, token=token_with_role)
        _assert_permission(client_with_role, tenant=SYSTEM_TENANT, expected=True)
        users_output = client_with_role.call(service=f"{ADMIN_ONLY_SERVICE}/{ADMIN_ONLY_METHOD}")
        assert isinstance(users_output.get("items", []), list)
    finally:
        cleanup_errors: list[Exception] = []

        def _cleanup_failure(label: str, exc: Exception) -> RuntimeError:
            status = _grpc_status(str(exc)) if isinstance(exc, CommandFailed) else None
            return RuntimeError(f"{label} cleanup failed ({status or type(exc).__name__})")

        def _cleanup_api_resource(*, kind: str, service: str, list_service: str, resource_id: str, name: str) -> None:
            ids = [resource_id] if resource_id else []
            if not ids:
                try:
                    listed = private_grpc.call(
                        service=list_service,
                        data={"filter": f'this.metadata.name == "{name}" && this.metadata.tenant == "{SYSTEM_TENANT}"'},
                    )
                    ids = [str(item.get("id")) for item in listed.get("items", []) if item.get("id")]
                except Exception as exc:  # noqa: BLE001 - cleanup must continue to other resources.
                    cleanup_errors.append(_cleanup_failure(f"find {kind}", exc))
                    return
            for resource_id_to_delete in ids:
                try:
                    private_grpc.call(service=service, data={"id": resource_id_to_delete})
                except CommandFailed as exc:
                    if _grpc_status(str(exc)) != "NotFound":
                        cleanup_errors.append(_cleanup_failure(f"delete {kind}", exc))
                except Exception as exc:  # noqa: BLE001 - cleanup must continue to other resources.
                    cleanup_errors.append(_cleanup_failure(f"delete {kind}", exc))

        _cleanup_api_resource(
            kind="RoleBinding",
            service=f"{PRIVATE_API}.RoleBindings/Delete",
            list_service=f"{PRIVATE_API}.RoleBindings/List",
            resource_id=role_binding_id,
            name=role_binding_name,
        )
        _cleanup_api_resource(
            kind="Project",
            service=f"{PRIVATE_API}.Projects/Delete",
            list_service=f"{PRIVATE_API}.Projects/List",
            resource_id=project_id,
            name=project_name,
        )
        _cleanup_api_resource(
            kind="User",
            service=f"{PRIVATE_API}.Users/Delete",
            list_service=f"{PRIVATE_API}.Users/List",
            resource_id=user_id,
            name=user_name,
        )
        cleanup_usernames = []
        if keycloak_user_attempted:
            cleanup_usernames.append(username)
        if unscoped_user_attempted:
            cleanup_usernames.append(unscoped_username)
        for cleanup_username in cleanup_usernames:
            try:
                cleanup_admin_token = get_admin_token(
                    keycloak_url=keycloak_url,
                    username="admin",
                    password=keycloak_admin_password,
                )
                delete_user_by_username(
                    keycloak_url=keycloak_url,
                    admin_token=cleanup_admin_token,
                    username=cleanup_username,
                )
            except Exception as exc:  # noqa: BLE001 - cleanup must continue to other resources.
                cleanup_errors.append(_cleanup_failure(f"delete Keycloak user {cleanup_username}", exc))

        active_exception = sys.exc_info()[1]
        if cleanup_errors:
            if active_exception is not None:
                for cleanup_error in cleanup_errors:
                    active_exception.add_note(str(cleanup_error))
            else:
                raise ExceptionGroup("E2E resource cleanup failed", cleanup_errors)
