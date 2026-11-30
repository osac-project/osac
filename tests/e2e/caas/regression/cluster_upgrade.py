"""Owned-resource and catalog assertions for the whole-cluster upgrade E2E."""

from __future__ import annotations

import logging
import re
import subprocess
import time
from collections.abc import Callable
from dataclasses import dataclass
from datetime import datetime
from decimal import Decimal
from typing import Any

from tests.e2e.caas.sanity.test_cluster_create import _ClusterResources
from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import CommandTimedOut, StuckState, env, poll_until
from tests.e2e.core.wait_kinds import WaitResourceKind

TARGET_VERSION = env("OSAC_TEST_UPGRADE_RELEASE_VERSION", "4.22.1")
TARGET_IMAGE = env(
    "OSAC_TEST_UPGRADE_RELEASE_IMAGE", f"quay.io/openshift-release-dev/ocp-release:{TARGET_VERSION}-multi"
)
MIGRATOR_NAMESPACE = "openshift-kube-storage-version-migrator"
MIGRATOR_PDB_PATCH = '{"spec":{"maxUnavailable":null,"minAvailable":0}}'
UPGRADE_GRACE_SECONDS = 20 * 60
POLL_SECONDS = 20
BASELINE_POLL_SECONDS = 10
BASELINE_RETRIES = 60
FINAL_HYPERSHIFT_POLL_SECONDS = 10
FINAL_HYPERSHIFT_RETRIES = 60

logger = logging.getLogger(__name__)
_DURATION_PART = re.compile(r"(\d+(?:\.\d+)?)(ns|us|µs|μs|ms|s|m|h)")
_DURATION_UNITS_NS = {
    "ns": 1,
    "us": 1_000,
    "µs": 1_000,
    "μs": 1_000,
    "ms": 1_000_000,
    "s": 1_000_000_000,
    "m": 60_000_000_000,
    "h": 3_600_000_000_000,
}
_MAX_GO_DURATION_NS = 2**63 - 1
_UPGRADE_TIMEOUT_ENV = {
    "pending": "OSAC_CLUSTER_UPGRADE_PENDING_TIMEOUT",
    "control_plane": "OSAC_CLUSTER_UPGRADE_CONTROL_PLANE_TIMEOUT",
    "node_pool_per_node": "OSAC_CLUSTER_UPGRADE_NODE_POOL_PER_NODE_TIMEOUT",
}


@dataclass(frozen=True)
class ClusterRefs:
    uuid: str
    co_name: str
    namespace: str
    hosted_name: str
    pool_names: dict[str, str]


@dataclass(frozen=True)
class UpgradeTimeouts:
    pending: float
    control_plane: float
    node_pool_per_node: float

    def maximum_seconds(self, node_counts: dict[str, int]) -> float:
        assert node_counts and all(count > 0 for count in node_counts.values())
        return 2 * self.pending + self.control_plane + self.node_pool_per_node * max(node_counts.values())


def _duration_seconds(value: str) -> float:
    """Parse the positive Go duration values exposed by the operator Deployment."""
    offset = 0
    nanoseconds = Decimal(0)
    for match in _DURATION_PART.finditer(value):
        assert match.start() == offset, "Operator upgrade timeout has an invalid duration"
        nanoseconds += Decimal(match.group(1)) * _DURATION_UNITS_NS[match.group(2)]
        offset = match.end()
    truncated = int(nanoseconds)
    assert offset == len(value) and 0 < truncated <= _MAX_GO_DURATION_NS, (
        "Operator upgrade timeout has an invalid or overflowing duration"
    )
    return truncated / 1_000_000_000


def operator_upgrade_timeouts(*, k8s: K8sClient) -> UpgradeTimeouts:
    """Read the deployed operator's effective explicit timeout settings."""
    deployments = k8s.list_json(resource="deployments.apps", namespace=k8s.namespace).get("items", [])
    operators = [
        item
        for item in deployments
        if item.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/name") == "operator"
        and item.get("metadata", {}).get("labels", {}).get("control-plane") == "controller-manager"
    ]
    assert len(operators) == 1, "Expected one operator Deployment for upgrade timeout configuration"
    managers = [
        container
        for container in operators[0]["spec"]["template"]["spec"]["containers"]
        if container.get("name") == "manager"
    ]
    assert len(managers) == 1, "Expected one operator manager container"
    values = {item["name"]: item.get("value", "") for item in managers[0].get("env", [])}
    durations = {}
    for field, name in _UPGRADE_TIMEOUT_ENV.items():
        assert values.get(name), f"Operator Deployment does not expose {name}"
        durations[field] = _duration_seconds(values[name])
    return UpgradeTimeouts(**durations)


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
    matches = [item for item in listed.get("items", []) if item.get("spec", {}).get("version") == target_version]
    if matches:
        assert len(matches) == 1, f"Expected one catalog entry for target release {target_version!r}"
        item = matches[0]
        spec = item["spec"]
        return {"id": item["id"], "name": item["metadata"]["name"], "image": spec.get("image", "")}, False

    created = private_grpc.create_cluster_version(version=target_version, image=target_image, disk_image=disk_image)
    return {**created, "image": target_image}, True


def condition(resource: dict[str, Any], kind: str) -> dict[str, Any]:
    return next((item for item in resource.get("status", {}).get("conditions", []) if item.get("type") == kind), {})


def cluster_references(
    *, k8s: K8sClient, uuid: str, resources: _ClusterResources, expected_node_sets: set[str]
) -> ClusterRefs:
    """Map each public node set to exactly one owned HyperShift NodePool."""
    namespace = resources.hosted_cluster_namespace
    pools = k8s.list_json(resource="nodepools.hypershift.openshift.io", namespace=namespace).get("items", [])
    owned = [
        item
        for item in pools
        if item.get("metadata", {}).get("labels", {}).get("osac.openshift.io/clusterorder") == resources.co_name
    ]
    assert len(owned) == len(expected_node_sets), "Owned NodePool count differs from the requested node sets"
    pool_names = {item["metadata"]["labels"]["osac.openshift.io/node-set"]: item["metadata"]["name"] for item in owned}
    assert set(pool_names) == expected_node_sets, "Owned NodePool labels do not match the requested node sets"
    assert len(pool_names) == len(owned), "Two owned NodePools claim the same node set"
    return ClusterRefs(
        uuid=uuid,
        co_name=resources.co_name,
        namespace=namespace,
        hosted_name=resources.hosted_cluster_name,
        pool_names=pool_names,
    )


def snapshot(*, grpc: GRPCClient, k8s: K8sClient, refs: ClusterRefs) -> dict[str, Any]:
    """Read the test-owned API record and exact HyperShift resource names."""
    return {
        "cluster": grpc.get_cluster(cluster_id=refs.uuid)["object"],
        "order": k8s.get_json(resource="clusterorder", name=refs.co_name),
        "hosted": k8s.get_json(
            resource="hostedclusters.hypershift.openshift.io", name=refs.hosted_name, namespace=refs.namespace
        ),
        "pools": {
            node_set: k8s.get_json(resource="nodepools.hypershift.openshift.io", name=name, namespace=refs.namespace)
            for node_set, name in refs.pool_names.items()
        },
    }


def assert_ready_baseline(
    *, current: dict[str, Any], source_catalog: dict[str, Any], expected_node_sets: set[str]
) -> str:
    """Require a new, converged cluster before accepting an upgrade."""
    source = release_version(source_catalog["spec"]["version"])
    source_image = source_catalog["spec"]["image"]
    cluster = current["cluster"]
    status = cluster.get("status", {})
    assert status.get("state") == "CLUSTER_STATE_READY", "Public Cluster is not READY before upgrade"
    assert cluster.get("spec", {}).get("version", {}).get("id") == source_catalog["id"]
    assert status.get("observedVersion") == source, "Public control-plane version did not converge"
    assert set(status.get("nodeSets", {})) == expected_node_sets
    for node_set in expected_node_sets:
        assert status["nodeSets"][node_set].get("observedVersion") == source, (
            f"Public {node_set} node set version did not converge"
        )
    assert not status.get("upgradeHistory"), "New test-owned Cluster already has upgrade history"
    assert not status.get("versionTransitionTime"), "New test-owned Cluster already has version transition time"

    order = current["order"]
    assert order.get("status", {}).get("phase") == "Ready", "ClusterOrder is not Ready"
    assert order.get("spec", {}).get("releaseImage") == source_image
    hosted = current["hosted"]
    assert hosted.get("spec", {}).get("release", {}).get("image") == source_image
    assert condition(hosted, "Available").get("status") == "True"
    assert condition(hosted, "Degraded").get("status") != "True"
    history = hosted.get("status", {}).get("version", {}).get("history", [])
    assert history and history[0].get("version") == source and history[0].get("state") == "Completed"
    for node_set, pool in current["pools"].items():
        assert pool.get("spec", {}).get("release", {}).get("image") == source_image, node_set
        assert pool.get("status", {}).get("version") == source, node_set
        assert condition(pool, "Ready").get("status") == "True", node_set
        assert condition(pool, "AllMachinesReady").get("status") == "True", node_set
        assert pool.get("status", {}).get("replicas") == pool.get("spec", {}).get("replicas"), node_set
    return source


def wait_for_ready_baseline(
    *, grpc: GRPCClient, k8s: K8sClient, refs: ClusterRefs, source_catalog: dict[str, Any], expected_node_sets: set[str]
) -> tuple[dict[str, Any], str]:
    """Allow asynchronous public observed versions to catch up with readiness."""
    last_failure = "no baseline observation"

    def ready(current: dict[str, Any]) -> bool:
        nonlocal last_failure
        try:
            assert_ready_baseline(current=current, source_catalog=source_catalog, expected_node_sets=expected_node_sets)
        except AssertionError as exc:
            last_failure = str(exc)
            return False
        return True

    try:
        current = poll_until(
            fn=lambda: snapshot(grpc=grpc, k8s=k8s, refs=refs),
            until=ready,
            retries=BASELINE_RETRIES,
            delay=BASELINE_POLL_SECONDS,
            description="test-owned public Cluster and HyperShift baseline convergence",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=refs.co_name,
        )
    except StuckState:
        raise E2EFailure(
            Kind.STUCK_STATE, f"Cluster did not converge before upgrade: {last_failure}", ids={"cluster": refs.uuid}
        ) from None
    return current, release_version(source_catalog["spec"]["version"])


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


def _public_upgrade_sample(
    cluster: dict[str, Any], *, source: str, target: str, target_name: str, node_sets: set[str], accepted: str
) -> tuple[str, str, dict[str, str]]:
    """Validate the public attempt identity while extracting sampled progress."""
    assert cluster.get("spec", {}).get("version", {}).get("name") == target_name, "Upgrade target changed"
    status = cluster.get("status", {})
    assert status.get("state") == "CLUSTER_STATE_READY", "Cluster provisioning state changed during upgrade"
    history = status.get("upgradeHistory", [])
    assert len(history) == 1, f"Expected one aggregate history entry, found {len(history)}"
    entry = history[0]
    assert entry.get("sourceVersion") == source, "Aggregate history source version changed"
    assert entry.get("targetVersion") == target, "Aggregate history target version changed"
    assert entry.get("acceptedTime") == accepted, "Aggregate history accepted time changed"
    assert status.get("versionTransitionTime") == accepted, "Version transition time differs from acceptance"
    state = entry.get("state", "")
    assert state in {
        "CLUSTER_UPGRADE_STATE_PENDING",
        "CLUSTER_UPGRADE_STATE_PROGRESSING",
        "CLUSTER_UPGRADE_STATE_TIMED_OUT",
        "CLUSTER_UPGRADE_STATE_SUCCEEDED",
        "CLUSTER_UPGRADE_STATE_FAILED",
    }, f"Unknown aggregate upgrade state {state!r}"
    observed = status.get("observedVersion", "")
    node_statuses = status.get("nodeSets", {})
    assert set(node_statuses) == node_sets, "Public node-set membership changed during upgrade"
    pool_versions = {name: node_statuses[name].get("observedVersion", "") for name in node_sets}
    return state, observed, pool_versions


def wait_for_upgrade(
    *,
    grpc: GRPCClient,
    refs: ClusterRefs,
    source: str,
    target: str,
    target_name: str,
    accepted: str,
    accepted_at: float,
    node_counts: dict[str, int],
    timeouts: UpgradeTimeouts,
    on_poll: Callable[[], None],
) -> dict[str, Any]:
    """Bound one aggregate attempt by deployed timeout settings plus grace."""
    maximum_seconds = timeouts.maximum_seconds(node_counts) + UPGRADE_GRACE_SECONDS
    maximum_deadline = accepted_at + maximum_seconds
    timeout_grace_deadline: float | None = None
    last_sample: tuple[str, str, tuple[tuple[str, str], ...]] | None = None
    last_log_at = accepted_at
    while True:
        on_poll()
        cluster = grpc.get_cluster(cluster_id=refs.uuid)["object"]
        now = time.monotonic()
        state, observed, pool_versions = _public_upgrade_sample(
            cluster,
            source=source,
            target=target,
            target_name=target_name,
            node_sets=set(node_counts),
            accepted=accepted,
        )
        sample = (state, observed, tuple(sorted(pool_versions.items())))
        if sample != last_sample or now - last_log_at >= 60:
            logger.info(
                "CaaS upgrade progress: state=%s control_plane=%s node_sets=%s elapsed_seconds=%d",
                state,
                observed,
                dict(sorted(pool_versions.items())),
                int(now - accepted_at),
            )
            last_sample = sample
            last_log_at = now

        if state == "CLUSTER_UPGRADE_STATE_FAILED":
            raise E2EFailure(Kind.STUCK_STATE, "Aggregate cluster upgrade failed", ids={"cluster": refs.uuid})
        if state == "CLUSTER_UPGRADE_STATE_TIMED_OUT" and timeout_grace_deadline is None:
            timeout_grace_deadline = now + UPGRADE_GRACE_SECONDS
        deadline = (
            min(maximum_deadline, timeout_grace_deadline) if timeout_grace_deadline is not None else maximum_deadline
        )
        if now > deadline:
            limit = (
                "public timeout warning plus grace"
                if timeout_grace_deadline is not None and timeout_grace_deadline <= maximum_deadline
                else "configured maximum plus grace"
            )
            raise E2EFailure(
                Kind.STUCK_STATE,
                f"Aggregate upgrade did not succeed within {limit}; elapsed_seconds={int(now - accepted_at)}, "
                f"maximum_seconds={int(maximum_seconds)}, last state={state}, control-plane version={observed!r}, "
                f"node-set versions={pool_versions!r}",
                ids={"cluster": refs.uuid},
            )
        if (
            state == "CLUSTER_UPGRADE_STATE_SUCCEEDED"
            and observed == target
            and all(version == target for version in pool_versions.values())
        ):
            entry = cluster["status"]["upgradeHistory"][0]
            transitioned = entry.get("stateTransitionTime", "")
            assert transitioned, "Succeeded history entry has no state transition time"
            assert datetime.fromisoformat(transitioned.replace("Z", "+00:00")) >= datetime.fromisoformat(
                accepted.replace("Z", "+00:00")
            )
            return cluster

        time.sleep(min(POLL_SECONDS, max(0, deadline - now)))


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


def wait_for_final_hypershift(
    *, grpc: GRPCClient, k8s: K8sClient, refs: ClusterRefs, target: str, target_image: str
) -> dict[str, Any]:
    """Bound the final direct CR correlation after public success."""
    last_failure = "no final HyperShift observation"

    def ready(current: dict[str, Any]) -> bool:
        nonlocal last_failure
        try:
            assert_final_hypershift(current=current, target=target, target_image=target_image)
        except AssertionError as exc:
            last_failure = str(exc)
            return False
        return True

    try:
        return poll_until(
            fn=lambda: snapshot(grpc=grpc, k8s=k8s, refs=refs),
            until=ready,
            retries=FINAL_HYPERSHIFT_RETRIES,
            delay=FINAL_HYPERSHIFT_POLL_SECONDS,
            description="owned HostedCluster and NodePools at the target release and healthy",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=refs.co_name,
        )
    except StuckState:
        raise E2EFailure(
            Kind.STUCK_STATE, f"HyperShift final state did not converge: {last_failure}", ids={"cluster": refs.uuid}
        ) from None
