from __future__ import annotations

import json
import logging
import re
import subprocess
import threading
from collections.abc import Iterator
from contextlib import contextmanager
from difflib import unified_diff
from typing import TYPE_CHECKING

import yaml

from tests.e2e.core.sanitize import sanitize_obj, sanitize_text

if TYPE_CHECKING:
    from tests.e2e.core.osac_cli import OsacCLI

logger = logging.getLogger(__name__)
_EVENT_HEADER = re.compile(r"^\[\d{2}:\d{2}:\d{2}\] (OBJECT_CREATED|OBJECT_UPDATED|OBJECT_DELETED) ")
_WORKLOAD_KINDS = frozenset({"cluster", "computeinstance", "baremetalinstance"})


def _log_diff(label: str, previous: str, value: object) -> str:
    current = "" if value is None else yaml.safe_dump(sanitize_obj(value), sort_keys=True, allow_unicode=True)
    if current == previous:
        return previous
    diff = "".join(
        unified_diff(
            previous.splitlines(keepends=True),
            current.splitlines(keepends=True),
            fromfile="previous" if previous else "none",
            tofile="current" if current else "none",
        )
    )
    logger.info("%s changes:\n%s", label, diff.rstrip())
    return current


def _read_watch(process: subprocess.Popen[str], label: str, previous: str, stopped: threading.Event) -> None:
    buffer = ""
    deleted = False
    try:
        assert process.stdout is not None
        for line in process.stdout:
            if stopped.is_set():
                return
            header = _EVENT_HEADER.match(line)
            if header:
                if buffer:
                    raise ValueError("incomplete watch object")
                deleted = header.group(1) == "OBJECT_DELETED"
                continue
            if not buffer:
                if not line.strip() or line.startswith("Watching for changes (Ctrl+C to stop)..."):
                    continue
                if not line.lstrip().startswith("{"):
                    raise ValueError("unexpected watch output")
            buffer += line
            try:
                value = json.loads(buffer)
            except json.JSONDecodeError:
                continue
            if not isinstance(value, dict):
                raise ValueError("expected a watch object")
            previous = _log_diff(label, previous, None if deleted else value)
            buffer = ""
            if deleted:
                return
        raise EOFError("watch stream ended")
    except Exception as exc:
        if not stopped.is_set():
            logger.warning("%s watch stopped (%s)", label, type(exc).__name__)


@contextmanager
def watch_osac_changes(cli: OsacCLI, *, kind: str, object_id: str) -> Iterator[None]:
    """Log a sanitized workload snapshot followed by changed YAML sections through context cleanup."""
    label = sanitize_text(f"{kind} {object_id}")
    stopped = threading.Event()
    process: subprocess.Popen[str] | None = None
    reader: threading.Thread | None = None
    try:
        if kind not in _WORKLOAD_KINDS:
            raise ValueError("watch logging supports workload resources")
        value = json.loads(cli._run("get", kind, object_id, "-o", "json", timeout=15))
        if value != []:
            if not isinstance(value, dict):
                raise ValueError("expected a workload object")
            previous = _log_diff(label, "", value)
            process = subprocess.Popen(
                [cli.binary, "--config", cli.config_dir, "get", kind, object_id, "--watch", "-o", "json"],
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
                text=True,
            )
            reader = threading.Thread(target=_read_watch, args=(process, label, previous, stopped), daemon=True)
            reader.start()
    except Exception as exc:
        logger.warning("%s watch unavailable (%s)", label, type(exc).__name__)
    try:
        yield
    finally:
        stopped.set()
        try:
            if process is not None:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait(timeout=5)
                if reader is not None:
                    reader.join(timeout=5)
                    if reader.is_alive():
                        raise RuntimeError("watch reader did not stop")
                if process.stdout is not None:
                    process.stdout.close()
        except Exception as exc:
            logger.warning("%s watch cleanup failed (%s)", label, type(exc).__name__)
