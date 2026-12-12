"""CLI contracts: cleanup runs on every terminal path and feeds leftovers."""

from __future__ import annotations

import io
import os
import signal
from collections.abc import Callable
from pathlib import Path

import pytest
import yaml

from tests.conformance import cli
from tests.conformance.catalog import load_catalog
from tests.conformance.cleaner import Delete
from tests.conformance.config import Config
from tests.conformance.errors import ConfigError
from tests.conformance.interrupt import Interrupted, InterruptGate
from tests.conformance.model import Classification, CreationPath, Plan, Result, RunContext, TestIdentity, TestOutcome
from tests.conformance.output import OutputSink, conformance_name
from tests.conformance.redact import Redactor


class _NoopDiagnostics:
    def collect(self, _context: object, _tenant: str | None) -> Path:
        return Path()


class _FakeTree:
    def __init__(
        self,
        outcomes: tuple[TestOutcome, ...],
        *,
        register: Callable[[RunContext], None],
        error: BaseException | None = None,
    ) -> None:
        self._outcomes = outcomes
        self._register = register
        self._error = error
        self.seen_keep: bool | None = None

    def collect(self) -> tuple[TestIdentity, ...]:
        return tuple(outcome.identity for outcome in self._outcomes)

    def run(
        self, _plan: Plan, context: RunContext, *, keep: bool, interrupt: InterruptGate | None = None
    ) -> tuple[TestOutcome, ...]:
        self.seen_keep = keep
        self._register(context)
        if self._error is not None:
            raise self._error
        return self._outcomes


def _identity(classification: Classification = Classification.BLOCKING) -> TestIdentity:
    return TestIdentity(
        id="TC-1",
        name="TC-1: test",
        nodeid="test_tc.py::test_tc",
        labels=frozenset({"conformance_generic"}),
        profiles=(),
        classification=classification,
    )


def _runtime(tmp_path: Path, tree: _FakeTree) -> cli.Runtime:
    config = Config(
        osac_release="0.0.1",
        path=tmp_path / "conformance.yaml",
        profiles=("generic",),
        target_namespace="osac",
        target_kubeconfig=tmp_path / "hub.kubeconfig",
        target_api_url="https://example.test",
        target_token_file=tmp_path / "token",
        target_public_token_file=None,
        environment={},
    )
    redactor = Redactor()
    return cli.Runtime(
        config=config,
        catalog=load_catalog(Path(__file__).parents[1] / "catalog.yaml"),
        tree=tree,
        results=tmp_path,
        redactor=redactor,
        output=OutputSink(tmp_path, redactor, stream=io.StringIO()),
    )


def _run(tmp_path: Path, tree: _FakeTree, monkeypatch: pytest.MonkeyPatch, *args: str) -> int:
    monkeypatch.setattr(cli, "DiagnosticsCollector", _NoopDiagnostics)
    return cli.main(["run", *args], runtime=_runtime(tmp_path, tree))


def _report(tmp_path: Path) -> dict[str, object]:
    return yaml.safe_load((tmp_path / "conformance-report.yaml").read_text())


def _find_check(report: dict[str, object], check_id: str) -> dict[str, object]:
    return next(check for check in report["checks"] if check["id"] == check_id)


def _api(context: RunContext, *, object: str = "Tenant", api_id: str = "tenant-1", delete: Delete | None = None) -> str:
    assert context.cleaner is not None
    record_id = context.cleaner.record(
        creation_path=CreationPath.API, object=object, name=conformance_name(context.run_id)
    )
    context.cleaner.created(record_id, api_id, delete=delete)
    return record_id


def _job(context: RunContext, *, api_id: str = "api-1", delete: Delete | None = None) -> str:
    assert context.cleaner is not None
    record_id = context.cleaner.record(
        creation_path=CreationPath.JOB, object="create_subnet", owner="TC-1", api_id=api_id, delete=delete
    )
    context.cleaner.created(record_id)
    return record_id


def test_passing_run_deletes_created_objects_and_reports_no_leftovers(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")))

    code = _run(tmp_path, tree, monkeypatch)

    assert code == 0
    assert deleted == ["tenant-1"]
    report = _report(tmp_path)
    assert report["leftovers"] == []
    assert report["result"] == "conformant"


def test_failed_delete_fails_the_no_leftovers_check_and_exits_one(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    def fail() -> None:
        raise RuntimeError("backend refused the delete")

    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=fail))

    code = _run(tmp_path, tree, monkeypatch)

    assert code == 1
    report = _report(tmp_path)
    [leftover] = report["leftovers"]
    assert leftover["object"] == "Tenant"
    assert leftover["apiId"] == "tenant-1"
    assert leftover["creationPath"] == "api"
    assert leftover["state"] == "failed"
    assert leftover["recordId"].startswith("op-")
    assert report["result"] == "in progress"
    assert _find_check(report, "no-leftovers")["result"] == "fail"


def test_keep_retains_api_objects_but_deletes_job_objects(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.FAIL, 0.1, "assertion failed", tmp_path)

    def register(context: RunContext) -> None:
        _api(context, delete=lambda: deleted.append("tenant-1"))
        _job(context, delete=lambda: deleted.append("api-1"))

    tree = _FakeTree((outcome,), register=register)

    code = _run(tmp_path, tree, monkeypatch, "--keep")

    assert code == 1
    assert tree.seen_keep is True
    assert deleted == ["api-1"]
    [leftover] = _report(tmp_path)["leftovers"]
    assert leftover["object"] == "Tenant"
    assert leftover["state"] == "kept"


def test_blocking_failure_without_keep_deletes_all_objects(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.FAIL, 0.1, "assertion failed", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")))

    _run(tmp_path, tree, monkeypatch)

    assert deleted == ["tenant-1"]
    assert _report(tmp_path)["leftovers"] == []


def test_keep_does_not_retain_objects_after_an_informing_failure(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    deleted: list[str] = []
    identity = _identity(Classification.NON_BLOCKING)
    outcome = TestOutcome(identity, Result.FAIL, 0.1, "informing failure", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")))

    _run(tmp_path, tree, monkeypatch, "--keep")

    assert deleted == ["tenant-1"]
    assert _report(tmp_path)["leftovers"] == []


def test_a_blocking_fail_with_a_timeout_message_still_runs_cleanup(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.FAIL, 0.1, "job timed out after 30m", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")))

    _run(tmp_path, tree, monkeypatch)

    assert deleted == ["tenant-1"]
    assert _report(tmp_path)["leftovers"] == []


def test_first_interrupt_cleans_up_and_writes_a_report(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    partial = TestOutcome(identity, Result.FAIL, 0.1, "interrupted", tmp_path)
    tree = _FakeTree(
        (partial,),
        register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")),
        error=Interrupted((partial,)),
    )

    code = _run(tmp_path, tree, monkeypatch)

    assert code == 130
    assert deleted == ["tenant-1"]
    assert (tmp_path / "conformance-report.yaml").exists()


def test_first_interrupt_during_diagnostics_still_cleans_up_and_reports(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")))

    class InterruptingDiagnostics:
        def collect(self, _context: object, _tenant: str | None) -> Path:
            os.kill(os.getpid(), signal.SIGINT)
            return Path()

    monkeypatch.setattr(cli, "DiagnosticsCollector", InterruptingDiagnostics)

    code = cli.main(["run"], runtime=_runtime(tmp_path, tree))

    assert code == 130
    assert deleted == ["tenant-1"]
    assert (tmp_path / "conformance-report.yaml").exists()


def test_second_interrupt_skips_cleanup_and_report(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree(
        (outcome,),
        register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")),
        error=KeyboardInterrupt(),
    )

    code = _run(tmp_path, tree, monkeypatch)

    assert code == 130
    assert deleted == []
    assert not (tmp_path / "conformance-report.yaml").exists()


def test_mid_run_process_error_still_cleans_up(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree(
        (outcome,),
        register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")),
        error=ConfigError(["pytest exited -11"]),
    )

    code = _run(tmp_path, tree, monkeypatch)

    assert code == 2
    assert deleted == ["tenant-1"]
    assert not (tmp_path / "conformance-report.yaml").exists()


def test_mid_run_process_error_logs_a_failed_delete_without_a_report(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    def fail() -> None:
        raise RuntimeError("delete failed")

    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree(
        (outcome,), register=lambda context: _api(context, delete=fail), error=ConfigError(["pytest exited -11"])
    )

    code = _run(tmp_path, tree, monkeypatch)

    assert code == 2
    assert not (tmp_path / "conformance-report.yaml").exists()
    assert "cleaner: could not delete Tenant/tenant-1: delete failed" in (tmp_path / "conformance.log").read_text()


def test_unexpected_runner_exception_still_cleans_up(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree(
        (outcome,),
        register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")),
        error=OSError("disk full"),
    )

    with pytest.raises(OSError):
        _run(tmp_path, tree, monkeypatch)

    assert deleted == ["tenant-1"]


def test_diagnostics_are_collected_before_cleanup_deletes_objects(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    events: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: events.append("delete")))

    class RecordingDiagnostics:
        def collect(self, _context: object, _tenant: str | None) -> Path:
            events.append("diagnostics")
            return Path()

    monkeypatch.setattr(cli, "DiagnosticsCollector", RecordingDiagnostics)

    assert cli.main(["run"], runtime=_runtime(tmp_path, tree)) == 0
    assert events == ["diagnostics", "delete"]


def test_diagnostics_failure_still_writes_the_report(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: None)

    class FailingDiagnostics:
        def collect(self, _context: object, _tenant: str | None) -> Path:
            raise RuntimeError("diagnostics unavailable")

    monkeypatch.setattr(cli, "DiagnosticsCollector", FailingDiagnostics)

    assert cli.main(["run"], runtime=_runtime(tmp_path, tree)) == 0
    assert _report(tmp_path)["result"] == "conformant"


def test_keep_on_a_passing_run_still_cleans_up(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")))

    code = _run(tmp_path, tree, monkeypatch, "--keep")

    assert code == 0
    assert deleted == ["tenant-1"]
    assert _report(tmp_path)["leftovers"] == []


def test_diagnostics_logging_failure_still_cleans_up(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    deleted: list[str] = []
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    tree = _FakeTree((outcome,), register=lambda context: _api(context, delete=lambda: deleted.append("tenant-1")))

    class FailingDiagnostics:
        def collect(self, _context: object, _tenant: str | None) -> Path:
            raise RuntimeError("diagnostics unavailable")

    monkeypatch.setattr(cli, "DiagnosticsCollector", FailingDiagnostics)
    runtime = _runtime(tmp_path, tree)
    original_line = runtime.output.line

    def line(text: str) -> None:
        if text.startswith("diagnostics: collection failed"):
            raise OSError("results filesystem is full")
        original_line(text)

    monkeypatch.setattr(runtime.output, "line", line)

    assert cli.main(["run"], runtime=runtime) == 0
    assert deleted == ["tenant-1"]
    assert (tmp_path / "conformance-report.yaml").exists()


def test_producers_recording_through_context_cleaner_reach_leftovers(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    identity = _identity()
    outcome = TestOutcome(identity, Result.PASS, 0.1, "", tmp_path)
    recorded: dict[str, str] = {}

    def register(context: RunContext) -> None:
        assert context.cleaner is not None
        recorded["api"] = context.cleaner.record(
            creation_path=CreationPath.API, object="Tenant", name=conformance_name(context.run_id)
        )
        recorded["job"] = context.cleaner.record(
            creation_path=CreationPath.JOB, object="create_subnet", owner="TC-1", api_id="api-1"
        )

    tree = _FakeTree((outcome,), register=register)

    code = _run(tmp_path, tree, monkeypatch)

    assert code == 1
    report = _report(tmp_path)
    api_leftover, job_leftover = report["leftovers"]
    assert api_leftover["recordId"] == recorded["api"]
    assert api_leftover["creationPath"] == "api"
    assert api_leftover["object"] == "Tenant"
    assert api_leftover["state"] == "pending"
    assert job_leftover["recordId"] == recorded["job"]
    assert job_leftover["creationPath"] == "job"
    assert job_leftover["object"] == "create_subnet"
    assert job_leftover["state"] == "pending"
    assert _find_check(report, "no-leftovers")["result"] == "fail"
