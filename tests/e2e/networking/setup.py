"""Idempotent setup of the shared routed ExternalIPPool."""

from __future__ import annotations

import subprocess
from typing import Any

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

POOL_READY_STATES: frozenset[str] = frozenset({"EXTERNAL_IP_POOL_STATE_READY"})


def ensure_external_ip_pool(
    private_grpc: GRPCClient, *, name: str, cidr: str, allow_create: bool, retries: int = 60, delay: int = 10
) -> str:
    """Return the ID of a READY pool whose only CIDR is the configured range.

    The Netris suites resolve the pool using the same single-CIDR match. Only
    callers running in hosted Netris CI may create the pool if it is missing.
    """

    def list_pools() -> list[dict[str, Any]]:
        return private_grpc.call(service=f"{PRIVATE_API}.ExternalIPPools/List").get("items", [])

    def matching_pool(items: list[dict[str, Any]]) -> dict[str, Any] | None:
        return next((item for item in items if item.get("spec", {}).get("cidrs") == [cidr]), None)

    items = list_pools()
    existing = matching_pool(items)
    if existing is not None:
        pool_id: str = existing["id"]
    else:
        if any(
            item.get("metadata", {}).get("name") == name or cidr in item.get("spec", {}).get("cidrs", [])
            for item in items
        ):
            raise RuntimeError(
                "ExternalIPPool name or CIDR conflicts with an existing pool; "
                "check OSAC_EXTERNAL_IP_POOL and OSAC_EXTERNAL_IP_POOL_CIDR with the pool owner"
            )
        if not allow_create:
            raise RuntimeError("No matching ExternalIPPool; pre-provision the configured pool outside hosted Netris CI")
        try:
            pool_id = private_grpc.create_external_ip_pool(name=name, cidrs=[cidr])
        except subprocess.CalledProcessError:
            # A concurrent session may have created it: the server rejects a duplicate name
            # (AlreadyExists) and an overlapping CIDR (InvalidArgument). Adopt that pool.
            raced = matching_pool(list_pools())
            if raced is None:
                raise
            pool_id = raced["id"]

    poll_until(
        fn=lambda: private_grpc.get_external_ip_pool(pool_id=pool_id).get("object", {}).get("status", {}).get("state"),
        until=lambda state: state in POOL_READY_STATES,
        retries=retries,
        delay=delay,
        description=f"ExternalIPPool {pool_id} to become READY",
        resource_kind=WaitResourceKind.EXTERNAL_IP_POOL,
        resource_id=pool_id,
    )
    return pool_id
