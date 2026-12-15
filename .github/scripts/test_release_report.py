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


def test_load_rc_rejects_a_non_string_tier(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="tier"):
        release_report.load_rc(_write(tmp_path, {**_rc(), "tier": 7}))


def test_conclusion_mapping() -> None:
    assert release_report.conclusion_to_status("success") == "passed"
    assert release_report.conclusion_to_status("failure") == "failed"
    assert release_report.conclusion_to_status("timed_out") == "failed"
    assert release_report.conclusion_to_status("cancelled") == "not_run"
    assert release_report.conclusion_to_status("skipped") == "not_run"
    assert release_report.conclusion_to_status(None) == "not_run"


def test_parse_runs_reads_rows(tmp_path: Path) -> None:
    path = tmp_path / "runs.json"
    path.write_text(
        json.dumps(
            {
                "runs": [
                    {"suite": "vmaas", "conclusion": "success", "run_url": "https://x/1"},
                    {"suite": "bmaas", "conclusion": "failure", "run_url": "https://x/2"},
                ]
            }
        )
    )
    results = release_report.parse_runs(path)
    assert [result.suite for result in results] == ["vmaas", "bmaas"]
    assert results[0].status == "passed"
    assert results[0].run_url == "https://x/1"
    assert results[1].status == "failed"


def _write_runs(tmp_path: Path, payload: object) -> Path:
    path = tmp_path / "runs.json"
    path.write_text(json.dumps(payload))
    return path


def test_parse_runs_treats_null_optionals_as_empty(tmp_path: Path) -> None:
    path = _write_runs(
        tmp_path,
        {"runs": [{"suite": "vmaas", "run_url": None, "junit": None, "note": None}]},
    )
    result = release_report.parse_runs(path)[0]
    assert result.run_url == ""
    assert result.junit == ""
    assert result.note == ""


def test_parse_runs_rejects_a_non_integer_run_id(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="positive integer"):
        release_report.parse_runs(
            _write_runs(tmp_path, {"runs": [{"suite": "vmaas", "run_id": "123"}]})
        )


def test_parse_runs_rejects_a_non_list_runs(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="runs must be a list"):
        release_report.parse_runs(_write_runs(tmp_path, {"runs": {}}))


def test_parse_runs_rejects_a_non_object_row(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="each run must be an object"):
        release_report.parse_runs(_write_runs(tmp_path, {"runs": [3]}))


def test_parse_runs_rejects_an_empty_suite(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="non-empty suite"):
        release_report.parse_runs(_write_runs(tmp_path, {"runs": [{"suite": ""}]}))


def test_parse_runs_rejects_a_non_string_conclusion(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="conclusion must be a string"):
        release_report.parse_runs(
            _write_runs(tmp_path, {"runs": [{"suite": "vmaas", "conclusion": 1}]})
        )


def _rc(tier: str = "full", required: list[str] | None = None) -> dict:
    return {
        "id": "0.6.0-rc1",
        "version": "0.6.0",
        "sha": "a" * 40,
        "tier": tier,
        "required_suites": required if required is not None else ["vmaas", "caas", "bmaas"],
    }


def test_derive_checklist_has_expected_items_and_labels() -> None:
    items = release_report.derive_checklist(_rc(), [], [])
    assert [item["id"] for item in items] == [
        "backend_qe",
        "ui_qe",
        "critical_regression",
        "failures_classified",
        "execution_evidence",
        "blocking_defects",
        "qe_recommendation",
    ]
    assert [item["label"] for item in items] == [
        "Backend QE validation",
        "UI QE validation",
        "Critical regression scenarios passed",
        "Failed tests investigated and classified",
        "Test execution evidence available",
        "Blocking defects resolved or formally accepted",
        "QE recommendation documented",
    ]


def test_failures_classified_requires_classification() -> None:
    failures = [{"suite": "bmaas", "name": "x", "classification": "unknown"}]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), [], failures)}
    assert items["failures_classified"]["state"] == "unsatisfied"
    assert items["failures_classified"]["note"] == "1 failure needs triage"


def test_failures_classified_treats_null_as_unclassified() -> None:
    failures = [{"suite": "bmaas", "name": "x", "classification": None}]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), [], failures)}
    assert items["failures_classified"]["state"] == "unsatisfied"


def test_failures_classified_normalizes_variants() -> None:
    variants = ["", " ", "Unknown", " unknown "]
    for variant in variants:
        failures = [{"suite": "bmaas", "name": "x", "classification": variant}]
        items = {
            item["id"]: item
            for item in release_report.derive_checklist(_rc(), [], failures)
        }
        assert items["failures_classified"]["state"] == "unsatisfied", variant


def test_failures_classified_counts_only_unclassified() -> None:
    failures = [
        {"suite": "a", "name": "x", "classification": "flake"},
        {"suite": "b", "name": "y", "classification": "unknown"},
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), [], failures)}
    assert items["failures_classified"]["note"] == "1 failure needs triage"


def test_failures_classified_satisfied_when_all_classified() -> None:
    failures = [{"suite": "bmaas", "name": "x", "classification": "flake"}]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), [], failures)}
    assert items["failures_classified"]["state"] == "satisfied"


def test_failures_classified_not_applicable_without_failures() -> None:
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), [], [])}
    assert items["failures_classified"]["state"] == "not_applicable"
    assert items["failures_classified"]["note"] == "no failure data supplied"


def test_execution_evidence_satisfied_when_all_declared_have_urls() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["execution_evidence"]["state"] == "satisfied"
    assert items["execution_evidence"]["evidence"] == [
        "https://x/1",
        "https://x/2",
        "https://x/3",
    ]


def test_execution_evidence_unsatisfied_when_nothing_ran() -> None:
    suites = [release_report.SuiteResult("vmaas", "not_run")]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["execution_evidence"]["state"] == "unsatisfied"
    assert items["execution_evidence"]["note"] == "no evidence for: vmaas, caas, bmaas"


def test_execution_evidence_needs_run_urls() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "passed"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["execution_evidence"]["state"] == "unsatisfied"
    assert items["execution_evidence"]["note"] == "no evidence for: vmaas, caas, bmaas"


def test_execution_evidence_unsatisfied_when_a_required_suite_is_absent() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["execution_evidence"]["state"] == "unsatisfied"
    assert "caas" in items["execution_evidence"]["note"]


def test_execution_evidence_ignores_blank_urls() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url=" "),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["execution_evidence"]["state"] == "unsatisfied"
    assert "vmaas" in items["execution_evidence"]["note"]


def test_manual_and_draft_items() -> None:
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), [], [])}
    assert items["blocking_defects"]["state"] == "manual"
    assert items["qe_recommendation"]["state"] == "draft"


def test_derive_checklist_rejects_a_non_object_failure() -> None:
    with pytest.raises(release_report.ReportError, match="each failure must be an object"):
        release_report.derive_checklist(_rc(), [], ["not-a-dict"])


def test_backend_check_satisfied_when_all_required_pass() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["backend_qe"]["state"] == "satisfied"
    assert items["backend_qe"]["note"] == ""
    assert items["backend_qe"]["evidence"] == ["https://x/1", "https://x/2", "https://x/3"]


def test_backend_check_unsatisfied_when_one_fails() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "failed"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["backend_qe"]["state"] == "unsatisfied"
    assert "bmaas (failed)" in items["backend_qe"]["note"]


def test_backend_check_names_a_missing_suite() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["backend_qe"]["state"] == "unsatisfied"
    assert items["backend_qe"]["note"] == "no run for: bmaas"


def test_backend_check_distinguishes_not_run() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "not_run"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert "bmaas (not_run)" in items["backend_qe"]["note"]


def test_backend_check_respects_declared_suites() -> None:
    suites = [release_report.SuiteResult("vmaas", "passed")]
    items = {
        item["id"]: item
        for item in release_report.derive_checklist(_rc(required=["vmaas"]), suites, [])
    }
    assert items["backend_qe"]["state"] == "satisfied"


def test_unsupported_required_suite_is_rejected() -> None:
    with pytest.raises(release_report.ReportError, match="unsupported required suites: netris"):
        release_report.derive_checklist(_rc(required=["vmaas", "netris"]), [], [])


def test_regression_check_requires_full_tier() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "passed"),
    ]
    items = {
        item["id"]: item
        for item in release_report.derive_checklist(_rc(tier="sanity"), suites, [])
    }
    assert items["critical_regression"]["state"] == "unsatisfied"
    assert "sanity" in items["critical_regression"]["note"]


def test_regression_note_names_the_absent_tier() -> None:
    rc = _rc()
    del rc["tier"]
    items = {item["id"]: item for item in release_report.derive_checklist(rc, [], [])}
    assert "unset" in items["critical_regression"]["note"]


def test_regression_check_satisfied_on_full_tier() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "passed"),
    ]
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), suites, [])}
    assert items["critical_regression"]["state"] == "satisfied"
    assert "inferred" in items["critical_regression"]["note"]


def test_regression_check_unsatisfied_on_product_failure() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "passed"),
    ]
    failures = [{"suite": "vmaas", "name": "x", "classification": "product"}]
    items = {
        item["id"]: item
        for item in release_report.derive_checklist(_rc(), suites, failures)
    }
    assert items["critical_regression"]["state"] == "unsatisfied"
    assert "product failures" in items["critical_regression"]["note"]


def test_ui_is_not_applicable_when_not_required() -> None:
    items = {item["id"]: item for item in release_report.derive_checklist(_rc(), [], [])}
    assert items["ui_qe"]["state"] == "not_applicable"


def test_ui_is_unsatisfied_when_required_but_absent() -> None:
    rc = _rc(required=["vmaas", "caas", "bmaas", "ui"])
    items = {item["id"]: item for item in release_report.derive_checklist(rc, [], [])}
    assert items["ui_qe"]["state"] == "unsatisfied"


def test_recommend_not_ready_when_required_suite_fails() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "failed"),
    ]
    checklist = release_report.derive_checklist(_rc(), suites, [])
    result = release_report.recommend(_rc(), suites, checklist, [])
    assert result["value"] == "not_ready"
    assert result["draft"] is True
    assert "required suite bmaas did not pass" in result["reasons"]


def test_recommend_not_ready_when_a_required_suite_is_absent() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
    ]
    checklist = release_report.derive_checklist(_rc(), suites, [])
    result = release_report.recommend(_rc(), suites, checklist, [])
    assert result["value"] == "not_ready"
    assert "required suite bmaas did not run" in result["reasons"]


def test_recommend_not_ready_on_product_failure() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    failures = [{"suite": "bmaas", "name": "x", "classification": " Product "}]
    checklist = release_report.derive_checklist(_rc(), suites, failures)
    result = release_report.recommend(_rc(), suites, checklist, failures)
    assert result["value"] == "not_ready"
    assert "1 product failure" in result["reasons"]


def test_recommend_not_ready_on_untriaged_failure() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    failures = [{"suite": "bmaas", "name": "x", "classification": "unknown"}]
    checklist = release_report.derive_checklist(_rc(), suites, failures)
    result = release_report.recommend(_rc(), suites, checklist, failures)
    assert result["value"] == "not_ready"
    assert any("triage" in reason for reason in result["reasons"])


def test_recommend_not_ready_when_evidence_is_missing() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed"),
        release_report.SuiteResult("caas", "passed"),
        release_report.SuiteResult("bmaas", "passed"),
    ]
    checklist = release_report.derive_checklist(_rc(), suites, [])
    result = release_report.recommend(_rc(), suites, checklist, [])
    assert result["value"] == "not_ready"
    assert any("no evidence for" in reason for reason in result["reasons"])


def test_recommend_ignores_non_product_failures() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    failures = [{"suite": "bmaas", "name": "x", "classification": "flake"}]
    checklist = release_report.derive_checklist(_rc(), suites, failures)
    result = release_report.recommend(_rc(), suites, checklist, failures)
    assert result["value"] == "ready"
    assert not any("product failure" in reason for reason in result["reasons"])


def test_recommend_ready_with_open_decisions() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    checklist = release_report.derive_checklist(_rc(), suites, [])
    result = release_report.recommend(_rc(), suites, checklist, [])
    assert result["value"] == "ready"
    assert any("manual: Blocking defects" in reason for reason in result["reasons"])
    assert not any("QE recommendation" in reason for reason in result["reasons"])


def test_recommend_ready_when_everything_is_satisfied() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    checklist = [
        {"id": "a", "label": "A", "state": "satisfied", "note": "", "evidence": []},
    ]
    result = release_report.recommend(_rc(), suites, checklist, [])
    assert result["value"] == "ready"


def test_recommend_ready_with_known_issues_on_sanity_tier() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    checklist = release_report.derive_checklist(_rc(tier="sanity"), suites, [])
    result = release_report.recommend(_rc(tier="sanity"), suites, checklist, [])
    assert result["value"] == "ready_with_known_issues"
    assert any("sanity" in reason for reason in result["reasons"])


def test_recommend_rejects_a_non_object_failure() -> None:
    with pytest.raises(release_report.ReportError, match="each failure must be an object"):
        release_report.recommend(_rc(), [], [], ["not-a-dict"])


def test_recommend_rejects_an_unsupported_suite() -> None:
    with pytest.raises(release_report.ReportError, match="unsupported required suites: netris"):
        release_report.recommend(_rc(required=["vmaas", "netris"]), [], [], [])


def test_render_comment_matches_golden() -> None:
    report = {
        "schema_version": 1,
        "release_candidate": {
            "id": "0.6.0-rc1",
            "version": "0.6.0",
            "sha": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
            "tier": "full",
        },
        "suites": [
            {"suite": "vmaas", "status": "passed", "run_url": "https://x/1"},
            {"suite": "caas", "status": "passed", "run_url": "https://x/2"},
            {"suite": "bmaas", "status": "failed", "run_url": "https://x/3"},
        ],
        "failures": [],
        "checklist": [
            {
                "id": "backend_qe",
                "label": "Backend QE validation",
                "state": "unsatisfied",
                "note": "did not pass: bmaas",
                "evidence": [],
            },
        ],
        "recommendation": {
            "value": "not_ready",
            "draft": True,
            "reasons": ["required suite bmaas did not pass"],
        },
    }
    rendered = release_report.render_comment(report)
    expected = (FIXTURES / "jira-comment.md").read_text()
    assert rendered == expected


def test_render_comment_flattens_newlines() -> None:
    report = {
        "release_candidate": {
            "id": "rc\nFAKE",
            "version": "1",
            "sha": "a" * 40,
            "tier": "full",
        },
        "suites": [],
        "failures": [],
        "checklist": [],
        "recommendation": {"value": "ready", "draft": True, "reasons": ["a\nb"]},
    }
    rendered = release_report.render_comment(report)
    assert "rc FAKE" in rendered
    assert "a b" in rendered
    assert "\nFAKE" not in rendered


def test_render_comment_handles_null_fields() -> None:
    report = {
        "release_candidate": {
            "id": "rc",
            "version": "1",
            "sha": "a" * 40,
            "tier": None,
        },
        "suites": [{"suite": "vmaas", "status": "passed", "run_url": None}],
        "failures": [],
        "checklist": [],
        "recommendation": {"value": "ready", "draft": True, "reasons": []},
    }
    rendered = release_report.render_comment(report)
    assert "tier unset" in rendered
    assert "None" not in rendered


def test_render_comment_rejects_unknown_state() -> None:
    report = {
        "release_candidate": {"id": "rc", "version": "1", "sha": "a" * 40},
        "suites": [],
        "failures": [],
        "checklist": [
            {"id": "x", "label": "X", "state": "weird", "note": "", "evidence": []}
        ],
        "recommendation": {"value": "ready", "draft": True, "reasons": []},
    }
    with pytest.raises(release_report.ReportError, match="unknown checklist state"):
        release_report.render_comment(report)


def test_render_comment_uses_recommendation_draft_flag() -> None:
    report = {
        "release_candidate": {"id": "rc", "version": "1", "sha": "a" * 40},
        "suites": [],
        "failures": [],
        "checklist": [],
        "recommendation": {"value": "ready", "draft": False, "reasons": []},
    }
    rendered = release_report.render_comment(report)
    assert "RECOMMENDATION: ready" in rendered
    assert "DRAFT:" not in rendered


def test_render_comment_escapes_markdown() -> None:
    report = {
        "release_candidate": {"id": "rc", "version": "1", "sha": "a" * 40},
        "suites": [],
        "failures": [],
        "checklist": [],
        "recommendation": {
            "value": "ready",
            "draft": True,
            "reasons": ["a | b <c> [d] `e`"],
        },
    }
    rendered = release_report.render_comment(report)
    assert "a \\| b &lt;c&gt; \\[d\\] \\`e\\`" in rendered


def test_render_comment_from_producer_output() -> None:
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    checklist = release_report.derive_checklist(_rc(), suites, [])
    report = {
        "release_candidate": {
            "id": "0.6.0-rc1",
            "version": "0.6.0",
            "sha": "a" * 40,
            "tier": "full",
        },
        "suites": [
            {"suite": item.suite, "status": item.status, "run_url": item.run_url}
            for item in suites
        ],
        "failures": [],
        "checklist": checklist,
        "recommendation": release_report.recommend(_rc(), suites, checklist, []),
    }
    rendered = release_report.render_comment(report)
    assert "[x] Backend QE validation" in rendered
    assert "[~] Blocking defects" in rendered
    assert "DRAFT: ready" in rendered


def test_collect_writes_runs(tmp_path: Path) -> None:
    out = tmp_path / "runs.json"
    release_report.collect(
        ["vmaas=success", "bmaas=failure"], "https://x/run", out
    )
    data = json.loads(out.read_text())
    assert data["runs"][0] == {
        "suite": "vmaas",
        "conclusion": "success",
        "run_url": "https://x/run",
    }


def test_collect_strips_whitespace(tmp_path: Path) -> None:
    out = tmp_path / "runs.json"
    release_report.collect([" vmaas = success "], "", out)
    data = json.loads(out.read_text())
    assert data["runs"][0]["suite"] == "vmaas"
    assert data["runs"][0]["conclusion"] == "success"


def test_collect_rejects_a_bad_suite_argument(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="name=conclusion"):
        release_report.collect(["vmaas"], "", tmp_path / "runs.json")


def test_collect_rejects_an_empty_suite_name(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="name=conclusion"):
        release_report.collect(["=success"], "", tmp_path / "runs.json")


def test_collect_rejects_an_unsupported_suite(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="unsupported suite: netris"):
        release_report.collect(["netris=success"], "", tmp_path / "runs.json")


def test_collect_rejects_an_unsupported_conclusion(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="unsupported conclusion: sucess"):
        release_report.collect(["vmaas=sucess"], "", tmp_path / "runs.json")


def test_collect_rejects_a_duplicate_suite(tmp_path: Path) -> None:
    with pytest.raises(release_report.ReportError, match="duplicate suite: vmaas"):
        release_report.collect(
            ["vmaas=success", "vmaas=failure"], "", tmp_path / "runs.json"
        )


def test_build_report_contains_every_section() -> None:
    rc = _rc()
    suites = [
        release_report.SuiteResult("vmaas", "passed", run_url="https://x/1"),
        release_report.SuiteResult("caas", "passed", run_url="https://x/2"),
        release_report.SuiteResult("bmaas", "passed", run_url="https://x/3"),
    ]
    report = release_report.build_report(rc, suites, [])
    assert report["schema_version"] == 1
    assert {"release_candidate", "suites", "failures", "checklist", "recommendation"} <= report.keys()
    assert report["suites"][0]["suite"] == "vmaas"


def test_main_builds_the_bundle(tmp_path: Path) -> None:
    rc_path = tmp_path / "rc.json"
    rc_path.write_text(json.dumps(_rc()))
    runs_path = tmp_path / "runs.json"
    runs_path.write_text(
        json.dumps(
            {
                "runs": [
                    {"suite": "vmaas", "conclusion": "success", "run_url": "https://x/1"},
                    {"suite": "caas", "conclusion": "success", "run_url": "https://x/2"},
                    {"suite": "bmaas", "conclusion": "failure", "run_url": "https://x/3"},
                ]
            }
        )
    )
    out = tmp_path / "out"
    code = release_report.main(
        ["build", "--rc", str(rc_path), "--runs", str(runs_path), "--out", str(out)]
    )
    assert code == 0
    report = json.loads((out / "release-report.json").read_text())
    assert report["recommendation"]["value"] == "not_ready"
    assert "DRAFT: not_ready" in (out / "jira-comment.md").read_text()


def test_main_returns_one_for_a_missing_file(
    tmp_path: Path, capsys: pytest.CaptureFixture[str]
) -> None:
    code = release_report.main(
        [
            "build",
            "--rc",
            str(tmp_path / "missing.json"),
            "--runs",
            str(tmp_path / "runs.json"),
            "--out",
            str(tmp_path / "out"),
        ]
    )
    assert code == 1
    assert capsys.readouterr().err.startswith("release-report:")


def test_main_rejects_a_scalar_failures_file(tmp_path: Path) -> None:
    rc_path = tmp_path / "rc.json"
    rc_path.write_text(json.dumps(_rc()))
    runs_path = tmp_path / "runs.json"
    runs_path.write_text(json.dumps({"runs": []}))
    failures_path = tmp_path / "failures.json"
    failures_path.write_text("5")
    code = release_report.main(
        [
            "build",
            "--rc",
            str(rc_path),
            "--runs",
            str(runs_path),
            "--failures",
            str(failures_path),
            "--out",
            str(tmp_path / "out"),
        ]
    )
    assert code == 1
