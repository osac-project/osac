"""Best-effort observation of the CaaS software reclaim window."""

from __future__ import annotations

import json
import logging
import os
import re
import selectors
import subprocess
import time
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from datetime import UTC, datetime
from pathlib import Path
from queue import Empty, Full, Queue
from tempfile import mkdtemp
from threading import Event, Lock, Thread
from typing import Any
from urllib.parse import urlencode

import pytest

from tests.e2e.core.failure_report import output_dir
from tests.e2e.core.failure_snapshot import caas_guest_kubeconfig
from tests.e2e.core.k8s_client import K8sClient
from tests.e2e.core.runner import run
from tests.e2e.core.sanitize import sanitize_obj

logger = logging.getLogger(__name__)
_NAMESPACE = "assisted-installer"
_PODS = f"/api/v1/namespaces/{_NAMESPACE}/pods"
_INFRAENV_LABEL = "infraenvs.agent-install.openshift.io"
_COMMAND_TIMEOUT = 2
_WATCH_SECONDS = 10
_ARM_SECONDS = 6
# The existing hub and gRPC deletion waits can together run for about 24 minutes.
_BUDGET_SECONDS = 25 * 60
_MAX_PODS = 32
_MAX_RECORDS = 512
_MAX_WATCH_LINE = 2 * 1024 * 1024
_DNS_NAME = re.compile(r"[a-z0-9][a-z0-9.-]{0,252}")
_TIMESTAMP = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z")
_PHASES = ("Pending", "Running", "Succeeded", "Failed", "Unknown")
_REASONS = (
    "Completed",
    "Error",
    "OOMKilled",
    "ContainerCannotRun",
    "StartError",
    "CrashLoopBackOff",
    "ContainerCreating",
    "ImagePullBackOff",
    "ErrImagePull",
    "CreateContainerConfigError",
    "PodInitializing",
)


def _timestamp(value: object) -> str | None:
    return value if isinstance(value, str) and _TIMESTAMP.fullmatch(value) else None


def _container_state(value: dict[str, Any]) -> dict[str, Any]:
    for kind in ("terminated", "running", "waiting"):
        if not isinstance(state := value.get(kind), dict):
            continue
        projected: dict[str, Any] = {"state": kind}
        if state.get("reason") in _REASONS:
            projected["reason"] = state["reason"]
        for key in ("exitCode", "signal"):
            if type(number := state.get(key)) is int and -(2**31) <= number < 2**31:
                projected[key] = number
        for key in ("startedAt", "finishedAt"):
            if stamp := _timestamp(state.get(key)):
                projected[key] = stamp
        return projected
    return {}


def _pod_target(pod: dict[str, Any]) -> tuple[str, str, str] | None:
    # Assisted Service agent_reclaimer.go names the DaemonSet and container
    # <node with dots replaced by dashes>-reclaim and sets the Pod's name label.
    metadata = pod.get("metadata") or {}
    spec = pod.get("spec") or {}
    label = (metadata.get("labels") or {}).get("name")
    name, uid = metadata.get("name"), metadata.get("uid")
    if (
        metadata.get("namespace") != _NAMESPACE
        or spec.get("serviceAccountName") != "node-reclaim"
        or not isinstance(label, str)
        or not label.endswith("-reclaim")
        or not _DNS_NAME.fullmatch(label)
        or not isinstance(name, str)
        or not _DNS_NAME.fullmatch(name)
        or not isinstance(uid, str)
        or not uid
    ):
        return None
    node = spec.get("nodeName")
    if node and label != f"{node.replace('.', '-')}-reclaim":
        return None
    if not any(
        ref.get("controller") is True
        and ref.get("apiVersion") == "apps/v1"
        and ref.get("kind") == "DaemonSet"
        and ref.get("name") == label
        and ref.get("uid")
        for ref in metadata.get("ownerReferences") or []
    ):
        return None
    if not any(
        c.get("name") == label and c.get("command") == ["next_step_runner"] for c in spec.get("containers") or []
    ):
        return None
    return uid, name, label


def _log_summary(raw: bytes, since: str) -> dict[str, Any]:
    """Keep only timestamps and their count from the bounded log response."""
    stamps = [
        stamp for line in raw.decode(errors="replace").splitlines() if (stamp := _timestamp(line.partition(" ")[0]))
    ]
    return {
        "since": since,
        "timestampedLines": len(stamps),
        "firstTimestamp": stamps[0] if stamps else None,
        "lastTimestamp": stamps[-1] if stamps else None,
    }


class _WatchExpired(Exception):
    """The API requires a new list before the next watch."""


def _watch(kubeconfig: bytes, path: str, stop: Event, deadline: float) -> Iterator[dict[str, Any]]:
    """Stream newline-delimited Kubernetes watch events without staging credentials or objects."""
    argv = ["kubectl", "--kubeconfig=/dev/stdin", f"--request-timeout={_WATCH_SECONDS + 1}s", "get", "--raw", path]
    with (
        subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc,
        selectors.DefaultSelector() as selector,
    ):
        assert proc.stdin is not None and proc.stdout is not None and proc.stderr is not None
        os.set_blocking(proc.stdin.fileno(), False)
        selector.register(proc.stdin, selectors.EVENT_WRITE)
        selector.register(proc.stdout, selectors.EVENT_READ)
        selector.register(proc.stderr, selectors.EVENT_READ)
        pending = memoryview(kubeconfig)
        buffer = bytearray()
        error = bytearray()
        try:
            while not stop.is_set():
                if (remaining := deadline - time.monotonic()) <= 0:
                    raise TimeoutError("guest watch exceeded its request bound")
                if not selector.get_map():
                    returncode = proc.poll()
                    if returncode is None:
                        stop.wait(min(0.1, remaining))
                        continue
                    if returncode:
                        if re.search(rb"^Error from server \((?:Expired|Gone)\):", error, re.MULTILINE):
                            raise _WatchExpired
                        raise RuntimeError("guest watch unavailable")
                    return
                for key, _ in selector.select(min(0.1, remaining)):
                    if key.fileobj is proc.stdin:
                        pending = pending[os.write(key.fd, pending) :]
                        if not pending:
                            selector.unregister(proc.stdin)
                            proc.stdin.close()
                        continue
                    chunk = os.read(key.fd, 65536)
                    if not chunk:
                        selector.unregister(key.fileobj)
                        continue
                    if key.fileobj is proc.stderr:
                        # kubectl reports a pre-stream HTTP 410 on stderr. Keep
                        # just enough for classification and never publish it.
                        error.extend(chunk[: max(0, 4096 - len(error))])
                        continue
                    buffer.extend(chunk)
                    while (end := buffer.find(b"\n")) >= 0:
                        if end > _MAX_WATCH_LINE:
                            raise ValueError("guest watch event too large")
                        line = bytes(buffer[:end])
                        del buffer[: end + 1]
                        if line.strip():
                            yield json.loads(line)
                    if len(buffer) > _MAX_WATCH_LINE:
                        raise ValueError("guest watch event too large")
        finally:
            if proc.poll() is None:
                proc.kill()


class _Observation:
    def __init__(self, k8s: K8sClient, order: str, path: Path) -> None:
        self.k8s = k8s
        self.order = order
        self.path = path
        self.stop = Event()
        self.closed = Event()
        self.armed = Event()
        self.deadline = time.monotonic() + _BUDGET_SECONDS
        self.started = datetime.now(UTC).isoformat(timespec="seconds").replace("+00:00", "Z")
        self.lock = Lock()
        self.records = 0
        self.kubeconfig = b""
        self.pods: dict[str, tuple[int, dict[str, Any]]] = {}
        self.logs: Queue[tuple[int, str, str, str]] = Queue(maxsize=_MAX_PODS * 2)

    def active(self) -> bool:
        return not self.stop.is_set() and time.monotonic() < self.deadline

    def timeout(self) -> float:
        if not self.active():
            raise TimeoutError
        return min(_COMMAND_TIMEOUT, self.deadline - time.monotonic())

    def record(self, event: str, **fields: object) -> bool:
        with self.lock:
            if self.closed.is_set() or self.records > _MAX_RECORDS:
                return False
            at_limit = self.records == _MAX_RECORDS
            if at_limit:
                event, fields = "record-limit-reached", {}
            stamp = datetime.now(UTC).isoformat(timespec="milliseconds")
            with self.path.open("a", encoding="utf-8") as output:
                output.write(json.dumps(sanitize_obj({"event": event, "observedAt": stamp, **fields})) + "\n")
            self.records += 1
            return not at_limit

    def management(self, *args: str) -> str:
        return run(*self.k8s.base_args(), f"--request-timeout={_COMMAND_TIMEOUT}s", *args, timeout=self.timeout())

    def guest(self, kubeconfig: bytes, *args: str) -> bytes:
        result = subprocess.run(
            ["kubectl", "--kubeconfig=/dev/stdin", f"--request-timeout={_COMMAND_TIMEOUT}s", *args],
            input=kubeconfig,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=self.timeout(),
            check=True,
        )
        return result.stdout

    def agents(self) -> None:
        namespace = self.k8s.namespace
        infraenv = f"{self.order}-infraenv"
        seen = set()
        unavailable = False
        while self.active():
            try:
                response = json.loads(
                    self.management(
                        "get",
                        "agents.agent-install.openshift.io",
                        "-n",
                        namespace,
                        "-l",
                        f"{_INFRAENV_LABEL}={infraenv}",
                        "-o",
                        "json",
                    )
                )
                for agent in response["items"]:
                    meta = agent.get("metadata") or {}
                    state = ((agent.get("status") or {}).get("debugInfo") or {}).get("state")
                    if (
                        state == "reclaiming"
                        and meta.get("namespace") == namespace
                        and (meta.get("labels") or {}).get(_INFRAENV_LABEL) == infraenv
                        and isinstance(uid := meta.get("uid"), str)
                        and uid
                        and uid not in seen
                    ):
                        seen.add(uid)
                        self.record("agent", agent=len(seen), state="reclaiming")
                unavailable = False
            except Exception:
                if not unavailable:
                    self.record("agent-api-unavailable")
                unavailable = True
            self.stop.wait(1)

    def pod(self, pod: dict[str, Any], *, deleted: bool = False) -> None:
        if not (target := _pod_target(pod)):
            return
        uid, name, container = target
        if uid not in self.pods and len(self.pods) >= _MAX_PODS:
            return
        status = pod.get("status") or {}
        container_status = next((s for s in status.get("containerStatuses") or [] if s.get("name") == container), {})
        restart_count = container_status.get("restartCount")
        phase = status.get("phase")
        projected = {
            "phase": phase if phase in _PHASES else None,
            "deleted": deleted,
            "current": _container_state(container_status.get("state") or {}),
            "last": _container_state(container_status.get("lastState") or {}),
            "restartCount": restart_count if type(restart_count) is int and 0 <= restart_count < 2**31 else 0,
        }
        number, previous = self.pods.get(uid, (len(self.pods) + 1, {}))
        if projected == previous or not self.record("pod", pod=number, **projected):
            return
        self.pods[uid] = number, projected

        # Record each status before giving a separate worker the optional log requests.
        if not self.active():
            return
        current = projected["current"]
        sources = []
        if (current != previous.get("current") or projected["phase"] != previous.get("phase") or deleted) and (
            current.get("state") in ("running", "terminated") or projected["phase"] in ("Succeeded", "Failed")
        ):
            sources.append("current")
        if projected["restartCount"] and (projected["restartCount"] != previous.get("restartCount") or deleted):
            sources.append("previous")
        for source in sources:
            try:
                self.logs.put_nowait((number, name, container, source))
            except Full:
                self.record("pod-log-skipped", pod=number, source=source)

    def capture_logs(self) -> None:
        while self.active():
            try:
                number, name, container, source = self.logs.get(timeout=0.1)
            except Empty:
                continue
            try:
                raw = self.guest(
                    self.kubeconfig,
                    "logs",
                    name,
                    "-n",
                    _NAMESPACE,
                    "-c",
                    container,
                    "--timestamps",
                    f"--since-time={self.started}",
                    "--tail=100",
                    "--limit-bytes=32768",
                    *(("--previous",) if source == "previous" else ()),
                )
            except Exception:
                self.record("pod-log-unavailable", pod=number, source=source)
            else:
                self.record("pod-log", pod=number, source=source, **_log_summary(raw, self.started))

    def watch_pods(self) -> None:
        try:
            order = json.loads(
                self.management(
                    "get", "clusterorders.osac.openshift.io", self.order, "-n", self.k8s.namespace, "-o", "json"
                )
            )
            ref = order["status"]["clusterReference"]
            kubeconfig = caas_guest_kubeconfig(self.management, ref["namespace"], ref["hostedClusterName"])
            if not self.active():
                return
            self.kubeconfig = kubeconfig
        except Exception:
            self.record("guest-access-unavailable")
            return

        version = None
        failed = False
        while self.active():
            try:
                if version is None:
                    initial = json.loads(self.guest(kubeconfig, "get", "--raw", f"{_PODS}?labelSelector=name"))
                    listed_version = initial["metadata"]["resourceVersion"]
                    if not isinstance(listed_version, str) or not listed_version:
                        raise ValueError("missing pod list resourceVersion")
                    version = listed_version
                    # A watch from this version covers any Pod created after the list, even if the
                    # delete request wins the race against opening the watch connection.
                    self.record("pod-watch-armed")
                    self.armed.set()
                    for pod in initial["items"]:
                        self.pod(pod)
                query = urlencode(
                    {
                        "labelSelector": "name",
                        "watch": "true",
                        "resourceVersion": version,
                        "allowWatchBookmarks": "true",
                        "timeoutSeconds": _WATCH_SECONDS,
                    }
                )
                watch_deadline = min(self.deadline, time.monotonic() + _WATCH_SECONDS + 2)
                with_watch = _watch(kubeconfig, f"{_PODS}?{query}", self.stop, watch_deadline)
                try:
                    for event in with_watch:
                        kind, obj = event["type"], event["object"]
                        if kind == "ERROR":
                            if obj.get("code") == 410:
                                raise _WatchExpired
                            raise RuntimeError("guest watch interrupted")
                        if kind in ("ADDED", "MODIFIED", "DELETED"):
                            self.pod(obj, deleted=kind == "DELETED")
                        version = (obj.get("metadata") or {}).get("resourceVersion") or version
                        failed = False
                finally:
                    with_watch.close()
            except _WatchExpired:
                self.record("pod-watch-version-expired")
                version = None
                self.stop.wait(1)
            except Exception:
                if not failed:
                    self.record("pod-watch-unavailable")
                failed = True
                self.stop.wait(1)

    def worker(self, target: Callable[[], None], unavailable: str) -> None:
        try:
            target()
        except Exception:
            # Never pass a subprocess exception or raw API output to a log handler.
            logger.warning("CaaS reclaim diagnostics %s", unavailable)
        finally:
            if unavailable == "guest watch":
                self.armed.set()


@contextmanager
def observe_reclaim(k8s: K8sClient, order: str, config: pytest.Config) -> Iterator[None]:
    """Arm before deletion and stop independently of the test's result."""
    observation = None
    threads = []
    try:
        worker = os.environ.get("PYTEST_XDIST_WORKER") or "main"
        root = output_dir(config) / "snapshots" / worker
        root.mkdir(parents=True, exist_ok=True)
        path = Path(mkdtemp(prefix="caas-reclaim-", dir=root)) / "observations.jsonl"
        observation = _Observation(k8s, order, path)
        for target, label in (
            (observation.agents, "Agent observation"),
            (observation.capture_logs, "log capture"),
            (observation.watch_pods, "guest watch"),
        ):
            thread = Thread(target=observation.worker, args=(target, label), daemon=True)
            thread.start()
            threads.append(thread)
        if not observation.armed.wait(_ARM_SECONDS):
            observation.record("pod-watch-arm-timeout")
    except Exception:
        logger.warning("CaaS reclaim diagnostics setup unavailable")
    try:
        yield
    finally:
        if observation is not None:
            observation.stop.set()
            # Let already-read watch events finish writing while cancelling
            # new requests. The diagnostic drain has a separate short bound.
            end = time.monotonic() + 0.2
            try:
                for thread in threads:
                    thread.join(max(0, end - time.monotonic()))
            except Exception:
                logger.warning("CaaS reclaim diagnostics shutdown unavailable")
            finally:
                observation.closed.set()
                observation.kubeconfig = b""
