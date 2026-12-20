"""The flaky-test quarantine: the list, the Go gate, the pytest hook and their wiring in CI."""

from __future__ import annotations

import datetime
import http.client
import http.server
import importlib.util
import os
import re
import shutil
import subprocess
import sys
import textwrap
import threading
import warnings
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
GATE_PATH = ROOT / ".github" / "scripts" / "quarantine_gate.py"
_spec = importlib.util.spec_from_file_location("quarantine_gate_under_test", GATE_PATH)
assert _spec and _spec.loader
gate = importlib.util.module_from_spec(_spec)
sys.modules["quarantine_gate_under_test"] = gate
_spec.loader.exec_module(gate)

IT_SUITES = {"it-caas", "it-fulfillment-service", "it-osac-operator", "it-bare-metal-fulfillment-operator"}


def _entry(test: str, suite: str = "it-fulfillment-service", **extra: object) -> dict:
    return {"suite": suite, "test": test, "ticket": "OSAC-1", "owner": "team-a", "since": "2026-12-01", **extra}


def _entries(*tests: dict) -> list:
    return gate.parse_entries({"version": 1, "tests": list(tests)})


def _junit(*cases: tuple[str, str | None], reason: str = "", succeeded: bool = False) -> str:
    """A Ginkgo-shaped JUnit report; each case is (name, None | "failure" | "error")."""
    body = ""
    for name, outcome in cases:
        inner = f'<{outcome} message="boom" type="failed"></{outcome}>' if outcome else ""
        body += f'<testcase name="{name}" classname="Suite" status="x">{inner}</testcase>'
    return (
        '<?xml version="1.0"?><testsuites><testsuite name="Suite" tests="1">'
        f'<properties><property name="SuiteSucceeded" value="{str(succeeded).lower()}"></property>'
        f'<property name="SpecialSuiteFailureReason" value="{reason}"></property></properties>'
        f"{body}</testsuite></testsuites>"
    )


def _write(tmp_path: Path, xml: str, name: str = "report.xml") -> Path:
    path = tmp_path / name
    path.write_text(xml)
    return path


# --- the list -----------------------------------------------------------------------------------------------


@pytest.mark.parametrize(
    ("document", "message"),
    [
        ({"version": 2, "tests": []}, "version: 1"),
        ({"version": 1, "tests": "x"}, "must be a list"),
        ({"version": 1, "tests": [{"suite": "e2e"}]}, "missing"),
        ({"version": 1, "tests": [_entry("a", ticket="1234")]}, "OSAC-1234"),
        ({"version": 1, "tests": [_entry("a", since="12/01/2026")]}, "YYYY-MM-DD"),
        ({"version": 1, "tests": [_entry("a", extra=1)]}, "unknown keys"),
        ({"version": 1, "tests": [_entry("a"), _entry("a")]}, "repeats"),
    ],
)
def test_a_malformed_list_is_refused(document: dict, message: str) -> None:
    with pytest.raises(gate.QuarantineError, match=message):
        gate.parse_entries(document)


def test_an_entry_matches_a_name_with_or_without_the_node_type_and_labels() -> None:
    entry = _entries(_entry("Clusters create rejects a duplicate name"))[0]
    name = "[It] Clusters create rejects a duplicate name [area:core, billing]"
    assert entry.matches(gate.name_candidates(name))
    assert not entry.matches(gate.name_candidates("[It] Clusters create rejects a duplicate"))


def test_only_star_is_a_wildcard_so_brackets_in_a_test_id_match_literally() -> None:
    node = "tests/e2e/a.py::test_x[param-1]"
    assert _entries(_entry(node, suite="e2e"))[0].matches([node])
    assert _entries(_entry("tests/e2e/a.py::test_x[*]", suite="e2e"))[0].matches([node])
    assert not _entries(_entry("tests/e2e/a.py::test_x[param-2]", suite="e2e"))[0].matches([node])


# --- the verdict --------------------------------------------------------------------------------------------


def test_failures_that_are_all_quarantined_pass(tmp_path: Path) -> None:
    report = _write(tmp_path, _junit(("[It] Clusters flaky one", "failure"), ("[It] Clusters stable", None)))
    verdict = gate.evaluate([report], _entries(_entry("Clusters flaky one")), "it-fulfillment-service")
    assert verdict.passes and len(verdict.quarantined) == 1


def test_one_failure_outside_the_list_fails(tmp_path: Path) -> None:
    report = _write(tmp_path, _junit(("[It] flaky", "failure"), ("[It] real bug", "error")))
    verdict = gate.evaluate([report], _entries(_entry("flaky")), "it-fulfillment-service")
    assert not verdict.passes and "real bug" in verdict.problems[0]


def test_an_entry_of_another_suite_does_not_apply(tmp_path: Path) -> None:
    report = _write(tmp_path, _junit(("[It] flaky", "failure")))
    assert not gate.evaluate([report], _entries(_entry("flaky", suite="it-caas")), "it-fulfillment-service").passes


@pytest.mark.parametrize("node", ["BeforeSuite", "SynchronizedBeforeSuite", "AfterSuite", "ReportAfterSuite"])
def test_a_failed_setup_or_teardown_node_is_never_quarantined(tmp_path: Path, node: str) -> None:
    report = _write(tmp_path, _junit((f"[{node}]", "failure"), ("[It] flaky", "failure")))
    assert not gate.evaluate([report], _entries(_entry("flaky"), _entry(f"[{node}]")), "it-fulfillment-service").passes


def test_a_suite_level_failure_is_never_quarantined(tmp_path: Path) -> None:
    report = _write(tmp_path, _junit(("[It] flaky", "failure"), reason="Suite Timeout Elapsed"))
    verdict = gate.evaluate([report], _entries(_entry("flaky")), "it-fulfillment-service")
    assert not verdict.passes and "Suite Timeout" in verdict.problems[0]


def test_a_failed_suite_without_a_failed_spec_fails(tmp_path: Path) -> None:
    report = _write(tmp_path, _junit(("[It] fine", None)))
    assert not gate.evaluate([report], _entries(_entry("flaky")), "it-fulfillment-service").passes


def test_an_unreadable_report_fails(tmp_path: Path) -> None:
    report = _write(tmp_path, "<testsuites><testsuite")
    assert not gate.evaluate([report], _entries(_entry("flaky")), "it-fulfillment-service").passes


# --- the command --------------------------------------------------------------------------------------------

LIST = textwrap.dedent(
    """\
    version: 1
    tests:
      - suite: it-caas
        test: "flaky *"
        ticket: OSAC-7
        owner: team-caas
        since: 2026-12-01
    """
)


FAIL_LINE = "--- FAIL: TestSuite (0.00s)\n"
ONE_SUITE = FAIL_LINE + "Ginkgo ran 1 suite in 1s\n"


@pytest.fixture(autouse=True)
def _no_ci_summary(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("GITHUB_STEP_SUMMARY", raising=False)


def _program(report: Path, xml: str | None, exit_code: int, printed: str) -> list[str]:
    write = f"pathlib.Path({str(report)!r}).write_text({xml!r}); " if xml is not None else ""
    return [sys.executable, "-c", f"import pathlib, sys; {write}sys.stdout.write({printed!r}); sys.exit({exit_code})"]


def _run_gate(tmp_path: Path, xml: str | None, exit_code: int, monkeypatch: pytest.MonkeyPatch, *, listing: str = LIST,
              off: bool = False, printed: str = ONE_SUITE, extra: tuple[str, ...] = ()) -> int:
    report = tmp_path / "junit.xml"
    listfile = tmp_path / "quarantine.yml"
    listfile.write_text(listing)
    monkeypatch.setenv("OSAC_QUARANTINE", "off" if off else "on")
    command = [*_program(report, xml, exit_code, printed), f"--junit-report={report}", *extra]
    return gate.main(["--suite", "it-caas", "--list", str(listfile), "--", *command])


def test_a_green_command_is_left_alone(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    assert _run_gate(tmp_path, _junit(("[It] ok", None), succeeded=True), 0, monkeypatch) == 0


def test_a_command_failing_only_on_quarantined_specs_passes_and_is_summarised(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    summary = tmp_path / "summary.md"
    monkeypatch.setenv("GITHUB_STEP_SUMMARY", str(summary))
    code = _run_gate(tmp_path, _junit(("[It] flaky one", "failure")), 1, monkeypatch)
    assert code == 0
    assert "flaky one" in summary.read_text() and "OSAC-7" in summary.read_text()
    assert "Quarantined failures" in capsys.readouterr().out


def test_the_exit_code_is_kept_when_a_failure_is_not_quarantined(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    assert _run_gate(tmp_path, _junit(("[It] real", "failure")), 3, monkeypatch) == 3


def test_a_command_that_fails_after_a_green_report_keeps_its_exit_code(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Ginkgo passed, but something else in the command failed (a timeout kill, a wrapper): not a test flake."""
    assert _run_gate(tmp_path, _junit(("[It] ok", None), succeeded=True), 124, monkeypatch) == 124


def test_the_exit_code_is_kept_without_a_report(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    assert _run_gate(tmp_path, None, 1, monkeypatch) == 1


def test_a_report_older_than_the_command_is_not_trusted(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    report = tmp_path / "junit.xml"
    report.write_text(_junit(("[It] flaky one", "failure")))
    old = report.stat().st_mtime - 3600
    os.utime(report, (old, old))
    listfile = tmp_path / "quarantine.yml"
    listfile.write_text(LIST)
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    code = gate.main(["--suite", "it-caas", "--list", str(listfile), "--", *_program(report, None, 1, ONE_SUITE), f"--junit-report={report}"])
    assert code == 1


def test_a_malformed_list_keeps_the_exit_code(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    assert _run_gate(tmp_path, _junit(("[It] flaky one", "failure")), 1, monkeypatch, listing="version: 9\n") == 1


def test_quarantine_off_is_a_plain_pass_through(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    assert _run_gate(tmp_path, _junit(("[It] flaky one", "failure")), 1, monkeypatch, off=True) == 1


def test_the_report_path_is_read_from_the_command() -> None:
    assert gate.report_paths(["ginkgo", "run", "--junit-report=/a/b.xml"]) == [Path("/a/b.xml")]
    assert gate.report_paths(["ginkgo", "--output-dir", "/out", "--junit-report", "r.xml"]) == [Path("/out/r.xml")]
    assert gate.report_paths(["ginkgo", "run"]) == []


# --- what Ginkgo says about the whole run ---------------------------------------------------------------------

FLAKY = _junit(("[It] flaky one", "failure"))


def _failed_block(*suites: tuple[str, str]) -> str:
    return "There were failures detected in the following suites:\n" + "".join(f"  {n} {p}\n" for n, p in suites) + "\n"


def _in(tmp_path: Path, package: str, xml: str = FLAKY) -> str:
    """The report of a suite in `package` (relative to the run directory, which is tmp_path)."""
    return xml.replace("<testsuite ", f'<testsuite package="{tmp_path / package}" ')


def _recursive(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, xml: str, printed: str) -> int:
    monkeypatch.chdir(tmp_path)
    return _run_gate(tmp_path, xml, 1, monkeypatch, printed=printed, extra=("-r", "--keep-going"))


def test_a_plain_go_package_failing_next_to_a_quarantined_spec_is_not_hidden(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The plain package has no JUnit entry; only Ginkgo's own list of failed suites shows it."""
    printed = FAIL_LINE + "Ginkgo ran 2 suites in 1s\n\n" + _failed_block(("gk", "./gk"), ("plain", "./plain"))
    assert _recursive(tmp_path, monkeypatch, _in(tmp_path, "gk"), printed) == 1


def test_several_suites_that_failed_only_on_quarantined_specs_pass(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    printed = FAIL_LINE + "Ginkgo ran 2 suites in 1s\n\n" + _failed_block(("gk", "./gk"))
    assert _recursive(tmp_path, monkeypatch, _in(tmp_path, "gk"), printed) == 0


def test_a_compilation_failure_listed_after_a_quarantined_suite_is_not_dropped(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Ginkgo prints a suite that did not build as a third-column annotated row."""
    printed = (
        "Ginkgo ran 2 suites in 1s\n\nThere were failures detected in the following suites:\n"
        "  gk ./gk\n  broken ./broken [Compilation failure]\n\nTest Suite Failed\n"
    )
    assert _recursive(tmp_path, monkeypatch, _in(tmp_path, "gk"), printed) == 1
    summary = gate.parse_summary(printed)
    assert summary.failed == ("./gk", "./broken") and summary.uncompiled == ("./broken",)


def test_suites_are_matched_by_whole_path_not_by_suffix(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """A quarantined failure in bar/foo must not vouch for a plain failure in foo."""
    printed = "Ginkgo ran 2 suites in 1s\n\n" + _failed_block(("foo", "./foo"), ("foo", "./bar/foo"))
    assert _recursive(tmp_path, monkeypatch, _in(tmp_path, "bar/foo"), printed) == 1


def test_the_root_package_is_judged_like_any_other(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """`ginkgo run -r .` lists a failed root package as `.`; it needs a failed spec in a report of its own."""
    printed = FAIL_LINE + "Ginkgo ran 2 suites in 1s\n\n" + _failed_block(("root", "."), ("gk", "./gk"))
    assert _recursive(tmp_path, monkeypatch, _in(tmp_path, "gk"), printed) == 1
    only_root = FAIL_LINE + "Ginkgo ran 1 suite in 1s\n\n" + _failed_block(("root", "."))
    assert _recursive(tmp_path, monkeypatch, _in(tmp_path, "."), only_root) == 0


def test_a_run_with_focused_specs_is_not_trusted(tmp_path: Path) -> None:
    focused = _junit(("[It] flaky", "failure")).replace(
        "<properties>", '<properties><property name="SuiteHasProgrammaticFocus" value="true"></property>'
    )
    verdict = gate.evaluate([_write(tmp_path, focused, "focused.xml")], _entries(_entry("flaky")), "it-fulfillment-service")
    assert not verdict.passes and "focused" in verdict.problems[0]


@pytest.mark.parametrize("kind", ["timedout", "interrupted", "aborted"])
def test_a_spec_that_timed_out_was_interrupted_or_aborted_is_never_quarantined(tmp_path: Path, kind: str) -> None:
    xml = _junit(("[It] flaky", "failure")).replace('type="failed"', f'type="{kind}"')
    verdict = gate.evaluate([_write(tmp_path, xml)], _entries(_entry("flaky")), "it-fulfillment-service")
    assert not verdict.passes and kind in verdict.problems[0]


def test_a_panicked_spec_can_be_quarantined(tmp_path: Path) -> None:
    xml = _junit(("[It] flaky", "error")).replace('type="failed"', 'type="panicked"')
    assert gate.evaluate([_write(tmp_path, xml)], _entries(_entry("flaky")), "it-fulfillment-service").passes


def test_a_recursive_run_without_keep_going_is_not_trusted(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """Without --keep-going Ginkgo stops at the first failing suite and the rest never runs."""
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, extra=("-r",)) == 1


def test_a_run_that_never_printed_the_ginkgo_summary_is_not_trusted(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed="") == 1


def test_several_suites_without_a_list_of_the_failed_ones_are_not_trusted(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed="Ginkgo ran 3 suites in 1s\n", extra=("-r", "--keep-going")) == 1


def test_the_summary_is_read_through_colour_codes() -> None:
    text = "\x1b[1mGinkgo ran 3 suites in 1s\x1b[0m\n\nThere were failures detected in the following suites:\n  gk ./gk\n plain ./plain\n\nTest Suite Failed\n"
    summary = gate.parse_summary(text)
    assert summary.suites == 3 and summary.failed == ("./gk", "./plain")


# --- a plain Go test in the package of a Ginkgo suite -----------------------------------------------------------


def test_a_plain_go_test_failing_in_the_package_of_a_quarantined_spec_is_not_hidden(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The package has a Ginkgo suite whose spec is quarantined and a plain TestX that fails: two `--- FAIL:` lines,
    one failing suite in the report, and the plain failure leaves no trace in the JUnit file."""
    printed = FAIL_LINE + "--- FAIL: TestPlainInSamePackage (0.00s)\nGinkgo ran 1 suite in 1s\n"
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed=printed) == 1


def test_a_plain_test_with_failing_subtests_is_not_hidden(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    printed = FAIL_LINE + "--- FAIL: TestPlainSub (0.00s)\n    --- FAIL: TestPlainSub/a (0.00s)\nGinkgo ran 1 suite in 1s\n"
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed=printed) == 1


def test_a_serial_run_that_printed_no_go_test_failure_is_not_trusted(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """A failing Ginkgo suite always prints its `--- FAIL:` line; its absence means the output is not what we read."""
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed="Ginkgo ran 1 suite in 1s\n") == 1


def test_a_parallel_run_prints_no_go_test_failure_and_is_judged_by_its_report(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    printed = "Running in parallel across 2 processes\nGinkgo ran 1 suite in 1s\n"
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed=printed) == 0
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed=printed + FAIL_LINE) == 1


def test_a_succinct_parallel_run_is_recognised_as_parallel(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """With --succinct Ginkgo does not print "Running in parallel", only `- N procs` at the end of the suite line."""
    succinct = "[1797538664] Toy suite - 5/5 specs - 2 procs \u2022\nGinkgo ran 1 suite in 1s\n"
    assert gate.parse_summary(succinct).parallel
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed=succinct) == 0
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch, printed=succinct + FAIL_LINE) == 1


def test_a_serial_succinct_or_verbose_run_is_not_taken_for_a_parallel_one() -> None:
    assert not gate.parse_summary("[1797538665] Toy suite - 5/5 specs \nGinkgo ran 1 suite in 1s\n").parallel
    assert not gate.parse_summary("[1] Clusters - 2 procedures are slow - 3 specs\nGinkgo ran 1 suite\n").parallel


def test_the_go_test_failures_are_counted_through_colour_codes() -> None:
    text = "\x1b[1m--- FAIL: TestA (0.00s)\x1b[0m\n--- FAIL: TestB (0.00s)\n    --- FAIL: TestB/x (0.00s)\nGinkgo ran 1 suite in 1s\n"
    assert gate.parse_summary(text).failed_tests == 2
    assert not gate.parse_summary(text).parallel


# --- a list that is broken in ways YAML allows ------------------------------------------------------------------


def test_a_repeated_key_in_one_entry_is_refused_not_silently_overridden() -> None:
    """`test: narrow` then `test: "*"` would quarantine every spec of the suite if the last one won."""
    text = "version: 1\ntests:\n  - suite: e2e\n    test: narrow\n    test: '*'\n    ticket: OSAC-1\n    owner: a\n    since: 2026-12-01\n"
    with pytest.raises(gate.QuarantineError, match="twice"):
        gate.parse_entries(gate._load_yaml(text))


@pytest.mark.skipif(shutil.which("yq") is None, reason="yq is not installed")
def test_a_repeated_key_is_refused_by_the_yq_path_too(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setitem(sys.modules, "yaml", None)
    text = "version: 1\ntests:\n  - suite: e2e\n    test: narrow\n    test: '*'\n"
    with pytest.raises(gate.QuarantineError, match="twice"):
        gate._load_yaml(text)


def test_a_yaml_merge_key_is_accepted_and_an_explicit_key_overrides_it() -> None:
    """`<<: *anchor` is plain YAML; the strict loader must not mistake it for a repeated key."""
    text = (
        "version: 1\nbase: &b {suite: e2e, ticket: OSAC-1, owner: a, since: 2026-12-01}\ntests:\n"
        "  - {<<: *b, test: x}\n  - {<<: *b, test: y, owner: override}\n"
    )
    entries = gate.parse_entries(gate._load_yaml(text))
    assert [(e.test, e.owner) for e in entries] == [("x", "a"), ("y", "override")]


@pytest.mark.parametrize(
    "tests",
    [
        "  - {<<: {test: narrow, test: '*'}, suite: e2e}\n",
        "  - {<<: [{owner: a}, {owner: b, owner: c}], suite: e2e}\n",
        "  - {<<: &x {test: narrow, test: '*'}, suite: e2e}\n  - {<<: *x, suite: e2e2}\n",
        "  - {<<: {<<: {test: narrow, test: '*'}}, suite: e2e}\n",
    ],
)
def test_a_repeated_key_inside_a_merge_source_is_refused(tests: str) -> None:
    """The merge source is flattened into the entry, so a repeated key in it would silently keep the last value."""
    with pytest.raises(gate.QuarantineError, match="twice"):
        gate._load_yaml("version: 1\ntests:\n" + tests)


def test_a_second_merge_key_in_one_mapping_is_refused() -> None:
    """PyYAML merges both and the later source silently replaces the earlier: test narrow became test star."""
    text = "version: 1\ntests:\n  - <<: {test: narrow, suite: e2e}\n    <<: {test: '*'}\n"
    with pytest.raises(gate.QuarantineError, match="merge key"):
        gate._load_yaml(text)
    one_key = "version: 1\nbase: &b {test: narrow}\ntests:\n  - <<: [*b, {suite: e2e}]\n    test: '*'\n"
    assert gate._load_yaml(one_key)["tests"][0] == {"test": "*", "suite": "e2e"}


def test_a_merge_source_that_merges_another_and_is_reused_with_overrides_is_accepted() -> None:
    """Merged pairs are not explicit keys: owner is set by the base, overridden by the middle one, then by the entry."""
    text = (
        "version: 1\nbase: &a {suite: e2e, ticket: OSAC-1, owner: x, since: 2026-12-01}\n"
        "middle: &b {<<: *a, owner: y}\ntests:\n  - {<<: *b, test: p}\n  - {<<: *b, owner: z, test: q}\n"
        # Sources of a sequence that do not share a key: which of two conflicting sources wins depends on the PyYAML version.
        "  - {<<: [*a, {reason: ra}], test: r}\n  - {<<: [*b, {reason: rb}], test: s}\n"
    )
    entries = gate.parse_entries(gate._load_yaml(text))
    assert [(e.test, e.owner) for e in entries] == [("p", "y"), ("q", "z"), ("r", "x"), ("s", "y")]


def test_a_repeated_explicit_key_next_to_a_merge_key_is_still_refused() -> None:
    text = "version: 1\nbase: &b {suite: e2e}\ntests:\n  - {<<: *b, test: x, test: y}\n"
    with pytest.raises(gate.QuarantineError, match="twice"):
        gate._load_yaml(text)


def test_an_impossible_date_is_a_quarantine_error_not_a_crash() -> None:
    text = "version: 1\ntests:\n  - {suite: e2e, test: a, ticket: OSAC-1, owner: t, since: 2026-13-01}\n"
    with pytest.raises(gate.QuarantineError):
        gate._load_yaml(text)


def test_a_non_string_key_is_a_quarantine_error_not_a_crash() -> None:
    with pytest.raises(gate.QuarantineError, match="unknown keys"):
        gate.parse_entries({"version": 1, "tests": [{123: "x", "suite": "e2e"}]})


def test_a_truncated_response_is_retried_and_then_refused(monkeypatch: pytest.MonkeyPatch) -> None:
    calls = []

    def truncated(*args: object, **kwargs: object) -> None:
        calls.append(1)
        raise http.client.IncompleteRead(b"par")

    monkeypatch.setattr(gate.urllib.request, "urlopen", truncated)
    with pytest.raises(gate.QuarantineError, match="cannot fetch"):
        gate.read_source("https://example.invalid/q.yml", attempts=3, pause=0)
    assert len(calls) == 3


def test_the_gate_keeps_the_exit_code_when_the_list_breaks_in_an_unexpected_way(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    def explode(*args: object, **kwargs: object) -> list:
        raise RuntimeError("unexpected")

    monkeypatch.setattr(gate, "load_entries", explode)
    assert _run_gate(tmp_path, FLAKY, 1, monkeypatch) == 1


def test_the_e2e_hook_warns_instead_of_stopping_on_an_unexpected_error(monkeypatch: pytest.MonkeyPatch) -> None:
    module = _e2e_module()

    def explode(*args: object, **kwargs: object) -> list:
        raise ValueError("not a QuarantineError")

    monkeypatch.setattr(module._gate(), "load_entries", explode)
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    with pytest.warns(UserWarning, match="no test is quarantined"):
        assert module.apply([_Item("a")], "unused") == []


# --- the pytest hook ----------------------------------------------------------------------------------------


class _Item:
    def __init__(self, nodeid: str) -> None:
        self.nodeid = nodeid
        self.markers: list = []

    def add_marker(self, marker: object) -> None:
        self.markers.append(marker)


def _e2e_module():
    spec = importlib.util.spec_from_file_location("e2e_quarantine_under_test", ROOT / "tests" / "e2e" / "core" / "quarantine.py")
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_listed_e2e_tests_become_non_strict_expected_failures(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    listing = tmp_path / "quarantine.yml"
    listing.write_text(
        "version: 1\ntests:\n"
        "  - {suite: e2e, test: 'tests/e2e/a.py::test_flaky[*]', ticket: OSAC-5, owner: t, since: 2026-12-01}\n"
        "  - {suite: it-caas, test: 'tests/e2e/a.py::test_other', ticket: OSAC-6, owner: t, since: 2026-12-01}\n"
    )
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    flaky, stable, other = _Item("tests/e2e/a.py::test_flaky[x]"), _Item("tests/e2e/a.py::test_stable"), _Item("tests/e2e/a.py::test_other")
    marked = _e2e_module().apply([flaky, stable, other], listing)
    assert marked == [flaky] and stable.markers == [] and other.markers == []
    marker = flaky.markers[0]
    assert marker.name == "xfail" and marker.kwargs["strict"] is False and "OSAC-5" in marker.kwargs["reason"]


def test_a_copy_of_the_tests_without_the_gate_script_quarantines_nothing(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    listing = tmp_path / "quarantine.yml"
    listing.write_text("version: 1\ntests:\n  - {suite: e2e, test: 'a', ticket: OSAC-5, owner: t, since: 2026-12-01}\n")
    module = _e2e_module()
    monkeypatch.setattr(module, "GATE", tmp_path / "no-such-script.py")
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    # The overlay of osac-test-infra copies tests/ only. A list that excuses a test then does nothing, and without a
    # line in the log nothing says why the run failed: the warning is that line.
    with pytest.warns(UserWarning, match=r"no-such-script\.py is missing: no test is quarantined"):
        assert module.apply([_Item("a")], listing) == []
    monkeypatch.setenv("OSAC_QUARANTINE", "off")  # turned off on purpose (flake detection): nothing to say
    with warnings.catch_warnings():
        warnings.simplefilter("error")
        assert module.apply([_Item("a")], listing) == []


def test_an_xfail_test_also_hides_fixture_errors_which_the_docs_say(tmp_path: Path) -> None:
    """Why CI.md says set-up and tear-down errors of a quarantined E2E test are ignored too."""
    (tmp_path / "test_x.py").write_text(
        "import pytest\n\n@pytest.fixture\ndef broken_teardown():\n    yield\n    raise RuntimeError('teardown')\n\n"
        "@pytest.fixture\ndef broken_setup():\n    raise RuntimeError('setup')\n\n"
        "@pytest.mark.xfail(strict=False)\ndef test_a(broken_teardown):\n    pass\n\n"
        "@pytest.mark.xfail(strict=False)\ndef test_b(broken_setup):\n    pass\n"
    )
    done = subprocess.run(
        [sys.executable, "-m", "pytest", "-p", "no:cacheprovider", "-o", "addopts=", "-q", str(tmp_path / "test_x.py")],
        capture_output=True, text=True, cwd=tmp_path, check=False,
    )
    assert done.returncode == 0 and "2 xfailed" in done.stdout, done.stdout


def test_e2e_quarantine_off_and_missing_list_do_nothing(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    listing = tmp_path / "quarantine.yml"
    listing.write_text("version: 1\ntests:\n  - {suite: e2e, test: 'a', ticket: OSAC-5, owner: t, since: 2026-12-01}\n")
    module = _e2e_module()
    monkeypatch.setenv("OSAC_QUARANTINE", "off")
    assert module.apply([_Item("a")], listing) == []
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    with pytest.warns(UserWarning, match="no test is quarantined"):
        assert module.apply([_Item("a")], tmp_path / "absent.yml") == []


# --- the wiring ---------------------------------------------------------------------------------------------


def test_every_ginkgo_phase_of_the_integration_suites_goes_through_the_gate_variable() -> None:
    for path in ("osac-installer/Makefile", "tests/integration/caas/Makefile"):
        text = (ROOT / path).read_text()
        assert re.search(r"^GINKGO \?= ginkgo$", text, re.M), path
    installer = (ROOT / "osac-installer/Makefile").read_text()
    bare = [line for line in installer.splitlines() if re.search(r"(^|[\s;&])ginkgo run", line) and not line.lstrip().startswith("#")]
    assert bare == [], "integration phases must use $(GINKGO) so the quarantine gate can wrap them"


def test_the_workflow_wraps_each_integration_suite_in_the_gate_and_flake_detection_turns_it_off() -> None:
    workflow = yaml.safe_load((ROOT / ".github/workflows/tests.yml").read_text())
    job = workflow["jobs"]["run"]
    assert job["env"]["OSAC_QUARANTINE"] == "${{ github.workflow == 'Flake detection' && 'off' || 'on' }}"
    assert yaml.safe_load((ROOT / ".github/workflows/flake-detection.yml").read_text())["name"] == "Flake detection"
    suites = set()
    for step in job["steps"]:
        wrapped = (step.get("env") or {}).get("GINKGO")
        if wrapped:
            match = re.search(r"--suite (\S+) -- ginkgo", wrapped)
            assert match and "QUARANTINE_GATE" in wrapped, wrapped
            suites.add(match.group(1))
    assert suites == IT_SUITES


def test_the_go_unit_step_runs_through_the_gate_with_keep_going() -> None:
    workflow = yaml.safe_load((ROOT / ".github/workflows/tests.yml").read_text())
    step = next(s for s in workflow["jobs"]["run"]["steps"] if "go-unit" in str(s.get("if", "")) and "COMMAND" in str(s.get("env", "")))
    assert "quarantine_gate.py" in step["run"] and "--keep-going" in step["run"] and "--junit-report" in step["run"]


@pytest.mark.parametrize(
    ("workflow", "module"),
    [
        (".github/workflows/build-image.yaml", "osac-operator"),
        (".github/workflows/build-bmf-image.yaml", "bare-metal-fulfillment-operator"),
    ],
)
def test_the_operator_unit_tests_run_through_ginkgo_and_the_gate(workflow: str, module: str) -> None:
    job = yaml.safe_load((ROOT / workflow).read_text())["jobs"]["test"]
    step = next(s for s in job["steps"] if s.get("name") == "Run unit tests")
    command = step["env"]["GO_TEST"]
    assert "quarantine_gate.py" in command and f"--suite go-unit:{module} --" in command
    assert "ginkgo run -r --keep-going" in command and "--skip-package=test/integration" in command
    assert "--junit-report=" in command
    assert step["run"] == 'make test GO_TEST="${GO_TEST}"'
    assert any(s.get("name") == "Install ginkgo" for s in job["steps"])
    makefile = (ROOT / module / "Makefile").read_text()
    assert re.search(r"^GO_TEST \?= go test ", makefile, re.M), "the default unit-test command is unchanged"
    assert re.search(r"^\t.*\$\(GO_TEST\)$", makefile, re.M)


@pytest.mark.skipif(shutil.which("yq") is None, reason="yq is not installed")
def test_the_list_is_read_with_yq_when_pyyaml_is_missing(monkeypatch: pytest.MonkeyPatch) -> None:
    """CI runners may have no PyYAML for the system python3; the gate then falls back to yq."""
    monkeypatch.setitem(sys.modules, "yaml", None)
    assert gate._load_yaml(LIST)["tests"][0]["suite"] == "it-caas"
    assert gate.parse_entries(gate._load_yaml(LIST))[0].ticket == "OSAC-7"


# --- where the list comes from ----------------------------------------------------------------------------------


@pytest.fixture
def served_list(tmp_path: Path):
    """Serve a quarantine list over http on a loopback port; the handler's `state` can fail or change the response."""
    state = {"body": LIST.encode(), "status": 200, "hits": 0}

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self) -> None:  # noqa: N802
            state["hits"] += 1
            self.send_response(state["status"])
            self.end_headers()
            self.wfile.write(state["body"])

        def log_message(self, *args: object) -> None:
            pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True).start()
    state["url"] = f"http://127.0.0.1:{server.server_port}/quarantine.yml"
    yield state
    server.shutdown()
    server.server_close()


def test_the_default_source_is_the_main_branch_of_osac_test_infra() -> None:
    assert gate.DEFAULT_SOURCE == (
        "https://raw.githubusercontent.com/osac-project/osac-test-infra/main/quarantine/quarantine.yml"
    )
    assert gate.list_source(None) == gate.DEFAULT_SOURCE or os.environ.get("OSAC_QUARANTINE_LIST")


def test_the_list_source_can_be_replaced_by_the_argument_or_the_environment(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OSAC_QUARANTINE_LIST", raising=False)
    assert gate.list_source(None) == gate.DEFAULT_SOURCE
    monkeypatch.setenv("OSAC_QUARANTINE_LIST", "/etc/list.yml")
    assert gate.list_source(None) == "/etc/list.yml"
    assert gate.list_source("/other.yml") == "/other.yml"


def test_the_list_is_fetched_over_http_and_parsed(served_list: dict) -> None:
    entries = gate.load_entries(served_list["url"])
    assert [(e.suite, e.ticket) for e in entries] == [("it-caas", "OSAC-7")]


def test_a_fetch_that_keeps_failing_is_retried_and_then_refused(served_list: dict, monkeypatch: pytest.MonkeyPatch) -> None:
    served_list["status"] = 503
    monkeypatch.setattr(gate, "FETCH_PAUSE", 0)
    with pytest.raises(gate.QuarantineError, match="cannot fetch"):
        gate.read_source(served_list["url"], attempts=3, pause=0)
    assert served_list["hits"] == 3


def test_plain_http_is_refused_except_for_loopback() -> None:
    with pytest.raises(gate.QuarantineError, match="https"):
        gate.read_source("http://example.com/quarantine.yml", attempts=1, pause=0)


def test_an_oversized_list_is_refused(served_list: dict) -> None:
    served_list["body"] = b"#" * (gate.MAX_LIST_BYTES + 10)
    with pytest.raises(gate.QuarantineError, match="larger than"):
        gate.read_source(served_list["url"], attempts=1, pause=0)


def test_the_gate_fetches_the_list_only_when_the_command_failed(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, served_list: dict
) -> None:
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    monkeypatch.setenv("OSAC_QUARANTINE_LIST", served_list["url"])
    report = tmp_path / "junit.xml"
    green = [*_program(report, _junit(("[It] ok", None), succeeded=True), 0, ONE_SUITE), f"--junit-report={report}"]
    assert gate.main(["--suite", "it-caas", "--", *green]) == 0
    assert served_list["hits"] == 0
    red = [*_program(report, _junit(("[It] flaky one", "failure")), 1, ONE_SUITE), f"--junit-report={report}"]
    assert gate.main(["--suite", "it-caas", "--", *red]) == 0
    assert served_list["hits"] == 1


def test_a_list_that_cannot_be_fetched_quarantines_nothing(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, served_list: dict) -> None:
    served_list["status"] = 500
    monkeypatch.setattr(gate, "FETCH_PAUSE", 0)
    monkeypatch.setattr(gate, "FETCH_ATTEMPTS", 1)
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    monkeypatch.setenv("OSAC_QUARANTINE_LIST", served_list["url"])
    report = tmp_path / "junit.xml"
    red = [*_program(report, _junit(("[It] flaky one", "failure")), 1, ONE_SUITE), f"--junit-report={report}"]
    assert gate.main(["--suite", "it-caas", "--", *red]) == 1


def test_a_list_that_does_not_validate_quarantines_nothing(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, served_list: dict) -> None:
    served_list["body"] = b"version: 1\ntests:\n  - {suite: it-caas, test: 'flaky *', ticket: nope, owner: a, since: 2026-12-01}\n"
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    monkeypatch.setenv("OSAC_QUARANTINE_LIST", served_list["url"])
    report = tmp_path / "junit.xml"
    red = [*_program(report, _junit(("[It] flaky one", "failure")), 1, ONE_SUITE), f"--junit-report={report}"]
    assert gate.main(["--suite", "it-caas", "--", *red]) == 1


def test_the_e2e_hook_warns_and_quarantines_nothing_when_the_list_is_unavailable(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, served_list: dict
) -> None:
    served_list["status"] = 500
    module = _e2e_module()
    monkeypatch.setattr(module._gate(), "FETCH_PAUSE", 0)
    monkeypatch.setattr(module._gate(), "FETCH_ATTEMPTS", 1)
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    with pytest.warns(UserWarning, match="no test is quarantined"):
        assert module.apply([_Item("a")], served_list["url"]) == []


def test_the_e2e_hook_fetches_the_list_too(served_list: dict, monkeypatch: pytest.MonkeyPatch) -> None:
    served_list["body"] = b"version: 1\ntests:\n  - {suite: e2e, test: 'a', ticket: OSAC-5, owner: t, since: 2026-12-01}\n"
    monkeypatch.setenv("OSAC_QUARANTINE", "on")
    item = _Item("a")
    assert _e2e_module().apply([item], served_list["url"]) == [item]


def test_the_summary_says_where_the_list_came_from(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]) -> None:
    code = _run_gate(tmp_path, _junit(("[It] flaky one", "failure")), 1, monkeypatch)
    assert code == 0
    assert "List: " in capsys.readouterr().out
