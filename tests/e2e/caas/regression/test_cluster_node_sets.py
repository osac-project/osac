from __future__ import annotations

import contextlib
import logging
import os
import subprocess
import sys
import tempfile
import time
from contextlib import ExitStack
from datetime import UTC, datetime
from functools import partial

import pytest

from tests.e2e.caas.add_on_operators import (
    _assert_cluster_add_on_operators_installed,
    _ensure_published_operators,
    _restore_operator_publication,
)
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
from tests.e2e.core.fulfillment_trust import assert_cluster_trust, assert_management_tls
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    assert_grpc_rejected,
    unique_name,
    wait_for_cluster_deletion_without_cleanup,
    wait_for_cluster_grpc_removal,
    wait_for_hosted_cluster_kubeconfig,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import MeteringCollector
from tests.e2e.core.osac_cli import OsacCLI

logger = logging.getLogger(__name__)

pytestmark = pytest.mark.regression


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
    pull_secret_name: str,
    ssh_key_secret: str,
    metering: MeteringCollector,
) -> None:
    """Install a two-node-set cluster, then upgrade both pools with one request."""

    source_version = "4.22.0-rhcos"
    operator_names = ("node-feature-discovery", "nvidia-gpu")
    requested_operator_names = ("nvidia-gpu",)
    operator_specs, publication_states, _ = _ensure_published_operators(private_cli, private_grpc, operator_names)
    instance_types = {"compute": "ci-worker-bm", "gpu": "ci-worker-bm-gpu"}
    uuid = ""
    cluster: _ClusterResources | None = None
    created_target_id: str | None = None
    cluster_deleted = False

    def mark_cluster_deleted() -> None:
        nonlocal cluster_deleted
        cluster_deleted = True

    try:
        for instance_type in instance_types.values():
            private_grpc.ensure_bare_metal_instance_type(name=instance_type)

        disk_image = private_grpc.ensure_disk_image(name="rhcos-4-22", source_ref=RHCOS_IMAGE)
        version = private_grpc.ensure_cluster_version(
            version=source_version, image=TEST_RELEASE_IMAGE, disk_image=disk_image
        )
        name = unique_name("e2e-cluster-two-node-sets")
        uuid = cli.create_cluster(
            name=name,
            template=cluster_template,
            version=version["name"],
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
        source_catalog = private_grpc.get_cluster_version(version_id=version["id"])["object"]
        source = upgrade.release_version(source_catalog["spec"]["version"])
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
        _starting_cluster, starting_state = upgrade.wait_for_upgrade_admissibility(
            grpc=grpc, uuid=uuid, deadline=admission_deadline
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
            target_release = upgrade.release_version(upgrade.TARGET_VERSION)
            assert updated.get("spec", {}).get("version", {}).get("name") == target["name"]
            history = updated.get("status", {}).get("upgradeHistory", [])
            assert len(history) == 1, "Accepted Update did not return one aggregate history entry"
            accepted_time = history[0].get("acceptedTime", "")
            assert accepted_time, "Accepted Update has no history acceptedTime"
            assert history[0].get("sourceVersion") == source
            assert history[0].get("targetVersion") == target_release
            assert updated.get("status", {}).get("versionTransitionTime") == accepted_time
            current_state = upgrade.require_gate_closed_after_acceptance(
                updated=updated, grpc=grpc, uuid=uuid, starting_state=starting_state
            )
            logger.info(
                "CaaS upgrade accepted: requested_utc=%s accepted_utc=%s rpc_seconds=%d state=%s",
                requested_utc,
                accepted_time,
                int(accepted_at - request_started),
                history[0].get("state", ""),
            )
            with pytest.raises(subprocess.CalledProcessError) as duplicate_error:
                jwt_grpc_tenant1.call(
                    service="osac.public.v1.Clusters/Update",
                    data={
                        "object": {"id": uuid, "spec": {"version": {"name": target["name"]}}},
                        "updateMask": {"paths": ["spec.version"]},
                    },
                )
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
                node_counts=node_counts,
                on_poll=on_poll,
                starting_state=current_state,
            )
            current = upgrade.snapshot(grpc=grpc, k8s=k8s_hub_client, refs=refs)
            assert current["order"].get("status", {}).get("phase") == "Ready", (
                "Provisioning state: ClusterOrder is not Ready after upgrade"
            )
            assert current["cluster"].get("status", {}).get("state") == upgrade.CLUSTER_STATE_READY, (
                "Provisioning state: public Cluster is not READY after upgrade"
            )
            upgrade.assert_final_hypershift(current=current, target=target_release, target_image=target["image"])
            logger.info("CaaS upgrade succeeded: elapsed_seconds=%d", int(time.monotonic() - request_started))
    except (Exception, pytest.fail.Exception) as exc:
        capture_failure(request.config, exc, request.node.nodeid)
        raise
    finally:
        test_failed = sys.exc_info()[0] is not None
        cleanup_error: BaseException | None = None
        try:
            if uuid:
                try:
                    with contextlib.suppress(subprocess.SubprocessError):
                        cli.delete_cluster(uuid=uuid)
                    # OSAC-8724: quota counts a deleting cluster until it is
                    # archived, so wait for removal before the next test samples
                    # the tenant baseline. A cleanup timeout must not mask the
                    # original failure.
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
                        cluster_deleted = True
                except (Exception, pytest.fail.Exception) as exc:
                    cleanup_error = exc
            if created_target_id and cluster_deleted:
                try:
                    private_grpc.delete_cluster_version(version_id=created_target_id)
                except (Exception, pytest.fail.Exception) as exc:
                    cleanup_error = exc
        finally:
            _restore_operator_publication(private_grpc, publication_states)
            if cleanup_error is not None:
                if test_failed:
                    logger.error("Cleanup failed after test failure: %s", classify(cleanup_error).summary)
                else:
                    capture_failure(request.config, cleanup_error, request.node.nodeid)
                    raise cleanup_error
