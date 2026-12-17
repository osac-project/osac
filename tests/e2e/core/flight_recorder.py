"""Record each fulfillment event and CR state change of an xdist worker, so a failure can show what happened.

A failed test can only explain itself from history the API keeps. A deleted record is archived, and its state
transitions go with it. Two background streams per worker append one JSON line per change:

- the fulfillment private events stream (`osac.private.v1.Events/Watch`, read through grpcurl), and
- one `kubectl get --watch` per OSAC CRD.

Each line keeps only the fields listed in `fulfillment_record` and `k8s_record`: never a spec, a credential or user
data. The `flight` snapshot source copies the lines for a failure's IDs, or for its time window when there are no
IDs, into `timeline-<id>.jsonl` in the snapshot folder.

A recorder never fails a test. Stream errors are counted, written to `flight-errors-<worker>.txt` and the stream
restarts after a delay. Each file rotates once at MAX_BYTES and keeps one previous generation.
"""

from __future__ import annotations

import codecs
import functools
import json
import logging
import os
import re
import subprocess
import tempfile
import threading
from collections.abc import Callable, Iterator, Mapping
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from tests.e2e.core.failure_snapshot import _RESOURCES, SourceFn, Window, record_error, write_text
from tests.e2e.core.sanitize import sanitize_obj, sanitize_text

logger = logging.getLogger(__name__)

MAX_BYTES = 20 * 1024 * 1024
MAX_BUFFER_CHARS = 8 * 1024 * 1024
MAX_RESTARTS = 20
RESTART_DELAY_S = 10.0
MAX_TIMELINE_LINES = 5000
MAX_ERROR_LINES = 50
STDERR_TAIL = 500
EVENTS_WATCH = "osac.private.v1.Events/Watch"
# The Event fields that are not the payload. The payload is the one object-valued field left.
EVENT_ENVELOPE = frozenset({"id", "type", "timestamp", "externalBillingId", "billingState", "actor"})
# The label the operator puts on a CR that carries the fulfillment ID of its resource.
_ID_LABELS = {"computeinstances.osac.openshift.io": "osac.openshift.io/compute-instance-id"}
K8S_RESOURCES = tuple(resource for _, resource in _RESOURCES)
_FRACTION = re.compile(r"\.(\d+)")
_ERRORS_FILE = "flight-errors-{worker}.txt"


def parse_time(value: object) -> datetime:
    """An RFC 3339 timestamp as an aware datetime. Nanoseconds are cut to microseconds; a bad value sorts first."""
    text = str(value or "").replace("Z", "+00:00")
    text = _FRACTION.sub(lambda match: "." + match.group(1)[:6].ljust(6, "0"), text, count=1)
    try:
        parsed = datetime.fromisoformat(text)
    except ValueError:
        return datetime.min.replace(tzinfo=UTC)
    return parsed if parsed.tzinfo is not None else parsed.replace(tzinfo=UTC)


def _now() -> str:
    return datetime.now(UTC).isoformat()


def read_json_objects(read: Callable[[int], bytes]) -> Iterator[Any]:
    """Yield each JSON object from a stream of concatenated, possibly pretty-printed, objects as its chunks arrive."""
    decoder = json.JSONDecoder()
    text_decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
    buffer = ""
    while chunk := read(65536):
        buffer += text_decoder.decode(chunk)
        while True:
            buffer = buffer.lstrip()
            if not buffer:
                break
            if not buffer.startswith("{"):
                raise ValueError("stream output is not a JSON object")
            try:
                value, end = decoder.raw_decode(buffer)
            except json.JSONDecodeError:
                if len(buffer) > MAX_BUFFER_CHARS:
                    raise ValueError("one stream object exceeds the buffer limit") from None
                break
            buffer = buffer[end:]
            yield value


def fulfillment_record(event: object) -> dict[str, Any] | None:
    """One line for a fulfillment event: its payload's identity, state and deletion facts only.

    The events stream wraps each Event in an EventsWatchResponse with a single `event` field; a bare Event is also
    accepted.
    """
    if not isinstance(event, dict):
        return None
    if set(event) == {"event"} and isinstance(event["event"], dict):
        event = event["event"]
    kind = next((key for key, value in event.items() if key not in EVENT_ENVELOPE and isinstance(value, dict)), "")
    if not kind:
        return None
    payload = event[kind]
    metadata = payload.get("metadata") or {}
    status = payload.get("status") or {}
    return {
        "ts": event.get("timestamp") or _now(),
        "event_type": event.get("type", ""),
        "kind": kind,
        "id": payload.get("id", ""),
        "name": metadata.get("name", ""),
        "state": status.get("state", ""),
        "state_transition_time": status.get("stateTransitionTime", ""),
        "deletion_timestamp": metadata.get("deletionTimestamp", ""),
        "finalizers": metadata.get("finalizers") or [],
    }


def k8s_record(event: object, resource: str) -> dict[str, Any] | None:
    """One line for a CR watch event: the CR's identity, phase and deletion facts only."""
    if not isinstance(event, dict) or event.get("type") in ("BOOKMARK", "ERROR"):
        return None
    obj = event.get("object") or {}
    meta = obj.get("metadata") or {}
    status = obj.get("status") or {}
    label = _ID_LABELS.get(resource, "")
    return {
        "ts": _now(),
        "kind": obj.get("kind", ""),
        "name": meta.get("name", ""),
        "uid": meta.get("uid", ""),
        "id": (meta.get("labels") or {}).get(label, "") if label else "",
        "phase": status.get("phase", ""),
        "phaseTransitionTime": status.get("phaseTransitionTime", ""),
        "deletionTimestamp": meta.get("deletionTimestamp", ""),
        "finalizers": meta.get("finalizers") or [],
        "resourceVersion": meta.get("resourceVersion", ""),
    }


def _read_lines(path: Path) -> list[dict[str, Any]]:
    """The complete JSON lines of a file that a stream may still be appending to."""
    try:
        text = path.read_text(encoding="utf-8", errors="replace")
    except FileNotFoundError:
        return []
    lines = []
    for raw in text.split("\n"):
        if not raw:
            continue
        try:
            lines.append(json.loads(raw))
        except json.JSONDecodeError:
            continue
    return lines


class FlightRecorder:
    def __init__(
        self,
        directory: Path,
        worker: str,
        *,
        fulfillment_args: Callable[[], list[str]],
        kubectl_args: Callable[[str], list[str]],
    ) -> None:
        self.directory = directory
        self.worker = worker
        self.fulfillment_path = directory / f"flight-fulfillment-{worker}.jsonl"
        self.k8s_path = directory / f"flight-k8s-{worker}.jsonl"
        self._fulfillment_args = fulfillment_args
        self._kubectl_args = kubectl_args
        self._lock = threading.Lock()
        self._stop = threading.Event()
        self._threads: list[threading.Thread] = []
        self._processes: set[subprocess.Popen[bytes]] = set()
        self._sizes: dict[Path, int] = {}
        self.errors = 0
        self.last_error = ""

    # Lines

    def _append(self, path: Path, record: dict[str, Any]) -> None:
        data = (json.dumps(sanitize_obj(record), sort_keys=True, default=str) + "\n").encode()
        with self._lock:
            size = self._sizes.get(path, 0)
            if size and size + len(data) > MAX_BYTES:
                os.replace(path, path.with_name(path.name + ".1"))
                size = 0
            fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
            try:
                os.write(fd, data)
            finally:
                os.close(fd)
            self._sizes[path] = size + len(data)

    def _note(self, message: str) -> None:
        """Count a recorder error and keep its first lines; a note never raises."""
        line = sanitize_text(message).replace("\n", " ")[:1000]
        with self._lock:
            self.errors += 1
            self.last_error = line
            if self.errors <= MAX_ERROR_LINES:
                try:
                    with (self.directory / _ERRORS_FILE.format(worker=self.worker)).open("a", encoding="utf-8") as h:
                        h.write(line + "\n")
                except OSError:
                    logger.warning("The flight recorder could not write its error file")
        logger.warning("E2E flight recorder: %s", line)

    # Streams

    def start(self) -> None:
        self.directory.mkdir(parents=True, exist_ok=True, mode=0o700)
        for path in (self.fulfillment_path, self.k8s_path):
            for stale in (path, path.with_name(path.name + ".1")):
                stale.unlink(missing_ok=True)
        self._stream("fulfillment", self._fulfillment_args, fulfillment_record, self.fulfillment_path)
        for resource in K8S_RESOURCES:
            self._stream(
                resource,
                functools.partial(self._kubectl_args, resource),
                functools.partial(k8s_record, resource=resource),
                self.k8s_path,
            )

    def _stream(self, name: str, argv: Callable[[], list[str]], convert: Callable[[Any], Any], path: Path) -> None:
        thread = threading.Thread(
            target=self._run, args=(name, argv, convert, path), name=f"e2e-flight-{name}", daemon=True
        )
        self._threads.append(thread)
        thread.start()

    def _run(self, name: str, argv: Callable[[], list[str]], convert: Callable[[Any], Any], path: Path) -> None:
        restarts = 0
        try:
            while not self._stop.is_set():
                failure = self._stream_once(name, argv, convert, path)
                if self._stop.is_set():
                    return
                self._note(f"{name}: stream ended ({failure}); restarting")
                restarts += 1
                if restarts > MAX_RESTARTS:
                    self._note(f"{name}: giving up after {MAX_RESTARTS} restarts")
                    return
                self._stop.wait(RESTART_DELAY_S)
        except Exception as exc:  # the thread must end quietly, never with a traceback in the test run
            self._note(f"{name}: recorder stopped ({type(exc).__name__})")

    def _stream_once(self, name: str, argv: Callable[[], list[str]], convert: Callable[[Any], Any], path: Path) -> str:
        """Read one process until it ends; return why it ended. Its argv (with the token) is never logged."""
        try:
            args = argv()
        except Exception as exc:
            return f"argv unavailable ({type(exc).__name__})"
        with tempfile.TemporaryFile() as stderr:
            try:
                process = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=stderr)
            except OSError as exc:
                return f"could not start ({type(exc).__name__})"
            with self._lock:
                self._processes.add(process)
            try:
                for value in read_json_objects(lambda size: os.read(process.stdout.fileno(), size)):
                    try:
                        record = convert(value)
                        if record is not None:
                            self._append(path, record)
                    except Exception as exc:
                        self._note(f"{name}: one event was not recorded ({type(exc).__name__})")
                reason = "closed"
            except ValueError as exc:
                reason = f"unreadable output ({exc})"
            finally:
                with self._lock:
                    self._processes.discard(process)
                if process.poll() is None:
                    process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)
            stderr.seek(0)
            tail = stderr.read()[-STDERR_TAIL:].decode(errors="replace").strip()
        return f"{reason}, exit {process.returncode}" + (f": {tail}" if tail else "")

    def stop(self) -> None:
        self._stop.set()
        with self._lock:
            processes = list(self._processes)
        for process in processes:
            if process.poll() is None:
                process.terminate()
        for thread in self._threads:
            thread.join(timeout=5)

    # Reading

    def _files(self) -> list[Path]:
        paths = (self.fulfillment_path, self.k8s_path)
        return [p for path in paths for p in (path.with_name(path.name + ".1"), path) if p.exists()]

    def timeline(self, ids: Mapping[str, str] | None, since: datetime | None = None) -> list[dict[str, Any]]:
        """The recorded lines for the IDs, or for everything since `since` when there are none, in time order."""
        wanted = {value for value in (ids or {}).values() if value}
        found: list[dict[str, Any]] = []
        for path in self._files():
            for line in _read_lines(path):
                if wanted:
                    if line.get("id") in wanted:
                        found.append(line)
                elif since is None or parse_time(line.get("ts")) >= since:
                    found.append(line)
        found.sort(key=lambda line: parse_time(line.get("ts")))
        return found[:MAX_TIMELINE_LINES]

    def source(self) -> SourceFn:
        """The `flight` snapshot source: this worker's timeline for the failure, written into the snapshot folder."""

        def run(directory: Path, window: Window) -> None:
            lines = self.timeline(window.ids, window.log_start)
            first = next((value for value in window.ids.values() if value), "window")
            safe = re.sub(r"[^A-Za-z0-9_.-]+", "_", first)[:80]
            write_text(
                directory, f"timeline-{safe}.jsonl", "".join(json.dumps(line, sort_keys=True) + "\n" for line in lines)
            )
            if self.errors:
                record_error(directory, "flight", f"{self.errors} recorder error(s); last: {self.last_error}")

        return run


_ACTIVE: FlightRecorder | None = None


def start(
    directory: Path, worker: str, *, fulfillment_args: Callable[[], list[str]], kubectl_args: Callable[[str], list[str]]
) -> FlightRecorder:
    """Start the worker's recorder once; a second call returns the running one."""
    global _ACTIVE
    if _ACTIVE is None:
        recorder = FlightRecorder(directory, worker, fulfillment_args=fulfillment_args, kubectl_args=kubectl_args)
        recorder.start()
        _ACTIVE = recorder
    return _ACTIVE


def active() -> FlightRecorder | None:
    return _ACTIVE


def stop() -> None:
    global _ACTIVE
    if _ACTIVE is not None:
        _ACTIVE.stop()
        _ACTIVE = None
