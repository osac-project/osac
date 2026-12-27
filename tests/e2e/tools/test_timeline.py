from __future__ import annotations

import json
from pathlib import Path

from tests.e2e.tools.timeline import build_timeline

CI_ID = "01a26fd2-2bf2-79ae-bac1-2bdc0be6270d"


def _snapshot(folder: Path) -> None:
    flight = [
        {
            "ts": "2026-12-17T14:34:38Z",
            "event_type": "EVENT_TYPE_OBJECT_UPDATED",
            "kind": "computeInstance",
            "id": CI_ID,
            "name": "web-1",
            "state": "COMPUTE_INSTANCE_STATE_DELETING",
            "state_transition_time": "2026-12-17T14:34:38Z",
            "deletion_timestamp": "",
            "finalizers": [],
        },
        {
            "ts": "2026-12-17T14:34:41.250000+00:00",
            "kind": "ComputeInstance",
            "name": "vm-wqh22",
            "uid": "uid-1",
            "id": CI_ID,
            "phase": "Running",
            "phaseTransitionTime": "2026-12-17T14:34:10Z",
            "deletionTimestamp": "2026-12-17T14:34:41Z",
            "finalizers": [],
        },
    ]
    (folder / f"timeline-{CI_ID}.jsonl").write_text("".join(json.dumps(line) + "\n" for line in flight))
    (folder / "log-osac-operator.txt").write_text(
        "2026-12-17T14:34:40.123456789Z I0 feedback syncing vm-wqh22\n"
        "2026-12-17T14:34:39.500000000Z I0 unrelated reconcile of another object\n"
    )
    events = {
        "items": [
            {
                "lastTimestamp": "2026-12-17T14:34:39Z",
                "reason": "Deleting",
                "involvedObject": {"kind": "ComputeInstance", "name": "vm-wqh22", "uid": "uid-1"},
                "message": "removing the last finalizer",
            },
            {
                "lastTimestamp": "2026-12-17T14:34:39Z",
                "reason": "Pulled",
                "involvedObject": {"kind": "Pod", "name": "other"},
                "message": "unrelated",
            },
        ]
    }
    (folder / "k8s-events.json").write_text(json.dumps(events))


def test_timeline_merges_the_sources_by_time(tmp_path: Path) -> None:
    _snapshot(tmp_path)

    entries = build_timeline(tmp_path, "vm-wqh22")

    assert [entry.source for entry in entries] == ["flight", "k8s-event", "log-osac-operator", "flight"]
    assert [entry.time for entry in entries] == sorted(entry.time for entry in entries)
    assert "removing the last finalizer" in entries[1].text


def test_a_name_query_also_finds_the_fulfillment_lines_of_its_resource(tmp_path: Path) -> None:
    _snapshot(tmp_path)

    by_name = build_timeline(tmp_path, "vm-wqh22")
    by_id = build_timeline(tmp_path, CI_ID)

    assert [entry.text for entry in by_name] == [entry.text for entry in by_id]
    assert all("unrelated" not in entry.text for entry in by_name)
