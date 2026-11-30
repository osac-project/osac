"""Deployed whole-cluster upgrade through one public API request."""

from __future__ import annotations

import logging
import sys

import pytest

from tests.e2e.caas.regression import cluster_upgrade as upgrade
from tests.e2e.caas.sanity.test_cluster_create import (
    RHCOS_IMAGE,
    TEST_RELEASE_IMAGE,
    _assert_cluster_deleted,
    _ClusterResources,
    assert_cluster_with_two_node_sets_available,
)
from tests.e2e.core.failure_report import capture_failure, capture_snapshot
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cluster_deletion_without_cleanup,
    wait_for_cluster_grpc_removal,
    wait_for_cluster_order_cr,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import MeteringCollector
from tests.e2e.core.osac_cli import OsacCLI

pytestmark = pytest.mark.regression

INSTANCE_TYPES = {"compute": "ci-worker-bm", "gpu": "ci-worker-bm-gpu"}
logger = logging.getLogger(__name__)


def _delete_test_cluster(
    *,
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s: K8sClient,
    metering: MeteringCollector,
    uuid: str,
    co_name: str | None,
    resources: _ClusterResources | None,
) -> None:
    """Use the full natural teardown oracle when installation reached readiness."""
    cli.delete_cluster(uuid=uuid)
    if resources is not None:
        _assert_cluster_deleted(grpc=grpc, k8s=k8s, metering=metering, uuid=uuid, cluster=resources)
    else:
        if co_name is not None:
            wait_for_cluster_deletion_without_cleanup(k8s=k8s, name=co_name)
        wait_for_cluster_grpc_removal(grpc=grpc, uuid=uuid)


@pytest.mark.metering
@pytest.mark.skip(reason="OSAC-7235 upgrade assertions are added in the next task commit")
def test_whole_cluster_upgrade(
    request: pytest.FixtureRequest,
    cli: OsacCLI,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    cluster_template: str,
    pull_secret_name: str,
    ssh_key_secret: str,
    metering: MeteringCollector,
) -> None:
    """Create one two-node-set tenant cluster for the upgrade journey."""
    uuid = ""
    co_name: str | None = None
    resources: _ClusterResources | None = None
    try:
        for instance_type in INSTANCE_TYPES.values():
            private_grpc.ensure_bare_metal_instance_type(name=instance_type)
        disk_image = private_grpc.ensure_disk_image(name="rhcos-4-22", source_ref=RHCOS_IMAGE)
        version = private_grpc.ensure_cluster_version(
            version="4.22.0-rhcos", image=TEST_RELEASE_IMAGE, disk_image=disk_image
        )
        uuid = cli.create_cluster(
            name=unique_name("e2e-cluster-upgrade"),
            template=cluster_template,
            version=version["name"],
            node_sets={
                node_set: {"size": 1, "baremetal_instance_type": {"name": instance_type}}
                for node_set, instance_type in INSTANCE_TYPES.items()
            },
            pull_secret=pull_secret_name,
            ssh_key=ssh_key_secret,
        )
        co_name = wait_for_cluster_order_cr(k8s=k8s_hub_client, uuid=uuid)
        resources = assert_cluster_with_two_node_sets_available(
            grpc=grpc, k8s=k8s_hub_client, metering=metering, uuid=uuid, instance_types=INSTANCE_TYPES
        )
        refs = upgrade.cluster_references(
            k8s=k8s_hub_client, uuid=uuid, resources=resources, expected_node_sets=set(INSTANCE_TYPES)
        )
        source_catalog = private_grpc.get_cluster_version(version_id=version["id"])["object"]
        baseline, source = upgrade.wait_for_ready_baseline(
            grpc=grpc,
            k8s=k8s_hub_client,
            refs=refs,
            source_catalog=source_catalog,
            expected_node_sets=set(INSTANCE_TYPES),
        )
        logger.info(
            "CaaS upgrade baseline ready: release=%s image=%s node_sets=%s",
            source,
            baseline["hosted"]["spec"]["release"]["image"],
            sorted(INSTANCE_TYPES),
        )
        capture_snapshot(request.config, request.node.nodeid)
    except (Exception, pytest.fail.Exception) as exc:
        capture_failure(request.config, exc, request.node.nodeid)
        raise
    finally:
        test_failed = sys.exc_info()[0] is not None
        if uuid:
            try:
                _delete_test_cluster(
                    cli=cli,
                    grpc=grpc,
                    k8s=k8s_hub_client,
                    metering=metering,
                    uuid=uuid,
                    co_name=co_name,
                    resources=resources,
                )
            except (Exception, pytest.fail.Exception) as exc:
                if test_failed:
                    logger.error("Cluster cleanup failed after test failure: %s", type(exc).__name__)
                else:
                    capture_failure(request.config, exc, request.node.nodeid)
                    raise
