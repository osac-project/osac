from __future__ import annotations

from pathlib import Path
from types import SimpleNamespace

import pytest

from tests.e2e.core import failure_report
from tests.e2e.core.failure_snapshot import SnapshotSources

_FAKE_TOKEN = "abc123secret"
_FAKE_SECRET = f"token={_FAKE_TOKEN}"


def _reporter(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> failure_report.FailureReporter:
    monkeypatch.setenv(failure_report.OUTPUT_DIR_ENV, str(tmp_path))
    config = SimpleNamespace(getini=lambda _name: "", option=SimpleNamespace(dist="no"))
    return failure_report.FailureReporter(config, sources=SnapshotSources())  # type: ignore[arg-type]


def test_step_summary_lists_each_failure_with_its_kind_and_snapshot(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    summary = tmp_path / "summary.md"
    monkeypatch.setenv(failure_report.STEP_SUMMARY_ENV, str(summary))
    monkeypatch.setenv(failure_report.ARTIFACT_URL_ENV, "https://example.test/artifacts/1")
    reporter = _reporter(tmp_path, monkeypatch)

    reporter._append(
        {
            "outcome": "failed",
            "kind": "metering-not-stopped",
            "nodeid": "tests/x.py::test_delete",
            "summary": f"billing of vm-7 did not stop | {_FAKE_SECRET}\nsecond line",
            "snapshot": "failures/gw1/01-test_delete",
            "repeat_of": None,
        }
    )
    reporter._write_step_summary()

    text = summary.read_text()
    assert (
        "| tests/x.py::test_delete | `metering-not-stopped` | billing of vm-7 did not stop \\| token=<redacted> "
        "| failures/gw1/01-test_delete |"
    ) in text
    assert _FAKE_TOKEN not in text
    assert "second line" not in text
    assert "Snapshot artifact: https://example.test/artifacts/1" in text


def test_no_step_summary_without_a_ci_summary_file_or_a_failure(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    summary = tmp_path / "summary.md"
    monkeypatch.setenv(failure_report.STEP_SUMMARY_ENV, str(summary))
    reporter = _reporter(tmp_path, monkeypatch)
    reporter._append({"outcome": "passed", "kind": None, "nodeid": "tests/x.py::test_ok", "repeat_of": None})

    reporter._write_step_summary()

    assert not summary.exists()
