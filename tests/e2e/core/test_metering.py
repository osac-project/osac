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
import sys
import tempfile
from collections.abc import Callable, Iterator
from copy import deepcopy
from datetime import UTC, datetime, timedelta
from decimal import Decimal
from http.client import RemoteDisconnected
from io import BytesIO, StringIO
from json import dumps, loads
from pathlib import Path
from types import SimpleNamespace
from typing import IO, Any

import pytest

from tests.e2e import conftest as e2e_conftest
from tests.e2e.core import metering as metering_core
from tests.e2e.core import metering_resilience_io as resilience_io
from tests.e2e.core.failures import E2EFailure, Kind
from tests.e2e.core.metering import HEARTBEAT_TYPE, MeteringCollector, billing_account_id
from tests.e2e.core.metering_resilience import UnsupportedHeartbeatType, reconcile_usage
from tests.e2e.core.metering_resilience_io import (
    DurableReader,
    EchoCapture,
    KafkaConsumerLag,
    KafkaEvidence,
    KafkaTopicPending,
    ManagedKafkaCredentials,
    TemporaryKafkaConfig,
    TemporaryKcatPod,
)
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, StuckState
from tests.e2e.core.wait_kinds import WaitResourceKind
from tests.e2e.vmaas.regression import test_metering_restart as resilience
from tests.e2e.vmaas.sanity import test_compute_instance_creation as creation
from tests.e2e.vmaas.sanity import test_compute_instance_restart as restart
from tests.e2e.vmaas.sanity import test_metering_billing as billing

START = datetime(2026, 10, 5, 10, tzinfo=UTC)
TEST_READER_PASSWORD = "test-reader-password"
TEST_PRIVATE_PASSWORD = "private-password"
TEST_EXAMPLE_READER_PASSWORD = "example-reader-password"


def _heartbeat(
    event_id: str,
    start: datetime,
    end: datetime,
    quantity: str,
    *,
    meter: str = "compute",
    instance_type: str | None = "m-small",
    project: str | None = "billing",
    event_type: str = HEARTBEAT_TYPE,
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
        "type": event_type,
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


@pytest.mark.parametrize(
    "versions",
    [
        ("osac.resource.heartbeat.v1", "osac.resource.heartbeat.v1"),
        ("osac.resource.heartbeat.v2", "osac.resource.heartbeat.v2"),
        ("osac.resource.heartbeat.v1", "osac.resource.heartbeat.v2"),
    ],
    ids=["v1", "v2", "mixed"],
)
def test_resilience_reconciles_supported_heartbeat_versions(versions: tuple[str, str]) -> None:
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000", event_type=versions[0])
    second = _heartbeat(
        "second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000", event_type=versions[1]
    )
    original = loads(dumps([first, second]))
    assert (
        reconcile_usage(
            [first, loads(dumps(first)), second],
            [loads(dumps(first)), loads(dumps(second))],
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[(START, START + timedelta(minutes=2))],
            tolerance=timedelta(0),
        )
        == 1
    )
    assert [first, second] == original


@pytest.mark.parametrize("version", ["osac.resource.heartbeat.v1", "osac.resource.heartbeat.v2"])
def test_resilience_checks_dimensions_for_each_supported_version(version: str) -> None:
    event = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000", project=None, event_type=version)
    event["data"]["billing_dimensions"]["boot_disk_size_gib"] = "20"
    resilience._verify_dimensions(
        [event],
        resource_id="vm-7",
        tenant="tenant1",
        deployment="test/deployment",
        image="rhel-9",
        instance_type="m-small",
    )
    event["data"]["billing_dimensions"]["image"] = "wrong-image"
    with pytest.raises(AssertionError, match="incorrect image dimension"):
        resilience._verify_dimensions(
            [event],
            resource_id="vm-7",
            tenant="tenant1",
            deployment="test/deployment",
            image="rhel-9",
            instance_type="m-small",
        )


def test_collector_still_rejects_v1_by_default() -> None:
    event = _heartbeat(
        "first", START, START + timedelta(minutes=1), "60.000000", event_type="osac.resource.heartbeat.v1"
    )
    with pytest.raises(AssertionError, match="Wrong type"):
        MeteringCollector._validate_structure(event, "vm-7")


def _check_healthy_interval(monkeypatch: pytest.MonkeyPatch, events: list[dict[str, Any]]) -> None:
    ticks = iter((0.0, 181.0))
    monkeypatch.setattr(resilience, "time", SimpleNamespace(monotonic=lambda: next(ticks)))

    def check_once(fn: Callable[[], bool], **_kwargs: object) -> None:
        assert fn(), "the running usage did not cover the expected interval"

    monkeypatch.setattr(resilience, "_wait", check_once)
    reader = SimpleNamespace(applications=lambda: events)
    echo = SimpleNamespace(check=lambda: None)
    resilience._healthy_interval(reader, echo, resource_id="vm-7", start=START, seconds=180, timeout=900)


@pytest.mark.parametrize(
    "versions",
    [
        ("osac.resource.heartbeat.v1",) * 3,
        ("osac.resource.heartbeat.v2",) * 3,
        ("osac.resource.heartbeat.v1", "osac.resource.heartbeat.v2", "osac.resource.heartbeat.v1"),
    ],
    ids=["v1", "v2", "mixed"],
)
def test_resilience_baseline_accepts_supported_versions(
    monkeypatch: pytest.MonkeyPatch, versions: tuple[str, str, str]
) -> None:
    events = [
        _heartbeat(
            str(i), START + timedelta(minutes=i), START + timedelta(minutes=i + 1), "60.000000", event_type=version
        )
        for i, version in enumerate(versions)
    ]
    _check_healthy_interval(monkeypatch, events)


def test_resilience_baseline_rejects_unknown_version_without_waiting() -> None:
    events = [
        _heartbeat(
            str(i),
            START + timedelta(minutes=i),
            START + timedelta(minutes=i + 1),
            "60.000000",
            event_type="osac.resource.heartbeat.v1",
        )
        for i in range(3)
    ]
    events.append(
        _heartbeat("unknown", START, START + timedelta(minutes=1), "60.000000", event_type="osac.resource.heartbeat.v3")
    )
    attempts = 0

    def applications() -> list[dict[str, Any]]:
        nonlocal attempts
        attempts += 1
        return events

    with pytest.raises(UnsupportedHeartbeatType, match=r"heartbeat\.v3"):
        resilience._healthy_interval(
            SimpleNamespace(applications=applications),
            SimpleNamespace(check=lambda: None),
            resource_id="vm-7",
            start=START,
            seconds=180,
            timeout=2,
        )
    assert attempts == 1


@pytest.mark.parametrize("where", ["records", "applications"])
def test_resilience_rejects_unknown_versions_when_reconciling(where: str) -> None:
    event = _heartbeat(
        "first", START, START + timedelta(minutes=1), "60.000000", event_type="osac.resource.heartbeat.v1"
    )
    unknown = loads(dumps(event))
    unknown["type"] = "osac.resource.heartbeat.v3"
    records = [unknown if where == "records" else event]
    applications = [unknown if where == "applications" else event]
    attempts = 0

    def complete() -> bool:
        nonlocal attempts
        attempts += 1
        return (
            reconcile_usage(
                records,
                applications,
                resource_id="vm-7",
                tenant="tenant1",
                running_spans=[(START, START + timedelta(minutes=1))],
                tolerance=timedelta(0),
            )
            == 0
        )

    with pytest.raises(UnsupportedHeartbeatType, match=r"heartbeat\.v3"):
        resilience._wait(
            complete,
            description="complete usage",
            kind=WaitResourceKind.HEARTBEAT,
            resource_id="vm-7",
            timeout=2,
            delay=1,
        )
    assert attempts == 1


def test_resilience_ignores_other_resources_with_unknown_versions() -> None:
    event = _heartbeat(
        "first", START, START + timedelta(minutes=1), "60.000000", event_type="osac.resource.heartbeat.v1"
    )
    unrelated = _heartbeat(
        "other", START, START + timedelta(minutes=1), "60.000000", event_type="osac.resource.heartbeat.v3"
    )
    unrelated["osacresourceid"] = unrelated["data"]["resource_id"] = "vm-other"
    assert (
        reconcile_usage(
            [event, unrelated],
            [event, unrelated],
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[(START, START + timedelta(minutes=1))],
            tolerance=timedelta(0),
        )
        == 0
    )


@pytest.mark.parametrize("where", ["replay", "application"])
def test_resilience_rejects_version_changes_to_the_same_event(where: str) -> None:
    event = _heartbeat(
        "first", START, START + timedelta(minutes=1), "60.000000", event_type="osac.resource.heartbeat.v1"
    )
    changed = loads(dumps(event))
    changed["type"] = "osac.resource.heartbeat.v2"
    records = [event, changed] if where == "replay" else [event]
    applications = [event] if where == "replay" else [changed]
    with pytest.raises(AssertionError, match=r"conflicting contents|differs from Kafka event"):
        reconcile_usage(
            records,
            applications,
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[(START, START + timedelta(minutes=1))],
            tolerance=timedelta(0),
        )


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
@pytest.mark.parametrize(
    "versions",
    [
        ("osac.resource.heartbeat.v1", "osac.resource.heartbeat.v1"),
        ("osac.resource.heartbeat.v2", "osac.resource.heartbeat.v2"),
        ("osac.resource.heartbeat.v1", "osac.resource.heartbeat.v2"),
    ],
    ids=["v1", "v2", "mixed"],
)
def test_resilience_rejects_lost_or_duplicate_usage(problem: str, versions: tuple[str, str]) -> None:
    """Missing, duplicated and incorrectly attributed usage must not pass."""
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000", event_type=versions[0])
    second = _heartbeat(
        "second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000", event_type=versions[1]
    )
    records = [first, second]
    applications = [first, second]
    if problem == "lost":
        applications = [first]
    elif problem == "double_applied":
        applications = [first, first, second]
    elif problem == "overlap":
        duplicate_charge = _heartbeat("extra", START, START + timedelta(minutes=1), "60.000000", event_type=versions[0])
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


def test_reader_snapshot_uses_one_ledger_state(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    second = _heartbeat("second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    reader = DurableReader(
        KafkaEvidence(brokers="broker:9093", config="config"), topic="heartbeat", offset=5, directory=tmp_path
    )
    reader.process = SimpleNamespace(poll=lambda: None)

    def record(offset: int, event: dict[str, Any]) -> str:
        return dumps({"topic": "heartbeat", "partition": 0, "offset": offset, "payload": dumps(event)}) + "\n"

    reader.path.write_text(record(5, first))
    drain = reader.drain
    calls = 0

    def delayed_replay() -> None:
        nonlocal calls
        drain()
        if calls == 0:
            with reader.path.open("a") as output:
                output.write(record(6, second))
        calls += 1

    monkeypatch.setattr(reader, "drain", delayed_replay)
    try:
        assert reader.snapshot() == ([(5, first)], [first])
        assert reader.snapshot() == ([(5, first), (6, second)], [first, second])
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
        f"sasl.username=reader\nsasl.password={TEST_READER_PASSWORD}\nssl.ca.location={ca}\n"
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
        assert TEST_READER_PASSWORD not in " ".join(args)
        script = str(kwargs["input"])
        assert TEST_READER_PASSWORD not in script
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
    assert commands[0][-5:] == ("sh", "-c", KafkaConsumerLag._JSHELL_COMMAND, "osac-kafka-lag", "/opt/kafka/libs")


def test_managed_and_local_kafka_credentials_produce_identical_properties(tmp_path: Path) -> None:
    ca_bundle = (
        "-----BEGIN CERTIFICATE-----\nfirst\n-----END CERTIFICATE-----\n\n"
        "-----BEGIN CERTIFICATE-----\nsecond\n-----END CERTIFICATE-----\n"
    )
    ca_file = tmp_path / "ca.pem"
    ca_file.write_text(ca_bundle)
    config = tmp_path / "kcat.conf"
    config.write_text(
        "security.protocol=SASL_SSL\nsasl.mechanism=SCRAM-SHA-512\n"
        f"sasl.username=reader\nsasl.password={TEST_READER_PASSWORD}\nssl.ca.location={ca_file}\n"
    )
    managed = ManagedKafkaCredentials(username="reader", password=TEST_READER_PASSWORD, ca_bundle=ca_bundle)
    kwargs = {
        "hub": SimpleNamespace(base_args=lambda: ["kubectl"]),
        "namespace": "kafka-ns",
        "cluster": "cluster",
        "brokers": "broker:9093",
        "group": "echo-group",
    }
    assert (
        KafkaConsumerLag(**kwargs, config=managed)._properties()
        == KafkaConsumerLag(**kwargs, config=config)._properties()
    )
    assert managed.ca_bundle == ca_bundle
    assert TEST_READER_PASSWORD not in repr(managed) and ca_bundle not in repr(managed)


def test_managed_credentials_stay_private_in_pytest_comparisons(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    secrets = {
        "OSAC_TEST_PASSWORD_A": "comparison-password-a",
        "OSAC_TEST_PASSWORD_B": "comparison-password-b",
        "OSAC_TEST_CA_A": "comparison-ca-a",
        "OSAC_TEST_CA_B": "comparison-ca-b",
    }
    for name, value in secrets.items():
        monkeypatch.setenv(name, value)
    test_file = tmp_path / "test_comparison.py"
    test_file.write_text(
        "import os\n"
        "from tests.e2e.core.metering_resilience_io import ManagedKafkaCredentials\n"
        "def test_comparison():\n"
        "    left = ManagedKafkaCredentials('user', os.environ['OSAC_TEST_PASSWORD_A'], os.environ['OSAC_TEST_CA_A'])\n"
        "    right = ManagedKafkaCredentials('user', os.environ['OSAC_TEST_PASSWORD_B'],\n"
        "                                    os.environ['OSAC_TEST_CA_B'])\n"
        "    assert left == right\n"
    )
    result = subprocess.run(
        [sys.executable, "-m", "pytest", "--noconftest", "-o", "addopts=", "-vv", "--tb=short", str(test_file)],
        cwd=Path(__file__).resolve().parents[3],
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )
    output = result.stdout + result.stderr
    assert result.returncode == 1 and "1 failed" in output
    assert all(value not in output for value in secrets.values())


@pytest.mark.parametrize("missing", ["sasl.username", "sasl.password"])
def test_consumer_lag_validates_local_credentials_before_reading_ca(tmp_path: Path, missing: str) -> None:
    ca_path = tmp_path / "nonexistent-sensitive-ca-path"
    values = {
        "security.protocol": "SASL_SSL",
        "sasl.mechanism": "SCRAM-SHA-512",
        "sasl.username": "reader",
        "sasl.password": TEST_READER_PASSWORD,
        "ssl.ca.location": str(ca_path),
    }
    del values[missing]
    config = tmp_path / "kcat.conf"
    config.write_text("\n".join(f"{key}={value}" for key, value in values.items()))
    consumer = KafkaConsumerLag(
        hub=SimpleNamespace(), namespace="kafka", cluster="cluster", brokers="broker:9093", group="group", config=config
    )
    with pytest.raises(ValueError, match="requires a SASL_SSL") as exc:
        consumer._properties()
    assert str(ca_path) not in str(exc.value)


def test_consumer_lag_rejects_bad_local_credential_before_reading_ca(tmp_path: Path) -> None:
    ca_path = tmp_path / "nonexistent-sensitive-ca-path"
    config = tmp_path / "kcat.conf"
    config.write_text(
        "security.protocol=SASL_SSL\nsasl.mechanism=SCRAM-SHA-512\n"
        f"sasl.username=reader\nsasl.password=bad\x00password\nssl.ca.location={ca_path}\n"
    )
    consumer = KafkaConsumerLag(
        hub=SimpleNamespace(), namespace="kafka", cluster="cluster", brokers="broker:9093", group="group", config=config
    )
    with pytest.raises(ValueError, match="unsupported Kafka credential format") as exc:
        consumer._properties()
    assert str(ca_path) not in str(exc.value)


def test_consumer_lag_script_encodes_untrusted_java_source_values() -> None:
    values = ('password=ë"\\u000a\\"; System.exit(1);', 'broker"\\value', 'group"\\value', 'topic"\\value')
    script = KafkaConsumerLag._script(*values)
    for value in values:
        assert value not in script
        assert base64.b64encode(value.encode()).decode() in script


def test_java_cluster_id_query_uses_independent_broker_without_group_access(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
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
    monkeypatch.setattr(KafkaConsumerLag, "_properties", lambda _self: TEST_PRIVATE_PASSWORD)

    def query(_args: tuple[str, ...], **kwargs: object) -> SimpleNamespace:
        script = str(kwargs["input"])
        assert "describeCluster().clusterId()" in script
        assert "listConsumerGroupOffsets" not in script
        assert TEST_PRIVATE_PASSWORD not in script
        return SimpleNamespace(stdout="OSAC_CLUSTER_ID abc_123\n", stderr="")

    monkeypatch.setattr(resilience_io.subprocess, "run", query)
    lag = KafkaConsumerLag(
        hub=SimpleNamespace(base_args=lambda: ["kubectl"]),
        namespace="kafka-ns",
        cluster="cluster",
        brokers="bootstrap:9093",
        group="unused",
        config=tmp_path / "unused",
    )
    assert lag.cluster_id() == "abc_123"


def test_consumer_lag_resolves_jar_classpath_before_launch(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    """Exercise the shell used in the broker rather than mocking the command."""
    libs = tmp_path / "kafka libs"
    libs.mkdir()
    for name in ("kafka-a.jar", "kafka-b.jar"):
        (libs / name).touch()
    fake_jshell = tmp_path / "jshell"
    fake_jshell.write_text("#!/bin/sh\nprintf '%s\\n' \"$@\"\ncat\n")
    fake_jshell.chmod(0o755)
    monkeypatch.setenv("PATH", f"{tmp_path}:/usr/bin:/bin")
    result = subprocess.run(
        ["sh", "-c", KafkaConsumerLag._JSHELL_COMMAND, "test", str(libs)],
        input="query on stdin\n",
        capture_output=True,
        text=True,
        check=True,
        timeout=10,
    )
    assert result.stdout.splitlines() == [
        "--class-path",
        f"{libs / 'kafka-a.jar'}:{libs / 'kafka-b.jar'}",
        "--feedback",
        "silent",
        "-",
        "query on stdin",
    ]
    for jar in libs.iterdir():
        jar.unlink()
    result = subprocess.run(
        ["sh", "-c", KafkaConsumerLag._JSHELL_COMMAND, "test", str(libs)],
        input="query on stdin\n",
        capture_output=True,
        text=True,
        timeout=10,
    )
    assert result.returncode != 0 and "JARs not found" in result.stderr


@pytest.mark.parametrize("output", ["", "7\n"])
def test_kafka_probe_reads_at_most_one_record_without_payload(monkeypatch: pytest.MonkeyPatch, output: str) -> None:
    calls: list[tuple[str, ...]] = []
    checks: list[str] = []

    def command(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return output

    monkeypatch.setattr(resilience_io, "run", command)
    observer = KafkaEvidence(brokers="broker:9093", config="config", check=lambda: checks.append("checked"))
    observer.probe("heartbeat")
    assert checks == ["checked", "checked"]
    args = calls[0]
    assert args[args.index("-c") + 1] == "1"
    assert args[args.index("-f") + 1] == r"%o\n"
    assert "-e" in args and "-E" not in args
    assert args[args.index("-o") + 1] == "beginning"
    assert "allow.auto.create.topics=false" in args


@pytest.mark.parametrize(
    "output", ["heartbeat [0] offset -1\n", "wrong [0] offset 2\n", "", "heartbeat [0] offset 2 error\n"]
)
def test_kafka_end_offset_rejects_invalid_results(monkeypatch: pytest.MonkeyPatch, output: str) -> None:
    monkeypatch.setattr(resilience_io, "run", lambda *_args, **_kwargs: output)
    observer = KafkaEvidence(brokers="broker:9093", config="config")
    with pytest.raises(RuntimeError, match="end offset"):
        observer.end_offset("heartbeat")


def test_kafka_end_offset_uses_broker_watermark(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list[tuple[str, ...]] = []
    monkeypatch.setattr(
        resilience_io, "run", lambda *args, **_kwargs: calls.append(args) or "heartbeat [0] offset 12\n"
    )
    observer = KafkaEvidence(brokers="broker:9093", config="config")
    assert observer.end_offset("heartbeat") == 12
    assert calls[0][-5:] == ("-Q", "-t", "heartbeat:0:-1", "-X", "allow.auto.create.topics=false")


def test_kafka_observer_redacts_all_broker_addresses_from_command_and_error(monkeypatch: pytest.MonkeyPatch) -> None:
    brokers = ("private-broker-a.example:9093", "private-broker-b.example:9093")
    observer = KafkaEvidence(brokers=",".join(brokers), config="config")

    def fail(args: tuple[str, ...], **_kwargs: object) -> None:
        raise subprocess.CalledProcessError(1, args, stderr=f"{brokers[0]} and {brokers[1]} unavailable")

    monkeypatch.setattr(resilience_io.subprocess, "run", fail)
    with pytest.raises(CommandFailed) as exc:
        observer.verify_topic("heartbeat")
    rendered = str(exc.value)
    assert all(host not in rendered and host not in " ".join(exc.value.cmd) for host in brokers)
    assert rendered.count("<redacted>") >= 2


@pytest.mark.parametrize("method", ["verify_topic", "probe", "end_offset", "snapshot", "source_snapshot"])
@pytest.mark.parametrize("diagnostic", ["authentication error from advertised-broker.example:9093", ""])
def test_kafka_failures_do_not_disclose_advertised_host_or_partial_payload(
    monkeypatch: pytest.MonkeyPatch, method: str, diagnostic: str
) -> None:
    observer = KafkaEvidence(brokers="bootstrap.example:9093", config="config")

    def fail(args: tuple[str, ...], **_kwargs: object) -> None:
        raise subprocess.CalledProcessError(
            1, args, output="private-event-payload advertised-broker.example:9093", stderr=diagnostic
        )

    monkeypatch.setattr(resilience_io.subprocess, "run", fail)
    with pytest.raises(CommandFailed) as exc:
        getattr(observer, method)("heartbeat")
    rendered = str(exc.value)
    assert "advertised-broker.example" not in rendered
    assert "private-event-payload" not in rendered
    assert exc.value.stdout is None
    assert exc.value.stderr == f"Kafka observer failed ({'authentication' if diagnostic else 'query_failed'})"


@pytest.mark.parametrize(
    ("stderr", "expected"),
    [
        (
            "%7|1|METADATA|client| [thrd:main]: single-bootstrap:9093/bootstrap: "
            "ClusterId: cluster_A, ControllerId: 1\n",
            "cluster_A",
        ),
        (
            "%7|1|METADATA|client| [thrd:main]: single-bootstrap:9093/bootstrap: "
            "ClusterId: cluster_A, ControllerId: 1\n"
            "%7|2|METADATA|client| [thrd:main]: single-bootstrap:9093/bootstrap: "
            "ClusterId: cluster_A, ControllerId: 1\n",
            "cluster_A",
        ),
        ("", None),
        ("ClusterId: cluster_A, ControllerId: 1\n", None),
        (
            "%7|1|METADATA|client| [thrd:main]: single-bootstrap:9093/bootstrap: "
            "ClusterId: cluster_A, ControllerId: 1\n"
            "%7|2|METADATA|client| [thrd:main]: single-bootstrap:9093/bootstrap: "
            "ClusterId: cluster_B, ControllerId: 1\n",
            None,
        ),
        (
            "%7|1|METADATA|client| [thrd:main]: single-bootstrap:9093/bootstrap: "
            "ClusterId: cluster_A, ControllerId: 1\n"
            "%7|2|METADATA|client| [thrd:main]: single-bootstrap:9093/bootstrap: "
            "ClusterId: (null), ControllerId: 1\n",
            None,
        ),
    ],
)
def test_kafka_observer_reads_cluster_id_from_its_own_network(
    monkeypatch: pytest.MonkeyPatch, stderr: str, expected: str | None
) -> None:
    calls: list[tuple[str, ...]] = []

    def query(args: tuple[str, ...], **_kwargs: object) -> SimpleNamespace:
        calls.append(args)
        return SimpleNamespace(
            stdout=dumps({"originating_broker": {"name": "single-bootstrap:9093/bootstrap"}}), stderr=stderr
        )

    monkeypatch.setattr(resilience_io.subprocess, "run", query)
    observer = KafkaEvidence(
        brokers="other-bootstrap:9093", config="config", prefix=("kubectl", "exec", "observer", "--")
    )
    if expected is None:
        with pytest.raises(RuntimeError, match="unavailable or inconsistent") as exc:
            observer.cluster_id("heartbeat", brokers="single-bootstrap:9093")
        assert "private-payload" not in str(exc.value)
    else:
        assert observer.cluster_id("heartbeat", brokers="single-bootstrap:9093") == expected
    assert calls[0][:4] == ("kubectl", "exec", "observer", "--")
    assert calls[0][calls[0].index("-b") + 1] == "single-bootstrap:9093"
    assert "allow.auto.create.topics=false" in calls[0] and "metadata" in calls[0]


def test_kafka_metadata_overrides_conflicting_logging_configuration(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    config = tmp_path / "kcat.conf"
    config.write_text("log.thread.name=false\nlog.queue=true\nlog_level=0\n")

    def query(args: tuple[str, ...], **_kwargs: object) -> SimpleNamespace:
        settings = dict(line.split("=", 1) for line in config.read_text().splitlines())
        for index, arg in enumerate(args):
            if arg == "-X":
                key, value = args[index + 1].split("=", 1)
                settings[key] = value
                assert index > args.index("-F")
        # Mirror librdkafka's logging controls: without these overrides the
        # metadata parser either receives no log or cannot identify its origin.
        if settings["log.queue"] == "true" or settings["log_level"] != "7":
            stderr = ""
        else:
            thread = "[thrd:main]" if settings["log.thread.name"] == "true" else ""
            stderr = f"%7|1|METADATA|client| {thread}: broker:9093/bootstrap: ClusterId: id_A, ControllerId: 1\n"
        return SimpleNamespace(stdout=dumps({"originating_broker": {"name": "broker:9093/bootstrap"}}), stderr=stderr)

    monkeypatch.setattr(resilience_io.subprocess, "run", query)
    observer = KafkaEvidence(brokers="broker:9093", config=str(config))
    assert observer.cluster_id("heartbeat", brokers="broker:9093") == "id_A"


@pytest.mark.parametrize("actual", ["cluster_A", "cluster_B"])
def test_kafka_topic_leader_is_bound_to_same_metadata_cluster(monkeypatch: pytest.MonkeyPatch, actual: str) -> None:
    metadata = {
        "originating_broker": {"name": "bootstrap:9093/bootstrap"},
        "topics": [
            {
                "topic": "heartbeat",
                "partitions": [{"partition": 0, "leader": 7, "replicas": [{"id": 7}], "isrs": [{"id": 7}]}],
            }
        ],
    }
    calls: list[tuple[str, ...]] = []

    def query(args: tuple[str, ...], **_kwargs: object) -> SimpleNamespace:
        calls.append(args)
        return SimpleNamespace(
            stdout=dumps(metadata),
            stderr=(
                f"%7|1|METADATA|client| [thrd:main]: bootstrap:9093/bootstrap: ClusterId: {actual}, ControllerId: 7\n"
            ),
        )

    monkeypatch.setattr(resilience_io.subprocess, "run", query)
    observer = KafkaEvidence(brokers="bootstrap:9093", config="config")
    if actual == "cluster_A":
        assert observer.verify_topic("heartbeat", expected_cluster_id="cluster_A")["leader"] == 7
    else:
        with pytest.raises(RuntimeError, match="different cluster"):
            observer.verify_topic("heartbeat", expected_cluster_id="cluster_A")
    assert len(calls) == 1 and "-L" in calls[0] and "-d" in calls[0]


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
        "security.protocol=SASL_SSL\nsasl.mechanism=SCRAM-SHA-512\nsasl.username=reader\n"
        f"sasl.password={TEST_PRIVATE_PASSWORD}\nssl.ca.location={ca}\n"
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
        raise subprocess.CalledProcessError(1, args, stderr=f"{diagnostic}: {TEST_PRIVATE_PASSWORD}")

    monkeypatch.setattr(resilience_io.subprocess, "run", execute)
    lag = KafkaConsumerLag(
        hub=hub, namespace="kafka-ns", cluster="cluster", brokers="broker:9093", group="echo-group", config=config
    )
    with pytest.raises(CommandFailed) as exc:
        lag.sample("osac.metering.heartbeat.tenant1")
    assert TEST_PRIVATE_PASSWORD not in str(exc.value)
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
            f"OSAC_LAG_ERROR org.apache.kafka.common.errors.TopicAuthorizationException {TEST_PRIVATE_PASSWORD}\n",
            "topic_authorization",
        ),
        (f"| Error: failed compilation; {TEST_PRIVATE_PASSWORD}\n", "query_failed"),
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
    monkeypatch.setattr(KafkaConsumerLag, "_properties", lambda _self: TEST_PRIVATE_PASSWORD)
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
    assert TEST_PRIVATE_PASSWORD not in str(exc.value)


def test_consumer_lag_wait_records_offsets_and_safe_failure_reasons(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, caplog: pytest.LogCaptureFixture
) -> None:
    sample = {"group": "echo-group", "topic": "heartbeat", "partition": 0, "committed": 10, "end": 12, "lag": 2}
    outcomes = iter(
        [
            sample,
            resilience_io.ConsumerLagQueryFailed(
                1, ("kubectl",), f"GroupAuthorizationException {TEST_PRIVATE_PASSWORD}"
            ),
            resilience_io.ConsumerLagUnavailable(TEST_PRIVATE_PASSWORD, "no_committed_offset"),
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
    assert TEST_PRIVATE_PASSWORD not in diagnostics.path.read_text()
    assert TEST_PRIVATE_PASSWORD not in caplog.text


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


@pytest.mark.parametrize(
    ("error", "pending"), [("Broker: Unknown topic or partition", True), ("Broker: Topic authorization failed", False)]
)
def test_topic_metadata_distinguishes_missing_from_forbidden(
    monkeypatch: pytest.MonkeyPatch, error: str, pending: bool
) -> None:
    calls: list[tuple[str, ...]] = []

    def metadata(*args: str, **_kwargs: object) -> str:
        calls.append(args)
        return dumps({"topics": [{"topic": "heartbeat", "error": error, "partitions": []}]})

    monkeypatch.setattr(resilience_io, "run", metadata)
    observer = KafkaEvidence(brokers="broker:9093", config="config")
    with pytest.raises(KafkaTopicPending if pending else RuntimeError) as failure:
        observer.verify_topic("heartbeat")
    assert isinstance(failure.value, KafkaTopicPending) is pending
    if not pending:
        assert "not authorized" in str(failure.value)
    assert "allow.auto.create.topics=false" in calls[0]


@pytest.mark.parametrize("partitions", [[], [{"partition": 0, "leader": -1}]])
def test_topic_metadata_waits_for_new_partition_leadership(
    monkeypatch: pytest.MonkeyPatch, partitions: list[dict[str, int]]
) -> None:
    metadata = {"topics": [{"topic": "heartbeat", "partitions": partitions}]}
    monkeypatch.setattr(resilience_io, "run", lambda *_args, **_kwargs: dumps(metadata))
    with pytest.raises(KafkaTopicPending):
        KafkaEvidence(brokers="broker:9093", config="config").verify_topic("heartbeat")


def test_topic_partition_authorization_error_is_not_retried(monkeypatch: pytest.MonkeyPatch) -> None:
    metadata = {
        "topics": [
            {
                "topic": "heartbeat",
                "partitions": [{"partition": 0, "leader": -1, "error": "Broker: Topic authorization failed"}],
            }
        ]
    }
    monkeypatch.setattr(resilience_io, "run", lambda *_args, **_kwargs: dumps(metadata))
    with pytest.raises(RuntimeError, match="not authorized") as exc:
        KafkaEvidence(brokers="broker:9093", config="config").verify_topic("heartbeat")
    assert not isinstance(exc.value, KafkaTopicPending)


class _TopicWaitClock:
    def __init__(self) -> None:
        self.now = 0.0
        self.sleeps: list[float] = []

    def monotonic(self) -> float:
        return self.now

    def sleep(self, seconds: float) -> None:
        self.sleeps.append(seconds)
        self.now += seconds


@pytest.fixture
def topic_wait_clock(monkeypatch: pytest.MonkeyPatch) -> _TopicWaitClock:
    clock = _TopicWaitClock()
    monkeypatch.setattr(resilience, "time", clock)
    return clock


@pytest.mark.parametrize("bind_cluster", [False, True])
@pytest.mark.parametrize("scenario", ["success", "query_timeout", "identity_expires"])
def test_kafka_topic_check_shares_deadline_with_pod_identity(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock, bind_cluster: bool, scenario: str
) -> None:
    clock = topic_wait_clock
    monkeypatch.setattr(resilience_io, "time", clock)
    hub = SimpleNamespace(base_args=lambda: ["kubectl"])
    pod = TemporaryKcatPod(
        hub=hub,
        namespace="kafka",
        secret_name="reader",
        username="reader",
        ca_bundle="-----BEGIN CERTIFICATE-----\nCA\n",
    )
    pod.uid = "pod-uid"
    pod.identity = ("container-id", 0)
    identity = {
        "metadata": {"uid": pod.uid, "labels": {"osac.openshift.io/test-run": pod.run_id}},
        "status": {
            "phase": "Running",
            "conditions": [{"type": "Ready", "status": "True"}],
            "containerStatuses": [{"name": "kcat", "ready": True, "containerID": "container-id", "restartCount": 0}],
        },
    }
    metadata = {
        "originating_broker": {"name": "broker:9093/bootstrap"},
        "topics": [
            {
                "topic": "heartbeat",
                "partitions": [{"partition": 0, "leader": 1, "replicas": [{"id": 1}], "isrs": [{"id": 1}]}],
            }
        ],
    }
    calls: list[tuple[str, float, float]] = []

    def query(timeout: float) -> str:
        calls.append(("metadata", clock.now, timeout))
        if scenario == "query_timeout":
            clock.now += timeout
            raise CommandTimedOut(("kcat",), timeout)
        clock.now += 2
        return dumps(metadata)

    def run(*args: str, timeout: float) -> str:
        if "get" in args:
            calls.append(("identity", clock.now, timeout))
            clock.now += timeout if scenario == "identity_expires" else 2
            return dumps(identity)
        return query(timeout)

    def run_metadata(_args: tuple[str, ...], *, timeout: float, **_kwargs: object) -> SimpleNamespace:
        stdout = query(timeout)
        return SimpleNamespace(
            stdout=stdout,
            stderr="%7|1|METADATA|client| [thrd:main]: broker:9093/bootstrap: ClusterId: cluster_A, ControllerId: 1\n",
        )

    monkeypatch.setattr(resilience_io, "run", run)
    monkeypatch.setattr(resilience_io.subprocess, "run", run_metadata)
    observer = KafkaEvidence(
        brokers="broker:9093",
        config=pod.config_path,
        prefix=pod.command_prefix,
        check=pod.check,
        deadline_check=pod.check,
    )
    kwargs = {"expected_cluster_id": "cluster_A"} if bind_cluster else {}
    if scenario == "success":
        assert observer.verify_topic("heartbeat", deadline=10, **kwargs)["leader"] == 1
        assert calls == [("identity", 0, 10), ("metadata", 2, 8), ("identity", 4, 6)]
    else:
        with pytest.raises(CommandTimedOut):
            observer.verify_topic("heartbeat", deadline=5, **kwargs)
        expected = [("identity", 0, 5)]
        if scenario == "query_timeout":
            expected.append(("metadata", 2, 3))
        assert calls == expected
        assert clock.now == 5


def test_kafka_topic_check_refuses_identity_callback_without_deadline_support(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock
) -> None:
    monkeypatch.setattr(resilience_io, "time", topic_wait_clock)
    observer = KafkaEvidence(brokers="broker:9093", config="config", check=lambda: None)
    with pytest.raises(RuntimeError, match="identity check cannot honor the deadline"):
        observer.verify_topic("heartbeat", deadline=10)


def test_wait_for_tenant_topics_retries_only_pending_topics(topic_wait_clock: _TopicWaitClock) -> None:
    calls: list[str] = []

    def verify(topic: str, *, deadline: float | None = None) -> dict[str, Any]:
        calls.append(topic)
        if calls.count(topic) == 1:
            raise KafkaTopicPending(topic, "does not exist yet")
        return {"leader": 1}

    topics = ("heartbeat", "dlq", "source")
    assert resilience._wait_for_topics(
        SimpleNamespace(verify_topic=verify), topics=topics, tenant="tenant1", timeout=30
    ) == {topic: {"leader": 1} for topic in topics}
    assert all(calls.count(topic) >= 2 for topic in topics)
    assert topic_wait_clock.sleeps == [10]


def test_wait_for_tenant_topics_fails_immediately_on_auth_error() -> None:
    def forbidden(_topic: str, *, deadline: float | None = None) -> dict[str, Any]:
        raise RuntimeError("Kafka authorization failed")

    with pytest.raises(RuntimeError, match="authorization failed"):
        resilience._wait_for_topics(
            SimpleNamespace(verify_topic=forbidden), topics=("heartbeat",), tenant="tenant1", timeout=30
        )


def test_wait_for_topics_checks_auth_even_when_another_topic_is_missing() -> None:
    def verify(topic: str, *, deadline: float | None = None) -> dict[str, Any]:
        if topic == "heartbeat":
            raise KafkaTopicPending(topic, "does not exist yet")
        raise RuntimeError("Kafka authorization failed")

    with pytest.raises(RuntimeError, match="authorization failed"):
        resilience._wait_for_topics(
            SimpleNamespace(verify_topic=verify), topics=("heartbeat", "dlq"), tenant="tenant1", timeout=30
        )


def test_wait_for_tenant_topics_reports_the_missing_topic(topic_wait_clock: _TopicWaitClock) -> None:
    def missing(topic: str, *, deadline: float | None = None) -> dict[str, Any]:
        raise KafkaTopicPending(topic, "does not exist yet")

    with pytest.raises(E2EFailure, match=r"heartbeat.*does not exist yet") as exc:
        resilience._wait_for_topics(
            SimpleNamespace(verify_topic=missing), topics=("heartbeat",), tenant="tenant1", timeout=25
        )
    assert exc.value.kind == Kind.STUCK_STATE
    assert exc.value.ids == {"Tenant": "tenant1"}
    assert topic_wait_clock.now == 25
    assert topic_wait_clock.sleeps == [10, 10, 5]


def test_wait_for_tenant_topics_stops_starting_slow_checks_at_deadline(topic_wait_clock: _TopicWaitClock) -> None:
    starts: list[float] = []

    def slow(topic: str, *, deadline: float | None = None) -> dict[str, Any]:
        starts.append(topic_wait_clock.now)
        topic_wait_clock.now += 55
        raise KafkaTopicPending(topic, "does not exist yet")

    with pytest.raises(E2EFailure, match="does not exist yet"):
        resilience._wait_for_topics(
            SimpleNamespace(verify_topic=slow), topics=("heartbeat", "dlq", "source"), tenant="tenant1", timeout=900
        )
    assert len(starts) == 16
    assert all(start < 900 for start in starts)
    assert topic_wait_clock.now == 930  # One in-flight check may finish after the deadline.


def _wait_for_fake_services(kafka: object, *, timeout: float) -> None:
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="osac")
    resilience._wait_for_services_recovery(
        kafka_k8s=k8s,
        hub=k8s,
        kafka=kafka,
        cluster="cluster",
        kafka_name="broker-0",
        meter_name="metering-1",
        topic="heartbeat",
        expected_cluster_id="cluster_A",
        timeout=timeout,
    )


def test_services_recovery_retries_timeout_and_checks_expected_cluster(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock
) -> None:
    clock = topic_wait_clock
    calls: list[tuple[str, float, float]] = []

    def target(_k8s: object, *, case: str, deadline: float, **_kwargs: object) -> tuple[dict[str, Any], None]:
        calls.append((case, clock.now, deadline))
        clock.now += 2
        if len(calls) == 1:
            raise CommandTimedOut(("kubectl",), 2)
        return {}, None

    def verify(topic: str, *, deadline: float, expected_cluster_id: str) -> dict[str, Any]:
        calls.append(("topic", clock.now, deadline))
        assert topic == "heartbeat" and expected_cluster_id == "cluster_A"
        clock.now += 2
        return {"leader": 1}

    monkeypatch.setattr(resilience, "_target", target)
    _wait_for_fake_services(SimpleNamespace(verify_topic=verify), timeout=30)
    assert calls == [("kafka", 0, 30), ("kafka", 12, 30), ("metering", 14, 30), ("topic", 16, 30)]


def test_services_recovery_never_accepts_mismatched_cluster(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock
) -> None:
    calls: list[tuple[str, float, str]] = []
    monkeypatch.setattr(resilience, "_target", lambda *_args, **_kwargs: ({}, None))

    def verify(topic: str, *, deadline: float, expected_cluster_id: str) -> dict[str, Any]:
        calls.append((topic, deadline, expected_cluster_id))
        raise RuntimeError("different cluster")

    with pytest.raises(E2EFailure, match="did not recover") as exc:
        _wait_for_fake_services(SimpleNamespace(verify_topic=verify), timeout=25)
    assert exc.value.kind == Kind.STUCK_STATE
    assert exc.value.ids == {"Deployment": "metering-1"}
    assert calls == [("heartbeat", 25, "cluster_A")] * 3
    assert topic_wait_clock.now == 25


def test_services_recovery_stops_io_when_target_reads_exhaust_deadline(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock
) -> None:
    clock = topic_wait_clock
    monkeypatch.setattr(resilience_io, "time", clock)
    reads: list[tuple[float, int]] = []
    metadata_calls: list[object] = []

    def read(*_args: str, timeout: int) -> str:
        reads.append((clock.now, timeout))
        clock.now += min(14, timeout)
        return "{}"

    def target(k8s: object, *, case: str, deadline: float, **_kwargs: object) -> tuple[dict[str, Any], None]:
        return resilience._read_k8s_json(k8s, resource="pod", name=case, deadline=deadline), None

    monkeypatch.setattr(resilience, "run", read)
    monkeypatch.setattr(resilience, "_target", target)
    monkeypatch.setattr(resilience_io.subprocess, "run", lambda *args, **_kwargs: metadata_calls.append(args))
    kafka = KafkaEvidence(brokers="broker:9093", config="config")
    with pytest.raises(E2EFailure, match="did not recover") as exc:
        _wait_for_fake_services(kafka, timeout=25)
    assert exc.value.kind == Kind.STUCK_STATE
    assert exc.value.ids == {"Deployment": "metering-1"}
    assert reads == [(0, 15), (14, 11)]
    assert metadata_calls == [] and clock.now == 25


def test_stop_staging_retries_transient_read_timeout(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock
) -> None:
    clock = topic_wait_clock
    reads: list[tuple[float, int]] = []

    def read(*_args: str, timeout: int) -> str:
        reads.append((clock.now, timeout))
        if len(reads) == 1:
            clock.now += 2
            raise CommandTimedOut(("kubectl",), 2)
        return dumps({"spec": {"runStrategy": "Halted"}, "status": {"phase": "Running"}})

    monkeypatch.setattr(resilience, "run", read)
    hub = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="osac")
    resilience._wait_for_stop_staged(
        hub, ci_name="vm-cr", vm_id="vm-7", phases=lambda: {"Running": "start"}, timeout=20
    )
    assert reads == [(0, 15), (3, 15)]


def test_stop_staging_bounds_slow_reads_and_reports_vm(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock
) -> None:
    clock = topic_wait_clock
    reads: list[tuple[float, int]] = []

    def read(*_args: str, timeout: int) -> str:
        reads.append((clock.now, timeout))
        clock.now += min(14, timeout)
        raise CommandTimedOut(("kubectl",), timeout)

    monkeypatch.setattr(resilience, "run", read)
    hub = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="osac")
    with pytest.raises(E2EFailure, match="stop was not staged") as exc:
        resilience._wait_for_stop_staged(
            hub, ci_name="vm-cr", vm_id="vm-7", phases=lambda: {"Running": "start"}, timeout=25
        )
    assert exc.value.kind == Kind.STUCK_STATE
    assert exc.value.ids == {"ComputeInstance": "vm-7"}
    assert reads == [(0, 15), (15, 10)] and clock.now == 25


@pytest.fixture
def metering_target(monkeypatch: pytest.MonkeyPatch) -> SimpleNamespace:
    pod = {
        "metadata": {
            "name": "metering-1",
            "uid": "meter-uid",
            "labels": {"app.kubernetes.io/component": "metering"},
            "ownerReferences": [{"kind": "ReplicaSet", "name": "rs-1", "uid": "rs-uid", "controller": True}],
        },
        "spec": {
            "containers": [
                {
                    "name": "metering",
                    "env": [
                        {"name": "HEARTBEAT_INTERVAL", "value": "60s"},
                        {"name": "METERING_DEPLOYMENT_ID", "value": "deployment-1"},
                        {"name": "KAFKA_BROKERS", "value": "broker:9093"},
                    ],
                }
            ]
        },
        "status": {
            "phase": "Running",
            "containerStatuses": [{"ready": True}],
            "conditions": [{"type": "Ready", "status": "True"}],
        },
    }
    replica_set = {
        "metadata": {
            "uid": "rs-uid",
            "ownerReferences": [{"kind": "Deployment", "name": "deployment-1", "uid": "dep-uid", "controller": True}],
        }
    }
    deployment = {
        "metadata": {"uid": "dep-uid", "generation": 2},
        "spec": {"replicas": 1},
        "status": {"readyReplicas": 1, "observedGeneration": 2},
    }
    state = SimpleNamespace(
        k8s=SimpleNamespace(namespace="osac", base_args=lambda: ["kubectl"]),
        objects={"pod": pod, "replicaset": replica_set, "deployment": deployment},
        expected=resilience._MeteringExpected(
            uid="meter-uid", brokers="broker:9093", heartbeat=60, deployment_id="deployment-1"
        ),
        calls=[],
        on_read=None,
    )

    def fake_run(*args: str, timeout: int) -> str:
        index = args.index("get")
        resource, name = args[index + 1 : index + 3]
        assert name == {"pod": "metering-1", "replicaset": "rs-1", "deployment": "deployment-1"}[resource]
        assert args[index + 3 :] == ("-n", "osac", "-o", "json")
        state.calls.append((resource, timeout))
        if state.on_read is not None:
            state.on_read(resource)
        return dumps(state.objects[resource])

    monkeypatch.setattr(resilience, "run", fake_run)
    return state


def _wait_for_test_metering_target(state: SimpleNamespace, timeout: float = 30) -> tuple[dict[str, Any], float | None]:
    return resilience._wait_for_metering_target(
        state.k8s, name="metering-1", cluster="kafka", expected=state.expected, timeout=timeout
    )


@pytest.mark.parametrize("pending", ["pod", "replicas", "generation"])
def test_metering_target_recovers_after_transient_readiness(
    metering_target: SimpleNamespace, topic_wait_clock: _TopicWaitClock, pending: str
) -> None:
    pod = metering_target.objects["pod"]
    deployment = metering_target.objects["deployment"]
    if pending == "pod":
        pod["status"]["containerStatuses"][0]["ready"] = False
    elif pending == "replicas":
        deployment["status"]["readyReplicas"] = 0
    else:
        deployment["status"]["observedGeneration"] = 1
    pod_reads = 0

    def recover(resource: str) -> None:
        nonlocal pod_reads
        if resource == "pod":
            pod_reads += 1
            if pod_reads == 2:
                pod["status"]["containerStatuses"][0]["ready"] = True
                deployment["status"].update(readyReplicas=1, observedGeneration=2)

    metering_target.on_read = recover
    actual, heartbeat = _wait_for_test_metering_target(metering_target)
    assert actual["metadata"]["uid"] == "meter-uid"
    assert heartbeat == 60
    assert topic_wait_clock.sleeps == [10]
    assert pod_reads == 2


def test_metering_target_reports_persistent_readiness_failure(
    metering_target: SimpleNamespace, topic_wait_clock: _TopicWaitClock
) -> None:
    metering_target.objects["deployment"]["status"]["readyReplicas"] = 0
    with pytest.raises(E2EFailure, match="has not reached one ready replica") as exc:
        _wait_for_test_metering_target(metering_target, timeout=25)
    assert exc.value.kind == Kind.STUCK_STATE
    assert exc.value.ids == {"Pod": "metering-1"}
    assert topic_wait_clock.sleeps == [10, 10, 5]
    assert [timeout for _, timeout in metering_target.calls] == [15] * 6 + [5] * 3


@pytest.mark.parametrize(
    ("failure", "message"),
    [
        ("missing_uid", "has no UID"),
        ("changed_uid", "pod changed"),
        ("replicaset_uid", "ReplicaSet changed"),
        ("deployment_uid", "Deployment changed"),
        ("replicas", "must have one replica"),
        ("ready_replicas", "unexpected number of ready replicas"),
        ("invalid_generation", "Deployment generation is invalid"),
        ("invalid_heartbeat", "unsupported heartbeat interval"),
        ("missing_deployment_id", "deployment ID is not directly observable"),
        ("changed_brokers", "Kafka brokers changed"),
        ("changed_heartbeat", "heartbeat interval changed"),
        ("changed_deployment_id", "deployment ID changed"),
    ],
)
def test_metering_target_rejects_changed_identity_or_invalid_config_without_waiting(
    metering_target: SimpleNamespace, topic_wait_clock: _TopicWaitClock, failure: str, message: str
) -> None:
    pod = metering_target.objects["pod"]
    deployment = metering_target.objects["deployment"]
    pod["status"]["containerStatuses"][0]["ready"] = False
    env = {item["name"]: item for item in pod["spec"]["containers"][0]["env"]}
    if failure == "missing_uid":
        pod["metadata"].pop("uid")
    elif failure == "changed_uid":
        pod["metadata"]["uid"] = "different"
    elif failure == "replicaset_uid":
        metering_target.objects["replicaset"]["metadata"]["uid"] = "different"
    elif failure == "deployment_uid":
        deployment["metadata"]["uid"] = "different"
    elif failure == "replicas":
        deployment["spec"]["replicas"] = 2
    elif failure == "ready_replicas":
        deployment["status"]["readyReplicas"] = 2
    elif failure == "invalid_generation":
        deployment["metadata"]["generation"] = None
    elif failure == "invalid_heartbeat":
        env["HEARTBEAT_INTERVAL"]["value"] = "bad-duration"
    elif failure == "missing_deployment_id":
        env["METERING_DEPLOYMENT_ID"]["value"] = ""
    elif failure == "changed_brokers":
        env["KAFKA_BROKERS"]["value"] = "other:9093"
    elif failure == "changed_heartbeat":
        env["HEARTBEAT_INTERVAL"]["value"] = "30s"
    else:
        env["METERING_DEPLOYMENT_ID"]["value"] = "different"
    with pytest.raises((RuntimeError, ValueError), match=message):
        _wait_for_test_metering_target(metering_target)
    assert topic_wait_clock.sleeps == []


def test_metering_target_does_not_retry_forbidden_api_reads(
    metering_target: SimpleNamespace, topic_wait_clock: _TopicWaitClock
) -> None:
    def forbidden(_resource: str) -> None:
        raise CommandFailed(1, ["kubectl"], stderr="Forbidden")

    metering_target.on_read = forbidden
    with pytest.raises(CommandFailed, match="Forbidden"):
        _wait_for_test_metering_target(metering_target)
    assert topic_wait_clock.sleeps == []
    assert metering_target.calls == [("pod", 15)]


def test_metering_target_bounds_each_read_and_stops_at_deadline(
    metering_target: SimpleNamespace, topic_wait_clock: _TopicWaitClock
) -> None:
    def slow(resource: str) -> None:
        topic_wait_clock.now += {"pod": 14, "replicaset": 11}[resource]

    metering_target.on_read = slow
    with pytest.raises(E2EFailure, match="deadline reached before reading deployment"):
        _wait_for_test_metering_target(metering_target, timeout=25)
    assert metering_target.calls == [("pod", 15), ("replicaset", 11)]
    assert topic_wait_clock.sleeps == []
    assert topic_wait_clock.now == 25


@pytest.mark.parametrize("at_deadline", [False, True])
def test_metering_target_classifies_command_timeout(
    metering_target: SimpleNamespace, topic_wait_clock: _TopicWaitClock, at_deadline: bool
) -> None:
    def timed_out(_resource: str) -> None:
        topic_wait_clock.now = 25 if at_deadline else 15
        raise CommandTimedOut(["kubectl"], 15)

    metering_target.on_read = timed_out
    expected_error = E2EFailure if at_deadline else CommandTimedOut
    expected_message = "deadline reached while reading pod" if at_deadline else "timed out after 15s"
    with pytest.raises(expected_error, match=expected_message) as exc:
        _wait_for_test_metering_target(metering_target, timeout=25)
    if at_deadline:
        assert exc.value.kind == Kind.STUCK_STATE
        assert exc.value.ids == {"Pod": "metering-1"}
    assert metering_target.calls == [("pod", 15)]
    assert topic_wait_clock.sleeps == []


def test_network_setup_can_initialize_topics_for_an_existing_tenant() -> None:
    network_ready = False
    attachment = {"subnet": "test-subnet"}

    def setup_network(name: str) -> dict[str, str]:
        nonlocal network_ready
        assert name == "default_network_attachment"
        network_ready = True
        return attachment

    def verify(topic: str, *, deadline: float | None = None) -> dict[str, int]:
        if not network_ready:
            raise KafkaTopicPending(topic, "does not exist yet")
        return {"leader": 0}

    topics = ("heartbeat", "dlq", "source")
    actual_attachment, partitions = resilience._prepare_network_and_topics(
        SimpleNamespace(getfixturevalue=setup_network),
        SimpleNamespace(verify_topic=verify),
        topics=topics,
        tenant="tenant1",
        timeout=1,
    )
    assert actual_attachment == attachment
    assert partitions == {topic: {"leader": 0} for topic in topics}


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


def test_resilience_echo_capture_records_distinct_observations(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    second = _heartbeat("second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    snapshots = iter(([first], [first, second], [first, second, second]))
    capture = EchoCapture.__new__(EchoCapture)
    capture.directory, capture.capacity = tmp_path, 4
    capture.previous, capture.baseline, capture.events, capture._seen, capture.count = None, [], [], set(), 0
    capture.identity = ("pod", "uid", ())
    monkeypatch.setattr(capture, "_identity", lambda: capture.identity)
    monkeypatch.setattr(capture, "_read_events", lambda: next(snapshots))
    capture._capture()
    capture._capture()
    capture._capture()
    assert capture.baseline == [first]
    assert capture.events == [second]


def test_echo_capture_observes_full_buffer_rollover_without_counting_deliveries(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    events = [_heartbeat(str(i), START, START + timedelta(minutes=1), "60.000000") for i in range(7)]
    snapshots = iter((events[:3], events[2:5], events[2:5], events[4:7]))
    capture = EchoCapture.__new__(EchoCapture)
    capture.directory, capture.capacity = tmp_path, 3
    capture.previous, capture.baseline, capture.events, capture._seen, capture.count = None, [], [], set(), 0
    capture.identity = ("pod", "uid", ())
    monkeypatch.setattr(capture, "_identity", lambda: capture.identity)
    monkeypatch.setattr(capture, "_read_events", lambda: next(snapshots))
    for _ in range(4):
        capture._capture()
    assert capture.baseline == events[:3]
    assert capture.events == events[3:]


def test_full_ring_with_unobserved_vm_events_cannot_pass_reconciliation(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    baseline = [_heartbeat(name, START, START + timedelta(minutes=1), "60.000000") for name in ("A", "B", "C")]
    for event in baseline:
        event["osacresourceid"] = event["data"]["resource_id"] = "older-vm"
    observed = [
        _heartbeat(name, START + timedelta(minutes=i), START + timedelta(minutes=i + 1), "60.000000")
        for i, name in enumerate(("X", "Y", "Z", "D", "E"))
    ]
    # X, Y and Z were delivered and evicted between the two snapshots; a
    # duplicate C leaves the apparently overlapping snapshots [A,B,C], [C,D,E].
    snapshots = iter((baseline, [baseline[2], *observed[3:]]))
    capture = EchoCapture.__new__(EchoCapture)
    capture.directory, capture.capacity = tmp_path, 3
    capture.previous, capture.baseline, capture.events, capture._seen, capture.count = None, [], [], set(), 0
    capture.identity = ("pod", "uid", ())
    monkeypatch.setattr(capture, "_identity", lambda: capture.identity)
    monkeypatch.setattr(capture, "_read_events", lambda: next(snapshots))
    capture._capture()
    capture._capture()
    assert capture.events == observed[3:]
    with pytest.raises(AssertionError, match=r"missing=\['X', 'Y', 'Z'\]"):
        reconcile_usage(
            observed,
            capture.events,
            resource_id="vm-7",
            tenant="tenant1",
            running_spans=[(START, START + timedelta(minutes=5))],
            tolerance=timedelta(0),
        )


@pytest.mark.parametrize("changed", ["shrink", "reorder", "missing_id"])
def test_echo_capture_rejects_observable_clear_or_missing_id(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, changed: str
) -> None:
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    second = _heartbeat("second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    later = {"shrink": [first], "reorder": [second, first], "missing_id": [first, {"data": {}}]}[changed]
    snapshots = iter(([first, second], later))
    capture = EchoCapture.__new__(EchoCapture)
    capture.directory, capture.capacity = tmp_path, 4
    capture.previous, capture.baseline, capture.events, capture._seen, capture.count = None, [], [], set(), 0
    capture.identity = ("pod", "uid", ())
    monkeypatch.setattr(capture, "_identity", lambda: capture.identity)
    monkeypatch.setattr(capture, "_read_events", lambda: next(snapshots))
    capture._capture()
    with pytest.raises(RuntimeError, match="without an ID" if changed == "missing_id" else "cleared or lost"):
        capture._capture()


def test_echo_capture_preserves_conflicting_variants(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    first = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    second = _heartbeat("second", START + timedelta(minutes=1), START + timedelta(minutes=2), "60.000000")
    conflict = dict(second, type="conflicting")
    snapshots = iter(([first], [first, second], [first, second, conflict]))
    capture = EchoCapture.__new__(EchoCapture)
    capture.directory, capture.capacity = tmp_path, 4
    capture.previous, capture.baseline, capture.events, capture._seen, capture.count = None, [], [], set(), 0
    capture.identity = ("pod", "uid", ())
    monkeypatch.setattr(capture, "_identity", lambda: capture.identity)
    monkeypatch.setattr(capture, "_read_events", lambda: next(snapshots))
    for _ in range(3):
        capture._capture()
    assert capture.events == [second, conflict]


def test_echo_capture_reads_the_adapter_via_kubernetes_service_proxy(monkeypatch: pytest.MonkeyPatch) -> None:
    capture = EchoCapture.__new__(EchoCapture)
    capture.service = "lab-metering-echo-adapter"
    capture.k8s = SimpleNamespace(namespace="osac", base_args=lambda: ["kubectl", "--as", "system:admin"])
    event = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    calls: list[list[str]] = []

    def run_command(args: list[str], **_kwargs: object) -> SimpleNamespace:
        calls.append(args)
        return SimpleNamespace(returncode=0, stdout=dumps([event]), stderr="")

    monkeypatch.setattr(resilience_io.subprocess, "run", run_command)
    assert capture._read_events() == [event]
    assert calls == [
        [
            "kubectl",
            "--as",
            "system:admin",
            "get",
            "--raw",
            "/api/v1/namespaces/osac/services/http:lab-metering-echo-adapter:http/proxy/events",
        ]
    ]


@pytest.mark.parametrize("failure", ["exit", "forbidden", "timeout", "invalid_json"])
def test_echo_service_proxy_errors_do_not_expose_event_data(monkeypatch: pytest.MonkeyPatch, failure: str) -> None:
    capture = EchoCapture.__new__(EchoCapture)
    capture.service = "osac-metering-echo-adapter"
    capture.k8s = SimpleNamespace(namespace="osac", base_args=lambda: ["kubectl"])

    def run_command(args: list[str], **_kwargs: object) -> SimpleNamespace:
        if failure == "timeout":
            raise subprocess.TimeoutExpired(args, 15, output="private-event")
        return SimpleNamespace(
            returncode=1 if failure in ("exit", "forbidden") else 0,
            stdout="private-event",
            stderr="Forbidden private-event" if failure == "forbidden" else "",
        )

    monkeypatch.setattr(resilience_io.subprocess, "run", run_command)
    with pytest.raises(RuntimeError) as exc:
        capture._read_events()
    assert "private-event" not in str(exc.value)
    assert exc.value.__context__ is None
    if failure == "forbidden":
        assert "access denied" in str(exc.value)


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
    assert evidence["order_proof"] == ("transition_timestamps" if valid else None)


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


@pytest.fixture(params=["kafka", "metering"])
def overlap_fence_data(request: pytest.FixtureRequest) -> SimpleNamespace:
    """A continuous Pod watch around a same-second VM stop and first readiness."""
    kafka = request.param == "kafka"
    owner = {
        "kind": "StrimziPodSet" if kafka else "ReplicaSet",
        "name": "owner-1",
        "uid": "owner-uid",
        "controller": True,
    }
    old_name, new_name = "broker-0" if kafka else "metering-old", "broker-0" if kafka else "metering-new"

    def pod(uid: str, rv: str, ready: str, name: str = new_name) -> dict[str, Any]:
        return {
            "metadata": {"name": name, "uid": uid, "resourceVersion": rv, "ownerReferences": [owner]},
            "status": {
                "phase": "Running",
                "containerStatuses": [{"ready": ready == "True"}],
                "conditions": [{"type": "Ready", "status": ready, "lastTransitionTime": "2026-12-15T21:49:28Z"}],
            },
        }

    old = pod("old-uid", "old-rv", "True", old_name)
    deleting = pod("old-uid", "deleting-rv", "True", old_name)
    deleting["metadata"].update(deletionTimestamp="2026-12-15T21:49:20Z", deletionGracePeriodSeconds=10)
    snapshot = pod("new-uid", "opaque-before-ready", "False")
    ready = pod("new-uid", "opaque-ready", "True")
    events = [
        {"type": "ADDED", "object": old},
        {"type": "MODIFIED", "object": deleting},
        {"type": "ADDED", "object": snapshot},
        {"type": "MODIFIED", "object": ready},
    ]
    return SimpleNamespace(
        case=request.param,
        old=old,
        deleting=deleting,
        snapshot=snapshot,
        ready=ready,
        events=events,
        pod=pod,
        stopping="2026-12-15T21:49:28Z",
    )


def test_resilience_observes_stop_promptly_before_reading_current_pods(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock, overlap_fence_data: SimpleNamespace
) -> None:
    from tests.e2e.core import runner

    data, clock = overlap_fence_data, topic_wait_clock
    monkeypatch.setattr(runner, "time", clock)
    steps: list[tuple[str, float]] = []

    def phases() -> dict[str, str]:
        steps.append(("phase", clock.now))
        if len(steps) == 1:
            return {"Running": "2026-12-15T21:40:00Z"}
        return {"Running": "2026-12-15T21:40:00Z", "Stopping": data.stopping}

    def list_pods(*args: str, timeout: float) -> str:
        assert steps[-1][0] == "phase" and len(steps) == 2
        steps.append(("list", clock.now))
        assert args[:3] == ("kubectl", "get", "pods")
        assert args[args.index("-n") + 1] == "test-namespace"
        assert not any("resource-version" in arg or "resourceVersion" in arg for arg in args)
        assert 0 < timeout <= 10 - clock.now
        return dumps({"items": [data.snapshot]})

    monkeypatch.setattr(resilience, "run", list_pods)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=lambda: None)
    phase, stamp, snapshot = resilience._observe_stop_and_snapshot(
        phases=phases, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    )
    assert (phase, stamp, snapshot) == ("Stopping", data.stopping, {"items": [data.snapshot]})
    assert steps == [("phase", 0), ("phase", 0.2), ("list", 0.2)]


def test_resilience_does_not_snapshot_before_stop(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock
) -> None:
    from tests.e2e.core import runner

    monkeypatch.setattr(runner, "time", topic_wait_clock)
    reads: list[str] = []
    monkeypatch.setattr(resilience, "run", lambda *_args, **_kwargs: reads.append("pods"))
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old={}, first_ready=lambda: pytest.fail("checked Pod readiness before VM stop"))
    with pytest.raises(E2EFailure) as exc:
        resilience._observe_stop_and_snapshot(
            phases=lambda: {"Running": "2026-12-15T21:40:00Z"}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=1
        )
    assert exc.value.kind == Kind.STUCK_STATE
    assert exc.value.ids == {"ComputeInstance": "vm-7"}
    assert reads == []


def test_resilience_retains_stop_when_snapshot_read_times_out(
    monkeypatch: pytest.MonkeyPatch, overlap_fence_data: SimpleNamespace, tmp_path: Path
) -> None:
    def fail(*_args: str, **_kwargs: object) -> str:
        raise CommandTimedOut(("kubectl",), 1)

    monkeypatch.setattr(resilience, "run", fail)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    data = overlap_fence_data
    watch = SimpleNamespace(old=data.old, first_ready=lambda: None)
    phase, stamp, snapshot = resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopped": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    )
    assert (phase, stamp, snapshot) == ("Stopped", data.stopping, None)
    assert (
        resilience._record_overlap(
            tmp_path, stamp, data.deleting["metadata"], data.old["metadata"]["uid"], data.ready, "2026-12-15T21:49:29Z"
        )
        is not None
    )
    with pytest.raises(AssertionError, match="INCONCLUSIVE"):
        resilience._record_overlap(
            tmp_path, stamp, data.deleting["metadata"], data.old["metadata"]["uid"], data.ready, stamp
        )


@pytest.mark.parametrize("pending_status", ["missing", "Unknown"])
def test_resilience_retries_pending_snapshot_and_proves_tied_overlap(
    monkeypatch: pytest.MonkeyPatch,
    topic_wait_clock: _TopicWaitClock,
    overlap_fence_data: SimpleNamespace,
    tmp_path: Path,
    pending_status: str,
) -> None:
    data, clock = overlap_fence_data, topic_wait_clock
    pending = data.pod("new-uid", "opaque-pending", "Unknown")
    if pending_status == "missing":
        pending["status"]["conditions"] = []
    snapshots = [{"items": []}, {"items": [pending]}, {"items": [data.snapshot]}]
    calls: list[tuple[float, float]] = []

    def list_pods(*_args: str, timeout: float) -> str:
        calls.append((clock.now, timeout))
        assert snapshots, "continued reading after an unready replacement was captured"
        return dumps(snapshots.pop(0))

    monkeypatch.setattr(resilience, "run", list_pods)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=lambda: None)
    phase, stamp, snapshot = resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopping": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    )
    assert (phase, stamp, snapshot) == ("Stopping", data.stopping, {"items": [data.snapshot]})
    assert len(calls) == 3 and calls[0][0] < calls[1][0] < calls[2][0] <= 5
    assert all(0 < read_timeout <= 5 - started for started, read_timeout in calls)

    events = [
        *data.events[:2],
        {"type": "ADDED", "object": pending},
        {"type": "MODIFIED", "object": data.snapshot},
        {"type": "MODIFIED", "object": data.ready},
    ]
    proof = resilience._tied_readiness_proof(events, old=data.old, snapshot=snapshot, first_ready=data.ready)
    assert proof is not None
    assert (
        resilience._record_overlap(
            tmp_path, stamp, data.deleting["metadata"], data.old["metadata"]["uid"], data.ready, stamp, tie_proof=proof
        )
        is not None
    )


@pytest.mark.parametrize("source", ["watch", "list"])
def test_resilience_stops_sampling_when_replacement_is_ready(
    monkeypatch: pytest.MonkeyPatch,
    topic_wait_clock: _TopicWaitClock,
    overlap_fence_data: SimpleNamespace,
    tmp_path: Path,
    source: str,
) -> None:
    data = overlap_fence_data
    calls: list[str] = []

    def list_pods(*_args: str, **_kwargs: object) -> str:
        calls.append("list")
        if len(calls) == 1:
            return dumps({"items": []})
        if source == "list" and len(calls) == 2:
            return dumps({"items": [data.ready]})
        pytest.fail("continued looking for an unready snapshot after observing Ready")

    def first_ready() -> tuple[dict[str, Any], str] | None:
        return (data.ready, data.stopping) if source == "watch" and calls else None

    monkeypatch.setattr(resilience, "run", list_pods)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=first_ready)
    phase, stamp, snapshot = resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopping": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    )
    assert (phase, stamp) == ("Stopping", data.stopping)
    assert len(calls) == (1 if source == "watch" else 2)
    proof = resilience._tied_readiness_proof(data.events, old=data.old, snapshot=snapshot, first_ready=data.ready)
    assert proof is None
    with pytest.raises(AssertionError, match="INCONCLUSIVE"):
        resilience._record_overlap(
            tmp_path, stamp, data.deleting["metadata"], data.old["metadata"]["uid"], data.ready, stamp, tie_proof=proof
        )


def test_resilience_bounds_pending_snapshot_retries(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock, overlap_fence_data: SimpleNamespace
) -> None:
    data, clock = overlap_fence_data, topic_wait_clock
    calls: list[tuple[float, float]] = []

    def list_pods(*_args: str, timeout: float) -> str:
        calls.append((clock.now, timeout))
        return dumps({"items": []})

    monkeypatch.setattr(resilience, "run", list_pods)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=lambda: None)
    phase, stamp, snapshot = resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopping": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    )
    assert (phase, stamp) == ("Stopping", data.stopping)
    assert (
        resilience._tied_readiness_proof(data.events, old=data.old, snapshot=snapshot, first_ready=data.ready) is None
    )
    assert 1 < len(calls) <= 30 and 0 < clock.now <= 5
    assert all(started < 5 and 0 < timeout <= 5 - started for started, timeout in calls)


def test_resilience_caps_slow_snapshot_read_by_remaining_budget(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock, overlap_fence_data: SimpleNamespace
) -> None:
    data, clock = overlap_fence_data, topic_wait_clock
    calls: list[tuple[float, float]] = []

    def slow_list(*args: str, timeout: float) -> str:
        calls.append((clock.now, timeout))
        clock.now += timeout
        raise CommandTimedOut(args, timeout)

    monkeypatch.setattr(resilience, "run", slow_list)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=lambda: None)
    assert resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopping": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    ) == ("Stopping", data.stopping, None)
    assert len(calls) == 1 and calls[0][0] == 0 and 0 < calls[0][1] <= 5
    assert clock.now <= 5


def test_resilience_does_not_start_snapshot_after_slow_watch_exhausts_budget(
    monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock, overlap_fence_data: SimpleNamespace
) -> None:
    data, clock = overlap_fence_data, topic_wait_clock
    calls: list[str] = []

    def slow_watch() -> None:
        clock.now += 6
        return None

    monkeypatch.setattr(resilience, "run", lambda *_args, **_kwargs: calls.append("list"))
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=slow_watch)
    assert resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopping": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    ) == ("Stopping", data.stopping, None)
    assert calls == []


def test_resilience_retried_snapshot_cannot_hide_an_earlier_ready_flap(
    monkeypatch: pytest.MonkeyPatch,
    topic_wait_clock: _TopicWaitClock,
    overlap_fence_data: SimpleNamespace,
    tmp_path: Path,
) -> None:
    data = overlap_fence_data
    initial = data.pod("new-uid", "opaque-initial", "False")
    earlier_ready = data.pod("new-uid", "opaque-earlier-ready", "True")
    unready_again = data.pod("new-uid", "opaque-after-flap", "False")
    later_ready = data.pod("new-uid", "opaque-later-ready", "True")
    snapshots = [{"items": []}, {"items": [unready_again]}]
    monkeypatch.setattr(resilience, "run", lambda *_args, **_kwargs: dumps(snapshots.pop(0)))
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=lambda: None)  # The watch is behind the LIST response.
    phase, stamp, snapshot = resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopping": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    )
    assert (phase, stamp, snapshot) == ("Stopping", data.stopping, {"items": [unready_again]})
    events = [
        *data.events[:2],
        {"type": "ADDED", "object": initial},
        {"type": "MODIFIED", "object": earlier_ready},
        {"type": "MODIFIED", "object": unready_again},
        {"type": "MODIFIED", "object": later_ready},
    ]
    proof = resilience._tied_readiness_proof(events, old=data.old, snapshot=snapshot, first_ready=earlier_ready)
    assert proof is None
    with pytest.raises(AssertionError, match="INCONCLUSIVE"):
        resilience._record_overlap(
            tmp_path,
            stamp,
            data.deleting["metadata"],
            data.old["metadata"]["uid"],
            earlier_ready,
            stamp,
            tie_proof=proof,
        )


@pytest.mark.parametrize("failure", ["malformed", "multiple"])
def test_resilience_does_not_retry_an_ambiguous_snapshot(
    monkeypatch: pytest.MonkeyPatch, overlap_fence_data: SimpleNamespace, failure: str
) -> None:
    data = overlap_fence_data
    snapshot = deepcopy(data.snapshot)
    items = [snapshot]
    if failure == "malformed":
        snapshot["status"]["conditions"].append({"type": "Ready", "status": "True"})
    else:
        items.append(data.pod("other-uid", "other-rv", "False"))
    calls: list[str] = []

    def list_pods(*_args: str, **_kwargs: object) -> str:
        calls.append("list")
        assert len(calls) == 1, "retried an ambiguous snapshot"
        return dumps({"items": items})

    monkeypatch.setattr(resilience, "run", list_pods)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="test-namespace")
    watch = SimpleNamespace(old=data.old, first_ready=lambda: None)
    phase, stamp, result = resilience._observe_stop_and_snapshot(
        phases=lambda: {"Stopping": data.stopping}, k8s=k8s, pod_watch=watch, vm_id="vm-7", timeout=10
    )
    assert (phase, stamp) == ("Stopping", data.stopping) and calls == ["list"]
    assert resilience._tied_readiness_proof(data.events, old=data.old, snapshot=result, first_ready=data.ready) is None


def test_resilience_proves_same_second_overlap_with_pod_watch(
    tmp_path: Path, overlap_fence_data: SimpleNamespace
) -> None:
    data = overlap_fence_data
    proof = resilience._tied_readiness_proof(
        data.events, old=data.old, snapshot={"items": [data.snapshot]}, first_ready=data.ready
    )
    assert proof is not None
    ready = resilience._record_overlap(
        tmp_path,
        data.stopping,
        data.deleting["metadata"],
        data.old["metadata"]["uid"],
        data.ready,
        data.stopping,
        tie_proof=proof,
    )
    assert ready == datetime(2026, 12, 15, 21, 49, 28, tzinfo=UTC)
    evidence = loads((tmp_path / "overlap.json").read_text())
    assert evidence["replacement"]["uid"] == "new-uid"
    assert evidence["order_proof"] == "post_stop_unready_pod_watch"
    assert evidence["tie_proof"]["snapshot_resource_version"] == "opaque-before-ready"


@pytest.mark.parametrize(
    ("stopping", "message"),
    [
        ("2026-12-15T21:49:28Z", "share a timestamp; the pod watch did not prove their order"),
        ("2026-12-15T21:49:29Z", "did not precede the replacement's first readiness"),
    ],
)
def test_resilience_explains_ambiguous_and_reversed_overlap(
    tmp_path: Path, overlap_fence_data: SimpleNamespace, stopping: str, message: str
) -> None:
    data = overlap_fence_data
    with pytest.raises(AssertionError, match=message):
        resilience._record_overlap(
            tmp_path,
            stopping,
            data.deleting["metadata"],
            data.old["metadata"]["uid"],
            data.ready,
            "2026-12-15T21:49:28Z",
        )


@pytest.mark.parametrize(
    "failure",
    [
        "deletion_tie",
        "ready_before_stop",
        "different_ready_uid",
        "malformed_proof",
        "truncated_matching_proof",
        "invalid_proof_order",
        "negative_proof_index",
        "boolean_proof_index",
        "missing_proof_rv",
    ],
)
def test_resilience_tie_proof_does_not_override_identity_or_deletion_order(
    tmp_path: Path, overlap_fence_data: SimpleNamespace, failure: str
) -> None:
    data = overlap_fence_data
    proof = resilience._tied_readiness_proof(
        data.events, old=data.old, snapshot={"items": [data.snapshot]}, first_ready=data.ready
    )
    assert proof is not None
    ready = deepcopy(data.ready)
    stopping, ready_at = data.stopping, data.stopping
    if failure == "deletion_tie":
        stopping = ready_at = "2026-12-15T21:49:10Z"
    elif failure == "ready_before_stop":
        stopping = "2026-12-15T21:49:29Z"
    elif failure == "different_ready_uid":
        ready["metadata"]["uid"] = "different-uid"
    elif failure == "malformed_proof":
        proof = {"method": "watch"}
    elif failure == "truncated_matching_proof":
        proof = {"method": "post_stop_unready_pod_watch", "replacement_uid": ready["metadata"]["uid"]}
    elif failure == "invalid_proof_order":
        proof = {**proof, "snapshot_index": proof["first_ready_index"]}
    elif failure == "negative_proof_index":
        proof = {**proof, "deletion_index": -1}
    elif failure == "boolean_proof_index":
        proof = {**proof, "deletion_index": False}
    elif failure == "missing_proof_rv":
        proof = {**proof, "snapshot_resource_version": ""}
    with pytest.raises((AssertionError, RuntimeError), match="INCONCLUSIVE"):
        resilience._record_overlap(
            tmp_path, stopping, data.deleting["metadata"], data.old["metadata"]["uid"], ready, ready_at, tie_proof=proof
        )


@pytest.mark.parametrize(
    "failure",
    [
        "snapshot_ready",
        "snapshot_unknown",
        "snapshot_deleting",
        "missing_ready_condition",
        "duplicate_ready_conditions",
        "ready_flap",
        "malformed_ready_event",
        "other_ready_uid",
        "preexisting_candidate",
        "old_not_deleted",
        "watch_relisted",
        "missing_snapshot_rv",
        "wrong_event_rv",
        "wrong_snapshot_uid",
        "wrong_snapshot_owner",
        "error_event",
        "multiple_candidates",
        "missing_first_ready",
    ],
)
def test_resilience_rejects_unproven_same_second_overlap(
    tmp_path: Path, overlap_fence_data: SimpleNamespace, failure: str
) -> None:
    data = overlap_fence_data
    events = deepcopy(data.events)
    snapshot = deepcopy(data.snapshot)
    first_ready = deepcopy(data.ready)
    snapshots = [snapshot]
    if failure == "snapshot_ready":
        snapshots = [deepcopy(data.ready)]
    elif failure == "snapshot_unknown":
        snapshot["status"]["conditions"][0]["status"] = "Unknown"
    elif failure == "snapshot_deleting":
        snapshot["metadata"]["deletionTimestamp"] = "2026-12-15T21:49:28Z"
    elif failure == "missing_ready_condition":
        snapshot["status"]["conditions"] = []
    elif failure == "duplicate_ready_conditions":
        snapshot["status"]["conditions"].append({"type": "Ready", "status": "True"})
    elif failure == "ready_flap":
        snapshot["metadata"]["resourceVersion"] = "opaque-after-flap"
        ready_again = data.pod("new-uid", "opaque-ready-again", "True")
        events = [
            *events[:3],
            events[3],
            {"type": "MODIFIED", "object": snapshot},
            {"type": "MODIFIED", "object": ready_again},
        ]
    elif failure == "malformed_ready_event":
        snapshot["metadata"]["resourceVersion"] = "opaque-after-malformed"
        earlier = data.pod("new-uid", "opaque-malformed", "True")
        earlier["status"]["conditions"].append({"type": "Ready", "status": "False"})
        events = [
            *events[:3],
            {"type": "MODIFIED", "object": earlier},
            {"type": "MODIFIED", "object": snapshot},
            events[3],
        ]
        first_ready = earlier
    elif failure == "other_ready_uid":
        other = data.pod("other-uid", "other-ready", "True")
        if data.case == "metering":
            other["metadata"]["name"] = "metering-other"
        other_events = [{"type": "ADDED", "object": other}, {"type": "DELETED", "object": other}]
        events = (
            [*events[:3], *other_events, events[3]]
            if data.case == "metering"
            else [*events[:2], *other_events, *events[2:]]
        )
        first_ready = other
    elif failure == "preexisting_candidate":
        events = [events[0], events[2], events[1], events[3]]
    elif failure == "old_not_deleted":
        events.pop(1)
    elif failure == "watch_relisted":
        events.insert(3, {"type": "ADDED", "object": deepcopy(snapshot)})
    elif failure == "missing_snapshot_rv":
        del snapshot["metadata"]["resourceVersion"]
    elif failure == "wrong_event_rv":
        events[2]["object"]["metadata"]["resourceVersion"] = "other-version"
    elif failure == "wrong_snapshot_uid":
        snapshot["metadata"]["uid"] = "other-uid"
    elif failure == "wrong_snapshot_owner":
        snapshot["metadata"]["ownerReferences"][0]["uid"] = "other-owner"
    elif failure == "error_event":
        events.insert(2, {"type": "ERROR", "object": {"code": 410}})
    elif failure == "multiple_candidates":
        other = data.pod("other-uid", "other-version", "False")
        snapshots.append(other)
    elif failure == "missing_first_ready":
        first_ready = {}

    proof = resilience._tied_readiness_proof(
        events, old=data.old, snapshot={"items": snapshots}, first_ready=first_ready
    )
    assert proof is None
    with pytest.raises((AssertionError, RuntimeError), match="INCONCLUSIVE"):
        resilience._record_overlap(
            tmp_path,
            data.stopping,
            data.deleting["metadata"],
            data.old["metadata"]["uid"],
            data.ready,
            data.stopping,
            tie_proof=proof,
        )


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


def _hub_with_vm_phase(monkeypatch: pytest.MonkeyPatch, phase: str = "Running") -> SimpleNamespace:
    response = {
        "metadata": {
            "name": "vm-cr",
            "uid": "ci-uid",
            "namespace": "osac",
            "labels": {"osac.openshift.io/computeinstance-uuid": "vm-1"},
        },
        "spec": {"runStrategy": "Halted"},
        "status": {
            "phase": phase,
            "virtualMachineReference": {"kubeVirtVirtualMachineName": "vm-1", "namespace": "guest-ns"},
        },
    }
    monkeypatch.setattr(resilience, "run", lambda *_args, **_kwargs: dumps(response))
    return SimpleNamespace(base_args=lambda: ["kubectl"], namespace="osac")


@pytest.fixture
def stop_headstart_state(monkeypatch: pytest.MonkeyPatch, topic_wait_clock: _TopicWaitClock) -> SimpleNamespace:
    """Kubernetes reads for an isolated test VM on a separate guest cluster."""
    state = SimpleNamespace(
        clock=topic_wait_clock,
        ci={
            "metadata": {
                "name": "ci-1",
                "uid": "ci-uid",
                "namespace": "osac",
                "labels": {"osac.openshift.io/computeinstance-uuid": "vm-1"},
            },
            "spec": {"runStrategy": "Halted"},
            "status": {
                "phase": "Running",
                "virtualMachineReference": {"kubeVirtVirtualMachineName": "vm-1", "namespace": "guest-ns"},
            },
        },
        vm={
            "metadata": {"name": "vm-1", "uid": "vm-uid", "namespace": "guest-ns"},
            "spec": {"runStrategy": "Always"},
            "status": {"printableStatus": "Running"},
        },
        vmis=[
            {
                "metadata": {
                    "name": "vm-1",
                    "uid": "vmi-uid",
                    "namespace": "guest-ns",
                    "ownerReferences": [
                        {"kind": "VirtualMachine", "name": "vm-1", "uid": "vm-uid", "controller": True}
                    ],
                },
                "status": {"phase": "Running"},
            }
        ],
        reads=[],
        on_read=None,
        raw_vm=None,
        raw_vmis=None,
    )
    state.hub = SimpleNamespace(namespace="osac", base_args=lambda: ["kubectl", "--kubeconfig", "/test/hub-kubeconfig"])
    state.vm_k8s = SimpleNamespace(
        namespace="guest-ns", base_args=lambda: ["kubectl", "--kubeconfig", "/test/virt-kubeconfig"]
    )

    def read(*args: str, timeout: float) -> str:
        index = args.index("get")
        resource = args[index + 1]
        namespace = args[args.index("-n") + 1]
        kubeconfig = args[args.index("--kubeconfig") + 1]
        state.reads.append((resource, namespace, kubeconfig, state.clock.now, timeout))
        if state.on_read is not None:
            state.on_read(resource, timeout)
        if resource.startswith("computeinstance"):
            assert namespace == "osac" and kubeconfig == "/test/hub-kubeconfig"
            return dumps(state.ci)
        assert namespace == "guest-ns" and kubeconfig == "/test/virt-kubeconfig"
        if resource.startswith("virtualmachineinstance"):
            if state.raw_vmis is not None:
                return state.raw_vmis
            assert "--field-selector=metadata.name=vm-1" in args or (
                "--field-selector" in args and args[args.index("--field-selector") + 1] == "metadata.name=vm-1"
            )
            return dumps({"items": state.vmis})
        assert resource.startswith("virtualmachine")
        if state.raw_vm is not None:
            return state.raw_vm
        return dumps(state.vm)

    monkeypatch.setattr(resilience, "run", read)
    return state


@pytest.mark.parametrize(
    ("spec", "expected"),
    [
        ({"runStrategy": "Always"}, "waiting"),
        ({"runStrategy": "Halted"}, "halted"),
        ({"running": False}, "halted"),
        ({"runStrategy": "Manual"}, "unsupported"),
    ],
)
def test_head_start_reads_exact_vm_and_vmi_from_guest_cluster(
    stop_headstart_state: SimpleNamespace, spec: dict[str, Any], expected: str
) -> None:
    state = stop_headstart_state
    state.vm["spec"] = spec
    identity, progress = resilience._read_vm_progress(state.vm_k8s, vm_name="vm-1", expected=None, deadline=5)
    assert identity == resilience._VMIdentity(vm_uid="vm-uid", vmi_uid="vmi-uid")
    assert progress == expected
    assert len(state.reads) == 2
    assert all(
        namespace == "guest-ns" and config == "/test/virt-kubeconfig" for _, namespace, config, _, _ in state.reads
    )
    assert all(0 < timeout <= 5 for *_, timeout in state.reads)


@pytest.mark.parametrize("spec", [{"runStrategy": "Halted"}, {"running": False}])
def test_head_start_releases_immediately_for_a_running_vm_that_has_received_stop(
    stop_headstart_state: SimpleNamespace, spec: dict[str, Any]
) -> None:
    state = stop_headstart_state
    state.vm["spec"] = spec
    elapsed, reason = resilience._stop_head_start(
        state.vm_k8s,
        vm_name="vm-1",
        identity=resilience._VMIdentity(vm_uid="vm-uid", vmi_uid="vmi-uid"),
        phases=lambda: {"Running": "start"},
        timeout=5,
    )
    assert (elapsed, reason) == (0, "run_strategy_halted")
    assert state.clock.sleeps == []


@pytest.mark.parametrize("spec", [{"runStrategy": "Manual"}, {"runStrategy": ""}, {}])
def test_head_start_falls_back_immediately_when_vm_strategy_is_unknown(
    stop_headstart_state: SimpleNamespace, spec: dict[str, Any]
) -> None:
    state = stop_headstart_state
    state.vm["spec"] = spec
    elapsed, reason = resilience._stop_head_start(
        state.vm_k8s,
        vm_name="vm-1",
        identity=resilience._VMIdentity(vm_uid="vm-uid", vmi_uid="vmi-uid"),
        phases=lambda: {"Running": "start"},
        timeout=5,
    )
    assert (elapsed, reason) == (0, "strategy_unavailable")
    assert state.clock.sleeps == []


def test_head_start_bounds_wait_for_a_slow_running_vm(stop_headstart_state: SimpleNamespace) -> None:
    state = stop_headstart_state
    elapsed, reason = resilience._stop_head_start(
        state.vm_k8s,
        vm_name="vm-1",
        identity=resilience._VMIdentity(vm_uid="vm-uid", vmi_uid="vmi-uid"),
        phases=lambda: {"Running": "start"},
        timeout=5,
    )
    assert reason == "elapsed" and elapsed == state.clock.now
    assert 3 <= elapsed <= 5 and len(state.reads) > 2
    assert all(0 < timeout <= 5 - started for _, _, _, started, timeout in state.reads)
    assert all(sleep <= 0.2 for sleep in state.clock.sleeps)


def test_head_start_rejects_ci_already_stopping(stop_headstart_state: SimpleNamespace) -> None:
    state = stop_headstart_state
    with pytest.raises(RuntimeError, match="INCONCLUSIVE"):
        resilience._stop_head_start(
            state.vm_k8s,
            vm_name="vm-1",
            identity=resilience._VMIdentity(vm_uid="vm-uid", vmi_uid="vmi-uid"),
            phases=lambda: {"Running": "start", "Stopping": "stop"},
            timeout=5,
        )
    assert state.clock.sleeps == []


def test_head_start_does_not_start_a_second_read_after_budget_is_exhausted(
    stop_headstart_state: SimpleNamespace,
) -> None:
    state = stop_headstart_state

    def slow_vm(resource: str, _timeout: float) -> None:
        if resource.startswith("virtualmachine") and not resource.startswith("virtualmachineinstance"):
            state.clock.now += 4.5

    state.on_read = slow_vm
    elapsed, reason = resilience._stop_head_start(
        state.vm_k8s,
        vm_name="vm-1",
        identity=resilience._VMIdentity(vm_uid="vm-uid", vmi_uid="vmi-uid"),
        phases=lambda: {"Running": "start"},
        timeout=5,
    )
    assert (elapsed, reason) == (4.5, "elapsed")
    assert len(state.reads) == 1 and state.reads[0][0] == "virtualmachine"


def _mock_restart_head_start(
    monkeypatch: pytest.MonkeyPatch, *, on_delete_start: Callable[[], None] | None = None
) -> dict[str, Any]:
    identity = resilience._VMIdentity(vm_uid="vm-uid", vmi_uid="vmi-uid")
    monkeypatch.setattr(resilience, "_read_vm_progress", lambda *_args, **_kwargs: (identity, "waiting"))
    monkeypatch.setattr(resilience, "_stop_head_start", lambda *_args, **_kwargs: (0, "run_strategy_halted"))
    return {
        "ci_uid": "ci-uid",
        "vm_k8s": SimpleNamespace(namespace="guest-ns"),
        "vm_name": "vm-1",
        "before_delete": lambda _deadline: None,
        "on_delete_start": on_delete_start or (lambda: None),
    }


@pytest.mark.parametrize(
    "failure",
    [
        "ci_stopping",
        "ci_replaced",
        "ci_wrong_label",
        "ci_wrong_vm_reference",
        "ci_wrong_namespace",
        "phase_watch_stopping",
        "vm_replaced",
        "vm_stopped",
        "vm_terminating",
        "vm_wrong_namespace",
        "vmi_replaced",
        "vmi_terminating",
        "vmi_missing",
        "vmi_multiple",
        "vmi_stopped",
        "vmi_wrong_owner",
        "vmi_wrong_name",
        "vmi_wrong_namespace",
        "vmi_read_failure",
        "vmi_read_timeout",
        "malformed_vmi_read",
        "read_failure",
        "read_timeout",
        "malformed_read",
        "malformed_vm_spec",
        "malformed_strategy",
        "malformed_running",
        "ambiguous_strategy",
    ],
)
def test_resilience_does_not_delete_service_for_unsafe_vm_head_start(
    monkeypatch: pytest.MonkeyPatch, stop_headstart_state: SimpleNamespace, tmp_path: Path, failure: str
) -> None:
    state = stop_headstart_state
    vm_reads = 0
    vmi_reads = 0
    phase_reads = 0
    deletions: list[str] = []
    attempts: list[str] = []
    if failure == "ci_stopping":
        state.ci["status"]["phase"] = "Stopping"

    def mutate(resource: str, _timeout: float) -> None:
        nonlocal vm_reads, vmi_reads
        if resource.startswith("virtualmachineinstance"):
            vmi_reads += 1
            if vmi_reads == 2:
                if failure == "vmi_read_failure":
                    raise CommandFailed(1, ["kubectl"], stderr="forbidden")
                if failure == "vmi_read_timeout":
                    raise CommandTimedOut(("kubectl",), 1)
                if failure == "malformed_vmi_read":
                    state.raw_vmis = "{"
            return
        if not resource.startswith("virtualmachine"):
            return
        vm_reads += 1
        if vm_reads != 2:
            return
        if failure == "vm_replaced":
            state.vm["metadata"]["uid"] = "other-vm"
        elif failure == "ci_replaced":
            state.ci["metadata"]["uid"] = "other-ci"
        elif failure == "ci_wrong_label":
            state.ci["metadata"]["labels"]["osac.openshift.io/computeinstance-uuid"] = "other-vm"
        elif failure == "ci_wrong_vm_reference":
            state.ci["status"]["virtualMachineReference"]["kubeVirtVirtualMachineName"] = "other-vm"
        elif failure == "ci_wrong_namespace":
            state.ci["metadata"]["namespace"] = "other-ns"
        elif failure == "vm_stopped":
            state.vm["status"]["printableStatus"] = "Stopping"
        elif failure == "vm_terminating":
            state.vm["metadata"]["deletionTimestamp"] = "2026-12-25T00:00:00Z"
        elif failure == "vm_wrong_namespace":
            state.vm["metadata"]["namespace"] = "other-ns"
        elif failure == "vmi_replaced":
            state.vmis[0]["metadata"]["uid"] = "other-vmi"
        elif failure == "vmi_terminating":
            state.vmis[0]["metadata"]["deletionTimestamp"] = "2026-12-25T00:00:00Z"
        elif failure == "vmi_missing":
            state.vmis.clear()
        elif failure == "vmi_multiple":
            other = deepcopy(state.vmis[0])
            other["metadata"]["uid"] = "other-vmi"
            state.vmis.append(other)
        elif failure == "vmi_stopped":
            state.vmis[0]["status"]["phase"] = "Succeeded"
        elif failure == "vmi_wrong_owner":
            state.vmis[0]["metadata"]["ownerReferences"][0]["uid"] = "other-vm"
        elif failure == "vmi_wrong_name":
            state.vmis[0]["metadata"]["name"] = "other-vmi"
        elif failure == "vmi_wrong_namespace":
            state.vmis[0]["metadata"]["namespace"] = "other-ns"
        elif failure == "read_failure":
            raise CommandFailed(1, ["kubectl"], stderr="forbidden")
        elif failure == "read_timeout":
            raise CommandTimedOut(("kubectl",), 1)
        elif failure == "malformed_read":
            state.raw_vm = "{"
        elif failure == "malformed_vm_spec":
            state.vm["spec"] = []
        elif failure == "malformed_strategy":
            state.vm["spec"] = {"runStrategy": 7}
        elif failure == "malformed_running":
            state.vm["spec"] = {"running": "false"}
        elif failure == "ambiguous_strategy":
            state.vm["spec"] = {"runStrategy": "Always", "running": True}

    def phases() -> dict[str, str]:
        nonlocal phase_reads
        phase_reads += 1
        if failure == "phase_watch_stopping" and phase_reads > 1:
            return {"Running": "start", "Stopping": "stop"}
        return {"Running": "start"}

    state.on_read = mutate
    monkeypatch.setattr(resilience, "_delete_pod", lambda *_args: deletions.append("deleted"))
    grpc = SimpleNamespace(update_compute_instance_run_strategy=lambda **_kwargs: None)
    with pytest.raises((RuntimeError, AssertionError, CommandFailed, CommandTimedOut, ValueError)):
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "metering-1", "uid": "old"}},
            directory=tmp_path,
            grpc=grpc,
            vm_id="vm-1",
            hub=state.hub,
            ci_name="ci-1",
            ci_uid="ci-uid",
            vm_k8s=state.vm_k8s,
            vm_name="vm-1",
            before_delete=lambda _deadline: None,
            on_delete_start=lambda: attempts.append("attempt"),
            phases=phases,
            deleted_at=lambda: "",
            timeout=30,
        )
    assert deletions == [] and attempts == []
    evidence = loads((tmp_path / "coordination.json").read_text())
    assert evidence["outcome"] == "failed" and "pod_delete_call_seconds" not in evidence
    if failure in ("ci_replaced", "ci_wrong_label", "ci_wrong_vm_reference", "ci_wrong_namespace"):
        assert evidence["failure_stage"] == "final_vm_guard"


@pytest.mark.parametrize("stop_spec", [{"runStrategy": "Halted"}, {"running": False}])
def test_resilience_revalidates_leader_then_fresh_vm_before_deletion_and_records_timings(
    monkeypatch: pytest.MonkeyPatch, stop_headstart_state: SimpleNamespace, tmp_path: Path, stop_spec: dict[str, Any]
) -> None:
    state, clock = stop_headstart_state, stop_headstart_state.clock
    calls: list[str] = []

    def observe(resource: str, _timeout: float) -> None:
        if resource.startswith("computeinstance"):
            calls.append("ci")
            clock.now += 1.3 if "leader" in calls else 0.1
        elif resource.startswith("virtualmachineinstance"):
            calls.append("vmi")
            clock.now += 0.1
        elif resource.startswith("virtualmachine"):
            calls.append("vm")
            clock.now += 0.1

    def stop(**_kwargs: object) -> None:
        calls.append("stop")
        clock.now += 0.4
        state.vm["spec"] = stop_spec

    def verify(topic: str, *, expected_cluster_id: str, deadline: float) -> dict[str, Any]:
        calls.append("leader")
        assert topic == "heartbeat" and expected_cluster_id == "cluster-1" and deadline > clock.now
        clock.now += 1.2
        return {"leader": 3}

    def phases() -> dict[str, str]:
        calls.append("phase")
        return {"Running": "start"}

    def delete(*_args: object) -> str:
        calls.append("delete")
        clock.now += 0.7
        return "2026-12-25T00:00:00Z"

    def mark_delete_attempt() -> None:
        calls.append("delete_attempt")
        clock.now += 0.3

    state.on_read = observe
    monkeypatch.setattr(resilience, "_delete_pod", delete)
    kafka = SimpleNamespace(verify_topic=verify)
    assert (
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "broker-0", "uid": "old"}},
            directory=tmp_path,
            grpc=SimpleNamespace(update_compute_instance_run_strategy=stop),
            vm_id="vm-1",
            hub=state.hub,
            ci_name="ci-1",
            ci_uid="ci-uid",
            vm_k8s=state.vm_k8s,
            vm_name="vm-1",
            before_delete=lambda deadline: resilience._verify_restart_leader(
                kafka, topic="heartbeat", cluster_id="cluster-1", leader=3, deadline=deadline
            ),
            on_delete_start=mark_delete_attempt,
            phases=phases,
            deleted_at=lambda: "",
            timeout=30,
        )
        == "2026-12-25T00:00:00Z"
    )
    before_delete = calls[: calls.index("delete")]
    indices = [
        max(index for index, value in enumerate(before_delete) if value == label)
        for label in ("leader", "ci", "vm", "vmi", "phase", "delete_attempt")
    ]
    assert indices == sorted(indices) and len(set(indices)) == len(indices)
    assert calls.count("delete_attempt") == 1 and calls[-2:] == ["delete_attempt", "delete"]
    evidence = loads((tmp_path / "coordination.json").read_text())
    assert evidence["vm_stop_head_start_reason"] == "run_strategy_halted"
    assert evidence["vm_stop_head_start_seconds"] == pytest.approx(0.2)
    assert evidence["pod_delete_call_seconds"] == pytest.approx(0.7)
    assert evidence["outcome"] == "pod_deleted"


@pytest.mark.parametrize("failure", ["changed", "timeout", "unavailable", "wrong_cluster"])
def test_resilience_does_not_delete_broker_if_revalidated_leader_is_unusable(
    monkeypatch: pytest.MonkeyPatch, stop_headstart_state: SimpleNamespace, tmp_path: Path, failure: str
) -> None:
    state = stop_headstart_state
    calls: list[tuple[str, str, float]] = []
    deletions: list[str] = []
    attempts: list[str] = []

    def stop(**_kwargs: object) -> None:
        state.vm["spec"] = {"runStrategy": "Halted"}

    def verify(topic: str, *, expected_cluster_id: str, deadline: float) -> dict[str, Any]:
        calls.append((topic, expected_cluster_id, deadline))
        if failure == "timeout":
            raise CommandTimedOut(("kcat",), 1)
        if failure == "unavailable":
            raise KafkaTopicPending(topic, "no leader")
        if failure == "wrong_cluster":
            raise RuntimeError("INCONCLUSIVE: Kafka metadata came from a different cluster")
        return {"leader": 4}

    monkeypatch.setattr(resilience, "_delete_pod", lambda *_args: deletions.append("deleted"))
    kafka = SimpleNamespace(verify_topic=verify)
    with pytest.raises(RuntimeError, match="INCONCLUSIVE"):
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "broker-0", "uid": "old"}},
            directory=tmp_path,
            grpc=SimpleNamespace(update_compute_instance_run_strategy=stop),
            vm_id="vm-1",
            hub=state.hub,
            ci_name="ci-1",
            ci_uid="ci-uid",
            vm_k8s=state.vm_k8s,
            vm_name="vm-1",
            before_delete=lambda deadline: resilience._verify_restart_leader(
                kafka, topic="heartbeat", cluster_id="cluster-1", leader=3, deadline=deadline
            ),
            on_delete_start=lambda: attempts.append("attempt"),
            phases=lambda: {"Running": "start"},
            deleted_at=lambda: "",
            timeout=30,
        )
    assert deletions == [] and attempts == []
    assert len(calls) == 1 and calls[0][:2] == ("heartbeat", "cluster-1")
    evidence = loads((tmp_path / "coordination.json").read_text())
    assert evidence["outcome"] == "failed" and evidence["failure_stage"] == "target_revalidation"
    assert evidence["vm_stop_head_start_reason"] == "run_strategy_halted"
    assert "pod_delete_call_seconds" not in evidence


def test_resilience_unknown_initial_strategy_skips_head_start_but_keeps_final_guards(
    monkeypatch: pytest.MonkeyPatch, stop_headstart_state: SimpleNamespace, tmp_path: Path
) -> None:
    state = stop_headstart_state
    state.vm["spec"] = {"runStrategy": "Manual"}
    calls: list[str] = []

    def observe(resource: str, _timeout: float) -> None:
        if resource.startswith("computeinstance"):
            calls.append("ci")
        elif resource.startswith("virtualmachineinstance"):
            calls.append("vmi")
        elif resource.startswith("virtualmachine"):
            calls.append("vm")

    def phases() -> dict[str, str]:
        calls.append("phase")
        return {"Running": "start"}

    state.on_read = observe
    monkeypatch.setattr(resilience, "_delete_pod", lambda *_args: calls.append("delete") or "2026-12-25T00:00:00Z")
    grpc = SimpleNamespace(update_compute_instance_run_strategy=lambda **_kwargs: calls.append("stop"))
    assert (
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "metering-1", "uid": "old"}},
            directory=tmp_path,
            grpc=grpc,
            vm_id="vm-1",
            hub=state.hub,
            ci_name="ci-1",
            ci_uid="ci-uid",
            vm_k8s=state.vm_k8s,
            vm_name="vm-1",
            before_delete=lambda _deadline: calls.append("revalidate"),
            on_delete_start=lambda: calls.append("delete_attempt"),
            phases=phases,
            deleted_at=lambda: "",
            timeout=30,
        )
        == "2026-12-25T00:00:00Z"
    )
    staged = calls[calls.index("stop") + 1 : calls.index("revalidate")]
    final = calls[calls.index("revalidate") + 1 : calls.index("delete")]
    assert "vm" not in staged and "vmi" not in staged
    assert all(item in final for item in ("ci", "vm", "vmi", "phase"))
    assert calls[-2:] == ["delete_attempt", "delete"]
    assert state.clock.sleeps == []
    evidence = loads((tmp_path / "coordination.json").read_text())
    assert evidence["vm_stop_head_start_reason"] == "strategy_unavailable"
    assert evidence["vm_stop_head_start_seconds"] == 0


def test_resilience_requests_vm_stop_before_waiting_for_deletion_timestamp(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    stops: list[tuple[str, str]] = []
    grpc = SimpleNamespace(
        update_compute_instance_run_strategy=lambda *, ci_id, run_strategy: stops.append((ci_id, run_strategy))
    )
    hub = _hub_with_vm_phase(monkeypatch)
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
            **_mock_restart_head_start(monkeypatch),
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
    hub = _hub_with_vm_phase(monkeypatch)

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
            **_mock_restart_head_start(monkeypatch),
        )
    assert stops == ["stopped"]


@pytest.mark.parametrize("failure", ["timeout", "api_error"])
def test_resilience_marks_delete_attempt_before_an_uncertain_delete_error(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, failure: str
) -> None:
    calls: list[str] = []
    hub = _hub_with_vm_phase(monkeypatch)

    def delete(*_args: object) -> str:
        calls.append("delete")
        assert calls == ["delete_attempt", "delete"]
        if failure == "timeout":
            raise CommandTimedOut(("kubectl",), 1)
        raise CommandFailed(1, ["kubectl"], stderr="request failed")

    monkeypatch.setattr(resilience, "_delete_pod", delete)
    grpc = SimpleNamespace(update_compute_instance_run_strategy=lambda **_kwargs: None)
    with pytest.raises(CommandTimedOut if failure == "timeout" else CommandFailed):
        resilience._restart_and_stop_vm(
            k8s=SimpleNamespace(),
            pod={"metadata": {"name": "broker-0", "uid": "old"}},
            directory=tmp_path,
            grpc=grpc,
            vm_id="vm-1",
            hub=hub,
            ci_name="vm-cr",
            phases=lambda: {"Running": "start"},
            deleted_at=lambda: "",
            timeout=30,
            **_mock_restart_head_start(monkeypatch, on_delete_start=lambda: calls.append("delete_attempt")),
        )
    assert calls == ["delete_attempt", "delete"]
    evidence = loads((tmp_path / "coordination.json").read_text())
    assert evidence["outcome"] == "failed" and evidence["failure_stage"] == "pod_delete"


def test_resilience_does_not_restart_when_vm_already_stopping(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    deletions: list[str] = []
    monkeypatch.setattr(resilience, "_delete_pod", lambda *_args: deletions.append("deleted"))
    grpc = SimpleNamespace(update_compute_instance_run_strategy=lambda **_kwargs: None)
    hub = _hub_with_vm_phase(monkeypatch, phase="Stopping")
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
            **_mock_restart_head_start(monkeypatch),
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
    hub = _hub_with_vm_phase(monkeypatch)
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
            **_mock_restart_head_start(monkeypatch),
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
        with pytest.raises(RuntimeError, match="watch disconnected"):
            resilience._tied_readiness_proof(
                watch.events(), old=old, snapshot={"items": [replacement]}, first_ready=replacement
            )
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
        ("probe_failure", None),
        ("lag_failure", None),
        ("lag_unavailable", None),
        ("mismatched_tenant", None),
        ("default_tenant", "tenant1"),
        ("custom_username", "tenant2"),
        ("matching_tenant", "tenant1"),
        ("no_committed_offset", "tenant1"),
        ("new_tenant", "tenant1"),
        ("pending_source", "tenant1"),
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
    snapshots: list[str] = []
    lag_calls: list[str] = []
    tenant_created = False

    def verify_topic(_self: KafkaEvidence, topic: str, *, deadline: float | None = None) -> dict[str, int]:
        calls.append(topic)
        if scenario == "unreachable":
            raise RuntimeError("offline")
        if scenario == "new_tenant" and not tenant_created:
            raise KafkaTopicPending(topic, "does not exist yet")
        if scenario == "pending_source" and topic.startswith("osac.events."):
            raise KafkaTopicPending(topic, "does not exist yet")
        return {"leader": 1}

    monkeypatch.setattr(KafkaEvidence, "verify_topic", verify_topic)

    def probe(_self: KafkaEvidence, topic: str) -> None:
        snapshots.append(topic)
        if scenario == "probe_failure":
            raise RuntimeError("read access denied")

    monkeypatch.setattr(KafkaEvidence, "probe", probe)

    def sample_lag(_self: KafkaConsumerLag, _topic: str) -> dict[str, int]:
        lag_calls.append(_topic)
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
        expected_error = (
            "Run the metering resilience test alone with -n 0" if scenario in ("parallel", "mixed") else "."
        )
        with pytest.raises(pytest.UsageError, match=expected_error):
            e2e_conftest.pytest_collection_finish(session)
        if scenario in ("unreachable", "probe_failure"):
            assert calls == ["osac.metering.heartbeat.tenant1"]
            if scenario == "probe_failure":
                assert snapshots == ["osac.metering.heartbeat.tenant1"] and not lag_calls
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
        if scenario == "new_tenant":
            assert not snapshots and not lag_calls
            tenant_created = True
            observer = options.stash[resilience._KAFKA_OBSERVER_KEY]
            assert len(resilience._wait_for_topics(observer, topics=tuple(calls), tenant="tenant1", timeout=1)) == 3
        elif scenario == "pending_source":
            assert snapshots == calls[:2] and lag_calls == ["osac.metering.heartbeat.tenant1"]
        else:
            assert snapshots == calls and lag_calls == [f"osac.metering.heartbeat.{expected_tenant}"]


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

        def create(self) -> ManagedKafkaCredentials:
            calls.append("user-create")
            if scenario == "create_failure":
                raise RuntimeError("create failed")
            return ManagedKafkaCredentials(username=self.name, password=TEST_READER_PASSWORD, ca_bundle="public-ca")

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

        def check(self, _deadline: float | None = None) -> None:
            pass

        def close(self) -> None:
            calls.append("pod-close")

    def verify_topic(_self: KafkaEvidence, _topic: str) -> None:
        if scenario == "preflight_failure":
            raise RuntimeError("offline")

    monkeypatch.setattr(resilience_io, "TemporaryKafkaConfig", Temporary)
    monkeypatch.setattr(resilience_io, "TemporaryKcatPod", Pod)
    monkeypatch.setattr(KafkaEvidence, "verify_topic", verify_topic)
    monkeypatch.setattr(KafkaEvidence, "probe", lambda _self, _topic: None)
    monkeypatch.setattr(KafkaConsumerLag, "sample", lambda _self, _topic: {"lag": 0})
    item = SimpleNamespace(path=Path(resilience.__file__), module=resilience, get_closest_marker=lambda _marker: None)
    with contextlib.ExitStack() as cleanup:
        options = SimpleNamespace(getoption=lambda _name, **_kwargs: False, stash={}, add_cleanup=cleanup.callback)
        session = SimpleNamespace(config=options, items=[item])
        if scenario == "success":
            e2e_conftest.pytest_collection_finish(session)
            observer = options.stash[resilience._KAFKA_OBSERVER_KEY]
            assert observer.args[:6] == ("kubectl", "exec", "pod", "--", "kcat", "-F")
            assert isinstance(options.stash[resilience._KAFKA_CONFIG_KEY], ManagedKafkaCredentials)
            assert not list(tmp_path.iterdir())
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


def test_setup_plan_skips_cluster_hooks_and_kafka_preflight(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OSAC_METERING_RESILIENCE_E2E", "true")
    monkeypatch.setattr(e2e_conftest, "_conformance_target", lambda: False)
    monkeypatch.setattr(e2e_conftest, "_quota_defaults_before", {"quota": ("id", 1)})

    def unexpected(*_args: object, **_kwargs: object) -> None:
        pytest.fail("setup-plan contacted the cluster")

    monkeypatch.setattr(e2e_conftest, "_private_grpc_for_hooks", unexpected)
    monkeypatch.setattr(e2e_conftest, "_expose_metering_adapter_route", unexpected)
    item = SimpleNamespace(path=Path(resilience.__file__), module=resilience, get_closest_marker=lambda _marker: True)
    config = SimpleNamespace(getoption=lambda name, *_args, **_kwargs: name == "setupplan")
    session = SimpleNamespace(config=config, items=[item])
    e2e_conftest.pytest_sessionstart(session)
    e2e_conftest.pytest_collection_finish(session)
    e2e_conftest.pytest_sessionfinish(session, 0)


@pytest.mark.parametrize("restart", [True, False])
def test_only_non_restart_metering_tests_expose_a_route(monkeypatch: pytest.MonkeyPatch, restart: bool) -> None:
    monkeypatch.delenv("OSAC_METERING_RESILIENCE_E2E", raising=False)
    monkeypatch.delenv("METERING_ADAPTER_URL", raising=False)
    calls: list[str] = []
    monkeypatch.setattr(e2e_conftest, "_expose_metering_adapter_route", lambda ns: calls.append(ns))
    path = Path(resilience.__file__) if restart else Path("/tmp/another-metering-test.py")
    item = SimpleNamespace(path=path, get_closest_marker=lambda _marker: True)
    session = SimpleNamespace(config=SimpleNamespace(getoption=lambda *_args, **_kwargs: False), items=[item])
    e2e_conftest.pytest_collection_finish(session)
    assert len(calls) == (0 if restart else 1)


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
                "data": {"password": base64.b64encode(TEST_EXAMPLE_READER_PASSWORD.encode()).decode()},
            }
        raise AssertionError((resource, name, namespace))

    return SimpleNamespace(namespace="osac", base_args=lambda: ["kubectl"], get_json=get_json)


@pytest.mark.parametrize("failure", [None, "bad_secret", "wrong_secret_owner", "changed_uid"])
def test_temporary_kafka_config_is_scoped_private_and_cleaned(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, failure: str | None
) -> None:
    monkeypatch.setattr(tempfile, "tempdir", str(tmp_path))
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
    else:
        config = temporary.create()
        assert config.username == temporary.name
        assert config.password == TEST_EXAMPLE_READER_PASSWORD
        assert config.ca_bundle == "-----BEGIN CERTIFICATE-----\npublic-ca\n"
        assert TEST_EXAMPLE_READER_PASSWORD not in repr(config)
        assert config.ca_bundle not in repr(config)
    acl = created[0]["spec"]["authorization"]["acls"]
    assert [entry["resource"]["name"] for entry in acl] == [
        "osac.metering.heartbeat.tenant1",
        "osac.metering.dlq.tenant1",
        "osac.events.tenant1",
        "echo-group",
    ]
    assert all(entry["operations"] == ["Read", "Describe"] for entry in acl[:3])
    assert all(
        entry["resource"]["type"] == "topic" and entry["resource"]["patternType"] == "literal" for entry in acl[:3]
    )
    assert acl[3]["resource"]["type"] == "group" and acl[3]["operations"] == ["Describe"]
    if failure == "changed_uid":
        with pytest.raises(RuntimeError, match="refusing to delete changed Kafka user"):
            temporary.close()
        assert not deleted
    else:
        temporary.close()
        assert deleted == [{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": "created-uid"}}]
    assert not list(tmp_path.iterdir())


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
    identity_timeouts: list[object] = []

    def command(_self: TemporaryKcatPod, *args: str, data: dict[str, Any]) -> str:
        if "--dry-run=server" in args:
            return dumps(data)
        if args[0] == "create":
            created.append(data)
            return dumps({"metadata": metadata})
        assert args[:3] == ("delete", "--raw", f"/api/v1/namespaces/kafka-ns/pods/{pod.name}")
        deleted.append(data)
        return "{}"

    def fake_run(*args: str, **kwargs: object) -> str:
        calls.append(args)
        if "get" in args:
            identity_timeouts.append(kwargs.get("timeout"))
            return dumps(get_json())
        return ""

    monkeypatch.setattr(TemporaryKcatPod, "_command", command)
    monkeypatch.setattr(resilience_io, "run", fake_run)
    pod.create()
    manifest = created[0]
    spec = manifest["spec"]
    container = spec["containers"][0]
    assert spec["automountServiceAccountToken"] is False
    assert spec["securityContext"]["runAsUser"] == 1000
    assert spec["securityContext"]["runAsNonRoot"] is True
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
    assert identity_timeouts and all(timeout == 15 for timeout in identity_timeouts)
    pod.close()
    assert deleted == [{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": "pod-uid"}}]
    assert any("--for=delete" in call for call in calls)


@pytest.mark.parametrize(
    ("pod_uid", "container_uid", "image", "uid", "node_selector"),
    [
        (None, None, None, 1000, True),
        (1000740000, None, None, None, True),
        (None, 1000740000, None, None, True),
        (0, 1000740000, None, None, True),
        (None, None, "mirror", 1000, True),
        (None, None, "custom", None, False),
        (None, 1234, "custom", None, False),
    ],
)
def test_kcat_observer_preserves_admission_and_custom_image_user(
    monkeypatch: pytest.MonkeyPatch,
    pod_uid: int | None,
    container_uid: int | None,
    image: str | None,
    uid: int | None,
    node_selector: bool,
) -> None:
    digest = TemporaryKcatPod.default_image.partition("@")[2]
    selected_image = {None: None, "mirror": f"example.invalid/mirror@{digest}", "custom": "custom:fixture"}[image]
    pod = TemporaryKcatPod(
        hub=SimpleNamespace(base_args=lambda: ["kubectl"]),
        namespace="kafka-ns",
        secret_name="reader",
        username="reader",
        ca_bundle="-----BEGIN CERTIFICATE-----",
        image=selected_image,
    )

    def admit(_self: TemporaryKcatPod, *args: str, data: dict[str, Any]) -> str:
        assert args[:2] == ("create", "--dry-run=server")
        if pod_uid is not None:
            data["spec"]["securityContext"]["runAsUser"] = pod_uid
        if container_uid is not None:
            data["spec"]["containers"][0]["securityContext"]["runAsUser"] = container_uid
        return dumps(data)

    monkeypatch.setattr(TemporaryKcatPod, "_command", admit)
    assert pod._run_as_user() == uid
    spec = pod._manifest(run_as_user=uid)["spec"]
    assert spec["securityContext"].get("runAsUser") == uid
    assert spec["securityContext"]["runAsNonRoot"] is True
    assert ("nodeSelector" in spec) == node_selector
    assert spec["volumes"][1]["emptyDir"]["medium"] == "Memory"


@pytest.mark.parametrize("uid", [0, -1, 2**32 - 1, "1000", True])
def test_kcat_observer_rejects_invalid_admission_uid(monkeypatch: pytest.MonkeyPatch, uid: object) -> None:
    pod = TemporaryKcatPod(
        hub=SimpleNamespace(base_args=lambda: ["kubectl"]),
        namespace="kafka-ns",
        secret_name="reader",
        username="reader",
        ca_bundle="-----BEGIN CERTIFICATE-----",
    )

    def admit(_self: TemporaryKcatPod, *_args: str, data: dict[str, Any]) -> str:
        data["spec"]["containers"][0]["securityContext"]["runAsUser"] = uid
        return dumps(data)

    monkeypatch.setattr(TemporaryKcatPod, "_command", admit)
    with pytest.raises(RuntimeError, match="invalid UID"):
        pod.create()
    assert not pod.attempted


def test_kcat_observer_reports_admission_failure(monkeypatch: pytest.MonkeyPatch) -> None:
    def forbidden(*_args: object, **_kwargs: object) -> None:
        raise CommandFailed(1, ["kubectl"], stderr="private diagnostic")

    monkeypatch.setattr(TemporaryKcatPod, "_command", forbidden)
    pod = TemporaryKcatPod(
        hub=SimpleNamespace(base_args=lambda: ["kubectl"]),
        namespace="kafka-ns",
        secret_name="reader",
        username="reader",
        ca_bundle="-----BEGIN CERTIFICATE-----",
    )
    with pytest.raises(RuntimeError, match="admission check failed") as exc:
        pod.create()
    assert "private diagnostic" not in str(exc.value) and not pod.attempted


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
        yield SimpleNamespace(poll=lambda: None, stderr=None, terminate=lambda: None, wait=lambda **_kwargs: 0)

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


def test_reader_retains_only_safe_diagnostics_without_failing_on_transient_error(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    state = {"stopped": False}
    stderr = StringIO("connection refused by advertised-broker.example:9093 private-payload\n")

    @contextlib.contextmanager
    def fake_process(*_args: str, **_kwargs: object) -> Iterator[SimpleNamespace]:
        yield SimpleNamespace(
            poll=lambda: 1 if state["stopped"] else None,
            stderr=stderr,
            terminate=lambda: None,
            wait=lambda **_kwargs: 0,
        )

    monkeypatch.setattr(resilience_io, "managed_process", fake_process)
    reader = KafkaEvidence(brokers="bootstrap:9093", config="config").reader(
        topic="heartbeat", offset=0, directory=tmp_path
    )
    with reader.running():
        assert reader._diagnostic_thread is not None
        reader._diagnostic_thread.join(timeout=1)
        reader.drain()  # a transient error does not fail a running reader
        state["stopped"] = True
        with pytest.raises(RuntimeError, match="last diagnostic: connection") as exc:
            reader.drain()
        assert "advertised-broker" not in str(exc.value)
    assert reader.errors.read_text() == "Last observed Kafka reader diagnostic: connection\n"


def test_reader_ignores_normal_kcat_startup_diagnostics(tmp_path: Path) -> None:
    reader = KafkaEvidence(brokers="bootstrap:9093", config="config").reader(
        topic="heartbeat", offset=0, directory=tmp_path
    )
    try:
        reader._capture_diagnostics(StringIO("% Reading configuration from file /work/kcat.conf\n"))
        assert reader._last_diagnostic is None
        assert not reader.errors.exists()
    finally:
        reader.database.close()


def test_reader_teardown_tolerates_exit_race(monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    calls = 0

    def wait(*, timeout: int) -> int:
        nonlocal calls
        calls += 1
        if calls == 1:
            raise subprocess.TimeoutExpired("kcat", timeout)
        return 0

    def gone() -> None:
        raise ProcessLookupError

    @contextlib.contextmanager
    def fake_process(*_args: str, **_kwargs: object) -> Iterator[SimpleNamespace]:
        yield SimpleNamespace(poll=lambda: None, stderr=None, terminate=lambda: None, wait=wait, kill=gone)

    monkeypatch.setattr(resilience_io, "managed_process", fake_process)
    reader = KafkaEvidence(brokers="bootstrap:9093", config="config").reader(
        topic="heartbeat", offset=0, directory=tmp_path
    )
    with reader.running():
        pass
    assert calls == 2


def _discovery_client() -> SimpleNamespace:
    meter = {
        "metadata": {"name": "metering-1", "uid": "meter-uid", "labels": {"app.kubernetes.io/component": "metering"}},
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

    def get_json(*, resource: str, name: str, namespace: str | None = None) -> dict[str, Any]:
        if resource == "pod" and name == "metering-1":
            return meter
        if resource == "endpoints" and name == "lab-metering-echo-adapter":
            return {"subsets": [{"addresses": [{"targetRef": {"kind": "Pod", "name": "echo-1", "uid": "echo-uid"}}]}]}
        if resource == "pod" and name == "echo-1":
            return {
                "metadata": {"uid": "echo-uid"},
                "spec": {
                    "containers": [
                        {
                            "name": "echo-adapter",
                            "env": [
                                {"name": "KAFKA_CONSUMER_GROUP", "value": "echo-group"},
                                {"name": "KAFKA_BROKERS", "value": meter["spec"]["containers"][0]["env"][0]["value"]},
                            ],
                        }
                    ]
                },
            }
        if resource == "kafkauser.kafka.strimzi.io" and name == "metering-user" and namespace == "kafka-ns":
            return {"metadata": {"labels": {"strimzi.io/cluster": "kafka-cluster"}}}
        if resource == "kafka.kafka.strimzi.io" and name == "kafka-cluster" and namespace == "kafka-ns":
            return {"status": {"listeners": [{"bootstrapServers": "external-kafka:9093"}]}}
        raise AssertionError((resource, name, namespace))

    def list_json(*, resource: str, namespace: str | None = None) -> dict[str, Any]:
        assert namespace in ("osac", "kafka-ns")
        service = {
            "metadata": {"name": "lab-metering-echo-adapter", "labels": {"app.kubernetes.io/component": "echo-adapter"}}
        }
        route = {"spec": {"host": "external-adapter", "to": {"kind": "Service", "name": "lab-metering-echo-adapter"}}}
        return {"items": {"pods": [meter], "services": [service], "routes.route.openshift.io": [route]}[resource]}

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
        "meter-uid",
        "kafka-ns",
        "kafka-cluster",
        "kafka-cluster-kafka-bootstrap.kafka-ns.svc:9093",
        "lab-metering-echo-adapter",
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
    assert result.echo_service == "lab-metering-echo-adapter"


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
    assert result.echo_service == "lab-metering-echo-adapter"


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


@pytest.mark.parametrize("same_namespace", [False, True])
def test_resilience_discovery_accepts_short_bootstrap_only_within_namespace(
    discovery_environment: None, same_namespace: bool
) -> None:
    client = _discovery_client()
    meter = client.list_json(resource="pods", namespace="osac")["items"][0]
    meter["spec"]["containers"][0]["env"][0]["value"] = "kafka-cluster-kafka-bootstrap:9093"
    if same_namespace:
        client.namespace = "kafka-ns"
        assert resilience._discover(client).internal_brokers == "kafka-cluster-kafka-bootstrap:9093"
    else:
        with pytest.raises(RuntimeError, match="brokers do not identify the discovered Kafka cluster"):
            resilience._discover(client)


def test_resilience_discovery_preserves_broker_override_for_cluster_id_validation(
    discovery_environment: None, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("OSAC_RESILIENCE_BROKERS", "foreign-broker:9093")
    assert resilience._discover(_discovery_client()).brokers == "foreign-broker:9093"


def test_resilience_discovery_rejects_echo_using_another_kafka_cluster(discovery_environment: None) -> None:
    client = _discovery_client()
    original = client.get_json

    def get_json(*, resource: str, name: str, namespace: str | None = None) -> dict[str, Any]:
        result = original(resource=resource, name=name, namespace=namespace)
        if resource == "pod" and name == "echo-1":
            result["spec"]["containers"][0]["env"][1]["value"] = "foreign-kafka:9093"
        return result

    client.get_json = get_json
    with pytest.raises(RuntimeError, match="echo-adapter brokers differ"):
        resilience._discover(client)


def test_resilience_revalidates_discovery_before_fault(monkeypatch: pytest.MonkeyPatch) -> None:
    old, new = object(), object()
    monkeypatch.setattr(resilience, "_discover", lambda _hub: old)
    resilience._revalidate_discovery(None, old)
    monkeypatch.setattr(resilience, "_discover", lambda _hub: new)
    with pytest.raises(RuntimeError, match="discovery changed"):
        resilience._revalidate_discovery(None, old)


@pytest.mark.parametrize("case", ["match", "meter_mismatch", "observer_mismatch", "unavailable", "changed"])
def test_kafka_cluster_binding_checks_all_endpoints_and_identity(monkeypatch: pytest.MonkeyPatch, case: str) -> None:
    calls: list[tuple[str, str]] = []
    discovery = SimpleNamespace(
        kafka_namespace="kafka-ns",
        kafka_cluster="cluster",
        internal_brokers="meter-a:9093,meter-b:9093",
        brokers="meter-a:9093,observer-b:9093",
        echo_group="echo-group",
    )
    hub = SimpleNamespace(get_json=lambda **_kwargs: {"metadata": {"uid": "uid"}, "status": {"clusterId": "A"}})

    class Query:
        def __init__(self, **kwargs: object) -> None:
            self.address = str(kwargs["brokers"])

        def cluster_id(self) -> str:
            calls.append(("meter", self.address))
            return "B" if case == "meter_mismatch" else "A"

    def observer_id(_topic: str, *, brokers: str) -> str:
        calls.append(("observer", brokers))
        if case == "unavailable":
            raise RuntimeError("cluster ID unavailable")
        # The same hostname resolving differently at the observer must fail.
        return "B" if case == "observer_mismatch" else "A"

    monkeypatch.setattr(resilience, "KafkaConsumerLag", Query)
    observer = SimpleNamespace(cluster_id=observer_id)
    expected = ("other-uid", "A") if case == "changed" else None
    if case == "match":
        assert resilience._verify_kafka_cluster_ids(
            hub, discovery=discovery, config=Path("config"), observer=observer, topic="heartbeat"
        ) == ("uid", "A")
        assert set(calls) == {
            ("meter", "meter-a:9093"),
            ("meter", "meter-b:9093"),
            ("observer", "meter-a:9093"),
            ("observer", "observer-b:9093"),
        }
    else:
        with pytest.raises(RuntimeError):
            resilience._verify_kafka_cluster_ids(
                hub,
                discovery=discovery,
                config=Path("config"),
                observer=observer,
                topic="heartbeat",
                expected_identity=expected,
            )
        if case == "changed":
            assert not calls


@pytest.mark.parametrize("metadata", [{"uid": "uid"}, {"clusterId": "A"}])
def test_kafka_cluster_binding_requires_resource_uid_and_cluster_id(metadata: dict[str, str]) -> None:
    hub = SimpleNamespace(get_json=lambda **_kwargs: {"metadata": metadata, "status": metadata})
    discovery = SimpleNamespace(kafka_namespace="kafka-ns", kafka_cluster="cluster")
    with pytest.raises(RuntimeError, match="no UID or cluster ID"):
        resilience._verify_kafka_cluster_ids(
            hub, discovery=discovery, config=Path("config"), observer=None, topic="heartbeat"
        )


@pytest.mark.parametrize(
    ("text", "seconds"), [("+1m", 60.0), ("1m", 60.0), (".5s", 0.5), ("1.s", 1.0), ("3µs", 0.000003), ("3μs", 0.000003)]
)
def test_heartbeat_duration_accepts_go_duration_syntax(text: str, seconds: float) -> None:
    assert resilience._duration_seconds(text) == pytest.approx(seconds)


@pytest.mark.parametrize("text", ["0.1ns", "0s", "-1m", "1m+1s", "\u0661s", "9223372036854775808ns"])
def test_heartbeat_duration_rejects_invalid_go_values(text: str) -> None:
    with pytest.raises(ValueError):
        resilience._duration_seconds(text)


@pytest.mark.parametrize(
    ("phases", "result"),
    [({}, None), ({"Stopped": "b"}, ("Stopped", "b")), ({"Stopping": "a", "Stopped": "b"}, ("Stopping", "a"))],
)
def test_stopping_transition_falls_back_to_stopped(phases: dict[str, str], result: tuple[str, str] | None) -> None:
    assert resilience._stop_transition(phases) == result


@pytest.mark.parametrize(("lag", "end", "valid"), [(0, 5, True), (0, 6, False), (1, 5, False)])
def test_settlement_requires_zero_lag_for_the_same_snapshot(lag: int, end: int, valid: bool) -> None:
    sample = {"lag": lag, "end": end}
    if valid:
        resilience._check_snapshot_lag(sample, end_offset=5)
    else:
        with pytest.raises(AssertionError):
            resilience._check_snapshot_lag(sample, end_offset=5)


def test_echo_observations_are_deduplicated_and_conflicts_are_rejected() -> None:
    event = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    assert resilience._distinct_echo_deliveries([event, event], resource_id="vm-7") == [event]
    conflicting = dict(event, type="different")
    with pytest.raises(AssertionError, match="conflicting"):
        resilience._distinct_echo_deliveries([event, conflicting], resource_id="vm-7")
    missing_id = dict(event)
    del missing_id["id"]
    with pytest.raises(AssertionError, match="no event ID"):
        resilience._distinct_echo_deliveries([missing_id], resource_id="vm-7")


def test_echo_baseline_rejects_preexisting_vm() -> None:
    resilience._check_echo_baseline([], resource_id="vm-7")
    resilience._check_echo_baseline([{"id": "unrelated", "data": None}], resource_id="vm-7")
    event = _heartbeat("first", START, START + timedelta(minutes=1), "60.000000")
    with pytest.raises(AssertionError, match="already appears"):
        resilience._check_echo_baseline([event], resource_id="vm-7")


def test_replacement_wait_caps_slow_reads_and_stops_at_deadline(
    topic_wait_clock: _TopicWaitClock, monkeypatch: pytest.MonkeyPatch
) -> None:
    clock = topic_wait_clock
    calls: list[tuple[float, int]] = []

    def list_slowly(*_args: str, timeout: int) -> str:
        calls.append((clock.now, timeout))
        clock.now += min(14, timeout)
        return dumps({"items": []})

    monkeypatch.setattr(resilience, "run", list_slowly)
    old = {"metadata": {"name": "pod", "uid": "uid", "ownerReferences": [{"controller": True, "uid": "owner"}]}}
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="kafka")
    with pytest.raises(E2EFailure, match="Replacement pod did not become ready"):
        resilience._wait_for_replacement(k8s, old=old, timeout=25)
    assert calls == [(0, 15), (24, 1)]
    assert all(start < 25 and timeout <= 25 - start for start, timeout in calls)


def test_cleanup_restoration_retries_timed_out_read_and_accepts_original_pod(
    topic_wait_clock: _TopicWaitClock, monkeypatch: pytest.MonkeyPatch
) -> None:
    clock = topic_wait_clock
    calls: list[tuple[float, int]] = []
    old = {
        "metadata": {"name": "pod", "uid": "uid"},
        "status": {
            "phase": "Running",
            "containerStatuses": [{"ready": True}],
            "conditions": [{"type": "Ready", "status": "True"}],
        },
    }

    def read(*_args: str, timeout: int) -> str:
        calls.append((clock.now, timeout))
        if len(calls) == 1:
            clock.now += 2
            raise CommandTimedOut(("kubectl",), 2)
        return dumps({"items": [old]})

    monkeypatch.setattr(resilience, "run", read)
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="kafka")
    resilience._wait_for_target_restored(k8s, old=old, timeout=25)
    assert calls == [(0, 15), (12, 13)]


def test_cleanup_restoration_bounds_timed_out_reads_and_reports_target(
    topic_wait_clock: _TopicWaitClock, monkeypatch: pytest.MonkeyPatch
) -> None:
    clock = topic_wait_clock
    calls: list[tuple[float, int]] = []

    def read(*_args: str, timeout: int) -> str:
        calls.append((clock.now, timeout))
        clock.now += min(14, timeout)
        raise CommandTimedOut(("kubectl",), timeout)

    monkeypatch.setattr(resilience, "run", read)
    old = {"metadata": {"name": "pod", "uid": "uid"}}
    k8s = SimpleNamespace(base_args=lambda: ["kubectl"], namespace="kafka")
    with pytest.raises(E2EFailure, match="not restored before cleanup") as exc:
        resilience._wait_for_target_restored(k8s, old=old, timeout=25)
    assert exc.value.kind == Kind.STUCK_STATE
    assert exc.value.ids == {"Deployment": "pod"}
    assert calls == [(0, 15), (24, 1)] and clock.now == 25


def test_generic_wait_does_not_reenter_predicate_after_deadline(topic_wait_clock: _TopicWaitClock) -> None:
    calls = 0

    def slow() -> bool:
        nonlocal calls
        calls += 1
        topic_wait_clock.now += 26
        return False

    with pytest.raises(StuckState):
        resilience._wait(
            slow, description="slow condition", kind=WaitResourceKind.COMPUTE_INSTANCE, resource_id="vm-7", timeout=25
        )
    assert calls == 1


def test_settlement_reserves_full_quiet_period_after_late_evidence(
    topic_wait_clock: _TopicWaitClock, monkeypatch: pytest.MonkeyPatch
) -> None:
    from tests.e2e.core import runner

    clock = topic_wait_clock
    monkeypatch.setattr(runner, "time", clock)
    settlement = resilience._SettlementWindow(quiet_period=600)

    def arrived_and_quiet() -> bool:
        settlement.observe(("late",) if clock.now >= 450 else ("initial",))
        return clock.now >= 450 and settlement.is_quiet()

    settlement.wait(arrived_and_quiet, vm_id="vm-7", timeout=900)
    assert clock.now == 1050


@pytest.mark.parametrize("case", ["duplicate", "alternate", "wrong_service", "unknown_host"])
def test_echo_service_rejects_ambiguous_or_unrelated_routes(
    discovery_environment: None, monkeypatch: pytest.MonkeyPatch, case: str
) -> None:
    client = _discovery_client()
    original = client.list_json

    def list_json(*, resource: str, namespace: str | None = None) -> dict[str, Any]:
        result = original(resource=resource, namespace=namespace)
        if resource == "routes.route.openshift.io":
            if case == "duplicate":
                result["items"] *= 2
            elif case == "alternate":
                result["items"][0]["spec"]["alternateBackends"] = [{"kind": "Service", "name": "other"}]
            elif case == "wrong_service":
                result["items"][0]["spec"]["to"]["name"] = "other"
            elif case == "unknown_host":
                result["items"][0]["spec"]["host"] = "different-adapter"
        return result

    client.list_json = list_json
    monkeypatch.setenv("METERING_ADAPTER_URL", "https://external-adapter")
    with pytest.raises(RuntimeError, match="Route"):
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


def test_resilience_discovery_rejects_ambiguous_adapter_endpoints(discovery_environment: None) -> None:
    client = _discovery_client()
    get_original = client.get_json

    def duplicate_endpoints(*, resource: str, name: str, namespace: str | None = None) -> dict[str, Any]:
        result = get_original(resource=resource, name=name, namespace=namespace)
        if resource == "endpoints":
            result["subsets"][0]["addresses"] *= 2
        return result

    client.get_json = duplicate_endpoints
    with pytest.raises(RuntimeError, match="one ready echo-adapter pod"):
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
