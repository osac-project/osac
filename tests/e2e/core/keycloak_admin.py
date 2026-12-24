from __future__ import annotations

import json
import time
from typing import Any
from urllib.parse import urlencode

from tests.e2e.core.runner import run


def _curl_tls_args(ca_certificate: str | None) -> list[str]:
    return ["--cacert", ca_certificate] if ca_certificate else ["-k"]


def get_admin_token(*, keycloak_url: str, username: str, password: str, ca_certificate: str | None = None) -> str:
    """Get an admin access token for Keycloak admin API calls."""
    token_url = f"{keycloak_url}/realms/master/protocol/openid-connect/token"
    stdout: str = run(
        "curl",
        "-s",
        *_curl_tls_args(ca_certificate),
        "--fail-with-body",
        "-X",
        "POST",
        token_url,
        "-d",
        "grant_type=password",
        "-d",
        "client_id=admin-cli",
        "-d",
        f"username={username}",
        "-d",
        f"password={password}",
    )
    response: dict[str, str] = json.loads(stdout)
    token: str | None = response.get("access_token")
    if not token:
        error: str = response.get("error_description", response.get("error", "unknown error"))
        raise RuntimeError(f"Failed to get admin token from Keycloak: {error}")
    return token


def keycloak_admin_request(
    *,
    keycloak_url: str,
    admin_token: str,
    method: str,
    path: str,
    data: Any = None,  # noqa: ANN401
    ca_certificate: str | None = None,
) -> tuple[int, bytes]:
    """
    Make an authenticated request to the Keycloak admin API for the 'osac' realm.
    The path is relative to /admin/realms/osac (e.g., "/organizations", "/users/{id}").
    Returns (status_code, response_body).
    """
    url = f"{keycloak_url}/admin/realms/osac{path}"
    args = [
        "curl",
        "-s",
        *_curl_tls_args(ca_certificate),
        "-w",
        "\n%{http_code}",
        "-X",
        method,
        "-H",
        f"Authorization: Bearer {admin_token}",
        "-H",
        "Content-Type: application/json",
    ]
    if data is not None:
        if isinstance(data, str):
            args.extend(["-d", data])
        else:
            args.extend(["-d", json.dumps(data)])

    args.append(url)

    output: str = run(*args)
    lines = output.strip().split("\n")
    status_code = int(lines[-1])
    body = "\n".join(lines[:-1]).encode("utf-8")

    return status_code, body


def wait_for_organization(
    *, keycloak_url: str, admin_token: str, org_name: str, timeout_seconds: int = 60, ca_certificate: str | None = None
) -> str:
    """
    Wait for an organization to be synced to Keycloak and return its ID.
    Polls with exponential backoff until the organization exists or timeout is reached.
    """
    start_time = time.time()
    interval = 1.0
    max_interval = 10.0

    while time.time() - start_time < timeout_seconds:
        query = urlencode({"exact": "true", "search": org_name})
        status, body = keycloak_admin_request(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            method="GET",
            path=f"/organizations?{query}",
            ca_certificate=ca_certificate,
        )

        if status != 200:
            raise RuntimeError(f"Failed to query organizations: status={status} body={body.decode()}")

        orgs: list[dict[str, Any]] = json.loads(body)
        if len(orgs) > 0:
            org_id: str = orgs[0]["id"]
            return org_id

        time.sleep(interval)
        interval = min(interval * 2, max_interval)

    raise RuntimeError(f"Organization '{org_name}' not found in Keycloak after {timeout_seconds}s")


def get_user_id(*, keycloak_url: str, admin_token: str, username: str, ca_certificate: str | None = None) -> str:
    """Get a user's ID by username."""
    query = urlencode({"username": username, "exact": "true"})
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="GET",
        path=f"/users?{query}",
        ca_certificate=ca_certificate,
    )

    if status != 200:
        raise RuntimeError(f"Failed to get user '{username}': status={status} body={body.decode()}")

    users: list[dict[str, Any]] = json.loads(body)
    if len(users) == 0:
        raise RuntimeError(f"User '{username}' not found in Keycloak")

    return users[0]["id"]


def ensure_realm_user(
    *, keycloak_url: str, admin_token: str, username: str, email: str, ca_certificate: str | None = None
) -> str:
    """Create a realm user if missing and return the Keycloak user id."""
    try:
        return get_user_id(
            keycloak_url=keycloak_url, admin_token=admin_token, username=username, ca_certificate=ca_certificate
        )
    except RuntimeError as exc:
        if str(exc) != f"User '{username}' not found in Keycloak":
            raise

    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="POST",
        path="/users",
        data={
            "username": username,
            "enabled": True,
            "email": email,
            "emailVerified": True,
            "firstName": "E2E",
            "lastName": username,
        },
        ca_certificate=ca_certificate,
    )
    if status not in (201, 204, 409):
        raise RuntimeError(f"Failed to create user '{username}': status={status} body={body.decode()}")

    return get_user_id(
        keycloak_url=keycloak_url, admin_token=admin_token, username=username, ca_certificate=ca_certificate
    )


def set_user_password(
    *, keycloak_url: str, admin_token: str, user_id: str, password: str, ca_certificate: str | None = None
) -> None:
    """Set a non-temporary password so ROPC login works on a clean hub."""
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="PUT",
        path=f"/users/{user_id}/reset-password",
        data={"type": "password", "value": password, "temporary": False},
        ca_certificate=ca_certificate,
    )
    if status not in (200, 204):
        raise RuntimeError(f"Failed to set password for user '{user_id}': status={status} body={body.decode()}")


def delete_user_by_username(
    *, keycloak_url: str, admin_token: str, username: str, ca_certificate: str | None = None
) -> None:
    """Delete a realm user if it exists. No-op when the user is already gone."""
    try:
        user_id = get_user_id(
            keycloak_url=keycloak_url, admin_token=admin_token, username=username, ca_certificate=ca_certificate
        )
    except RuntimeError as exc:
        if str(exc) == f"User '{username}' not found in Keycloak":
            return
        raise
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="DELETE",
        path=f"/users/{user_id}",
        ca_certificate=ca_certificate,
    )
    if status not in (200, 204, 404):
        raise RuntimeError(f"Failed to delete user '{username}': status={status} body={body.decode()}")


def provision_organization_password_user(
    *,
    keycloak_url: str,
    admin_token: str,
    org_id: str,
    org_name: str,
    username: str,
    password: str,
    ca_certificate: str | None = None,
) -> None:
    """Create a Keycloak user with a password and add them to the tenant org.

    Clean-hub stand-in for Demo 1 mock-OIDC JIT: installer realm.json only
    ships tenant1/tenant2 users. The organization ``/members`` group is
    required so the JWT includes the organization claim.
    """
    user_id = ensure_realm_user(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        username=username,
        email=f"{username}@e2e.osac.test",
        ca_certificate=ca_certificate,
    )
    set_user_password(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        user_id=user_id,
        password=password,
        ca_certificate=ca_certificate,
    )
    add_user_to_organization(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        org_id=org_id,
        user_id=user_id,
        username=username,
        org_name=org_name,
        ca_certificate=ca_certificate,
    )
    group_id = ensure_organization_group(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        org_id=org_id,
        org_name=org_name,
        ca_certificate=ca_certificate,
    )
    add_user_to_organization_group(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        org_id=org_id,
        group_id=group_id,
        user_id=user_id,
        username=username,
        org_name=org_name,
        ca_certificate=ca_certificate,
    )


def add_user_to_organization(
    *,
    keycloak_url: str,
    admin_token: str,
    org_id: str,
    user_id: str,
    username: str,
    org_name: str,
    ca_certificate: str | None = None,
) -> None:
    """Add a user to a Keycloak organization."""
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="POST",
        path=f"/organizations/{org_id}/members",
        data=user_id,
        ca_certificate=ca_certificate,
    )

    # 201 Created, 204 No Content, or 409 Conflict (already a member) are all acceptable
    # 400 with "Duplicate resource error" is also acceptable (Keycloak returns this when user is already a member)
    if status == 400:
        error_msg = body.decode().lower()
        if "duplicate" not in error_msg:
            raise RuntimeError(
                f"Failed to add user '{username}' to organization '{org_name}': status={status} body={body.decode()}"
            )
    elif status not in (201, 204, 409):
        raise RuntimeError(
            f"Failed to add user '{username}' to organization '{org_name}': status={status} body={body.decode()}"
        )


def ensure_organization_group(
    *, keycloak_url: str, admin_token: str, org_id: str, org_name: str, ca_certificate: str | None = None
) -> str:
    """
    Ensure a /members group exists in the organization and return its ID.
    Creates the group if it doesn't exist.
    """
    group_name = "/members"
    group_payload = {"name": group_name}

    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="POST",
        path=f"/organizations/{org_id}/groups",
        data=group_payload,
        ca_certificate=ca_certificate,
    )

    # 201 Created or 409 Conflict (already exists) are acceptable
    if status == 201:
        group_resp: dict[str, Any] = json.loads(body)
        return group_resp["id"]
    elif status == 409:
        # Group already exists, need to fetch it
        status, body = keycloak_admin_request(
            keycloak_url=keycloak_url,
            admin_token=admin_token,
            method="GET",
            path=f"/organizations/{org_id}/groups",
            ca_certificate=ca_certificate,
        )

        if status != 200:
            raise RuntimeError(
                f"Failed to get groups for organization '{org_name}': status={status} body={body.decode()}"
            )

        groups: list[dict[str, Any]] = json.loads(body)
        for g in groups:
            if g.get("name") == group_name:
                return g["id"]

        raise RuntimeError(f"Failed to find group '{group_name}' in organization '{org_name}'")
    else:
        raise RuntimeError(
            f"Failed to create group '{group_name}' in organization '{org_name}': status={status} body={body.decode()}"
        )


def add_user_to_organization_group(
    *,
    keycloak_url: str,
    admin_token: str,
    org_id: str,
    group_id: str,
    user_id: str,
    username: str,
    org_name: str,
    ca_certificate: str | None = None,
) -> None:
    """Add a user to a group within a Keycloak organization."""
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url,
        admin_token=admin_token,
        method="PUT",
        path=f"/organizations/{org_id}/groups/{group_id}/members/{user_id}",
        ca_certificate=ca_certificate,
    )

    # 200 OK, 201 Created, 204 No Content, or 409 Conflict are all acceptable
    # 400 with "Duplicate resource error" is also acceptable (Keycloak returns this when user is already a member)
    if status == 400:
        error_msg = body.decode().lower()
        if "duplicate" not in error_msg:
            raise RuntimeError(
                f"Failed to add user '{username}' to group in organization '{org_name}': "
                f"status={status} body={body.decode()}"
            )
    elif status not in (200, 201, 204, 409):
        raise RuntimeError(
            f"Failed to add user '{username}' to group in organization '{org_name}': "
            f"status={status} body={body.decode()}"
        )


def wait_for_project_in_keycloak(
    *, keycloak_url: str, admin_token: str, org_id: str, project_name: str, timeout_seconds: int = 300
) -> str:
    """
    Wait for a project (group) to be synced to Keycloak and return its ID.
    Polls with exponential backoff until the project exists or timeout is reached.
    Default timeout increased to 300s (5 minutes) to accommodate sync delays.
    """
    start_time = time.time()
    interval = 1.0
    max_interval = 10.0
    last_groups: list[dict[str, Any]] = []

    while time.time() - start_time < timeout_seconds:
        status, body = keycloak_admin_request(
            keycloak_url=keycloak_url, admin_token=admin_token, method="GET", path=f"/organizations/{org_id}/groups"
        )

        if status != 200:
            raise RuntimeError(f"Failed to query organization groups: status={status} body={body.decode()}")

        groups: list[dict[str, Any]] = json.loads(body)
        last_groups = groups  # Save for debugging if we time out

        # Try multiple name formats in case the sync uses different conventions
        for group in groups:
            group_name = group.get("name", "")
            if group_name in (f"/{project_name}", project_name):
                group_id: str = group["id"]
                return group_id

        time.sleep(interval)
        interval = min(interval * 2, max_interval)

    # Debug output to help diagnose sync issues
    group_names = [g.get("name", "<unnamed>") for g in last_groups]
    raise RuntimeError(
        f"Project group '/{project_name}' (or variant) not found in Keycloak after {timeout_seconds}s. "
        f"Organization ID: {org_id}. Found {len(last_groups)} groups: {group_names}"
    )


def check_project_not_in_keycloak(*, keycloak_url: str, admin_token: str, org_id: str, project_name: str) -> bool:
    """
    Check that a project (group) does NOT exist in Keycloak.
    Returns True if the project is not found, False if it exists.
    """
    status, body = keycloak_admin_request(
        keycloak_url=keycloak_url, admin_token=admin_token, method="GET", path=f"/organizations/{org_id}/groups"
    )

    if status != 200:
        raise RuntimeError(f"Failed to query organization groups: status={status} body={body.decode()}")

    groups: list[dict[str, Any]] = json.loads(body)
    for group in groups:
        group_name = group.get("name", "")
        if group_name in (f"/{project_name}", project_name):
            return False
    return True


def wait_for_project_not_in_keycloak(
    *, keycloak_url: str, admin_token: str, org_id: str, project_name: str, timeout_seconds: int = 300
) -> None:
    """
    Wait for a project (group) to be removed from Keycloak.
    Polls with exponential backoff until the project is removed or timeout is reached.
    Default timeout is 300s (5 minutes) to accommodate sync delays.
    """
    start_time = time.time()
    interval = 1.0
    max_interval = 10.0

    while time.time() - start_time < timeout_seconds:
        if check_project_not_in_keycloak(
            keycloak_url=keycloak_url, admin_token=admin_token, org_id=org_id, project_name=project_name
        ):
            return  # Project successfully removed

        time.sleep(interval)
        interval = min(interval * 2, max_interval)

    raise RuntimeError(
        f"Project group '/{project_name}' (or variant) still exists in Keycloak after {timeout_seconds}s. "
        f"Organization ID: {org_id}."
    )
