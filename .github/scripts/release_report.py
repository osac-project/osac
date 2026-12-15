"""Build a release-candidate evidence report from workflow results.

The report is advisory. It never approves a release; later tasks turn
workflow results into release-report.json and a Jira-ready comment.
"""

from __future__ import annotations

import json
import re
from dataclasses import dataclass
from pathlib import Path
from typing import Any

SCHEMA_VERSION = 1
RC_KEYS = ("id", "version", "sha", "required_suites")
SHA_PATTERN = re.compile(r"[0-9a-f]{40}")
SATISFIED = "satisfied"
UNSATISFIED = "unsatisfied"
NOT_APPLICABLE = "not_applicable"

CHECK_LABELS = {
    "backend_qe": "Backend QE validation",
    "ui_qe": "UI QE validation",
    "critical_regression": "Critical regression scenarios passed",
}
BACKEND_SUITES = ("vmaas", "caas", "bmaas")
SUPPORTED_SUITES = frozenset((*BACKEND_SUITES, "ui"))


class ReportError(Exception):
    """An input problem the caller must fix."""


def load_rc(path: Path) -> dict[str, Any]:
    """Read and validate a release candidate descriptor.

    Unknown keys are preserved so later tasks can extend the descriptor
    without changing this loader.
    """
    try:
        data = json.loads(path.read_text())
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as error:
        raise ReportError(f"cannot read release candidate {path}: {error}") from error
    if not isinstance(data, dict):
        raise ReportError("release candidate must be a JSON object")
    for key in RC_KEYS:
        if key not in data:
            raise ReportError(f"release candidate is missing {key}")
    for key in ("id", "version", "sha"):
        if not isinstance(data[key], str) or not data[key]:
            raise ReportError(f"release candidate {key} must be a non-empty string")
    if not SHA_PATTERN.fullmatch(data["sha"]):
        raise ReportError("release candidate sha must be a 40-character hex commit")
    suites = data["required_suites"]
    if (
        not isinstance(suites, list)
        or not suites
        or not all(isinstance(name, str) and name for name in suites)
    ):
        raise ReportError("required_suites must be a non-empty list of names")
    return data


PASSED = "passed"
FAILED = "failed"
NOT_RUN = "not_run"


@dataclass(frozen=True)
class SuiteResult:
    """One suite's outcome in a release candidate."""

    suite: str
    status: str
    run_id: int | None = None
    run_url: str = ""
    junit: str = ""
    note: str = ""


def conclusion_to_status(conclusion: str | None) -> str:
    """Map a GitHub Actions job conclusion to a report status."""
    if conclusion == "success":
        return PASSED
    if conclusion in {"failure", "timed_out"}:
        return FAILED
    return NOT_RUN


def _optional_string(row: dict[str, Any], key: str) -> str:
    """Return a string field, treating JSON null as an empty string."""
    value = row.get(key)
    if value is None:
        return ""
    if not isinstance(value, str):
        raise ReportError(f"run {key} must be a string")
    return value


def parse_runs(path: Path) -> list[SuiteResult]:
    """Read the runs file written by the workflow or by the collect command."""
    try:
        data = json.loads(path.read_text())
    except (OSError, UnicodeDecodeError, json.JSONDecodeError) as error:
        raise ReportError(f"cannot read runs {path}: {error}") from error
    if not isinstance(data, dict):
        raise ReportError("runs file must be a JSON object")
    rows = data.get("runs")
    if not isinstance(rows, list):
        raise ReportError("runs must be a list")
    results: list[SuiteResult] = []
    for row in rows:
        if not isinstance(row, dict):
            raise ReportError("each run must be an object")
        if not isinstance(row.get("suite"), str) or not row["suite"]:
            raise ReportError("each run needs a non-empty suite")
        run_id = row.get("run_id")
        if run_id is not None and (type(run_id) is not int or run_id <= 0):
            raise ReportError("run_id must be a positive integer")
        conclusion = row.get("conclusion")
        if conclusion is not None and not isinstance(conclusion, str):
            raise ReportError("run conclusion must be a string")
        results.append(
            SuiteResult(
                suite=row["suite"],
                status=conclusion_to_status(conclusion),
                run_id=run_id,
                run_url=_optional_string(row, "run_url"),
                junit=_optional_string(row, "junit"),
                note=_optional_string(row, "note"),
            )
        )
    return results


def _state_for_suites(
    required: tuple[str, ...], by_suite: dict[str, SuiteResult]
) -> tuple[str, str]:
    missing = [name for name in required if name not in by_suite]
    if missing:
        return UNSATISFIED, "no run for: " + ", ".join(missing)
    failed = [name for name in required if by_suite[name].status != PASSED]
    if failed:
        detail = ", ".join(f"{name} ({by_suite[name].status})" for name in failed)
        return UNSATISFIED, "did not pass: " + detail
    return SATISFIED, ""


def _item(
    check_id: str, state: str, note: str, evidence: tuple[str, ...] = ()
) -> dict[str, Any]:
    return {
        "id": check_id,
        "label": CHECK_LABELS[check_id],
        "state": state,
        "note": note,
        "evidence": list(evidence),
    }


def derive_checklist(
    rc: dict[str, Any], suites: list[SuiteResult], failures: list[dict[str, Any]]
) -> list[dict[str, Any]]:
    """Turn suite results into the release sign-off checklist.

    Regression is inferred: the e2e workflows report a tier, not per-scenario
    results, so `critical_regression` requires tier "full", passing backend
    suites, and no product-classified failure.
    """
    declared = list(rc["required_suites"])
    unknown = sorted(set(declared) - SUPPORTED_SUITES)
    if unknown:
        raise ReportError("unsupported required suites: " + ", ".join(unknown))

    by_suite = {suite.suite: suite for suite in suites}
    backend_required = tuple(name for name in BACKEND_SUITES if name in declared)
    items: list[dict[str, Any]] = []

    if backend_required:
        state, note = _state_for_suites(backend_required, by_suite)
    else:
        state, note = NOT_APPLICABLE, "no backend suite is required"
    evidence = tuple(
        by_suite[name].run_url
        for name in backend_required
        if name in by_suite and by_suite[name].run_url
    )
    items.append(_item("backend_qe", state, note, evidence))

    if "ui" in declared:
        state, note = _state_for_suites(("ui",), by_suite)
    else:
        state, note = NOT_APPLICABLE, "UI is not required for this candidate"
    items.append(_item("ui_qe", state, note))

    tier = rc.get("tier")
    if tier != "full":
        state = UNSATISFIED
        note = f"candidate ran tier {tier or 'unset'}, not full"
    elif not backend_required:
        state, note = NOT_APPLICABLE, "no backend suite is required"
    else:
        state, note = _state_for_suites(backend_required, by_suite)
        if state == SATISFIED:
            note = "inferred from tier full and passing backend suites"
        product = [
            failure
            for failure in failures
            if failure.get("classification") == "product"
        ]
        if product:
            state, note = UNSATISFIED, f"{len(product)} product failures"
    items.append(_item("critical_regression", state, note))

    return items
