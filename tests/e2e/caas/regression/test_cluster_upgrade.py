"""Deployed whole-cluster upgrade through one public API request."""

from __future__ import annotations

import logging
import os
import sys
import tempfile
import time
from contextlib import ExitStack
from datetime import UTC, datetime
from functools import partial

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
from tests.e2e.core.failures import classify
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cluster_deletion_without_cleanup,
    wait_for_cluster_grpc_removal,
    wait_for_cluster_order_cr,
    wait_for_hosted_cluster_kubeconfig,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import MeteringCollector
from tests.e2e.core.osac_cli import OsacCLI

pytestmark = pytest.mark.regression

INSTANCE_TYPES = {"compute": "ci-worker-bm", "gpu": "ci-worker-bm-gpu"}
SOURCE_VERSION = "4.22.0-rhcos"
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
def test_whole_cluster_upgrade(
    request: pytest.FixtureRequest,
    cli: OsacCLI,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    jwt_grpc_tenant1: GRPCClient,
    k8s_hub_client: K8sClient,
    cluster_template: str,
    pull_secret_name: str,
    ssh_key_secret: str,
    metering: MeteringCollector,
) -> None:
    """Upgrade the control plane and both owned NodePools with one public request."""
    uuid = ""
    co_name: str | None = None
    resources: _ClusterResources | None = None
    created_target_id: str | None = None
    try:
        upgrade.assert_target_compatible(source_version=SOURCE_VERSION, target_version=upgrade.TARGET_VERSION)
        for instance_type in INSTANCE_TYPES.values():
            private_grpc.ensure_bare_metal_instance_type(name=instance_type)
        disk_image = private_grpc.ensure_disk_image(name="rhcos-4-22", source_ref=RHCOS_IMAGE)
        version = private_grpc.ensure_cluster_version(
            version=SOURCE_VERSION, image=TEST_RELEASE_IMAGE, disk_image=disk_image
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
        target, target_created = upgrade.catalog_target(
            private_grpc=private_grpc,
            source_version=source_catalog["spec"]["version"],
            target_version=upgrade.TARGET_VERSION,
            target_image=upgrade.TARGET_IMAGE,
            disk_image=disk_image,
        )
        if target_created:
            created_target_id = target["id"]
        target_release = upgrade.release_version(upgrade.TARGET_VERSION)
        assert target["image"] != source_catalog["spec"]["image"], "Target release image equals source image"
        node_counts = {name: int(pool["spec"]["replicas"]) for name, pool in baseline["pools"].items()}
        logger.info(
            "CaaS upgrade target: catalog_version=%s image=%s created=%s node_counts=%s deployed_revision=%s",
            upgrade.TARGET_VERSION,
            target["image"],
            target_created,
            node_counts,
            os.environ.get("OSAC_DEPLOYED_REVISION", "unreported"),
        )

        with ExitStack() as stack:

            def no_intervention() -> None:
                pass

            on_poll = no_intervention
            if any(count == 1 for count in node_counts.values()):
                kubeconfig = wait_for_hosted_cluster_kubeconfig(
                    k8s=k8s_hub_client, hosted_cluster_namespace=refs.namespace, hosted_cluster_name=refs.hosted_name
                )
                kubeconfig_file = stack.enter_context(
                    tempfile.NamedTemporaryFile(prefix="osac-upgrade-guest-", suffix=".kubeconfig")
                )
                kubeconfig_file.write(kubeconfig)
                kubeconfig_file.flush()
                guest_k8s = K8sClient(
                    namespace=upgrade.MIGRATOR_NAMESPACE, kubeconfig=kubeconfig_file.name, as_system_admin=False
                )
                upgrade.patch_migrator_pdb(workload_k8s=guest_k8s)
                on_poll = partial(upgrade.patch_migrator_pdb, workload_k8s=guest_k8s, required=False)
                logger.info(
                    "CaaS single-worker intervention: guest %s/migrator PDB minAvailable=0, maxUnavailable unset; "
                    "reapply during progress polling",
                    upgrade.MIGRATOR_NAMESPACE,
                )

            requested_utc = datetime.now(UTC).isoformat()
            request_started = time.monotonic()
            response = jwt_grpc_tenant1.call(
                service="osac.public.v1.Clusters/Update",
                data={
                    "object": {"id": uuid, "spec": {"version": {"name": target["name"]}}},
                    "updateMask": {"paths": ["spec.version"]},
                },
            )
            accepted_at = time.monotonic()
            updated = response["object"]
            assert updated.get("spec", {}).get("version", {}).get("name") == target["name"]
            history = updated.get("status", {}).get("upgradeHistory", [])
            assert len(history) == 1, "Accepted Update did not return one aggregate history entry"
            accepted_time = history[0].get("acceptedTime", "")
            assert accepted_time, "Accepted Update has no history acceptedTime"
            assert history[0].get("sourceVersion") == source
            assert history[0].get("targetVersion") == target_release
            assert updated.get("status", {}).get("versionTransitionTime") == accepted_time
            logger.info(
                "CaaS upgrade accepted: requested_utc=%s accepted_utc=%s rpc_seconds=%d state=%s",
                requested_utc,
                accepted_time,
                int(accepted_at - request_started),
                history[0].get("state", ""),
            )
            final_public = upgrade.wait_for_upgrade(
                grpc=grpc,
                refs=refs,
                source=source,
                target=target_release,
                target_name=target["name"],
                accepted=accepted_time,
                accepted_at=accepted_at,
                node_counts=node_counts,
                on_poll=on_poll,
            )
            final_hypershift = upgrade.wait_for_final_hypershift(
                grpc=grpc, k8s=k8s_hub_client, refs=refs, target=target_release, target_image=target["image"]
            )
            logger.info(
                "CaaS upgrade succeeded: elapsed_seconds=%d public_state=%s hyper_shift_version=%s "
                "new_provision_jobs=%s",
                int(time.monotonic() - accepted_at),
                final_public["status"]["upgradeHistory"][0]["state"],
                final_hypershift["hosted"]["status"]["version"]["history"][0]["version"],
                upgrade.new_provision_jobs(before=baseline, after=final_hypershift),
            )
        capture_snapshot(request.config, request.node.nodeid)
    except (Exception, pytest.fail.Exception) as exc:
        capture_failure(request.config, exc, request.node.nodeid)
        raise
    finally:
        test_failed = sys.exc_info()[0] is not None
        cleanup_error: BaseException | None = None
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
                cleanup_error = exc
        if created_target_id and cleanup_error is None:
            try:
                private_grpc.delete_cluster_version(version_id=created_target_id)
            except (Exception, pytest.fail.Exception) as exc:
                cleanup_error = exc
        if cleanup_error is not None:
            if test_failed:
                logger.error("Cleanup failed after test failure: %s", classify(cleanup_error).summary)
            else:
                capture_failure(request.config, cleanup_error, request.node.nodeid)
                raise cleanup_error
