from __future__ import annotations

import contextlib
import logging
import os
import subprocess
import sys
import time
from collections.abc import Callable
from datetime import UTC, datetime

import pytest

from tests.e2e.caas.add_on_operators import (
    _assert_cluster_add_on_operators_installed,
    _ensure_published_operators,
    _restore_operator_publication,
)
from tests.e2e.caas.regression import cluster_upgrade as upgrade
from tests.e2e.caas.sanity.test_cluster_create import (
    _assert_cluster_deleted,
    _ClusterResources,
    assert_cluster_with_two_node_sets_available,
)
from tests.e2e.core.failure_report import capture_failure, capture_snapshot
from tests.e2e.core.failures import classify
from tests.e2e.core.fulfillment_trust import assert_cluster_trust, assert_management_tls
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    assert_grpc_rejected,
    unique_name,
    wait_for_cluster_deletion_without_cleanup,
    wait_for_cluster_grpc_removal,
    wait_for_cluster_ready,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import MeteringCollector
from tests.e2e.core.osac_cli import OsacCLI

logger = logging.getLogger(__name__)

pytestmark = [pytest.mark.regression, pytest.mark.xdist_group("caas-node-sets")]


def _delete_cluster_and_wait(
    *,
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    metering: MeteringCollector,
    uuid: str,
    cluster: _ClusterResources | None,
    mark_cluster_deleted: Callable[[], None],
) -> None:
    """Delete the test Cluster and confirm natural removal."""
    if not uuid:
        return

    with contextlib.suppress(subprocess.SubprocessError):
        cli.delete_cluster(uuid=uuid)
    # OSAC-8724: quota counts a deleting cluster until it is archived, so wait
    # for removal before the next test samples the tenant baseline. A cleanup
    # timeout must not mask the original failure.
    if cluster is not None:
        _assert_cluster_deleted(
            grpc=grpc,
            k8s=k8s_hub_client,
            metering=metering,
            uuid=uuid,
            cluster=cluster,
            on_removed=mark_cluster_deleted,
        )
    else:
        co_name = k8s_hub_client.get_cluster_order_name(uuid=uuid, checked=False)
        if co_name:
            wait_for_cluster_deletion_without_cleanup(k8s=k8s_hub_client, name=co_name)
        wait_for_cluster_grpc_removal(grpc=grpc, uuid=uuid)
        mark_cluster_deleted()


def _delete_created_target(*, private_grpc: GRPCClient, created_target_id: str | None, cluster_deleted: bool) -> None:
    """Delete a target ClusterVersion created by this test after Cluster removal."""
    if created_target_id and cluster_deleted:
        private_grpc.delete_cluster_version(version_id=created_target_id)


def _finish_cleanup(
    *,
    private_grpc: GRPCClient,
    publication_states: dict[str, bool],
    request: pytest.FixtureRequest,
    cleanup_error: BaseException | None,
    test_failed: bool,
) -> None:
    """Restore operator publication and report cleanup failure without masking the test failure."""
    _restore_operator_publication(private_grpc, publication_states)
    if cleanup_error is None:
        return
    if test_failed:
        logger.error("Cleanup failed after test failure: %s", classify(cleanup_error).summary)
    else:
        capture_failure(request.config, cleanup_error, request.node.nodeid)
        raise cleanup_error


def cleanup_upgrade_resources(
    *,
    cli: OsacCLI,
    grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    metering: MeteringCollector,
    private_grpc: GRPCClient,
    request: pytest.FixtureRequest,
    uuid: str,
    cluster: _ClusterResources | None,
    created_target_id: str | None,
    publication_states: dict[str, bool],
    cluster_deleted: bool,
    test_failed: bool,
) -> bool:
    cleanup_errors: list[BaseException] = []

    def mark_cluster_deleted() -> None:
        nonlocal cluster_deleted
        cluster_deleted = True

    try:
        try:
            _delete_cluster_and_wait(
                cli=cli,
                grpc=grpc,
                k8s_hub_client=k8s_hub_client,
                metering=metering,
                uuid=uuid,
                cluster=cluster,
                mark_cluster_deleted=mark_cluster_deleted,
            )
        except (Exception, pytest.fail.Exception) as exc:
            cleanup_errors.append(exc)
        try:
            _delete_created_target(
                private_grpc=private_grpc, created_target_id=created_target_id, cluster_deleted=cluster_deleted
            )
        except (Exception, pytest.fail.Exception) as exc:
            cleanup_errors.append(exc)
    finally:
        cleanup_error = (
            None
            if not cleanup_errors
            else cleanup_errors[0]
            if len(cleanup_errors) == 1
            else BaseExceptionGroup("cleanup failed", cleanup_errors)
        )
        _finish_cleanup(
            private_grpc=private_grpc,
            publication_states=publication_states,
            request=request,
            cleanup_error=cleanup_error,
            test_failed=test_failed,
        )
    return cluster_deleted


@pytest.mark.metering
def test_cluster_create_with_two_node_sets(
    request: pytest.FixtureRequest,
    cli: OsacCLI,
    private_cli: OsacCLI,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    jwt_grpc_tenant1: GRPCClient,
    k8s_hub_client: K8sClient,
    cluster_template: str,
    caas_cluster_version: dict[str, str],
    pull_secret_name: str,
    ssh_key_secret: str,
    metering: MeteringCollector,
) -> None:
    """Install a two-node-set cluster, then upgrade both pools with one request."""

    operator_names = ("node-feature-discovery", "nvidia-gpu")
    requested_operator_names = ("nvidia-gpu",)
    operator_specs, publication_states, _ = _ensure_published_operators(private_cli, private_grpc, operator_names)
    instance_types = {"compute": "ci-worker-bm-compute", "gpu": "ci-worker-bm-gpu"}
    uuid = ""
    cluster: _ClusterResources | None = None
    created_target_id: str | None = None
    cluster_deleted = False

    try:
        for instance_type in instance_types.values():
            private_grpc.ensure_bare_metal_instance_type(name=instance_type)

        name = unique_name("e2e-cluster-two-node-sets")
        uuid = cli.create_cluster(
            name=name,
            template=cluster_template,
            version=caas_cluster_version["name"],
            node_sets={
                node_set: {"size": 1, "bare_metal": {"instance_type": {"name": instance_type}}}
                for node_set, instance_type in instance_types.items()
            },
            pull_secret=pull_secret_name,
            ssh_key=ssh_key_secret,
            add_on_operators=requested_operator_names,
        )
        cluster = assert_cluster_with_two_node_sets_available(
            grpc=grpc,
            k8s=k8s_hub_client,
            metering=metering,
            uuid=uuid,
            instance_types=instance_types,
            cluster_template=cluster_template,
        )
        if os.environ.get("OSAC_FULFILLMENT_TRUST_E2E") == "true":
            assert_management_tls(k8s_hub_client, require_metering=True)
            assert_cluster_trust(k8s_hub_client, cluster.co_name)
        resolved_operator_names = set(
            k8s_hub_client.get_json(resource="clusterorder", name=cluster.co_name)
            .get("spec", {})
            .get("addOnOperators", [])
        )
        assert resolved_operator_names == set(operator_names), (
            f"ClusterOrder did not expand add-on operator dependencies: {resolved_operator_names!r}"
        )
        _assert_cluster_add_on_operators_installed(
            client=grpc,
            hub_k8s=k8s_hub_client,
            cluster_id=uuid,
            cluster_order_name=cluster.co_name,
            expected_operator_specs=operator_specs,
            identity="CaaS two-node-set cluster",
            hosted_cluster_reference=(cluster.hosted_cluster_name, cluster.hosted_cluster_namespace),
        )
        capture_snapshot(request.config, request.node.nodeid)

        admission_deadline = time.monotonic() + upgrade.UPGRADE_ADMISSIBILITY_TIMEOUT_SECONDS
        refs, node_counts = upgrade.resolve_cluster_references(
            k8s=k8s_hub_client, uuid=uuid, expected_node_sets=set(instance_types)
        )
        source_catalog = private_grpc.get_cluster_version(version_id=caas_cluster_version["id"])["object"]
        source = upgrade.release_version(source_catalog["spec"]["version"])
        source_disk_image = source_catalog.get("spec", {}).get("diskImage") or {}
        disk_image = source_disk_image.get("id", "")
        assert disk_image, "Shared CaaS source ClusterVersion has no worker disk-image ID"
        target, target_created = upgrade.catalog_target(
            private_grpc=private_grpc,
            target_version=upgrade.TARGET_VERSION,
            target_image=upgrade.TARGET_IMAGE,
            disk_image=disk_image,
        )
        if target_created:
            created_target_id = target["id"]
        logger.info(
            "CaaS upgrade target: catalog_version=%s created=%s deployed_revision=%s",
            upgrade.TARGET_VERSION,
            target_created,
            os.environ.get("OSAC_DEPLOYED_REVISION", "unreported"),
        )
        upgrade.wait_for_upgrade_admissibility(grpc=grpc, uuid=uuid, deadline=admission_deadline)

        with upgrade.single_worker_intervention(k8s=k8s_hub_client, refs=refs, node_counts=node_counts) as on_poll:
            requested_utc = datetime.now(UTC).isoformat()
            request_started = time.monotonic()
            response = upgrade.submit_upgrade_request(
                jwt_grpc=jwt_grpc_tenant1, cluster_id=uuid, target_name=target["name"]
            )
            accepted_at = time.monotonic()
            updated = response["object"]
            target_release = upgrade.release_version(upgrade.TARGET_VERSION)
            history_entry, accepted_time = upgrade.assert_upgrade_history(
                updated, source=source, target=target_release, target_name=target["name"]
            )
            upgrade.require_gate_closed_after_acceptance(updated=updated, grpc=grpc, uuid=uuid)
            logger.info(
                "CaaS upgrade accepted: requested_utc=%s accepted_utc=%s rpc_seconds=%d state=%s",
                requested_utc,
                accepted_time,
                int(accepted_at - request_started),
                history_entry.get("state", ""),
            )
            with pytest.raises(subprocess.CalledProcessError) as duplicate_error:
                upgrade.submit_upgrade_request(jwt_grpc=jwt_grpc_tenant1, cluster_id=uuid, target_name=target["name"])
            assert_grpc_rejected(duplicate_error, "FailedPrecondition")
            duplicate_output = (duplicate_error.value.stdout or "") + (duplicate_error.value.stderr or "")
            assert "An upgrade attempt is already active." in duplicate_output, (
                f"Concurrent update rejected for an unexpected reason: {duplicate_output.strip()}"
            )
            logger.info("CaaS concurrent upgrade rejected: code=FailedPrecondition")
            upgrade.wait_for_upgrade(
                grpc=grpc,
                refs=refs,
                source=source,
                target=target_release,
                target_name=target["name"],
                accepted=accepted_time,
                started_at=request_started,
                on_poll=on_poll,
            )
            current = upgrade.snapshot(k8s=k8s_hub_client, refs=refs)
            upgrade.assert_final_hypershift(current=current, target=target_release, target_image=target["image"])
            logger.info("CaaS upgrade succeeded: elapsed_seconds=%d", int(time.monotonic() - request_started))

            # 40 * 15s gives the ClusterOrder a separate 10-minute grace after upgrade success.
            wait_for_cluster_ready(k8s=k8s_hub_client, name=refs.co_name, retries=40)
    except (Exception, pytest.fail.Exception) as exc:
        capture_failure(request.config, exc, request.node.nodeid)
        raise
    finally:
        test_failed = sys.exc_info()[0] is not None
        cluster_deleted = cleanup_upgrade_resources(
            cli=cli,
            grpc=grpc,
            k8s_hub_client=k8s_hub_client,
            metering=metering,
            private_grpc=private_grpc,
            request=request,
            uuid=uuid,
            cluster=cluster,
            created_target_id=created_target_id,
            publication_states=publication_states,
            cluster_deleted=cluster_deleted,
            test_failed=test_failed,
        )
