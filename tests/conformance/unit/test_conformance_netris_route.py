"""Contract tests for the Netris VMaaS ExternalIP pool route preflight."""

from __future__ import annotations

import subprocess
from collections.abc import Callable, Iterable, Sequence

import pytest

from tests.e2e.networking.vmaas import stack


def _completed(stdout: str = "", *, returncode: int = 0, stderr: str = "") -> subprocess.CompletedProcess[str]:
    return subprocess.CompletedProcess(args=[], returncode=returncode, stdout=stdout, stderr=stderr)


def _run_with_results(
    results: Iterable[subprocess.CompletedProcess[str] | BaseException],
) -> tuple[Callable[..., subprocess.CompletedProcess[str]], list[list[str]]]:
    pending = iter(results)
    calls: list[list[str]] = []

    def fake_run(command: Sequence[str], **_kwargs: object) -> subprocess.CompletedProcess[str]:
        calls.append(list(command))
        result = next(pending)
        if isinstance(result, BaseException):
            raise result
        return result

    return fake_run, calls


def _assert_route_commands(calls: list[list[str]]) -> None:
    assert calls == [["ip", "-o", "route", "get", "192.0.2.1"], ["ip", "-o", "route", "show", "default"]]


@pytest.mark.parametrize(
    ("route_get", "default_route", "expected"),
    [
        ("192.0.2.1 via 198.51.100.1 dev eth0", "default via 198.51.100.1 dev eth0", True),
        ("192.0.2.1 via 198.51.100.2 dev eth0", "default via 198.51.100.1 dev eth0", False),
        ("192.0.2.1 via 198.51.100.1 dev eth1", "default via 198.51.100.1 dev eth0", False),
        ("", "default via 198.51.100.1 dev eth0", False),
    ],
    ids=["same-via-and-device", "different-via", "different-device", "empty-route-output"],
)
def test_route_uses_default_compares_via_and_device(route_get: str, default_route: str, expected: bool) -> None:
    assert stack.route_uses_default(route_get, default_route) is expected


def test_assert_pool_routed_accepts_a_specific_route(monkeypatch: pytest.MonkeyPatch) -> None:
    fake_run, calls = _run_with_results(
        [_completed("192.0.2.1 via 198.51.100.2 dev eth1"), _completed("default via 198.51.100.1 dev eth0")]
    )
    monkeypatch.setattr(stack.subprocess, "run", fake_run)

    stack.assert_pool_routed("192.0.2.0/30")

    _assert_route_commands(calls)


def test_assert_pool_routed_rejects_a_default_route(monkeypatch: pytest.MonkeyPatch) -> None:
    fake_run, calls = _run_with_results(
        [_completed("192.0.2.1 via 198.51.100.1 dev eth0"), _completed("default via 198.51.100.1 dev eth0")]
    )
    monkeypatch.setattr(stack.subprocess, "run", fake_run)

    with pytest.raises(pytest.fail.Exception, match=r"specific route for ExternalIP pool 192\.0\.2\.0/30"):
        stack.assert_pool_routed("192.0.2.0/30")

    _assert_route_commands(calls)


def test_assert_pool_routed_rejects_missing_route_output(monkeypatch: pytest.MonkeyPatch) -> None:
    fake_run, calls = _run_with_results([_completed(""), _completed("default via 198.51.100.1 dev eth0")])
    monkeypatch.setattr(stack.subprocess, "run", fake_run)

    with pytest.raises(pytest.fail.Exception, match=r"specific route for ExternalIP pool 192\.0\.2\.0/30"):
        stack.assert_pool_routed("192.0.2.0/30")

    _assert_route_commands(calls)


@pytest.mark.parametrize(
    ("error", "detail"),
    [
        (FileNotFoundError("ip: command not found"), "failed to run"),
        (subprocess.TimeoutExpired(cmd=["ip"], timeout=15), "failed to run"),
    ],
    ids=["missing-command", "timeout"],
)
def test_assert_pool_routed_fails_when_ip_cannot_run(
    monkeypatch: pytest.MonkeyPatch, error: BaseException, detail: str
) -> None:
    fake_run, _calls = _run_with_results([error])
    monkeypatch.setattr(stack.subprocess, "run", fake_run)

    with pytest.raises(pytest.fail.Exception, match=detail):
        stack.assert_pool_routed("192.0.2.0/30")


def test_assert_pool_routed_fails_when_ip_exits_nonzero(monkeypatch: pytest.MonkeyPatch) -> None:
    fake_run, _calls = _run_with_results([_completed(returncode=2, stderr="Operation not permitted")])
    monkeypatch.setattr(stack.subprocess, "run", fake_run)

    with pytest.raises(pytest.fail.Exception, match="exited 2: Operation not permitted"):
        stack.assert_pool_routed("192.0.2.0/30")
