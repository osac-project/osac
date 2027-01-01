from __future__ import annotations

import contextlib
import json
import logging
from collections.abc import Iterator
from functools import partial
from typing import Any

import pytest

from tests.e2e.core.failure_report import capture_failure, capture_snapshot
from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import delete_instance_type_if_present, unique_name
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.osac_watch import watch_osac_changes
from tests.e2e.core.runner import poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.caas.helpers import delete_cluster

pytestmark = [pytest.mark.regression, pytest.mark.requires_caas]
logger = logging.getLogger(__name__)


@pytest.fixture
def vm_worker_instance_type(private_grpc: GRPCClient) -> Iterator[str]:
    """Provide a shared VM instance type sized for OpenShift workers."""
    name = unique_name("e2e-caas-vm")
    try:
        private_grpc.create_instance_type(name=name, vcpus=4, memory_gib=12)
        yield name
    finally:
        delete_instance_type_if_present(grpc=private_grpc, name=name)


def test_cluster_create_with_vm_workers(
    cli: OsacCLI,
    cluster_template: str,
    caas_cluster_version: dict[str, str],
    pull_secret_name: str,
    ssh_key_secret: str,
    vm_worker_instance_type: str,
    caas_netris_network: dict[str, str],
    request: pytest.FixtureRequest,
) -> None:
    """Create and delete a two-VM-worker Cluster through the tenant CLI."""
    watches = contextlib.ExitStack()
    request.addfinalizer(watches.close)
    logger.info("CaaS: creating cluster with two VM workers")
    cluster_name = unique_name("e2e-vm-workers")

    def get_cluster(key: str) -> dict[str, Any] | list[dict[str, Any]]:
        return json.loads(cli._run("get", "cluster", key, "-o", "json"))

    def check_network(cluster: dict[str, Any]) -> None:
        attachment = cluster["spec"]["network_attachment"]
        assert attachment["subnet"]["id"] == caas_netris_network["sub_a_id"]
        assert caas_netris_network["sg_id"] in {group["id"] for group in attachment["security_groups"]}

    def delete_and_wait(target: str) -> None:
        logger.info("CaaS: deleting VM-worker cluster %s", target)
        capture_snapshot(request.config, request.node.nodeid, ids={"cluster": target})
        try:
            delete_cluster(cli, target)
            poll_until(
                fn=lambda: get_cluster(target),
                until=lambda objects: objects == [],
                retries=180,
                delay=10,
                description=f"VM-worker Cluster {target} deletion",
                retry_on_error=True,
                resource_kind=WaitResourceKind.CLUSTER,
                resource_id=target,
            )
        except Exception as exc:
            capture_failure(request.config, exc, request.node.nodeid, phase="teardown")
            raise

    try:
        cluster_id = cli.create_cluster(
            name=cluster_name,
            template=cluster_template,
            version=caas_cluster_version["name"],
            pull_secret=pull_secret_name,
            ssh_key=ssh_key_secret,
            node_sets=[f"name=workers,size=2,vm-instance-type={vm_worker_instance_type}"],
            network_attachment=f"subnet={caas_netris_network['subnet_name']},security-groups={caas_netris_network['sg_name']}",
        )
    except Exception as create_error:
        # A lost response can leave a Cluster that still needs cleanup.
        try:
            found = poll_until(
                fn=lambda: get_cluster(cluster_name),
                until=bool,
                retries=10,
                delay=1,
                description=f"recover VM-worker Cluster {cluster_name}",
                retry_on_error=True,
                resource_kind=WaitResourceKind.CLUSTER,
                resource_id=cluster_name,
            )
            assert isinstance(found, dict) and found["metadata"]["name"] == cluster_name
            # Match the test's unique instance type before scheduling cleanup of a recovered Cluster.
            worker = found["spec"]["node_sets"]["workers"]
            assert worker["virtual_machine"]["instance_type"]["name"] == vm_worker_instance_type
            request.addfinalizer(partial(delete_and_wait, found["id"]))
            check_network(found)
        except Exception as recovery_error:
            create_error.add_note(f"Could not recover Cluster {cluster_name} for cleanup: {recovery_error}")
        raise

    request.addfinalizer(partial(delete_and_wait, cluster_id))
    watches.enter_context(watch_osac_changes(cli, kind="cluster", object_id=cluster_id))

    def read_cluster() -> dict[str, Any]:
        cluster = get_cluster(cluster_id)
        assert isinstance(cluster, dict) and cluster["id"] == cluster_id
        check_network(cluster)
        if cluster.get("status", {}).get("state") == "CLUSTER_STATE_FAILED":
            raise E2EFailure(Kind.STUCK_STATE, "VM-worker Cluster entered Failed state", ids={"cluster": cluster_id})
        return cluster

    cluster = poll_until(
        fn=read_cluster,
        until=lambda obj: (
            obj.get("status", {}).get("state") == "CLUSTER_STATE_READY"
            and obj["status"].get("node_sets", {}).get("workers", {}).get("size") == 2
        ),
        retries=240,
        delay=15,
        description=f"Cluster {cluster_id} Ready with 2 VM workers",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER,
        resource_id=cluster_id,
    )
    node_sets = cluster["spec"]["node_sets"]
    assert set(node_sets) == {"workers"}
    workers = node_sets["workers"]
    assert workers["size"] == 2
    assert workers["virtual_machine"]["instance_type"]["name"] == vm_worker_instance_type
    assert cluster["status"]["api_url"]
