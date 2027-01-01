"""Record explicit E2E resource lifecycles in the parent conformance journal."""

from __future__ import annotations

import os
import re
import subprocess
from collections.abc import Callable, Iterable
from pathlib import Path
from typing import Any, TypeVar

from tests.conformance.cleaner import Cleaner
from tests.conformance.errors import ConfigError
from tests.conformance.model import CreationPath, ObjectState

_T = TypeVar("_T")


def child_cleaner() -> Cleaner | None:
    run_id = os.environ.get("OSAC_CONFORMANCE_RUN_ID")
    results = os.environ.get("OSAC_CONFORMANCE_RESULTS_DIR")
    if not run_id and not results:
        return None
    if not run_id or not results:
        raise ConfigError(["E2E resource tracking requires the conformance run ID and results directory"])
    return Cleaner(Path(results), run_id)


def grpc_status(error: subprocess.CalledProcessError, code: str) -> bool:
    """Match an explicit RPC status, not an arbitrary transport failure."""
    output = f"{error.stderr or ''}\n{error.stdout or ''}"
    return bool(
        re.search(rf"(?m)^\s*Code:\s*{code}\s*$", output) or re.search(rf"\brpc error: code = {code} desc = ", output)
    )


def track_create(kind: str, name: str, create: Callable[[], _T], identity: Callable[[_T], str]) -> _T:
    cleaner = child_cleaner()
    if cleaner is None:
        return create()
    record_id = cleaner.record(creation_path=CreationPath.E2E, object=kind, name=name, owner="e2e")
    try:
        result = create()
    except subprocess.CalledProcessError as exc:
        if any(grpc_status(exc, code) for code in ("AlreadyExists", "InvalidArgument", "PermissionDenied")):
            cleaner.rejected(record_id)
        raise
    # Timeouts, lost output and parse errors leave PENDING, even when the
    # fixture suppresses an exception or has no safe address to delete.
    cleaner.created(record_id, identity(result))
    return result


def finish(kind: str, identity: str, state: ObjectState = ObjectState.DELETED) -> None:
    if identity and (cleaner := child_cleaner()) is not None:
        cleaner.finish_e2e(kind, identity, state)


def mark_kept(identities: Iterable[str], *, secret_names: Iterable[str] = ()) -> None:
    """Mark the confirmed resources of a fixture that intentionally skipped teardown."""
    if (cleaner := child_cleaner()) is None:
        return
    ids, secrets = set(identities), set(secret_names)
    for record in cleaner.records():
        if (
            record.creation_path is CreationPath.E2E
            and record.state is ObjectState.CREATED
            and (record.api_id in ids or (record.object == "Secret" and record.name in secrets))
        ):
            cleaner.finish_e2e(record.object, record.api_id, ObjectState.KEPT)


def track_automatic(kind: str, item: dict[str, Any], *, workload_id: str) -> bool:
    """Record only controller-created dependents of this workload."""
    cleaner = child_cleaner()
    if cleaner is None:
        return True
    meta = item.get("metadata", {})
    labels = meta.get("labels", {})
    if (
        meta.get("creator") != "system"
        or labels.get("osac.openshift.io/auto-created") != "true"
        or labels.get("osac.openshift.io/auto-created-for") != workload_id
    ):
        return False
    identity = item["id"]
    records = cleaner.records()
    if not any(
        r.creation_path is CreationPath.E2E
        and r.object in ("ComputeInstance", "BareMetalInstance")
        and r.api_id == workload_id
        and r.state is ObjectState.CREATED
        for r in records
    ):
        return False
    if not any(r.creation_path is CreationPath.E2E and r.object == kind and r.api_id == identity for r in records):
        track_create(kind, meta["name"], lambda: identity, str)
    return True
