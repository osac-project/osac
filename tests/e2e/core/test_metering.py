"""No-cluster regressions for the metering collector and the billing journeys.

Each regression drives the real collector or journey body with a synthetic
valid heartbeat trace, so the assertions accept correct billing output:
corrections and reversals collapse into net usage, a project-less resource
bills with no project dimension (and a heartbeat that names one anyway fails
validation), and a setup wait that times out cannot leak the resource the
journey already created.

Run without a deployed cluster; ``--noconftest`` skips the session fixtures
that reach the cluster:

    uv run pytest --noconftest -o addopts='' tests/e2e/core/test_metering.py
"""

from __future__ import annotations

import base64
import contextlib
import re
import subprocess
from collections.abc import Callable, Iterator
from datetime import UTC, datetime, timedelta
from decimal import Decimal
from http.client import RemoteDisconnected
from io import BytesIO
from json import dumps, loads
from pathlib import Path
from types import SimpleNamespace
from typing import IO, Any

import pytest

from tests.e2e import conftest as e2e_conftest
from tests.e2e.core import metering as metering_core
from tests.e2e.core import metering_resilience_io as resilience_io
from tests.e2e.core.metering import HEARTBEAT_TYPE, MeteringCollector, billing_account_id
from tests.e2e.core.metering_resilience import reconcile_usage
from tests.e2e.core.metering_resilience_io import (
    DurableReader,
    EchoCapture,
    KafkaConsumerLag,
    KafkaEvidence,
    TemporaryKafkaConfig,
    TemporaryKcatPod,
)
from tests.e2e.core.runner import CommandFailed, StuckState
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.vmaas.sanity import test_compute_instance_creation as creation
from tests.e2e.vmaas.sanity import test_compute_instance_restart as restart
from tests.e2e.vmaas.sanity import test_metering_billing as billing
from tests.e2e.vmaas.sanity import test_metering_restart as resilience

START = datetime(2026, 10, 5, 10, tzinfo=UTC)


def _heartbeat(
    event_id: str,
    start: datetime,
    end: datetime,
    quantity: str,
    *,
    meter: str = "compute",
    instance_type: str | None = "m-small",
    project: str | None = "billing",
) -> dict[str, Any]:
    """A well-formed compute heartbeat; a None dimension is simply absent."""
    dimensions: dict[str, Any] = {
        "deployment": "test/deployment",
        "tenant": "tenant1",
        "meter_type": "second",
        "image": "rhel-9",
        "boot_disk_size_gib": "30",
    }
    if project is not None:
        dimensions["project"] = project
    if instance_type is not None:
        dimensions["instance_type"] = instance_type
    return {
        "specversion": "1.0",
        "type": HEARTBEAT_TYPE,
        "source": "osac-metering",
        "id": event_id,
        "time": start.isoformat(),
        "osacresourceid": "vm-7",
        "osacresourcetype": "compute_instance",
        "osactenant": "tenant1",
        "data": {
            "resource_id": "vm-7",
            "resource_type": "compute_instance",
            "tenant_id": "tenant1",
            "meter": meter,
            "component": meter,
            "heartbeat_time": end.isoformat(),
            "rules_revision": "0001",
            "billing_dimensions": dimensions,
            "usage": {
                "semantics": "interval",
                "unit": "second",
                "precision": "second",
                "from": start.isoformat(),
                "to": end.isoformat(),
                "quantity": quantity,
            },
        },
    }


def _serve(monkeypatch: pytest.MonkeyPatch, events: list[dict[str, Any]]) -> MeteringCollector:
    """A collector whose adapter always returns the given events."""
    collector = MeteringCollector(base_url="http://echo-adapter.example.test")
    monkeypatch.setattr(collector, "_fetch_events", lambda *_args: events)
    return collector


def test_resilience_reconciles_kafka_replay_and_correction() -> None:
    """A replay is counted once while a later correction ends the first run."""
    first = _heartbeat("first", START, START + timedelta(minutes=2), "120.000000")
    correction = _heartbeat("correction", START + timedelta(minutes=1), START + timedelta(minutes=2), "-60.000000")
    resumed = _heartbeat("resumed", START + timedelta(minutes=3), START + timedelta(minutes=4), "60.000000")
    assert (
        reconcile_usage(
            [first, first, correction, resumed],
            [first, correction, resumed],
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[
                (START, START + timedelta(minutes=1)),
                (START + timedelta(minutes=3), START + timedelta(minutes=4)),
            ],
            tolerance=timedelta(0),
        )
        == 1
    )


@pytest.mark.parametrize("problem", ["lost", "double_applied", "overlap", "gap", "wrong_tenant"])
def test_resilience_rejects_lost_or_duplicate_usage(problem: str) -> None:
    """Missing, duplicated and incorrectly attributed usage must not pass."""
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    second = _heartbeat("second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    records = [first, second]
    applications = [first, second]
    if problem == "lost":
        applications = [first]
    elif problem == "double_applied":
        applications = [first, first, second]
    elif problem == "overlap":
        duplicate_charge = _heartbeat("extra", START, START + timedelta(minutes=1), "60.000000")
        records.append(duplicate_charge)
        applications.append(duplicate_charge)
    elif problem == "gap":
        records = applications = [first]
    else:
        first["osactenant"] = "wrong"
    with pytest.raises(AssertionError):
        reconcile_usage(
            records,
            applications,
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[(START, START + timedelta(minutes=2))],
            tolerance=timedelta(0),
        )


def test_resilience_rejects_changed_event_on_replay() -> None:
    event = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    changed = _heartbeat("first", START, START + timedelta(minutes=1), "-60.000000")
    with pytest.raises(AssertionError, match="conflicting contents"):
        reconcile_usage(
            [event, changed],
            [event],
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[(START, START + timedelta(minutes=1))],
            tolerance=timedelta(0),
        )


def test_resilience_rejects_unverifiable_short_span() -> None:
    event = _heartbeat("first", START, START + timedelta(seconds=2), "2.000000")
    with pytest.raises(ValueError, match="no verifiable"):
        reconcile_usage(
            [event],
            [event],
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[(START, START + timedelta(seconds=2))],
            tolerance=timedelta(seconds=1),
        )


def test_resilience_reader_persists_replays_without_applying_twice(tmp_path: Path) -> None:
    """Kafka offsets remain observable even when a CloudEvent is replayed."""
    event = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    kafka = KafkaEvidence(brokers="broker:9093", config="config")
    reader = DurableReader(kafka, topic="heartbeat", offset=5, directory=tmp_path)
    reader.process = SimpleNamespace(poll=lambda: None)
    try:
        reader.path.write_text(
            "".join(
                dumps({"topic": "heartbeat", "partition": 0, "offset": offset, "payload": dumps(event)}) + "\n"
                for offset in (5, 6)
            )
        )
        assert reader.receipts() == [(5, event), (6, event)]
        assert reader.applications() == [event]
    finally:
        reader.database.close()


def test_resilience_reader_rejects_a_missing_kafka_offset(tmp_path: Path) -> None:
    event = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    reader = DurableReader(
        KafkaEvidence(brokers="broker:9093", config="config"), topic="heartbeat", offset=5, directory=tmp_path
    )
    reader.process = SimpleNamespace(poll=lambda: None)
    try:
        reader.path.write_text(
            dumps({"topic": "heartbeat", "partition": 0, "offset": 6, "payload": dumps(event)}) + "\n"
        )
        with pytest.raises(AssertionError, match="expected offset 5"):
            reader.drain()
    finally:
        reader.database.close()


def test_source_capture_preserves_binary_values_and_offsets(monkeypatch: pytest.MonkeyPatch) -> None:
    key = b"vm-7"
    payload = b"\x00\xff\nprotobuf\tdata"
    frame = b"0\t7\t1700000000000\t4\t" + str(len(payload)).encode() + b"\n" + key + payload
    calls: list[tuple[str, ...]] = []

    def execute(args: tuple[str, ...], **_kwargs: object) -> SimpleNamespace:
        calls.append(args)
        return SimpleNamespace(stdout=frame)

    monkeypatch.setattr(resilience_io.subprocess, "run", execute)
    observer = KafkaEvidence(brokers="broker:9093", config="/work/kcat.conf", prefix=("kubectl", "exec", "pod", "--"))
    records = observer.source_snapshot("osac.events.tenant1", offset=7)
    assert base64.b64decode(records[0]["key_base64"]) == key
    assert base64.b64decode(records[0]["value_base64"]) == payload
    assert records[0]["offset"] == 7
    assert records[0]["timestamp_ms"] == 1700000000000
    assert calls[0][:5] == ("kubectl", "exec", "pod", "--", "kcat")
    assert r"%p\t%o\t%T\t%K\t%S\n%k%s" in calls[0]


@pytest.mark.parametrize("data", [b"0\t4\t5\t2\t5", b"0\t4\t5\t2\t5\nx", b"0\t4\t5\t-2\t0\n"])
def test_source_capture_rejects_corrupt_frames(data: bytes) -> None:
    with pytest.raises(ValueError, match="source Kafka frame"):
        KafkaEvidence._source_records(data, topic="osac.events.tenant1")


def test_source_capture_rejects_missing_offsets() -> None:
    data = b"0\t4\t5\t1\t1\nak0\t6\t6\t1\t1\nbx"
    records = KafkaEvidence._source_records(data, topic="osac.events.tenant1")
    with pytest.raises(AssertionError, match="expected offset 5"):
        KafkaEvidence.validate(records, topic="osac.events.tenant1", first_offset=4)


@pytest.mark.parametrize("offset", ["10", "-"])
def test_consumer_lag_queries_existing_group_without_joining(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, offset: str
) -> None:
    ca = tmp_path / "ca.pem"
    ca.write_text("-----BEGIN CERTIFICATE-----\npublic-ca\n-----END CERTIFICATE-----\n")
    config = tmp_path / "kcat.conf"
    config.write_text(
        "security.protocol=SASL_SSL\nsasl.mechanism=SCRAM-SHA-512\n"
        f"sasl.username=reader\nsasl.password=test-reader-password\nssl.ca.location={ca}\n"
    )
    hub = SimpleNamespace(base_args=lambda: ["kubectl"])
    pods = {
        "items": [
            {
                "metadata": {"name": name},
                "status": {"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}]},
            }
            for name in ("broker-0", "broker-1")
        ]
    }
    monkeypatch.setattr(resilience_io, "run", lambda *_args, **_kwargs: dumps(pods))
    commands: list[tuple[str, ...]] = []

    def execute(args: tuple[str, ...], **kwargs: object) -> SimpleNamespace:
        commands.append(args)
        assert "test-reader-password" not in " ".join(args)
        script = str(kwargs["input"])
        assert "test-reader-password" not in script
        assert base64.b64encode(lag._properties().encode()).decode() in script
        assert base64.b64encode(b"osac.metering.heartbeat.tenant1").decode() in script
        assert base64.b64encode(b"echo-group").decode() in script
        assert "new TopicPartition(" in script
        assert "topicPartitions(List.of(partition))" in script
        assert "listConsumerGroupOffsets(Map.of(group, spec))" in script
        assert "admin.listOffsets(Map.of(partition, OffsetSpec.latest()))" in script
        timeouts = {
            name: int(value)
            for name, value in re.findall(r'properties.setProperty\("([^\"]*timeout.ms)", "(\d+)"\)', script)
        }
        assert 0 < timeouts["request.timeout.ms"] <= timeouts["default.api.timeout.ms"] <= int(kwargs["timeout"]) * 1000
        return SimpleNamespace(stdout=f"OSAC_LAG_RESULT {offset} 12\n", stderr="")

    monkeypatch.setattr(resilience_io.subprocess, "run", execute)
    lag = KafkaConsumerLag(
        hub=hub, namespace="kafka-ns", cluster="cluster", brokers="broker:9093", group="echo-group", config=config
    )
    if offset == "-":
        with pytest.raises(RuntimeError, match="no committed Kafka offset"):
            lag.sample("osac.metering.heartbeat.tenant1", avoid_pod="broker-0")
    else:
        result = lag.sample("osac.metering.heartbeat.tenant1", avoid_pod="broker-0")
        assert (result["committed"], result["end"], result["lag"]) == (10, 12, 2)
    assert "broker-1" in commands[0] and "broker-0" not in commands[0]
    assert "jshell" in commands[0] and "-" in commands[0]


def test_consumer_lag_script_encodes_untrusted_java_source_values() -> None:
    values = ('password=ë"\\u000a\\"; System.exit(1);', 'broker"\\value', 'group"\\value', 'topic"\\value')
    script = KafkaConsumerLag._script(*values)
    for value in values:
        assert value not in script
        assert base64.b64encode(value.encode()).decode() in script


@pytest.mark.parametrize(
    ("diagnostic", "reason"),
    [
        ("GroupAuthorizationException", "group_authorization"),
        ("TopicAuthorizationException", "topic_authorization"),
        ("SaslAuthenticationException", "authentication"),
        ("SSLHandshakeException", "tls"),
        ("TimeoutException", "timeout"),
        ("connection refused", "connection"),
        ("unknown failure", "query_failed"),
    ],
)
def test_consumer_lag_redacts_credentials_from_failures(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, diagnostic: str, reason: str
) -> None:
    ca = tmp_path / "ca.pem"
    ca.write_text("-----BEGIN CERTIFICATE-----\npublic-ca\n")
    config = tmp_path / "kcat.conf"
    config.write_text(
        f"security.protocol=SASL_SSL\nsasl.mechanism=SCRAM-SHA-512\nsasl.username=reader\nsasl.password=private-password\nssl.ca.location={ca}\n"
    )
    hub = SimpleNamespace(base_args=lambda: ["kubectl"])
    pods = {
        "items": [
            {
                "metadata": {"name": "broker-0"},
                "status": {"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}]},
            }
        ]
    }
    monkeypatch.setattr(resilience_io, "run", lambda *_args, **_kwargs: dumps(pods))

    def execute(args: tuple[str, ...], **_kwargs: object) -> None:
        raise subprocess.CalledProcessError(1, args, stderr=f"{diagnostic}: private-password")

    monkeypatch.setattr(resilience_io.subprocess, "run", execute)
    lag = KafkaConsumerLag(
        hub=hub, namespace="kafka-ns", cluster="cluster", brokers="broker:9093", group="echo-group", config=config
    )
    with pytest.raises(CommandFailed) as exc:
        lag.sample("osac.metering.heartbeat.tenant1")
    assert "private-password" not in str(exc.value)
    assert exc.value.reason == reason


@pytest.mark.parametrize(
    ("output", "reason"),
    [
        ("OSAC_LAG_RESULT - 10\n", "no_committed_offset"),
        ("OSAC_LAG_ERROR org.apache.kafka.common.errors.GroupIdNotFoundException\n", "no_committed_offset"),
        ("OSAC_LAG_RESULT 2 -\n", "invalid_offset"),
        ("OSAC_LAG_RESULT 3 2\n", "invalid_offset"),
        ("OSAC_LAG_RESULT -1 2\n", "invalid_offset"),
    ],
)
def test_consumer_lag_classifies_missing_or_invalid_offsets(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, output: str, reason: str
) -> None:
    pods = {
        "items": [
            {
                "metadata": {"name": "broker-0"},
                "status": {"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}]},
            }
        ]
    }
    monkeypatch.setattr(resilience_io, "run", lambda *_args, **_kwargs: dumps(pods))
    monkeypatch.setattr(
        resilience_io.subprocess, "run", lambda *_args, **_kwargs: SimpleNamespace(stdout=output, stderr="")
    )
    monkeypatch.setattr(KafkaConsumerLag, "_properties", lambda _self: "config")
    lag = KafkaConsumerLag(
        hub=SimpleNamespace(base_args=lambda: ["kubectl"]),
        namespace="kafka-ns",
        cluster="cluster",
        brokers="broker:9093",
        group="echo-group",
        config=tmp_path / "unused",
    )
    with pytest.raises(resilience_io.ConsumerLagUnavailable) as exc:
        lag.sample("heartbeat")
    assert exc.value.reason == reason


@pytest.mark.parametrize(
    ("output", "expected_reason"),
    [
        (
            "OSAC_LAG_ERROR org.apache.kafka.common.errors.TopicAuthorizationException private-password\n",
            "topic_authorization",
        ),
        ("| Error: failed compilation; private-password\n", "query_failed"),
        ("OSAC_LAG_RESULT 1 2\nOSAC_LAG_RESULT 1 2\n", "query_failed"),
        ("", "query_failed"),
    ],
)
def test_consumer_lag_rejects_jshell_errors_even_with_success_exit(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, output: str, expected_reason: str
) -> None:
    pods = {
        "items": [
            {
                "metadata": {"name": "broker-0"},
                "status": {"phase": "Running", "conditions": [{"type": "Ready", "status": "True"}]},
            }
        ]
    }
    monkeypatch.setattr(resilience_io, "run", lambda *_args, **_kwargs: dumps(pods))
    monkeypatch.setattr(
        resilience_io.subprocess, "run", lambda *_args, **_kwargs: SimpleNamespace(stdout=output, stderr="")
    )
    monkeypatch.setattr(KafkaConsumerLag, "_properties", lambda _self: "private-password")
    lag = KafkaConsumerLag(
        hub=SimpleNamespace(base_args=lambda: ["kubectl"]),
        namespace="kafka-ns",
        cluster="cluster",
        brokers="broker:9093",
        group="echo-group",
        config=tmp_path / "unused",
    )
    with pytest.raises(resilience_io.ConsumerLagQueryFailed) as exc:
        lag.sample("heartbeat")
    assert exc.value.reason == expected_reason
    assert "private-password" not in str(exc.value)


def test_consumer_lag_wait_records_offsets_and_safe_failure_reasons(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, caplog: pytest.LogCaptureFixture
) -> None:
    sample = {"group": "echo-group", "topic": "heartbeat", "partition": 0, "committed": 10, "end": 12, "lag": 2}
    outcomes = iter(
        [
            sample,
            resilience_io.ConsumerLagQueryFailed(1, ("kubectl",), "GroupAuthorizationException private-password"),
            resilience_io.ConsumerLagUnavailable("private-password", "no_committed_offset"),
        ]
    )

    def sample_lag(_topic: str, *, avoid_pod: str | None = None) -> dict[str, Any]:
        outcome = next(outcomes)
        if isinstance(outcome, Exception):
            raise outcome
        return outcome

    monkeypatch.setattr(resilience.time, "sleep", lambda _delay: None)
    diagnostics = resilience._ConsumerLagDiagnostics(SimpleNamespace(sample=sample_lag), "heartbeat", tmp_path)
    with pytest.raises(StuckState) as exc:
        resilience._wait_for_echo_catch_up(diagnostics, vm_id="vm-1", timeout=20)
    state = loads(diagnostics.path.read_text())["before"]
    assert state["last_success"] == sample
    assert state["attempts"] == 3
    assert state["error_counts"] == {"group_authorization": 1, "no_committed_offset": 1}
    assert state["last_error"]["reason"] == "no_committed_offset"
    assert "lag=2" in exc.value.__notes__[0]
    assert "last_error=no_committed_offset" in exc.value.__notes__[0]
    assert "private-password" not in diagnostics.path.read_text()
    assert "private-password" not in caplog.text


def test_consumer_lag_diagnostic_write_failure_preserves_result_and_previous_file(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    sample = {"committed": 10, "end": 12, "lag": 2}
    diagnostics = resilience._ConsumerLagDiagnostics(
        SimpleNamespace(sample=lambda _topic, **_kwargs: sample), "heartbeat", tmp_path
    )
    diagnostics.sample("before")
    previous = diagnostics.path.read_text()
    original_write = Path.write_text

    def partial_write(path: Path, value: str) -> int:
        if path == diagnostics.path.with_suffix(".tmp"):
            original_write(path, "{")
            raise OSError("write failed")
        return original_write(path, value)

    monkeypatch.setattr(Path, "write_text", partial_write)
    with pytest.raises(StuckState):
        resilience._wait_for_echo_catch_up(diagnostics, vm_id="vm-1", timeout=0)
    assert diagnostics.path.read_text() == previous
    assert not diagnostics.path.with_suffix(".tmp").exists()
    sample["lag"] = 0
    assert diagnostics.sample("after") == sample


@pytest.mark.parametrize("in_sync", [True, False])
def test_resilience_preflight_checks_kafka_partition_health(monkeypatch: pytest.MonkeyPatch, in_sync: bool) -> None:
    metadata = {
        "topics": [
            {
                "topic": "heartbeat",
                "partitions": [
                    {"partition": 0, "leader": 3, "replicas": [{"id": 3}], "isrs": [{"id": 3}] if in_sync else []}
                ],
            }
        ]
    }
    monkeypatch.setattr("tests.e2e.core.metering_resilience_io.run", lambda *_args, **_kwargs: dumps(metadata))
    observer = KafkaEvidence(brokers="broker:9093", config="config")
    if in_sync:
        assert observer.verify_topic("heartbeat")["leader"] == 3
    else:
        with pytest.raises(RuntimeError, match="replicas in sync"):
            observer.verify_topic("heartbeat")


def test_resilience_reader_rolls_back_conflicting_replay(tmp_path: Path) -> None:
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    conflict = _heartbeat("first", START, START + timedelta(minutes=1), "-60.000000")
    reader = DurableReader(
        KafkaEvidence(brokers="broker:9093", config="config"), topic="heartbeat", offset=5, directory=tmp_path
    )
    reader.process = SimpleNamespace(poll=lambda: None)
    try:
        reader.path.write_text(
            "".join(
                dumps({"topic": "heartbeat", "partition": 0, "offset": offset, "payload": dumps(event)}) + "\n"
                for offset, event in ((5, first), (6, conflict))
            )
        )
        with pytest.raises(ValueError, match="conflicting payloads"):
            reader.drain()
        assert reader.database.execute("SELECT COUNT(*) FROM receipts").fetchone()[0] == 1
        assert reader.database.execute("SELECT COUNT(*) FROM applications").fetchone()[0] == 1
    finally:
        reader.database.close()


def test_resilience_echo_capture_distinguishes_snapshots_from_deliveries(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    second = _heartbeat("second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    third = _heartbeat("third", START + timedelta(minutes=2), START + timedelta(minutes=3), "60.000000")
    fourth = _heartbeat("fourth", START + timedelta(minutes=3), START + timedelta(minutes=4), "60.000000")
    snapshots = iter(([first, second, third], [second, third, fourth], [third, fourth, fourth]))
    capture = EchoCapture.__new__(EchoCapture)
    capture.url, capture.directory, capture.capacity = "http://adapter", tmp_path, 3
    capture.previous, capture.events, capture.count = None, [], 0
    capture.identity = ("pod", "uid", ())
    monkeypatch.setattr(capture, "_identity", lambda: capture.identity)
    monkeypatch.setattr(
        "tests.e2e.core.metering_resilience_io.urlopen",
        lambda *_args, **_kwargs: BytesIO(dumps(next(snapshots)).encode()),
    )
    capture._capture()
    capture._capture()
    capture._capture()
    assert capture.events == [fourth, fourth]


def test_resilience_delete_uses_the_inspected_pod_uid(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    pod = {"metadata": {"name": "broker-0", "uid": "expected-uid"}}
    k8s = SimpleNamespace(namespace="kafka", base_args=lambda: ["kubectl"])
    commands: list[tuple[str, ...]] = []

    def delete(*args: str) -> str:
        commands.append(args)
        return dumps({"metadata": {"uid": "expected-uid", "deletionTimestamp": "2026-10-05T10:01:00Z"}})

    monkeypatch.setattr(resilience, "run", delete)
    assert resilience._delete_pod(k8s, pod, tmp_path) == "2026-10-05T10:01:00Z"
    assert commands[0][1:4] == ("delete", "--raw", "/api/v1/namespaces/kafka/pods/broker-0")
    assert loads((tmp_path / "delete-options.json").read_text())["preconditions"] == {"uid": "expected-uid"}


def test_resilience_kafka_replacement_excludes_other_brokers() -> None:
    owner = {"kind": "StrimziPodSet", "uid": "pool-uid", "controller": True}

    def pod(name: str, uid: str) -> dict[str, Any]:
        return {
            "metadata": {"name": name, "uid": uid, "ownerReferences": [owner]},
            "status": {
                "phase": "Running",
                "containerStatuses": [{"ready": True}],
                "conditions": [{"type": "Ready", "status": "True"}],
            },
        }

    old = pod("broker-0", "old-uid")
    other = pod("broker-1", "other-uid")
    replacement = pod("broker-0", "new-uid")
    k8s = SimpleNamespace(namespace="kafka", list_json=lambda **_kwargs: {"items": [other]})
    assert resilience._replacement_pod(k8s, old=old) is None
    k8s.list_json = lambda **_kwargs: {"items": [other, replacement]}
    assert resilience._replacement_pod(k8s, old=old) == replacement


@pytest.mark.parametrize(
    ("stopping", "ready", "valid"),
    [
        ("2026-12-15T21:49:27Z", "2026-12-15T21:49:28Z", True),
        ("2026-12-15T21:49:29Z", "2026-12-15T21:49:28Z", False),
        ("2026-12-15T21:49:28Z", "2026-12-15T21:49:28Z", False),
        ("2026-12-15T21:49:27Z", None, False),
        ("invalid", "2026-12-15T21:49:28Z", False),
    ],
)
def test_resilience_overlap_uses_transition_times_and_saves_evidence(
    tmp_path: Path, stopping: str, ready: str | None, valid: bool
) -> None:
    replacement = {"metadata": {"name": "broker-0", "uid": "replacement"}}
    deleted = {"uid": "old", "deletionTimestamp": "2026-12-15T21:49:20Z", "deletionGracePeriodSeconds": 10}
    if valid:
        assert resilience._record_overlap(tmp_path, stopping, deleted, "old", replacement, ready) is not None
    else:
        with pytest.raises((AssertionError, RuntimeError), match="INCONCLUSIVE"):
            resilience._record_overlap(tmp_path, stopping, deleted, "old", replacement, ready)
    evidence = loads((tmp_path / "overlap.json").read_text())
    assert evidence["vm_stopping"] == stopping
    assert evidence["replacement"]["first_ready_at"] == ready


@pytest.mark.parametrize(
    ("stopping", "deleted", "uid"),
    [
        (
            "2026-12-15T21:49:09Z",
            {"uid": "old", "deletionTimestamp": "2026-12-15T21:49:20Z", "deletionGracePeriodSeconds": 10},
            "old",
        ),
        (
            "2026-12-15T21:49:10Z",
            {"uid": "old", "deletionTimestamp": "2026-12-15T21:49:20Z", "deletionGracePeriodSeconds": 10},
            "old",
        ),
        ("2026-12-15T21:49:11Z", {"uid": "old", "deletionTimestamp": "2026-12-15T21:49:20Z"}, "old"),
        (
            "2026-12-15T21:49:11Z",
            {"uid": "different", "deletionTimestamp": "2026-12-15T21:49:20Z", "deletionGracePeriodSeconds": 10},
            "old",
        ),
    ],
)
def test_resilience_rejects_unproven_stop_after_deletion(
    tmp_path: Path, stopping: str, deleted: dict[str, Any], uid: str
) -> None:
    with pytest.raises((AssertionError, RuntimeError), match="INCONCLUSIVE"):
        resilience._record_overlap(tmp_path, stopping, deleted, uid, None, None)
    assert loads((tmp_path / "overlap.json").read_text())["deleted_pod"]["uid"] == deleted["uid"]


def test_resilience_readiness_watch_keeps_first_owned_ready_across_flaps_and_replacements() -> None:
    owner = {"kind": "StrimziPodSet", "uid": "pool", "controller": True}

    def pod(uid: str, name: str, ready: str, timestamp: str) -> dict[str, Any]:
        return {
            "metadata": {"uid": uid, "name": name, "ownerReferences": [owner]},
            "status": {"conditions": [{"type": "Ready", "status": ready, "lastTransitionTime": timestamp}]},
        }

    old = pod("old", "broker-0", "True", "2026-12-15T21:40:00Z")
    events = [
        {"type": "ADDED", "object": old},
        {"type": "ADDED", "object": pod("other", "broker-1", "True", "2026-12-15T21:41:00Z")},
        {"type": "ADDED", "object": pod("new-1", "broker-0", "False", "2026-12-15T21:42:00Z")},
        {"type": "MODIFIED", "object": pod("new-1", "broker-0", "True", "2026-12-15T21:43:00Z")},
        {"type": "MODIFIED", "object": pod("new-1", "broker-0", "False", "2026-12-15T21:44:00Z")},
        {"type": "MODIFIED", "object": pod("new-1", "broker-0", "True", "2026-12-15T21:45:00Z")},
        {"type": "ADDED", "object": pod("new-2", "broker-0", "True", "2026-12-15T21:46:00Z")},
    ]
    found = resilience._first_ready_pod(events, old)
    assert found is not None
    assert found[0]["metadata"]["uid"] == "new-1"
    assert found[1] == "2026-12-15T21:43:00Z"


def test_resilience_requests_vm_stop_before_waiting_for_deletion_timestamp(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    stops: list[tuple[str, str]] = []
    grpc = SimpleNamespace(
        update_compute_instance_run_strategy=lambda *, ci_id, run_strategy: stops.append((ci_id, run_strategy))
    )
    hub = SimpleNamespace(
        get_json=lambda **_kwargs: {"spec": {"runStrategy": "Halted"}, "status": {"phase": "Running"}}
    )
    monkeypatch.setattr(resilience, "_delete_pod", lambda *_args: "")

    def deletion_stamp() -> str:
        assert stops == [("vm-1", "Halted")]
        return "2026-12-15T21:49:00Z"

    assert (
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "broker-0"}},
            directory=tmp_path,
            grpc=grpc,
            vm_id="vm-1",
            hub=hub,
            ci_name="vm-cr",
            phases=lambda: {"Running": "2026-12-15T21:40:00Z"},
            deleted_at=deletion_stamp,
            timeout=30,
        )
        == "2026-12-15T21:49:00Z"
    )
    evidence = loads((tmp_path / "coordination.json").read_text())
    assert evidence["deletion_timestamp_from_response"] is False
    assert evidence["pod_delete_call_seconds"] >= 0
    assert evidence["vm_stop_request_seconds"] >= 0


def test_resilience_delete_failure_propagates_after_staging_stop(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    stops: list[str] = []
    grpc = SimpleNamespace(update_compute_instance_run_strategy=lambda **_kwargs: stops.append("stopped"))
    hub = SimpleNamespace(
        get_json=lambda **_kwargs: {"spec": {"runStrategy": "Halted"}, "status": {"phase": "Running"}}
    )

    def fail_delete(*_args: object) -> str:
        raise RuntimeError("pod deletion failed")

    monkeypatch.setattr(resilience, "_delete_pod", fail_delete)
    with pytest.raises(RuntimeError, match="pod deletion failed"):
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "broker-0"}},
            directory=tmp_path,
            grpc=grpc,
            vm_id="vm-1",
            hub=hub,
            ci_name="vm-cr",
            phases=lambda: {"Running": "2026-12-15T21:40:00Z"},
            deleted_at=lambda: "",
            timeout=30,
        )
    assert stops == ["stopped"]


def test_resilience_does_not_restart_when_vm_already_stopping(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    deletions: list[str] = []
    monkeypatch.setattr(resilience, "_delete_pod", lambda *_args: deletions.append("deleted"))
    grpc = SimpleNamespace(update_compute_instance_run_strategy=lambda **_kwargs: None)
    hub = SimpleNamespace(
        get_json=lambda **_kwargs: {"spec": {"runStrategy": "Halted"}, "status": {"phase": "Stopping"}}
    )
    with pytest.raises(RuntimeError, match="VM stopped before pod deletion"):
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "broker-0"}},
            directory=tmp_path,
            grpc=grpc,
            vm_id="vm-1",
            hub=hub,
            ci_name="vm-cr",
            phases=lambda: {"Running": "start"},
            deleted_at=lambda: "",
            timeout=30,
        )
    assert not deletions


def test_resilience_records_first_deletion_of_original_uid() -> None:
    old = {"metadata": {"uid": "old"}}
    first = {"uid": "old", "deletionTimestamp": "2026-12-15T21:49:20Z", "deletionGracePeriodSeconds": 10}
    shortened = {"uid": "old", "deletionTimestamp": "2026-12-15T21:49:18Z", "deletionGracePeriodSeconds": 2}
    events = [
        {"type": "ADDED", "object": old},
        {"type": "MODIFIED", "object": {"metadata": {**first, "uid": "new"}}},
        {"type": "MODIFIED", "object": {"metadata": first}},
        {"type": "MODIFIED", "object": {"metadata": shortened}},
    ]
    assert resilience._first_deleted_pod(events, old) == first


def test_resilience_cleanup_accepts_original_pod_when_staging_fails() -> None:
    old = {
        "metadata": {"uid": "old", "name": "broker-0"},
        "status": {
            "phase": "Running",
            "containerStatuses": [{"ready": True}],
            "conditions": [{"type": "Ready", "status": "True"}],
        },
    }
    k8s = SimpleNamespace(namespace="kafka", list_json=lambda **_kwargs: {"items": [old]})
    assert resilience._target_restored(k8s, old=old)


def test_resilience_coordination_evidence_failure_does_not_change_outcome(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    monkeypatch.setattr(resilience, "_delete_pod", lambda *_args: "2026-12-15T21:49:00Z")

    def fail_write(_path: Path, _content: str) -> int:
        raise OSError("disk unavailable")

    monkeypatch.setattr(Path, "write_text", fail_write)
    grpc = SimpleNamespace(update_compute_instance_run_strategy=lambda **_kwargs: None)
    hub = SimpleNamespace(
        get_json=lambda **_kwargs: {"spec": {"runStrategy": "Halted"}, "status": {"phase": "Running"}}
    )
    assert (
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "broker-0"}},
            directory=tmp_path,
            grpc=grpc,
            vm_id="vm-1",
            hub=hub,
            ci_name="vm-cr",
            phases=lambda: {"Running": "2026-12-15T21:40:00Z"},
            deleted_at=lambda: "",
            timeout=30,
        )
        == "2026-12-15T21:49:00Z"
    )


def test_resilience_pod_watch_establishes_and_rejects_disconnect(monkeypatch: pytest.MonkeyPatch) -> None:
    owner = {"kind": "StrimziPodSet", "uid": "pool", "controller": True}
    old = {"metadata": {"uid": "old", "name": "broker-0", "ownerReferences": [owner]}}
    replacement = {
        "metadata": {"uid": "new", "name": "broker-0", "ownerReferences": [owner]},
        "status": {"conditions": [{"type": "Ready", "status": "True", "lastTransitionTime": "2026-12-15T21:49:28Z"}]},
    }

    class Process:
        running = True
        terminated = False

        def poll(self) -> int | None:
            return None if self.running else 1

        def terminate(self) -> None:
            self.running = False
            self.terminated = True

        def wait(self, timeout: int) -> int:
            return 0

    proc = Process()

    def start(_args: list[str], *, stdout: IO[str], stderr: IO[str]) -> Process:
        stdout.write(dumps({"type": "ADDED", "object": old}) + "\n")
        stdout.write(dumps({"type": "MODIFIED", "object": replacement}) + "\n")
        stdout.flush()
        return proc

    monkeypatch.setattr(resilience.subprocess, "Popen", start)
    k8s = SimpleNamespace(namespace="kafka", base_args=lambda: ["kubectl"])
    with resilience._watch_pod_readiness(k8s, old=old) as watch:
        assert watch.first_ready() == (replacement, "2026-12-15T21:49:28Z")
        proc.running = False
        with pytest.raises(RuntimeError, match="watch disconnected"):
            watch.first_ready()
    assert not proc.terminated  # Already disconnected; no process remains to terminate.


@pytest.mark.parametrize(
    ("scenario", "expected_tenant"),
    [
        ("parallel", None),
        ("mixed", None),
        ("missing", None),
        ("local_kcat_missing", None),
        ("invalid_delay", None),
        ("unreachable", None),
        ("lag_failure", None),
        ("lag_unavailable", None),
        ("mismatched_tenant", None),
        ("default_tenant", "tenant1"),
        ("custom_username", "tenant2"),
        ("matching_tenant", "tenant1"),
        ("no_committed_offset", "tenant1"),
    ],
)
def test_resilience_preflight(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, scenario: str, expected_tenant: str | None
) -> None:
    """Preflight chooses the E2E user's topics and blocks unsafe selections."""
    for name in resilience._REQUIRED:
        monkeypatch.setenv(name, "test")
    monkeypatch.setenv("OSAC_METERING_RESILIENCE_E2E", "true")
    monkeypatch.setenv("OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS", "480")
    monkeypatch.delenv("OSAC_RESILIENCE_TENANT", raising=False)
    monkeypatch.delenv("OSAC_JWT_USERNAME", raising=False)
    config = tmp_path / "kcat.conf"
    config.write_text("")
    monkeypatch.setenv("OSAC_RESILIENCE_KCAT_CONFIG", str(config))
    monkeypatch.setattr(e2e_conftest.shutil, "which", lambda _name: "/bin/kcat")
    monkeypatch.setattr(
        resilience,
        "_discover",
        lambda _hub: SimpleNamespace(
            brokers="broker:9093",
            event_prefix="osac.events.",
            kafka_namespace="kafka-ns",
            kafka_cluster="cluster",
            internal_brokers="broker:9093",
            echo_group="echo-group",
        ),
    )
    item = SimpleNamespace(path=Path(resilience.__file__), module=resilience, get_closest_marker=lambda _marker: None)
    items = [item]
    if scenario == "mixed":
        items.append(SimpleNamespace(path=tmp_path / "other_test.py"))
    if scenario == "missing":
        monkeypatch.delenv("KUBECONFIG")
    if scenario == "local_kcat_missing":
        monkeypatch.setattr(e2e_conftest.shutil, "which", lambda _name: None)
    if scenario == "invalid_delay":
        monkeypatch.setenv("OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS", "not-a-number")
    if scenario == "custom_username":
        monkeypatch.setenv("OSAC_JWT_USERNAME", "tenant2_admin")
    if scenario == "matching_tenant":
        monkeypatch.setenv("OSAC_RESILIENCE_TENANT", "tenant1")
    if scenario == "mismatched_tenant":
        monkeypatch.setenv("OSAC_RESILIENCE_TENANT", "tenant2")
    calls: list[str] = []

    def verify_topic(_self: KafkaEvidence, topic: str) -> None:
        calls.append(topic)
        if scenario == "unreachable":
            raise RuntimeError("offline")

    monkeypatch.setattr(KafkaEvidence, "verify_topic", verify_topic)
    monkeypatch.setattr(KafkaEvidence, "snapshot", lambda _self, _topic: [])
    monkeypatch.setattr(KafkaEvidence, "source_snapshot", lambda _self, _topic, **_kwargs: [])

    def sample_lag(_self: KafkaConsumerLag, _topic: str) -> dict[str, int]:
        if scenario == "lag_failure":
            raise CommandFailed(1, ["kubectl"], stderr="unauthorized")
        if scenario == "lag_unavailable":
            raise resilience_io.ConsumerLagUnavailable("no ready broker", "no_ready_broker")
        if scenario == "no_committed_offset":
            raise resilience_io.ConsumerLagUnavailable("no committed offset", "no_committed_offset")
        return {"lag": 0}

    monkeypatch.setattr(KafkaConsumerLag, "sample", sample_lag)
    options = SimpleNamespace(
        getoption=lambda name, **_kwargs: 2 if name == "numprocesses" and scenario == "parallel" else False, stash={}
    )
    session = SimpleNamespace(config=options, items=items)
    if expected_tenant is None:
        with pytest.raises(pytest.UsageError):
            e2e_conftest.pytest_collection_finish(session)
        if scenario == "unreachable":
            assert calls == ["osac.metering.heartbeat.tenant1"]
        elif scenario in ("lag_failure", "lag_unavailable"):
            assert calls == ["osac.metering.heartbeat.tenant1", "osac.metering.dlq.tenant1", "osac.events.tenant1"]
        else:
            assert calls == []
    else:
        e2e_conftest.pytest_collection_finish(session)
        assert calls == [
            f"osac.metering.heartbeat.{expected_tenant}",
            f"osac.metering.dlq.{expected_tenant}",
            f"osac.events.{expected_tenant}",
        ]
        assert options.stash[resilience._KAFKA_OBSERVER_KEY].args[:3] == ("kcat", "-F", str(config))


@pytest.mark.parametrize("scenario", ["success", "create_failure", "pod_create_failure", "preflight_failure"])
def test_resilience_preflight_cleans_up_automatic_credentials(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, scenario: str
) -> None:
    for name in resilience._REQUIRED:
        monkeypatch.setenv(name, "test")
    monkeypatch.setenv("OSAC_METERING_RESILIENCE_E2E", "true")
    monkeypatch.setenv("OSAC_RESILIENCE_KCAT_CONFIG", "/path/to/read-only-kcat.conf")
    monkeypatch.setenv("OSAC_RESILIENCE_DELIVERY_DELAY_SECONDS", "480")
    monkeypatch.delenv("OSAC_JWT_USERNAME", raising=False)
    monkeypatch.delenv("OSAC_RESILIENCE_TENANT", raising=False)
    monkeypatch.setattr(e2e_conftest.shutil, "which", lambda _name: None)
    monkeypatch.delenv("OSAC_RESILIENCE_KCAT_IMAGE", raising=False)
    monkeypatch.setattr(
        resilience,
        "_discover",
        lambda _hub: SimpleNamespace(
            brokers="broker:9093",
            kafka_namespace="kafka-ns",
            kafka_cluster="cluster",
            metering_pod="metering-1",
            event_prefix="osac.events.",
            echo_group="echo-group",
            internal_brokers="broker:9093",
        ),
    )
    calls: list[str] = []

    class Temporary:
        def __init__(self, **kwargs: object) -> None:
            assert kwargs["tenant"] == "tenant1"
            assert kwargs["consumer_group"] == "echo-group"
            self.name = "reader"
            calls.append("user-init")

        def create(self) -> Path:
            calls.append("user-create")
            if scenario == "create_failure":
                raise RuntimeError("create failed")
            (tmp_path / "ca.pem").write_text("public-ca")
            return tmp_path / "kcat.conf"

        def close(self) -> None:
            calls.append("user-close")

    class Pod:
        def __init__(self, **kwargs: object) -> None:
            assert kwargs["namespace"] == "kafka-ns"
            assert kwargs["secret_name"] == "reader" and kwargs["ca_bundle"] == "public-ca"
            self.config_path = "/work/kcat.conf"
            self.command_prefix = ("kubectl", "exec", "pod", "--")
            calls.append("pod-init")

        def create(self) -> None:
            calls.append("pod-create")
            if scenario == "pod_create_failure":
                raise RuntimeError("pod failed")

        def check(self) -> None:
            pass

        def close(self) -> None:
            calls.append("pod-close")

    def verify_topic(_self: KafkaEvidence, _topic: str) -> None:
        if scenario == "preflight_failure":
            raise RuntimeError("offline")

    monkeypatch.setattr(resilience_io, "TemporaryKafkaConfig", Temporary)
    monkeypatch.setattr(resilience_io, "TemporaryKcatPod", Pod)
    monkeypatch.setattr(KafkaEvidence, "verify_topic", verify_topic)
    monkeypatch.setattr(KafkaEvidence, "snapshot", lambda _self, _topic: [])
    monkeypatch.setattr(KafkaEvidence, "source_snapshot", lambda _self, _topic, **_kwargs: [])
    monkeypatch.setattr(KafkaConsumerLag, "sample", lambda _self, _topic: {"lag": 0})
    item = SimpleNamespace(path=Path(resilience.__file__), module=resilience, get_closest_marker=lambda _marker: None)
    with contextlib.ExitStack() as cleanup:
        options = SimpleNamespace(getoption=lambda _name, **_kwargs: False, stash={}, add_cleanup=cleanup.callback)
        session = SimpleNamespace(config=options, items=[item])
        if scenario == "success":
            e2e_conftest.pytest_collection_finish(session)
            observer = options.stash[resilience._KAFKA_OBSERVER_KEY]
            assert observer.args[:6] == ("kubectl", "exec", "pod", "--", "kcat", "-F")
        else:
            with pytest.raises(pytest.UsageError):
                e2e_conftest.pytest_collection_finish(session)
        expected = ["user-init", "user-create"]
        if scenario != "create_failure":
            expected += ["pod-init", "pod-create"]
        assert calls == expected
    if scenario != "create_failure":
        expected.append("pod-close")
    expected.append("user-close")
    assert calls == expected


def _temporary_kafka_hub() -> SimpleNamespace:
    pod = {
        "spec": {
            "containers": [
                {
                    "name": "metering",
                    "env": [
                        {"name": "KAFKA_TLS_CA_CERT", "value": "/etc/kafka-ca/root.pem"},
                        {"name": "KAFKA_BROKERS", "value": "bootstrap.kafka-ns.svc:9093"},
                    ],
                    "volumeMounts": [{"name": "ca", "mountPath": "/etc/kafka-ca"}],
                }
            ],
            "volumes": [
                {"name": "ca", "configMap": {"name": "cluster-ca", "items": [{"key": "bundle", "path": "root.pem"}]}}
            ],
        }
    }

    def get_json(*, resource: str, name: str, namespace: str | None = None) -> dict[str, Any]:
        if resource == "pod" and name == "metering-1":
            return pod
        if resource == "configmap" and name == "cluster-ca":
            return {"data": {"bundle": "-----BEGIN CERTIFICATE-----\npublic-ca\n"}}
        if resource == "kafka.kafka.strimzi.io" and name == "cluster" and namespace == "kafka-ns":
            return {
                "spec": {
                    "kafka": {"listeners": [{"port": 9093, "tls": True, "authentication": {"type": "scram-sha-512"}}]}
                }
            }
        if resource == "secret" and namespace == "kafka-ns":
            return {
                "metadata": {"ownerReferences": [{"kind": "KafkaUser", "name": name, "uid": "created-uid"}]},
                "data": {"password": base64.b64encode(b"example-reader-password").decode()},
            }
        raise AssertionError((resource, name, namespace))

    return SimpleNamespace(namespace="osac", base_args=lambda: ["kubectl"], get_json=get_json)


@pytest.mark.parametrize("failure", [None, "bad_secret", "wrong_secret_owner", "changed_uid"])
def test_temporary_kafka_config_is_scoped_private_and_cleaned(
    monkeypatch: pytest.MonkeyPatch, failure: str | None
) -> None:
    hub = _temporary_kafka_hub()
    original_get = hub.get_json

    def get_json(**kwargs: object) -> dict[str, Any]:
        if kwargs["resource"] == "secret" and failure == "bad_secret":
            secret = original_get(**kwargs)
            secret["data"]["password"] = "not-base64!"
            return secret
        if kwargs["resource"] == "secret" and failure == "wrong_secret_owner":
            secret = original_get(**kwargs)
            secret["metadata"]["ownerReferences"][0]["uid"] = "other-uid"
            return secret
        return original_get(**kwargs)

    hub.get_json = get_json
    temporary = TemporaryKafkaConfig(
        hub=hub,
        namespace="kafka-ns",
        cluster="cluster",
        meter_pod="metering-1",
        tenant="tenant1",
        consumer_group="echo-group",
    )
    created: list[dict[str, Any]] = []
    deleted: list[dict[str, Any]] = []

    def command(_self: TemporaryKafkaConfig, *args: str, data: dict[str, Any]) -> str:
        if args[0] == "create":
            created.append(data)
            return dumps({"metadata": {"uid": "created-uid"}})
        assert args[0] == "delete"
        deleted.append(data)
        return "{}"

    def fake_run(*args: str, **_kwargs: object) -> str:
        if "get" in args:
            return dumps(
                {
                    "metadata": {
                        "uid": "changed-uid" if failure == "changed_uid" else "created-uid",
                        "labels": {"osac.openshift.io/test-run": temporary.run_id},
                    }
                }
            )
        assert "wait" in args
        return ""

    monkeypatch.setattr(TemporaryKafkaConfig, "_command", command)
    monkeypatch.setattr(resilience_io, "run", fake_run)
    if failure in ("bad_secret", "wrong_secret_owner"):
        with pytest.raises(
            RuntimeError, match="password is unavailable" if failure == "bad_secret" else "unexpected owner"
        ):
            temporary.create()
        assert temporary.directory is not None
        directory = Path(temporary.directory.name)
    else:
        config = temporary.create()
        directory = config.parent
        assert config.stat().st_mode & 0o777 == 0o600
        assert directory.stat().st_mode & 0o777 == 0o700
        assert "sasl.username=" + temporary.name in config.read_text()
        assert "example-reader-password" in config.read_text()
    acl = created[0]["spec"]["authorization"]["acls"]
    assert [entry["resource"]["name"] for entry in acl] == [
        "osac.metering.heartbeat.tenant1",
        "osac.metering.dlq.tenant1",
        "osac.events.tenant1",
        "echo-group",
    ]
    assert all(entry["operations"] == ["Read", "Describe"] for entry in acl[:3])
    assert acl[3]["resource"]["type"] == "group" and acl[3]["operations"] == ["Describe"]
    if failure == "changed_uid":
        with pytest.raises(RuntimeError, match="refusing to delete changed Kafka user"):
            temporary.close()
        assert not deleted
    else:
        temporary.close()
        assert deleted == [{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": "created-uid"}}]
    assert not directory.exists()


def test_temporary_kafka_user_collision_does_not_delete_existing_user(monkeypatch: pytest.MonkeyPatch) -> None:
    temporary = TemporaryKafkaConfig(
        hub=_temporary_kafka_hub(), namespace="kafka-ns", cluster="cluster", meter_pod="metering-1", tenant="tenant1"
    )
    temporary.attempted = True
    monkeypatch.setattr(
        resilience_io.subprocess,
        "run",
        lambda *_args, **_kwargs: SimpleNamespace(returncode=1, stderr="Error from server (AlreadyExists)", stdout=""),
    )
    with pytest.raises(CommandFailed):
        temporary._command("create", "-f", "-", data={})
    assert not temporary.attempted
    temporary.close()


def test_temporary_kafka_config_refuses_a_different_listener() -> None:
    hub = _temporary_kafka_hub()
    original_get = hub.get_json

    def get_json(**kwargs: object) -> dict[str, Any]:
        if kwargs["resource"] == "kafka.kafka.strimzi.io":
            return {
                "spec": {
                    "kafka": {"listeners": [{"port": 9092, "tls": True, "authentication": {"type": "scram-sha-512"}}]}
                }
            }
        return original_get(**kwargs)

    hub.get_json = get_json
    temporary = TemporaryKafkaConfig(
        hub=hub, namespace="kafka-ns", cluster="cluster", meter_pod="metering-1", tenant="tenant1"
    )
    with pytest.raises(RuntimeError, match="TLS/SCRAM-SHA-512 listener"):
        temporary.create()
    assert not temporary.attempted
    assert temporary.directory is None


def test_kcat_pod_uses_scoped_secret_and_uid_guarded_cleanup(monkeypatch: pytest.MonkeyPatch) -> None:
    state: dict[str, Any] = {"container_id": "container-1", "restart_count": 0}
    hub = SimpleNamespace(base_args=lambda: ["kubectl"])
    pod = TemporaryKcatPod(
        hub=hub,
        namespace="kafka-ns",
        secret_name="reader-secret",
        username="reader",
        ca_bundle="-----BEGIN CERTIFICATE-----\npublic-ca\n",
    )
    metadata = {
        "name": pod.name,
        "namespace": pod.namespace,
        "uid": "pod-uid",
        "labels": {"osac.openshift.io/test-run": pod.run_id},
    }

    def get_json(**_kwargs: object) -> dict[str, Any]:
        return {
            "metadata": metadata,
            "status": {
                "phase": "Running",
                "conditions": [{"type": "Ready", "status": "True"}],
                "containerStatuses": [
                    {
                        "name": "kcat",
                        "ready": True,
                        "containerID": state["container_id"],
                        "restartCount": state["restart_count"],
                    }
                ],
            },
        }

    hub.get_json = get_json
    created: list[dict[str, Any]] = []
    deleted: list[dict[str, Any]] = []
    calls: list[tuple[str, ...]] = []

    def command(_self: TemporaryKcatPod, *args: str, data: dict[str, Any]) -> str:
        if args[0] == "create":
            created.append(data)
            return dumps({"metadata": metadata})
        assert args[:3] == ("delete", "--raw", f"/api/v1/namespaces/kafka-ns/pods/{pod.name}")
        deleted.append(data)
        return "{}"

    def fake_run(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return dumps({"metadata": metadata}) if "get" in args else ""

    monkeypatch.setattr(TemporaryKcatPod, "_command", command)
    monkeypatch.setattr(resilience_io, "run", fake_run)
    pod.create()
    manifest = created[0]
    spec = manifest["spec"]
    container = spec["containers"][0]
    assert spec["automountServiceAccountToken"] is False
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["capabilities"]["drop"] == ["ALL"]
    assert any(volume.get("secret", {}).get("secretName") == "reader-secret" for volume in spec["volumes"])
    assert {entry["name"] for entry in container["env"]} == {"KAFKA_CA", "KAFKA_USERNAME"}
    assert pod.command_prefix == ("kubectl", "exec", "-n", "kafka-ns", pod.name, "--")
    pod.check()
    state["restart_count"] = 1
    with pytest.raises(RuntimeError, match="restarted or changed"):
        pod.check()
    state["restart_count"] = 0
    pod.close()
    assert deleted == [{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": "pod-uid"}}]
    assert any("--for=delete" in call for call in calls)


def test_kcat_pod_does_not_delete_a_replacement(monkeypatch: pytest.MonkeyPatch) -> None:
    pod = TemporaryKcatPod(
        hub=SimpleNamespace(base_args=lambda: ["kubectl"]),
        namespace="kafka-ns",
        secret_name="reader-secret",
        username="reader",
        ca_bundle="-----BEGIN CERTIFICATE-----\npublic-ca\n",
    )
    pod.attempted, pod.uid = True, "original-uid"
    monkeypatch.setattr(
        resilience_io,
        "run",
        lambda *_args, **_kwargs: dumps(
            {"metadata": {"uid": "replacement-uid", "labels": {"osac.openshift.io/test-run": pod.run_id}}}
        ),
    )
    with pytest.raises(RuntimeError, match="refusing to delete changed Kafka observer pod"):
        pod.close()


def test_kafka_reader_uses_pod_exec_and_checks_observer(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    event = _heartbeat("event-1", START, START + timedelta(minutes=1), "60.000000")
    record = {"topic": "heartbeat", "partition": 0, "offset": 5, "payload": dumps(event)}
    commands: list[tuple[str, ...]] = []
    checks: list[str] = []
    prefix = ("kubectl", "exec", "-n", "kafka-ns", "observer", "--")

    def fake_run(*args: str, **_kwargs: object) -> str:
        commands.append(args)
        return dumps(record)

    @contextlib.contextmanager
    def fake_process(*args: str, stdout: IO[str], **_kwargs: object) -> Iterator[SimpleNamespace]:
        commands.append(args)
        stdout.write(dumps(record) + "\n")
        stdout.flush()
        yield SimpleNamespace(poll=lambda: None)

    monkeypatch.setattr(resilience_io, "run", fake_run)
    monkeypatch.setattr(resilience_io, "managed_process", fake_process)
    kafka = KafkaEvidence(
        brokers="broker:9093", config="/work/kcat.conf", prefix=prefix, check=lambda: checks.append("check")
    )
    assert kafka.snapshot("heartbeat", offset=5) == [record]
    reader = kafka.reader(topic="heartbeat", offset=5, directory=tmp_path)
    with reader.running():
        assert reader.receipts() == [(5, event)]
    assert len(checks) >= 5
    assert len(commands) == 2
    assert all(command[: len(prefix)] == prefix for command in commands)


def _discovery_client() -> SimpleNamespace:
    meter = {
        "metadata": {"name": "metering-1", "labels": {"app.kubernetes.io/component": "metering"}},
        "spec": {
            "containers": [
                {
                    "name": "metering",
                    "env": [
                        {"name": "KAFKA_BROKERS", "value": "kafka-cluster-kafka-bootstrap.kafka-ns.svc:9093"},
                        {"name": "KAFKA_SASL_USERNAME", "value": "metering-user"},
                        {"name": "KAFKA_EVENT_TOPIC_PREFIX", "value": "osac.events."},
                    ],
                }
            ],
            "initContainers": [{"name": "fetch-kafka-secrets", "env": [{"name": "SOURCE_NS", "value": "kafka-ns"}]}],
        },
    }
    routes = [
        {
            "metadata": {"name": "metering-test-adapter"},
            "spec": {"host": "adapter.example", "to": {"kind": "Service", "name": "osac-metering-echo-adapter"}},
        },
        {
            "metadata": {"name": "other"},
            "spec": {"host": "other.example", "to": {"kind": "Service", "name": "different-service"}},
        },
    ]

    def get_json(*, resource: str, name: str, namespace: str | None = None) -> dict[str, Any]:
        if resource == "pod" and name == "metering-1":
            return meter
        if resource == "endpoints" and name == "osac-metering-echo-adapter":
            return {"subsets": [{"addresses": [{"targetRef": {"kind": "Pod", "name": "echo-1", "uid": "echo-uid"}}]}]}
        if resource == "pod" and name == "echo-1":
            return {
                "metadata": {"uid": "echo-uid"},
                "spec": {
                    "containers": [
                        {"name": "echo-adapter", "env": [{"name": "KAFKA_CONSUMER_GROUP", "value": "echo-group"}]}
                    ]
                },
            }
        if resource == "kafkauser.kafka.strimzi.io" and name == "metering-user" and namespace == "kafka-ns":
            return {"metadata": {"labels": {"strimzi.io/cluster": "kafka-cluster"}}}
        raise AssertionError((resource, name, namespace))

    def list_json(*, resource: str, namespace: str | None = None) -> dict[str, Any]:
        assert namespace == "osac"
        return {"items": {"pods": [meter], "routes": routes}[resource]}

    return SimpleNamespace(namespace="osac", get_json=get_json, list_json=list_json)


@pytest.fixture
def discovery_environment(monkeypatch: pytest.MonkeyPatch) -> None:
    for name in (
        "OSAC_RESILIENCE_METERING_POD",
        "OSAC_RESILIENCE_KAFKA_NAMESPACE",
        "OSAC_RESILIENCE_KAFKA_CLUSTER",
        "OSAC_RESILIENCE_BROKERS",
        "OSAC_RESILIENCE_KAFKA_POD",
        "METERING_ADAPTER_URL",
    ):
        monkeypatch.delenv(name, raising=False)


def test_resilience_discovers_metering_kafka_and_adapter(discovery_environment: None) -> None:
    result = resilience._discover(_discovery_client())
    assert result == resilience._Discovery(
        "metering-1",
        "kafka-ns",
        "kafka-cluster",
        "kafka-cluster-kafka-bootstrap.kafka-ns.svc:9093",
        "http://adapter.example",
        "osac.events.",
        "kafka-cluster-kafka-bootstrap.kafka-ns.svc:9093",
        "echo-group",
    )


def test_resilience_discovery_accepts_explicit_addresses(
    discovery_environment: None, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("OSAC_RESILIENCE_METERING_POD", "metering-1")
    monkeypatch.setenv("OSAC_RESILIENCE_BROKERS", "external-kafka:9093")
    monkeypatch.setenv("METERING_ADAPTER_URL", "https://external-adapter")
    result = resilience._discover(_discovery_client())
    assert result.brokers == "external-kafka:9093"
    assert result.adapter_url == "https://external-adapter"


def test_resilience_discovery_ignores_old_instruction_placeholders(
    discovery_environment: None, monkeypatch: pytest.MonkeyPatch
) -> None:
    for name in (
        "OSAC_RESILIENCE_METERING_POD",
        "OSAC_RESILIENCE_KAFKA_NAMESPACE",
        "OSAC_RESILIENCE_KAFKA_CLUSTER",
        "OSAC_RESILIENCE_BROKERS",
        "METERING_ADAPTER_URL",
    ):
        monkeypatch.setenv(name, "REPLACE_WITH_VALUE")
    result = resilience._discover(_discovery_client())
    assert result.brokers == "kafka-cluster-kafka-bootstrap.kafka-ns.svc:9093"
    assert result.adapter_url == "http://adapter.example"


@pytest.mark.parametrize("name", ["OSAC_RESILIENCE_KAFKA_NAMESPACE", "OSAC_RESILIENCE_KAFKA_CLUSTER"])
def test_resilience_discovery_rejects_other_kafka_cluster(
    discovery_environment: None, monkeypatch: pytest.MonkeyPatch, name: str
) -> None:
    monkeypatch.setenv(name, "wrong")
    with pytest.raises(RuntimeError, match="differs from the metering deployment"):
        resilience._discover(_discovery_client())


def test_resilience_discovery_rejects_unrelated_metering_brokers(discovery_environment: None) -> None:
    client = _discovery_client()
    meter = client.list_json(resource="pods", namespace="osac")["items"][0]
    meter["spec"]["containers"][0]["env"][0]["value"] = "other-kafka.kafka-ns.svc:9093"
    with pytest.raises(RuntimeError, match="brokers do not identify the discovered Kafka cluster"):
        resilience._discover(client)


def test_resilience_discovery_rejects_ambiguous_metering_pods(discovery_environment: None) -> None:
    client = _discovery_client()
    list_original = client.list_json

    def duplicate_pods(*, resource: str, namespace: str | None = None) -> dict[str, Any]:
        result = list_original(resource=resource, namespace=namespace)
        return {"items": result["items"] * 2} if resource == "pods" else result

    client.list_json = duplicate_pods
    with pytest.raises(RuntimeError, match="exactly one metering pod"):
        resilience._discover(client)


def test_resilience_discovery_rejects_ambiguous_adapter_routes(discovery_environment: None) -> None:
    client = _discovery_client()
    list_original = client.list_json

    def duplicate_routes(*, resource: str, namespace: str | None = None) -> dict[str, Any]:
        result = list_original(resource=resource, namespace=namespace)
        return {"items": result["items"] * 2} if resource == "routes" else result

    client.list_json = duplicate_routes
    with pytest.raises(RuntimeError, match="one identifiable echo adapter route"):
        resilience._discover(client)


def test_resilience_discovers_only_the_partition_leader(discovery_environment: None) -> None:
    def pod(name: str, cluster: str, broker: str) -> dict[str, Any]:
        return {"metadata": {"name": name, "labels": {"strimzi.io/cluster": cluster, "strimzi.io/broker-role": broker}}}

    items = [pod("kafka-0", "kafka-cluster", "true"), pod("kafka-1", "kafka-cluster", "true")]
    items += [pod("other-1", "other-cluster", "true"), pod("operator-1", "kafka-cluster", "false")]
    client = SimpleNamespace(namespace="kafka-ns", list_json=lambda **_kwargs: {"items": items})
    assert resilience._broker_name(client, cluster="kafka-cluster", leader=1) == "kafka-1"
    items.append(pod("duplicate-1", "kafka-cluster", "true"))
    with pytest.raises(RuntimeError, match="does not identify one broker"):
        resilience._broker_name(client, cluster="kafka-cluster", leader=1)


def _patch_billing_waits(monkeypatch: pytest.MonkeyPatch) -> None:
    """Make the billing journeys' Kubernetes and gRPC waits instant no-ops."""
    monkeypatch.setattr(billing, "wait_for_cr", lambda **_kwargs: "cr-vm-7")
    for wait_name in ("wait_for_provision", "wait_for_running", "wait_for_deletion", "wait_for_grpc_removal"):
        monkeypatch.setattr(billing, wait_name, lambda **_kwargs: None)


def test_creation_journey_uses_the_typed_heartbeat(monkeypatch: pytest.MonkeyPatch) -> None:
    """An early untyped heartbeat stays the cached answer after its reversal and
    the typed replacement arrive: the journey must wait for the typed one
    instead of inspecting the first cached heartbeat."""
    early = _heartbeat("early", START, START + timedelta(seconds=15), "15.000000", instance_type=None, project=None)
    reversal = _heartbeat(
        "reverse-early", START, START + timedelta(seconds=15), "-15.000000", instance_type=None, project=None
    )
    typed = _heartbeat("typed", START, START + timedelta(minutes=1), "60.000000", project=None)
    collector = _serve(monkeypatch, [early, reversal, typed])
    cli = SimpleNamespace(
        create_compute_instance=lambda **_kwargs: "vm-7",
        delete_compute_instance=lambda **_kwargs: None,
        default_instance_type="m-small",
    )
    for wait_name in ("wait_for_provision", "wait_for_running", "wait_for_deletion", "wait_for_grpc_removal"):
        monkeypatch.setattr(creation, wait_name, lambda **_kwargs: None)
    monkeypatch.setattr(creation, "wait_for_cr", lambda **_kwargs: "cr-vm-7")
    monkeypatch.delenv("OSAC_FULFILLMENT_TRUST_E2E", raising=False)

    creation.test_compute_instance_lifecycle(
        cli=cli,
        grpc=SimpleNamespace(list_compute_instance_ids=lambda: ["vm-7"]),
        k8s_hub_client=SimpleNamespace(get_compute_instance_vm_namespace=lambda **_kwargs: "vm-ns"),
        k8s_virt_client=SimpleNamespace(get_vmi_creation_timestamp=lambda **_kwargs: "2026-10-05T10:00:05Z"),
        vm_template="vm-template",
        default_network_attachment={},
        metering=collector,
    )


def test_envelope_journey_waits_for_two_typed_heartbeats(monkeypatch: pytest.MonkeyPatch) -> None:
    """An early untyped heartbeat and its reversal satisfy a wait for any two
    events: the envelope journey's second-heartbeat poll must wait for two
    intervals of the typed meter."""
    early = _heartbeat("early", START, START + timedelta(seconds=15), "15.000000", instance_type=None)
    reversal = _heartbeat("reverse-early", START, START + timedelta(seconds=15), "-15.000000", instance_type=None)
    typed1 = _heartbeat("typed-1", START, START + timedelta(minutes=1), "60.000000")
    typed2 = _heartbeat("typed-2", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    calls = 0

    def fetch(*_args: object) -> list[dict[str, Any]]:
        nonlocal calls
        calls += 1
        return [early, reversal, typed1] if calls < 3 else [early, reversal, typed1, typed2]

    collector = MeteringCollector(base_url="http://echo-adapter.example.test")
    monkeypatch.setattr(collector, "_fetch_events", fetch)
    _patch_billing_waits(monkeypatch)
    monkeypatch.setattr(billing.time, "sleep", lambda *_args: None)

    billing.test_metering_heartbeat_envelope(
        cli=SimpleNamespace(
            default_instance_type="m-small",
            create_compute_instance=lambda **_kwargs: "vm-7",
            delete_compute_instance=lambda **_kwargs: None,
        ),
        grpc=SimpleNamespace(),
        # The journey's cleanup reads the CR's deletion timestamp before the
        # patched waits remove it.
        k8s_hub_client=SimpleNamespace(get_jsonpath=lambda **_kwargs: "2026-10-05T10:03:00Z"),
        vm_template="vm-template",
        metering_network_attachment={},
        metering=collector,
        metering_project="billing",
    )


def test_expect_no_project_rejects_a_project_dimension(monkeypatch: pytest.MonkeyPatch) -> None:
    """With the mode set, a heartbeat that carries a project dimension fails
    validation: the resource was created without a project, so the dimension
    is misattribution, not a permission to skip the check."""
    heartbeat = _heartbeat("with-project", START, START + timedelta(minutes=1), "60.000000")
    collector = _serve(monkeypatch, [heartbeat])
    collector.expect_no_project()

    with pytest.raises(AssertionError, match="project"):
        collector.verify_event(heartbeat, resource_id="vm-7")


def test_expect_no_project_accepts_a_heartbeat_without_a_project(monkeypatch: pytest.MonkeyPatch) -> None:
    """With the mode set, a heartbeat that carries no project dimension passes
    the full structure validation: absence is asserted, not tolerated."""
    heartbeat = _heartbeat("no-project", START, START + timedelta(minutes=1), "60.000000", project=None)
    collector = _serve(monkeypatch, [heartbeat])
    collector.expect_no_project()

    collector.verify_event(heartbeat, resource_id="vm-7")


def test_verify_accepts_reversed_history_returned_after_its_replacement(monkeypatch: pytest.MonkeyPatch) -> None:
    """Tied interval starts leave validation ordered by fetch order: a typed
    replacement returned before the untyped history it reverses must not make
    validation demand the type on that canceled history."""
    typed = _heartbeat("typed", START, START + timedelta(minutes=1), "60.000000")
    early = _heartbeat("early", START, START + timedelta(seconds=15), "15.000000", instance_type=None)
    reversal = _heartbeat("reverse-early", START, START + timedelta(seconds=15), "-15.000000", instance_type=None)
    collector = _serve(monkeypatch, [typed, early, reversal])

    collector.expect(HEARTBEAT_TYPE, "vm-7", resource_kind=WaitResourceKind.COMPUTE_INSTANCE)
    collector.verify()


def _corrected_stop_events() -> list[dict[str, Any]]:
    """A stop at second 45: a full round through second 60, then the negative
    correction that cancels the 15 seconds past the stop. Net usage: 45."""
    return [
        _heartbeat("one", START, START + timedelta(seconds=30), "30.000000"),
        _heartbeat("overshoot", START + timedelta(seconds=30), START + timedelta(seconds=60), "30.000000"),
        _heartbeat("correction", START + timedelta(seconds=45), START + timedelta(seconds=60), "-15.000000"),
    ]


def test_stop_journey_accepts_corrected_net_usage(monkeypatch: pytest.MonkeyPatch) -> None:
    """A full interval through second 60 plus a negative 15-second correction
    for a stop at second 45 is correct billing: the journey must judge the net
    per dimension, not the raw interval ends."""
    events = _corrected_stop_events()
    assert sum(Decimal(event["data"]["usage"]["quantity"]) for event in events) == Decimal("45")
    collector = _serve(monkeypatch, events)
    _patch_billing_waits(monkeypatch)
    # The journey waits for the net billed end to go quiet; clamp the quiet
    # window to zero so the check needs no wall time but still runs the real
    # helper against the synthetic trace.
    original_wait_for_billing_end = MeteringCollector.wait_for_billing_end

    def immediate_wait_for_billing_end(
        self: MeteringCollector, resource_id: str, *, deletion: datetime, timeout: int = 600
    ) -> datetime:
        return original_wait_for_billing_end(self, resource_id, deletion=deletion, quiet=0, timeout=timeout)

    monkeypatch.setattr(MeteringCollector, "wait_for_billing_end", immediate_wait_for_billing_end)
    # The silence window is polled for its whole duration; clamp it to zero so
    # the harness check needs no wall time (it still runs its polling loop once).
    original_assert_no_events = MeteringCollector.assert_no_events

    def immediate_assert_no_events(
        self: MeteringCollector, event_type: str, resource_id: str, *, since: str, within: int = 60
    ) -> None:
        original_assert_no_events(self, event_type, resource_id, since=since, within=0)

    monkeypatch.setattr(MeteringCollector, "assert_no_events", immediate_assert_no_events)
    monkeypatch.setattr(
        billing, "datetime", SimpleNamespace(now=lambda *_args, **_kwargs: START + timedelta(seconds=40))
    )
    grpc = SimpleNamespace(
        update_compute_instance_run_strategy=lambda **_kwargs: None,
        get_compute_instance=lambda **_kwargs: {
            "object": {
                "status": {
                    "state": "COMPUTE_INSTANCE_STATE_STOPPED",
                    # Fulfillment observed STOPPED 10s after the CR's Stopping
                    # phase; the journey must anchor on Stopping, not this.
                    "stateTransitionTime": (START + timedelta(seconds=55)).isoformat(),
                }
            }
        },
    )

    @contextlib.contextmanager
    def watch_phase_transition(**_kwargs: object) -> Iterator[Callable[[], dict[str, str]]]:
        def phase_snapshot() -> dict[str, str]:
            return {
                "Stopping": (START + timedelta(seconds=45)).isoformat(),
                "Stopped": (START + timedelta(seconds=55)).isoformat(),
            }

        yield phase_snapshot

    def get_jsonpath(**_kwargs: object) -> str:
        return "2026-10-05T10:03:00Z"

    billing.test_metering_stop_ends_billing(
        cli=SimpleNamespace(
            default_instance_type="m-small",
            create_compute_instance=lambda **_kwargs: "vm-7",
            delete_compute_instance=lambda **_kwargs: None,
        ),
        grpc=grpc,
        # The cleanup reads the CR's deletion timestamp before the patched
        # waits remove it.
        k8s_hub_client=SimpleNamespace(
            get_compute_instance_vm_namespace=lambda **_kwargs: "vm-ns",
            get_jsonpath=get_jsonpath,
            watch_phase_transition=watch_phase_transition,
        ),
        k8s_virt_client=SimpleNamespace(get_vm_printable_status=lambda **_kwargs: "Stopped"),
        vm_template="vm-template",
        metering_network_attachment={},
        metering=collector,
        metering_project="billing",
    )


def test_billing_end_wait_requires_the_late_correction(monkeypatch: pytest.MonkeyPatch) -> None:
    """An overshoot that stays visible is not the billed end: the helper must
    wait for the correction even after the quiet window has elapsed."""
    overshoot = _corrected_stop_events()[:2]
    correction = _corrected_stop_events()[2]
    stop = START + timedelta(seconds=45)
    calls = 0

    def fetch(*_args: object) -> list[dict[str, Any]]:
        nonlocal calls
        calls += 1
        return overshoot if calls == 1 else [*overshoot, correction]

    collector = MeteringCollector(base_url="http://echo-adapter.example.test")
    monkeypatch.setattr(collector, "_fetch_events", fetch)
    monkeypatch.setattr(metering_core.time, "sleep", lambda *_args: None)

    end = collector.wait_for_billing_end("vm-7", deletion=stop, quiet=0, timeout=5)

    assert calls == 2, f"the helper returned before the correction landed on call {calls}"
    assert end == stop


def test_billing_end_wait_retries_transient_fetch_errors(monkeypatch: pytest.MonkeyPatch) -> None:
    """A dropped echo-adapter connection is retried by the polling wait, not
    raised as a test failure."""
    events = _corrected_stop_events()
    calls = 0

    def fetch(*_args: object) -> list[dict[str, Any]]:
        nonlocal calls
        calls += 1
        if calls == 1:
            raise OSError("Remote end closed connection without response")
        return events

    collector = MeteringCollector(base_url="http://echo-adapter.example.test")
    monkeypatch.setattr(collector, "_fetch_events", fetch)
    monkeypatch.setattr(metering_core.time, "sleep", lambda *_args: None)

    end = collector.wait_for_billing_end("vm-7", deletion=START + timedelta(seconds=45), quiet=0, timeout=5)

    assert calls == 2, f"the helper gave up after {calls} fetch attempt(s)"
    assert end == START + timedelta(seconds=45)


def test_billing_end_wait_allows_a_named_late_meter(monkeypatch: pytest.MonkeyPatch) -> None:
    """BMaaS allocation may bill until the host is released, after the
    recorded deletion; consumption must still end at the anchor."""
    events = [
        _heartbeat("allocation", START, START + timedelta(minutes=1), "60.000000", meter="allocation"),
        _heartbeat("consumption", START, START + timedelta(seconds=45), "45.000000", meter="consumption"),
    ]
    collector = _serve(monkeypatch, events)
    monkeypatch.setattr(metering_core.time, "sleep", lambda *_args: None)

    end = collector.wait_for_billing_end(
        "vm-7", deletion=START + timedelta(seconds=45), late_meters={"allocation"}, quiet=0, timeout=5
    )

    assert end == START + timedelta(minutes=1)


def test_billing_end_wait_accepts_one_second_of_clock_slop(monkeypatch: pytest.MonkeyPatch) -> None:
    """A final interval one second past the recorded boundary is the clock
    truncation the callers already tolerate, not an uncorrected overshoot."""
    collector = _serve(monkeypatch, _corrected_stop_events())
    monkeypatch.setattr(metering_core.time, "sleep", lambda *_args: None)

    end = collector.wait_for_billing_end("vm-7", deletion=START + timedelta(seconds=44), quiet=0, timeout=5)

    assert end == START + timedelta(seconds=45)


def test_billing_end_wait_honors_the_quiet_window(monkeypatch: pytest.MonkeyPatch) -> None:
    """The helper must keep watching for a correction for the quiet window,
    not return on the first stable sample."""
    collector = _serve(monkeypatch, _corrected_stop_events())
    monkeypatch.setattr(metering_core.time, "sleep", lambda *_args: None)
    stop = START + timedelta(seconds=45)
    started = metering_core.time.monotonic()

    end = collector.wait_for_billing_end("vm-7", deletion=stop, quiet=1, timeout=5)

    elapsed = metering_core.time.monotonic() - started
    assert end == stop
    assert elapsed >= 1, f"the helper returned after {elapsed:.3f}s, before the quiet window"


def test_assert_no_events_accepts_canceled_net_usage(monkeypatch: pytest.MonkeyPatch) -> None:
    """A full interval past the halt and the correction that cancels it are both
    immutable history: silence must be judged on the net, not on raw ends."""
    collector = _serve(monkeypatch, _corrected_stop_events())

    collector.assert_no_events(HEARTBEAT_TYPE, "vm-7", since=(START + timedelta(seconds=45)).isoformat(), within=0)


def test_resize_journey_nets_canceled_old_type_tails(monkeypatch: pytest.MonkeyPatch) -> None:
    """A round that ran before the resize was folded bills the old type past the
    transition, and a negative correction cancels the tail: the raw old-type
    intervals look noncontiguous and overlapping, the net does not."""
    old_type = "resize-small"
    new_type = "resize-medium"
    old_events = [
        _heartbeat("old-1", START, START + timedelta(minutes=1), "60.000000", instance_type=old_type),
        _heartbeat(
            "old-2", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000", instance_type=old_type
        ),
        _heartbeat(
            "old-cancel",
            START + timedelta(seconds=75),
            START + timedelta(minutes=2),
            "-45.000000",
            instance_type=old_type,
        ),
    ]
    new_events = [
        _heartbeat(
            "new-1",
            START + timedelta(seconds=90),
            START + timedelta(minutes=2, seconds=30),
            "60.000000",
            instance_type=new_type,
        )
    ]
    collector = _serve(monkeypatch, old_events + new_events)
    _patch_billing_waits(monkeypatch)
    monkeypatch.setattr(billing, "wait_for_restart", lambda **_kwargs: None)
    monkeypatch.setattr(
        billing, "_observe_phase_leaves_running", lambda *_args, **_kwargs: START + timedelta(seconds=61)
    )
    monkeypatch.setattr(billing.time, "sleep", lambda *_args: None)
    moments = iter([START + timedelta(seconds=60), START + timedelta(seconds=90)])
    monkeypatch.setattr(billing, "datetime", SimpleNamespace(now=lambda *_args, **_kwargs: next(moments)))
    conditions = iter(["True", "False"])
    k8s_hub_client = SimpleNamespace(
        get_compute_instance_condition_status=lambda **_kwargs: next(conditions),
        get_compute_instance_last_restarted_at=lambda **_kwargs: "2026-10-05T10:00:00Z",
    )

    billing.test_metering_resize_splits_dimensions(
        cli=SimpleNamespace(
            create_compute_instance=lambda **_kwargs: "vm-7", delete_compute_instance=lambda **_kwargs: None
        ),
        grpc=SimpleNamespace(
            update_compute_instance_instance_type=lambda **_kwargs: {"warnings": []},
            update_restart=lambda **_kwargs: None,
        ),
        k8s_hub_client=k8s_hub_client,
        vm_template="vm-template",
        metering_network_attachment={},
        metering=collector,
        metering_project="billing",
        small_resize_instance_type=old_type,
        medium_instance_type=new_type,
    )


def test_envelope_journey_cleans_up_the_vm_when_a_setup_wait_fails(monkeypatch: pytest.MonkeyPatch) -> None:
    """A setup wait that times out after the VM exists must still delete it:
    cleanup is registered before the first wait, not after the last."""

    def never_created(**_kwargs: object) -> str:
        raise TimeoutError("Kubernetes resource did not appear")

    deleted: list[str] = []
    cli = SimpleNamespace(
        create_compute_instance=lambda **_kwargs: "vm-7",
        delete_compute_instance=lambda **kwargs: deleted.append(kwargs["uuid"]),
    )
    monkeypatch.setattr(billing, "wait_for_cr", never_created)
    for wait_name in ("wait_for_provision", "wait_for_running", "wait_for_deletion", "wait_for_grpc_removal"):
        monkeypatch.setattr(billing, wait_name, lambda **_kwargs: None)

    with pytest.raises(TimeoutError, match="did not appear"):
        billing.test_metering_heartbeat_envelope(
            cli=cli,
            grpc=SimpleNamespace(),
            k8s_hub_client=SimpleNamespace(),
            vm_template="vm-template",
            metering_network_attachment={},
            metering=None,
            metering_project="billing",
        )
    assert deleted == ["vm-7"], f"created resource escaped cleanup: deletes were {deleted}"


def test_billing_account_id_treats_missing_and_empty_as_absent() -> None:
    """The topic omits the key when the tenant has no id; an empty string is the same."""
    assert billing_account_id({"data": {}}) is None
    assert billing_account_id({"data": {"external_billing_account_id": ""}}) is None
    assert billing_account_id({"data": {"external_billing_account_id": "acct-1"}}) == "acct-1"


def test_published_heartbeats_keep_their_billing_account_when_later_ones_change() -> None:
    """FR-4 on the topic: a later heartbeat with a new account does not rewrite earlier ones."""
    earlier = _heartbeat("acct-1-beat", START, START + timedelta(minutes=1), "60.000000")
    earlier["data"]["external_billing_account_id"] = "acct-1"
    later = _heartbeat("acct-2-beat", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    later["data"]["external_billing_account_id"] = "acct-2"
    published = {earlier["id"]: billing_account_id(earlier)}
    topic = [earlier, later]
    still = {event["id"]: billing_account_id(event) for event in topic}
    assert still[later["id"]] == "acct-2"
    for event_id, account in published.items():
        assert still[event_id] == account


def _script_event_reads(
    monkeypatch: pytest.MonkeyPatch, *responses: list[dict[str, Any]] | Exception | None
) -> tuple[MeteringCollector, list[float]]:
    """Script GET responses and failures below the collector's inner retry loop."""
    remaining = iter(responses)
    now = 0.0
    read_times: list[float] = []

    def sleep(seconds: float) -> None:
        nonlocal now
        now += seconds

    def urlopen(_request: object, *, timeout: int) -> BytesIO:
        read_times.append(now)
        response = next(remaining)
        if response is None:
            raise RemoteDisconnected("Remote end closed connection without response")
        if isinstance(response, Exception):
            raise response
        return BytesIO(dumps(response).encode())

    clock = SimpleNamespace(monotonic=lambda: now, sleep=sleep)
    monkeypatch.setattr("tests.e2e.core.metering.time", clock)
    monkeypatch.setattr("tests.e2e.core.runner.time", clock)
    monkeypatch.setattr("tests.e2e.core.metering.urlopen", urlopen)
    return MeteringCollector(base_url="http://echo-adapter.example.test"), read_times


def _run_restart_journey(
    monkeypatch: pytest.MonkeyPatch, collector: MeteringCollector, *, requested: datetime, running_again: datetime
) -> None:
    monkeypatch.setattr(restart, "wait_for_cr", lambda **_kwargs: "cr-vm-7")
    for wait_name in ("wait_for_running", "wait_for_restart", "wait_for_deletion", "wait_for_grpc_removal"):
        monkeypatch.setattr(restart, wait_name, lambda **_kwargs: None)
    monkeypatch.setattr(restart, "wait_for_new_vmi", lambda **_kwargs: running_again.isoformat())
    moments = iter([requested, running_again])
    monkeypatch.setattr(restart, "datetime", SimpleNamespace(now=lambda **_kwargs: next(moments)))
    restart_stamps = iter(["", requested.strftime("%Y-%m-%dT%H:%M:%SZ")])

    restart.test_compute_instance_restart(
        cli=SimpleNamespace(
            create_compute_instance=lambda **_kwargs: "vm-7", delete_compute_instance=lambda **_kwargs: None
        ),
        grpc=SimpleNamespace(update_restart=lambda **_kwargs: None),
        k8s_hub_client=SimpleNamespace(
            get_compute_instance_vm_namespace=lambda **_kwargs: "vm-test",
            get_compute_instance_last_restarted_at=lambda **_kwargs: next(restart_stamps),
            get_jsonpath=lambda **_kwargs: "False",
        ),
        k8s_virt_client=SimpleNamespace(get_vmi_creation_timestamp=lambda **_kwargs: START.isoformat()),
        vm_template="vm-template",
        default_network_attachment={},
        metering=collector,
    )


@pytest.fixture
def restart_heartbeats() -> tuple[datetime, datetime, list[dict[str, Any]], list[dict[str, Any]]]:
    requested = START + timedelta(seconds=60)
    running_again = requested + timedelta(seconds=30)
    initial = [_heartbeat("initial", START, requested, "60.000000", project=None)]
    resumed = _heartbeat("resumed", running_again, running_again + timedelta(seconds=60), "60.000000", project=None)
    return requested, running_again, initial, [*initial, resumed]


def test_restart_billing_poll_recovers_after_disconnected_read(
    monkeypatch: pytest.MonkeyPatch,
    restart_heartbeats: tuple[datetime, datetime, list[dict[str, Any]], list[dict[str, Any]]],
) -> None:
    requested, running_again, initial, resumed = restart_heartbeats
    uncorrected = [*resumed, _heartbeat("overrun", requested, running_again, "30.000000", project=None)]
    gap_start = requested + timedelta(seconds=10)
    corrected = [*uncorrected, _heartbeat("correction", gap_start, running_again, "-20.000000", project=None)]
    collector, read_times = _script_event_reads(
        monkeypatch, initial, initial, uncorrected, None, None, None, uncorrected, corrected
    )

    _run_restart_journey(monkeypatch, collector, requested=requested, running_again=running_again)

    assert read_times == [0, 0, 0, 0, 2, 4, 16, 26]


def test_restart_billing_poll_fails_if_reads_keep_disconnecting(
    monkeypatch: pytest.MonkeyPatch,
    restart_heartbeats: tuple[datetime, datetime, list[dict[str, Any]], list[dict[str, Any]]],
) -> None:
    requested, running_again, initial, resumed = restart_heartbeats
    collector, read_times = _script_event_reads(monkeypatch, initial, initial, resumed, *([None] * (45 * 3)))

    with pytest.raises(StuckState, match=r"billed span of vm-7 to cross the restart.*RemoteDisconnected") as error:
        _run_restart_journey(monkeypatch, collector, requested=requested, running_again=running_again)

    assert isinstance(error.value.__cause__, RemoteDisconnected)
    assert len(read_times) == 3 + 45 * 3
    assert error.value.elapsed_s == 45 * 6 + 44 * 10


def test_restart_billing_poll_propagates_other_read_errors(
    monkeypatch: pytest.MonkeyPatch,
    restart_heartbeats: tuple[datetime, datetime, list[dict[str, Any]], list[dict[str, Any]]],
) -> None:
    requested, running_again, initial, resumed = restart_heartbeats
    denied = [PermissionError("forbidden read") for _ in range(3)]
    collector, read_times = _script_event_reads(monkeypatch, initial, initial, resumed, *denied)

    with pytest.raises(PermissionError, match="forbidden read"):
        _run_restart_journey(monkeypatch, collector, requested=requested, running_again=running_again)

    assert read_times == [0, 0, 0, 0, 2, 4]


def test_heartbeat_with_dimensions_recovers_after_disconnected_read(monkeypatch: pytest.MonkeyPatch) -> None:
    after = START + timedelta(minutes=1)
    early = _heartbeat("early", START, after, "60.000000")
    untyped = _heartbeat("untyped", after, after + timedelta(minutes=1), "60.000000", instance_type=None)
    matching = _heartbeat("matching", after, after + timedelta(minutes=1), "60.000000")
    nonmatching = [early, untyped]
    collector, read_times = _script_event_reads(monkeypatch, None, None, None, nonmatching, [*nonmatching, matching])

    event = collector.heartbeat_with_dimensions(
        "vm-7", {"instance_type": "m-small"}, resource_kind=WaitResourceKind.COMPUTE_INSTANCE, after=after, timeout=30
    )

    assert event == matching
    assert read_times == [0, 2, 4, 16, 26]


@pytest.mark.parametrize("disconnected", [True, False], ids=["unavailable", "missing"])
def test_heartbeat_with_dimensions_timeout_distinguishes_disconnected_reads(
    monkeypatch: pytest.MonkeyPatch, disconnected: bool
) -> None:
    responses: list[list[dict[str, Any]] | None] = [None] * 6 if disconnected else [[], []]
    collector, read_times = _script_event_reads(monkeypatch, *responses)

    with pytest.raises(StuckState, match="heartbeat of vm-7 with dimensions") as error:
        collector.heartbeat_with_dimensions(
            "vm-7", {"instance_type": "m-small"}, resource_kind=WaitResourceKind.COMPUTE_INSTANCE, timeout=20
        )

    if disconnected:
        assert "RemoteDisconnected" in str(error.value)
        assert isinstance(error.value.__cause__, RemoteDisconnected)
        assert read_times == [0, 2, 4, 16, 18, 20]
    else:
        assert error.value.__cause__ is None
        assert read_times == [0, 10]


def test_assert_no_events_recovers_after_disconnected_read(monkeypatch: pytest.MonkeyPatch) -> None:
    collector, read_times = _script_event_reads(monkeypatch, None, None, None, [], [], [])

    collector.assert_no_events(HEARTBEAT_TYPE, "vm-7", since=START.isoformat(), within=18)

    assert read_times == [0, 2, 4, 11, 16, 18]


@pytest.mark.parametrize("initial_read_succeeds", [True, False], ids=["earlier-sample", "persistent"])
def test_assert_no_events_fails_if_deadline_read_disconnects(
    monkeypatch: pytest.MonkeyPatch, initial_read_succeeds: bool
) -> None:
    initial: list[list[dict[str, Any]] | None] = [[]] if initial_read_succeeds else [None] * 3
    collector, read_times = _script_event_reads(monkeypatch, *initial, None, None, None)

    with pytest.raises(TimeoutError, match="metering event read failed at the 10s deadline") as error:
        collector.assert_no_events(HEARTBEAT_TYPE, "vm-7", since=START.isoformat(), within=10)

    assert isinstance(error.value.__cause__, RemoteDisconnected)
    assert read_times == ([0, 5, 7, 9] if initial_read_succeeds else [0, 2, 4, 10, 12, 14])


@pytest.mark.parametrize("within, recovered_at", [(30, 11), (10, 10)], ids=["before-deadline", "at-deadline"])
def test_assert_no_events_checks_for_overbilling_after_disconnected_read(
    monkeypatch: pytest.MonkeyPatch, within: int, recovered_at: int
) -> None:
    overbilled = _heartbeat("overbilled", START, START + timedelta(minutes=1), "60.000000")
    collector, read_times = _script_event_reads(monkeypatch, None, None, None, [overbilled])

    with pytest.raises(AssertionError, match="but net usage past it is"):
        collector.assert_no_events(HEARTBEAT_TYPE, "vm-7", since=START.isoformat(), within=within)

    assert read_times == [0, 2, 4, recovered_at]
