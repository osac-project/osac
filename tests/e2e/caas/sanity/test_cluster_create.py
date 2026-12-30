from __future__ import annotations

import base64
import contextlib
import ipaddress
import itertools
import json
import logging
import os
import socket
import subprocess
import tempfile
import threading
import time
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from decimal import Decimal
from pathlib import Path
from typing import Any
from urllib.parse import urlparse

import pytest
import yaml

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
    assert_no_network_attachment,
    assert_no_network_jobs,
    cluster_order_agents,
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

pytestmark = pytest.mark.sanity

_WORKER_METRICS = ("osac_caas_worker_desired", "osac_caas_worker_ready", "osac_caas_worker_provisioning_failures_total")
_WORKER_LEVEL_METRICS = _WORKER_METRICS[:2]
_WORKER_FAILURE_METRIC = _WORKER_METRICS[2]
_WORKER_METRIC_LABELS = {"tenant", "worker_type", "instance_type"}
logger = logging.getLogger(__name__)

_AGENT_INFRAENV_LABEL = "infraenvs.agent-install.openshift.io"
_AGENT_CLUSTER_ORDER_LABEL = "osac.openshift.io/cluster-order"
_AGENT_WORKER_NAME_LABEL = "osac.openshift.io/worker-name"
_AGENT_NODE_SET_LABEL = "osac.openshift.io/node-set"
_AGENT_INSTANCE_TYPE_LABEL = "osac.openshift.io/instance_type"
_AGENT_BAREMETAL_LABEL = "agentBareMetal"
_BINDING_LABELS = frozenset(
    {
        _AGENT_CLUSTER_ORDER_LABEL,
        _AGENT_WORKER_NAME_LABEL,
        _AGENT_NODE_SET_LABEL,
        _AGENT_INSTANCE_TYPE_LABEL,
        _AGENT_BAREMETAL_LABEL,
    }
)
_AUTO_CREATED_LABEL = "osac.openshift.io/auto-created"
_AUTO_CREATED_FOR_LABEL = "osac.openshift.io/auto-created-for"
_AUTO_CREATED_KIND_LABEL = "osac.openshift.io/auto-created-kind"
_AUTO_CREATED_ENDPOINT_LABEL = "osac.openshift.io/auto-created-endpoint"
_PUBLISH_API_DNS_TASK = "publish_public_dns_api"
_PUBLISH_INGRESS_DNS_TASK = "publish_public_dns_ingress"
_NETWORK_JOB_MANAGER_NONE = "none"
_NETWORK_JOB_STATE_SUCCEEDED = "Succeeded"
_KUBELET_CLIENT_SIGNER = "kubernetes.io/kube-apiserver-client-kubelet"
_KUBELET_SERVING_SIGNER = "kubernetes.io/kubelet-serving"
# The guest node's Ready time comes from the kubelet clock while the
# ExternalIPAttachment and ClusterOrder condition timestamps come from the
# management API server. Tolerate a small NTP skew between them.
_CROSS_CLOCK_SKEW = timedelta(seconds=5)


def _metric_samples(metrics: str, metric_name: str) -> list[str]:
    return [line for line in metrics.splitlines() if line.startswith(f"{metric_name}{{")]


def _assert_worker_metrics(metrics: str) -> None:
    for metric_name in _WORKER_LEVEL_METRICS:
        assert f"# TYPE {metric_name} " in metrics, f"Missing {metric_name} metric family"
        samples = _metric_samples(metrics, metric_name)
        assert samples, f"Missing {metric_name} samples"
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
    automatic_endpoints: bool = False


@dataclass(frozen=True)
class _WorkerLease:
    """The accepted BMI network lease an Agent must prove before binding."""

    bmi_id: str
    interface: str
    mac_address: str
    ip_address: str


@dataclass(frozen=True)
class _AgentInterface:
    mac_address: str
    ipv4_addresses: tuple[str, ...]


@dataclass(frozen=True)
class _AgentObservation:
    sequence: int
    event_type: str
    uid: str
    name: str
    approved: bool
    labels: dict[str, str]
    cluster_deployment_name: str
    cluster_deployment_namespace: str
    interfaces: tuple[_AgentInterface, ...]


def _json_stream_objects(text: str) -> Iterator[dict[str, Any]]:
    """Decode a kubectl watch stream, ignoring a trailing partial object."""
    decoder = json.JSONDecoder()
    index = 0
    while True:
        while index < len(text) and text[index].isspace():
            index += 1
        if index >= len(text):
            return
        try:
            event, end = decoder.raw_decode(text, index)
        except json.JSONDecodeError:
            # The writer may be in the middle of the next event.
            return
        index = end
        if isinstance(event, dict):
            yield event


class _WatchProcess:
    """Run a kubectl watch into a temp file so its JSON stream can be replayed."""

    def __init__(self, *, args: list[str], prefix: str, description: str) -> None:
        self._description = description
        self._directory = tempfile.TemporaryDirectory(prefix=prefix)
        self._stdout_path = Path(self._directory.name) / "events.json"
        self._stderr_path = Path(self._directory.name) / "watch.err"
        self._stdout = self._stdout_path.open("w")
        self._stderr = self._stderr_path.open("w")
        self._process = subprocess.Popen(args, stdout=self._stdout, stderr=self._stderr)

    def wait_until_established(self, *, timeout: float = 30.0) -> None:
        """Wait until the API server has delivered the watch's initial object."""
        deadline = time.monotonic() + timeout
        while True:
            if any(
                isinstance(event.get("object"), dict) for event in _json_stream_objects(self._stdout_path.read_text())
            ):
                return
            if self._process.poll() is not None:
                detail = self._stderr_path.read_text().strip()
                raise RuntimeError(f"{self._description} watch exited before establishment: {detail}")
            if time.monotonic() >= deadline:
                raise RuntimeError(f"{self._description} watch produced no initial object within {timeout:.0f}s")
            time.sleep(0.1)

    def wait_until(self, predicate: Callable[[], bool], *, description: str, timeout: float = 30.0) -> None:
        """Wait for recorded evidence, failing if the watch exits or stops making progress."""
        deadline = time.monotonic() + timeout
        while True:
            if predicate():
                return
            if self._process.poll() is not None:
                detail = self._stderr_path.read_text().strip()
                raise AssertionError(f"{description} watch exited before evidence was collected: {detail}")
            if time.monotonic() >= deadline:
                raise AssertionError(f"{description} watch did not record the required evidence within {timeout:.0f}s")
            time.sleep(0.1)

    def events(self) -> Iterator[dict[str, Any]]:
        if self._process.poll() is not None:
            logger.warning("the %s watch exited before evidence was collected", self._description)
        yield from _json_stream_objects(self._stdout_path.read_text())

    def poll(self) -> int | None:
        return self._process.poll()

    def close(self) -> None:
        if self._process.poll() is None:
            self._process.terminate()
            try:
                self._process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self._process.kill()
                self._process.wait(timeout=5)
        self._stdout.close()
        self._stderr.close()
        self._directory.cleanup()


class _AgentWatch(_WatchProcess):
    """Record Agent states so the pre-approval binding evidence survives."""

    def __init__(self, *, k8s: K8sClient, namespace: str) -> None:
        super().__init__(
            args=[
                *k8s.base_args(),
                "get",
                "agents.agent-install.openshift.io",
                "-n",
                namespace,
                "--watch",
                "--output-watch-events",
                "-o",
                "json",
            ],
            prefix="osac-agent-watch-",
            description="Agent",
        )

    def observations(self, *, co_name: str) -> list[_AgentObservation]:
        observations: list[_AgentObservation] = []
        for event in self.events():
            observed = self._observation(event, co_name=co_name, sequence=len(observations))
            if observed is not None:
                observations.append(observed)
        return observations

    @staticmethod
    def _observation(event: dict[str, Any], *, co_name: str, sequence: int) -> _AgentObservation | None:
        obj = event.get("object")
        if not isinstance(obj, dict):
            return None
        metadata = obj.get("metadata") or {}
        labels = {str(key): str(value) for key, value in (metadata.get("labels") or {}).items()}
        if labels.get(_AGENT_INFRAENV_LABEL) != f"{co_name}-infraenv":
            return None
        spec = obj.get("spec") or {}
        deployment = spec.get("clusterDeploymentName") or {}
        status = obj.get("status") or {}
        interfaces = tuple(
            _AgentInterface(
                mac_address=str(interface.get("macAddress") or ""),
                ipv4_addresses=tuple(str(address) for address in interface.get("ipV4Addresses") or []),
            )
            for interface in (status.get("inventory") or {}).get("interfaces") or []
            if isinstance(interface, dict)
        )
        return _AgentObservation(
            sequence=sequence,
            event_type=str(event.get("type") or ""),
            uid=str(metadata.get("uid") or ""),
            name=str(metadata.get("name") or ""),
            approved=spec.get("approved") is True,
            labels=labels,
            cluster_deployment_name=str(deployment.get("name") or ""),
            cluster_deployment_namespace=str(deployment.get("namespace") or ""),
            interfaces=interfaces,
        )


class _NodeWatch(_WatchProcess):
    """Record guest node Ready transitions so the first one survives later flaps."""

    def __init__(self, *, k8s: K8sClient) -> None:
        super().__init__(
            args=[*k8s.base_args(), "get", "nodes", "--watch", "--output-watch-events", "-o", "json"],
            prefix="osac-node-watch-",
            description="node",
        )

    def first_ready_times(self) -> dict[str, datetime]:
        return _first_ready_times(self.events())


def _first_ready_times(events: Iterable[dict[str, Any]]) -> dict[str, datetime]:
    """Earliest observed Ready transition per node, across later readiness flaps."""
    first_ready: dict[str, datetime] = {}
    for event in events:
        node = event.get("object")
        if not isinstance(node, dict):
            continue
        name = str((node.get("metadata") or {}).get("name") or "")
        if not name:
            continue
        ready = next(
            (
                condition
                for condition in (node.get("status") or {}).get("conditions") or []
                if condition.get("type") == "Ready"
            ),
            {},
        )
        if ready.get("status") != "True" or not ready.get("lastTransitionTime"):
            continue
        ready_at = datetime.fromisoformat(str(ready["lastTransitionTime"]).replace("Z", "+00:00"))
        if name not in first_ready or ready_at < first_ready[name]:
            first_ready[name] = ready_at
    return first_ready


def _node_creation_times(events: Iterable[dict[str, Any]]) -> dict[str, datetime]:
    """Node creation timestamps, used to detect history predating a watch."""
    created: dict[str, datetime] = {}
    for event in events:
        node = event.get("object")
        if not isinstance(node, dict):
            continue
        metadata = node.get("metadata") or {}
        name = str(metadata.get("name") or "")
        if not name or not metadata.get("creationTimestamp"):
            continue
        created[name] = datetime.fromisoformat(str(metadata["creationTimestamp"]).replace("Z", "+00:00"))
    return created


class _GuestNodeWatch:
    """Record guest node Ready transitions from before a worker can join.

    The watch starts before the HostedCluster reference and kubeconfig exist,
    so it waits for them and retries a watch that exits before guest access is
    usable. Once the watch has observed an object, losing it means the Ready
    history is incomplete and the caller must fail rather than guess. A node
    that already existed when a watch session started may have flapped before
    the first observed event, so that history is incomplete as well.
    """

    def __init__(self, *, k8s: K8sClient, co_name: str) -> None:
        self._k8s = k8s
        self._co_name = co_name
        self._stop = threading.Event()
        self._lock = threading.Lock()
        self._first_ready: dict[str, datetime] = {}
        self._established = False
        self._lost_history = False
        self._incomplete_history = False
        self._thread = threading.Thread(target=self._run, name=f"{co_name}-node-watch", daemon=True)
        self._thread.start()

    def _run(self) -> None:
        while not self._stop.is_set():
            try:
                hosted_cluster_name, hosted_cluster_ns = wait_for_hosted_cluster_reference(
                    k8s=self._k8s, co_name=self._co_name
                )
                kubeconfig = wait_for_hosted_cluster_kubeconfig(
                    k8s=self._k8s, hosted_cluster_namespace=hosted_cluster_ns, hosted_cluster_name=hosted_cluster_name
                )
            except Exception:
                if self._stop.wait(5):
                    return
                continue
            if self._stop.is_set():
                return
            with tempfile.NamedTemporaryFile(prefix="osac-node-watch-", suffix=".kubeconfig") as kubeconfig_file:
                kubeconfig_file.write(kubeconfig)
                kubeconfig_file.flush()
                client = K8sClient(namespace=hosted_cluster_ns, kubeconfig=kubeconfig_file.name, as_system_admin=False)
                session_started_at = datetime.now(UTC)
                watch = _NodeWatch(k8s=client)
                try:
                    self._consume(watch, session_started_at=session_started_at)
                finally:
                    watch.close()
            if self._stop.is_set():
                return
            with self._lock:
                if self._established:
                    self._lost_history = True
                    return
            if self._stop.wait(1):
                return

    def _consume(self, watch: _NodeWatch, *, session_started_at: datetime) -> None:
        while not self._stop.is_set():
            self._merge(watch.events(), session_started_at=session_started_at)
            if watch.poll() is not None:
                return
            if self._stop.wait(1):
                return

    def _merge(self, events: Iterable[dict[str, Any]], *, session_started_at: datetime) -> None:
        events = list(events)
        observed = _first_ready_times(events)
        created = _node_creation_times(events)
        with self._lock:
            if events:
                self._established = True
            # Kubernetes timestamps have second resolution. A node created in
            # an earlier second than the watch session definitely predates it.
            session_floor = session_started_at.replace(microsecond=0)
            if any(created_at < session_floor for created_at in created.values()):
                self._incomplete_history = True
            for name, ready_at in observed.items():
                if name not in self._first_ready or ready_at < self._first_ready[name]:
                    self._first_ready[name] = ready_at

    def first_ready_times(self) -> dict[str, datetime]:
        with self._lock:
            if self._lost_history:
                raise AssertionError(f"ClusterOrder {self._co_name} node watch lost Ready history")
            if self._incomplete_history:
                raise AssertionError(
                    f"ClusterOrder {self._co_name} node watch started after a worker node existed; "
                    "first Ready history is incomplete"
                )
            return dict(self._first_ready)

    def close(self) -> None:
        self._stop.set()
        self._thread.join(timeout=10)


def _teardown_order(events: Iterable[dict[str, Any]]) -> tuple[int | None, int | None]:
    """Indexes of the teardown gate opening and the first worker teardown mark."""
    gate_index: int | None = None
    teardown_index: int | None = None
    for index, event in enumerate(events):
        obj = event.get("object")
        if not isinstance(obj, dict):
            continue
        status = obj.get("status") or {}
        if gate_index is None and any(
            condition.get("type") == "ClusterTeardownReady" and condition.get("status") == "True"
            for condition in status.get("conditions") or []
        ):
            gate_index = index
        if teardown_index is None and any(
            worker.get("phase") in ("Unbinding", "Deleting") for worker in status.get("workers") or []
        ):
            teardown_index = index
    return gate_index, teardown_index


def _cluster_order_publication_order(events: Iterable[dict[str, Any]]) -> tuple[int | None, int | None, int | None]:
    """Indexes of bootstrap DNS publication, ingress activation, and EndpointsReady."""
    dns_index: int | None = None
    activation_index: int | None = None
    endpoints_index: int | None = None
    for index, event in enumerate(events):
        obj = event.get("object")
        if not isinstance(obj, dict):
            continue
        status = obj.get("status") or {}
        # Bootstrap and final ingress publication share one task entry. The
        # first success is the bootstrap publication; final publication needs
        # a Ready guest worker and happens later.
        if dns_index is None and any(
            job.get("task") == _PUBLISH_INGRESS_DNS_TASK
            and job.get("manager") == _NETWORK_JOB_MANAGER_NONE
            and job.get("state") == _NETWORK_JOB_STATE_SUCCEEDED
            for job in status.get("jobs") or []
        ):
            dns_index = index
        if activation_index is None and (status.get("ingressEndpoint") or status.get("consoleURL")):
            activation_index = index
        if endpoints_index is None and any(
            condition.get("type") == "EndpointsReady" and condition.get("status") == "True"
            for condition in status.get("conditions") or []
        ):
            endpoints_index = index
    return dns_index, activation_index, endpoints_index


def _assert_ingress_activation_follows_worker_ready(
    *, co_name: str, events: Iterable[dict[str, Any]], worker_ready_at: datetime
) -> None:
    """Order ingress activation against the first worker Ready transition.

    The status update's managedFields time is the API server's authoritative
    timestamp for the update that first exposed ingressEndpoint/consoleURL.
    """
    activation_event = next(
        (
            event
            for event in events
            if (status := (event.get("object") or {}).get("status") or {})
            and (status.get("ingressEndpoint") or status.get("consoleURL"))
        ),
        None,
    )
    assert activation_event is not None, f"ClusterOrder {co_name} guest ingress activation was not observed"
    status_entries = [
        entry
        for entry in (activation_event.get("object") or {}).get("metadata", {}).get("managedFields", [])
        if entry.get("subresource") == "status" and entry.get("time")
    ]
    activation_entries = [
        entry
        for entry in status_entries
        if any(field in json.dumps(entry.get("fieldsV1") or {}) for field in ("f:ingressEndpoint", "f:consoleURL"))
    ]
    timed_entries = activation_entries or status_entries
    assert timed_entries, f"ClusterOrder {co_name} activation has no authoritative status managedFields timestamp"
    activation_at = max(datetime.fromisoformat(str(entry["time"]).replace("Z", "+00:00")) for entry in timed_entries)
    assert activation_at >= worker_ready_at - _CROSS_CLOCK_SKEW, (
        f"ClusterOrder {co_name} guest ingress activation was recorded at {activation_at.isoformat()} "
        f"before the first worker was Ready at {worker_ready_at.isoformat()}"
    )


class _ClusterOrderWatch(_WatchProcess):
    """Record ClusterOrder status transitions from before endpoint activation."""

    def __init__(self, *, k8s: K8sClient, co_name: str) -> None:
        super().__init__(
            args=[
                *k8s.base_args(),
                "get",
                "clusterorder",
                co_name,
                "-n",
                k8s.namespace,
                "--watch",
                "--output-watch-events",
                "--show-managed-fields",
                "-o",
                "json",
            ],
            prefix="osac-cluster-order-watch-",
            description="ClusterOrder",
        )
        try:
            self.wait_until_established()
        except Exception:
            self.close()
            raise

    def publication_order(self) -> tuple[int | None, int | None, int | None]:
        return _cluster_order_publication_order(self.events())

    def ordering(self) -> tuple[int | None, int | None]:
        return _teardown_order(self.events())


class _ClusterOrderTeardownWatch(_ClusterOrderWatch):
    """Record the ClusterOrder status transitions that order worker teardown."""


def _assert_worker_agents_and_installation(
    *,
    k8s: K8sClient,
    co_name: str,
    namespace: str,
    expected: int,
    on_registered: Callable[[list[dict[str, Any]]], None] | None = None,
) -> None:
    """Report registration and installation as separate, named bring-up phases."""
    agents = wait_for_worker_agents(k8s=k8s, co_name=co_name, namespace=namespace, expected_agents=expected)
    if on_registered is not None:
        on_registered(agents)
    wait_for_worker_installation(k8s=k8s, co_name=co_name, namespace=namespace, expected_agents=expected)


def _assert_operator_worker_metrics(*, k8s: K8sClient, co_name: str) -> None:
    try:
        worker_metrics = poll_until(
            fn=k8s.get_operator_metrics,
            until=lambda output: all(_metric_samples(output, metric_name) for metric_name in _WORKER_LEVEL_METRICS),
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
    assert hosted_cluster_image == co_release_image, "HostedCluster image does not match the ClusterOrder releaseImage"
    return hosted_cluster_name, hosted_cluster_ns


def _assert_worker_node_request(
    *, node_sets: dict[str, Any], cluster_order_spec: dict[str, Any], expected_instance_type: str
) -> tuple[str, int, str]:
    assert node_sets, "Cluster spec should have at least one node set for the scaling test"
    worker_node_set = next(iter(node_sets))
    original_size = int(node_sets[worker_node_set].get("size", 1))
    node_requests = cluster_order_spec.get("nodeRequests", [])
    assert len(node_requests) == 1, "Expected one node request for the CaaS sanity scenario"
    assert all("resourceClass" not in request for request in node_requests)
    worker_instance_type = node_requests[0]["bareMetal"]["instanceType"]
    assert (
        worker_instance_type
        == node_sets[worker_node_set]["bareMetal"]["instanceType"]["name"]
        == expected_instance_type
    )
    assert int(node_requests[0]["numberOfNodes"]) == original_size
    return worker_node_set, original_size, worker_instance_type


def _guest_worker_nodes(k8s: K8sClient, expected_workers: int) -> list[str]:
    nodes = [
        str(item.get("metadata", {}).get("name") or "") for item in k8s.list_json(resource="nodes").get("items", [])
    ]
    nodes = [name for name in nodes if name]
    assert len(nodes) == expected_workers, f"guest cluster has {len(nodes)} nodes, expected {expected_workers}"
    return nodes


def _assert_guest_api_path(
    *, k8s: K8sClient, co_name: str, kubeconfig: dict[str, Any], api_url: str, expected_workers: int
) -> None:
    api_host = urlparse(api_url).hostname
    assert api_host, f"ClusterOrder {co_name} apiURL has no hostname"
    clusters = kubeconfig.get("clusters") or []
    assert clusters, f"ClusterOrder {co_name} workload kubeconfig has no cluster entry"
    cluster = clusters[0].get("cluster") or {}
    server = str(cluster.get("server") or "")
    assert urlparse(server).hostname == api_host, (
        f"ClusterOrder {co_name} workload kubeconfig does not use the expected API hostname"
    )
    assert cluster.get("insecure-skip-tls-verify") is not True, (
        f"ClusterOrder {co_name} workload kubeconfig disables TLS verification"
    )
    assert cluster.get("certificate-authority-data") or cluster.get("certificate-authority"), (
        f"ClusterOrder {co_name} workload kubeconfig has no CA bundle"
    )

    poll_until(
        fn=lambda: run(*k8s.base_args(), "get", "--raw", "/healthz"),
        until=lambda body: body.strip() == "ok",
        retries=30,
        delay=5,
        description=f"{co_name} guest API TLS health",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER,
        resource_id=co_name,
    )
    for node in _guest_worker_nodes(k8s, expected_workers):
        poll_until(
            fn=lambda node=node: run(*k8s.base_args(), "get", "--raw", f"/api/v1/nodes/{node}/proxy/healthz"),
            until=lambda body: body.strip() == "ok",
            retries=30,
            delay=5,
            description=f"{co_name} guest API proxy health",
            retry_on_error=True,
            resource_kind=WaitResourceKind.CLUSTER,
            resource_id=co_name,
        )


def _csr_subject_common_name(request: bytes) -> str:
    """The CSR subject CN, parsed from the PEM request the API stores."""
    try:
        result = subprocess.run(
            ["openssl", "req", "-noout", "-subject", "-nameopt", "RFC2253"],
            input=request,
            capture_output=True,
            check=True,
            timeout=30,
        )
    except (OSError, subprocess.SubprocessError):
        return ""
    subject = result.stdout.decode(errors="replace").strip()
    prefix = "subject="
    if not subject.startswith(prefix):
        return ""
    for rdn in subject[len(prefix) :].split(","):
        key, separator, value = rdn.partition("=")
        if separator and key.strip() == "CN":
            return value.strip()
    return ""


def _csr_approved_for_node(csr: dict[str, Any], *, node: str, signer: str) -> bool:
    spec = csr.get("spec", {})
    if spec.get("signerName") != signer:
        return False
    try:
        request = base64.b64decode(spec.get("request", ""), validate=True)
    except (TypeError, ValueError):
        return False
    if _csr_subject_common_name(request) != f"system:node:{node}":
        return False
    status = csr.get("status", {})
    if not status.get("certificate"):
        return False
    return any(
        condition.get("type") == "Approved" and condition.get("status") == "True"
        for condition in status.get("conditions", [])
    )


def _assert_worker_csrs(*, k8s: K8sClient, co_name: str, expected_workers: int) -> None:
    nodes = _guest_worker_nodes(k8s, expected_workers)

    def _complete() -> bool:
        csrs = k8s.list_json(resource="certificatesigningrequests.certificates.k8s.io").get("items", [])
        return all(
            any(_csr_approved_for_node(csr, node=node, signer=signer) for csr in csrs)
            for node in nodes
            for signer in (_KUBELET_CLIENT_SIGNER, _KUBELET_SERVING_SIGNER)
        )

    poll_until(
        fn=_complete,
        until=lambda complete: complete is True,
        retries=60,
        delay=10,
        description="worker kubelet client and serving CSR approval",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER,
        resource_id=co_name,
    )


_PER_WORKER_PAYLOAD_PODS = {
    "openshift-dns": "dns-default-",
    "openshift-multus": "multus-",
    "openshift-ovn-kubernetes": "ovnkube-node-",
    "kube-system": "konnectivity-agent-",
}
_INGRESS_PAYLOAD_NAMESPACE = "openshift-ingress"
_INGRESS_PAYLOAD_PREFIX = "router-default-"


def _matching_running_pod(pods: list[dict[str, Any]], *, namespace: str, prefix: str) -> dict[str, Any] | None:
    return next(
        (
            pod
            for pod in pods
            if pod.get("metadata", {}).get("namespace") == namespace
            and str(pod.get("metadata", {}).get("name", "")).startswith(prefix)
        ),
        None,
    )


def _assert_worker_payload_images(*, k8s: K8sClient, co_name: str, expected_workers: int) -> None:
    nodes = _guest_worker_nodes(k8s, expected_workers)

    def _pulled() -> bool:
        pods = k8s.list_json_all_namespaces(resource="pods").get("items", [])
        worker_pods = [
            pod
            for pod in pods
            if pod.get("spec", {}).get("nodeName") in nodes and (pod.get("status") or {}).get("phase") == "Running"
        ]
        required: list[dict[str, Any]] = []
        for node in nodes:
            node_pods = [pod for pod in worker_pods if pod.get("spec", {}).get("nodeName") == node]
            for namespace, prefix in _PER_WORKER_PAYLOAD_PODS.items():
                pod = _matching_running_pod(node_pods, namespace=namespace, prefix=prefix)
                if pod is None:
                    return False
                required.append(pod)
        ingress = _matching_running_pod(
            worker_pods, namespace=_INGRESS_PAYLOAD_NAMESPACE, prefix=_INGRESS_PAYLOAD_PREFIX
        )
        if ingress is None:
            return False
        required.append(ingress)
        return all(_pod_containers_pulled(pod) for pod in required)

    poll_until(
        fn=_pulled,
        until=lambda pulled: pulled is True,
        retries=60,
        delay=10,
        description="worker payload image pulls",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER,
        resource_id=co_name,
    )


def _assert_guest_workers_ready(
    *,
    k8s: K8sClient,
    co_name: str,
    hosted_cluster_name: str,
    hosted_cluster_ns: str,
    worker_node_set: str,
    worker_instance_type: str,
    expected_workers: int,
    api_url: str = "",
    verify_worker_join: bool = False,
    node_watch: _GuestNodeWatch | None = None,
) -> datetime | None:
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
        if verify_worker_join:
            kubeconfig = yaml.safe_load(workload_kubeconfig)
            _assert_guest_api_path(
                k8s=workload_k8s_client,
                co_name=co_name,
                kubeconfig=kubeconfig,
                api_url=api_url,
                expected_workers=expected_workers,
            )
            _assert_worker_csrs(k8s=workload_k8s_client, co_name=co_name, expected_workers=expected_workers)
            _assert_worker_payload_images(k8s=workload_k8s_client, co_name=co_name, expected_workers=expected_workers)
            first_worker_ready = _first_guest_worker_ready(
                k8s=workload_k8s_client, co_name=co_name, expected_workers=expected_workers, node_watch=node_watch
            )
        else:
            first_worker_ready = None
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
    return first_worker_ready


def _first_guest_worker_ready(
    *, k8s: K8sClient, co_name: str, expected_workers: int, node_watch: _GuestNodeWatch | None = None
) -> datetime:
    def _ready_at() -> datetime | None:
        if node_watch is not None:
            first_ready = node_watch.first_ready_times()
            if len(first_ready) < expected_workers:
                return None
            return min(first_ready.values())
        nodes = k8s.list_json(resource="nodes").get("items", [])
        if len(nodes) != expected_workers:
            return None
        ready_times: list[datetime] = []
        for node in nodes:
            ready = next(
                (
                    condition
                    for condition in node.get("status", {}).get("conditions", [])
                    if condition.get("type") == "Ready"
                ),
                {},
            )
            if ready.get("status") != "True" or not ready.get("lastTransitionTime"):
                return None
            ready_times.append(datetime.fromisoformat(str(ready["lastTransitionTime"]).replace("Z", "+00:00")))
        return min(ready_times) if ready_times else None

    return poll_until(
        fn=_ready_at,
        until=lambda ready_at: ready_at is not None,
        retries=30,
        delay=5,
        description=f"{co_name} first guest worker Ready time",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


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
    *,
    grpc: GRPCClient,
    k8s: K8sClient,
    uuid: str,
    co_name: str,
    agent_watch: _AgentWatch | None = None,
    hosted_cluster_name: str = "",
    hosted_cluster_ns: str = "",
    base_domain: str = "",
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
        retries=60,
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
    expected_workers = _expected_worker_count(co)
    leases: dict[str, _WorkerLease] = {}
    if agent_watch is not None:
        leases = _wait_for_worker_network_leases(k8s=k8s, co_name=co_name, candidate_bmis=candidate_bmis)

    def _on_registered(_agents: list[dict[str, Any]]) -> None:
        if agent_watch is not None:
            _assert_bootstrap_ingress_publication(
                k8s=k8s, uuid=uuid, co_name=co_name, hosted_cluster_name=hosted_cluster_name, base_domain=base_domain
            )

    _assert_worker_agents_and_installation(
        k8s=k8s, co_name=co_name, namespace=namespace, expected=expected_workers, on_registered=_on_registered
    )
    if agent_watch is not None:
        _assert_agent_lease_precedes_binding(k8s=k8s, agent_watch=agent_watch, co_name=co_name, leases=leases)
        _assert_agents_bound(
            k8s=k8s,
            co_name=co_name,
            hosted_cluster_name=hosted_cluster_name,
            hosted_cluster_ns=hosted_cluster_ns,
            expected=expected_workers,
        )
    _assert_worker_aggregates(k8s=k8s, co_name=co_name, expected_workers=expected_workers)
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
        assert endpoints.get("status") == "True", f"ClusterOrder {co_name} EndpointsReady must be True"
        assert endpoints.get("reason") == "ProvisioningDisabled", (
            f"ClusterOrder {co_name} EndpointsReady reason {endpoints.get('reason')!r}, expected 'ProvisioningDisabled'"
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
    metering: MeteringCollector | None,
    uuid: str,
    version_name: str,
    networking_provisioning_enabled: bool,
    cluster_template: str,
    expected_worker_instance_type: str = "ci-worker-bm",
    expected_ssh_key: str = "",
) -> _AvailableCluster:
    """Verify provisioning, version propagation, guest readiness, and worker ownership."""
    logger.info("CaaS: waiting for ClusterOrder")
    co_name = wait_for_cluster_order_cr(k8s=k8s, uuid=uuid)
    assert uuid in grpc.list_cluster_ids()
    supports_automatic_endpoints = (
        k8s.get_cluster_order_spec(name=co_name).get("supportsAutomaticCaaSEndpoints") is True
    )
    automatic_endpoints = networking_provisioning_enabled and supports_automatic_endpoints
    agent_watch = None
    order_watch = None
    node_watch = None
    try:
        if automatic_endpoints:
            agent_watch = _AgentWatch(k8s=k8s, namespace=k8s.namespace)
            order_watch = _ClusterOrderWatch(k8s=k8s, co_name=co_name)
            # Start before worker provisioning so the first guest Ready
            # transition is recorded even if the worker later flaps.
            node_watch = _GuestNodeWatch(k8s=k8s, co_name=co_name)
        hosted_cluster_name = ""
        hosted_cluster_ns = ""
        base_domain = ""
        if automatic_endpoints:
            hosted_cluster_name, hosted_cluster_ns, base_domain = _assert_management_publication_and_api_dns(
                k8s=k8s, uuid=uuid, co_name=co_name
            )
            _assert_management_image_pulls(
                k8s=k8s, co_name=co_name, hosted_cluster_name=hosted_cluster_name, hosted_cluster_ns=hosted_cluster_ns
            )
        cluster_tenant, candidate_bmis = _assert_worker_provisioning(
            grpc=grpc,
            k8s=k8s,
            uuid=uuid,
            co_name=co_name,
            agent_watch=agent_watch,
            hosted_cluster_name=hosted_cluster_name,
            hosted_cluster_ns=hosted_cluster_ns,
            base_domain=base_domain,
        )

        wait_for_cluster_order_condition(k8s=k8s, name=co_name, condition_type="ClusterAvailable")

        # The cluster was created without a project, so its heartbeats must carry
        # no project dimension: the engine emits only the facts a resource carries.
        if metering is not None:
            metering.expect_no_project()
        # The control-plane meter has once: [READY] semantics: a cluster bills its
        # installation time only when it reaches READY, and ClusterAvailable=True
        # does not imply phase Ready (the operator's Ready gate additionally needs
        # ClusterVersion success and all NodePools ready), so wait for the phase
        # the billing gate actually keys on before expecting the heartbeat.
        wait_for_cluster_ready(k8s=k8s, name=co_name)
        if not networking_provisioning_enabled:
            _assert_disabled_networking_cluster(
                k8s=k8s, co_name=co_name, automatic_endpoints=supports_automatic_endpoints
            )
        if metering is not None:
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
            node_sets=node_sets,
            cluster_order_spec=cluster_order_spec,
            expected_instance_type=expected_worker_instance_type,
        )
        api_url = k8s.get_cluster_order_status(name=co_name).get("apiURL", "") if automatic_endpoints else ""
        first_worker_ready = _assert_guest_workers_ready(
            k8s=k8s,
            co_name=co_name,
            hosted_cluster_name=hosted_cluster_name,
            hosted_cluster_ns=hosted_cluster_ns,
            worker_node_set=worker_node_set,
            worker_instance_type=worker_instance_type,
            expected_workers=original_size,
            api_url=api_url,
            verify_worker_join=automatic_endpoints,
            node_watch=node_watch,
        )
        if automatic_endpoints:
            assert first_worker_ready is not None
            _assert_guest_ingress_ready(
                k8s=k8s,
                uuid=uuid,
                co_name=co_name,
                hosted_cluster_name=hosted_cluster_name,
                base_domain=base_domain,
                worker_ready_at=first_worker_ready,
                order_watch=order_watch,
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
            automatic_endpoints=automatic_endpoints,
        )
    finally:
        if agent_watch is not None:
            agent_watch.close()
        if order_watch is not None:
            order_watch.close()
        if node_watch is not None:
            node_watch.close()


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


def _worker_agent_identities(*, k8s: K8sClient, co_name: str) -> dict[str, str]:
    """Names and UIDs of the bound worker Agents that deletion must remove."""
    cluster_order = k8s.get_json(resource="clusterorder", name=co_name)
    worker_names = {str(worker.get("name") or "") for worker in cluster_order.get("status", {}).get("workers", [])}
    identities: dict[str, str] = {}
    for agent in cluster_order_agents(k8s=k8s, co_name=co_name, namespace=k8s.namespace):
        metadata = agent.get("metadata", {})
        labels = metadata.get("labels", {})
        name = str(metadata.get("name") or "")
        uid = str(metadata.get("uid") or "")
        if (
            name
            and uid
            and labels.get(_AGENT_CLUSTER_ORDER_LABEL) == co_name
            and labels.get(_AGENT_WORKER_NAME_LABEL) in worker_names
        ):
            identities[name] = uid
    return identities


def _agent_with_identity(*, k8s: K8sClient, name: str, uid: str) -> dict[str, Any] | None:
    agent = k8s.get_json_optional(resource="agents.agent-install.openshift.io", name=name)
    if agent is None:
        return None
    return agent if str(agent.get("metadata", {}).get("uid") or "") == uid else None


def _agent_identity_present(*, k8s: K8sClient, name: str, uid: str) -> bool:
    return _agent_with_identity(k8s=k8s, name=name, uid=uid) is not None


def _worker_agents_present(*, k8s: K8sClient, expected_agents: dict[str, str]) -> bool:
    return all(_agent_identity_present(k8s=k8s, name=name, uid=uid) for name, uid in expected_agents.items())


def _worker_agents_retained(*, k8s: K8sClient, expected_agents: dict[str, str]) -> bool:
    for name, uid in expected_agents.items():
        agent = _agent_with_identity(k8s=k8s, name=name, uid=uid)
        if agent is None or agent.get("metadata", {}).get("deletionTimestamp"):
            return False
    return True


def _worker_bmis_retained(*, k8s: K8sClient, bmi_ids: set[str]) -> bool:
    # List rather than resolving each UUID through a checked=False lookup so a
    # transient API failure raises (and is retried) instead of looking deleted.
    items = k8s.list_json(resource="baremetalinstance", namespace=k8s.namespace).get("items", [])
    by_uuid = {
        str(item.get("metadata", {}).get("labels", {}).get("osac.openshift.io/baremetalinstance-uuid") or ""): item
        for item in items
    }
    for bmi_id in bmi_ids:
        bmi = by_uuid.get(bmi_id)
        if bmi is None:
            return False
        if bmi.get("metadata", {}).get("deletionTimestamp"):
            return False
    return True


def _assert_teardown_gate_closed_before_delete(
    *, k8s: K8sClient, co_name: str, bmi_ids: set[str], expected_agents: dict[str, str]
) -> None:
    """Record the pre-delete observation: the gate is closed and workers are retained."""
    condition = k8s.get_condition(resource="clusterorder", name=co_name, condition_type="ClusterTeardownReady")
    assert condition.get("status") != "True", (
        f"ClusterOrder {co_name} ClusterTeardownReady is already True before deletion"
    )
    assert _worker_bmis_retained(k8s=k8s, bmi_ids=bmi_ids), (
        f"ClusterOrder {co_name} worker BMIs are not retained before deletion"
    )
    assert _worker_agents_retained(k8s=k8s, expected_agents=expected_agents), (
        f"ClusterOrder {co_name} worker Agents are not retained before deletion"
    )


def _assert_teardown_gate_precedes_worker_cleanup(
    *,
    k8s: K8sClient,
    co_name: str,
    bmi_ids: set[str],
    expected_agents: dict[str, str],
    teardown_watch: _ClusterOrderTeardownWatch | None = None,
) -> None:
    """Worker Agents and BMIs must remain while ClusterTeardownReady is closed."""
    assert expected_agents, f"ClusterOrder {co_name} has no bound worker Agents to verify during teardown"
    assert bmi_ids, f"ClusterOrder {co_name} has no worker BMIs to verify during teardown"
    observed_gate_closed = False
    observed_workers_after_gate = False

    def _gate_open() -> bool:
        nonlocal observed_gate_closed, observed_workers_after_gate
        condition = k8s.get_condition(resource="clusterorder", name=co_name, condition_type="ClusterTeardownReady")
        retained = _worker_bmis_retained(k8s=k8s, bmi_ids=bmi_ids) and _worker_agents_retained(
            k8s=k8s, expected_agents=expected_agents
        )
        if condition.get("status") != "True":
            if retained:
                observed_gate_closed = True
            else:
                # The gate can open between the condition read and the worker
                # reads; re-read it before rejecting the observation.
                latest = k8s.get_condition(resource="clusterorder", name=co_name, condition_type="ClusterTeardownReady")
                assert latest.get("status") == "True", (
                    f"ClusterOrder {co_name} started worker Agent/BMI cleanup while ClusterTeardownReady was not True"
                )
                return True
            return False
        if retained:
            observed_workers_after_gate = True
        return True

    poll_until(
        fn=_gate_open,
        until=lambda gate_open: gate_open is True,
        # Endpoint/DNS cleanup runs provider jobs before the gate opens.
        retries=240,
        delay=5,
        description=f"{co_name} ClusterTeardownReady gate",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    if observed_workers_after_gate:
        return
    # Polling did not see the gate open while workers were still retained, so
    # the pre-delete observation cannot order the transitions. Require the
    # ClusterOrder watch to show the gate opening before worker teardown.
    assert teardown_watch is not None, (
        f"ClusterOrder {co_name} opened ClusterTeardownReady and removed its worker Agents/BMIs "
        "before the test could observe the gate ordering"
    )
    teardown_watch.wait_until(
        lambda: all(index is not None for index in teardown_watch.ordering()),
        description=f"ClusterOrder {co_name} teardown ordering",
    )
    gate_index, teardown_index = teardown_watch.ordering()
    assert gate_index is not None, f"ClusterOrder {co_name} ClusterTeardownReady was never observed open"
    assert teardown_index is not None, f"ClusterOrder {co_name} workers were never marked for teardown"
    assert gate_index < teardown_index, (
        f"ClusterOrder {co_name} marked workers for teardown before ClusterTeardownReady opened"
    )


def _assert_cluster_deleted(
    *,
    grpc: GRPCClient,
    k8s: K8sClient,
    metering: MeteringCollector | None,
    uuid: str,
    cluster: _ClusterResources,
    require_teardown_gate: bool = False,
    teardown_watch: _ClusterOrderTeardownWatch | None = None,
    expected_worker_agents: dict[str, str] | None = None,
    on_removed: Callable[[], None] | None = None,
    deleting_retries: int = 30,
) -> None:
    """Observe natural worker/parent teardown and dependent GC without forced cleanup."""
    co_name = cluster.co_name
    expected_worker_agents = expected_worker_agents or {}
    wait_for_cluster_deleting(k8s=k8s, name=co_name, retries=deleting_retries)
    if require_teardown_gate:
        _assert_teardown_gate_precedes_worker_cleanup(
            k8s=k8s,
            co_name=co_name,
            bmi_ids=cluster.owned_bmi_ids,
            expected_agents=expected_worker_agents,
            teardown_watch=teardown_watch,
        )
    wait_for_cluster_grpc_deleting_or_archived(grpc=grpc, uuid=uuid)
    bmi_filter = f'this.metadata.labels["osac.openshift.io/cluster-order"] == "{co_name}"'
    last_snapshot = time.monotonic() - 60

    def _log_deletion_snapshot() -> None:
        nonlocal last_snapshot
        last_snapshot = time.monotonic()
        try:
            lines = snapshot_cluster_deletion(k8s, co_name)
            logger.info("CaaS deletion snapshot captured %d diagnostic lines", len(lines))
        except Exception:  # Diagnostics must not change test outcomes.
            logger.warning("CaaS deletion snapshot unavailable")

    def _snapshot_if_due() -> None:
        if time.monotonic() - last_snapshot >= 60:
            _log_deletion_snapshot()

    def _bmis_removed_with_snapshot() -> bool:
        _snapshot_if_due()
        bmis_removed = cluster.owned_bmi_ids.isdisjoint(set(grpc.list_baremetal_instance_ids(filter_expr=bmi_filter)))
        agents_removed = not any(
            _agent_identity_present(k8s=k8s, name=name, uid=uid) for name, uid in expected_worker_agents.items()
        )
        return bmis_removed and agents_removed

    poll_until(
        fn=_bmis_removed_with_snapshot,
        until=lambda value: value is True,
        # CAP-Agent unbinding has a 30-minute operator timeout; allow the
        # CAPI hooks and BMaaS deprovision to finish after it starts.
        retries=480,
        delay=5,
        description=f"{co_name} CaaS worker BMI and Agent removal",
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
    if metering is not None:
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
    teardown_watch: _ClusterOrderTeardownWatch | None = None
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
        wait_for_worker_aggregates(k8s=k8s_hub_client, co_name=cluster.co_name, expected_workers=cluster.original_size)
        capture_snapshot(request.config, request.node.nodeid)
        teardown_agents = (
            _worker_agent_identities(k8s=k8s_hub_client, co_name=cluster.co_name) if cluster.automatic_endpoints else {}
        )
        if cluster.automatic_endpoints:
            assert len(teardown_agents) == cluster.original_size, (
                f"expected {cluster.original_size} bound worker Agents before deletion, found {len(teardown_agents)}"
            )
            _assert_teardown_gate_closed_before_delete(
                k8s=k8s_hub_client,
                co_name=cluster.co_name,
                bmi_ids=cluster.owned_bmi_ids,
                expected_agents=teardown_agents,
            )
            teardown_watch = _ClusterOrderTeardownWatch(k8s=k8s_hub_client, co_name=cluster.co_name)
        cli.delete_cluster(uuid=uuid)
        _assert_cluster_deleted(
            grpc=grpc,
            k8s=k8s_hub_client,
            metering=metering,
            uuid=uuid,
            cluster=cluster,
            require_teardown_gate=cluster.automatic_endpoints,
            teardown_watch=teardown_watch,
            expected_worker_agents=teardown_agents,
        )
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
        if teardown_watch is not None:
            teardown_watch.close()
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


def _cluster_job(status: dict[str, Any], task: str) -> dict[str, Any] | None:
    return next(
        (
            job
            for job in status.get("jobs", [])
            if job.get("task") == task and job.get("manager") == _NETWORK_JOB_MANAGER_NONE
        ),
        None,
    )


def _wait_for_network_job_success(*, k8s: K8sClient, co_name: str, task: str) -> dict[str, Any]:
    def _succeeded() -> dict[str, Any] | None:
        job = _cluster_job(k8s.get_cluster_order_status(name=co_name), task)
        if job is None or job.get("state") != _NETWORK_JOB_STATE_SUCCEEDED:
            return None
        return job

    return poll_until(
        fn=_succeeded,
        until=lambda job: job is not None,
        retries=120,
        delay=5,
        description=f"{co_name} {task} job",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


def _automatic_external_ips(*, k8s: K8sClient, uuid: str, endpoint: str) -> list[dict[str, Any]]:
    matches = []
    for item in k8s.list_json_all_namespaces(resource="externalips.osac.openshift.io").get("items", []):
        labels = item.get("metadata", {}).get("labels", {})
        if (
            labels.get(_AUTO_CREATED_LABEL) == "true"
            and labels.get(_AUTO_CREATED_FOR_LABEL) == uuid
            and labels.get(_AUTO_CREATED_KIND_LABEL) == "cluster"
            and labels.get(_AUTO_CREATED_ENDPOINT_LABEL) == endpoint
        ):
            matches.append(item)
    return matches


def _wait_for_automatic_external_ip_address(*, k8s: K8sClient, uuid: str, endpoint: str) -> str:
    def _address() -> str:
        addresses = _automatic_external_ips(k8s=k8s, uuid=uuid, endpoint=endpoint)
        assert len(addresses) <= 1, f"multiple automatic {endpoint} ExternalIPs exist for Cluster {uuid}"
        if not addresses:
            return ""
        return str(addresses[0].get("status", {}).get("address") or "")

    return poll_until(
        fn=_address,
        until=bool,
        retries=60,
        delay=5,
        description=f"Cluster {uuid} automatic {endpoint} ExternalIP address",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER,
        resource_id=uuid,
    )


def _automatic_attachments(*, k8s: K8sClient, uuid: str, endpoint: str) -> list[dict[str, Any]]:
    matches = []
    for item in k8s.list_json_all_namespaces(resource="externalipattachments.osac.openshift.io").get("items", []):
        labels = item.get("metadata", {}).get("labels", {})
        if labels.get(_AUTO_CREATED_LABEL) != "true" or labels.get(_AUTO_CREATED_FOR_LABEL) != uuid:
            continue
        if item.get("spec", {}).get("targetEndpoint") != endpoint:
            continue
        matches.append(item)
    return matches


def _wait_for_automatic_attachment(*, k8s: K8sClient, uuid: str, endpoint: str) -> dict[str, Any]:
    def _ready_attachment() -> dict[str, Any] | None:
        attachments = _automatic_attachments(k8s=k8s, uuid=uuid, endpoint=endpoint)
        assert len(attachments) <= 1, f"multiple automatic {endpoint} ExternalIPAttachments exist for Cluster {uuid}"
        if not attachments:
            return None
        attachment = attachments[0]
        conditions = attachment.get("status", {}).get("conditions", [])
        if not any(condition.get("type") == "Ready" and condition.get("status") == "True" for condition in conditions):
            return None
        if not (attachment.get("status", {}).get("destination") or {}).get("address"):
            return None
        return attachment

    return poll_until(
        fn=_ready_attachment,
        until=lambda attachment: attachment is not None,
        retries=120,
        delay=5,
        description=f"Cluster {uuid} automatic {endpoint} ExternalIPAttachment",
        retry_on_error=True,
        resource_kind=WaitResourceKind.EXTERNAL_IP_ATTACHMENT,
        resource_id=uuid,
    )


def _resolve_ipv4(host: str) -> list[str]:
    try:
        info = socket.getaddrinfo(host, None, family=socket.AF_INET, type=socket.SOCK_STREAM)
    except OSError:
        return []
    return sorted({entry[4][0] for entry in info})


def _assert_dns_a_record(*, host: str, address: str, co_name: str) -> None:
    poll_until(
        fn=lambda: _resolve_ipv4(host),
        until=lambda addresses: address in addresses,
        retries=60,
        delay=5,
        description=f"{co_name} DNS A record resolution",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


def _hosted_cluster_dns(*, k8s: K8sClient, co_name: str) -> tuple[str, str, str]:
    hosted_cluster_name, hosted_cluster_ns = wait_for_hosted_cluster_reference(k8s=k8s, co_name=co_name)
    hosted_cluster = k8s.get_json(resource="hostedcluster", name=hosted_cluster_name, namespace=hosted_cluster_ns)
    base_domain = hosted_cluster.get("spec", {}).get("dns", {}).get("baseDomain", "")
    assert base_domain, f"HostedCluster {hosted_cluster_name} has no DNS base domain"
    return hosted_cluster_name, hosted_cluster_ns, base_domain


def _assert_management_publication_and_api_dns(*, k8s: K8sClient, uuid: str, co_name: str) -> tuple[str, str, str]:
    wait_for_cluster_order_condition(k8s=k8s, name=co_name, condition_type="ManagementPublicationReady")

    def _api_published() -> dict[str, Any] | None:
        status = k8s.get_cluster_order_status(name=co_name)
        if not status.get("apiDNSRecordsPublishedTime"):
            return None
        job = _cluster_job(status, _PUBLISH_API_DNS_TASK)
        if job is None or job.get("state") != _NETWORK_JOB_STATE_SUCCEEDED:
            return None
        return status

    status = poll_until(
        fn=_api_published,
        until=lambda status: status is not None,
        retries=120,
        delay=5,
        description=f"{co_name} API DNS publication",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    hosted_cluster_name, hosted_cluster_ns, base_domain = _hosted_cluster_dns(k8s=k8s, co_name=co_name)
    api_host = f"api.{hosted_cluster_name}.{base_domain}"
    assert urlparse(status.get("apiURL", "")).hostname == api_host, (
        f"ClusterOrder {co_name} apiURL does not use the expected API hostname"
    )
    api_address = _wait_for_automatic_external_ip_address(k8s=k8s, uuid=uuid, endpoint="api")
    _assert_dns_a_record(host=api_host, address=api_address, co_name=co_name)
    _assert_dns_a_record(host=f"api-int.{hosted_cluster_name}.{base_domain}", address=api_address, co_name=co_name)
    return hosted_cluster_name, hosted_cluster_ns, base_domain


def _assert_bootstrap_ingress_publication(
    *, k8s: K8sClient, uuid: str, co_name: str, hosted_cluster_name: str, base_domain: str
) -> None:
    # This callback may run after earlier management waits allowed a worker to
    # become Ready. Do not assert a point-in-time bootstrap snapshot here: the
    # ClusterOrder watch and the later timestamp checks order the real events.
    _wait_for_network_job_success(k8s=k8s, co_name=co_name, task=_PUBLISH_INGRESS_DNS_TASK)
    ingress_address = _wait_for_automatic_external_ip_address(k8s=k8s, uuid=uuid, endpoint="ingress")
    console_host = f"console-openshift-console.apps.{hosted_cluster_name}.{base_domain}"
    _assert_dns_a_record(host=console_host, address=ingress_address, co_name=co_name)

    status = k8s.get_cluster_order_status(name=co_name)
    ingress_dns = status.get("ingressDNS") or {}
    if ingress_dns.get("address"):
        assert ingress_dns["address"] == ingress_address, (
            f"ClusterOrder {co_name} ingress DNS address does not match the reserved address"
        )


def _assert_guest_ingress_ready(
    *,
    k8s: K8sClient,
    uuid: str,
    co_name: str,
    hosted_cluster_name: str,
    base_domain: str,
    worker_ready_at: datetime,
    order_watch: _ClusterOrderWatch | None,
) -> None:
    """After a worker is Ready, the held ingress attachment and guest endpoint converge."""
    attachment = _wait_for_automatic_attachment(k8s=k8s, uuid=uuid, endpoint="Ingress")
    expected_console_url = f"https://console-openshift-console.apps.{hosted_cluster_name}.{base_domain}"

    def _ready() -> dict[str, Any] | None:
        status = k8s.get_cluster_order_status(name=co_name)
        endpoints = k8s.get_condition(resource="clusterorder", name=co_name, condition_type="EndpointsReady")
        if endpoints.get("status") != "True":
            return None
        if not status.get("ingressEndpoint") or status.get("consoleURL") != expected_console_url:
            return None
        return status

    status = poll_until(
        fn=_ready,
        until=lambda status: status is not None,
        retries=120,
        delay=5,
        description=f"{co_name} guest ingress endpoint and console URL",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    endpoints = k8s.get_condition(resource="clusterorder", name=co_name, condition_type="EndpointsReady")
    endpoints_ready_at = datetime.fromisoformat(str(endpoints["lastTransitionTime"]).replace("Z", "+00:00"))
    assert endpoints_ready_at >= worker_ready_at - _CROSS_CLOCK_SKEW, (
        f"ClusterOrder {co_name} EndpointsReady became True at {endpoints_ready_at.isoformat()} "
        f"before the first worker was Ready at {worker_ready_at.isoformat()}"
    )
    attachment_created_at = datetime.fromisoformat(
        str(attachment["metadata"]["creationTimestamp"]).replace("Z", "+00:00")
    )
    assert attachment_created_at >= worker_ready_at - _CROSS_CLOCK_SKEW, (
        f"ClusterOrder {co_name} ingress ExternalIPAttachment was created at "
        f"{attachment_created_at.isoformat()} before the first worker was Ready at {worker_ready_at.isoformat()}"
    )
    assert order_watch is not None, f"ClusterOrder {co_name} has no lifecycle watch for ingress ordering"
    order_watch.wait_until(
        lambda: all(index is not None for index in order_watch.publication_order()),
        description=f"ClusterOrder {co_name} ingress publication",
    )
    _assert_ingress_activation_follows_worker_ready(
        co_name=co_name, events=order_watch.events(), worker_ready_at=worker_ready_at
    )
    dns_index, activation_index, endpoints_index = order_watch.publication_order()
    assert dns_index is not None, f"ClusterOrder {co_name} bootstrap ingress DNS publication was not observed"
    assert activation_index is not None, f"ClusterOrder {co_name} guest ingress activation was not observed"
    assert endpoints_index is not None, f"ClusterOrder {co_name} EndpointsReady=True was not observed"
    assert dns_index < activation_index, (
        f"ClusterOrder {co_name} activated guest ingress before bootstrap DNS publication"
    )
    # ExternalIPAttachment reconciliation waits for status.ingressEndpoint, so
    # the DNS-before-activation order also covers the attachment. EndpointsReady
    # is asserted separately because it is the published endpoint contract.
    assert dns_index < endpoints_index, f"ClusterOrder {co_name} became EndpointsReady before bootstrap DNS publication"
    ingress_endpoint = str(status["ingressEndpoint"])
    destination = str((attachment.get("status", {}).get("destination") or {}).get("address") or "")
    assert destination == ingress_endpoint, (
        f"ClusterOrder {co_name} ingress ExternalIPAttachment destination does not match the guest ingress endpoint"
    )
    allocated_address = str(k8s.get_cluster_order_spec(name=co_name).get("ingressAllocatedAddress") or "")
    assert allocated_address, f"ClusterOrder {co_name} has no Fulfillment-reserved guest ingress address"
    assert ingress_endpoint == allocated_address, (
        f"ClusterOrder {co_name} guest ingress endpoint does not use its reserved address"
    )


def _pod_containers_pulled(pod: dict[str, Any]) -> bool:
    statuses = (pod.get("status") or {}).get("containerStatuses") or []
    return bool(statuses) and all(status.get("imageID") and status.get("ready") is True for status in statuses)


def _konnectivity_image_pulled(running_pods: list[dict[str, Any]]) -> bool:
    """Accept both HyperShift topologies: standalone or kube-apiserver sidecar."""
    standalone = [
        pod for pod in running_pods if str(pod.get("metadata", {}).get("name", "")).startswith("konnectivity-server-")
    ]
    if standalone:
        return all(_pod_containers_pulled(pod) for pod in standalone)
    return any(
        any(
            status.get("name") == "konnectivity-server" and status.get("imageID") and status.get("ready") is True
            for status in (pod.get("status") or {}).get("containerStatuses") or []
        )
        for pod in running_pods
        if str(pod.get("metadata", {}).get("name", "")).startswith("kube-apiserver-")
    )


def _assert_management_image_pulls(
    *, k8s: K8sClient, co_name: str, hosted_cluster_name: str, hosted_cluster_ns: str
) -> None:
    condition = poll_until(
        fn=lambda: k8s.get_condition(resource="clusterorder", name=co_name, condition_type="RegistryAccessReady"),
        until=lambda value: value.get("status") in ("True", "False"),
        retries=60,
        delay=5,
        description=f"{co_name} RegistryAccessReady result",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )
    assert condition.get("status") == "True", f"ClusterOrder {co_name} RegistryAccessReady is not True"
    assert condition.get("reason") == "ManagementImagePulled", (
        f"ClusterOrder {co_name} RegistryAccessReady reason {condition.get('reason')!r}"
    )
    release_image = k8s.get_cluster_order_spec(name=co_name).get("releaseImage", "")
    assert release_image and release_image in condition.get("message", ""), (
        f"ClusterOrder {co_name} registry probe did not observe the release image"
    )

    hcp_namespace = f"{hosted_cluster_ns}-{hosted_cluster_name}"
    # HyperShift names the Agent CAPI provider deployment "capi-provider";
    # "cluster-api-provider-agent" is the provider image/repository name.
    # Konnectivity is either a standalone deployment or a kube-apiserver
    # sidecar, so it is checked separately from these pod prefixes.
    required_prefixes = ("kube-apiserver-", "etcd-", "capi-provider-")

    def _unready_prefixes() -> str:
        pods = k8s.list_json(resource="pods", namespace=hcp_namespace).get("items", [])
        running = [pod for pod in pods if (pod.get("status") or {}).get("phase") == "Running"]
        unready = []
        for prefix in required_prefixes:
            matches = [pod for pod in running if str(pod.get("metadata", {}).get("name", "")).startswith(prefix)]
            if not matches or not all(_pod_containers_pulled(pod) for pod in matches):
                unready.append(prefix)
        if not _konnectivity_image_pulled(running):
            unready.append("konnectivity-server")
        return ", ".join(unready)

    poll_until(
        fn=_unready_prefixes,
        until=lambda unready: unready == "",
        retries=60,
        delay=10,
        description=f"{hosted_cluster_name} management image pulls",
        retry_on_error=True,
        resource_kind=WaitResourceKind.HOSTED_CONTROL_PLANE,
        resource_id=hosted_cluster_name,
    )


def _agent_state_matches_lease(observation: _AgentObservation, lease: _WorkerLease) -> bool:
    try:
        lease_address = ipaddress.ip_address(lease.ip_address)
    except ValueError:
        return False
    for interface in observation.interfaces:
        if interface.mac_address.lower() != lease.mac_address.lower():
            continue
        for value in interface.ipv4_addresses:
            try:
                address = ipaddress.ip_interface(value).ip if "/" in value else ipaddress.ip_address(value)
            except ValueError:
                continue
            if address == lease_address:
                return True
    return False


def _wait_for_worker_network_leases(
    *, k8s: K8sClient, co_name: str, candidate_bmis: dict[str, dict[str, Any]]
) -> dict[str, _WorkerLease]:
    def _leases() -> dict[str, _WorkerLease]:
        leases: dict[str, _WorkerLease] = {}
        for bmi_id in candidate_bmis:
            cr_name = k8s.get_baremetal_instance_name(uuid=bmi_id, checked=False)
            if not cr_name:
                return {}
            cr = k8s.get_json(resource="baremetalinstance", name=cr_name)
            phase = cr.get("status", {}).get("phase")
            assert phase != "Failed", f"worker BareMetalInstance {cr_name} entered Failed phase"
            if phase != "Ready":
                return {}
            statuses = [
                status
                for status in cr.get("status", {}).get("networkAttachmentStatuses", [])
                if status.get("macAddress") and status.get("ipAddress")
            ]
            if not statuses:
                return {}
            selected = next((status for status in statuses if status.get("primary")), statuses[0])
            leases[bmi_id] = _WorkerLease(
                bmi_id=bmi_id,
                interface=str(selected.get("interface") or ""),
                mac_address=str(selected["macAddress"]),
                ip_address=str(selected["ipAddress"]),
            )
        return leases

    return poll_until(
        fn=_leases,
        until=lambda leases: bool(leases) and len(leases) == len(candidate_bmis),
        # Bare-metal provisioning (Ironic) can take tens of minutes, matching
        # the BMaaS RUNNING budget rather than an Agent-registration budget.
        retries=180,
        delay=10,
        description=f"{co_name} Ready BMI network leases",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


def _assert_agent_lease_precedes_binding(
    *, k8s: K8sClient, agent_watch: _AgentWatch, co_name: str, leases: dict[str, _WorkerLease]
) -> None:
    observations = agent_watch.observations(co_name=co_name)
    assert observations, f"the Agent watch recorded no states for ClusterOrder {co_name}"
    by_uid: dict[str, list[_AgentObservation]] = {}
    for observation in observations:
        by_uid.setdefault(observation.uid, []).append(observation)

    cluster_order = k8s.get_json(resource="clusterorder", name=co_name)
    workers = {worker.get("name", ""): worker for worker in cluster_order.get("status", {}).get("workers", [])}
    assert workers, f"ClusterOrder {co_name} has no worker status entries"
    agents = cluster_order_agents(k8s=k8s, co_name=co_name, namespace=k8s.namespace)

    verified_workers: set[str] = set()
    for agent in agents:
        labels = agent.get("metadata", {}).get("labels", {})
        worker_name = labels.get(_AGENT_WORKER_NAME_LABEL, "")
        worker = workers.get(worker_name)
        if worker is None:
            continue
        assert worker_name not in verified_workers, f"multiple Agents are bound to worker {worker_name}"
        bmi_id = (worker.get("instance") or {}).get("id", "")
        lease = leases.get(bmi_id)
        assert lease is not None, f"worker {worker_name} has no accepted BMI lease for {bmi_id}"
        uid = str(agent.get("metadata", {}).get("uid") or "")
        states = sorted(by_uid.get(uid, []), key=lambda observation: observation.sequence)
        assert states, f"the Agent watch recorded no states for Agent {agent.get('metadata', {}).get('name')}"
        approved_index = next((index for index, state in enumerate(states) if state.approved), None)
        match_index = next(
            (index for index, state in enumerate(states) if _agent_state_matches_lease(state, lease)), None
        )
        assert match_index is not None, (
            f"Agent {agent.get('metadata', {}).get('name')} never reported the accepted network lease "
            f"from BMI {lease.bmi_id}"
        )
        assert approved_index is not None, (
            f"the Agent watch recorded no approval for Agent {agent.get('metadata', {}).get('name')}"
        )
        assert match_index < approved_index, (
            f"Agent {agent.get('metadata', {}).get('name')} was approved before its inventory "
            "matched the accepted BMI network lease"
        )
        pre_binding = states[match_index]
        assert pre_binding.approved is False
        assert pre_binding.cluster_deployment_name == "", (
            f"Agent {pre_binding.name} was bound to ClusterDeployment {pre_binding.cluster_deployment_name!r} "
            "before its inventory matched the accepted BMI lease"
        )
        assert pre_binding.cluster_deployment_namespace == "", (
            f"Agent {pre_binding.name} was bound in ClusterDeployment namespace "
            f"{pre_binding.cluster_deployment_namespace!r} before its inventory matched the accepted BMI lease"
        )
        assert not (_BINDING_LABELS & set(pre_binding.labels)), (
            f"Agent {pre_binding.name} carried binding labels {sorted(_BINDING_LABELS & set(pre_binding.labels))} "
            "before its inventory matched the accepted BMI lease"
        )
        verified_workers.add(worker_name)
    assert verified_workers == set(workers), (
        f"workers with a lease-matching pre-approval Agent {sorted(verified_workers)} "
        f"do not match the ClusterOrder workers {sorted(workers)}"
    )


def _assert_agents_bound(
    *, k8s: K8sClient, co_name: str, hosted_cluster_name: str, hosted_cluster_ns: str, expected: int
) -> None:
    expected_deployment_namespace = f"{hosted_cluster_ns}-{hosted_cluster_name}"

    def _bound() -> bool:
        agents = cluster_order_agents(k8s=k8s, co_name=co_name, namespace=k8s.namespace)
        if len(agents) != expected:
            return False
        bound_workers: set[str] = set()
        for agent in agents:
            spec = agent.get("spec", {})
            labels = agent.get("metadata", {}).get("labels", {})
            if spec.get("approved") is not True:
                return False
            if labels.get(_AGENT_CLUSTER_ORDER_LABEL) != co_name:
                return False
            worker_name = labels.get(_AGENT_WORKER_NAME_LABEL, "")
            if not worker_name or worker_name in bound_workers:
                return False
            if not labels.get(_AGENT_NODE_SET_LABEL):
                return False
            if not labels.get(_AGENT_INSTANCE_TYPE_LABEL) or labels.get(_AGENT_BAREMETAL_LABEL) != "true":
                return False
            deployment = spec.get("clusterDeploymentName") or {}
            if deployment.get("name") != hosted_cluster_name:
                return False
            if deployment.get("namespace") != expected_deployment_namespace:
                return False
            bound_workers.add(worker_name)
        return len(bound_workers) == expected

    poll_until(
        fn=_bound,
        until=lambda bound: bound is True,
        retries=60,
        delay=10,
        description=f"{co_name} Agent approval, labels, and ClusterDeployment binding",
        retry_on_error=True,
        resource_kind=WaitResourceKind.CLUSTER_ORDER,
        resource_id=co_name,
    )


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
        retries=60,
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
