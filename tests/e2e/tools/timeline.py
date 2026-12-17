"""Merge one failure snapshot's evidence about a resource into one timeline, sorted by time.

    python tests/e2e/tools/timeline.py <snapshot-folder> <resource-id-or-name>

The folder is a snapshot under failures/<worker>/<nn-test>/ (or snapshots/...). The sources are the flight recorder's
`timeline-*.jsonl`, the component logs `log-*.txt` (kubectl --timestamps) and `k8s-events.json`. A flight line names
the resource by its ID, CR name or UID. A line that matches the query also adds its ID and UID to the query, so a CR
name finds the fulfillment lines of the same resource. This script imports nothing from tests.e2e, so it runs from any
checkout.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

_FRACTION = re.compile(r"\.(\d+)")
_LOG_LINE = re.compile(r"^(\d{4}-\d{2}-\d{2}T\S+)\s(.*)$")


@dataclass(frozen=True)
class Entry:
    time: datetime
    source: str
    text: str


def parse_time(value: object) -> datetime:
    """An RFC 3339 timestamp as an aware UTC datetime. Nanoseconds are cut to microseconds; a bad value sorts first."""
    text = str(value or "").replace("Z", "+00:00")
    text = _FRACTION.sub(lambda match: "." + match.group(1)[:6].ljust(6, "0"), text, count=1)
    try:
        parsed = datetime.fromisoformat(text)
    except ValueError:
        return datetime.min.replace(tzinfo=UTC)
    return parsed if parsed.tzinfo is not None else parsed.replace(tzinfo=UTC)


def _matches(key: str, *values: object) -> bool:
    return any(key in str(value) for value in values if value)


def _flight_text(line: dict[str, Any]) -> str:
    if "event_type" in line:
        return (
            f"{line.get('event_type', '')} {line.get('kind', '')} name={line.get('name', '')} "
            f"state={line.get('state', '')} stateTransitionTime={line.get('state_transition_time', '')} "
            f"deletionTimestamp={line.get('deletion_timestamp', '')} finalizers={line.get('finalizers', [])}"
        )
    return (
        f"{line.get('kind', '')} {line.get('name', '')} phase={line.get('phase', '')} "
        f"phaseTransitionTime={line.get('phaseTransitionTime', '')} "
        f"deletionTimestamp={line.get('deletionTimestamp', '')} finalizers={line.get('finalizers', [])}"
    )


def _flight_lines(folder: Path) -> list[dict[str, Any]]:
    lines = []
    for path in sorted(folder.glob("timeline-*.jsonl")):
        for raw in path.read_text(encoding="utf-8", errors="replace").splitlines():
            try:
                line = json.loads(raw)
            except json.JSONDecodeError:
                continue
            if isinstance(line, dict):
                lines.append(line)
    return lines


def _log_lines(folder: Path) -> list[tuple[str, str, str]]:
    lines = []
    for path in sorted(folder.glob("log-*.txt")):
        for raw in path.read_text(encoding="utf-8", errors="replace").splitlines():
            if match := _LOG_LINE.match(raw):
                lines.append((path.stem, match.group(1), match.group(2)))
    return lines


def _event_items(folder: Path) -> list[dict[str, Any]]:
    path = folder / "k8s-events.json"
    if not path.exists():
        return []
    return json.loads(path.read_text(encoding="utf-8")).get("items", [])


def build_timeline(folder: Path, query: str) -> list[Entry]:
    """Every entry about the query in the snapshot folder, oldest first. Ties keep source order."""
    flight = _flight_lines(folder)
    keys = {query}
    for line in flight:
        if _matches(query, line.get("id"), line.get("name"), line.get("uid")):
            keys.update(str(line[field]) for field in ("id", "uid") if line.get(field))
            # A CR's name names its resource in logs and events. A fulfillment name is the user's and may be generic.
            if "event_type" not in line and line.get("name"):
                keys.add(str(line["name"]))
    entries: list[Entry] = []
    for line in flight:
        if any(_matches(key, line.get("id"), line.get("name"), line.get("uid")) for key in keys):
            entries.append(Entry(parse_time(line.get("ts")), "flight", _flight_text(line)))
    for source, when, text in _log_lines(folder):
        if any(key in text for key in keys):
            entries.append(Entry(parse_time(when), source, text))
    for item in _event_items(folder):
        involved = item.get("involvedObject") or {}
        if any(_matches(key, involved.get("name"), involved.get("uid"), item.get("message")) for key in keys):
            when = item.get("lastTimestamp") or item.get("eventTime") or item.get("firstTimestamp")
            target = f"{involved.get('kind', '')}/{involved.get('name', '')}"
            entries.append(
                Entry(parse_time(when), "k8s-event", f"{item.get('reason', '')} {target}: {item.get('message', '')}")
            )
    return sorted(entries, key=lambda entry: entry.time)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("folder", type=Path, help="a snapshot folder")
    parser.add_argument("resource", help="the resource's ID, CR name or UID")
    args = parser.parse_args(argv)
    if not args.folder.is_dir():
        print(f"not a snapshot folder: {args.folder}", file=sys.stderr)
        return 2
    entries = build_timeline(args.folder, args.resource)
    if not entries:
        print(f"no evidence about {args.resource} in {args.folder}", file=sys.stderr)
        return 1
    for entry in entries:
        print(f"{entry.time.isoformat(timespec='microseconds')}  {entry.source:<24} {entry.text}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
