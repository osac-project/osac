from __future__ import annotations

import time
from datetime import UTC, datetime

import pytest

from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_compute_instance_deletion,
    wait_for_cr,
    wait_for_restart,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.osac_cli import OsacCLI

pytestmark = pytest.mark.sanity


def test_compute_instance_restart_past_timestamp_ignored(
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    vm_template: str,
    default_network_attachment: dict[str, object],
) -> None:
    name = unique_name("e2e-ci")
    uuid: str = cli.create_compute_instance(
        template=vm_template, name=name, network_attachments=[default_network_attachment]
    )
    ci_name: str | None = None
    try:
        ci_name = wait_for_cr(k8s=k8s_hub_client, uuid=uuid)
        wait_for_running(k8s=k8s_hub_client, name=ci_name)

        # Do a real restart first
        initial_last_restarted: str = k8s_hub_client.get_compute_instance_last_restarted_at(name=ci_name)
        restart_ts: str = datetime.now(tz=UTC).strftime("%Y-%m-%dT%H:%M:%SZ")
        grpc.update_restart(uuid=uuid, template=vm_template, timestamp=restart_ts)
        wait_for_restart(k8s=k8s_hub_client, name=ci_name, initial=initial_last_restarted, restart_ts=restart_ts)

        # Past timestamp should be ignored
        saved_last_restarted: str = k8s_hub_client.get_compute_instance_last_restarted_at(name=ci_name)
        grpc.update_restart(uuid=uuid, template=vm_template, timestamp="2020-01-01T00:00:00Z")
        time.sleep(15)

        current_last_restarted: str = k8s_hub_client.get_compute_instance_last_restarted_at(name=ci_name)
        assert current_last_restarted == saved_last_restarted, (
            f"Past timestamp should be ignored: was {saved_last_restarted!r}, now {current_last_restarted!r}"
        )
    finally:
        cli.delete_compute_instance(uuid=uuid)
        wait_for_compute_instance_deletion(grpc=grpc, k8s=k8s_hub_client, uuid=uuid, name=ci_name)
