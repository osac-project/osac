"""Owned-resource and catalog assertions for the whole-cluster upgrade E2E."""

from __future__ import annotations

import contextlib
import logging
import re
import subprocess
import tempfile
import time
from collections.abc import Callable, Iterator
from dataclasses import dataclass
from datetime import datetime
from functools import partial
from typing import Any

from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    condition,
    wait_for_cluster_order_cr,
    wait_for_hosted_cluster_kubeconfig,
    wait_for_hosted_cluster_reference,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState, env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

TARGET_VERSION = env("OSAC_TEST_UPGRADE_RELEASE_VERSION", "4.22.1")
TARGET_IMAGE = env(
    "OSAC_TEST_UPGRADE_RELEASE_IMAGE", f"quay.io/openshift-release-dev/ocp-release:{TARGET_VERSION}-multi"
)
MIGRATOR_NAMESPACE = "openshift-kube-storage-version-migrator"
MIGRATOR_PDB_PATCH = '{"spec":{"maxUnavailable":null,"minAvailable":0}}'
UPGRADE_ADMISSIBLE_CONDITION = "CLUSTER_CONDITION_TYPE_UPGRADE_ADMISSIBLE"
CONDITION_STATUS_TRUE = "CONDITION_STATUS_TRUE"
CONDITION_STATUS_FALSE = "CONDITION_STATUS_FALSE"
CLUSTER_STATE_PROGRESSING = "CLUSTER_STATE_PROGRESSING"
CLUSTER_STATE_READY = "CLUSTER_STATE_READY"
ADMISSIBLE_PROVISIONING_STATES = {CLUSTER_STATE_PROGRESSING, CLUSTER_STATE_READY}
UPGRADE_ADMISSIBILITY_TIMEOUT_SECONDS = 20 * 60
# 10m pending + 40m control plane + 20m one-worker NodePool + 10m pending + 10m grace.
UPGRADE_COMPLETION_TIMEOUT_SECONDS = 90 * 60
GATE_POLL_SECONDS = 10
POLL_SECONDS = 20

logger = logging.getLogger(__name__)


@dataclass(frozen=True)
class ClusterRefs:
    uuid: str
    co_name: str
    namespace: str
    hosted_name: str
    pool_names: dict[str, str]


def release_version(value: str) -> str:
    """Extract the OCP release semver from a catalog or observed version."""
    match = re.fullmatch(r"(\d+\.\d+\.\d+)(?:[-+].*)?", value)
    assert match, f"Expected an OCP release version, got {value!r}"
    return match.group(1)


def catalog_target(
    *, private_grpc: GRPCClient, target_version: str, target_image: str, disk_image: str
) -> tuple[dict[str, str], bool]:
    """Reuse the configured target release or create its catalog entry."""
    listed = private_grpc.call(service="osac.private.v1.ClusterVersions/List", emit_defaults=True)
    item = next(
        (item for item in listed.get("items", []) if item.get("spec", {}).get("version") == target_version), None
    )
    if item is not None:
        spec = item["spec"]
        return {"id": item["id"], "name": item["metadata"]["name"], "image": spec.get("image", "")}, False

    created = private_grpc.create_cluster_version(version=target_version, image=target_image, disk_image=disk_image)
    return {**created, "image": target_image}, True


def submit_upgrade_request(*, jwt_grpc: GRPCClient, cluster_id: str, target_name: str) -> dict[str, Any]:
    """Submit the one-field public Cluster Update used by the upgrade journey."""
    return jwt_grpc.call(
        service="osac.public.v1.Clusters/Update",
        data={
            "object": {"id": cluster_id, "spec": {"version": {"name": target_name}}},
            "updateMask": {"paths": ["spec.version"]},
        },
    )


def resolve_cluster_references(
    *, k8s: K8sClient, uuid: str, expected_node_sets: set[str]
) -> tuple[ClusterRefs, dict[str, int]]:
    """Resolve exact owned resources without making readiness an admission gate."""
    co_name = wait_for_cluster_order_cr(k8s=k8s, uuid=uuid)
    hosted_name, namespace = wait_for_hosted_cluster_reference(k8s=k8s, co_name=co_name)

    def owned_pools() -> list[dict[str, Any]]:
        pools = k8s.list_json(resource="nodepools.hypershift.openshift.io", namespace=namespace).get("items", [])
        return [
            item
            for item in pools
            if item.get("metadata", {}).get("labels", {}).get("osac.openshift.io/cluster-order") == co_name
        ]

    try:
        owned = poll_until(
            fn=owned_pools,
            until=lambda pools: len(pools) == len(expected_node_sets),
            retries=120,
            delay=5,
            description=f"{co_name} owned NodePool identities",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=co_name,
        )
    except StuckState as exc:
        last_value = getattr(exc, "last_value", [])
        last_count = len(last_value) if isinstance(last_value, list) else 0
        raise E2EFailure(
            Kind.STUCK_STATE,
            f"Owned NodePool identities did not converge: expected {len(expected_node_sets)}, "
            f"last observed {last_count}",
            ids={"cluster": uuid},
        ) from exc

    pools_by_node_set = {item["metadata"]["labels"]["osac.openshift.io/node-set"]: item for item in owned}
    pool_names = {name: item["metadata"]["name"] for name, item in pools_by_node_set.items()}
    assert set(pool_names) == expected_node_sets, "Owned NodePool labels do not match the requested node sets"
    assert len(pool_names) == len(owned), "Two owned NodePools claim the same node set"
    node_counts = {name: int(item["spec"].get("replicas", 0)) for name, item in pools_by_node_set.items()}
    assert node_counts and all(count > 0 for count in node_counts.values()), "Owned NodePools have no workers"
    return (
        ClusterRefs(uuid=uuid, co_name=co_name, namespace=namespace, hosted_name=hosted_name, pool_names=pool_names),
        node_counts,
    )


def snapshot(*, k8s: K8sClient, refs: ClusterRefs) -> dict[str, Any]:
    """Read the test-owned ClusterOrder and exact HyperShift resource names."""
    return {
        "order": k8s.get_json(resource="clusterorder", name=refs.co_name),
        "hosted": k8s.get_json(
            resource="hostedclusters.hypershift.openshift.io", name=refs.hosted_name, namespace=refs.namespace
        ),
        "pools": {
            node_set: k8s.get_json(resource="nodepools.hypershift.openshift.io", name=name, namespace=refs.namespace)
            for node_set, name in refs.pool_names.items()
        },
    }


def upgrade_gate(cluster: dict[str, Any]) -> dict[str, Any]:
    return condition(cluster, UPGRADE_ADMISSIBLE_CONDITION)


def assert_upgrade_gate(cluster: dict[str, Any], expected: str, context: str) -> None:
    gate = upgrade_gate(cluster)
    assert gate, f"{context} has no {UPGRADE_ADMISSIBLE_CONDITION} condition"
    assert gate.get("status") == expected, (
        f"Upgrade admission gate changed at {context}: expected {expected!r}, got {gate.get('status')!r}"
    )


def wait_for_upgrade_admissibility(*, grpc: GRPCClient, uuid: str, deadline: float) -> None:
    """Wait for the public gate within the post-installation admission deadline."""
    last_gate: dict[str, Any] = {}
    last_error = ""
    while True:
        try:
            cluster = grpc.get_cluster(cluster_id=uuid)["object"]
        except (CommandFailed, CommandTimedOut) as exc:
            last_error = type(exc).__name__
        else:
            gate = upgrade_gate(cluster)
            if gate.get("status") == CONDITION_STATUS_TRUE and time.monotonic() < deadline:
                state = cluster.get("status", {}).get("state", "")
                assert state in ADMISSIBLE_PROVISIONING_STATES, (
                    f"Upgrade-admissible Cluster has unexpected provisioning state {state!r}; "
                    f"expected one of {sorted(ADMISSIBLE_PROVISIONING_STATES)!r}"
                )
                logger.info("CaaS upgrade gate open: provisioning_state=%s", state)
                return
            last_gate = gate
            last_error = ""

        now = time.monotonic()
        if now >= deadline:
            raise E2EFailure(
                Kind.STUCK_STATE,
                f"Upgrade admission gate did not open within {UPGRADE_ADMISSIBILITY_TIMEOUT_SECONDS // 60} minutes "
                f"of installation completion; "
                f"last status={last_gate.get('status', '')!r}, last reason={last_gate.get('reason', '')!r}"
                + (f", last read={last_error}" if last_error else ""),
                ids={"cluster": uuid},
            )
        time.sleep(min(GATE_POLL_SECONDS, deadline - now))


def require_gate_closed_after_acceptance(*, updated: dict[str, Any], grpc: GRPCClient, uuid: str) -> None:
    """Use the Update response for immediate evidence, with one fallback public Get."""
    if upgrade_gate(updated):
        assert_upgrade_gate(updated, CONDITION_STATUS_FALSE, "accepted Update response")
        return
    current = grpc.get_cluster(cluster_id=uuid)["object"]
    assert_upgrade_gate(current, CONDITION_STATUS_FALSE, "first public Get after Update")


def patch_migrator_pdb(*, workload_k8s: K8sClient, required: bool = True) -> None:
    """Require the initial guest drain patch; tolerate transient reapply failures."""
    try:
        _, rc = workload_k8s.patch(resource="poddisruptionbudgets.policy", name="migrator", patch=MIGRATOR_PDB_PATCH)
    except (subprocess.CalledProcessError, CommandTimedOut) as exc:
        if required:
            raise
        logger.warning("Guest migrator PDB reapply unavailable: %s", type(exc).__name__)
        return
    if required:
        assert rc == 0, f"Could not patch guest migrator PDB in {MIGRATOR_NAMESPACE} (exit {rc})"
    elif rc != 0:
        logger.warning("Guest migrator PDB reapply returned exit %d", rc)


@contextlib.contextmanager
def single_worker_intervention(
    *, k8s: K8sClient, refs: ClusterRefs, node_counts: dict[str, int]
) -> Iterator[Callable[[], None]]:
    """Prepare the single-worker drain workaround and yield its progress callback."""
    if not any(count == 1 for count in node_counts.values()):
        yield lambda: None
        return

    kubeconfig = wait_for_hosted_cluster_kubeconfig(
        k8s=k8s, hosted_cluster_namespace=refs.namespace, hosted_cluster_name=refs.hosted_name
    )
    with tempfile.NamedTemporaryFile(prefix="osac-upgrade-guest-", suffix=".kubeconfig") as kubeconfig_file:
        kubeconfig_file.write(kubeconfig)
        kubeconfig_file.flush()
        guest_k8s = K8sClient(namespace=MIGRATOR_NAMESPACE, kubeconfig=kubeconfig_file.name, as_system_admin=False)
        patch_migrator_pdb(workload_k8s=guest_k8s)
        logger.info(
            "CaaS single-worker intervention: guest %s/migrator PDB minAvailable=0, maxUnavailable unset; "
            "reapply during progress polling",
            MIGRATOR_NAMESPACE,
        )
        yield partial(patch_migrator_pdb, workload_k8s=guest_k8s, required=False)


def assert_upgrade_history(
    cluster: dict[str, Any], *, source: str, target: str, target_name: str, accepted: str | None = None
) -> tuple[dict[str, Any], str]:
    """Validate the public upgrade target and one stable aggregate history entry."""
    assert cluster.get("spec", {}).get("version", {}).get("name") == target_name, "Upgrade target changed"
    status = cluster.get("status", {})
    history = status.get("upgradeHistory", [])
    assert len(history) == 1, f"Expected one aggregate history entry, found {len(history)}"
    entry = history[0]
    assert entry.get("sourceVersion") == source, "Aggregate history source version changed"
    assert entry.get("targetVersion") == target, "Aggregate history target version changed"
    accepted_time = entry.get("acceptedTime", "")
    if accepted is None:
        assert accepted_time, "Accepted Update has no history acceptedTime"
    else:
        assert accepted_time == accepted, "Aggregate history accepted time changed"
    assert status.get("versionTransitionTime") == accepted_time, "Version transition time differs from acceptance"
    return entry, accepted_time


def _public_upgrade_sample(
    cluster: dict[str, Any], *, source: str, target: str, target_name: str, node_sets: set[str], accepted: str
) -> tuple[str, str, dict[str, str], str]:
    """Validate the public attempt identity while extracting sampled progress."""
    entry, _ = assert_upgrade_history(cluster, source=source, target=target, target_name=target_name, accepted=accepted)
    status = cluster.get("status", {})
    state = entry.get("state", "")
    observed = status.get("observedVersion", "")
    node_statuses = status.get("nodeSets", {})
    assert set(node_statuses) == node_sets, "Public node-set membership changed during upgrade"
    pool_versions = {name: node_statuses[name].get("observedVersion", "") for name in node_sets}
    gate_status = upgrade_gate(cluster).get("status", "")
    if state != "CLUSTER_UPGRADE_STATE_SUCCEEDED":
        assert gate_status == CONDITION_STATUS_FALSE, (
            f"Upgrade admission gate did not close during active attempt: got {gate_status!r}"
        )
    return state, observed, pool_versions, gate_status


def wait_for_upgrade(
    *,
    grpc: GRPCClient,
    refs: ClusterRefs,
    source: str,
    target: str,
    target_name: str,
    accepted: str,
    started_at: float,
    on_poll: Callable[[], None],
) -> None:
    """Wait for aggregate success and an open gate within one request deadline."""
    deadline = started_at + UPGRADE_COMPLETION_TIMEOUT_SECONDS
    last_sample: tuple[str, str, tuple[tuple[str, str], ...]] | None = None
    last_log_at = started_at
    state = observed = ""
    pool_versions: dict[str, str] = {}
    gate_status = ""
    last_read_error = ""
    while True:
        on_poll()
        try:
            cluster = grpc.get_cluster(cluster_id=refs.uuid)["object"]
        except (CommandFailed, CommandTimedOut) as exc:
            last_read_error = type(exc).__name__
        else:
            last_read_error = ""
            state, observed, pool_versions, gate_status = _public_upgrade_sample(
                cluster,
                source=source,
                target=target,
                target_name=target_name,
                node_sets=set(refs.pool_names),
                accepted=accepted,
            )
        now = time.monotonic()
        sample = (state, observed, tuple(sorted(pool_versions.items())))
        if sample != last_sample or now - last_log_at >= 60:
            logger.info(
                "CaaS upgrade progress: state=%s control_plane=%s node_sets=%s gate=%s elapsed_seconds=%d",
                state,
                observed,
                dict(sorted(pool_versions.items())),
                gate_status,
                int(now - started_at),
            )
            last_sample = sample
            last_log_at = now

        if state == "CLUSTER_UPGRADE_STATE_FAILED":
            raise E2EFailure(Kind.STUCK_STATE, "Aggregate cluster upgrade failed", ids={"cluster": refs.uuid})
        if state == "CLUSTER_UPGRADE_STATE_SUCCEEDED":
            assert observed == target, "Aggregate upgrade succeeded before public control-plane version reached target"
            assert all(version == target for version in pool_versions.values()), (
                "Aggregate upgrade succeeded before all public node-set versions reached target"
            )
            entry = cluster["status"]["upgradeHistory"][0]
            transitioned = entry.get("stateTransitionTime", "")
            assert transitioned, "Succeeded history entry has no state transition time"
            assert datetime.fromisoformat(transitioned.replace("Z", "+00:00")) >= datetime.fromisoformat(
                accepted.replace("Z", "+00:00")
            )
            if now < deadline and gate_status == CONDITION_STATUS_TRUE:
                return

        if now >= deadline:
            if state == "CLUSTER_UPGRADE_STATE_SUCCEEDED":
                raise E2EFailure(
                    Kind.STUCK_STATE,
                    f"Upgrade admission gate did not reopen within {UPGRADE_COMPLETION_TIMEOUT_SECONDS // 60} minutes "
                    f"of the upgrade request; last gate={gate_status!r}"
                    + (f", last read={last_read_error}" if last_read_error else ""),
                    ids={"cluster": refs.uuid},
                )
            raise E2EFailure(
                Kind.STUCK_STATE,
                f"Upgrade checks did not complete within {UPGRADE_COMPLETION_TIMEOUT_SECONDS // 60} minutes "
                f"of the request; last state={state}, control-plane version={observed!r}, "
                f"node-set versions={pool_versions!r}" + (f", last read={last_read_error}" if last_read_error else ""),
                ids={"cluster": refs.uuid},
            )
        time.sleep(min(POLL_SECONDS, deadline - now))


def assert_final_hypershift(*, current: dict[str, Any], target: str, target_image: str) -> None:
    """Correlate public success with healthy owned HostedCluster and NodePools."""
    order_image = current["order"].get("spec", {}).get("releaseImage")
    assert order_image == target_image, f"ClusterOrder release image is {order_image!r}"
    hosted = current["hosted"]
    hosted_image = hosted.get("spec", {}).get("release", {}).get("image")
    assert hosted_image == target_image, f"HostedCluster release image is {hosted_image!r}"
    history = hosted.get("status", {}).get("version", {}).get("history", [])
    newest = history[0] if history else {}
    assert newest.get("version") == target and newest.get("state") == "Completed", (
        f"HostedCluster newest history is {newest.get('version')!r}/{newest.get('state')!r}"
    )
    assert condition(hosted, "Available").get("status") == "True", "HostedCluster is not Available"
    assert condition(hosted, "Degraded").get("status") != "True", "HostedCluster is Degraded"
    for node_set, pool in current["pools"].items():
        image = pool.get("spec", {}).get("release", {}).get("image")
        version = pool.get("status", {}).get("version")
        assert image == target_image, f"{node_set} NodePool image is {image!r}"
        assert version == target, f"{node_set} NodePool version is {version!r}"
        assert condition(pool, "UpdatingVersion").get("status") != "True", (
            f"{node_set} NodePool still reports UpdatingVersion"
        )
        assert condition(pool, "Ready").get("status") == "True", f"{node_set} NodePool is not Ready"
        assert condition(pool, "AllMachinesReady").get("status") == "True", (
            f"{node_set} NodePool machines are not all ready"
        )
        assert pool.get("status", {}).get("replicas") == pool.get("spec", {}).get("replicas"), (
            f"{node_set} NodePool ready replicas differ from desired"
        )
