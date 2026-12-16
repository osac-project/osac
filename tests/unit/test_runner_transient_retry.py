"""Verify that checked subprocesses only replay grpcurl descriptor lookup failures."""

from __future__ import annotations

import logging
import subprocess
from unittest.mock import call, patch

import pytest

from tests.e2e.core import runner
from tests.e2e.core.runner import CommandFailed, CommandTimedOut, run

# Synthetic non-credential header for testing sanitization.
_FAKE_BEARER_HEADER = "Authorization: Bearer fake-value-for-sanitize-test"
_GRPC_METHOD = "osac.private.v1.InstanceTypes/Delete"
_GRPC_ARGS = ("grpcurl", "-insecure", "example.invalid:443", _GRPC_METHOD)
_DESCRIPTOR_UNAVAILABLE = (
    'Error invoking method "osac.private.v1.InstanceTypes/Delete": rpc error: code = Unavailable desc = '
    'failed to query for service descriptor "osac.private.v1.InstanceTypes": no healthy upstream\n'
)
_GO_PERMISSION_DENIED = "Error: rpc error: code = PermissionDenied desc = access denied\n"
_POST_DISPATCH_UNAVAILABLE = "ERROR:\n  Code: Unavailable\n  Message: no healthy upstream\n"


class TestRunTransientRetry:
    def test_osac_cli_upstream_failure_is_not_replayed(self, monkeypatch: pytest.MonkeyPatch) -> None:
        monkeypatch.setattr(runner, "_TRANSIENT_GRPC_RETRY_DELAY_S", 0.0)
        args = ("osac", "create", "hub")
        # A later RPC can fail after the command has already made changes.
        error = subprocess.CalledProcessError(
            1, args, stderr="Error: rpc error: code = Unavailable desc = no healthy upstream\n"
        )
        with patch("subprocess.run", side_effect=error) as mock_run, pytest.raises(CommandFailed):
            run(*args)
        assert mock_run.call_count == 1

    @pytest.mark.parametrize(
        "stderr",
        [_GO_PERMISSION_DENIED + _POST_DISPATCH_UNAVAILABLE, _POST_DISPATCH_UNAVAILABLE + _GO_PERMISSION_DENIED],
        ids=["go-status-first", "grpcurl-status-first"],
    )
    def test_conflicting_statuses_are_not_retried(self, monkeypatch: pytest.MonkeyPatch, stderr: str) -> None:
        monkeypatch.setattr(runner, "_TRANSIENT_GRPC_RETRY_DELAY_S", 0.0)
        error = subprocess.CalledProcessError(1, _GRPC_ARGS, stderr=stderr)
        with patch("subprocess.run", side_effect=error) as mock_run, pytest.raises(CommandFailed):
            run(*_GRPC_ARGS)
        assert mock_run.call_count == 1

    @pytest.mark.parametrize("program", ["osac", "wrapper"])
    def test_descriptor_diagnostic_from_another_program_is_not_retried(self, program: str) -> None:
        args = (program, *_GRPC_ARGS[1:])
        error = subprocess.CalledProcessError(1, args, stderr=_DESCRIPTOR_UNAVAILABLE)
        with (
            patch("subprocess.run", side_effect=error) as mock_run,
            patch.object(runner.time, "sleep") as sleep,
            pytest.raises(CommandFailed),
        ):
            run(*args)
        assert mock_run.call_count == 1
        sleep.assert_not_called()

    @pytest.mark.parametrize(
        "stderr",
        [
            _POST_DISPATCH_UNAVAILABLE,
            "rpc error: code = Unavailable desc = no healthy upstream\n",
            _DESCRIPTOR_UNAVAILABLE.replace("no healthy upstream", "connection refused"),
            _DESCRIPTOR_UNAVAILABLE.replace("Unavailable", "PermissionDenied"),
            _DESCRIPTOR_UNAVAILABLE.replace('"osac.private.v1.InstanceTypes"', '"example.Service"'),
            _DESCRIPTOR_UNAVAILABLE.replace("/Delete", "/Create"),
            "ERROR:\n  Code: PermissionDenied\n  Message: " + _DESCRIPTOR_UNAVAILABLE,
            _GO_PERMISSION_DENIED + _DESCRIPTOR_UNAVAILABLE,
            _DESCRIPTOR_UNAVAILABLE + _GO_PERMISSION_DENIED,
            _DESCRIPTOR_UNAVAILABLE.rstrip("\n") + "; Code: PermissionDenied\n",
            None,
        ],
        ids=[
            "post-dispatch",
            "generic-unavailable",
            "different-reflection-error",
            "permission-denied",
            "wrong-service",
            "wrong-method",
            "embedded-diagnostic",
            "diagnostic-after-conflicting-status",
            "diagnostic-before-conflicting-status",
            "extra-same-line-status",
            "missing-stderr",
        ],
    )
    def test_ambiguous_or_non_reflection_failure_is_not_retried(self, stderr: str | None) -> None:
        error = subprocess.CalledProcessError(1, _GRPC_ARGS, stderr=stderr)
        with (
            patch("subprocess.run", side_effect=error) as mock_run,
            patch.object(runner.time, "sleep") as sleep,
            pytest.raises(CommandFailed) as exc_info,
        ):
            run(*_GRPC_ARGS)
        assert mock_run.call_count == 1
        sleep.assert_not_called()
        assert exc_info.value.stderr == stderr

    def test_descriptor_diagnostic_with_stdout_is_not_retried(self) -> None:
        error = subprocess.CalledProcessError(
            1, _GRPC_ARGS, output="unexpected output\n", stderr=_DESCRIPTOR_UNAVAILABLE
        )
        with (
            patch("subprocess.run", side_effect=error) as mock_run,
            patch.object(runner.time, "sleep") as sleep,
            pytest.raises(CommandFailed) as exc_info,
        ):
            run(*_GRPC_ARGS)
        assert mock_run.call_count == 1
        sleep.assert_not_called()
        assert exc_info.value.stdout == "unexpected output\n"

    def test_succeeds_after_descriptor_lookup_failure(self, caplog: pytest.LogCaptureFixture) -> None:
        args = (*_GRPC_ARGS[:2], "-H", _FAKE_BEARER_HEADER, *_GRPC_ARGS[2:])
        error = subprocess.CalledProcessError(1, args, output="", stderr=_DESCRIPTOR_UNAVAILABLE)
        success = subprocess.CompletedProcess(args, 0, stdout='  {"ok": true}\n', stderr="warning\n")

        with (
            caplog.at_level(logging.WARNING, logger=runner.logger.name),
            patch("subprocess.run", side_effect=[error, success]) as mock_run,
            patch.object(runner.time, "sleep") as sleep,
        ):
            assert run(*args, timeout=15) == '{"ok": true}'

        assert mock_run.call_args_list == [call(args, capture_output=True, text=True, timeout=15, check=True)] * 2
        sleep.assert_called_once_with(runner._TRANSIENT_GRPC_RETRY_DELAY_S)
        assert "Transient grpcurl descriptor lookup failure" in caplog.text
        assert "fake-value-for-sanitize-test" not in caplog.text

    def test_raises_after_three_attempts(self) -> None:
        error = subprocess.CalledProcessError(1, _GRPC_ARGS, stderr=_DESCRIPTOR_UNAVAILABLE)
        with (
            patch("subprocess.run", side_effect=error) as mock_run,
            patch.object(runner.time, "sleep") as sleep,
            pytest.raises(CommandFailed) as exc_info,
        ):
            run(*_GRPC_ARGS)
        assert mock_run.call_count == 3
        assert sleep.call_count == 2
        assert exc_info.value.returncode == 1
        assert exc_info.value.stderr == _DESCRIPTOR_UNAVAILABLE

    def test_success_returns_only_stripped_stdout(self) -> None:
        success = subprocess.CompletedProcess(_GRPC_ARGS, 0, stdout="  ok\n", stderr="warning\n")
        with patch("subprocess.run", return_value=success) as mock_run:
            assert run(*_GRPC_ARGS) == "ok"
        assert mock_run.call_count == 1


class TestRunExceptionWrapping:
    def test_command_failed_preserves_streams_and_sanitizes_exception(self) -> None:
        args = (*_GRPC_ARGS[:2], "-H", _FAKE_BEARER_HEADER, *_GRPC_ARGS[2:])
        error = subprocess.CalledProcessError(1, args, output="partial output\n", stderr=_FAKE_BEARER_HEADER)
        with patch("subprocess.run", side_effect=error), pytest.raises(CommandFailed) as exc_info:
            run(*args)
        assert exc_info.value.returncode == 1
        assert exc_info.value.stdout == "partial output\n"
        assert exc_info.value.stderr == _FAKE_BEARER_HEADER
        assert exc_info.value.__suppress_context__
        assert "fake-value-for-sanitize-test" not in str(exc_info.value)
        assert "fake-value-for-sanitize-test" not in repr(exc_info.value)
        assert "fake-value-for-sanitize-test" not in " ".join(map(str, exc_info.value.cmd))

    def test_timeout_is_sanitized_and_never_retried(self) -> None:
        args = (*_GRPC_ARGS[:2], "-H", _FAKE_BEARER_HEADER, *_GRPC_ARGS[2:])
        error = subprocess.TimeoutExpired(args, 15, output=b"partial output\n", stderr=_DESCRIPTOR_UNAVAILABLE.encode())
        with (
            patch("subprocess.run", side_effect=error) as mock_run,
            patch.object(runner.time, "sleep") as sleep,
            pytest.raises(CommandTimedOut) as exc_info,
        ):
            run(*args, timeout=15)
        assert mock_run.call_count == 1
        sleep.assert_not_called()
        assert exc_info.value.timeout == 15
        assert exc_info.value.stdout == b"partial output\n"
        assert exc_info.value.stderr == _DESCRIPTOR_UNAVAILABLE.encode()
        assert exc_info.value.__suppress_context__
        assert "fake-value-for-sanitize-test" not in str(exc_info.value)
        assert "fake-value-for-sanitize-test" not in repr(exc_info.value)
        assert "fake-value-for-sanitize-test" not in " ".join(map(str, exc_info.value.cmd))
