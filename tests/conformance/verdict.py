"""Apply conformance result rules and named checks."""

from __future__ import annotations

from collections.abc import Sequence
from pathlib import Path

from tests.conformance.model import (
    Check,
    CheckResult,
    Classification,
    ObjectRecord,
    Plan,
    ProfileResult,
    Report,
    Result,
    TestOutcome,
    Verdict,
)


def _plural(count: int, singular: str, plural: str | None = None) -> str:
    return singular if count == 1 else (plural or singular + "s")


def _summary(items: Sequence[str], limit: int = 5, separator: str = ", ") -> str:
    shown = list(items[:limit])
    text = separator.join(shown)
    if len(items) > limit:
        text += f"{separator}and {len(items) - limit} more"
    return text


def _outcome_for(plan: Plan, by_id: dict[str, TestOutcome], test_id: str) -> TestOutcome:
    outcome = by_id.get(test_id)
    if outcome is not None:
        return outcome
    identity = next(test for test in plan.tests if test.id == test_id)
    return TestOutcome(identity, Result.SKIP, 0.0, "did not run", Path())


def _leftover_ref(record: ObjectRecord) -> str:
    identifier = record.api_id or record.record_id
    return f"{record.object}/{identifier}"


def evaluate(
    plan: Plan,
    outcomes: Sequence[TestOutcome],
    profiles: Sequence[ProfileResult],
    leftovers: Sequence[ObjectRecord],
    *,
    osac_release: str,
    suite_image_digest: str,
    release_check_skipped: bool = False,
) -> Report:
    by_id = {outcome.identity.id: outcome for outcome in outcomes}
    tests = tuple(_outcome_for(plan, by_id, test.id) for test in plan.tests)

    blocking = [outcome for outcome in tests if outcome.identity.classification is Classification.BLOCKING]
    failed_blocking = [outcome.identity.id for outcome in blocking if outcome.result is not Result.PASS]
    # A plan with no blocking tests has nothing that can fail the check.
    blocking_pass = not failed_blocking
    if not blocking:
        blocking_message = "no blocking tests in the plan"
    elif failed_blocking:
        blocking_message = (
            f"{len(failed_blocking)} blocking {_plural(len(failed_blocking), 'test')} "
            f"failed: {_summary(failed_blocking)}"
        )
    else:
        blocking_message = f"{len(blocking)} blocking {_plural(len(blocking), 'test')} passed"

    if leftovers:
        refs = [_leftover_ref(item) for item in leftovers]
        leftovers_message = f"{len(leftovers)} {_plural(len(leftovers), 'leftover')}: {_summary(refs)}"
    else:
        leftovers_message = "no leftovers"

    complete_message = (
        f"plan contained all {len(plan.tests)} selected {_plural(len(plan.tests), 'test')}"
        if plan.complete
        else "the plan is a focused subset and is not a conformance verdict"
    )

    checks = [
        Check(
            id="all-blocking-tests-pass",
            name="every selected blocking test passed",
            rule="every blocking test in the plan has result pass",
            remedy="see the failed tests and their evidence",
            result=CheckResult.PASS if blocking_pass else CheckResult.FAIL,
            message=blocking_message,
        ),
        Check(
            id="no-leftovers",
            name="nothing was left behind",
            rule="leftovers is empty",
            remedy="delete each leftover",
            result=CheckResult.PASS if not leftovers else CheckResult.FAIL,
            message=leftovers_message,
        ),
        Check(
            id="complete-plan",
            name="the plan was complete",
            rule="complete is true",
            remedy="run without --plan, or use the full plan that osac-conformance list prints",
            result=CheckResult.PASS if plan.complete else CheckResult.FAIL,
            message=complete_message,
        ),
    ]
    if release_check_skipped:
        overall = Verdict.UNVERIFIED
    elif all(check.result is CheckResult.PASS for check in checks):
        overall = Verdict.CONFORMANT
    else:
        overall = Verdict.IN_PROGRESS
    return Report(
        osac_release=osac_release,
        suite_image_digest=suite_image_digest,
        selectors=plan.selectors,
        profiles=tuple(profiles),
        tests=tests,
        checks=tuple(checks),
        leftovers=tuple(leftovers),
        complete=plan.complete,
        result=overall,
        release_check_skipped=release_check_skipped,
    )


def exit_code(report: Report, *, focused: bool = False) -> int:
    if report.result is Verdict.CONFORMANT:
        return 0
    if report.result is Verdict.UNVERIFIED:
        return 1
    if focused and not report.leftovers:
        selected_blocking = [test for test in report.tests if test.identity.classification is Classification.BLOCKING]
        if selected_blocking and all(test.result is Result.PASS for test in selected_blocking):
            return 0
    return 1
