"""Exercise Kafka and metering restarts on an isolated VMaaS deployment.

Run the two disruptive cases serially, with no other tests selected::

    export KUBECONFIG=/path/to/test-cluster-kubeconfig
    export OSAC_VM_KUBECONFIG="$KUBECONFIG"  # if the hub hosts the VMs
    export OSAC_NAMESPACE=osac
    export OSAC_METERING_RESILIENCE_E2E=true
    export OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS=480
    cd /path/to/osac
    uv run pytest -n 0 -rs tests/e2e/vmaas/sanity/test_metering_restart.py

By default the test creates a temporary KafkaUser and an in-cluster kcat pod,
then removes them at session exit. The kubeconfig must permit managing pods and
KafkaUsers, executing commands in pods, and reading their Secrets. The cluster
must be able to pull the default kcat image; set OSAC_RESILIENCE_KCAT_IMAGE to
use an accessible mirror. A custom image or local kcat needs librdkafka 2.6.1
or newer for SCRAM authentication with Kafka 4. To use a local kcat and existing
credentials instead, set OSAC_RESILIENCE_KCAT_CONFIG to a readable file; the runner
must be able to reach the Kafka addresses advertised by the brokers.
The supplied config must use SASL_SSL/SCRAM-SHA-512 with a CA, and its user
needs read/describe access to the tenant's heartbeat, DLQ and source topics,
plus describe access to the echo adapter's Kafka consumer group.
The Kafka broker image must include jshell and the Kafka Java client libraries;
the test uses them to query only this tenant's committed consumer offset.
The normal VMaaS E2E API, tenant, template, image,
network and storage fixtures must also be configured. The tenant is derived
from OSAC_JWT_USERNAME (default: tenant1_admin, using tenant1). If optionally
set, OSAC_RESILIENCE_TENANT must match that tenant. Its heartbeat, DLQ and
source-event topics must already exist. The test discovers the metering pod, Kafka namespace and
cluster, bootstrap address, partition leader and an existing echo adapter
route. The metering bootstrap must identify that Strimzi cluster's in-cluster
service; the test fails if it cannot identify a target unambiguously. Run only on a
disposable or otherwise isolated deployment: each case deletes a pod and may
disrupt other tenants. Set OSAC_JWT_USERNAME only for a different E2E fixture user.
The API server, VM controller and pod nodes must have synchronized clocks: the
test compares their recorded transition timestamps to prove the overlap.
Set the delivery-delay bound to the test deployment's agreed maximum delay;
the example's 480 seconds is a delay observed in the existing metering tests.
Optional OSAC_RESILIENCE_BROKERS, OSAC_RESILIENCE_KAFKA_NAMESPACE,
OSAC_RESILIENCE_KAFKA_CLUSTER, OSAC_RESILIENCE_KAFKA_POD,
OSAC_RESILIENCE_METERING_POD and METERING_ADAPTER_URL override discovery.
The Kafka namespace and cluster overrides must match the metering deployment.

Each case logs its pytest temporary directory and writes unfiltered Kafka and
echo snapshots, a durable SQLite test reader ledger, restart coordination timings,
and consumer lag observations there, including safe reasons when a lag query fails. Protect those artifacts:
they contain tenant event data. The dedicated reader verifies Kafka delivery
and its own once-only applications; it does not verify a production billing
provider's ledger or invoices. It captures source event bytes and samples the
echo consumer lag before, during and after the fault; it does not decode every
source lifecycle event. The test deletes its VM. The E2E session
fixtures create test networking and may temporarily change quota defaults,
which they restore at normal session exit. A pytest pass covers these pipeline
checks only.
"""

from __future__ import annotations

import base64
import json
import logging
import os
import re
import subprocess
import tempfile
import time
from collections.abc import Callable, Iterator
from contextlib import contextmanager, suppress
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any, TypeVar

import pytest

from tests.e2e.core.failures import E2EFailure, Kind, tagged
from tests.e2e.core.grpc_client import GRPCClient
from tests.e2e.core.helpers import (
    unique_name,
    wait_for_cr,
    wait_for_deletion,
    wait_for_grpc_removal,
    wait_for_provision,
    wait_for_running,
)
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.metering import CR_STAMP_TOLERANCE, HEARTBEAT_TYPE, MeteringCollector, parse_time
from tests.e2e.core.metering_resilience import reconcile_usage
from tests.e2e.core.metering_resilience_io import (
    ConsumerLagQueryFailed,
    ConsumerLagUnavailable,
    DurableReader,
    EchoCapture,
    KafkaConsumerLag,
    KafkaEvidence,
)
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState, poll_until, run
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import stack

pytestmark = [pytest.mark.regression, pytest.mark.serial]
if os.environ.get("OSAC_METERING_RESILIENCE_E2E") == "true" and os.environ.get("METERING_ADAPTER_URL"):
    pytestmark.append(pytest.mark.metering)

_T = TypeVar("_T")
logger = logging.getLogger(__name__)
_KAFKA_OBSERVER_KEY = pytest.StashKey[KafkaEvidence]()
_KAFKA_CONFIG_KEY = pytest.StashKey[Path]()
_REQUIRED = ("KUBECONFIG", "OSAC_VM_KUBECONFIG", "OSAC_NAMESPACE", "OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS")


@dataclass(frozen=True)
class _Discovery:
    metering_pod: str
    kafka_namespace: str
    kafka_cluster: str
    brokers: str
    adapter_url: str
    event_prefix: str
    internal_brokers: str
    echo_group: str


def _override(name: str) -> str | None:
    value = os.environ.get(name)
    return value if value and not value.startswith("REPLACE_WITH_") else None


def _pod_env(pod: dict[str, Any], container_kind: str, container_name: str, name: str) -> str:
    containers = [c for c in pod.get("spec", {}).get(container_kind, []) if c.get("name") == container_name]
    entries = [e for c in containers for e in c.get("env", []) if e.get("name") == name]
    if len(containers) != 1 or len(entries) != 1 or not entries[0].get("value"):
        raise RuntimeError(f"INCONCLUSIVE: metering {name} is not directly observable")
    return entries[0]["value"]


def _discover(hub: K8sClient) -> _Discovery:
    """Identify the services backing this metering deployment, without changes."""
    if name := _override("OSAC_RESILIENCE_METERING_POD"):
        meter = hub.get_json(resource="pod", name=name)
    else:
        candidates = [
            pod
            for pod in hub.list_json(resource="pods", namespace=hub.namespace).get("items", [])
            if pod.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/component") == "metering"
            and not pod["metadata"].get("deletionTimestamp")
        ]
        if len(candidates) != 1:
            raise RuntimeError("INCONCLUSIVE: expected exactly one metering pod")
        meter = candidates[0]
    if meter.get("metadata", {}).get("labels", {}).get("app.kubernetes.io/component") != "metering":
        raise RuntimeError("INCONCLUSIVE: selected pod is not the metering service")
    meter_name = meter.get("metadata", {}).get("name")
    if not meter_name:
        raise RuntimeError("INCONCLUSIVE: metering pod has no name")

    namespace = _pod_env(meter, "initContainers", "fetch-kafka-secrets", "SOURCE_NS")
    if (override := _override("OSAC_RESILIENCE_KAFKA_NAMESPACE")) and override != namespace:
        raise RuntimeError("INCONCLUSIVE: Kafka namespace override differs from the metering deployment")
    username = _pod_env(meter, "containers", "metering", "KAFKA_SASL_USERNAME")
    kafka_user = hub.get_json(resource="kafkauser.kafka.strimzi.io", name=username, namespace=namespace)
    cluster = kafka_user.get("metadata", {}).get("labels", {}).get("strimzi.io/cluster")
    if not cluster:
        raise RuntimeError("INCONCLUSIVE: metering Kafka user does not identify its cluster")
    if (override := _override("OSAC_RESILIENCE_KAFKA_CLUSTER")) and override != cluster:
        raise RuntimeError("INCONCLUSIVE: Kafka cluster override differs from the metering deployment")
    metering_brokers = _pod_env(meter, "containers", "metering", "KAFKA_BROKERS")
    service_host = f"{cluster}-kafka-bootstrap.{namespace}"
    for address in metering_brokers.split(","):
        host, separator, port = address.strip().rpartition(":")
        if (
            not separator
            or not port.isdecimal()
            or not (host == service_host or host == f"{service_host}.svc" or host.startswith(f"{service_host}.svc."))
        ):
            raise RuntimeError("INCONCLUSIVE: metering brokers do not identify the discovered Kafka cluster")
    brokers = _override("OSAC_RESILIENCE_BROKERS") or metering_brokers

    adapter_url = _override("METERING_ADAPTER_URL")
    if not adapter_url:
        routes = [
            route
            for route in hub.list_json(resource="routes", namespace=hub.namespace).get("items", [])
            if route.get("spec", {}).get("to", {}).get("kind") == "Service"
            and route["spec"]["to"].get("name") == "osac-metering-echo-adapter"
            and route["spec"].get("host")
        ]
        preferred = [route for route in routes if route.get("metadata", {}).get("name") == "metering-test-adapter"]
        if not preferred:
            preferred = [
                route for route in routes if route.get("metadata", {}).get("name") == "osac-metering-echo-adapter"
            ]
        if not preferred:
            preferred = routes
        if len(preferred) != 1:
            raise RuntimeError("INCONCLUSIVE: expected one identifiable echo adapter route")
        route = preferred[0]
        scheme = "https" if route["spec"].get("tls") is not None else "http"
        adapter_url = f"{scheme}://{route['spec']['host']}"
    event_prefix = _pod_env(meter, "containers", "metering", "KAFKA_EVENT_TOPIC_PREFIX")
    endpoints = hub.get_json(resource="endpoints", name="osac-metering-echo-adapter")
    subsets = endpoints.get("subsets", [])
    refs = [address.get("targetRef", {}) for subset in subsets for address in subset.get("addresses", [])]
    if (
        len(refs) != 1
        or any(subset.get("notReadyAddresses") for subset in subsets)
        or refs[0].get("kind") != "Pod"
        or not refs[0].get("name")
        or not refs[0].get("uid")
    ):
        raise RuntimeError("INCONCLUSIVE: expected one ready echo-adapter pod")
    echo_pod = hub.get_json(resource="pod", name=refs[0]["name"])
    if echo_pod.get("metadata", {}).get("uid") != refs[0]["uid"]:
        raise RuntimeError("INCONCLUSIVE: echo-adapter endpoint changed during discovery")
    echo_group = _pod_env(echo_pod, "containers", "echo-adapter", "KAFKA_CONSUMER_GROUP")
    return _Discovery(meter_name, namespace, cluster, brokers, adapter_url, event_prefix, metering_brokers, echo_group)


def _broker_name(k8s: K8sClient, *, cluster: str, leader: int) -> str:
    if name := _override("OSAC_RESILIENCE_KAFKA_POD"):
        return name
    matches = [
        pod["metadata"]["name"]
        for pod in k8s.list_json(resource="pods", namespace=k8s.namespace).get("items", [])
        if pod.get("metadata", {}).get("labels", {}).get("strimzi.io/cluster") == cluster
        and pod["metadata"].get("labels", {}).get("strimzi.io/broker-role") == "true"
        and not pod["metadata"].get("deletionTimestamp")
        and re.fullmatch(r".+-" + str(leader), pod["metadata"].get("name", ""))
    ]
    if len(matches) != 1:
        raise RuntimeError("INCONCLUSIVE: Kafka partition leader does not identify one broker pod")
    return matches[0]


def _duration_seconds(value: str) -> float:
    """Parse the Go duration used by the metering chart."""
    units = {"ms": 0.001, "s": 1, "m": 60, "h": 3600}
    pieces = re.findall(r"(\d+(?:\.\d+)?)(ms|s|m|h)", value)
    if not pieces or "".join(number + unit for number, unit in pieces) != value:
        raise ValueError(f"INCONCLUSIVE: unsupported heartbeat interval {value!r}")
    seconds = sum(float(number) * units[unit] for number, unit in pieces)
    if seconds <= 0:
        raise ValueError("INCONCLUSIVE: heartbeat interval must be positive")
    return seconds


def _controller(item: dict[str, Any], kind: str) -> dict[str, Any]:
    owners = [
        owner
        for owner in item.get("metadata", {}).get("ownerReferences", [])
        if owner.get("controller") and owner.get("kind") == kind
    ]
    if len(owners) != 1 or not owners[0].get("name") or not owners[0].get("uid"):
        raise RuntimeError(f"INCONCLUSIVE: resource does not have one {kind} controller")
    return owners[0]


def _ready(pod: dict[str, Any]) -> bool:
    statuses = pod.get("status", {}).get("containerStatuses", [])
    return (
        not pod.get("metadata", {}).get("deletionTimestamp")
        and pod.get("status", {}).get("phase") == "Running"
        and bool(statuses)
        and all(item.get("ready") for item in statuses)
        and any(
            item.get("type") == "Ready" and item.get("status") == "True" for item in pod["status"].get("conditions", [])
        )
    )


def _target(k8s: K8sClient, *, case: str, name: str, cluster: str) -> tuple[dict[str, Any], float | None]:
    """Check the exact target's owner and readiness before any fault injection."""
    pod = k8s.get_json(resource="pod", name=name)
    if not _ready(pod) or not pod.get("metadata", {}).get("uid"):
        raise RuntimeError(f"INCONCLUSIVE: selected {case} pod is not ready")
    labels = pod["metadata"].get("labels", {})
    if case == "kafka":
        _controller(pod, "StrimziPodSet")
        pool_name = labels.get("strimzi.io/pool-name")
        if labels.get("strimzi.io/cluster") != cluster or not pool_name:
            raise RuntimeError("INCONCLUSIVE: selected pod is not in the requested Kafka cluster and node pool")
        pool = k8s.get_json(resource="kafkanodepool.kafka.strimzi.io", name=pool_name)
        if pool.get("metadata", {}).get("labels", {}).get("strimzi.io/cluster") != cluster or "broker" not in pool.get(
            "spec", {}
        ).get("roles", []):
            raise RuntimeError("INCONCLUSIVE: selected Kafka node pool does not have the broker role")
        kafka = k8s.get_json(resource="kafka.kafka.strimzi.io", name=cluster)
        if not any(
            c.get("type") == "Ready" and c.get("status") == "True"
            for c in kafka.get("status", {}).get("conditions", [])
        ):
            raise RuntimeError("INCONCLUSIVE: Kafka cluster is not ready")
        return pod, None

    if labels.get("app.kubernetes.io/component") != "metering":
        raise RuntimeError("INCONCLUSIVE: selected pod is not the metering service")
    replica_owner = _controller(pod, "ReplicaSet")
    replica_set = k8s.get_json(resource="replicaset", name=replica_owner["name"])
    if replica_set["metadata"]["uid"] != replica_owner["uid"]:
        raise RuntimeError("INCONCLUSIVE: metering ReplicaSet changed")
    deployment_owner = _controller(replica_set, "Deployment")
    deployment = k8s.get_json(resource="deployment", name=deployment_owner["name"])
    status = deployment.get("status", {})
    if (
        deployment["metadata"]["uid"] != deployment_owner["uid"]
        or deployment["spec"].get("replicas", 1) != 1
        or status.get("readyReplicas", 0) != 1
        or status.get("observedGeneration", 0) < deployment["metadata"]["generation"]
    ):
        raise RuntimeError("INCONCLUSIVE: metering must have one healthy replica")
    env = [
        entry
        for container in pod["spec"]["containers"]
        for entry in container.get("env", [])
        if entry.get("name") == "HEARTBEAT_INTERVAL"
    ]
    if len(env) != 1 or not env[0].get("value"):
        raise RuntimeError("INCONCLUSIVE: heartbeat interval is not directly observable")
    return pod, _duration_seconds(env[0]["value"])


def _next_offset(records: list[dict[str, Any]]) -> int:
    return records[-1]["offset"] + 1 if records else 0


def _belongs(event: dict[str, Any], resource_id: str) -> bool:
    return event.get("osacresourceid") == resource_id or event.get("data", {}).get("resource_id") == resource_id


def _verify_dimensions(
    events: list[dict[str, Any]], *, resource_id: str, tenant: str, deployment: str, image: str, instance_type: str
) -> None:
    typed = False
    for event in events:
        if not _belongs(event, resource_id):
            continue
        MeteringCollector._validate_structure(event, resource_id, expect_no_project=True, expected_tenant=tenant)
        dimensions = event["data"]["billing_dimensions"]
        assert dimensions.get("deployment") == deployment, "incorrect deployment dimension"
        assert dimensions.get("image") == image, "incorrect image dimension"
        assert dimensions.get("boot_disk_size_gib") == "20", "incorrect boot disk size dimension"
        if dimensions.get("instance_type"):
            assert dimensions["instance_type"] == instance_type, "incorrect instance type dimension"
            typed = True
    assert typed, "no heartbeat carries the running instance type"


def _wait(
    fn: Callable[[], _T], *, description: str, kind: WaitResourceKind, resource_id: str, timeout: float, delay: int = 5
) -> _T:
    try:
        return poll_until(
            fn=fn,
            until=bool,
            retries=max(1, int(timeout // delay) + 1),
            delay=delay,
            description=description,
            resource_kind=kind,
            resource_id=resource_id,
        )
    except StuckState as exc:
        tagged(exc, Kind.STUCK_STATE, {kind.value: resource_id})
        raise


class _ConsumerLagDiagnostics:
    """Record safe lag observations without changing polling outcomes."""

    def __init__(self, consumer: KafkaConsumerLag, topic: str, directory: Path) -> None:
        self.consumer, self.topic = consumer, topic
        self.path = directory / "consumer-lag-observations.json"
        self.phases: dict[str, dict[str, Any]] = {}
        self.notices: dict[str, tuple[str, str]] = {}
        self.write_failed = False

    def _record(self) -> None:
        temporary = self.path.with_suffix(".tmp")
        try:
            temporary.write_text(json.dumps(self.phases))
            temporary.replace(self.path)
        except (OSError, TypeError, ValueError):
            if not self.write_failed:
                logger.warning("Unable to write consumer lag observations")
            self.write_failed = True
        else:
            self.write_failed = False
        finally:
            with suppress(OSError):
                temporary.unlink(missing_ok=True)

    def sample(self, phase: str, *, avoid_pod: str | None = None) -> dict[str, Any]:
        state = self.phases.setdefault(phase, {"attempts": 0, "error_counts": {}})
        state["attempts"] += 1
        try:
            sample = self.consumer.sample(self.topic, avoid_pod=avoid_pod)
        except (RuntimeError, CommandFailed, CommandTimedOut) as exc:
            if isinstance(exc, (ConsumerLagUnavailable, ConsumerLagQueryFailed)):
                reason = exc.reason
            elif isinstance(exc, CommandTimedOut):
                reason = "query_timeout"
            elif isinstance(exc, CommandFailed):
                reason = "command_failed"
            else:
                reason = "observation_unavailable"
            state["status"] = "unavailable"
            state["last_error"] = {"reason": reason, "observed_at": datetime.now(tz=UTC).isoformat()}
            counts = state["error_counts"]
            counts[reason] = counts.get(reason, 0) + 1
            if self.notices.get(phase) != ("unavailable", reason):
                logger.warning("Echo consumer lag %s: unavailable (%s)", phase, reason)
                self.notices[phase] = ("unavailable", reason)
            self._record()
            raise
        state["status"] = "caught_up" if sample["lag"] == 0 else "lagging"
        state["last_success"] = sample
        if self.notices.get(phase) != (state["status"], ""):
            logger.info(
                "Echo consumer lag %s: %s (committed=%d, end=%d, lag=%d)",
                phase,
                state["status"],
                sample["committed"],
                sample["end"],
                sample["lag"],
            )
            self.notices[phase] = (state["status"], "")
        self._record()
        return sample

    def summary(self, phase: str) -> str:
        state = self.phases.get(phase, {})
        last = state.get("last_success")
        offsets = (
            f"committed={last['committed']}, end={last['end']}, lag={last['lag']}" if last else "no successful sample"
        )
        error = state.get("last_error", {}).get("reason", "none")
        return (
            f"status={state.get('status', 'unknown')}, {offsets}, "
            f"last_error={error}, attempts={state.get('attempts', 0)}"
        )


def _wait_for_echo_catch_up(diagnostics: _ConsumerLagDiagnostics, *, vm_id: str, timeout: float) -> dict[str, Any]:
    def caught_up() -> dict[str, Any] | None:
        try:
            sample = diagnostics.sample("before")
        except (RuntimeError, CommandFailed, CommandTimedOut):
            return None
        return sample if sample["lag"] == 0 else None

    try:
        return _wait(
            caught_up,
            description="echo consumer catches up before the restart",
            kind=WaitResourceKind.HEARTBEAT,
            resource_id=vm_id,
            timeout=timeout,
            delay=10,
        )
    except StuckState as exc:
        detail = diagnostics.summary("before")
        logger.error("Echo consumer did not catch up before the restart: %s", detail)
        exc.add_note(f"Echo consumer lag: {detail}; observations: {diagnostics.path}")
        raise


def _replacement_pod(k8s: K8sClient, *, old: dict[str, Any]) -> dict[str, Any] | None:
    owner = next(item for item in old["metadata"]["ownerReferences"] if item.get("controller"))
    pods = k8s.list_json(resource="pods", namespace=k8s.namespace)["items"]
    candidates = [
        pod
        for pod in pods
        if pod.get("metadata", {}).get("uid") != old["metadata"]["uid"]
        and (owner.get("kind") != "StrimziPodSet" or pod.get("metadata", {}).get("name") == old["metadata"]["name"])
        and any(
            ref.get("controller") and ref.get("uid") == owner["uid"]
            for ref in pod.get("metadata", {}).get("ownerReferences", [])
        )
        and _ready(pod)
    ]
    if len(candidates) > 1:
        raise RuntimeError("INCONCLUSIVE: more than one replacement pod is ready")
    if not candidates:
        return None
    return candidates[0]


def _first_ready_pod(events: list[dict[str, Any]], old: dict[str, Any]) -> tuple[dict[str, Any], str | None] | None:
    """Return the first owned replacement Ready event, even if it later disappeared."""
    owner = next(ref for ref in old["metadata"]["ownerReferences"] if ref.get("controller"))
    for event in events:
        if event.get("type") == "ERROR":
            raise RuntimeError("INCONCLUSIVE: pod readiness watch reported an error")
        pod = event.get("object", {})
        meta = pod.get("metadata", {})
        if (
            event.get("type") not in ("ADDED", "MODIFIED")
            or not meta.get("uid")
            or meta["uid"] == old["metadata"]["uid"]
        ):
            continue
        if owner.get("kind") == "StrimziPodSet" and meta.get("name") != old["metadata"]["name"]:
            continue
        if not any(ref.get("controller") and ref.get("uid") == owner["uid"] for ref in meta.get("ownerReferences", [])):
            continue
        for condition in pod.get("status", {}).get("conditions", []):
            if condition.get("type") == "Ready" and condition.get("status") == "True":
                return pod, condition.get("lastTransitionTime")
    return None


def _first_deleted_pod(events: list[dict[str, Any]], old: dict[str, Any]) -> dict[str, Any] | None:
    """Return the first deletion observation for the inspected pod UID."""
    for event in events:
        pod = event.get("object", {})
        meta = pod.get("metadata", {})
        if meta.get("uid") == old["metadata"]["uid"] and meta.get("deletionTimestamp"):
            return meta
    return None


class _PodReadinessWatch:
    def __init__(self, events: Callable[[], list[dict[str, Any]]], old: dict[str, Any]) -> None:
        self.events, self.old = events, old

    def first_ready(self) -> tuple[dict[str, Any], str | None] | None:
        return _first_ready_pod(self.events(), self.old)

    def first_deletion(self) -> dict[str, Any] | None:
        return _first_deleted_pod(self.events(), self.old)


@contextmanager
def _watch_pod_readiness(k8s: K8sClient, *, old: dict[str, Any]) -> Iterator[_PodReadinessWatch]:
    """Watch before deletion so a later readiness flap cannot hide first readiness."""
    with tempfile.TemporaryDirectory() as run_dir:
        output = Path(run_dir) / "watch.out"
        errors = Path(run_dir) / "watch.err"
        with output.open("w") as out, errors.open("w") as err:
            proc = subprocess.Popen(
                [
                    *k8s.base_args(),
                    "get",
                    "pods",
                    "-n",
                    k8s.namespace,
                    "--watch",
                    "--output-watch-events",
                    "-o",
                    "json",
                ],
                stdout=out,
                stderr=err,
            )

        def events() -> list[dict[str, Any]]:
            if proc.poll() is not None:
                raise RuntimeError("INCONCLUSIVE: pod readiness watch disconnected")
            content = output.read_text()
            decoder = json.JSONDecoder()
            items: list[dict[str, Any]] = []
            position = 0
            while position < len(content):
                while position < len(content) and content[position].isspace():
                    position += 1
                if position == len(content):
                    break
                try:
                    event, position = decoder.raw_decode(content, position)
                except json.JSONDecodeError:
                    break  # The watch may still be writing its last JSON object.
                if not isinstance(event, dict) or event.get("type") == "ERROR":
                    raise RuntimeError("INCONCLUSIVE: pod readiness watch reported an error")
                items.append(event)
            return items

        try:
            deadline = time.monotonic() + 30
            old_uid = old["metadata"]["uid"]
            while not any(event.get("object", {}).get("metadata", {}).get("uid") == old_uid for event in events()):
                if time.monotonic() >= deadline:
                    raise RuntimeError("INCONCLUSIVE: pod readiness watch did not establish")
                time.sleep(0.2)
            yield _PodReadinessWatch(events, old)
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)


def _record_overlap(
    directory: Path,
    stopping: str,
    deleted: dict[str, Any],
    old_uid: str,
    replacement: dict[str, Any] | None,
    first_ready: str | None,
) -> datetime | None:
    """Require the observed stop to fall strictly inside the pod replacement window."""
    evidence = {
        "vm_stopping": stopping,
        "deleted_pod": {key: deleted.get(key) for key in ("uid", "deletionTimestamp", "deletionGracePeriodSeconds")},
        "replacement": None,
    }
    if replacement is not None:
        evidence["replacement"] = {
            "name": replacement["metadata"]["name"],
            "uid": replacement["metadata"]["uid"],
            "first_ready_at": first_ready,
        }
    (directory / "overlap.json").write_text(json.dumps(evidence))
    try:
        grace = deleted.get("deletionGracePeriodSeconds")
        if deleted.get("uid") != old_uid or isinstance(grace, bool) or not isinstance(grace, int) or grace < 0:
            raise ValueError("missing or invalid deletion metadata")
        # The API server stamps the deletion deadline as request time plus the
        # first recorded grace period; never use the deadline itself as a start.
        deleted_at = parse_time(deleted["deletionTimestamp"]) - timedelta(seconds=grace)
        stopped_at = parse_time(stopping)
        if stopped_at.utcoffset() is None or deleted_at.utcoffset() is None:
            raise ValueError("timestamp lacks timezone")
        if stopped_at <= deleted_at:
            raise AssertionError("INCONCLUSIVE: VM stopping did not follow pod deletion")
        if replacement is None:
            return None
        if not first_ready:
            raise ValueError("missing readiness timestamp")
        ready_at = parse_time(first_ready)
        if ready_at.utcoffset() is None:
            raise ValueError("timestamp lacks timezone")
    except (KeyError, TypeError, ValueError, AttributeError, OverflowError):
        raise RuntimeError(
            "INCONCLUSIVE: pod deletion, VM stopping or readiness evidence is unavailable or invalid"
        ) from None
    # Both are cluster transition timestamps; equal values cannot establish ordering.
    if stopped_at >= ready_at:
        raise AssertionError("INCONCLUSIVE: VM stopping did not precede the replacement's first readiness")
    return ready_at


def _target_restored(k8s: K8sClient, *, old: dict[str, Any]) -> bool:
    pods = k8s.list_json(resource="pods", namespace=k8s.namespace)["items"]
    if any(item.get("metadata", {}).get("uid") == old["metadata"]["uid"] and _ready(item) for item in pods):
        return True
    return _replacement_pod(k8s, old=old) is not None


def _delete_pod(k8s: K8sClient, pod: dict[str, Any], directory: Path) -> str:
    """Delete exactly the inspected UID, even if its name is reused."""
    name, uid = pod["metadata"]["name"], pod["metadata"]["uid"]
    if not re.fullmatch(r"[a-z0-9]([-a-z0-9.]*[a-z0-9])?", name) or not re.fullmatch(
        r"[a-z0-9]([-a-z0-9.]*[a-z0-9])?", k8s.namespace
    ):
        raise ValueError("invalid pod name or namespace")
    options = directory / "delete-options.json"
    options.write_text(json.dumps({"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": uid}}))
    response = json.loads(
        run(*k8s.base_args(), "delete", "--raw", f"/api/v1/namespaces/{k8s.namespace}/pods/{name}", "-f", str(options))
    )
    metadata = response.get("metadata", {})
    if metadata.get("uid") == uid:
        return metadata.get("deletionTimestamp", "")
    return ""


def _restart_and_stop_vm(
    *,
    k8s: K8sClient,
    pod: dict[str, Any],
    directory: Path,
    grpc: GRPCClient,
    vm_id: str,
    hub: K8sClient,
    ci_name: str,
    phases: Callable[[], dict[str, str]],
    deleted_at: Callable[[], str],
    timeout: float,
) -> str:
    """Stage a stop in the CR while the VM still runs, then delete the pod."""
    start = time.monotonic()
    grpc.update_compute_instance_run_strategy(ci_id=vm_id, run_strategy="Halted")
    accepted = time.monotonic()

    def staged() -> bool:
        ci = hub.get_json(resource="computeinstance", name=ci_name)
        if ci.get("status", {}).get("phase") != "Running" or set(phases()) != {"Running"}:
            raise RuntimeError("INCONCLUSIVE: VM stopped before pod deletion could be started")
        return ci.get("spec", {}).get("runStrategy") == "Halted"

    _wait(
        staged,
        description="VM stop staged while running",
        kind=WaitResourceKind.COMPUTE_INSTANCE,
        resource_id=vm_id,
        timeout=min(timeout, 120),
        delay=1,
    )
    staged_at = time.monotonic()
    deletion = _delete_pod(k8s, pod, directory)
    evidence = {
        "vm_stop_request_seconds": accepted - start,
        "vm_stop_staging_seconds": staged_at - accepted,
        "pod_delete_call_seconds": time.monotonic() - staged_at,
        "deletion_timestamp_from_response": bool(deletion),
    }
    try:
        (directory / "coordination.json").write_text(json.dumps(evidence))
    except OSError:
        logger.warning("Unable to write restart coordination evidence")
    if not deletion:
        deletion = _wait(
            deleted_at,
            description="pod deletion timestamp",
            kind=WaitResourceKind.DEPLOYMENT,
            resource_id=pod["metadata"]["name"],
            timeout=30,
        )
    return deletion


def _stopped(grpc: GRPCClient, resource_id: str) -> bool:
    return (
        grpc.get_compute_instance(ci_id=resource_id).get("object", {}).get("status", {}).get("state")
        == "COMPUTE_INSTANCE_STATE_STOPPED"
    )


def _healthy_interval(
    reader: DurableReader, echo: EchoCapture, *, resource_id: str, start: datetime, seconds: float, timeout: float
) -> None:
    """Wait for distinct events covering the requested running duration."""
    observed_since = time.monotonic()

    def covered() -> bool:
        echo.check()
        events = [event for event in reader.applications() if _belongs(event, resource_id)]
        events = [
            event
            for event in events
            if event.get("type") == HEARTBEAT_TYPE and event.get("data", {}).get("meter") == "compute"
        ]
        if len(events) < 3:
            return False
        ends = [parse_time(event["data"]["usage"]["to"]) for event in events]
        return time.monotonic() - observed_since >= seconds and max(ends) >= (
            start + timedelta(seconds=seconds) - CR_STAMP_TOLERANCE
        )

    _wait(
        covered,
        description=f"running usage of {resource_id}",
        kind=WaitResourceKind.HEARTBEAT,
        resource_id=resource_id,
        timeout=timeout,
    )


@pytest.mark.skipif(
    os.environ.get("OSAC_METERING_RESILIENCE_E2E") != "true",
    reason="set OSAC_METERING_RESILIENCE_E2E=true to restart pods",
)
@pytest.mark.parametrize("case", ["kafka", "metering"])
def test_metering_resilience_during_restart(request: pytest.FixtureRequest, case: str) -> None:
    """Restart a verified metering or Kafka pod while a test VM changes state."""
    if os.environ.get("PYTEST_XDIST_WORKER") or any(item.path != request.node.path for item in request.session.items):
        pytest.skip("INCONCLUSIVE: select only this file and run with -n 0")
    missing = [name for name in _REQUIRED if not os.environ.get(name)]
    if missing:
        pytest.skip(f"BLOCKED: missing prerequisites: {', '.join(missing)}")
    kafka = request.config.stash[_KAFKA_OBSERVER_KEY]
    kafka_config = request.config.stash[_KAFKA_CONFIG_KEY]

    cli: OsacCLI = request.getfixturevalue("cli")
    grpc: GRPCClient = request.getfixturevalue("grpc")
    hub: K8sClient = request.getfixturevalue("k8s_hub_client")
    virt: K8sClient = request.getfixturevalue("k8s_virt_client")
    vm_template: str = request.getfixturevalue("vm_template")
    tenant: str = request.getfixturevalue("jwt_tenant")
    directory: Path = request.getfixturevalue("tmp_path")
    logger.info("Metering resilience evidence directory: %s", directory)
    discovery = _discover(hub)
    consumer_lag = KafkaConsumerLag(
        hub=hub,
        namespace=discovery.kafka_namespace,
        cluster=discovery.kafka_cluster,
        brokers=discovery.internal_brokers,
        group=discovery.echo_group,
        config=kafka_config,
    )
    kafka_k8s = K8sClient(
        namespace=discovery.kafka_namespace, kubeconfig=hub.kubeconfig, as_system_admin=hub.as_system_admin
    )
    cluster = discovery.kafka_cluster
    meter_pod, heartbeat = _target(hub, case="metering", name=discovery.metering_pod, cluster=cluster)
    assert heartbeat is not None
    if not cli.default_instance_type or not cli.default_disk_image:
        pytest.fail("BLOCKED: the E2E CLI needs a default instance type and disk image")
    deployment_ids = [
        entry.get("value")
        for container in meter_pod["spec"]["containers"]
        for entry in container.get("env", [])
        if entry.get("name") == "METERING_DEPLOYMENT_ID" and entry.get("value")
    ]
    if len(deployment_ids) != 1:
        pytest.fail("BLOCKED: the metering deployment ID is not directly observable")
    try:
        delivery_delay = int(os.environ["OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS"])
    except ValueError:
        pytest.fail("BLOCKED: OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS must be a nonnegative integer")
    if delivery_delay < 0:
        pytest.fail("BLOCKED: OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS must be a nonnegative integer")
    timeout = max(900.0, heartbeat * 12, delivery_delay + heartbeat * 5)
    if kafka.brokers != discovery.brokers:
        pytest.fail("BLOCKED: the metering Kafka broker address changed after preflight")
    topic, dlq = f"osac.metering.heartbeat.{tenant}", f"osac.metering.dlq.{tenant}"
    lag_diagnostics = _ConsumerLagDiagnostics(consumer_lag, topic, directory)
    source_topic = f"{discovery.event_prefix}{tenant}"
    heartbeat_partition = kafka.verify_topic(topic)
    kafka.verify_topic(dlq)
    kafka.verify_topic(source_topic)
    kafka_name = _broker_name(kafka_k8s, cluster=cluster, leader=heartbeat_partition["leader"])
    kafka_pod, _ = _target(kafka_k8s, case="kafka", name=kafka_name, cluster=cluster)
    match = re.fullmatch(r".+-(\d+)", kafka_name)
    if match is None or int(match.group(1)) != heartbeat_partition["leader"]:
        pytest.fail("BLOCKED: select the broker leading the test tenant's heartbeat topic")
    logger.info(
        "Metering resilience targets: Kafka %s/%s, metering %s/%s",
        discovery.kafka_namespace,
        kafka_name,
        hub.namespace,
        discovery.metering_pod,
    )
    initial = kafka.snapshot(topic)
    dlq_start = _next_offset(kafka.snapshot(dlq))
    start_offset = _next_offset(initial)
    source_start = _next_offset(kafka.source_snapshot(source_topic, last=True))
    (directory / "initial-heartbeats.json").write_text(json.dumps(initial))
    (directory / "targets.json").write_text(
        json.dumps(
            {
                "case": case,
                "kafka": {key: kafka_pod["metadata"].get(key) for key in ("name", "uid", "ownerReferences")},
                "metering": {key: meter_pod["metadata"].get(key) for key in ("name", "uid", "ownerReferences")},
                "heartbeat_seconds": heartbeat,
                "delivery_delay_seconds": delivery_delay,
                "heartbeat_partition": heartbeat_partition,
                "heartbeat_start_offset": start_offset,
                "dlq_start_offset": dlq_start,
                "source_topic": source_topic,
                "source_start_offset": source_start,
            }
        )
    )
    target_k8s, target = (kafka_k8s, kafka_pod) if case == "kafka" else (hub, meter_pod)
    echo = EchoCapture(k8s=hub, url=discovery.adapter_url, directory=directory)
    vm_id: str | None = None
    ci_name: str | None = None
    target_deleted = False
    recovered = False
    vm_delete_requested = False
    vm_cleanup_done = False
    guests: list[dict[str, str]] = []
    snapshot_name = unique_name("e2e-resilience-guest")
    stack.register_guest_snapshot(snapshot_name, guests, identity_file=None)

    def cleanup() -> None:
        try:
            if target_deleted and not recovered:
                _wait(
                    lambda: _target_restored(target_k8s, old=target),
                    description="restore replacement pod before cleanup",
                    kind=WaitResourceKind.DEPLOYMENT,
                    resource_id=target["metadata"]["name"],
                    timeout=timeout,
                )
        finally:
            try:
                if vm_id is not None and not vm_cleanup_done:
                    if not vm_delete_requested:
                        cli.delete_compute_instance(uuid=vm_id)
                    if ci_name is not None:
                        wait_for_deletion(k8s=hub, name=ci_name)
                    wait_for_grpc_removal(grpc=grpc, uuid=vm_id)
            finally:
                stack.unregister_guest_snapshot(snapshot_name)

    request.addfinalizer(cleanup)
    reader = kafka.reader(topic=topic, offset=start_offset, directory=directory)
    with reader.running(), echo.running():
        attachment: dict[str, Any] = request.getfixturevalue("default_network_attachment")
        vm_id = cli.create_compute_instance(
            name=unique_name("e2e-resilience"), template=vm_template, network_attachments=[attachment]
        )
        guest = {"name": vm_id, "cr": "", "vm_namespace": ""}
        guests.append(guest)
        ci_name = wait_for_cr(k8s=hub, uuid=vm_id)
        guest["cr"] = ci_name
        wait_for_provision(k8s=hub, name=ci_name)
        wait_for_running(k8s=hub, name=ci_name)
        ci = hub.get_json(resource="computeinstance", name=ci_name)
        vm_reference = ci["status"]["virtualMachineReference"]
        vm_name, vm_namespace = vm_reference["kubeVirtVirtualMachineName"], vm_reference["namespace"]
        guest["vm_namespace"] = vm_namespace
        _wait(
            lambda: virt.get_vm_printable_status(name=vm_name, vm_namespace=vm_namespace) == "Running",
            description="KubeVirt VM is running",
            kind=WaitResourceKind.VIRTUAL_MACHINE,
            resource_id=vm_name,
            timeout=timeout,
        )

        with (
            hub.watch_phase_transition(resource="computeinstance", name=ci_name) as phases,
            target_k8s.watch_deletion_timestamp(resource="pod", name=target["metadata"]["name"]) as deleted_at,
            _watch_pod_readiness(target_k8s, old=target) as pod_watch,
        ):
            baseline = phases()
            if set(baseline) != {"Running"}:
                raise RuntimeError("INCONCLUSIVE: VM watch did not observe RUNNING")
            running_at = parse_time(baseline["Running"])
            _healthy_interval(reader, echo, resource_id=vm_id, start=running_at, seconds=3 * heartbeat, timeout=timeout)

            lag_before = _wait_for_echo_catch_up(lag_diagnostics, vm_id=vm_id, timeout=timeout)
            (directory / "consumer-lag.json").write_text(json.dumps({"before": lag_before}))
            if set(phases()) != {"Running"}:
                raise RuntimeError("INCONCLUSIVE: VM changed state during the baseline")
            if case == "kafka" and kafka.verify_topic(topic)["leader"] != heartbeat_partition["leader"]:
                raise RuntimeError("INCONCLUSIVE: heartbeat partition leader changed before the restart")
            target_deleted = True
            deletion = _restart_and_stop_vm(
                k8s=target_k8s,
                pod=target,
                directory=directory,
                grpc=grpc,
                vm_id=vm_id,
                hub=hub,
                ci_name=ci_name,
                phases=phases,
                deleted_at=deleted_at,
                timeout=timeout,
            )
            stopping = _wait(
                lambda: phases().get("Stopping"),
                description="VM begins stopping during pod replacement",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            deleted = _wait(
                pod_watch.first_deletion,
                description="pod deletion metadata",
                kind=WaitResourceKind.DEPLOYMENT,
                resource_id=target["metadata"]["name"],
                timeout=30,
            )
            _record_overlap(directory, stopping, deleted, target["metadata"]["uid"], None, None)
            stopped_at = parse_time(stopping)
            observed_ready = pod_watch.first_ready()
            if observed_ready is not None:
                _record_overlap(directory, stopping, deleted, target["metadata"]["uid"], *observed_ready)
            try:
                lag_during: dict[str, Any] = lag_diagnostics.sample(
                    "during", avoid_pod=kafka_name if case == "kafka" else None
                )
            except (RuntimeError, CommandFailed, CommandTimedOut):
                lag_during = {"available": False, "observed_at": datetime.now(tz=UTC).isoformat()}
            (directory / "consumer-lag.json").write_text(json.dumps({"before": lag_before, "during": lag_during}))
            _wait(
                lambda: value if "Stopping" in (value := phases()) and "Stopped" in value else None,
                description="VM stopping and stopped transition stamps",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            _wait(
                lambda: _stopped(grpc, vm_id),
                description="VM stopped in fulfillment",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            _wait(
                lambda: (
                    virt.get_vm_printable_status(name=vm_name, vm_namespace=vm_namespace) == "Stopped"
                    and not virt.get_vmi_json(vmi_namespace=vm_namespace, compute_instance_name=ci_name)
                ),
                description="KubeVirt VM stopped and VMI removed",
                kind=WaitResourceKind.VIRTUAL_MACHINE,
                resource_id=vm_name,
                timeout=timeout,
            )
            initial_phases = phases()
            replacement = _wait(
                lambda: _replacement_pod(target_k8s, old=target),
                description="replacement pod ready",
                kind=WaitResourceKind.DEPLOYMENT,
                resource_id=target["metadata"]["name"],
                timeout=timeout,
            )
            assert replacement is not None
            (directory / "overlap.json").write_text(
                json.dumps(
                    {
                        "vm_stopping": stopping,
                        "deleted_pod": {
                            key: deleted.get(key) for key in ("uid", "deletionTimestamp", "deletionGracePeriodSeconds")
                        },
                        "replacement": {
                            "name": replacement["metadata"]["name"],
                            "uid": replacement["metadata"]["uid"],
                            "first_ready_at": None,
                        },
                    }
                )
            )
            observed_ready = _wait(
                pod_watch.first_ready,
                description="first replacement readiness observation",
                kind=WaitResourceKind.DEPLOYMENT,
                resource_id=replacement["metadata"]["name"],
                timeout=30,
            )
            _record_overlap(directory, stopping, deleted, target["metadata"]["uid"], *observed_ready)
            current_ready = next(item for item in replacement["status"]["conditions"] if item.get("type") == "Ready")
            current_ready_at = current_ready.get("lastTransitionTime")
            if not current_ready_at:
                raise RuntimeError("INCONCLUSIVE: replacement readiness timestamp is unavailable")
            ready_at = parse_time(current_ready_at)
            (directory / "replacement.json").write_text(
                json.dumps(
                    {
                        "name": replacement["metadata"]["name"],
                        "uid": replacement["metadata"]["uid"],
                        "ready_at": current_ready_at,
                    }
                )
            )
        meter_name = replacement["metadata"]["name"] if case == "metering" else meter_pod["metadata"]["name"]

        def services_ready() -> bool:
            try:
                _target(kafka_k8s, case="kafka", name=kafka_pod["metadata"]["name"], cluster=cluster)
                _target(hub, case="metering", name=meter_name, cluster=cluster)
                kafka.verify_topic(topic)
            except (RuntimeError, CommandFailed, CommandTimedOut):
                return False
            return True

        _wait(
            services_ready,
            description="Kafka and metering services recover",
            kind=WaitResourceKind.DEPLOYMENT,
            resource_id=meter_name,
            timeout=timeout,
        )
        recovered = True
        with hub.watch_phase_transition(resource="computeinstance", name=ci_name) as phases:
            if set(phases()) != {"Stopped"}:
                raise RuntimeError("INCONCLUSIVE: VM watch did not observe STOPPED")
            stopped_since = time.monotonic()

            def remains_stopped() -> bool:
                echo.check()
                reader.drain()
                if (
                    set(phases()) != {"Stopped"}
                    or not _stopped(grpc, vm_id)
                    or virt.get_vm_printable_status(name=vm_name, vm_namespace=vm_namespace) != "Stopped"
                    or virt.get_vmi_json(vmi_namespace=vm_namespace, compute_instance_name=ci_name)
                ):
                    raise AssertionError("INCONCLUSIVE: VM did not remain stopped")
                return time.monotonic() - stopped_since >= 2 * heartbeat

            _wait(
                remains_stopped,
                description="VM stays stopped across two heartbeats",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            grpc.update_compute_instance_run_strategy(ci_id=vm_id, run_strategy="Always")
            resumed = _wait(
                lambda: phases().get("Running"),
                description="VM resumed RUNNING",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            wait_for_running(k8s=hub, name=ci_name)
            _wait(
                lambda: (
                    grpc.get_compute_instance(ci_id=vm_id).get("object", {}).get("status", {}).get("state")
                    == "COMPUTE_INSTANCE_STATE_RUNNING"
                ),
                description="VM resumed RUNNING in fulfillment",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            _wait(
                lambda: virt.get_vm_printable_status(name=vm_name, vm_namespace=vm_namespace) == "Running",
                description="KubeVirt VM resumed running",
                kind=WaitResourceKind.VIRTUAL_MACHINE,
                resource_id=vm_name,
                timeout=timeout,
            )
            resumed_at = parse_time(resumed)
            _healthy_interval(reader, echo, resource_id=vm_id, start=resumed_at, seconds=2 * heartbeat, timeout=timeout)
            if "Stopping" in phases():
                raise RuntimeError("INCONCLUSIVE: VM stopped unexpectedly after resuming")
            grpc.update_compute_instance_run_strategy(ci_id=vm_id, run_strategy="Halted")
            final_stopping = _wait(
                lambda: phases().get("Stopping"),
                description="final VM stop",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            _wait(
                lambda: _stopped(grpc, vm_id),
                description="final VM stopped in fulfillment",
                kind=WaitResourceKind.COMPUTE_INSTANCE,
                resource_id=vm_id,
                timeout=timeout,
            )
            _wait(
                lambda: (
                    virt.get_vm_printable_status(name=vm_name, vm_namespace=vm_namespace) == "Stopped"
                    and not virt.get_vmi_json(vmi_namespace=vm_namespace, compute_instance_name=ci_name)
                ),
                description="KubeVirt VM stopped and VMI removed after restart",
                kind=WaitResourceKind.VIRTUAL_MACHINE,
                resource_id=vm_name,
                timeout=timeout,
            )
            resumed_phases = phases()
        final_stop = parse_time(final_stopping)
        spans = [(running_at, stopped_at), (resumed_at, final_stop)]
        delete_requested_at = datetime.now(tz=UTC)
        cli.delete_compute_instance(uuid=vm_id)
        vm_delete_requested = True
        wait_for_deletion(k8s=hub, name=ci_name)
        wait_for_grpc_removal(grpc=grpc, uuid=vm_id)
        vm_cleanup_done = True
        deleted_observed_at = datetime.now(tz=UTC)
        (directory / "lifecycle.json").write_text(
            json.dumps(
                {
                    "running_spans": [[a.isoformat(), b.isoformat()] for a, b in spans],
                    "pod_deletion_deadline": deletion,
                    "pod_ready": ready_at.isoformat(),
                    "vm_name": vm_name,
                    "vm_namespace": vm_namespace,
                    "initial_phases": initial_phases,
                    "resumed_phases": resumed_phases,
                    "vm_delete_requested": delete_requested_at.isoformat(),
                    "vm_delete_observed": deleted_observed_at.isoformat(),
                }
            )
        )

        last_signature: tuple[Any, ...] | None = None
        unchanged_since = time.monotonic()
        last_failure = "no complete usage evidence"
        replay_count = 0
        final_offset = start_offset
        source_count = 0
        lag_final: dict[str, Any] | None = None

        def settled() -> bool:
            nonlocal last_signature, unchanged_since, last_failure, replay_count, final_offset, source_count, lag_final
            echo.check()
            records = kafka.snapshot(topic, offset=start_offset)
            receipts = reader.receipts()
            events = [kafka.payload(record) for record in records]
            source_records = kafka.source_snapshot(source_topic, offset=source_start)
            (directory / "source-events-final.json").write_text(json.dumps(source_records))
            source_key = base64.b64encode(vm_id.encode()).decode("ascii")
            vm_source = [record for record in source_records if record["key_base64"] == source_key]
            source_count = len(vm_source)
            applications = reader.applications()
            echo_events = list(echo.events)
            signature = (
                tuple(event["id"] for event in events if _belongs(event, vm_id)),
                tuple(event["id"] for event in echo_events if _belongs(event, vm_id)),
                tuple(record["offset"] for record in vm_source),
            )
            if signature != last_signature:
                last_signature, unchanged_since = signature, time.monotonic()
            try:
                assert [(record["offset"], kafka.payload(record)) for record in records] == receipts, (
                    "reader has not received every Kafka record"
                )
                assert vm_source, "no source Kafka records carry the VM's resource key"
                _verify_dimensions(
                    events,
                    resource_id=vm_id,
                    tenant=tenant,
                    deployment=deployment_ids[0],
                    image=cli.default_disk_image,
                    instance_type=cli.default_instance_type,
                )
                replay_count = reconcile_usage(
                    events,
                    applications,
                    resource_id=vm_id,
                    tenant=tenant,
                    running_spans=spans,
                    tolerance=CR_STAMP_TOLERANCE,
                )
                reconcile_usage(
                    events,
                    echo_events,
                    resource_id=vm_id,
                    tenant=tenant,
                    running_spans=spans,
                    tolerance=CR_STAMP_TOLERANCE,
                )
                lag_final = lag_diagnostics.sample("after")
                (directory / "consumer-lag.json").write_text(
                    json.dumps({"before": lag_before, "during": lag_during, "after": lag_final})
                )
                assert lag_final["lag"] == 0, "echo consumer group has not caught up"
            except (AssertionError, RuntimeError, CommandFailed, CommandTimedOut) as exc:
                last_failure = str(exc)
                return False
            final_offset = _next_offset(records) if records else start_offset
            (directory / "heartbeats-final.json").write_text(json.dumps(records))
            return time.monotonic() - unchanged_since >= 2 * heartbeat + delivery_delay

        try:
            _wait(
                settled,
                description="complete settled Kafka and billing evidence",
                kind=WaitResourceKind.HEARTBEAT,
                resource_id=vm_id,
                timeout=timeout,
                delay=10,
            )
        except TimeoutError as exc:
            raise E2EFailure(
                Kind.STUCK_STATE, f"usage evidence did not reconcile: {last_failure}", ids={"ComputeInstance": vm_id}
            ) from exc
        echo.finish()
        if not settled():
            raise AssertionError(f"INCONCLUSIVE: event stream changed during final capture: {last_failure}")
        dlq_records = kafka.snapshot(dlq, offset=dlq_start)
        (directory / "dlq-final.json").write_text(json.dumps(dlq_records))
        assert not dlq_records, "the isolated tenant has new dead-lettered events; inspect the saved records"
        (directory / "result.json").write_text(
            json.dumps(
                {
                    "case": case,
                    "tenant": tenant,
                    "resource_id": vm_id,
                    "heartbeat_topic": topic,
                    "source_topic": source_topic,
                    "source_records_for_vm": source_count,
                    "start_offset": start_offset,
                    "end_offset_exclusive": final_offset,
                    "kafka_replays": replay_count,
                    "dlq_records": len(dlq_records),
                    "provider_ledger_verified": False,
                    "case_status": "PASS",
                }
            )
        )
        logger.info("Metering resilience %s: %d Kafka replay(s); evidence: %s", case, replay_count, directory)
