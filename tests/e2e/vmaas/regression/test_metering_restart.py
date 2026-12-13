"""Exercise Kafka and metering restarts on an isolated VMaaS deployment.

Covers OSAC-8987.

Run the two disruptive cases serially, with no other tests selected::

    export KUBECONFIG=/path/to/test-cluster-kubeconfig
    export OSAC_VM_KUBECONFIG="$KUBECONFIG"  # if the hub hosts the VMs
    export OSAC_NAMESPACE=osac
    export OSAC_METERING_RESILIENCE_E2E=true
    export OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS=480
    cd /path/to/osac
    uv run pytest -n 0 -rs tests/e2e/vmaas/regression/test_metering_restart.py

OSAC, Kafka and the metering echo adapter must already be installed and ready.
Enable the adapter on the test deployment with `metering.echoAdapter.enabled=true`.
By default the test creates a temporary KafkaUser and an in-cluster kcat pod,
then removes them at session exit. The kubeconfig must permit managing pods
(including server-side dry-run creation) and KafkaUsers, executing commands in
pods, and reading their Secrets. The cluster
must be able to pull the default kcat image; set OSAC_RESILIENCE_KCAT_IMAGE to
use an accessible mirror. A custom image or local kcat needs librdkafka 2.6.1
or newer for SCRAM authentication with Kafka 4. To use a local kcat and existing
credentials instead, set OSAC_RESILIENCE_KCAT_CONFIG to a readable file; the runner
must be able to reach the Kafka addresses advertised by the brokers.
The test accepts v1 and v2 heartbeat events and records the observed types.
The supplied config must use SASL_SSL/SCRAM-SHA-512 with a CA, and its user
needs read/describe access to the tenant's heartbeat, DLQ and source topics,
plus describe access to the echo adapter's Kafka consumer group.
The Kafka broker image must include jshell and the Kafka Java client libraries;
the test uses them to query only this tenant's committed consumer offset.
The normal VMaaS E2E API, template, image, network and storage fixtures must
also be configured. The VM kubeconfig must allow getting the VM and listing
VMIs in its namespace. The tenant is derived from OSAC_JWT_USERNAME (default:
tenant1_admin, using tenant1). If optionally set, OSAC_RESILIENCE_TENANT must
match that tenant. In normal E2E mode the Keycloak users tenant1_admin,
tenant1_user, tenant2_admin and tenant2_user must already exist, with login
credentials configured for the selected user. The shared fixtures also need
working Keycloak admin credentials; set OSAC_KEYCLOAK_ADMIN_PASSWORD when the
E2E default does not apply. The session fixtures create tenant1 and tenant2 if
needed, configure Keycloak organization memberships, and create OSAC users and
administrator role bindings. These records remain for later runs. The test
waits for OSAC to create the selected tenant's Kafka
topics. It discovers the metering pod, Kafka namespace and cluster, bootstrap
address, partition leader and echo adapter. By default it reads the adapter
through the authenticated Kubernetes service proxy; the kubeconfig must allow
reading the echo Service's proxy. When METERING_ADAPTER_URL is set, it must
identify an OpenShift Route; the test resolves its backing echo Service and
continues to capture through that Service's authenticated proxy. The metering bootstrap
must identify that Strimzi cluster's in-cluster service; the test fails if it
cannot identify a target unambiguously. Run only on a
disposable or otherwise isolated deployment: each case deletes a pod and may
disrupt other tenants. Set OSAC_JWT_USERNAME only for a different E2E fixture user.
The API server, VM controller and pod nodes must have synchronized clocks: the
test compares their recorded transition timestamps to prove the overlap. A tie
can be resolved by an unready Pod snapshot and its continuous watch history.
Set the delivery-delay bound to the test deployment's agreed maximum delay;
the example's 480 seconds is a delay observed in the existing metering tests.
Optional OSAC_RESILIENCE_BROKERS, OSAC_RESILIENCE_KAFKA_NAMESPACE,
OSAC_RESILIENCE_KAFKA_CLUSTER, OSAC_RESILIENCE_KAFKA_POD,
OSAC_RESILIENCE_METERING_POD and METERING_ADAPTER_URL override discovery.
The Kafka namespace and cluster overrides must match the metering deployment.
Any broker override must resolve to that Kafka cluster from the observer.

Each case logs its pytest temporary directory and writes unfiltered Kafka and
echo snapshots, a durable SQLite test reader ledger, restart coordination timings,
and consumer lag observations there, including safe reasons when a lag query fails. Protect those artifacts:
they contain tenant event data. The dedicated reader verifies Kafka delivery
and its own once-only applications; it does not verify a production billing
provider's ledger or invoices. It captures source event bytes and samples the
echo consumer lag before, during and after the fault; it does not decode every
source lifecycle event. Echo snapshots verify observed IDs and payloads, but
cannot prove total deliveries or detect duplicate or conflicting copies evicted
before a snapshot. The test deletes its VM. The E2E session
fixtures create test networking and may temporarily change quota defaults,
which they restore at normal session exit. A pytest pass covers these pipeline
checks only.
"""

from __future__ import annotations

import base64
import json
import logging
import math
import os
import re
import subprocess
import tempfile
import time
from collections.abc import Callable, Iterator
from contextlib import contextmanager, suppress
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from decimal import Decimal, localcontext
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
from tests.e2e.core.metering import CR_STAMP_TOLERANCE, MeteringCollector, parse_time
from tests.e2e.core.metering_resilience import reconcile_usage, validate_heartbeat_type
from tests.e2e.core.metering_resilience_io import (
    ConsumerLagQueryFailed,
    ConsumerLagUnavailable,
    DurableReader,
    EchoCapture,
    KafkaConsumerLag,
    KafkaEvidence,
    KafkaTopicPending,
    ManagedKafkaCredentials,
    resolve_echo_service,
)
from tests.e2e.core.osac_cli import OsacCLI
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState, poll_until, run
from tests.e2e.core.sanitize import sanitize_text
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.networking.vmaas import stack

pytestmark = [pytest.mark.regression, pytest.mark.serial, pytest.mark.metering]

_T = TypeVar("_T")
logger = logging.getLogger(__name__)
_KAFKA_OBSERVER_KEY = pytest.StashKey[KafkaEvidence]()
_KAFKA_CONFIG_KEY = pytest.StashKey[Path | ManagedKafkaCredentials]()
_REQUIRED = ("KUBECONFIG", "OSAC_VM_KUBECONFIG", "OSAC_NAMESPACE", "OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS")


@dataclass(frozen=True)
class _Discovery:
    metering_pod: str
    metering_uid: str
    kafka_namespace: str
    kafka_cluster: str
    brokers: str
    echo_service: str
    event_prefix: str
    internal_brokers: str
    echo_group: str


@dataclass(frozen=True)
class _MeteringExpected:
    uid: str
    brokers: str
    heartbeat: float | None = None
    deployment_id: str | None = None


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
    meter_uid = meter.get("metadata", {}).get("uid")
    if not meter_name or not meter_uid:
        raise RuntimeError("INCONCLUSIVE: metering pod has no name or UID")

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
    service_name = f"{cluster}-kafka-bootstrap"
    service_host = f"{service_name}.{namespace}"
    for address in metering_brokers.split(","):
        host, separator, port = address.strip().rpartition(":")
        if (
            not separator
            or not port.isdecimal()
            or not (
                (namespace == hub.namespace and host == service_name)
                or host == service_host
                or host == f"{service_host}.svc"
                or host.startswith(f"{service_host}.svc.")
            )
        ):
            raise RuntimeError("INCONCLUSIVE: metering brokers do not identify the discovered Kafka cluster")
    brokers = _override("OSAC_RESILIENCE_BROKERS") or metering_brokers

    adapter_url = _override("METERING_ADAPTER_URL")
    echo_service = resolve_echo_service(hub, adapter_url)
    event_prefix = _pod_env(meter, "containers", "metering", "KAFKA_EVENT_TOPIC_PREFIX")
    endpoints = hub.get_json(resource="endpoints", name=echo_service)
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
    echo_brokers = _pod_env(echo_pod, "containers", "echo-adapter", "KAFKA_BROKERS")
    if echo_brokers != metering_brokers:
        raise RuntimeError("INCONCLUSIVE: echo-adapter brokers differ from the metering deployment")
    echo_group = _pod_env(echo_pod, "containers", "echo-adapter", "KAFKA_CONSUMER_GROUP")
    return _Discovery(
        meter_name, meter_uid, namespace, cluster, brokers, echo_service, event_prefix, metering_brokers, echo_group
    )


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


def _revalidate_discovery(hub: K8sClient, expected: _Discovery) -> None:
    """Do not inject a fault after the observed deployment identity changes."""
    if _discover(hub) != expected:
        raise RuntimeError("INCONCLUSIVE: metering or Kafka discovery changed before fault injection")


def _verify_restart_leader(kafka: KafkaEvidence, *, topic: str, cluster_id: str, leader: int, deadline: float) -> None:
    """Recheck the selected heartbeat leader immediately before fault injection."""
    try:
        partition = kafka.verify_topic(topic, expected_cluster_id=cluster_id, deadline=deadline)
    except (CommandFailed, CommandTimedOut, KafkaTopicPending):
        raise RuntimeError("INCONCLUSIVE: Kafka heartbeat leader could not be rechecked") from None
    if partition["leader"] != leader:
        raise RuntimeError("INCONCLUSIVE: heartbeat partition leader changed before the restart")


def _verify_kafka_cluster_ids(
    hub: K8sClient,
    *,
    discovery: _Discovery,
    config: Path | ManagedKafkaCredentials,
    observer: KafkaEvidence,
    topic: str,
    expected_identity: tuple[str, str] | None = None,
) -> tuple[str, str]:
    """Bind every observer and metering endpoint to one stable Kafka resource."""
    kafka = hub.get_json(
        resource="kafka.kafka.strimzi.io", name=discovery.kafka_cluster, namespace=discovery.kafka_namespace
    )
    uid = kafka.get("metadata", {}).get("uid")
    cluster_id = kafka.get("status", {}).get("clusterId")
    if not isinstance(uid, str) or not uid or not isinstance(cluster_id, str) or not cluster_id.strip():
        raise RuntimeError("INCONCLUSIVE: selected Kafka resource has no UID or cluster ID")
    identity = (uid, cluster_id)
    if expected_identity is not None and identity != expected_identity:
        raise RuntimeError("INCONCLUSIVE: Kafka resource identity changed before fault injection")
    meter_addresses = {address.strip() for address in discovery.internal_brokers.split(",")}
    observer_addresses = {address.strip() for address in discovery.brokers.split(",")}
    if not meter_addresses or not observer_addresses or "" in meter_addresses | observer_addresses:
        raise RuntimeError("INCONCLUSIVE: Kafka bootstrap address is missing")
    for address in sorted(meter_addresses):
        query = KafkaConsumerLag(
            hub=hub,
            namespace=discovery.kafka_namespace,
            cluster=discovery.kafka_cluster,
            brokers=address,
            group=discovery.echo_group,
            config=config,
        )
        if query.cluster_id() != cluster_id:
            raise RuntimeError("INCONCLUSIVE: metering bootstrap endpoint belongs to a different Kafka cluster")
    for address in sorted(observer_addresses):
        if observer.cluster_id(topic, brokers=address) != cluster_id:
            raise RuntimeError("INCONCLUSIVE: observer bootstrap endpoint belongs to a different Kafka cluster")
    return identity


def _duration_seconds(value: str) -> float:
    """Parse the Go duration used by the metering chart."""
    units = {
        "ns": 1,
        "us": 1_000,
        "µs": 1_000,
        "μs": 1_000,
        "ms": 1_000_000,
        "s": 10**9,
        "m": 60 * 10**9,
        "h": 3600 * 10**9,
    }
    positive = value.removeprefix("+")
    pieces = re.findall(r"([0-9]+(?:\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h)", positive)
    if not pieces or "".join(number + unit for number, unit in pieces) != positive:
        raise ValueError(f"INCONCLUSIVE: unsupported heartbeat interval {value!r}")
    # time.ParseDuration truncates each fractional component to nanoseconds.
    with localcontext() as context:
        context.prec = max(len(value) + 20, 28)
        nanoseconds = sum(int(Decimal(number) * units[unit]) for number, unit in pieces)
    if nanoseconds <= 0 or nanoseconds > 2**63 - 1:
        raise ValueError("INCONCLUSIVE: heartbeat interval must be positive and within the Go duration range")
    return nanoseconds / 1e9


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


class _MeteringNotReady(RuntimeError):
    """A correctly configured metering target has not reached readiness yet."""


class _WaitDeadlineReached(TimeoutError):
    """There is no time left to start another bounded read."""


def _read_k8s_json(
    k8s: K8sClient,
    *,
    resource: str,
    name: str | None = None,
    deadline: float | None = None,
    field_selector: str | None = None,
) -> dict[str, Any]:
    """Read one Kubernetes object or list within the remaining wait budget."""
    if name is not None and field_selector is not None:
        raise ValueError("a named Kubernetes read cannot use a field selector")
    if deadline is None and field_selector is None:
        if name is None:
            return k8s.list_json(resource=resource, namespace=k8s.namespace)
        return k8s.get_json(resource=resource, name=name)
    remaining = 300 if deadline is None else math.floor(deadline - time.monotonic())
    if remaining < 1:
        raise _WaitDeadlineReached("deadline reached before Kubernetes read")
    return json.loads(
        run(
            *k8s.base_args(),
            "get",
            resource,
            *((name,) if name is not None else ()),
            "-n",
            k8s.namespace,
            *((f"--field-selector={field_selector}",) if field_selector is not None else ()),
            "-o",
            "json",
            timeout=min(15, remaining),
        )
    )


def _metering_deployment_id(pod: dict[str, Any]) -> str:
    values = [
        entry.get("value")
        for container in pod["spec"]["containers"]
        for entry in container.get("env", [])
        if entry.get("name") == "METERING_DEPLOYMENT_ID" and entry.get("value")
    ]
    if len(values) != 1:
        raise RuntimeError("BLOCKED: the metering deployment ID is not directly observable")
    return values[0]


def _target(
    k8s: K8sClient,
    *,
    case: str,
    name: str,
    cluster: str,
    expected: _MeteringExpected | None = None,
    deadline: float | None = None,
) -> tuple[dict[str, Any], float | None]:
    """Check the exact target's owner and readiness before any fault injection."""

    def get_json(*, resource: str, name: str) -> dict[str, Any]:
        try:
            return _read_k8s_json(k8s, resource=resource, name=name, deadline=deadline)
        except _WaitDeadlineReached:
            raise _MeteringNotReady(f"INCONCLUSIVE: deadline reached before reading {resource} {name}") from None
        except CommandTimedOut:
            if deadline is not None and time.monotonic() >= deadline:
                raise _MeteringNotReady(f"INCONCLUSIVE: deadline reached while reading {resource} {name}") from None
            raise

    pod = get_json(resource="pod", name=name)
    if not pod.get("metadata", {}).get("uid"):
        raise RuntimeError(f"INCONCLUSIVE: selected {case} pod has no UID")
    if expected is not None and pod["metadata"]["uid"] != expected.uid:
        raise RuntimeError("INCONCLUSIVE: selected metering pod changed after discovery")
    if pod["metadata"].get("deletionTimestamp"):
        raise RuntimeError(f"INCONCLUSIVE: selected {case} pod is terminating")
    labels = pod["metadata"].get("labels", {})
    if case == "kafka":
        if not _ready(pod):
            raise RuntimeError("INCONCLUSIVE: selected kafka pod is not ready")
        _controller(pod, "StrimziPodSet")
        pool_name = labels.get("strimzi.io/pool-name")
        if labels.get("strimzi.io/cluster") != cluster or not pool_name:
            raise RuntimeError("INCONCLUSIVE: selected pod is not in the requested Kafka cluster and node pool")
        pool = get_json(resource="kafkanodepool.kafka.strimzi.io", name=pool_name)
        if pool.get("metadata", {}).get("labels", {}).get("strimzi.io/cluster") != cluster or "broker" not in pool.get(
            "spec", {}
        ).get("roles", []):
            raise RuntimeError("INCONCLUSIVE: selected Kafka node pool does not have the broker role")
        kafka = get_json(resource="kafka.kafka.strimzi.io", name=cluster)
        if not any(
            c.get("type") == "Ready" and c.get("status") == "True"
            for c in kafka.get("status", {}).get("conditions", [])
        ):
            raise RuntimeError("INCONCLUSIVE: Kafka cluster is not ready")
        return pod, None

    if labels.get("app.kubernetes.io/component") != "metering":
        raise RuntimeError("INCONCLUSIVE: selected pod is not the metering service")
    replica_owner = _controller(pod, "ReplicaSet")
    replica_set = get_json(resource="replicaset", name=replica_owner["name"])
    if replica_set["metadata"]["uid"] != replica_owner["uid"]:
        raise RuntimeError("INCONCLUSIVE: metering ReplicaSet changed")
    deployment_owner = _controller(replica_set, "Deployment")
    deployment = get_json(resource="deployment", name=deployment_owner["name"])
    status = deployment.get("status", {})
    if deployment["metadata"]["uid"] != deployment_owner["uid"]:
        raise RuntimeError("INCONCLUSIVE: metering Deployment changed")
    if deployment["spec"].get("replicas", 1) != 1:
        raise RuntimeError("INCONCLUSIVE: metering must have one replica")
    ready_replicas = status.get("readyReplicas", 0)
    if not isinstance(ready_replicas, int) or ready_replicas not in (0, 1):
        raise RuntimeError("INCONCLUSIVE: metering has an unexpected number of ready replicas")
    generation = deployment["metadata"].get("generation")
    observed_generation = status.get("observedGeneration", 0)
    if (
        not isinstance(generation, int)
        or not isinstance(observed_generation, int)
        or min(generation, observed_generation) < 0
    ):
        raise RuntimeError("INCONCLUSIVE: metering Deployment generation is invalid")
    env = [
        entry
        for container in pod["spec"]["containers"]
        for entry in container.get("env", [])
        if entry.get("name") == "HEARTBEAT_INTERVAL"
    ]
    if len(env) != 1 or not env[0].get("value"):
        raise RuntimeError("INCONCLUSIVE: heartbeat interval is not directly observable")
    heartbeat = _duration_seconds(env[0]["value"])
    deployment_id = _metering_deployment_id(pod)
    if expected is not None:
        if _pod_env(pod, "containers", "metering", "KAFKA_BROKERS") != expected.brokers:
            raise RuntimeError("INCONCLUSIVE: metering Kafka brokers changed after discovery")
        if expected.heartbeat is not None and heartbeat != expected.heartbeat:
            raise RuntimeError("INCONCLUSIVE: metering heartbeat interval changed after preflight")
        if expected.deployment_id is not None and deployment_id != expected.deployment_id:
            raise RuntimeError("INCONCLUSIVE: metering deployment ID changed after preflight")
    if not _ready(pod):
        raise _MeteringNotReady(f"INCONCLUSIVE: selected metering pod {name} is not ready")
    if ready_replicas != 1 or observed_generation < generation:
        raise _MeteringNotReady("INCONCLUSIVE: metering Deployment has not reached one ready replica")
    return pod, heartbeat


def _belongs(event: dict[str, Any], resource_id: str) -> bool:
    data = event.get("data")
    return event.get("osacresourceid") == resource_id or (
        isinstance(data, dict) and data.get("resource_id") == resource_id
    )


def _check_echo_baseline(events: list[dict[str, Any]], *, resource_id: str) -> None:
    assert not any(_belongs(event, resource_id) for event in events), (
        "INCONCLUSIVE: the new VM already appears in the echo baseline"
    )


def _distinct_echo_deliveries(events: list[dict[str, Any]], *, resource_id: str) -> list[dict[str, Any]]:
    """Validate the payload of each observed echo event ID."""
    deliveries: dict[str, dict[str, Any]] = {}
    for event in events:
        if not _belongs(event, resource_id):
            continue
        event_id = event.get("id")
        assert isinstance(event_id, str) and event_id, "echo delivery has no event ID"
        if event_id in deliveries:
            assert deliveries[event_id] == event, f"echo redelivery {event_id} has conflicting contents"
        else:
            deliveries[event_id] = event
    return list(deliveries.values())


def _check_snapshot_lag(lag: dict[str, Any], *, end_offset: int) -> None:
    assert lag["lag"] == 0, "echo consumer group has not caught up"
    assert lag["end"] == end_offset, "Kafka end offset differs from the reconciled snapshot"


class _SettlementWindow:
    """Track changes and reserve a full quiet period after evidence arrives."""

    def __init__(self, quiet_period: float) -> None:
        self.quiet_period = quiet_period
        self.signature: tuple[Any, ...] | None = None
        self.unchanged_since = time.monotonic()

    def observe(self, signature: tuple[Any, ...]) -> None:
        if signature != self.signature:
            self.signature, self.unchanged_since = signature, time.monotonic()

    def is_quiet(self) -> bool:
        return time.monotonic() - self.unchanged_since >= self.quiet_period

    def wait(self, predicate: Callable[[], bool], *, vm_id: str, timeout: float) -> None:
        _wait(
            predicate,
            description="complete settled Kafka and billing evidence",
            kind=WaitResourceKind.HEARTBEAT,
            resource_id=vm_id,
            timeout=timeout + self.quiet_period,
            delay=10,
        )


def _verify_dimensions(
    events: list[dict[str, Any]], *, resource_id: str, tenant: str, deployment: str, image: str, instance_type: str
) -> None:
    typed = False
    for event in events:
        if not _belongs(event, resource_id):
            continue
        event_type = validate_heartbeat_type(event)
        MeteringCollector._validate_structure(
            event, resource_id, expect_no_project=True, expected_tenant=tenant, expected_type=event_type
        )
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
    started = time.monotonic()
    deadline = started + max(0.0, timeout)
    called = False

    def before_deadline() -> _T:
        nonlocal called
        if called and time.monotonic() >= deadline:
            raise StuckState(description, "deadline reached", time.monotonic() - started)
        called = True
        value = fn()
        # An in-flight predicate retains its own command timeout; never start
        # another one after the shared wait deadline has passed.
        if timeout > 0 and time.monotonic() > deadline:
            raise StuckState(description, "deadline reached", time.monotonic() - started)
        return value

    try:
        return poll_until(
            fn=before_deadline,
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


def _wait_until_ready(
    check: Callable[[float], _T],
    *,
    timeout: float,
    description: str,
    failure: str,
    pending: str,
    retry_on: type[Exception],
    ids: dict[str, str],
    delay: float = 10,
) -> _T:
    """Retry a specific readiness condition until its monotonic deadline.

    A check already in progress keeps its own command timeouts and may finish
    after the deadline; no further checks are started in that case.
    """
    started = time.monotonic()
    deadline = started + max(0.0, timeout)
    last_logged = started
    description = sanitize_text(description)
    logger.info("Waiting for %s...", description)
    while time.monotonic() < deadline:
        try:
            result = check(deadline)
        except retry_on as exc:
            pending = sanitize_text(str(exc))
        else:
            if time.monotonic() <= deadline:
                logger.info("Done waiting for %s after %.0fs", description, time.monotonic() - started)
                return result
            pending = "readiness checks finished after the deadline"

        now = time.monotonic()
        if now >= deadline:
            break
        if now - last_logged >= 30:
            logger.info("Still waiting for %s (%.0fs elapsed)", description, now - started)
            last_logged = now
        time.sleep(min(delay, deadline - now))

    raise E2EFailure(Kind.STUCK_STATE, f"{failure}: {pending}", ids=ids)


def _wait_for_topics(
    kafka: KafkaEvidence, *, topics: tuple[str, ...], tenant: str, timeout: float
) -> dict[str, dict[str, Any]]:
    """Wait for all tenant topics using one deadline for every metadata read."""

    def check(deadline: float) -> dict[str, dict[str, Any]]:
        partitions: dict[str, dict[str, Any]] = {}
        first_pending: KafkaTopicPending | None = None
        for topic in topics:
            if time.monotonic() >= deadline:
                raise first_pending or KafkaTopicPending(topic, "was not checked before the deadline")
            try:
                partitions[topic] = kafka.verify_topic(topic, deadline=deadline)
            except KafkaTopicPending as exc:
                if first_pending is None:
                    first_pending = exc
            except CommandTimedOut:
                if first_pending is None:
                    first_pending = KafkaTopicPending(topic, "metadata read timed out")
        if first_pending is not None:
            raise first_pending
        if not partitions:
            raise KafkaTopicPending("<none>", "metadata is unavailable")
        return partitions

    return _wait_until_ready(
        check,
        timeout=timeout,
        description=f"OSAC creates Kafka topics for {tenant}",
        failure="Tenant Kafka topics did not become ready",
        pending="no topic metadata",
        retry_on=KafkaTopicPending,
        ids={"Tenant": tenant},
    )


def _wait_for_metering_target(
    k8s: K8sClient, *, name: str, cluster: str, expected: _MeteringExpected, timeout: float
) -> tuple[dict[str, Any], float | None]:
    return _wait_until_ready(
        lambda deadline: _target(
            k8s, case="metering", name=name, cluster=cluster, expected=expected, deadline=deadline
        ),
        timeout=timeout,
        description=f"metering pod {name} becomes ready",
        failure="Metering target did not become ready",
        pending="no readiness check completed",
        retry_on=_MeteringNotReady,
        ids={"Pod": name},
    )


class _ServicesNotReady(RuntimeError):
    """The Kafka and metering services have not yet recovered."""


def _wait_for_services_recovery(
    *,
    kafka_k8s: K8sClient,
    hub: K8sClient,
    kafka: KafkaEvidence,
    cluster: str,
    kafka_name: str,
    meter_name: str,
    topic: str,
    expected_cluster_id: str,
    timeout: float,
) -> None:
    def check(deadline: float) -> bool:
        try:
            _target(kafka_k8s, case="kafka", name=kafka_name, cluster=cluster, deadline=deadline)
            _target(hub, case="metering", name=meter_name, cluster=cluster, deadline=deadline)
            kafka.verify_topic(topic, expected_cluster_id=expected_cluster_id, deadline=deadline)
        except (RuntimeError, CommandFailed, CommandTimedOut):
            raise _ServicesNotReady("Kafka, metering or the heartbeat topic is not ready") from None
        return True

    _wait_until_ready(
        check,
        timeout=timeout,
        description="Kafka and metering services recover",
        failure="Kafka and metering services did not recover",
        pending="no recovery check completed",
        retry_on=_ServicesNotReady,
        ids={WaitResourceKind.DEPLOYMENT.value: meter_name},
    )


def _prepare_network_and_topics(
    request: pytest.FixtureRequest, kafka: KafkaEvidence, *, topics: tuple[str, ...], tenant: str, timeout: float
) -> tuple[dict[str, Any], dict[str, dict[str, Any]]]:
    # Creating the session network emits tenant events even if the tenant
    # already exists but its Kafka topics have not yet been initialized.
    attachment: dict[str, Any] = request.getfixturevalue("default_network_attachment")
    return attachment, _wait_for_topics(kafka, topics=topics, tenant=tenant, timeout=timeout)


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


class _ReplacementNotReady(RuntimeError):
    """The inspected pod does not yet have a ready replacement."""


def _pods_for_replacement(k8s: K8sClient, *, deadline: float | None = None) -> list[dict[str, Any]]:
    try:
        return _read_k8s_json(k8s, resource="pods", deadline=deadline)["items"]
    except _WaitDeadlineReached:
        raise _ReplacementNotReady("deadline reached before listing replacement pods") from None
    except CommandTimedOut:
        raise _ReplacementNotReady("timed out listing replacement pods") from None


def _ready_replacement(pods: list[dict[str, Any]], *, old: dict[str, Any]) -> dict[str, Any] | None:
    owner = next(item for item in old["metadata"]["ownerReferences"] if item.get("controller"))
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


def _replacement_pod(k8s: K8sClient, *, old: dict[str, Any], deadline: float | None = None) -> dict[str, Any] | None:
    return _ready_replacement(_pods_for_replacement(k8s, deadline=deadline), old=old)


def _wait_for_replacement(k8s: K8sClient, *, old: dict[str, Any], timeout: float) -> dict[str, Any]:
    """Bound replacement pod reads and retries by the same deadline."""

    def check(deadline: float) -> dict[str, Any]:
        pod = _replacement_pod(k8s, old=old, deadline=deadline)
        if pod is None:
            raise _ReplacementNotReady("no replacement pod is ready")
        return pod

    name = old["metadata"]["name"]
    return _wait_until_ready(
        check,
        timeout=timeout,
        description="replacement pod ready",
        failure="Replacement pod did not become ready",
        pending="no readiness check completed",
        retry_on=_ReplacementNotReady,
        ids={"Pod": name},
    )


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


def _replacement_identity(old: dict[str, Any]) -> tuple[str, str, dict[str, Any]] | None:
    try:
        old_meta = old["metadata"]
        old_uid, old_name = old_meta["uid"], old_meta["name"]
        owners = [ref for ref in old_meta["ownerReferences"] if ref.get("controller")]
        if (
            len(owners) != 1
            or not isinstance(old_uid, str)
            or not old_uid
            or not isinstance(old_name, str)
            or not old_name
            or not isinstance(owners[0].get("uid"), str)
            or not owners[0]["uid"]
            or owners[0].get("kind") not in ("StrimziPodSet", "ReplicaSet")
        ):
            return None
        return old_uid, old_name, owners[0]
    except (KeyError, TypeError, AttributeError):
        return None


def _is_owned_replacement(pod: dict[str, Any], identity: tuple[str, str, dict[str, Any]]) -> bool:
    old_uid, old_name, owner = identity
    metadata = pod.get("metadata", {})
    if not isinstance(metadata, dict) or metadata.get("uid") == old_uid:
        return False
    if owner.get("kind") == "StrimziPodSet" and metadata.get("name") != old_name:
        return False
    refs = metadata.get("ownerReferences", [])
    return isinstance(refs, list) and any(
        isinstance(ref, dict) and ref.get("controller") and ref.get("uid") == owner["uid"] for ref in refs
    )


def _pod_ready_status(pod: dict[str, Any]) -> str | None:
    status = pod.get("status", {})
    if not isinstance(status, dict) or not isinstance(status.get("conditions", []), list):
        return "invalid"
    conditions = status.get("conditions", [])
    if any(not isinstance(condition, dict) for condition in conditions):
        return "invalid"
    ready = [condition.get("status") for condition in conditions if condition.get("type") == "Ready"]
    if len(ready) > 1 or (ready and ready[0] not in ("True", "False", "Unknown")):
        return "invalid"
    return ready[0] if ready else None


def _has_one_controller(pod: dict[str, Any], owner: dict[str, Any]) -> bool:
    refs = pod["metadata"].get("ownerReferences", [])
    if not isinstance(refs, list) or any(not isinstance(ref, dict) for ref in refs):
        return False
    controllers = [ref for ref in refs if ref.get("controller")]
    return len(controllers) == 1 and controllers[0].get("uid") == owner["uid"]


def _snapshot_replacements(
    snapshot: dict[str, Any] | None, identity: tuple[str, str, dict[str, Any]]
) -> list[dict[str, Any]] | None:
    if not isinstance(snapshot, dict) or not isinstance(snapshot.get("items"), list):
        return None
    if any(not isinstance(pod, dict) or not isinstance(pod.get("metadata"), dict) for pod in snapshot["items"]):
        return None
    return [pod for pod in snapshot["items"] if _is_owned_replacement(pod, identity)]


def _snapshot_replacement_pending(snapshot: dict[str, Any] | None, *, old: dict[str, Any]) -> bool:
    """Retry only for an absent replacement or one whose readiness is pending."""
    identity = _replacement_identity(old)
    if identity is None:
        return False
    candidates = _snapshot_replacements(snapshot, identity)
    if candidates is None or len(candidates) > 1:
        return False
    if not candidates:
        return True
    pod = candidates[0]
    metadata = pod["metadata"]
    if (
        metadata.get("deletionTimestamp")
        or not _has_one_controller(pod, identity[2])
        or any(
            not isinstance(metadata.get(key), str) or not metadata[key] for key in ("name", "uid", "resourceVersion")
        )
    ):
        return False
    return _pod_ready_status(pod) in (None, "Unknown")


def _tied_readiness_proof(
    events: list[dict[str, Any]], *, old: dict[str, Any], snapshot: dict[str, Any] | None, first_ready: dict[str, Any]
) -> dict[str, Any] | None:
    """Prove a same-second tie using an unready, post-stop Pod LIST snapshot.

    The LIST is taken after the stop was observed. Its exact Pod resourceVersion
    fences the uninterrupted, pre-established Pod watch; resourceVersions are
    opaque and are compared only for equality.
    """
    if (
        not isinstance(events, list)
        or not isinstance(first_ready, dict)
        or not isinstance(first_ready.get("metadata"), dict)
    ):
        return None
    identity = _replacement_identity(old)
    if identity is None:
        return None
    old_uid, _old_name, owner = identity
    candidates = _snapshot_replacements(snapshot, identity)
    if candidates is None:
        return None
    candidates = [pod for pod in candidates if not pod["metadata"].get("deletionTimestamp")]
    if (
        len(candidates) != 1
        or _pod_ready_status(candidates[0]) != "False"
        or not _has_one_controller(candidates[0], owner)
    ):
        return None
    metadata = candidates[0]["metadata"]
    uid, version = metadata.get("uid"), metadata.get("resourceVersion")
    if (
        not isinstance(uid, str)
        or not uid
        or not isinstance(metadata.get("name"), str)
        or not metadata["name"]
        or not isinstance(version, str)
        or not version
        or first_ready.get("metadata", {}).get("uid") != uid
    ):
        return None

    seen: set[str] = set()
    deleted_uids: set[str] = set()
    deleted_index = added_index = snapshot_index = ready_index = None
    first_ready_uid: str | None = None
    for index, event in enumerate(events):
        if not isinstance(event, dict):
            return None
        event_type, pod = event.get("type"), event.get("object")
        if event_type == "BOOKMARK":
            continue
        if event_type not in ("ADDED", "MODIFIED", "DELETED") or not isinstance(pod, dict):
            return None
        meta = pod.get("metadata")
        if not isinstance(meta, dict) or not isinstance(meta.get("uid"), str) or not meta["uid"]:
            return None
        event_uid = meta["uid"]
        if event_uid in deleted_uids:
            return None
        if event_type == "ADDED":
            if event_uid in seen:  # A relist would lose the continuity needed for this proof.
                return None
            seen.add(event_uid)
            if event_uid == old_uid and meta.get("deletionTimestamp"):
                return None
        elif event_uid not in seen:
            return None
        if event_type == "DELETED":
            deleted_uids.add(event_uid)
        if event_uid == old_uid and meta.get("deletionTimestamp") and deleted_index is None:
            deleted_index = index
        if event_uid == uid and not _is_owned_replacement(pod, identity):
            return None
        if not _is_owned_replacement(pod, identity):
            continue
        if _pod_ready_status(pod) == "invalid" or not _has_one_controller(pod, owner):
            return None
        if event_uid == uid and event_type == "ADDED":
            added_index = index
        if event_uid == uid and meta.get("resourceVersion") == version:
            if (
                snapshot_index is not None
                or event_type not in ("ADDED", "MODIFIED")
                or meta.get("deletionTimestamp")
                or _pod_ready_status(pod) != "False"
            ):
                return None
            snapshot_index = index
        if event_type in ("ADDED", "MODIFIED") and _pod_ready_status(pod) == "True" and ready_index is None:
            ready_index, first_ready_uid = index, event_uid

    if (
        deleted_index is None
        or added_index is None
        or snapshot_index is None
        or ready_index is None
        or not (deleted_index < added_index <= snapshot_index < ready_index)
        or first_ready_uid != uid
    ):
        return None
    return {
        "method": "post_stop_unready_pod_watch",
        "replacement_uid": uid,
        "snapshot_resource_version": version,
        "deletion_index": deleted_index,
        "added_index": added_index,
        "snapshot_index": snapshot_index,
        "first_ready_index": ready_index,
    }


class _PodReadinessWatch:
    def __init__(self, events: Callable[[], list[dict[str, Any]]], old: dict[str, Any]) -> None:
        self.events, self.old = events, old

    def first_ready(self) -> tuple[dict[str, Any], str | None] | None:
        return _first_ready_pod(self.events(), self.old)

    def first_deletion(self) -> dict[str, Any] | None:
        return _first_deleted_pod(self.events(), self.old)

    def tied_readiness_proof(
        self, snapshot: dict[str, Any] | None, first_ready: dict[str, Any]
    ) -> dict[str, Any] | None:
        return _tied_readiness_proof(self.events(), old=self.old, snapshot=snapshot, first_ready=first_ready)


@contextmanager
def _watch_pod_readiness(k8s: K8sClient, *, old: dict[str, Any]) -> Iterator[_PodReadinessWatch]:
    """Watch before deletion so a later readiness flap cannot hide first readiness.

    This relies on kubectl ending an interrupted watch instead of silently relisting.
    """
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
    *,
    stop_phase: str = "Stopping",
    tie_proof: dict[str, Any] | None = None,
) -> datetime | None:
    """Require the observed stop transition inside the pod replacement window."""
    evidence = {
        "vm_stopping": stopping,
        "vm_stop_phase": stop_phase,
        "deleted_pod": {key: deleted.get(key) for key in ("uid", "deletionTimestamp", "deletionGracePeriodSeconds")},
        "replacement": None,
        "order_proof": None,
        "tie_proof": tie_proof,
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
    # Equal whole-second timestamps need an independent, causal watch fence.
    if stopped_at >= ready_at:
        valid_proof = False
        if stopped_at == ready_at and isinstance(tie_proof, dict):
            indices = [
                tie_proof.get(key) for key in ("deletion_index", "added_index", "snapshot_index", "first_ready_index")
            ]
            version = tie_proof.get("snapshot_resource_version")
            valid_proof = (
                tie_proof.get("method") == "post_stop_unready_pod_watch"
                and tie_proof.get("replacement_uid") == replacement["metadata"]["uid"]
                and isinstance(version, str)
                and bool(version)
                and all(isinstance(index, int) and not isinstance(index, bool) and index >= 0 for index in indices)
                and indices[0] < indices[1] <= indices[2] < indices[3]
            )
        if not valid_proof:
            if stopped_at == ready_at:
                raise AssertionError(
                    "INCONCLUSIVE: VM stop and replacement readiness share a timestamp; "
                    "the pod watch did not prove their order"
                )
            raise AssertionError("INCONCLUSIVE: VM stopping did not precede the replacement's first readiness")
    evidence["order_proof"] = "transition_timestamps" if stopped_at < ready_at else "post_stop_unready_pod_watch"
    (directory / "overlap.json").write_text(json.dumps(evidence))
    return ready_at


def _target_restored(k8s: K8sClient, *, old: dict[str, Any], deadline: float | None = None) -> bool:
    pods = _pods_for_replacement(k8s, deadline=deadline)
    if any(item.get("metadata", {}).get("uid") == old["metadata"]["uid"] and _ready(item) for item in pods):
        return True
    return _ready_replacement(pods, old=old) is not None


def _wait_for_target_restored(k8s: K8sClient, *, old: dict[str, Any], timeout: float) -> None:
    """Keep cleanup's pod reads within the same restoration deadline."""

    def check(deadline: float) -> bool:
        if not _target_restored(k8s, old=old, deadline=deadline):
            raise _ReplacementNotReady("neither the original pod nor its replacement is ready")
        return True

    name = old["metadata"]["name"]
    _wait_until_ready(
        check,
        timeout=timeout,
        description="restore replacement pod before cleanup",
        failure="Replacement pod was not restored before cleanup",
        pending="no readiness check completed",
        retry_on=_ReplacementNotReady,
        ids={WaitResourceKind.DEPLOYMENT.value: name},
    )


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


class _StopNotStaged(RuntimeError):
    """The VM stop request has not yet reached its ComputeInstance."""


@dataclass(frozen=True)
class _VMIdentity:
    vm_uid: str
    vmi_uid: str


def _read_vm_progress(
    vm_k8s: K8sClient, *, vm_name: str, expected: _VMIdentity | None, deadline: float
) -> tuple[_VMIdentity, str]:
    """Read the exact VM and its sole owned running VMI within one deadline."""
    if not isinstance(vm_name, str) or not re.fullmatch(r"[a-z0-9]([-a-z0-9.]*[a-z0-9])?", vm_name):
        raise RuntimeError("INCONCLUSIVE: VM name is invalid")
    try:
        vm = _read_k8s_json(vm_k8s, resource="virtualmachine", name=vm_name, deadline=deadline)
        instances = _read_k8s_json(
            vm_k8s, resource="virtualmachineinstances", deadline=deadline, field_selector=f"metadata.name={vm_name}"
        )
    except _WaitDeadlineReached:
        raise
    except (CommandFailed, CommandTimedOut, OSError, ValueError):
        raise RuntimeError("INCONCLUSIVE: VM or VMI state could not be read") from None
    if not isinstance(vm, dict) or not isinstance(instances, dict) or not isinstance(instances.get("items"), list):
        raise RuntimeError("INCONCLUSIVE: VM or VMI state is unavailable")
    metadata, status = vm.get("metadata"), vm.get("status")
    if not isinstance(metadata, dict) or not isinstance(status, dict):
        raise RuntimeError("INCONCLUSIVE: VM state is unavailable")
    vm_uid = metadata.get("uid")
    if (
        metadata.get("name") != vm_name
        or metadata.get("namespace") != vm_k8s.namespace
        or not isinstance(vm_uid, str)
        or not vm_uid
        or metadata.get("deletionTimestamp")
        or status.get("printableStatus") != "Running"
    ):
        raise RuntimeError("INCONCLUSIVE: expected VM is not running or has changed")
    if len(instances["items"]) != 1:
        raise RuntimeError("INCONCLUSIVE: expected VM does not have one owned VMI")
    vmi = instances["items"][0]
    if not isinstance(vmi, dict) or not isinstance(vmi.get("metadata"), dict):
        raise RuntimeError("INCONCLUSIVE: VMI list is invalid")
    vmi_meta, vmi_status = vmi["metadata"], vmi.get("status")
    refs = vmi_meta.get("ownerReferences", [])
    if not isinstance(refs, list) or any(not isinstance(ref, dict) for ref in refs):
        raise RuntimeError("INCONCLUSIVE: VMI ownership is invalid")
    vmi_uid = vmi_meta.get("uid")
    controllers = [ref for ref in refs if ref.get("controller")]
    if (
        vmi_meta.get("namespace") != vm_k8s.namespace
        or vmi_meta.get("name") != vm_name
        or not isinstance(vmi_uid, str)
        or not vmi_uid
        or len(controllers) != 1
        or controllers[0].get("name") != vm_name
        or controllers[0].get("kind") != "VirtualMachine"
        or controllers[0].get("uid") != vm_uid
        or vmi_meta.get("deletionTimestamp")
        or not isinstance(vmi_status, dict)
        or vmi_status.get("phase") != "Running"
    ):
        raise RuntimeError("INCONCLUSIVE: expected VMI is not running or has changed")
    identity = _VMIdentity(vm_uid=vm_uid, vmi_uid=vmi_uid)
    if expected is not None and identity != expected:
        raise RuntimeError("INCONCLUSIVE: VM or VMI identity changed before fault injection")
    spec = vm.get("spec")
    if not isinstance(spec, dict):
        raise RuntimeError("INCONCLUSIVE: VM run strategy is invalid")
    strategy, running = spec.get("runStrategy"), spec.get("running")
    if (
        (strategy is not None and not isinstance(strategy, str))
        or (running is not None and not isinstance(running, bool))
        or (strategy is not None and running is not None)
    ):
        raise RuntimeError("INCONCLUSIVE: VM run strategy is invalid")
    if strategy == "Halted" or running is False:
        return identity, "halted"
    if strategy == "Always" or running is True:
        return identity, "waiting"
    return identity, "unsupported"


def _stop_head_start(
    vm_k8s: K8sClient,
    *,
    vm_name: str,
    identity: _VMIdentity,
    phases: Callable[[], dict[str, str]],
    timeout: float = 5.0,
) -> tuple[float, str]:
    """Give the stop request a bounded lead while the same VM still runs."""
    started = time.monotonic()
    deadline = started + max(0.0, timeout)
    while time.monotonic() < deadline:
        if set(phases()) != {"Running"}:
            raise RuntimeError("INCONCLUSIVE: VM stopped before pod deletion could be started")
        try:
            _, progress = _read_vm_progress(vm_k8s, vm_name=vm_name, expected=identity, deadline=deadline)
        except _WaitDeadlineReached:
            # Do not wait blindly when the remaining budget cannot cover a read.
            break
        if set(phases()) != {"Running"}:
            raise RuntimeError("INCONCLUSIVE: VM stopped before pod deletion could be started")
        if progress == "halted":
            return time.monotonic() - started, "run_strategy_halted"
        if progress == "unsupported":
            return time.monotonic() - started, "strategy_unavailable"
        remaining = deadline - time.monotonic()
        if remaining > 0:
            time.sleep(min(0.2, remaining))
    return time.monotonic() - started, "elapsed"


def _wait_for_stop_staged(
    hub: K8sClient, *, ci_name: str, vm_id: str, phases: Callable[[], dict[str, str]], timeout: float
) -> None:
    def check(deadline: float) -> bool:
        try:
            ci = _read_k8s_json(hub, resource="computeinstance", name=ci_name, deadline=deadline)
        except (_WaitDeadlineReached, CommandTimedOut):
            raise _StopNotStaged("ComputeInstance read timed out") from None
        if ci.get("status", {}).get("phase") != "Running" or set(phases()) != {"Running"}:
            raise RuntimeError("INCONCLUSIVE: VM stopped before pod deletion could be started")
        if ci.get("spec", {}).get("runStrategy") != "Halted":
            raise _StopNotStaged("stop request is not yet staged")
        return True

    _wait_until_ready(
        check,
        timeout=timeout,
        description="VM stop staged while running",
        failure="VM stop was not staged while running",
        pending="no staging check completed",
        retry_on=_StopNotStaged,
        ids={WaitResourceKind.COMPUTE_INSTANCE.value: vm_id},
        delay=1,
    )


def _restart_and_stop_vm(
    *,
    k8s: K8sClient,
    pod: dict[str, Any],
    directory: Path,
    grpc: GRPCClient,
    vm_id: str,
    hub: K8sClient,
    ci_name: str,
    ci_uid: str,
    vm_k8s: K8sClient,
    vm_name: str,
    before_delete: Callable[[float], None],
    on_delete_start: Callable[[], None],
    phases: Callable[[], dict[str, str]],
    deleted_at: Callable[[], str],
    timeout: float,
) -> str:
    """Stage a stop, then restart the target while its original VM still runs."""
    evidence: dict[str, Any] = {"vm_stop_head_start_seconds": 0.0, "vm_stop_head_start_reason": "not_started"}
    stage = "initial_vm_guard"

    def guarded_progress(expected: _VMIdentity | None, deadline: float) -> tuple[_VMIdentity, str]:
        try:
            return _read_vm_progress(vm_k8s, vm_name=vm_name, expected=expected, deadline=deadline)
        except _WaitDeadlineReached:
            raise RuntimeError("INCONCLUSIVE: VM readiness guard reached its deadline") from None

    try:
        if not isinstance(ci_uid, str) or not ci_uid:
            raise RuntimeError("INCONCLUSIVE: ComputeInstance UID is unavailable")
        if set(phases()) != {"Running"}:
            raise RuntimeError("INCONCLUSIVE: VM stopped before pod deletion could be started")
        identity, progress = guarded_progress(None, time.monotonic() + min(timeout, 15))
        if progress == "halted":
            raise RuntimeError("INCONCLUSIVE: VM stop was already requested before fault injection")
        evidence.update({"vm_uid": identity.vm_uid, "vmi_uid": identity.vmi_uid})

        stage = "vm_stop_request"
        started = time.monotonic()
        try:
            grpc.update_compute_instance_run_strategy(ci_id=vm_id, run_strategy="Halted")
        finally:
            evidence["vm_stop_request_seconds"] = time.monotonic() - started
        accepted = time.monotonic()
        stage = "vm_stop_staging"
        try:
            _wait_for_stop_staged(hub, ci_name=ci_name, vm_id=vm_id, phases=phases, timeout=min(timeout, 120))
        finally:
            evidence["vm_stop_staging_seconds"] = time.monotonic() - accepted

        stage = "vm_stop_head_start"
        head_started = time.monotonic()
        evidence["vm_stop_head_start_reason"] = "guard_failed"
        try:
            if progress == "unsupported":
                reason = "strategy_unavailable"
            else:
                _, reason = _stop_head_start(vm_k8s, vm_name=vm_name, identity=identity, phases=phases, timeout=5.0)
            evidence["vm_stop_head_start_reason"] = reason
        finally:
            evidence["vm_stop_head_start_seconds"] = time.monotonic() - head_started

        stage = "target_revalidation"
        before_delete(time.monotonic() + min(timeout, 10))
        stage = "final_vm_guard"
        guard_deadline = time.monotonic() + min(timeout, 5)
        try:
            ci = _read_k8s_json(hub, resource="computeinstance", name=ci_name, deadline=guard_deadline)
        except (CommandFailed, CommandTimedOut, _WaitDeadlineReached, OSError, ValueError):
            raise RuntimeError("INCONCLUSIVE: ComputeInstance state could not be read before fault injection") from None
        metadata = ci.get("metadata") if isinstance(ci, dict) else None
        status = ci.get("status") if isinstance(ci, dict) else None
        spec = ci.get("spec") if isinstance(ci, dict) else None
        reference = status.get("virtualMachineReference") if isinstance(status, dict) else None
        labels = metadata.get("labels") if isinstance(metadata, dict) else None
        if (
            not isinstance(metadata, dict)
            or metadata.get("uid") != ci_uid
            or metadata.get("name") != ci_name
            or metadata.get("namespace") != hub.namespace
            or metadata.get("deletionTimestamp")
            or not isinstance(labels, dict)
            or labels.get("osac.openshift.io/computeinstance-uuid") != vm_id
            or not isinstance(status, dict)
            or status.get("phase") != "Running"
            or not isinstance(spec, dict)
            or spec.get("runStrategy") != "Halted"
            or not isinstance(reference, dict)
            or reference.get("kubeVirtVirtualMachineName") != vm_name
            or reference.get("namespace") != vm_k8s.namespace
        ):
            raise RuntimeError("INCONCLUSIVE: VM stopped before pod deletion could be started")
        guarded_progress(identity, guard_deadline)
        if set(phases()) != {"Running"}:
            raise RuntimeError("INCONCLUSIVE: VM stopped before pod deletion could be started")

        stage = "pod_delete"
        on_delete_start()
        delete_started = time.monotonic()
        try:
            deletion = _delete_pod(k8s, pod, directory)
        finally:
            evidence["pod_delete_call_seconds"] = time.monotonic() - delete_started
        evidence["deletion_timestamp_from_response"] = bool(deletion)
        if not deletion:
            stage = "pod_deletion_timestamp"
            deletion = _wait(
                deleted_at,
                description="pod deletion timestamp",
                kind=WaitResourceKind.DEPLOYMENT,
                resource_id=pod["metadata"]["name"],
                timeout=30,
            )
        evidence["outcome"] = "pod_deleted"
        return deletion
    except Exception as exc:
        evidence.update({"outcome": "failed", "failure_stage": stage, "failure_type": type(exc).__name__})
        raise
    finally:
        try:
            (directory / "coordination.json").write_text(json.dumps(evidence))
        except OSError:
            logger.warning("Unable to write restart coordination evidence")


def _stopped(grpc: GRPCClient, resource_id: str) -> bool:
    return (
        grpc.get_compute_instance(ci_id=resource_id).get("object", {}).get("status", {}).get("state")
        == "COMPUTE_INSTANCE_STATE_STOPPED"
    )


def _stop_transition(phases: dict[str, str]) -> tuple[str, str] | None:
    """Prefer Stopping, but allow a directly observed Stopped transition."""
    for phase in ("Stopping", "Stopped"):
        if stamp := phases.get(phase):
            return phase, stamp
    return None


class _StopTransitionPending(RuntimeError):
    """The phase watch has not recorded a VM stop transition yet."""


def _observe_stop_and_snapshot(
    *, phases: Callable[[], dict[str, str]], k8s: K8sClient, pod_watch: _PodReadinessWatch, vm_id: str, timeout: float
) -> tuple[str, str, dict[str, Any] | None]:
    """Observe the stop, then briefly look for an unready replacement."""

    def check(_deadline: float) -> tuple[str, str]:
        transition = _stop_transition(phases())
        if transition is None:
            raise _StopTransitionPending("no VM stop transition observed")
        return transition

    stop_phase, stopping = _wait_until_ready(
        check,
        timeout=timeout,
        description="VM stop transition during pod replacement",
        failure="VM stop transition was not observed",
        pending="no VM stop transition observed",
        retry_on=_StopTransitionPending,
        ids={WaitResourceKind.COMPUTE_INSTANCE.value: vm_id},
        delay=0.2,
    )
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline and pod_watch.first_ready() is None:
        try:
            # An unset resourceVersion requests a most-recent, consistent LIST.
            snapshot = _read_k8s_json(k8s, resource="pods", deadline=deadline)
        except (CommandFailed, CommandTimedOut, _WaitDeadlineReached, OSError, ValueError):
            logger.info("Post-stop Pod snapshot unavailable; same-second ordering cannot be proven")
            break
        if not _snapshot_replacement_pending(snapshot, old=pod_watch.old):
            return stop_phase, stopping, snapshot
        remaining = deadline - time.monotonic()
        if remaining <= 1:  # A Kubernetes read needs at least one whole second of budget.
            break
        time.sleep(min(0.2, remaining - 1))
    return stop_phase, stopping, None


def _healthy_interval(
    reader: DurableReader, echo: EchoCapture, *, resource_id: str, start: datetime, seconds: float, timeout: float
) -> None:
    """Wait for distinct events covering the requested running duration."""
    observed_since = time.monotonic()
    observed_types: set[str] = set()

    def covered() -> bool:
        echo.check()
        events = [event for event in reader.applications() if _belongs(event, resource_id)]
        observed_types.update(validate_heartbeat_type(event) for event in events)
        events = [event for event in events if event.get("data", {}).get("meter") == "compute"]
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
    logger.info("Observed heartbeat types: %s", ", ".join(sorted(observed_types)))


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
    if not cli.default_instance_type or not cli.default_disk_image:
        pytest.fail("BLOCKED: the E2E CLI needs a default instance type and disk image")
    try:
        delivery_delay = int(os.environ["OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS"])
    except ValueError:
        pytest.fail("BLOCKED: OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS must be a nonnegative integer")
    if delivery_delay < 0:
        pytest.fail("BLOCKED: OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS must be a nonnegative integer")
    if kafka.brokers != discovery.brokers:
        pytest.fail("BLOCKED: the metering Kafka broker address changed after preflight")
    topic = f"osac.metering.heartbeat.{tenant}"
    kafka_identity = _verify_kafka_cluster_ids(
        hub, discovery=discovery, config=kafka_config, observer=kafka, topic=topic
    )
    # The heartbeat-derived timeout is only available after this readiness check.
    meter_pod, heartbeat = _wait_for_metering_target(
        hub,
        name=discovery.metering_pod,
        cluster=cluster,
        expected=_MeteringExpected(uid=discovery.metering_uid, brokers=discovery.internal_brokers),
        timeout=900,
    )
    assert heartbeat is not None
    deployment_id = _metering_deployment_id(meter_pod)
    timeout = max(900.0, heartbeat * 12, delivery_delay + heartbeat * 5)
    dlq = f"osac.metering.dlq.{tenant}"
    lag_diagnostics = _ConsumerLagDiagnostics(consumer_lag, topic, directory)
    source_topic = f"{discovery.event_prefix}{tenant}"
    attachment, _ = _prepare_network_and_topics(
        request, kafka, topics=(topic, dlq, source_topic), tenant=tenant, timeout=timeout
    )
    meter_pod, _ = _wait_for_metering_target(
        hub,
        name=discovery.metering_pod,
        cluster=cluster,
        expected=_MeteringExpected(
            uid=discovery.metering_uid,
            brokers=discovery.internal_brokers,
            heartbeat=heartbeat,
            deployment_id=deployment_id,
        ),
        timeout=timeout,
    )
    # Read leader and cluster ID from the same observer metadata response.
    # Separate calls can land on different clusters behind a load balancer.
    heartbeat_partition = kafka.verify_topic(topic, expected_cluster_id=kafka_identity[1])
    try:
        consumer_lag.sample(topic)
    except ConsumerLagUnavailable as exc:
        if exc.reason != "no_committed_offset":
            raise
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
    # A fully expired partition can be empty while its next offset is nonzero.
    # Read the broker's actual watermarks before creating the VM rather than
    # treating an empty retained snapshot as offset zero.
    start_offset = kafka.end_offset(topic)
    dlq_start = kafka.end_offset(dlq)
    source_start = kafka.end_offset(source_topic)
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
    echo = EchoCapture(k8s=hub, service=discovery.echo_service, directory=directory)
    vm_id: str | None = None
    ci_name: str | None = None
    target_delete_attempted = False
    recovered = False
    vm_delete_requested = False
    vm_cleanup_done = False
    guests: list[dict[str, str]] = []
    snapshot_name = unique_name("e2e-resilience-guest")
    stack.register_guest_snapshot(snapshot_name, guests, identity_file=None)

    def cleanup() -> None:
        try:
            if target_delete_attempted and not recovered:
                _wait_for_target_restored(target_k8s, old=target, timeout=timeout)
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
        vm_id = cli.create_compute_instance(
            name=unique_name("e2e-resilience"), template=vm_template, network_attachments=[attachment]
        )
        guest = {"name": vm_id, "cr": "", "vm_namespace": ""}
        guests.append(guest)
        _check_echo_baseline(echo.baseline, resource_id=vm_id)
        ci_name = wait_for_cr(k8s=hub, uuid=vm_id)
        guest["cr"] = ci_name
        wait_for_provision(k8s=hub, name=ci_name)
        wait_for_running(k8s=hub, name=ci_name)
        ci = hub.get_json(resource="computeinstance", name=ci_name)
        ci_uid = ci.get("metadata", {}).get("uid")
        if not isinstance(ci_uid, str) or not ci_uid:
            raise RuntimeError("INCONCLUSIVE: ComputeInstance UID is unavailable")
        vm_reference = ci["status"]["virtualMachineReference"]
        vm_name, vm_namespace = vm_reference["kubeVirtVirtualMachineName"], vm_reference["namespace"]
        vm_k8s = K8sClient(namespace=vm_namespace, kubeconfig=virt.kubeconfig, as_system_admin=virt.as_system_admin)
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
            _revalidate_discovery(hub, discovery)
            _verify_kafka_cluster_ids(
                hub,
                discovery=discovery,
                config=kafka_config,
                observer=kafka,
                topic=topic,
                expected_identity=kafka_identity,
            )
            before_restart = kafka.verify_topic(topic, expected_cluster_id=kafka_identity[1])
            if case == "kafka" and before_restart["leader"] != heartbeat_partition["leader"]:
                raise RuntimeError("INCONCLUSIVE: heartbeat partition leader changed before the restart")

            def revalidate_target(deadline: float) -> None:
                if case == "kafka":
                    _verify_restart_leader(
                        kafka,
                        topic=topic,
                        cluster_id=kafka_identity[1],
                        leader=heartbeat_partition["leader"],
                        deadline=deadline,
                    )

            def mark_delete_attempted() -> None:
                nonlocal target_delete_attempted
                target_delete_attempted = True

            deletion = _restart_and_stop_vm(
                k8s=target_k8s,
                pod=target,
                directory=directory,
                grpc=grpc,
                vm_id=vm_id,
                hub=hub,
                ci_name=ci_name,
                ci_uid=ci_uid,
                vm_k8s=vm_k8s,
                vm_name=vm_name,
                before_delete=revalidate_target,
                on_delete_start=mark_delete_attempted,
                phases=phases,
                deleted_at=deleted_at,
                timeout=timeout,
            )
            stop_phase, stopping, unready_snapshot = _observe_stop_and_snapshot(
                phases=phases, k8s=target_k8s, pod_watch=pod_watch, vm_id=vm_id, timeout=timeout
            )
            if stop_phase == "Stopping":
                logger.info("VM stop boundary observed via Stopping")
            elif stop_phase == "Stopped":
                logger.info("VM stop boundary observed via Stopped")
            deleted = _wait(
                pod_watch.first_deletion,
                description="pod deletion metadata",
                kind=WaitResourceKind.DEPLOYMENT,
                resource_id=target["metadata"]["name"],
                timeout=30,
            )
            _record_overlap(directory, stopping, deleted, target["metadata"]["uid"], None, None, stop_phase=stop_phase)
            stopped_at = parse_time(stopping)

            def record_first_ready(observed: tuple[dict[str, Any], str | None]) -> None:
                tie_proof = None
                try:
                    tied = bool(observed[1]) and stopped_at == parse_time(observed[1])
                except (TypeError, ValueError, AttributeError):
                    tied = False
                if tied and unready_snapshot is not None:
                    tie_proof = pod_watch.tied_readiness_proof(unready_snapshot, observed[0])
                _record_overlap(
                    directory,
                    stopping,
                    deleted,
                    target["metadata"]["uid"],
                    *observed,
                    stop_phase=stop_phase,
                    tie_proof=tie_proof,
                )

            observed_ready = pod_watch.first_ready()
            if observed_ready is not None:
                record_first_ready(observed_ready)
            try:
                lag_during: dict[str, Any] = lag_diagnostics.sample(
                    "during", avoid_pod=kafka_name if case == "kafka" else None
                )
            except (RuntimeError, CommandFailed, CommandTimedOut):
                lag_during = {"available": False, "observed_at": datetime.now(tz=UTC).isoformat()}
            (directory / "consumer-lag.json").write_text(json.dumps({"before": lag_before, "during": lag_during}))
            _wait(
                lambda: value if "Stopped" in (value := phases()) else None,
                description="VM stopped transition stamp",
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
            replacement = _wait_for_replacement(target_k8s, old=target, timeout=timeout)
            if observed_ready is None:
                (directory / "overlap.json").write_text(
                    json.dumps(
                        {
                            "vm_stopping": stopping,
                            "vm_stop_phase": stop_phase,
                            "deleted_pod": {
                                key: deleted.get(key)
                                for key in ("uid", "deletionTimestamp", "deletionGracePeriodSeconds")
                            },
                            "replacement": {
                                "name": replacement["metadata"]["name"],
                                "uid": replacement["metadata"]["uid"],
                                "first_ready_at": None,
                            },
                            "order_proof": None,
                            "tie_proof": None,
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
            record_first_ready(observed_ready)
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

        _wait_for_services_recovery(
            kafka_k8s=kafka_k8s,
            hub=hub,
            kafka=kafka,
            cluster=cluster,
            kafka_name=kafka_pod["metadata"]["name"],
            meter_name=meter_name,
            topic=topic,
            expected_cluster_id=kafka_identity[1],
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
            # The previous watch began in Stopped and retains only the first
            # timestamp for each phase. Start a fresh watch while Running so a
            # final direct transition to Stopped cannot be confused with the
            # earlier stop.
            with hub.watch_phase_transition(resource="computeinstance", name=ci_name) as final_phases:
                if set(final_phases()) != {"Running"}:
                    raise RuntimeError("INCONCLUSIVE: final VM watch did not observe RUNNING")
                grpc.update_compute_instance_run_strategy(ci_id=vm_id, run_strategy="Halted")
                final_phase_stamps = _wait(
                    lambda: value if "Stopped" in (value := final_phases()) else None,
                    description="final VM stopped transition",
                    kind=WaitResourceKind.COMPUTE_INSTANCE,
                    resource_id=vm_id,
                    timeout=timeout,
                )
                final_transition = _stop_transition(final_phase_stamps)
                assert final_transition is not None
                final_stop_phase, final_stopping = final_transition
                if final_stop_phase == "Stopping":
                    logger.info("Final VM stop boundary observed via Stopping")
                elif final_stop_phase == "Stopped":
                    logger.info("Final VM stop boundary observed via Stopped")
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
                    "final_phases": final_phase_stamps,
                    "vm_delete_requested": delete_requested_at.isoformat(),
                    "vm_delete_observed": deleted_observed_at.isoformat(),
                }
            )
        )

        last_failure = "no complete usage evidence"
        replay_count = 0
        final_offset = start_offset
        source_count = 0
        heartbeat_types: set[str] = set()
        lag_final: dict[str, Any] | None = None
        settlement = _SettlementWindow(2 * heartbeat + delivery_delay)

        def settled() -> bool:
            nonlocal last_failure, replay_count, final_offset, source_count, lag_final
            nonlocal heartbeat_types
            echo.check()
            records = kafka.snapshot(topic, offset=start_offset)
            receipts, applications = reader.snapshot()
            events = [kafka.payload(record) for record in records]
            source_records = kafka.source_snapshot(source_topic, offset=source_start)
            (directory / "source-events-final.json").write_text(json.dumps(source_records))
            source_key = base64.b64encode(vm_id.encode()).decode("ascii")
            vm_source = [record for record in source_records if record["key_base64"] == source_key]
            source_count = len(vm_source)
            echo_events = list(echo.events)
            signature = (
                tuple(event.get("id") for event in events if _belongs(event, vm_id)),
                tuple(event.get("id") for event in echo_events if _belongs(event, vm_id)),
                tuple(record["offset"] for record in vm_source),
            )
            settlement.observe(signature)
            try:
                assert [(record["offset"], kafka.payload(record)) for record in records] == receipts, (
                    "reader has not received every Kafka record"
                )
                assert vm_source, "no source Kafka records carry the VM's resource key"
                _verify_dimensions(
                    events,
                    resource_id=vm_id,
                    tenant=tenant,
                    deployment=deployment_id,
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
                distinct_echo = _distinct_echo_deliveries(echo_events, resource_id=vm_id)
                try:
                    reconcile_usage(
                        events,
                        distinct_echo,
                        resource_id=vm_id,
                        tenant=tenant,
                        running_spans=spans,
                        tolerance=CR_STAMP_TOLERANCE,
                    )
                except AssertionError as exc:
                    raise AssertionError(f"echo snapshots do not match Kafka events: {exc}") from exc
                heartbeat_types = {event["type"] for event in events if _belongs(event, vm_id)}
                lag_final = lag_diagnostics.sample("after")
                (directory / "consumer-lag.json").write_text(
                    json.dumps({"before": lag_before, "during": lag_during, "after": lag_final})
                )
                snapshot_end = records[-1]["offset"] + 1 if records else start_offset
                _check_snapshot_lag(lag_final, end_offset=snapshot_end)
            except (AssertionError, RuntimeError, CommandFailed, CommandTimedOut) as exc:
                last_failure = str(exc)
                return False
            final_offset = snapshot_end
            (directory / "heartbeats-final.json").write_text(json.dumps(records))
            return settlement.is_quiet()

        try:
            settlement.wait(settled, vm_id=vm_id, timeout=timeout)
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
                    "heartbeat_types": sorted(heartbeat_types),
                    "kafka_replays": replay_count,
                    "echo_delivery_history_verified": False,
                    "dlq_records": len(dlq_records),
                    "provider_ledger_verified": False,
                    "case_status": "PASS",
                }
            )
        )
        logger.info("Metering resilience %s: %d Kafka replay(s); evidence: %s", case, replay_count, directory)
