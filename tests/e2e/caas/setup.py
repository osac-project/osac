"""Waits on CaaS objects the E2E session needs before the suites run."""

from __future__ import annotations

from typing import Any

from tests.e2e.core.grpc_client import PRIVATE_API, GRPCClient
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind


def wait_for_cluster_template(private_grpc: GRPCClient, *, name: str, retries: int = 40, delay: int = 15) -> None:
    """Wait until AAP has published the ClusterTemplate ``name``."""

    def listed() -> bool:
        items: list[dict[str, Any]] = private_grpc.call(service=f"{PRIVATE_API}.ClusterTemplates/List").get("items", [])
        return any(item.get("metadata", {}).get("name") == name for item in items)

    poll_until(
        fn=listed,
        until=bool,
        retries=retries,
        delay=delay,
        retry_on_error=True,
        description=(
            f"ClusterTemplate '{name}' to be published by AAP (check the osac-publish-templates AAP job output)"
        ),
        resource_kind=WaitResourceKind.CLUSTER_TEMPLATE,
        resource_id=name,
    )
