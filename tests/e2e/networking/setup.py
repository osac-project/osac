"""Idempotent setup of the shared routed ExternalIPPool."""

from __future__ import annotations

import subprocess
from typing import Any

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

POOL_READY_STATES: frozenset[str] = frozenset({"EXTERNAL_IP_POOL_STATE_READY"})


def ensure_external_ip_pool(
    private_grpc: GRPCClient, *, name: str, cidr: str, retries: int = 60, delay: int = 10
) -> str:
    """Return the id of a READY ExternalIPPool for ``cidr``, creating it when absent.

    A pool that already has the CIDR is adopted whatever its name, so a re-run or a pool
    created by older tooling does not get a duplicate. A pool with the same name but a
    different CIDR is a conflict and fails the run.
    """
    items: list[dict[str, Any]] = private_grpc.call(service=f"{PRIVATE_API}.ExternalIPPools/List").get("items", [])

    by_cidr = next((item for item in items if cidr in item.get("spec", {}).get("cidrs", [])), None)
    by_name = next((item for item in items if item.get("metadata", {}).get("name") == name), None)

    if by_cidr is not None:
        pool_id: str = by_cidr["id"]
    elif by_name is not None:
        existing = by_name.get("spec", {}).get("cidrs", [])
        raise RuntimeError(
            f"ExternalIPPool '{name}' already exists with CIDRs {existing}, expected {cidr}; "
            "delete it or change OSAC_EXTERNAL_IP_POOL / OSAC_EXTERNAL_IP_POOL_CIDR"
        )
    else:
        try:
            pool_id = private_grpc.create_external_ip_pool(name=name, cidrs=[cidr])
        except subprocess.CalledProcessError:
            # A concurrent session may have created it: the server rejects a duplicate name
            # (AlreadyExists) and an overlapping CIDR (InvalidArgument). Adopt that pool.
            raced = next(
                (
                    item
                    for item in private_grpc.call(service=f"{PRIVATE_API}.ExternalIPPools/List").get("items", [])
                    if cidr in item.get("spec", {}).get("cidrs", [])
                ),
                None,
            )
            if raced is None:
                raise
            pool_id = raced["id"]

    poll_until(
        fn=lambda: private_grpc.get_external_ip_pool(pool_id=pool_id).get("object", {}).get("status", {}).get("state"),
        until=lambda state: state in POOL_READY_STATES,
        retries=retries,
        delay=delay,
        description=f"ExternalIPPool {pool_id} ({name}, {cidr}) to become READY",
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=pool_id,
    )
    return pool_id
