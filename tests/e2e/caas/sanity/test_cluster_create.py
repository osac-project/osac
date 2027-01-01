from __future__ import annotations

import contextlib
import itertools
import logging
import os
import subprocess
import tempfile
import time
from collections.abc import Callable
from dataclasses import dataclass
from datetime import UTC, datetime
from decimal import Decimal
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.caas.acm_registration import assert_acm_registration
from tests.e2e.caas.add_on_operators import (
    _assert_cluster_add_on_operators_installed,
    _ensure_published_operators,
    _restore_operator_publication,
)
from tests.e2e.caas.deletion_diagnostics import snapshot_cluster_deletion
from tests.e2e.core.failure_report import capture_failure, capture_snapshot
from tests.e2e.core.fulfillment_trust import assert_cluster_trust, assert_management_tls
from tests.e2e.core.grpc_client import PRIVATE_API, PUBLIC_API, GRPCClient, host_quota_dimension
from tests.e2e.core.helpers import (
    WORKER_HOST_RETRIES,
    assert_no_network_attachment,
    assert_no_network_jobs,
    unique_name,
    wait_for_cluster_deleting,
    wait_for_cluster_deletion_without_cleanup,
    wait_for_cluster_grpc_deleting_or_archived,
    wait_for_cluster_grpc_removal,
    wait_for_cluster_guest_readiness,
    wait_for_cluster_order_condition,
    wait_for_cluster_order_cr,
    wait_for_cluster_progressing,
    wait_for_cluster_ready,
    wait_for_guest_cluster_health,
    wait_for_hosted_cluster_kubeconfig,
    wait_for_hosted_cluster_reference,
    wait_for_worker_agents,
    wait_for_worker_aggregates,
    wait_for_worker_installation,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import HEARTBEAT_TYPE, MeteringCollector
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind

# The host quota and worker metric checks need an instance type that no other parallel test uses.
pytestmark = [pytest.mark.sanity, pytest.mark.xdist_group("caas-create")]

_WORKER_METRICS = ("osac_caas_worker_desired", "osac_caas_worker_ready", "osac_caas_worker_provisioning_failures_total")
_WORKER_LEVEL_METRICS = _WORKER_METRICS[:2]
_WORKER_FAILURE_METRIC = _WORKER_METRICS[2]
_WORKER_METRIC_LABELS = {"tenant", "worker_type", "instance_type"}
logger = logging.getLogger(__name__)


def test_cluster_cancel_after_observed_preliminary_agent_binding(
    cli: OsacCLI,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    cluster_template: str,
    caas_disk_image_version: str,
    pull_secret_name: str,
    ssh_key_secret: str,
) -> None:
    """Timing-sensitive OSAC-7754 demonstration, not a deterministic regression.

    Observe OSAC's preliminary deployment reference, then cancel normally.
    Native controllers remain active: recorded claims are only a snapshot,
    not proof that the Agent was never claimed or cannot be claimed next.
    Missing the window fails the precondition; successful cleanup does not
    establish that the conditional failure is fixed. Intended for a draft,
    DO-NOT-MERGE demonstration, requiring real native controllers and hardware.
    """
    private_grpc.ensure_bare_metal_instance_type(
        name="ci-worker-bm", host_label_selector={"osac.openshift.io/host-type": "default"}
    )
    uuid = cli.create_cluster(
        name=unique_name("e2e-preliminary-cancel"),
        template=cluster_template,
        version=caas_disk_image_version,
        node_sets={"workers": {"size": 1, "baremetal_instance_type": {"name": "ci-worker-bm"}}},
        pull_secret=pull_secret_name,
        ssh_key=ssh_key_secret,
    )
    k8s = k8s_hub_client
    co_name = ""
    agent_uids: set[str] = set()

    def _agents() -> list[dict[str, Any]]:
        return k8s.list_json(resource="agents.agent-install.openshift.io", namespace=k8s.namespace)["items"]

    def _log_agent(agent: dict[str, Any]) -> None:
        metadata = agent["metadata"]
        spec = agent.get("spec", {})
        deployment = spec.get("clusterDeploymentName") or {}
        status = agent.get("status", {})
        debug_state = status.get("debugInfo", {}).get("state")
        if debug_state not in {
            "discovering",
            "known",
            "insufficient",
            "installing",
            "installing-in-progress",
            "installed",
            "added-to-existing-cluster",
            "unbinding",
            "unbinding-pending-user-action",
            "known-unbound",
            "discovering-unbound",
            "disconnected-unbound",
            "insufficient-unbound",
            "disabled-unbound",
            "error",
        }:
            debug_state = "omitted"
        logger.info(
            "Cancellation Agent namespace=%s name=%s uid=%s deployment=%s/%s "
            "agentMachineRef=%s agentMachineRefNamespace=%s ignitionEndpointPresent=%s "
            "debugState=%s installed=%s terminating=%s finalizers=%d",
            metadata["namespace"],
            metadata["name"],
            metadata["uid"],
            deployment.get("namespace"),
            deployment.get("name"),
            metadata.get("labels", {}).get("agentMachineRef"),
            metadata.get("annotations", {}).get("agentMachineRefNamespace"),
            bool(spec.get("ignitionEndpointTokenReference") or spec.get("ignitionEndpoint")),
            debug_state,
            any(
                condition.get("type") == "Installed" and condition.get("status") == "True"
                for condition in status.get("conditions", [])
            ),
            bool(metadata.get("deletionTimestamp")),
            len(metadata.get("finalizers") or []),
        )

    def _snapshot() -> None:
        try:
            for line in snapshot_cluster_deletion(k8s, co_name):
                logger.info("CaaS cancellation snapshot: %s", line)
            orders = k8s.list_json(resource="clusterorders", namespace=k8s.namespace)["items"]
            for order in orders:
                if order["metadata"]["name"] == co_name:
                    for worker in order.get("status", {}).get("workers", []):
                        logger.info(
                            "Cancellation worker name=%s bmi=%s phase=%s",
                            worker.get("name"),
                            worker.get("bareMetalInstance", {}).get("id"),
                            worker.get("phase"),
                        )
            for agent in _agents():
                if (
                    agent["metadata"]["uid"] in agent_uids
                    or agent["metadata"].get("labels", {}).get("osac.openshift.io/cluster-order") == co_name
                ):
                    _log_agent(agent)
        except Exception:
            logger.warning("CaaS cancellation diagnostics unavailable")

    try:
        co_name = wait_for_cluster_order_cr(k8s=k8s, uuid=uuid)
        tenant = grpc.get_cluster(cluster_id=uuid)["object"]["metadata"]["tenant"]
        order = k8s.get_json(resource="clusterorder", name=co_name)
        co_uid = order["metadata"]["uid"]
        assert co_uid and order["metadata"]["namespace"] == k8s.namespace
        assert order["metadata"]["annotations"]["osac.openshift.io/tenant"] == tenant
        infra_env_name = _wait_for_cluster_infra_env_name(k8s=k8s, co_name=co_name)

        def _observe_preliminary_binding() -> bool:
            current = k8s.get_json(resource="clusterorder", name=co_name)
            assert current["metadata"]["uid"] == co_uid, "ClusterOrder identity changed"
            bmis = _list_owned_worker_bmis(grpc=grpc, co_name=co_name, tenant=tenant)
            workers = {
                worker["name"]: worker
                for worker in current.get("status", {}).get("workers", [])
                if worker.get("bareMetalInstance", {}).get("id") in bmis
            }
            for agent in _agents():
                metadata = agent["metadata"]
                labels = metadata.get("labels", {})
                if (
                    labels.get("osac.openshift.io/cluster-order") != co_name
                    or labels.get("osac.openshift.io/worker-name") not in workers
                    or labels.get("infraenvs.agent-install.openshift.io") != infra_env_name
                ):
                    continue
                assert metadata["namespace"] == k8s.namespace and metadata["uid"]
                agent_uids.add(metadata["uid"])
                spec = agent.get("spec", {})
                if (
                    spec.get("clusterDeploymentName") == {"name": co_name, "namespace": k8s.namespace}
                    and spec.get("approved") is True
                ):
                    logger.info(
                        "Observed preliminary binding for ClusterOrder %s uid=%s worker=%s",
                        co_name,
                        co_uid,
                        labels["osac.openshift.io/worker-name"],
                    )
                    _log_agent(agent)
                    return True
            return False

        poll_until(
            fn=_observe_preliminary_binding,
            until=bool,
            retries=480,
            delay=5,
            description=f"{co_name} preliminary Agent binding precondition (window may be missed)",
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=co_name,
        )
        cli.delete_cluster(uuid=uuid)

        last_snapshot = time.monotonic()

        def _natural_workers_removed() -> bool:
            nonlocal last_snapshot
            if time.monotonic() - last_snapshot >= 60:
                _snapshot()
                last_snapshot = time.monotonic()
            remaining_bmis = _list_owned_worker_bmis(grpc=grpc, co_name=co_name, tenant=tenant)
            remaining_agents = [
                agent
                for agent in _agents()
                if agent["metadata"]["uid"] in agent_uids
                or (agent["metadata"].get("labels", {}).get("osac.openshift.io/cluster-order") == co_name)
            ]
            return not remaining_bmis and not remaining_agents

        poll_until(
            fn=_natural_workers_removed,
            until=bool,
            retries=480,
            delay=5,
            retry_on_error=True,
            description=f"{co_name} natural owned Agent/BMI removal after preliminary cancellation",
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=co_name,
        )
        _wait_for_cluster_and_infraenv_deletion(
            k8s=k8s, co_name=co_name, infra_env_name=infra_env_name, on_poll=lambda: None, on_timeout=_snapshot
        )
        wait_for_cluster_grpc_removal(grpc=grpc, uuid=uuid)
    finally:
        if co_name:
            _snapshot()
        # Retry only the owned API deletion. Never repair bindings/finalizers;
        # stalled resources remain diagnosable and the original failure survives.
        try:
            cli.delete_cluster(uuid=uuid)
        except Exception:
            logger.warning("Owned cluster API deletion retry failed; no binding/finalizer repair attempted")


def _metric_samples(metrics: str, metric_name: str) -> list[str]:
    return [line for line in metrics.splitlines() if line.startswith(f"{metric_name}{{")]


def _own_worker_samples(metrics: str, metric_name: str) -> list[str]:
    """The samples of this test's instance type: clusters of parallel tests have samples too."""
    return [sample for sample in _metric_samples(metrics, metric_name) if 'instance_type="ci-worker-bm"' in sample]


def _assert_worker_metrics(metrics: str) -> None:
    for metric_name in _WORKER_LEVEL_METRICS:
        assert f"# TYPE {metric_name} " in metrics, f"Missing {metric_name} metric family"
        samples = _own_worker_samples(metrics, metric_name)
        assert samples, f"Missing {metric_name} samples for ci-worker-bm"
        _assert_worker_metric_labels(metric_name, samples)

    failure_samples = _metric_samples(metrics, _WORKER_FAILURE_METRIC)
    if failure_samples:
        assert f"# TYPE {_WORKER_FAILURE_METRIC} counter" in metrics
        _assert_worker_metric_labels(_WORKER_FAILURE_METRIC, failure_samples)


def _assert_worker_metric_labels(metric_name: str, samples: list[str]) -> None:
    for sample in samples:
        labels = sample.split("{", 1)[1].split("}", 1)[0]
        label_names = {label.split("=", 1)[0] for label in labels.split(",")}
        assert label_names == _WORKER_METRIC_LABELS, (
            f"{metric_name} labels {sorted(label_names)} do not match {sorted(_WORKER_METRIC_LABELS)}"
        )


def _list_owned_worker_bmis(*, grpc: GRPCClient, co_name: str, tenant: str) -> dict[str, dict[str, Any]]:
    """Find tenant-visible BMIs and reject any that falsely claim this ClusterOrder."""
    bmi_filter = f'this.metadata.labels["osac.openshift.io/cluster-order"] == "{co_name}"'
    workers: dict[str, dict[str, Any]] = {}
    for bmi_id in grpc.list_baremetal_instance_ids(filter_expr=bmi_filter):
        bmi = grpc.get_baremetal_instance(bmi_id=bmi_id)["object"]
        metadata = bmi["metadata"]
        assert metadata["tenant"] == tenant
        assert metadata["labels"]["osac.openshift.io/cluster-order"] == co_name
        assert metadata["annotations"]["osac.openshift.io/owner-reference"] == f"ClusterOrder/{co_name}"
        workers[bmi_id] = bmi
    return workers


def _host_usage(private_grpc: GRPCClient, tenant: str, dimension: str) -> tuple[int, int]:
    report = private_grpc.call(service=f"{PRIVATE_API}.QuotaUsage/Get", data={"tenant": tenant}, emit_defaults=True)[
        "report"
    ]
    entries = [entry for entry in report.get("dimensions", []) if entry.get("dimension") == dimension]
    assert entries, f"the usage report of tenant {tenant} has no {dimension} entry"
    entry = entries[0]
    return int(entry["usage"]), int(entry["limit"])


def _cluster_hosts(grpc: GRPCClient, cluster_id: str) -> list[dict[str, Any]]:
    """The hosts the usage counter nets the cluster's ask against."""
    hosts = []
    for bmi_id in grpc.list_baremetal_instance_ids():
        bmi = grpc.get_baremetal_instance(bmi_id=bmi_id)["object"]
        if (bmi.get("status", {}).get("cluster", {}) or {}).get("id") == cluster_id:
            hosts.append(bmi)
    return hosts


def _wait_for_cluster_and_infraenv_deletion(
    *, k8s: K8sClient, co_name: str, infra_env_name: str, on_poll: Callable[[], None], on_timeout: Callable[[], None]
) -> None:
    """Observe parent removal before starting the dependent garbage-collection budget."""
    try:
        wait_for_cluster_deletion_without_cleanup(k8s=k8s, name=co_name, on_poll=on_poll)
    except TimeoutError:
        on_timeout()
        raise TimeoutError("ClusterOrder natural teardown timed out") from None

    def _infraenv_absent_with_snapshot() -> bool:
        on_poll()
        return k8s.is_absent(resource="infraenv.agent-install.openshift.io", name=infra_env_name)

    try:
        poll_until(
            fn=_infraenv_absent_with_snapshot,
            until=lambda value: value is True,
            retries=60,
            delay=5,
            description="InfraEnv removal after ClusterOrder deletion",
            retry_on_error=True,
            resource_kind=WaitResourceKind.INFRA_ENV,
            resource_id=infra_env_name,
        )
    except TimeoutError:
        on_timeout()
        raise TimeoutError("InfraEnv garbage collection timed out after ClusterOrder removal") from None


@dataclass(frozen=True)
class _ClusterResources:
    """Verified resources and HostedCluster identity shared by CaaS journeys."""

    co_name: str
    owned_bmi_ids: set[str]
    infra_env_name: str
    hosted_cluster_name: str
    hosted_cluster_namespace: str


@dataclass(frozen=True)
class _AvailableCluster(_ClusterResources):
    """Additional cluster details needed by metering and scaling."""

    node_sets: dict[str, Any]
    worker_node_set: str
    worker_instance_type: str
    original_size: int


def _assert_worker_agents_and_installation(*, k8s: K8sClient, co_name: str, namespace: str, expected: int) -> None:
    """Report registration and installation as separate, named bring-up phases."""
    wait_for_worker_agents(k8s=k8s, co_name=co_name, namespace=namespace, expected_agents=expected)
    wait_for_worker_installation(k8s=k8s, co_name=co_name, namespace=namespace, expected_agents=expected)


def _assert_operator_worker_metrics(*, k8s: K8sClient, co_name: str) -> None:
    try:
        worker_metrics = poll_until(
            fn=k8s.get_operator_metrics,
            until=lambda output: all(_own_worker_samples(output, metric_name) for metric_name in _WORKER_LEVEL_METRICS),
            retries=30,
            delay=5,
            description=f"{co_name} worker metrics",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=co_name,
        )
    except (subprocess.CalledProcessError, RuntimeError) as exc:
        detail = (
            (exc.stderr or exc.output or str(exc)).strip()
            if isinstance(exc, subprocess.CalledProcessError)
            else str(exc)
        )
        pytest.fail(
            f"Cannot verify CaaS worker metrics for ClusterOrder {co_name}: "
            f"the operator metrics endpoint is unavailable ({detail}); "
            "this is an infrastructure/profile failure.",
            pytrace=False,
        )
    _assert_worker_metrics(worker_metrics)


def _assert_cluster_version_propagated(
    *, k8s: K8sClient, co_name: str, cluster: dict[str, Any], cluster_order_spec: dict[str, Any], version_name: str
) -> tuple[str, str]:
    """Check fulfillment version resolution through to the HostedCluster release image."""
    resolved_version = cluster.get("object", {}).get("spec", {}).get("version", {}).get("name", "")
    assert resolved_version, "Cluster should have a resolved version name"
    assert resolved_version == version_name

    co_release_image = cluster_order_spec.get("releaseImage", "")
    assert co_release_image, "ClusterOrder should have a resolved releaseImage"

    hosted_cluster_name, hosted_cluster_ns = wait_for_hosted_cluster_reference(k8s=k8s, co_name=co_name)

    hosted_cluster_image = run(
        *k8s._base(),
        "get",
        "hostedcluster",
        hosted_cluster_name,
        "-n",
        hosted_cluster_ns,
        "-o",
        "jsonpath={.spec.release.image}",
    )
    assert hosted_cluster_image == co_release_image, (
        f"HostedCluster image {hosted_cluster_image!r} != ClusterOrder releaseImage {co_release_image!r}"
    )
    return hosted_cluster_name, hosted_cluster_ns


def _assert_worker_node_request(
    *, node_sets: dict[str, Any], cluster_order_spec: dict[str, Any]
) -> tuple[str, int, str]:
    assert node_sets, "Cluster spec should have at least one node set for the scaling test"
    worker_node_set = next(iter(node_sets))
    original_size = int(node_sets[worker_node_set].get("size", 1))
    node_requests = cluster_order_spec.get("nodeRequests", [])
    assert len(node_requests) == 1, "Expected one node request for the CaaS sanity scenario"
    assert all("resourceClass" not in request for request in node_requests)
    worker_instance_type = node_requests[0]["bareMetal"]["instanceType"]
    assert worker_instance_type == node_sets[worker_node_set]["bareMetal"]["instanceType"]["name"] == "ci-worker-bm"
    assert int(node_requests[0]["numberOfNodes"]) == original_size
    return worker_node_set, original_size, worker_instance_type


def _assert_guest_workers_ready(
    *,
    k8s: K8sClient,
    co_name: str,
    hosted_cluster_name: str,
    hosted_cluster_ns: str,
    worker_node_set: str,
    worker_instance_type: str,
    expected_workers: int,
) -> None:
    def _get_node_pool() -> dict[str, Any] | None:
        node_pools = k8s.list_json(resource="nodepools.hypershift.openshift.io", namespace=hosted_cluster_ns).get(
            "items", []
        )
        return next(
            (
                item
                for item in node_pools
                if item.get("metadata", {}).get("labels", {}).get("osac.openshift.io/cluster-order") == co_name
                and item.get("metadata", {}).get("labels", {}).get("osac.openshift.io/node-set") == worker_node_set
            ),
            None,
        )

    workload_kubeconfig = wait_for_hosted_cluster_kubeconfig(
        k8s=k8s, hosted_cluster_namespace=hosted_cluster_ns, hosted_cluster_name=hosted_cluster_name
    )
    with tempfile.NamedTemporaryFile(prefix="osac-workload-", suffix=".kubeconfig") as kubeconfig_file:
        kubeconfig_file.write(workload_kubeconfig)
        kubeconfig_file.flush()
        workload_k8s_client = K8sClient(
            namespace=hosted_cluster_ns, kubeconfig=kubeconfig_file.name, as_system_admin=False
        )
        node_pool = wait_for_cluster_guest_readiness(
            k8s=k8s,
            name=co_name,
            workload_k8s=workload_k8s_client,
            cluster_name=hosted_cluster_name,
            expected_workers=expected_workers,
            get_node_pool=_get_node_pool,
            expected_ready_nodes=expected_workers,
            node_pool_description=f"{hosted_cluster_name} NodePool {worker_node_set} ready nodes",
            # The NodePool's real name, matching the AAP role's template
            # nodepool_prefix + '-' + node_set with prefix
            # "nodepool-{hosted_cluster_name}" -- not the NodeSet label.
            node_pool_id=f"nodepool-{hosted_cluster_name}-{worker_node_set}",
            hosted_cluster_namespace=hosted_cluster_ns,
        )
    assert node_pool is not None, f"No NodePool found for NodeSet {worker_node_set!r}"
    assert node_pool.get("metadata", {}).get("name") == f"nodepool-{hosted_cluster_name}-{worker_node_set}"
    labels = node_pool.get("metadata", {}).get("labels", {})
    assert labels.get("osac.openshift.io/instance_type") == worker_instance_type
    assert "osac.openshift.io/resource_class" not in labels
    selector = node_pool.get("spec", {}).get("platform", {}).get("agent", {}).get("agentLabelSelector", {})
    assert selector.get("matchLabels", {}) == {
        "osac.openshift.io/cluster-order": co_name,
        "osac.openshift.io/node-set": worker_node_set,
    }


def _assert_worker_bmi_resources(
    *,
    k8s: K8sClient,
    co_name: str,
    tenant: str,
    candidate_bmis: dict[str, dict[str, Any]],
    instance_types: set[str],
    ssh_key_id: str,
) -> set[str]:
    """Return only verified test-owned IDs for use in deletion assertions."""
    owned_bmi_ids: set[str] = set()
    for bmi_id, bmi in candidate_bmis.items():
        spec = bmi["spec"]
        assert spec.get("catalogItem", spec.get("catalog_item")) is None
        assert spec["template"]["id"] == "osac.templates.bm_host_provisioning"
        assert spec["template"]["shared"] is True
        instance_type = spec.get("instanceType", spec.get("instance_type", {}))
        assert instance_type["name"] in instance_types
        assert instance_type["shared"] is True
        ssh_key_ref = spec.get("sshKey", spec.get("ssh_key", {}))
        if ssh_key_id:
            assert ssh_key_ref.get("id") == ssh_key_id, "child BMI must reference the registered Secret"
        else:
            assert not ssh_key_ref.get("id"), "child BMI must not carry a key the cluster does not select"
        assert not spec.get("sshPublicKey") and not spec.get("ssh_public_key"), "inline keys are removed"
        cr_name = poll_until(
            fn=lambda bmi_id=bmi_id: k8s.get_baremetal_instance_name(uuid=bmi_id, checked=False),
            until=bool,
            retries=30,
            delay=2,
            description=f"{co_name} worker {bmi_id} Kubernetes BMI CR",
            retry_on_error=True,
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
            resource_id=bmi_id,
        )
        cr = k8s.get_json(resource="baremetalinstance", name=cr_name)
        assert cr["metadata"]["labels"]["osac.openshift.io/baremetalinstance-uuid"] == bmi_id
        assert cr["metadata"]["annotations"]["osac.openshift.io/tenant"] == tenant
        owned_bmi_ids.add(bmi_id)
    return owned_bmi_ids


def _wait_for_cluster_infra_env_name(*, k8s: K8sClient, co_name: str) -> str:
    return poll_until(
        fn=lambda: k8s.get_cluster_order_infra_env_name(name=co_name, checked=False),
        until=lambda value: value != "",
        retries=30,
        delay=2,
        description=f"{co_name} InfraEnv name",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


def _assert_worker_provisioning(
    *, grpc: GRPCClient, k8s: K8sClient, uuid: str, co_name: str
) -> tuple[str, dict[str, dict[str, Any]]]:
    """Check tenant-visible workers, Agent installation, and operator metrics."""
    logger.info("CaaS: waiting for ClusterOrder to progress")
    wait_for_cluster_progressing(k8s=k8s, name=co_name)
    cluster_tenant = grpc.get_cluster(cluster_id=uuid)["object"]["metadata"]["tenant"]
    logger.info("CaaS phase: BareMetalInstances binding")
    logger.info("CaaS: waiting for tenant-visible child BareMetalInstance")
    candidate_bmis = poll_until(
        fn=lambda: _list_owned_worker_bmis(grpc=grpc, co_name=co_name, tenant=cluster_tenant),
        until=bool,
        retries=WORKER_HOST_RETRIES,
        delay=5,
        description=f"{co_name} tenant-visible child BareMetalInstances",
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    logger.info("CaaS: child BareMetalInstance found")

    co = k8s.get_json(resource="clusterorder", name=co_name)
    assert co["metadata"]["annotations"]["osac.openshift.io/tenant"] == cluster_tenant
    namespace = co["metadata"]["namespace"]
    assert namespace == k8s.namespace
    _assert_worker_agents_and_installation(
        k8s=k8s, co_name=co_name, namespace=namespace, expected=_expected_worker_count(co)
    )
    _assert_worker_aggregates(k8s=k8s, co_name=co_name, expected_workers=_expected_worker_count(co))
    _assert_operator_worker_metrics(k8s=k8s, co_name=co_name)
    return cluster_tenant, candidate_bmis


def _assert_disabled_networking_cluster(*, k8s: K8sClient, co_name: str, automatic_endpoints: bool) -> None:
    """Disabled mode: no provider networking work, and no claimed endpoints.

    Endpoint conditions only exist for templates that declare the automatic CaaS
    endpoint capability; the legacy flow never sets EndpointsReady and publishes
    its own ingress.
    """
    if automatic_endpoints:
        endpoints = k8s.get_condition(resource="clusterorder", name=co_name, condition_type="EndpointsReady")
        assert endpoints.get("status") == "True", f"ClusterOrder {co_name} EndpointsReady must be True: {endpoints}"
        assert endpoints.get("reason") == "ProvisioningDisabled", (
            f"ClusterOrder {co_name} EndpointsReady reason {endpoints.get('reason')!r}, "
            f"expected 'ProvisioningDisabled': {endpoints}"
        )
        assert k8s.get_cluster_order_status(name=co_name).get("ingressEndpoint", "") == "", (
            f"ClusterOrder {co_name} must not claim a tenant ingress address while provider networking is disabled"
        )
    assert_no_network_jobs(
        k8s=k8s, resource="clusterorder", name=co_name, context=f"ClusterOrder {co_name} disabled mode"
    )


def assert_cluster_available(
    *,
    grpc: GRPCClient,
    k8s: K8sClient,
    metering: MeteringCollector,
    uuid: str,
    version_name: str,
    networking_provisioning_enabled: bool,
    cluster_template: str,
    expected_ssh_key: str = "",
) -> _AvailableCluster:
    """Verify provisioning, version propagation, guest readiness, and worker ownership."""
    logger.info("CaaS: waiting for ClusterOrder")
    co_name = wait_for_cluster_order_cr(k8s=k8s, uuid=uuid)
    assert uuid in grpc.list_cluster_ids()
    cluster_tenant, candidate_bmis = _assert_worker_provisioning(grpc=grpc, k8s=k8s, uuid=uuid, co_name=co_name)

    wait_for_cluster_order_condition(k8s=k8s, name=co_name, condition_type="ClusterAvailable")

    # The cluster was created without a project, so its heartbeats must carry
    # no project dimension: the engine emits only the facts a resource carries.
    metering.expect_no_project()
    # The control-plane meter has once: [READY] semantics: a cluster bills its
    # installation time only when it reaches READY, and ClusterAvailable=True
    # does not imply phase Ready (the operator's Ready gate additionally needs
    # ClusterVersion success and all NodePools ready), so wait for the phase
    # the billing gate actually keys on before expecting the heartbeat.
    wait_for_cluster_ready(k8s=k8s, name=co_name)
    if not networking_provisioning_enabled:
        automatic_endpoints = k8s.get_cluster_order_spec(name=co_name).get("supportsAutomaticCaaSEndpoints") is True
        _assert_disabled_networking_cluster(k8s=k8s, co_name=co_name, automatic_endpoints=automatic_endpoints)
    metering.expect(HEARTBEAT_TYPE, resource_id=uuid, timeout=300, resource_kind=WaitResourceKind.CLUSTER_ORDER)
    metering.verify()

    cluster = grpc.get_cluster(cluster_id=uuid)
    cluster_order_spec = k8s.get_cluster_order_spec(name=co_name)
    # The ClusterOrder carries only the canonical Secret ID; key material never
    # crosses the Fulfillment boundary.
    ssh_key_id = cluster.get("object", {}).get("spec", {}).get("sshKey", {}).get("id", "")
    if ssh_key_id:
        assert cluster_order_spec.get("sshKey", {}).get("id") == ssh_key_id
        assert "sshPublicKey" not in cluster_order_spec and "ssh_public_key" not in cluster_order_spec
    hosted_cluster_name, hosted_cluster_ns = _assert_cluster_version_propagated(
        k8s=k8s, co_name=co_name, cluster=cluster, cluster_order_spec=cluster_order_spec, version_name=version_name
    )
    assert_acm_registration(
        k8s=k8s,
        hosted_cluster_name=hosted_cluster_name,
        hosted_cluster_ns=hosted_cluster_ns,
        cluster_template=cluster_template,
    )
    node_sets = cluster.get("object", {}).get("spec", {}).get("nodeSets", {})
    worker_node_set, original_size, worker_instance_type = _assert_worker_node_request(
        node_sets=node_sets, cluster_order_spec=cluster_order_spec
    )
    _assert_guest_workers_ready(
        k8s=k8s,
        co_name=co_name,
        hosted_cluster_name=hosted_cluster_name,
        hosted_cluster_ns=hosted_cluster_ns,
        worker_node_set=worker_node_set,
        worker_instance_type=worker_instance_type,
        expected_workers=original_size,
    )
    owned_bmi_ids = _assert_worker_bmi_resources(
        k8s=k8s,
        co_name=co_name,
        tenant=cluster_tenant,
        candidate_bmis=candidate_bmis,
        instance_types={worker_instance_type},
        ssh_key_id=ssh_key_id,
    )
    if not networking_provisioning_enabled:
        for bmi_id in owned_bmi_ids:
            assert_no_network_attachment(k8s=k8s, target_kind="BareMetalInstance", target_id=bmi_id)
    infra_env_name = _wait_for_cluster_infra_env_name(k8s=k8s, co_name=co_name)
    if expected_ssh_key:
        # The operator materializes the registered Secret's public key into the
        # InfraEnv at creation; the CR is the only deployed place key bytes
        # appear, and it must match the key the suite registered.
        infra_env = k8s.get_json(resource="infraenvs.agent-install.openshift.io", name=infra_env_name)
        assert infra_env["spec"]["sshAuthorizedKey"] == expected_ssh_key, (
            "InfraEnv must carry the resolved registered SSH public key"
        )
    return _AvailableCluster(
        co_name=co_name,
        node_sets=node_sets,
        worker_node_set=worker_node_set,
        worker_instance_type=worker_instance_type,
        original_size=original_size,
        hosted_cluster_name=hosted_cluster_name,
        hosted_cluster_namespace=hosted_cluster_ns,
        owned_bmi_ids=owned_bmi_ids,
        infra_env_name=infra_env_name,
    )


def _assert_cluster_metering(*, metering: MeteringCollector, uuid: str, cluster_template: str) -> None:
    """Verify the cluster's control plane bills and carries its template dimension.

    Worker nodes no longer bill through the cluster: they bill as the bare-metal
    instances they are, so the cluster sends only its control_plane meter.
    """
    heartbeat = metering.get_event(
        HEARTBEAT_TYPE, resource_id=uuid, timeout=180, resource_kind=WaitResourceKind.CLUSTER_ORDER
    )
    assert heartbeat.get("osacresourcetype") == "cluster_order"
    data = heartbeat.get("data", {})
    assert data.get("meter") == "control_plane", f"Wrong cluster meter: {data.get('meter')!r}"
    heartbeat_bd = data.get("billing_dimensions", {})
    assert heartbeat_bd.get("template") == cluster_template, (
        f"template mismatch: {heartbeat_bd.get('template')!r} != {cluster_template!r}"
    )


def _assert_worker_metering(*, metering: MeteringCollector, uuid: str, cluster: _AvailableCluster) -> None:
    """Verify the cluster's workers bill as bare metal instances, attributed to the cluster.

    Every worker heartbeat carries the cluster reference and the node set it
    belongs to, so the bill names what the hardware ran for. Each worker's
    billed life is contiguous per meter with exact quantities, so no second of
    a worker bills twice.
    """
    assert cluster.owned_bmi_ids, "the available cluster has no workers to assert billing on"
    for bmi_id in sorted(cluster.owned_bmi_ids):
        heartbeat = metering.heartbeat_with_dimensions(
            bmi_id,
            {"cluster": uuid, "node_set": cluster.worker_node_set},
            timeout=180,
            resource_kind=WaitResourceKind.BARE_METAL_INSTANCE,
        )
        dimensions = heartbeat["data"]["billing_dimensions"]
        assert dimensions.get("instance_type") == cluster.worker_instance_type, (
            f"worker {bmi_id} bills with instance type {dimensions.get('instance_type')!r}, "
            f"want {cluster.worker_instance_type!r}"
        )
        assert heartbeat["data"]["usage"]["unit"] == "second"

        by_meter: dict[str, list[dict[str, Any]]] = {}
        for event in metering.get_all_events(HEARTBEAT_TYPE, bmi_id):
            by_meter.setdefault(event["data"]["meter"], []).append(event)
        assert set(by_meter) <= {"allocation", "consumption"}, f"worker {bmi_id} bills under meters {sorted(by_meter)}"
        assert "allocation" in by_meter, f"worker {bmi_id} never billed its host reservation"
        for meter, events in by_meter.items():
            net = _net_intervals(events)
            assert net, f"worker {bmi_id} has {meter} heartbeats but no net intervals"
            for start, end, quantity in net:
                assert quantity == _interval_seconds(start, end), (
                    f"worker {bmi_id}: net {meter} interval {start}..{end} bills {quantity}, "
                    "not its exact length: a second billed twice or lost"
                )
            for (_, previous_end, _), (start, _, _) in itertools.pairwise(net):
                assert start == previous_end, (
                    f"worker {bmi_id}: {meter} intervals are not contiguous: {previous_end} then {start}"
                )


def _assert_worker_billing_stops(*, metering: MeteringCollector, cluster: _ClusterResources, since: str) -> None:
    """The cluster's deletion clamps its workers' billing: nothing arrives after it."""
    for bmi_id in sorted(cluster.owned_bmi_ids):
        metering.assert_no_events(HEARTBEAT_TYPE, resource_id=bmi_id, since=since, within=120)


def _heartbeat_interval(event: dict[str, Any]) -> tuple[datetime, datetime, Decimal]:
    usage = event["data"]["usage"]
    return (datetime.fromisoformat(usage["from"]), datetime.fromisoformat(usage["to"]), Decimal(usage["quantity"]))


def _interval_seconds(start: datetime, end: datetime) -> Decimal:
    """The exact interval length in seconds, kept in decimal: heartbeat
    quantities carry six decimals and a float total loses the tail."""
    delta = end - start
    micros = (delta.days * 86400 + delta.seconds) * 1_000_000 + delta.microseconds
    return Decimal(micros) / Decimal(1_000_000)


def _net_intervals(events: list[dict[str, Any]]) -> list[tuple[datetime, datetime, Decimal]]:
    """Collapse signed heartbeats into the intervals the meter actually bills.

    Each heartbeat bills its quantity over its usage interval and a negative
    correction cancels the overlap, so a canceled tail disappears from the net
    instead of showing up as a gap or an overlap between raw intervals.
    """
    rates = [
        (start, end, quantity / _interval_seconds(start, end))
        for start, end, quantity in (_heartbeat_interval(event) for event in events)
    ]
    boundaries = sorted({moment for start, end, _ in rates for moment in (start, end)})
    intervals: list[tuple[datetime, datetime, Decimal]] = []
    for start, end in itertools.pairwise(boundaries):
        rate = sum(r for r_start, r_end, r in rates if r_start <= start and r_end >= end)
        if rate <= 0:
            continue
        quantity = rate * _interval_seconds(start, end)
        if intervals and intervals[-1][1] == start:
            previous_start, _, previous_quantity = intervals[-1]
            intervals[-1] = (previous_start, end, previous_quantity + quantity)
        else:
            intervals.append((start, end, quantity))
    return intervals


def _assert_cluster_deleted(
    *,
    grpc: GRPCClient,
    k8s: K8sClient,
    metering: MeteringCollector,
    uuid: str,
    cluster: _ClusterResources,
    on_removed: Callable[[], None] | None = None,
) -> None:
    """Observe natural worker/parent teardown and dependent GC without forced cleanup."""
    co_name = cluster.co_name
    wait_for_cluster_deleting(k8s=k8s, name=co_name)
    wait_for_cluster_grpc_deleting_or_archived(grpc=grpc, uuid=uuid)
    bmi_filter = f'this.metadata.labels["osac.openshift.io/cluster-order"] == "{co_name}"'
    last_snapshot = time.monotonic() - 60

    def _log_deletion_snapshot() -> None:
        nonlocal last_snapshot
        last_snapshot = time.monotonic()
        try:
            for line in snapshot_cluster_deletion(k8s, co_name):
                logger.info("CaaS deletion snapshot: %s", line)
        except Exception:  # Diagnostics must not change test outcomes.
            logger.warning("CaaS deletion snapshot unavailable")

    def _snapshot_if_due() -> None:
        if time.monotonic() - last_snapshot >= 60:
            _log_deletion_snapshot()

    def _bmis_removed_with_snapshot() -> bool:
        _snapshot_if_due()
        return cluster.owned_bmi_ids.isdisjoint(set(grpc.list_baremetal_instance_ids(filter_expr=bmi_filter)))

    poll_until(
        fn=_bmis_removed_with_snapshot,
        until=lambda value: value is True,
        # CAP-Agent unbinding has a 30-minute operator timeout; allow the
        # CAPI hooks and BMaaS deprovision to finish after it starts.
        retries=480,
        delay=5,
        description=f"{co_name} CaaS worker BMI removal",
        # A transient grpcurl transport/DNS failure must not abort the
        # remaining budget: retry it like the other CaaS poll sites.
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    assert cluster.infra_env_name is not None
    _wait_for_cluster_and_infraenv_deletion(
        k8s=k8s,
        co_name=co_name,
        infra_env_name=cluster.infra_env_name,
        on_poll=_snapshot_if_due,
        on_timeout=_log_deletion_snapshot,
    )
    assert not k8s.is_present(resource="clusterorder", name=co_name)
    wait_for_cluster_grpc_removal(grpc=grpc, uuid=uuid)
    if on_removed is not None:
        on_removed()
    # The cluster's control plane stopped billing with its deletion: net usage
    # past the moment the record was removed is zero, and nothing arrives after.
    deleted_after = datetime.now(UTC).isoformat()
    metering.assert_no_events(HEARTBEAT_TYPE, resource_id=uuid, since=deleted_after, within=120)
    # The deletion also clamps the workers' billing, whatever their own state.
    _assert_worker_billing_stops(metering=metering, cluster=cluster, since=deleted_after)


def _assert_catalog_created_cluster(
    *,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    uuid: str,
    catalog_item_id: str,
    pull_secret_name: str,
    ssh_key_secret: str,
    tenant: str,
) -> dict[str, Any]:
    """Check that the catalog offering, not caller input, materialized the cluster spec."""
    spec = grpc.get_cluster(cluster_id=uuid)["object"]["spec"]
    catalog_ref = spec.get("catalog_item", spec.get("catalogItem", {}))
    assert catalog_ref.get("id") == catalog_item_id
    template_ref = spec.get("template", {})
    assert template_ref.get("id"), "Catalog-created cluster must materialize its template reference"
    public_ssh_key_ref = spec.get("ssh_key", spec.get("sshKey"))
    assert isinstance(public_ssh_key_ref, dict), "the public Cluster response must preserve the SSH-key reference"
    for field in ("id", "name", "project", "tenant"):
        assert not public_ssh_key_ref.get(field), f"the public Cluster response must redact SSH-key {field}"
    assert not public_ssh_key_ref.get("shared", False), "the public Cluster response must not expose a shared selector"

    private_cluster = private_grpc.call(service=f"{PRIVATE_API}.Clusters/Get", data={"id": uuid})["object"]
    assert private_cluster["metadata"]["tenant"] == tenant
    private_spec = private_cluster["spec"]
    private_ssh_key_ref = private_spec.get("ssh_key", private_spec.get("sshKey", {}))
    assert private_ssh_key_ref.get("name") == ssh_key_secret
    assert private_ssh_key_ref.get("project") == "system"
    assert private_ssh_key_ref.get("id"), "the private reference must be canonicalized to the Secret ID"
    pull_secret_ref = spec.get("pull_secret_secret", spec.get("pullSecretSecret", {}))
    assert pull_secret_ref.get("name") == pull_secret_name
    return private_ssh_key_ref


def _assert_protected_ssh_key_inherited(
    *, private_grpc: GRPCClient, ssh_key_ref: dict[str, Any], worker_bmi_ids: set[str], tenant: str
) -> None:
    """Verify each CaaS worker keeps the exact protected reference selected by its Cluster."""
    assert worker_bmi_ids, "the available Cluster must own workers"
    fields = ("id", "name", "project", "tenant", "shared")

    def identity(reference: dict[str, Any]) -> tuple[Any, ...]:
        return tuple(reference.get(field, False if field == "shared" else "") for field in fields)

    expected = identity(ssh_key_ref)
    for bmi_id in worker_bmi_ids:
        worker = private_grpc.call(service=f"{PRIVATE_API}.BareMetalInstances/Get", data={"id": bmi_id})["object"]
        assert worker["metadata"]["tenant"] == tenant
        spec = worker["spec"]
        worker_ssh_key_ref = spec.get("ssh_key", spec.get("sshKey", {}))
        assert identity(worker_ssh_key_ref) == expected, (
            "worker SSH-key reference must exactly match its tenant Cluster reference"
        )


@pytest.mark.metering
def test_cluster_create(
    request: pytest.FixtureRequest,
    cli: OsacCLI,
    private_cli: OsacCLI,
    grpc: GRPCClient,
    private_grpc: GRPCClient,
    k8s_hub_client: K8sClient,
    cluster_template: str,
    caas_cluster_version: dict[str, str],
    pull_secret_name: str,
    protected_ssh_key_secret: str,
    ssh_public_key_path: str,
    metering: MeteringCollector,
    networking_provisioning_enabled: bool,
    jwt_tenant: str,
) -> None:
    """Verify the full CaaS cluster lifecycle through a catalog item: author a published
    ClusterCatalogItem, create a cluster from it, provision to Ready at a tenant limited
    to exactly its worker ask, version and releaseImage propagation to the HostedCluster,
    control-plane metering heartbeats, worker scale-up, and deletion."""

    operator_specs, publication_states, operator_ids = _ensure_published_operators(
        private_cli, private_grpc, ("cert-manager", "serverless")
    )
    catalog_item_id = ""
    limit_id = ""
    uuid = ""
    try:
        worker_instance_type_id = private_grpc.ensure_bare_metal_instance_type(name="ci-worker-bm")
        logger.info("CaaS: creating ClusterCatalogItem")
        # This tenant-owned offering locks the protected SSH key alongside the version,
        # node sets, and add-on operators. The pull secret stays caller-supplied because
        # it belongs to a project and can vary across callers in the tenant.
        catalog_item_id = private_grpc.create_cluster_catalog_item(
            name=unique_name("e2e-caas-catalog"),
            template=cluster_template,
            tenant=jwt_tenant,
            fields={
                "version": {"locked": {"id": caas_cluster_version["id"]}},
                "ssh_key": {"locked": {"name": protected_ssh_key_secret, "project": "system"}},
                "pull_secret_secret": {"editable": {}},
                "add_on_operators": {
                    "locked": {"items": [{"id": operator_id, "shared": True} for operator_id in operator_ids]}
                },
                "node_sets": {
                    "locked": {
                        "items": {
                            "workers": {"size": 1, "bare_metal": {"instance_type": {"id": worker_instance_type_id}}}
                        }
                    }
                },
            },
            api=PRIVATE_API,
        )
        logger.info("CaaS: ClusterCatalogItem created")
        host_dimension = host_quota_dimension("ci-worker-bm")
        baseline_usage, _ = _host_usage(private_grpc, jwt_tenant, host_dimension)
        # The limit leaves room for exactly this cluster's one-worker ask.
        limit_id = private_grpc.upsert_quota_limit(
            dimension=host_dimension, value=baseline_usage + 1, tenant=jwt_tenant
        )
        name = unique_name("e2e-cluster")
        logger.info("CaaS: creating cluster from catalog item")
        uuid = cli.create_cluster_with_catalog_item(
            catalog_item=catalog_item_id, name=name, pull_secret=pull_secret_name
        )
        logger.info("CaaS: cluster created")
        usage, limit = _host_usage(private_grpc, jwt_tenant, host_dimension)
        assert usage == baseline_usage + 1, f"the ask must count immediately: usage {usage}, want {baseline_usage + 1}"
        assert limit == baseline_usage + 1, "the tenant's override is the limit in force"

        protected_ssh_key_ref = _assert_catalog_created_cluster(
            grpc=grpc,
            private_grpc=private_grpc,
            uuid=uuid,
            catalog_item_id=catalog_item_id,
            pull_secret_name=pull_secret_name,
            ssh_key_secret=protected_ssh_key_secret,
            tenant=jwt_tenant,
        )
        cluster = assert_cluster_available(
            grpc=grpc,
            k8s=k8s_hub_client,
            metering=metering,
            uuid=uuid,
            version_name=caas_cluster_version["name"],
            networking_provisioning_enabled=networking_provisioning_enabled,
            cluster_template=cluster_template,
            expected_ssh_key=Path(ssh_public_key_path).read_text().strip(),
        )
        _assert_protected_ssh_key_inherited(
            private_grpc=private_grpc,
            ssh_key_ref=protected_ssh_key_ref,
            worker_bmi_ids=cluster.owned_bmi_ids,
            tenant=jwt_tenant,
        )
        hosts = _cluster_hosts(grpc, uuid)
        assert len(hosts) == 1, f"the cluster must own exactly its ask of hosts: {len(hosts)}"
        for host in hosts:
            assert host["metadata"]["tenant"] == jwt_tenant, "the hosts are tenant-owned"
            instance_type = host.get("spec", {}).get("instanceType", host.get("spec", {}).get("instance_type", {}))
            assert (instance_type or {}).get("name") == "ci-worker-bm", "the hosts are of the limited type"
        usage, limit = _host_usage(private_grpc, jwt_tenant, host_dimension)
        assert usage == baseline_usage + 1, (
            f"the hosts must not double the count: usage {usage}, want {baseline_usage + 1}"
        )
        assert usage == limit, "the tenant is exactly full with the cluster's hosts"

        # A second cluster of the same size is refused upfront at the full tenant.
        refused_name = unique_name("e2e-quota-cluster-refused")
        output, return_code = grpc.call_unchecked(
            service=f"{PUBLIC_API}.Clusters/Create",
            data={
                "object": {
                    "metadata": {"name": refused_name},
                    "spec": {
                        "template": {"name": cluster_template, "tenant": "shared"},
                        "version": {"name": caas_cluster_version["name"]},
                        "node_sets": {
                            "workers": {"size": 1, "bare_metal": {"instance_type": {"name": "ci-worker-bm"}}}
                        },
                        "pull_secret_secret": {"name": pull_secret_name},
                    },
                }
            },
        )
        assert return_code != 0, "a second cluster of the same size was accepted at a full tenant"
        assert "FailedPrecondition" in output, f"expected a FailedPrecondition refusal, got: {output}"
        assert "quota exceeded" in output, f"the refusal names the quota: {output}"
        assert host_dimension in output, f"the refusal names the dimension: {output}"
        assert f"tenant {jwt_tenant}" in output, f"the refusal names the tenant: {output}"
        assert not grpc.list_with_filter(
            service=f"{PUBLIC_API}.Clusters/List", filter_expr=f'this.metadata.name == "{refused_name}"'
        ), "the refused create must store no cluster"

        if os.environ.get("OSAC_FULFILLMENT_TRUST_E2E") == "true":
            assert_management_tls(k8s_hub_client, require_metering=True)
            assert_cluster_trust(k8s_hub_client, cluster.co_name)
        _assert_cluster_metering(metering=metering, uuid=uuid, cluster_template=cluster_template)
        _assert_worker_metering(metering=metering, uuid=uuid, cluster=cluster)

        _assert_cluster_add_on_operators_installed(
            client=grpc,
            hub_k8s=k8s_hub_client,
            cluster_id=uuid,
            cluster_order_name=cluster.co_name,
            expected_operator_specs=operator_specs,
            identity="CaaS catalog cluster",
            hosted_cluster_reference=(cluster.hosted_cluster_name, cluster.hosted_cluster_namespace),
        )

        # Room for the scale-up: the tenant was exactly full at the original size.
        private_grpc.upsert_quota_limit(
            dimension=host_dimension, value=baseline_usage + cluster.original_size + 1, tenant=jwt_tenant
        )
        scaled_size = cluster.original_size + 1
        cli.scale_cluster(uuid=uuid, node_set=cluster.worker_node_set, size=scaled_size)

        # Scale back before deletion.
        cli.scale_cluster(uuid=uuid, node_set=cluster.worker_node_set, size=cluster.original_size)
        capture_snapshot(request.config, request.node.nodeid)
        cli.delete_cluster(uuid=uuid)
        _assert_cluster_deleted(grpc=grpc, k8s=k8s_hub_client, metering=metering, uuid=uuid, cluster=cluster)
        poll_until(
            fn=lambda: _host_usage(private_grpc, jwt_tenant, host_dimension)[0],
            until=lambda usage: usage == baseline_usage,
            retries=30,
            delay=5,
            description=f"{cluster.co_name} host quota released",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER_ORDER,
            resource_id=cluster.co_name,
        )
    except (Exception, pytest.fail.Exception) as exc:
        capture_failure(request.config, exc, request.node.nodeid)
        raise
    finally:
        if uuid:
            with contextlib.suppress(subprocess.SubprocessError):
                cli.delete_cluster(uuid=uuid)
        if catalog_item_id:
            with contextlib.suppress(subprocess.SubprocessError):
                private_grpc.delete_cluster_catalog_item(catalog_item_id=catalog_item_id, api=PRIVATE_API)
        if limit_id:
            with contextlib.suppress(Exception):
                private_grpc.call(service=f"{PRIVATE_API}.QuotaLimits/Delete", data={"id": limit_id})
        _restore_operator_publication(private_grpc, publication_states)


def _assert_two_node_set_requests(
    *, cluster_order: dict[str, Any], cluster_node_sets: dict[str, Any], instance_types: dict[str, str]
) -> dict[str, int]:
    node_requests = cluster_order.get("spec", {}).get("nodeRequests", [])
    assert len(node_requests) == len(instance_types)
    assert all("resourceClass" not in request for request in node_requests)
    assert {request["nodeSet"]: request["bareMetal"]["instanceType"] for request in node_requests} == instance_types
    assert {
        name: node_set["bareMetal"]["instanceType"]["name"] for name, node_set in cluster_node_sets.items()
    } == instance_types
    expected_replicas = {request["nodeSet"]: int(request["numberOfNodes"]) for request in node_requests}
    assert expected_replicas == dict.fromkeys(instance_types, 1)
    assert {name: int(node_set["size"]) for name, node_set in cluster_node_sets.items()} == expected_replicas
    return expected_replicas


def _expected_worker_count(cluster_order: dict[str, Any]) -> int:
    """The number of workers the order asked for, readable before any Agent exists."""
    requests = cluster_order.get("spec", {}).get("nodeRequests") or []
    return sum(int(request.get("numberOfNodes", 0)) for request in requests)


def _assert_worker_aggregates(*, k8s: K8sClient, co_name: str, expected_workers: int) -> None:
    wait_for_worker_aggregates(k8s=k8s, co_name=co_name, expected_workers=expected_workers)


def _agent_is_installed(agent: dict[str, Any]) -> bool:
    return any(
        condition.get("type") == "Installed" and condition.get("status") == "True"
        for condition in agent.get("status", {}).get("conditions", [])
    )


def _assert_installed_agents_by_node_set(
    *, k8s: K8sClient, co_name: str, expected_replicas: dict[str, int], instance_types: dict[str, str]
) -> dict[str, list[dict[str, Any]]]:
    def _get_agents_by_node_set() -> dict[str, list[dict[str, Any]]]:
        agents: dict[str, list[dict[str, Any]]] = {}
        items = k8s.list_json(resource="agents.agent-install.openshift.io", namespace=k8s.namespace).get("items", [])
        for item in items:
            labels = item.get("metadata", {}).get("labels", {})
            if labels.get("osac.openshift.io/cluster-order") != co_name:
                continue
            node_set = labels.get("osac.openshift.io/node-set")
            if node_set in expected_replicas:
                assert labels.get("osac.openshift.io/instance_type") == instance_types[node_set]
                assert "osac.openshift.io/resource_class" not in labels
                agents.setdefault(node_set, []).append(item)
        return agents

    return poll_until(
        fn=_get_agents_by_node_set,
        until=lambda agents: (
            set(agents) == set(expected_replicas)
            and all(
                len(items) == expected_replicas[node_set] and all(_agent_is_installed(item) for item in items)
                for node_set, items in agents.items()
            )
        ),
        retries=120,
        delay=10,
        description=f"{co_name} installed Agents by NodeSet",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


def _assert_isolated_node_pools(
    *,
    k8s: K8sClient,
    co_name: str,
    hosted_cluster_ns: str,
    expected_replicas: dict[str, int],
    instance_types: dict[str, str],
) -> None:
    node_set_label = "osac.openshift.io/node-set"
    instance_type_label = "osac.openshift.io/instance_type"
    old_label = "osac.openshift.io/resource_class"

    def _get_node_pools() -> dict[str, dict[str, Any]]:
        items = k8s.list_json(resource="nodepools.hypershift.openshift.io", namespace=hosted_cluster_ns).get(
            "items", []
        )
        return {
            item.get("metadata", {}).get("labels", {}).get(node_set_label, ""): item
            for item in items
            if item.get("metadata", {}).get("labels", {}).get("osac.openshift.io/cluster-order") == co_name
            and item.get("metadata", {}).get("labels", {}).get(node_set_label) in expected_replicas
        }

    node_pools = poll_until(
        fn=_get_node_pools,
        until=lambda pools: (
            set(pools) == set(expected_replicas)
            and all(
                int(pools[node_set].get("spec", {}).get("replicas", -1)) == replicas
                for node_set, replicas in expected_replicas.items()
            )
        ),
        retries=60,
        delay=10,
        description=f"{co_name} per-NodeSet NodePool replicas",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    for node_set, node_pool in node_pools.items():
        labels = node_pool.get("metadata", {}).get("labels", {})
        assert labels.get(instance_type_label) == instance_types[node_set]
        assert old_label not in labels
        selector = node_pool.get("spec", {}).get("platform", {}).get("agent", {}).get("agentLabelSelector", {})
        assert selector.get("matchLabels", {}) == {"osac.openshift.io/cluster-order": co_name, node_set_label: node_set}


def _assert_owned_workers_for_node_sets(
    *,
    grpc: GRPCClient,
    k8s: K8sClient,
    co_name: str,
    tenant: str,
    expected_replicas: dict[str, int],
    instance_types: set[str],
    cluster: dict[str, Any],
) -> set[str]:
    candidate_bmis = poll_until(
        fn=lambda: _list_owned_worker_bmis(grpc=grpc, co_name=co_name, tenant=tenant),
        until=lambda workers: len(workers) == sum(expected_replicas.values()),
        retries=WORKER_HOST_RETRIES,
        delay=5,
        description=f"{co_name} tenant-visible child BareMetalInstances",
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    ssh_key_id = cluster.get("spec", {}).get("sshKey", {}).get("id", "")
    return _assert_worker_bmi_resources(
        k8s=k8s,
        co_name=co_name,
        tenant=tenant,
        candidate_bmis=candidate_bmis,
        instance_types=instance_types,
        ssh_key_id=ssh_key_id,
    )


def assert_cluster_with_two_node_sets_available(
    *,
    grpc: GRPCClient,
    k8s: K8sClient,
    metering: MeteringCollector,
    uuid: str,
    instance_types: dict[str, str],
    cluster_template: str,
) -> _ClusterResources:
    """Verify two ready worker sets remain isolated and record their owned resources."""
    co_name = wait_for_cluster_order_cr(k8s=k8s, uuid=uuid)
    assert uuid in grpc.list_cluster_ids()
    wait_for_cluster_progressing(k8s=k8s, name=co_name)

    cluster_order = k8s.get_json(resource="clusterorder", name=co_name)
    cluster = grpc.get_cluster(cluster_id=uuid)["object"]
    expected_replicas = _assert_two_node_set_requests(
        cluster_order=cluster_order, cluster_node_sets=cluster["spec"]["nodeSets"], instance_types=instance_types
    )
    hosted_cluster_name, hosted_cluster_namespace = wait_for_hosted_cluster_reference(k8s=k8s, co_name=co_name)
    _assert_worker_agents_and_installation(
        k8s=k8s, co_name=co_name, namespace=k8s.namespace, expected=sum(expected_replicas.values())
    )
    _assert_worker_aggregates(k8s=k8s, co_name=co_name, expected_workers=sum(expected_replicas.values()))
    _assert_installed_agents_by_node_set(
        k8s=k8s, co_name=co_name, expected_replicas=expected_replicas, instance_types=instance_types
    )
    _assert_isolated_node_pools(
        k8s=k8s,
        co_name=co_name,
        hosted_cluster_ns=hosted_cluster_namespace,
        expected_replicas=expected_replicas,
        instance_types=instance_types,
    )
    # Both node sets' workers must be bound through CAP-Agent and healthy in the
    # guest cluster, not just counted as ready Nodes by their NodePools.
    wait_for_guest_cluster_health(k8s=k8s, co_name=co_name, expected_workers=sum(expected_replicas.values()))

    # The cluster was created without a project, so its heartbeats must carry
    # no project dimension: the engine emits only the facts a resource carries.
    metering.expect_no_project()
    # The control-plane meter has once: [READY] semantics: a cluster bills its
    # installation time only when it reaches READY, and the worker and agent
    # readiness checks above can all pass while the ClusterOrder is still
    # Progressing (the operator's Ready gate additionally needs ClusterVersion
    # success and all NodePools ready), so wait for the phase the billing gate
    # actually keys on before expecting the heartbeat.
    wait_for_cluster_ready(k8s=k8s, name=co_name)
    assert_acm_registration(
        k8s=k8s,
        hosted_cluster_name=hosted_cluster_name,
        hosted_cluster_ns=hosted_cluster_namespace,
        cluster_template=cluster_template,
    )
    metering.expect(HEARTBEAT_TYPE, resource_id=uuid, timeout=300, resource_kind=WaitResourceKind.CLUSTER_ORDER)
    metering.verify()

    cluster_tenant = cluster["metadata"]["tenant"]
    assert cluster_order["metadata"]["annotations"]["osac.openshift.io/tenant"] == cluster_tenant
    assert cluster_order["metadata"]["namespace"] == k8s.namespace
    owned_bmi_ids = _assert_owned_workers_for_node_sets(
        grpc=grpc,
        k8s=k8s,
        co_name=co_name,
        tenant=cluster_tenant,
        expected_replicas=expected_replicas,
        instance_types=set(instance_types.values()),
        cluster=cluster,
    )
    infra_env_name = _wait_for_cluster_infra_env_name(k8s=k8s, co_name=co_name)
    return _ClusterResources(
        co_name=co_name,
        owned_bmi_ids=owned_bmi_ids,
        infra_env_name=infra_env_name,
        hosted_cluster_name=hosted_cluster_name,
        hosted_cluster_namespace=hosted_cluster_namespace,
    )
