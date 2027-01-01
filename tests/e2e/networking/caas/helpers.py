from __future__ import annotations

import json
import subprocess
import time
from collections.abc import Callable

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind


def _recover_created_id(grpc: GRPCClient, *, service: str, name: str, resource_kind: WaitResourceKind) -> str:
    """Resolve an accepted create whose response did not reach the test."""

    def matching_ids() -> list[str]:
        items = grpc.list_with_filter(
            service=f"{service}/List", filter_expr=f"this.metadata.name == {json.dumps(name)}"
        )
        return [str(item["id"]) for item in items if item.get("id") and item.get("metadata", {}).get("name") == name]

    matches = poll_until(
        fn=matching_ids,
        until=bool,
        retries=10,
        delay=1,
        description=f"recover {resource_kind.value} {name} after create failure",
        retry_on_error=True,
        resource_kind=resource_kind,
        resource_id=name,
    )
    if len(matches) != 1:
        raise RuntimeError(f"Expected one {resource_kind.value} named {name!r}, found {len(matches)}")
    return matches[0]


def create_tracked(
    grpc: GRPCClient,
    identity: dict[str, str],
    *,
    service: str,
    name_key: str,
    id_key: str,
    name: str,
    resource_kind: WaitResourceKind,
    create: Callable[[], str],
) -> None:
    """Retain a unique name before create so an accepted resource remains cleanable."""
    identity[name_key] = name
    try:
        identity[id_key] = create()
    except Exception as create_error:
        try:
            identity[id_key] = _recover_created_id(grpc, service=service, name=name, resource_kind=resource_kind)
        except Exception as recovery_error:
            create_error.add_note(f"Could not recover {resource_kind.value} {name!r} for cleanup: {recovery_error}")
        raise


def delete_cluster(cli: OsacCLI, uuid: str) -> None:
    """Delete a cluster, tolerating a lost response once a retry proves it is gone."""
    for attempt in range(3):
        try:
            cli.delete_cluster(uuid=uuid)
            return
        except subprocess.SubprocessError as exc:
            if _cluster_is_absent(exc):
                if attempt == 0:
                    raise
                return
            if attempt == 2:
                raise
            time.sleep(5)


def _cluster_is_absent(exc: subprocess.SubprocessError) -> bool:
    """Recognize the CLI's not-found response without hiding other delete failures."""
    if not isinstance(exc, subprocess.CalledProcessError):
        return False
    output = f"{exc.stdout or ''}\n{exc.stderr or ''}".lower()
    return "doesn't exist" in output or "not found" in output or "notfound" in output
