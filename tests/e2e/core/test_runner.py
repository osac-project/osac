from __future__ import annotations

import logging
import subprocess

import pytest

from tests.e2e.core import runner

_HOST = "api.cluster.example.com"
_LOOKUP = f"lookup {_HOST} on 127.0.0.1:53: read udp 127.0.0.1:44293->127.0.0.1:53: read: connection refused"
_REFUSED = f"dial tcp: {_LOOKUP}"
_KUBECTL_LOOKUP = (
    f'E1227 16:32:18.435511    3715 memcache.go:265] "Unhandled Error" err="couldn\'t get current server API group '
    f'list: Get \\"https://{_HOST}:6443/api?timeout=32s\\": {_REFUSED}"\n'
)
_KUBECTL_SUMMARY = f"The connection to the server {_HOST}:6443 was refused - did you specify the right host or port?\n"
_DESCRIPTOR_UNAVAILABLE = (
    'Error invoking method "osac.private.v1.Volumes/Create": rpc error: code = Unavailable desc = failed to query '
    'for service descriptor "osac.private.v1.Volumes": no healthy upstream\n'
)


class _Command:
    """Stands in for subprocess.run: fails with each given failure in turn, then succeeds."""

    def __init__(self, *failures: tuple[int, str, str]) -> None:
        self._failures = list(failures)
        self.calls: list[tuple[str, ...]] = []

    def __call__(self, args: tuple[str, ...], **_kwargs: object) -> subprocess.CompletedProcess[str]:
        self.calls.append(args)
        if self._failures:
            returncode, stdout, stderr = self._failures.pop(0)
            raise subprocess.CalledProcessError(returncode, args, stdout, stderr)
        return subprocess.CompletedProcess(args, 0, "done\n", "")


@pytest.fixture
def sleeps(monkeypatch: pytest.MonkeyPatch) -> list[float]:
    slept: list[float] = []
    monkeypatch.setattr(runner.time, "sleep", slept.append)
    return slept


_LOOKUP_FAILURES = [
    pytest.param(("curl", "-sk", "https://h"), (6, "", ""), id="curl"),
    pytest.param(("curl", "-w", "\n%{http_code}", "https://h"), (6, "\n000", ""), id="curl-http-code"),
    pytest.param(("kubectl", "get", "pods"), (1, "", _KUBECTL_LOOKUP * 5 + _KUBECTL_SUMMARY), id="kubectl"),
    pytest.param(("oc", "get", "pods"), (1, "", f"Unable to connect to the server: {_REFUSED}\n"), id="oc"),
    pytest.param(
        ("grpcurl", "h:443", "osac.private.v1.Volumes/Create"),
        (1, "", f'Failed to dial target host "h:443": {_REFUSED}\n'),
        id="grpcurl",
    ),
    pytest.param(
        ("/usr/local/bin/osac", "get", "computeinstances"),
        (1, "", f"Error: rpc error: code = Unavailable desc = dns: A record lookup error: {_LOOKUP}\n"),
        id="osac",
    ),
]


@pytest.mark.parametrize(("args", "failure"), _LOOKUP_FAILURES)
def test_run_retries_a_failed_host_lookup(
    args: tuple[str, ...],
    failure: tuple[int, str, str],
    sleeps: list[float],
    monkeypatch: pytest.MonkeyPatch,
    caplog: pytest.LogCaptureFixture,
) -> None:
    command = _Command(failure, failure)
    monkeypatch.setattr(runner.subprocess, "run", command)

    with caplog.at_level(logging.WARNING, logger=runner.__name__):
        assert runner.run(*args) == "done"

    assert command.calls == [args] * 3
    assert len(sleeps) == 2
    assert caplog.messages == [
        f"Host lookup failed (attempt {attempt}/5), retrying..." for attempt in (1, 2)
    ]


@pytest.mark.parametrize(("args", "failure"), _LOOKUP_FAILURES)
def test_run_raises_the_original_error_when_the_lookup_keeps_failing(
    args: tuple[str, ...], failure: tuple[int, str, str], sleeps: list[float], monkeypatch: pytest.MonkeyPatch
) -> None:
    command = _Command(*[failure] * 10)
    monkeypatch.setattr(runner.subprocess, "run", command)

    with pytest.raises(runner.CommandFailed) as error:
        runner.run(*args)

    assert (error.value.returncode, error.value.stdout, error.value.stderr) == failure
    assert len(command.calls) == 5
    assert sum(sleeps) <= 5


@pytest.mark.parametrize(
    ("args", "failure"),
    [
        pytest.param(("curl", "https://h"), (7, "", ""), id="curl-connection-refused"),
        pytest.param(("curl", "https://h"), (52, "", ""), id="curl-empty-reply"),
        pytest.param(("curl", "-L", "-w", "%{http_code}", "https://h"), (6, "302", ""), id="curl-after-redirect"),
        pytest.param(("kubectl", "get", "pods"), (1, "", _KUBECTL_SUMMARY), id="kubectl-connection-refused"),
        pytest.param(("kubectl", "delete", "pod", "p"), (1, 'pod "p" deleted\n', _KUBECTL_LOOKUP), id="kubectl-output"),
        pytest.param(
            ("kubectl", "exec", "p", "--", "client"),
            (1, "", f"{_REFUSED}\ncommand terminated with exit code 1\n"),
            id="lookup-inside-a-pod",
        ),
        pytest.param(
            ("oc", "get", "pods"),
            (1, "", f"Unable to connect to the server: {_REFUSED}; permission denied\n"),
            id="another-error-after-the-lookup",
        ),
        pytest.param(
            ("grpcurl", "h:443", "osac.private.v1.Volumes/Create"),
            (78, "", "ERROR:\n  Code: Unavailable\n  Message: connection reset by peer\n"),
            id="grpcurl-connection-lost",
        ),
        pytest.param(
            ("grpcurl", "h:443", "osac.private.v1.Volumes/Create"),
            (1, "", 'Failed to dial target host "h:443": dial tcp 192.0.2.1:443: connect: connection refused\n'),
            id="grpcurl-connection-refused",
        ),
    ],
)
def test_run_does_not_retry_other_failures(
    args: tuple[str, ...], failure: tuple[int, str, str], sleeps: list[float], monkeypatch: pytest.MonkeyPatch
) -> None:
    command = _Command(failure)
    monkeypatch.setattr(runner.subprocess, "run", command)

    with pytest.raises(runner.CommandFailed):
        runner.run(*args)

    assert command.calls == [args]
    assert sleeps == []


def test_run_counts_the_attempts_of_each_failure_separately(
    sleeps: list[float], monkeypatch: pytest.MonkeyPatch
) -> None:
    args = ("grpcurl", "h:443", "osac.private.v1.Volumes/Create")
    lookup = (1, "", f'Failed to dial target host "h:443": {_REFUSED}\n')
    descriptor = (1, "", _DESCRIPTOR_UNAVAILABLE)
    command = _Command(lookup, lookup, lookup, descriptor, descriptor)
    monkeypatch.setattr(runner.subprocess, "run", command)

    assert runner.run(*args) == "done"

    assert len(command.calls) == 6
