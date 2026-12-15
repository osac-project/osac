"""Unit tests for the release candidate report builder."""

from __future__ import annotations

import json
from pathlib import Path

import pytest
import release_report

FIXTURES = Path(__file__).parent / "testdata" / "release-report"
VALID = {
    "id": "0.6.0-rc1",
    "version": "0.6.0",
    "sha": "a" * 40,
    "tier": "full",
    "required_suites": ["vmaas", "caas", "bmaas"],
}


def _write(tmp_path: Path, payload: object) -> Path:
    path = tmp_path / "rc.json"
    path.write_text(json.dumps(payload))
    return path


def test_load_rc_reads_the_fixture() -> None:
    rc = release_report.load_rc(FIXTURES / "rc.json")
    assert rc["id"] == "0.6.0-rc1"
    assert rc["tier"] == "full"


def test_load_rc_preserves_unknown_keys(tmp_path: Path) -> None:
    rc = release_report.load_rc(_write(tmp_path, {**VALID, "extra": "kept"}))
    assert rc["extra"] == "kept"


def test_load_rc_rejects_a_missing_key(tmp_path: Path) -> None:
    payload = {key: value for key, value in VALID.items() if key != "required_suites"}
    with pytest.raises(release_report.ReportError, match="missing required_suites"):
        release_report.load_rc(_write(tmp_path, payload))


def test_load_rc_rejects_an_empty_suite_list(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="non-empty list of names"):
        release_report.load_rc(_write(tmp_path, {**VALID, "required_suites": []}))


def test_load_rc_rejects_a_non_string_suite(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="non-empty list of names"):
        release_report.load_rc(
            _write(tmp_path, {**VALID, "required_suites": ["vmaas", 3]})
        )


def test_load_rc_rejects_invalid_json(tmp_path: Path) -> None:
    path = tmp_path / "rc.json"
    path.write_text("not json")
    with pytest.raises(release_report.ReportError, match="cannot read"):
        release_report.load_rc(path)


def test_load_rc_rejects_a_non_object(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="JSON object"):
        release_report.load_rc(_write(tmp_path, ["not", "an", "object"]))


def test_load_rc_rejects_a_non_string_scalar(tmp_path: Path) -> None:
    with pytest.raises(
        release_report.ReportError, match="version must be a non-empty string"
    ):
        release_report.load_rc(_write(tmp_path, {**VALID, "version": 0}))


def test_load_rc_rejects_a_bad_sha(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="40-character hex"):
        release_report.load_rc(_write(tmp_path, {**VALID, "sha": "short"}))
