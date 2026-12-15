"""Idempotent registration of the storage backend and tiers the E2E session needs."""

from __future__ import annotations

import json
import re
import subprocess

from tests.e2e.core.grpc_client import GRPCClient, _retry_transport
from tests.e2e.core.sanitize import register_endpoint, sanitize_text


def _is_already_exists(error: subprocess.CalledProcessError) -> bool:
    return bool(re.search(r"Code:\s*AlreadyExists", (error.stdout or "") + (error.stderr or "")))


def _redacted_output(error: subprocess.CalledProcessError, secret: str) -> str:
    output = (error.stderr or "") + (error.stdout or "")
    if secret:
        # grpcurl echoes the JSON request, which escapes the secret: redact that form first.
        for form in (json.dumps(secret)[1:-1], secret):
            output = output.replace(form, "***")
    # The shared sanitizer also drops the backend endpoint and any other credential.
    return sanitize_text(output)


def _find_backend_id(private_grpc: GRPCClient, name: str) -> str | None:
    for item in private_grpc.list_storage_backends():
        if item.get("metadata", {}).get("name") == name:
            return item["id"]
    return None


def ensure_storage_backend_and_tiers(
    private_grpc: GRPCClient,
    *,
    backend_name: str,
    provider: str,
    endpoint: str,
    username: str,
    password: str,
    nfs_tier: str | None,
    block_tier: str | None,
) -> None:
    """Register the storage backend and its NFS and BLOCK tiers, tolerating ones that already exist.

    The password is redacted from every error raised here: grpcurl echoes the request, credentials
    included, in the failed command and its output, so none of that is re-raised.
    Empty username and password register a backend without credentials; one without the other is refused.
    """
    __tracebackhide__ = True  # the frame's locals hold the password
    if bool(username) != bool(password):
        raise ValueError(f"Storage backend '{backend_name}' needs both username and password, or neither")
    register_endpoint(endpoint)
    # The session's first private-API call when storage is set: retry the route converging after install.
    backend_id = _retry_transport(
        lambda: _find_backend_id(private_grpc, backend_name), f"list storage backends for '{backend_name}'"
    )
    if backend_id is None:
        try:
            backend_id = private_grpc.create_storage_backend(
                name=backend_name, provider=provider, endpoint=endpoint, username=username, password=password
            )
        except subprocess.CalledProcessError as e:
            if not _is_already_exists(e):
                detail = _redacted_output(e, password)
                raise RuntimeError(f"Failed to create storage backend '{backend_name}': {detail}") from None
            backend_id = _find_backend_id(private_grpc, backend_name)
            if backend_id is None:
                raise RuntimeError(
                    f"Storage backend '{backend_name}' reported AlreadyExists but is not listed"
                ) from None

    for tier, protocol in ((nfs_tier, "STORAGE_PROTOCOL_NFS"), (block_tier, "STORAGE_PROTOCOL_BLOCK")):
        if not tier:
            continue
        try:
            private_grpc.get_storage_tier(name=tier)
        except ValueError:
            try:
                private_grpc.create_storage_tier(name=tier, backend_id=backend_id, protocol=protocol)
                continue  # create_storage_tier sets the tier's quota default
            except subprocess.CalledProcessError as e:
                if not _is_already_exists(e):
                    detail = _redacted_output(e, password)
                    raise RuntimeError(f"Failed to create storage tier '{tier}': {detail}") from None
        # A reused tier may lack its quota default (an earlier run can fail between the
        # create and the default); without it, volumes on the tier are refused under quota.
        dimension = f"storage.{tier}.gib"
        if private_grpc.get_quota_default(dimension=dimension) is None:
            private_grpc.set_quota_default(dimension=dimension)
