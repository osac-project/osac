"""Hermetic coverage of the reclaim observer's timing, scoping, and public output."""

from __future__ import annotations

import base64
import json
import shutil
import subprocess
import sys
import time
from collections.abc import Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Event, Thread
from unittest.mock import Mock
from urllib.parse import parse_qs, urlsplit

import pytest

from tests.e2e.caas import reclaim_diagnostics as diagnostic
from tests.e2e.core.k8s_client import K8sClient

_STAMP = "2026-01-02T03:04:05.123456789Z"
_SYNTHETIC = "synthetic-value-that-must-not-be-serialized"


def _pod() -> dict:
    node = "fixture-node.example"
    daemonset = "fixture-node-example-reclaim"
    return {
        "metadata": {
            "namespace": "assisted-installer",
            "uid": _SYNTHETIC,
            "name": daemonset + "-abcde",
            "labels": {"name": daemonset},
            "annotations": {"custom": _SYNTHETIC},
            "resourceVersion": "102",
            "ownerReferences": [
                {
                    "controller": True,
                    "apiVersion": "apps/v1",
                    "kind": "DaemonSet",
                    "name": daemonset,
                    "uid": "fixture-daemonset-uid",
                }
            ],
        },
        "spec": {
            "nodeName": node,
            "serviceAccountName": "node-reclaim",
            "containers": [{"name": daemonset, "command": ["next_step_runner"], "args": [_SYNTHETIC]}],
        },
        "status": {
            "phase": "Failed",
            "message": _SYNTHETIC,
            "containerStatuses": [
                {
                    "name": daemonset,
                    "restartCount": 1,
                    "state": {
                        "terminated": {"reason": "Error", "exitCode": 1, "finishedAt": _STAMP, "message": _SYNTHETIC}
                    },
                    "lastState": {"terminated": {"reason": "OOMKilled", "exitCode": 137, "finishedAt": _STAMP}},
                }
            ],
        },
    }


def _records(path: Path) -> list[dict]:
    return [json.loads(line) for line in path.read_text().splitlines()]


def _observation(path: Path) -> diagnostic._Observation:
    return diagnostic._Observation(K8sClient(namespace="fixture-hub"), "fixture-order", path)


def test_watch_captures_a_completed_pod_after_initial_list_and_without_any_agent(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # A Pod created and deleted during the first wait won't appear in a later list.
    delete_issued = Event()
    logs_captured = Event()
    source_paths: list[str] = []
    requests: list[tuple[str, ...]] = []
    namespace = "fixture-hosted"
    hosted_name = "fixture-hosted-name"
    hcp_namespace = f"{namespace}-{hosted_name}"

    def management(self: diagnostic._Observation, *argv: str) -> str:
        match argv[1]:
            case "clusterorders.osac.openshift.io":
                assert argv[2:5] == ("fixture-order", "-n", "fixture-hub")
                return json.dumps(
                    {"status": {"clusterReference": {"namespace": namespace, "hostedClusterName": hosted_name}}}
                )
            case "hostedcontrolplane":
                assert argv[2:5] == (hosted_name, "-n", hcp_namespace)
                return '{"status":{"kubeConfig":{"name":"fixture-config","key":"expected-key"}}}'
            case "secret":
                assert argv[2:5] == ("fixture-config", "-n", hcp_namespace)
                return json.dumps({"data": {"expected-key": base64.b64encode(_SYNTHETIC.encode()).decode()}})
            case _:
                return '{"items": []}'

    def guest(self: diagnostic._Observation, kubeconfig: bytes, *argv: str) -> bytes:
        assert kubeconfig == _SYNTHETIC.encode()
        if argv[0] == "get":
            assert argv == ("get", "--raw", "/api/v1/namespaces/assisted-installer/pods?labelSelector=name")
            return b'{"metadata":{"resourceVersion":"101"},"items":[]}'
        requests.append(argv)
        assert _records(self.path)[1]["current"]["state"] == "terminated"
        if "--previous" in argv:
            raise subprocess.CalledProcessError(1, ["kubectl"], stderr=_SYNTHETIC)
        return (
            f'{_STAMP} level=info msg="Successfully downloaded boot artifacts" host={_SYNTHETIC}\n'
            f"{_STAMP} {_SYNTHETIC}\n"
        ).encode()

    def watch(credential: bytes, path: str, stop: Event, deadline: float) -> Iterator[dict]:
        assert credential == _SYNTHETIC.encode()
        source_paths.append(path)
        assert delete_issued.wait(2)
        # The first matching event may already be terminal.
        yield {"type": "MODIFIED", "object": _pod()}
        assert logs_captured.wait(2)
        yield {"type": "DELETED", "object": _pod()}
        stop.wait(2)

    original_record = diagnostic._Observation.record

    def record(self: diagnostic._Observation, event: str, **fields: object) -> bool:
        written = original_record(self, event, **fields)
        if event == "pod-log-unavailable":
            logs_captured.set()
        return written

    monkeypatch.setattr(diagnostic._Observation, "management", management)
    monkeypatch.setattr(diagnostic._Observation, "guest", guest)
    monkeypatch.setattr(diagnostic._Observation, "record", record)
    monkeypatch.setattr(diagnostic, "_watch", watch)
    monkeypatch.setattr(diagnostic, "output_dir", lambda _: tmp_path)
    monkeypatch.setenv("PYTEST_XDIST_WORKER", "gw-test")

    with diagnostic.observe_reclaim(K8sClient(namespace="fixture-hub"), "fixture-order", Mock()):
        (path,) = (tmp_path / "snapshots" / "gw-test").glob("*/observations.jsonl")
        assert _records(path)[0]["event"] == "pod-watch-armed"
        delete_issued.set()
        assert logs_captured.wait(2)

    (watch_path,) = source_paths
    assert urlsplit(watch_path).path == "/api/v1/namespaces/assisted-installer/pods"
    assert parse_qs(urlsplit(watch_path).query)["resourceVersion"] == ["101"]
    assert parse_qs(urlsplit(watch_path).query)["watch"] == ["true"]
    assert all("--timestamps" in argv and "--limit-bytes=32768" in argv for argv in requests)
    assert any("--previous" in argv for argv in requests)
    lines = _records(path)
    status = lines[1]
    assert status["current"] == {"state": "terminated", "reason": "Error", "exitCode": 1, "finishedAt": _STAMP}
    assert status["last"]["exitCode"] == 137
    current_log = next(line for line in lines if line["event"] == "pod-log")
    assert current_log["firstTimestamp"] == _STAMP
    assert current_log["timestampedLines"] == 2
    assert set(current_log) == {
        "event",
        "observedAt",
        "pod",
        "source",
        "since",
        "timestampedLines",
        "firstTimestamp",
        "lastTimestamp",
    }
    assert not any(line["event"] == "agent" for line in lines)
    assert _SYNTHETIC not in path.read_text()
    assert "fixture-node" not in path.read_text()
    assert "fixture-daemonset" not in path.read_text()


def test_guest_api_loss_keeps_status_and_does_not_replace_the_test_error(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    terminal_written = Event()
    unavailable_written = Event()
    original_record = diagnostic._Observation.record

    def watch(*_: object) -> Iterator[dict]:
        yield {"type": "DELETED", "object": _pod()}
        raise OSError(_SYNTHETIC)

    def guest(self: diagnostic._Observation, _: bytes, *argv: str) -> bytes:
        if argv[0] == "get":
            return b'{"metadata":{"resourceVersion":"101"},"items":[]}'
        raise subprocess.TimeoutExpired(["kubectl"], 2, stderr=_SYNTHETIC)

    def record(self: diagnostic._Observation, event: str, **fields: object) -> bool:
        written = original_record(self, event, **fields)
        if event == "pod":
            terminal_written.set()
        if event == "pod-watch-unavailable":
            unavailable_written.set()
        return written

    monkeypatch.setattr(diagnostic, "output_dir", lambda _: tmp_path)
    monkeypatch.setattr(diagnostic, "caas_guest_kubeconfig", lambda *_: b"synthetic")
    monkeypatch.setattr(diagnostic, "_watch", watch)
    monkeypatch.setattr(diagnostic._Observation, "guest", guest)
    monkeypatch.setattr(diagnostic._Observation, "record", record)
    monkeypatch.setattr(diagnostic._Observation, "agents", lambda _: None)
    monkeypatch.setattr(
        diagnostic._Observation,
        "management",
        lambda *_: '{"status":{"clusterReference":{"namespace":"fixture-hub","hostedClusterName":"fixture-hcp"}}}',
    )

    with (
        pytest.raises(AssertionError, match="original test failure"),
        diagnostic.observe_reclaim(K8sClient(namespace="fixture-hub"), "fixture-order", Mock()),
    ):
        assert terminal_written.wait(2)
        assert unavailable_written.wait(2)
        raise AssertionError("original test failure")

    (path,) = tmp_path.glob("snapshots/*/*/observations.jsonl")
    assert any(line["event"] == "pod-watch-unavailable" for line in _records(path))
    assert any(line.get("deleted") and line["current"]["exitCode"] == 1 for line in _records(path))
    assert _SYNTHETIC not in path.read_text()


def test_first_reclaiming_agent_sample_and_later_transition_are_scoped(tmp_path: Path) -> None:
    path = tmp_path / "observations.jsonl"
    observation = _observation(path)

    def agent(uid: str, state: str, *, infraenv: str = "fixture-order-infraenv", ns: str = "fixture-hub") -> dict:
        return {
            "metadata": {"uid": uid, "namespace": ns, "labels": {"infraenvs.agent-install.openshift.io": infraenv}},
            "status": {"debugInfo": {"state": state, "stateInfo": _SYNTHETIC}},
        }

    initial = agent("fixture-agent-one", "reclaiming")
    responses = [
        [
            initial,
            agent("fixture-agent-two", "unbinding"),
            agent("other", "reclaiming", infraenv="other"),
            agent("other-ns", "reclaiming", ns="other"),
        ],
        [initial, agent("fixture-agent-two", "reclaiming")],
    ]
    observation.management = Mock(side_effect=[json.dumps({"items": items}) for items in responses])

    def wait(_: float) -> None:
        if observation.management.call_count == len(responses):
            observation.stop.set()

    observation.stop.wait = Mock(side_effect=wait)
    observation.agents()

    assert observation.management.call_args.args[2:6] == (
        "-n",
        "fixture-hub",
        "-l",
        "infraenvs.agent-install.openshift.io=fixture-order-infraenv",
    )
    assert [(line["agent"], line["state"]) for line in _records(path)] == [(1, "reclaiming"), (2, "reclaiming")]
    assert "fixture-agent" not in path.read_text()
    assert _SYNTHETIC not in path.read_text()


@pytest.mark.parametrize("mismatch", ["controller", "kind", "apiVersion", "name", "namespace", "serviceAccountName"])
def test_unrelated_pods_never_write_or_request_logs(tmp_path: Path, mismatch: str) -> None:
    path = tmp_path / "observations.jsonl"
    observation = _observation(path)
    pod = _pod()
    if mismatch == "namespace":
        pod["metadata"][mismatch] = "unrelated"
    elif mismatch == "serviceAccountName":
        pod["spec"][mismatch] = "unrelated"
    else:
        pod["metadata"]["ownerReferences"][0][mismatch] = "unrelated"
    observation.pod(pod)
    assert not path.exists()
    assert observation.logs.empty()


def test_credential_permission_error_is_best_effort(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    path = tmp_path / "observations.jsonl"
    observation = _observation(path)
    observation.management = Mock(side_effect=subprocess.CalledProcessError(1, ["kubectl"], stderr=_SYNTHETIC))
    monkeypatch.setattr(diagnostic, "_watch", Mock(side_effect=AssertionError("watch must not start")))

    observation.worker(observation.watch_pods, "guest watch")

    assert observation.armed.is_set()
    assert [line["event"] for line in _records(path)] == ["guest-access-unavailable"]
    assert _SYNTHETIC not in path.read_text()


def test_stream_reads_events_and_reaps_kubectl_even_if_it_stays_open(monkeypatch: pytest.MonkeyPatch) -> None:
    # A real pipe exercises streaming, stdin credential handling and early stop.
    popen = subprocess.Popen
    started = []

    def process(argv: list[str], **kwargs: object) -> subprocess.Popen:
        assert argv[:2] == ["kubectl", "--kubeconfig=/dev/stdin"]
        assert kwargs["stderr"] == subprocess.PIPE
        command = (
            "import sys, time; assert sys.stdin.buffer.read() == b'fixture'; "
            'print(\'{"type":"ADDED","object":{}}\'); time.sleep(60)'
        )
        proc = popen([sys.executable, "-u", "-c", command], **kwargs)
        started.append(proc)
        return proc

    monkeypatch.setattr(diagnostic.subprocess, "Popen", process)
    stop = Event()
    stream = diagnostic._watch(b"fixture", "/fixture", stop, time.monotonic() + 3)
    try:
        assert next(stream) == {"type": "ADDED", "object": {}}
        stop.set()
        assert next(stream, None) is None
    finally:
        stream.close()
    assert started[0].poll() is not None


@pytest.mark.skipif(shutil.which("kubectl") is None, reason="wire check needs a local kubectl binary")
def test_loopback_watch_replays_fast_pod_reconnects_and_relists_only_after_expiry(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    path = tmp_path / "observations.jsonl"
    observation = _observation(path)
    requests: list[str | None] = []
    pod = _pod()

    class API(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            url = urlsplit(self.path)
            args = parse_qs(url.query)
            assert url.path == "/api/v1/namespaces/assisted-installer/pods"
            assert args["labelSelector"] == ["name"]
            version = args.get("resourceVersion", [None])[0]
            requests.append(version)
            status = 200
            match len(requests):
                case 1 | 6 | 8:
                    body = [
                        {
                            "kind": "PodList",
                            "apiVersion": "v1",
                            "metadata": {"resourceVersion": {1: "100", 6: "200", 8: "300"}[len(requests)]},
                            "items": [],
                        }
                    ]
                case 2 | 3:
                    status, reason = (403, "Forbidden") if len(requests) == 2 else (404, "NotFound")
                    body = [{"kind": "Status", "apiVersion": "v1", "code": status, "reason": reason}]
                case 4:
                    assert args["watch"] == ["true"]
                    assert args["allowWatchBookmarks"] == ["true"]
                    assert args["timeoutSeconds"] == [str(diagnostic._WATCH_SECONDS)]
                    body = [
                        {"type": "MODIFIED", "object": pod},
                        {"type": "DELETED", "object": pod},
                        {"type": "BOOKMARK", "object": {"metadata": {"resourceVersion": "103"}}},
                    ]
                case 5:
                    status = 410
                    body = [
                        {
                            "kind": "Status",
                            "apiVersion": "v1",
                            "status": "Failure",
                            "code": 410,
                            "reason": "Expired",
                            "message": _SYNTHETIC,
                        }
                    ]
                case 7:
                    body = [{"type": "ERROR", "object": {"code": 410, "message": _SYNTHETIC}}]
                case _:
                    body = [{"type": "DELETED", "object": pod}]
            payload = b"".join(json.dumps(event).encode() + b"\n" for event in body)
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

        def log_message(self, *_: object) -> None:
            pass

    with ThreadingHTTPServer(("127.0.0.1", 0), API) as server:
        kubeconfig = f"""apiVersion: v1
kind: Config
clusters:
- name: fixture
  cluster:
    server: http://127.0.0.1:{server.server_port}
contexts:
- name: fixture
  context:
    cluster: fixture
current-context: fixture
""".encode()
        monkeypatch.setattr(diagnostic, "caas_guest_kubeconfig", lambda *_: kubeconfig)
        observation.management = Mock(
            return_value='{"status":{"clusterReference":{"namespace":"fixture","hostedClusterName":"fixture"}}}'
        )
        # Reconnect immediately in this fixture and end after the second relist's watch.
        monitor = observation.pod

        def record_pod(event: dict, *, deleted: bool = False) -> None:
            if len(requests) >= 9:
                observation.stop.set()
                event["status"]["phase"] = "Succeeded"
            monitor(event, deleted=deleted)

        observation.pod = record_pod
        monkeypatch.setattr(observation.stop, "wait", lambda _: False)
        thread = Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True)
        thread.start()
        observation.deadline = time.monotonic() + 8
        try:
            observation.watch_pods()
        finally:
            server.shutdown()
            thread.join()

    assert requests == [None, "100", "100", "100", "103", None, "200", None, "300"]
    records = _records(path)
    assert [line["phase"] for line in records if line["event"] == "pod"] == ["Failed", "Failed", "Succeeded"]
    assert sum(line["event"] == "pod-watch-version-expired" for line in records) == 2
    assert records[-1]["deleted"] is True
    assert _SYNTHETIC not in path.read_text()


def test_expired_observation_starts_no_command_and_caps_output(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    observation = _observation(tmp_path / "observations.jsonl")
    run = Mock()
    monkeypatch.setattr(subprocess, "run", run)
    observation.deadline = time.monotonic() - 1
    with pytest.raises(TimeoutError):
        observation.guest(b"fixture", "get", "--raw", "/fixture")
    run.assert_not_called()

    monkeypatch.setattr(diagnostic, "_MAX_RECORDS", 2)
    for _ in range(4):
        observation.record("test")
    observation.closed.set()
    assert not observation.record("test")
    assert [line["event"] for line in _records(observation.path)] == ["test", "test", "record-limit-reached"]
