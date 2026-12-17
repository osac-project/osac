from __future__ import annotations

import json
import sys
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

import pytest

from tests.e2e.core import flight_recorder
from tests.e2e.core.failure_snapshot import Window
from tests.e2e.core.flight_recorder import FlightRecorder, fulfillment_record, k8s_record, read_json_objects

CI_ID = "01a26fd2-2bf2-79ae-bac1-2bdc0be6270d"
_FAKE_TOKEN = "abc123secret"
_FAKE_PASSWORD = "hunter2"
_FAKE_SECRET = f"token={_FAKE_TOKEN}"
CR_WATCH = "computeinstances.osac.openshift.io"


def _recorder(tmp_path: Path) -> FlightRecorder:
    return FlightRecorder(tmp_path, "gw1", fulfillment_args=lambda: [], kubectl_args=lambda resource: [])


def _event(ts: str, state: str, *, deletion: str = "") -> dict[str, Any]:
    return {
        "id": "event-" + ts,
        "type": "EVENT_TYPE_OBJECT_UPDATED",
        "timestamp": ts,
        "computeInstance": {
            "id": CI_ID,
            "metadata": {"name": "web-1", "tenant": "acme", "deletionTimestamp": deletion, "finalizers": ["fin"]},
            "spec": {"templateParameters": {"password": _FAKE_PASSWORD}, "userData": "cloud-config"},
            "status": {"state": state, "stateTransitionTime": "2026-12-17T14:34:38Z"},
        },
        "actor": {"user": {"name": "tenant-admin"}},
    }


def _cr_watch(name: str, deletion: str) -> dict[str, Any]:
    return {
        "type": "MODIFIED",
        "object": {
            "kind": "ComputeInstance",
            "metadata": {
                "name": name,
                "uid": "uid-1",
                "labels": {"osac.openshift.io/compute-instance-id": CI_ID},
                "deletionTimestamp": deletion,
                "finalizers": ["fin"],
                "resourceVersion": "42",
            },
            "spec": {"templateParameters": {"token": _FAKE_TOKEN}},
            "status": {"phase": "Running", "phaseTransitionTime": "2026-12-17T14:34:10Z"},
        },
    }


def test_fulfillment_record_keeps_only_the_listed_fields() -> None:
    record = fulfillment_record(
        _event("2026-12-17T14:34:38Z", "COMPUTE_INSTANCE_STATE_DELETING", deletion="2026-12-17T14:34:41Z")
    )

    assert record == {
        "ts": "2026-12-17T14:34:38Z",
        "event_type": "EVENT_TYPE_OBJECT_UPDATED",
        "kind": "computeInstance",
        "id": CI_ID,
        "name": "web-1",
        "state": "COMPUTE_INSTANCE_STATE_DELETING",
        "state_transition_time": "2026-12-17T14:34:38Z",
        "deletion_timestamp": "2026-12-17T14:34:41Z",
        "finalizers": ["fin"],
    }


def test_a_watch_response_is_unwrapped_to_its_event() -> None:
    record = fulfillment_record({"event": _event("2026-12-17T14:34:38Z", "COMPUTE_INSTANCE_STATE_DELETING")})

    assert record is not None
    assert (record["kind"], record["id"], record["name"]) == ("computeInstance", CI_ID, "web-1")


def test_lines_are_sanitized_and_each_file_stays_within_its_bound(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(flight_recorder, "MAX_BYTES", 1000)
    recorder = _recorder(tmp_path)
    record = fulfillment_record(_event("2026-12-17T14:34:38Z", "COMPUTE_INSTANCE_STATE_DELETING"))
    assert record is not None
    record["name"] = _FAKE_SECRET

    for _ in range(10):
        recorder._append(recorder.fulfillment_path, record)

    rotated = recorder.fulfillment_path.with_name(recorder.fulfillment_path.name + ".1")
    assert rotated.exists()
    assert recorder.fulfillment_path.stat().st_size <= 1000
    assert rotated.stat().st_size <= 1000
    text = recorder.fulfillment_path.read_text() + rotated.read_text()
    assert _FAKE_TOKEN not in text
    assert "<redacted>" in text


def test_json_objects_are_read_from_pretty_printed_chunks() -> None:
    payload = (json.dumps({"a": {"b": "x"}}, indent=2) + "\n" + json.dumps({"c": [1, 2]}, indent=2)).encode()
    chunks = iter([payload[index : index + 7] for index in range(0, len(payload), 7)])

    values = list(read_json_objects(lambda _size: next(chunks, b"")))

    assert values == [{"a": {"b": "x"}}, {"c": [1, 2]}]


def test_timeline_keeps_the_ids_lines_in_time_order(tmp_path: Path) -> None:
    recorder = _recorder(tmp_path)
    deleting = fulfillment_record(_event("2026-12-17T14:34:38Z", "COMPUTE_INSTANCE_STATE_DELETING"))
    other = fulfillment_record(_event("2026-12-17T14:35:00Z", "COMPUTE_INSTANCE_STATE_DELETING"))
    assert deleting is not None and other is not None
    other["id"] = "some-other-instance"
    cr = k8s_record(_cr_watch("vm-wqh22", "2026-12-17T14:34:41Z"), CR_WATCH)
    assert cr is not None
    cr["ts"] = "2026-12-17T14:34:41.250000+00:00"
    recorder._append(recorder.fulfillment_path, deleting)
    recorder._append(recorder.k8s_path, cr)
    recorder._append(recorder.fulfillment_path, other)

    lines = recorder.timeline({"compute_instance": CI_ID})

    assert [line["ts"] for line in lines] == ["2026-12-17T14:34:38Z", "2026-12-17T14:34:41.250000+00:00"]
    assert lines[1]["name"] == "vm-wqh22"
    assert lines[1]["deletionTimestamp"] == "2026-12-17T14:34:41Z"
    assert "spec" not in lines[1]
    assert _FAKE_TOKEN not in json.dumps(lines)


def test_flight_source_writes_the_failures_timeline(tmp_path: Path) -> None:
    recorder = _recorder(tmp_path)
    deleting = fulfillment_record(_event("2026-12-17T14:34:38Z", "COMPUTE_INSTANCE_STATE_DELETING"))
    assert deleting is not None
    recorder._append(recorder.fulfillment_path, deleting)
    snapshot = tmp_path / "snapshot"
    snapshot.mkdir()

    recorder.source()(snapshot, Window(started_at=datetime(2026, 12, 17, tzinfo=UTC), ids={"compute_instance": CI_ID}))

    rows = [json.loads(line) for line in (snapshot / f"timeline-{CI_ID}.jsonl").read_text().splitlines()]
    assert [row["state"] for row in rows] == ["COMPUTE_INSTANCE_STATE_DELETING"]


def test_a_stream_that_exits_reports_why_and_keeps_what_it_wrote(tmp_path: Path) -> None:
    recorder = _recorder(tmp_path)
    event = _event("2026-12-17T14:34:38Z", "COMPUTE_INSTANCE_STATE_DELETING")
    script = (
        f"import sys; sys.stdout.write({json.dumps(json.dumps({'event': event}, indent=2))}); "
        "sys.stderr.write('stream broke'); sys.exit(3)"
    )

    reason = recorder._stream_once(
        "fulfillment", lambda: [sys.executable, "-c", script], fulfillment_record, recorder.fulfillment_path
    )

    assert "exit 3" in reason
    assert "stream broke" in reason
    assert [line["id"] for line in recorder.timeline({"compute_instance": CI_ID})] == [CI_ID]
