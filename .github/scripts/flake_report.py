"""Summarize repeated-workflow job results and link their diagnostic artifacts."""

import argparse
import html
import json
import math
import re
from collections import Counter
from datetime import UTC, datetime
from fractions import Fraction
from pathlib import Path
from typing import Any

JOB_NAME = re.compile(r"^(Unit|Integration) repetition ([1-9][0-9]*) / (.+) / (.+)$")
GROUPS = (("integration", "Integration tests"), ("unit", "Unit tests"))
SLACK_SECTION_LIMIT = 2800
FAILED_ICON = "\U0001f534"  # Red circle.
MINOR_ICON = "\U0001f7e0"  # Orange circle.
INCOMPLETE_ICON = "\U0001f7e1"  # Yellow circle.
PASSED_ICON = "\U0001f7e2"  # Green circle.
# Diagnostic artifact prefixes are produced by workflows/tests.yml. The
# integration-test bundles carry the caller run's id (flake detection
# repeats every suite inside one campaign run), the installer's log
# artifact does not.
DIAGNOSTIC_PREFIXES = {
    ("integration", "Integration test (fulfillment-service)"): "osac-logs-it-fulfillment-{run_id}",
    ("integration", "Integration test (osac-operator)"): "osac-logs-it-operator-{run_id}",
    ("integration", "Integration test (bare-metal-fulfillment-operator)"): "osac-logs-it-bmf-{run_id}",
    ("integration", "Integration test (CaaS)"): "osac-logs-it-caas-{run_id}",
    ("integration", "Integration test (osac-installer)"): "osac-installer-logs",
}


def is_valid_plan(plan: object, run: dict[str, Any]) -> bool:
    """Check the expected suites and counts against the completed campaign."""
    if not (
        isinstance(plan, dict)
        and all(plan.get(key) == run[key] for key in ("run_id", "run_attempt", "sha"))
        and isinstance(plan.get("test_sha"), str)
        and re.fullmatch(r"[0-9a-f]{40}", plan["test_sha"]) is not None
        and type(plan.get("runs")) is int
        and 1 <= plan["runs"] <= 256
        and isinstance(plan.get("suites"), list)
        and bool(plan["suites"])
    ):
        return False

    seen = set()
    for suite in plan["suites"]:
        if (
            not isinstance(suite, dict)
            or suite.get("group") not in ("unit", "integration")
            or not isinstance(suite.get("id"), str)
            or not suite["id"]
            or not isinstance(suite.get("test_jobs"), list)
            or not suite["test_jobs"]
            or any(not isinstance(name, str) or not name for name in suite["test_jobs"])
            or len(set(suite["test_jobs"])) != len(suite["test_jobs"])
        ):
            return False
        key = (suite["group"], suite["id"])
        if key in seen:
            return False
        seen.add(key)
    return True


def api_records(pages: object, field: str, issues: list[str]) -> list[dict[str, Any]]:
    """Combine all API pages, recording an issue if the response is unavailable."""
    if not isinstance(pages, list) or any(
        not isinstance(page, dict) or not isinstance(page.get(field), list) for page in pages
    ):
        issues.append(f"The {field.title()} API response is missing or invalid.")
        return []
    return [record for page in pages for record in page[field]]


def collect_jobs(
    jobs: list[dict[str, Any]], run: dict[str, Any], expected: dict[tuple[str, str, str], int], issues: list[str]
) -> dict[tuple[str, str, str], list[dict[str, Any]]]:
    """Discover called test jobs and keep each matrix entry's repetitions separate."""
    suites = {key: [] for key in expected}
    seen = set()
    for job in jobs:
        match = JOB_NAME.fullmatch(job.get("name", ""))
        if not match or job["id"] in seen:
            continue
        seen.add(job["id"])
        if (
            any(job.get(field) != run[field] for field in ("run_id", "run_attempt"))
            or job.get("head_sha") != run["sha"]
        ):
            issues.append(f"Job {job['id']} belongs to another SHA/run attempt.")
            continue

        group, iteration, parent, test_job = match.groups()
        key = (group.lower(), parent, test_job)
        iteration = int(iteration)
        if expected and (key not in expected or iteration > expected[key]):
            issues.append(f"Unexpected test job: {job['name']}")
        observations = suites.setdefault(key, [])
        if any(item["iteration"] == iteration for item in observations):
            issues.append(f"Multiple jobs for the same repetition: {job['name']}")
        conclusion = job["status"]
        if conclusion == "completed":
            conclusion = job.get("conclusion") or "unknown"
        original_conclusion = conclusion
        timeout_message = None
        if conclusion == "cancelled":
            if job.get("timeout_annotation_error") or type(job.get("timeout")) is not bool:
                conclusion = "unverified_cancellation"
                issues.append(f"Job {job['id']}: timeout classification unavailable; cancellation may be a timeout.")
            elif job["timeout"]:
                conclusion = "timed_out"
                timeout_message = job.get("timeout_message")
        timed_out = conclusion == "timed_out"
        if timed_out:
            conclusion = "failure"
        observations.append(
            {
                "iteration": iteration,
                "job_id": job["id"],
                "conclusion": conclusion,
                "original_conclusion": original_conclusion,
                "timeout": timed_out,
                "timeout_message": timeout_message,
                "annotation_error": job.get("timeout_annotation_error"),
                "failed_steps": [
                    step["name"] for step in job.get("steps", []) if step.get("conclusion") in ("failure", "timed_out")
                ],
                "url": f"{run['url']}/job/{job['id']}",
            }
        )
    return suites


def summarize_suite(
    group: str, name: str, test_job: str, jobs: list[dict[str, Any]], expected: int | None
) -> dict[str, Any]:
    counts = Counter(job["conclusion"] for job in jobs)
    passed, failed = counts["success"], counts["failure"]
    other = len(jobs) - passed - failed - counts["cancelled"]
    missing = None
    if expected is not None:
        observed_iterations = {job["iteration"] for job in jobs if job["iteration"] <= expected}
        missing = expected - len(observed_iterations)
    return {
        "group": group,
        "suite": name,
        "test_job": test_job,
        "expected": expected,
        "passed": passed,
        "failed": failed,
        "timeouts": sum(job["timeout"] for job in jobs),
        "other": other,
        "incomplete": other + missing if missing is not None else None,
        "missing": missing,
        "outcomes": dict(counts),
        "failures": [job for job in jobs if job["conclusion"] != "success"],
    }


def collect_artifacts(records: list[dict[str, Any]], run: dict[str, Any]) -> list[dict[str, Any]]:
    """Keep available diagnostic archives from the reported attempt."""
    artifacts = {}
    for artifact in records:
        if artifact["expired"] or not artifact["name"].endswith(f"-attempt-{run['run_attempt']}"):
            continue
        artifacts[artifact["id"]] = {
            "id": artifact["id"],
            "name": artifact["name"],
            "url": f"{run['url']}/artifacts/{artifact['id']}",
        }
    return sorted(artifacts.values(), key=lambda artifact: artifact["name"])


def aggregate(
    plan: object, pages: object, artifact_pages: object, run: dict[str, Any], issues: list[str]
) -> dict[str, Any]:
    """Build the report data from the plan, job results and artifact list."""
    if not is_valid_plan(plan, run):
        issues.append("Campaign metadata is unavailable or invalid; expected counts and the tested commit are unknown.")
        plan = None
    expected = {
        (suite["group"], suite["id"], test_job): plan["runs"]
        for suite in (plan["suites"] if plan else [])
        for test_job in suite["test_jobs"]
    }
    run = run | {"test_sha": plan["test_sha"] if plan else None}
    job_records = api_records(pages, "jobs", issues)
    jobs = collect_jobs(job_records, run, expected, issues)
    suites = [
        summarize_suite(group, parent, test_job, observations, expected.get((group, parent, test_job)))
        for (group, parent, test_job), observations in jobs.items()
    ]
    artifacts = collect_artifacts(api_records(artifact_pages, "artifacts", issues), run)

    timeout_job_ids = {
        job["job_id"]
        for suite in suites
        for job in suite["failures"]
        if job["timeout"] and job["original_conclusion"] == "cancelled"
    }
    timeout_only_cancellation = (
        bool(expected)
        and not issues
        and bool(timeout_job_ids)
        and all(
            suite["missing"] == 0 and suite["other"] == 0 and not suite["outcomes"].get("cancelled") for suite in suites
        )
        and all(job["id"] in timeout_job_ids for job in job_records if job.get("conclusion") == "cancelled")
    )
    if run["conclusion"] not in ("success", "failure") and not (
        run["conclusion"] == "cancelled" and timeout_only_cancellation
    ):
        issues.append(f"Campaign concluded: {run['conclusion']}.")
    elif (
        expected
        and run["conclusion"] == "failure"
        and not any(suite["failed"] or suite["outcomes"].get("cancelled") or suite["incomplete"] for suite in suites)
    ):
        issues.append("Campaign failed although every expected component job passed.")
    if issues or any(suite["other"] or suite["missing"] for suite in suites):
        status = "incomplete"
    elif any(suite["failed"] for suite in suites):
        status = "failures detected"
    else:
        status = "clean"
    return {"run": run, "status": status, "issues": issues, "suites": suites, "artifacts": artifacts}


def status_icon(failed: bool, incomplete: bool) -> str:
    if failed:
        return FAILED_ICON
    if incomplete:
        return INCOMPLETE_ICON
    return PASSED_ICON


def result_summary(rows: list[dict[str, Any]]) -> dict[str, Any]:
    """Combine execution counts and completeness without display formatting."""
    outcomes = Counter()
    for row in rows:
        outcomes.update(row["outcomes"])
    executions = sum(outcomes.values())
    missing = None
    if rows and all(row["missing"] is not None for row in rows):
        missing = sum(row["missing"] for row in rows)
    other_outcomes = {
        outcome: count for outcome, count in outcomes.items() if outcome not in ("success", "failure", "cancelled")
    }
    return {
        "executions": executions,
        "completed": outcomes["success"] + outcomes["failure"],
        "failed": outcomes["failure"],
        "timeouts": sum(row["timeouts"] for row in rows),
        "cancelled": outcomes["cancelled"],
        "affected": sum(bool(row["failed"] or row["other"] or row["missing"]) for row in rows),
        "missing": missing,
        "other_outcomes": other_outcomes,
        "complete": bool(executions) and missing == 0 and not other_outcomes,
    }


def overall_failure_risk(report: dict[str, Any]) -> Fraction | None:
    """Combine complete suite failure rates, assuming independent outcomes."""
    if (
        report["status"] == "incomplete"
        or not result_summary(report["suites"])["complete"]
        or any(not (suite["passed"] + suite["failed"]) for suite in report["suites"])
    ):
        return None
    return 1 - math.prod(1 - Fraction(suite["failed"], suite["passed"] + suite["failed"]) for suite in report["suites"])


def format_percentage(rate: Fraction) -> str:
    """Round half up, using one decimal below 10% and whole percentages at 10% or above."""
    if not rate:
        return "0%"
    scale = 10 if rate < Fraction(1, 10) else 1
    rounded = math.floor(rate * 100 * scale + Fraction(1, 2))
    return f"{rounded // 10}.{rounded % 10}%" if scale == 10 else f"{rounded}%"


def format_overall_failure_risk(report: dict[str, Any]) -> str:
    risk = overall_failure_risk(report)
    if risk is None:
        return "Unavailable"
    if risk == 0:
        return "0%"
    if risk <= Fraction(1, 100):
        return "almost zero"
    if risk <= Fraction(5, 100):
        return "≤5% (MINOR)"
    return format_percentage(risk)


def overall_status_icon(report: dict[str, Any]) -> str:
    summary = result_summary(report["suites"])
    risk = overall_failure_risk(report)
    if risk is None or summary["cancelled"]:
        return status_icon(
            bool(summary["failed"] or summary["cancelled"]), report["status"] == "incomplete" or risk is None
        )
    if risk <= Fraction(1, 100):
        return PASSED_ICON
    return MINOR_ICON if risk <= Fraction(5, 100) else FAILED_ICON


def suite_status_icon(suite: dict[str, Any], summary: dict[str, Any]) -> str:
    all_cancelled = summary["complete"] and summary["cancelled"] == summary["executions"] == suite["expected"]
    if all_cancelled:
        return INCOMPLETE_ICON
    if not summary["complete"] or summary["cancelled"]:
        return status_icon(bool(summary["failed"] or summary["cancelled"]), not summary["complete"])
    rate = Fraction(summary["failed"], summary["completed"])
    if rate <= Fraction(1, 100):
        return PASSED_ICON
    return MINOR_ICON if rate <= Fraction(2, 100) else FAILED_ICON


def format_timeout_note(summary: dict[str, Any]) -> str:
    count = summary["timeouts"]
    if not count:
        return ""
    noun = "timeout" if count == 1 else "timeouts"
    return "all timeouts" if count == summary["failed"] else f"including {count:,} {noun}"


def format_failure_rate(summary: dict[str, Any]) -> str:
    if not summary["completed"]:
        return "unknown"
    return format_percentage(Fraction(summary["failed"], summary["completed"]))


def format_result_notes(summary: dict[str, Any]) -> str:
    notes = [f"{count} {outcome.replace('_', ' ')}" for outcome, count in sorted(summary["other_outcomes"].items())]
    if summary["cancelled"]:
        notes.insert(0, f"{summary['cancelled']} cancelled")
    missing = summary["missing"]
    if missing != 0:
        notes.append(f"missing {missing if missing is not None else 'unknown'}")
    return ", ".join(notes)


def campaign_date(run: dict[str, Any], *, full_month: bool = False) -> str:
    """Use the campaign's start date in UTC, including when regenerating a report."""
    started = datetime.fromisoformat(run["started_at"]).astimezone(UTC)
    month = started.strftime("%B" if full_month else "%b")
    return f"{month} {started.day}, {started.year}"


def commit_link(run: dict[str, Any], *, slack: bool = False, label: str | None = None) -> str:
    sha = run["test_sha"]
    if not sha:
        return "unknown"
    repository_url = run["url"].split("/actions/runs/", 1)[0]
    url = f"{repository_url}/commit/{sha}"
    label = label or (sha[:7] if slack else f"`{sha[:7]}`")
    return f"<{url}|{label}>" if slack else f"[{label}]({url})"


def report_status(report: dict[str, Any]) -> str:
    suites = report["suites"]
    failed = sum(bool(suite["failed"]) for suite in suites)
    if failed:
        if all(suite["expected"] is not None for suite in suites):
            noun = "suite" if len(suites) == 1 else "suites"
            status = f"Failures detected in {failed} of {len(suites)} {noun}"
        else:
            noun = "suite" if failed == 1 else "suites"
            status = f"Failures detected in {failed} observed {noun}"
        if report["status"] == "incomplete":
            status += " — Incomplete report"
        return status
    return "Incomplete report" if report["status"] == "incomplete" else "No failures detected"


def report_header(report: dict[str, Any]) -> str:
    icon = overall_status_icon(report)
    return f"{icon} *OSAC Weekly Test Stability* | {campaign_date(report['run'])}"


def grouped_suites(report: dict[str, Any]) -> list[tuple[str, list[dict[str, Any]]]]:
    groups = []
    for group, title in GROUPS:
        suites = [suite for suite in report["suites"] if suite["group"] == group]
        groups.append((title, suites))
    return groups


def suite_name(suite: dict[str, Any], *, slack: bool = False) -> str:
    match = re.fullmatch(r"(?:Unit tests|Integration test) \((.*)\)", suite["suite"])
    name = match.group(1) if match else suite["suite"]
    if suite["test_job"] and suite["test_job"] != name:
        name += f" / {suite['test_job']}"
    name = html.escape(name).replace("\n", " ")
    return name if slack else name.replace("|", "\\|")


def suite_logs(suite: dict[str, Any], report: dict[str, Any]) -> dict[int, list[dict[str, Any]]]:
    """Match saved log archives to a suite, indexed by repetition number."""
    prefix = DIAGNOSTIC_PREFIXES.get((suite["group"], suite["suite"]))
    if prefix is None or not suite["test_job"]:
        return {}
    prefix = prefix.format(run_id=report["run"]["run_id"])
    group = re.search(r"-group-[1-9][0-9]*$", suite["test_job"])
    if group:
        prefix += group[0]
    logs = {}
    for artifact in report["artifacts"]:
        match = re.fullmatch(
            rf"{re.escape(prefix)}-{suite['group']}-([1-9][0-9]*)-attempt-{report['run']['run_attempt']}",
            artifact["name"],
        )
        if match:
            logs.setdefault(int(match.group(1)), []).append(artifact)
    return logs


def coverage_text(report: dict[str, Any], summary: dict[str, Any]) -> str:
    suites = report["suites"]
    expected = {suite["expected"] for suite in suites}
    if report["status"] != "incomplete" and len(expected) == 1:
        repetitions = next(iter(expected))
        return f"{len(suites)} suites \u00d7 {repetitions} executions per suite"
    return f"{len(suites)} suites · {summary['executions']:,} recorded executions"


def render_suite_table(report: dict[str, Any]) -> list[str]:
    lines = [
        "## Suite results",
        "",
        "Counts represent repeated executions of each suite, not individual test cases. "
        "Percentages are calculated per suite.",
    ]
    for title, suites in grouped_suites(report):
        lines.extend(["", f"### {title}", "", "| Suite | Failed / Completed | Failure rate |", "|---|---:|---:|"])
        for suite in suites:
            summary = result_summary([suite])
            icon = suite_status_icon(suite, summary)
            rate = format_failure_rate(summary)
            if suite["failed"]:
                rate = f"**{rate}**"
            notes = " · ".join(note for note in (format_timeout_note(summary), format_result_notes(summary)) if note)
            extra = f" · {notes}" if notes else ""
            lines.append(
                f"| {icon} {suite_name(suite)} | {suite['failed']:,} / {summary['completed']:,} | {rate}{extra} |"
            )
    return lines


def render_execution_tables(report: dict[str, Any]) -> list[str]:
    failed_rows = []
    incomplete_rows = []
    cancelled_rows = []
    failed_suites = set()
    for _, suites in grouped_suites(report):
        for suite in suites:
            logs = suite_logs(suite, report)
            group = "IT" if suite["group"] == "integration" else "UT"
            expected = suite["expected"] if suite["expected"] is not None else "unknown"
            for execution in suite["failures"]:
                artifacts = " · ".join(
                    f"[Logs]({artifact['url']})" for artifact in logs.get(execution["iteration"], [])
                )
                job = f"[View job]({execution['url']})"
                failed = execution["conclusion"] == "failure"
                if execution["timeout"]:
                    detail = execution["timeout_message"]
                    job += " · **Timeout**"
                    if detail:
                        job += f" — {html.escape(detail).replace('|', '&#124;')}"
                elif not failed:
                    job += f" · {execution['conclusion'].replace('_', ' ')}"
                row = (
                    f"| {group} / {suite_name(suite)} | {execution['iteration']}/{expected} | "
                    f"{job} | {artifacts or '—'} |"
                )
                if failed:
                    failed_rows.append(row)
                    failed_suites.add((suite["group"], suite["suite"], suite["test_job"]))
                elif execution["conclusion"] == "cancelled":
                    cancelled_rows.append(row)
                else:
                    incomplete_rows.append(row)
    lines = ["## Failed executions", ""]
    if failed_rows:
        executions = "execution" if len(failed_rows) == 1 else "executions"
        suites = "suite" if len(failed_suites) == 1 else "suites"
        lines.extend(
            [
                f"{len(failed_rows):,} failed {executions} across {len(failed_suites)} {suites}. "
                "Each job and artifact link points to the corresponding execution.",
                "",
                "| Suite | Execution | Job and outcome | Artifacts |",
                "|---|---:|---|---|",
                *failed_rows,
            ]
        )
    else:
        lines.append("No failed executions recorded.")
    if cancelled_rows:
        lines.extend(
            [
                "",
                "## Cancelled executions",
                "",
                "| Suite | Execution | Job and outcome | Artifacts |",
                "|---|---:|---|---|",
                *cancelled_rows,
            ]
        )
    if incomplete_rows:
        lines.extend(
            [
                "",
                "## Incomplete executions",
                "",
                "| Suite | Execution | Job and outcome | Artifacts |",
                "|---|---:|---|---|",
                *incomplete_rows,
            ]
        )
    return lines


def render_markdown(report: dict[str, Any]) -> str:
    run = report["run"]
    overall = result_summary(report["suites"])
    icon = overall_status_icon(report)
    lines = [
        "# Weekly Test Stability Report",
        "",
        f"**Overall failure risk: {format_overall_failure_risk(report)}**",
        "",
        f"{icon} **{report_status(report)}** | {campaign_date(run, full_month=True)}",
        "",
        f"**Commit:** {commit_link(run)}  ",
        f"**Campaign:** [View workflow execution]({run['url']})  ",
        f"**Coverage:** {coverage_text(report, overall)}",
        "",
        *render_suite_table(report),
        "",
        *render_execution_tables(report),
        "",
        "## How risk is calculated",
        "",
        "Overall failure risk is calculated from observed suite failure rates using "
        "`1 - product(1 - suite failure rate)`, assuming independent suite outcomes. "
        "Failure rates use completed executions (success + failure). Failures include native job timeouts "
        "and cancellations explicitly identified by GitHub as exceeding the job execution limit. "
        "Other cancellations are excluded. Unverified cancellations make the report incomplete. "
        "Risk is unavailable if any suite has no completed executions. "
        "Zero observed failures do not establish zero future risk.",
        "",
        "For complete, uncancelled results, green means an observed failure rate of ≤1%. "
        "Orange means >1% through 2% per suite, or >1% through 5% overall; higher rates are red. "
        "Overall risk is shown as 0%, almost zero for nonzero risk ≤1%, or ≤5% (MINOR) for risk >1% through 5%. "
        "These labels describe observed estimates, not guarantees about future failures. "
        "Numeric percentages use half-up rounding: one decimal below 10%, whole percentages at 10% or above. "
        "Colors use unrounded values, so a red result can display 2.0% per suite or 5.0% overall.",
    ]
    if report["issues"]:
        lines.extend(["", f"## {INCOMPLETE_ICON} Reporting notes", *[f"- {issue}" for issue in report["issues"]]])
    if report["artifacts"]:
        lines.extend(["", "<details>", f"<summary>Diagnostic artifacts ({len(report['artifacts'])})</summary>", ""])
        lines.extend(f"- [{artifact['name']}]({artifact['url']})" for artifact in report["artifacts"])
        lines.extend(["", "</details>"])
    lines.extend(["", "---", "", f"**[View campaign]({run['url']}) · {commit_link(run, label='Tested commit')}**"])
    return "\n".join(lines) + "\n"


def slack_group_summary(title: str, suites: list[dict[str, Any]]) -> str:
    summary = result_summary(suites)
    if summary["complete"] and not (summary["failed"] or summary["cancelled"]):
        noun = "suite" if len(suites) == 1 else "suites"
        return f"*{title}* - {PASSED_ICON} All {len(suites)} {noun} passed"

    lines = [f"*{title}*"]
    clean_count = 0
    for suite in suites:
        result = result_summary([suite])
        if result["complete"] and not (result["failed"] or result["cancelled"]):
            clean_count += 1
            continue
        icon = suite_status_icon(suite, result)
        rate = format_failure_rate(result)
        notes = format_result_notes(result | {"cancelled": 0})
        extra = f" · {notes}" if notes else ""
        if result["cancelled"] and not result["failed"]:
            outcome = f"{result['cancelled']:,}/{result['executions']:,} executions cancelled."
        else:
            outcome = f"{result['failed']:,}/{result['completed']:,} executions failed ({rate})"
            timeout_note = format_timeout_note(result)
            if timeout_note:
                outcome += f", {timeout_note}"
            if result["cancelled"]:
                outcome += f"; {result['cancelled']:,} cancelled."
        lines.append(f"- {icon} {suite_name(suite, slack=True)}: {outcome}{extra}")
    if clean_count:
        noun = "suite" if clean_count == 1 else "suites"
        lines.append(f"- {PASSED_ICON} All other {clean_count} {noun} passed")

    # Keep whole lines within Slack's section limit; full suite details stay in the report.
    bounded = []
    notice = "Further suite details in Report."
    for line in lines:
        if len("\n".join([*bounded, line, notice])) > SLACK_SECTION_LIMIT:
            bounded.append(notice)
            break
        bounded.append(line)
    return "\n".join(bounded)


def slack_summary_sections(report: dict[str, Any]) -> list[str]:
    overall = result_summary(report["suites"])
    status = f"*{report_status(report)}*"
    if report["status"] == "incomplete":
        notes = format_result_notes(overall)
        if notes:
            status += f"\n{INCOMPLETE_ICON} {notes}"
    groups = [slack_group_summary(title, suites) for title, suites in grouped_suites(report)]
    run = report["run"]
    links = f"Commit: {commit_link(run, slack=True)} · <{run['url']}|Campaign>"
    return [f"*Overall failure risk: {format_overall_failure_risk(report)}*", status, *groups, links]


def render_slack(report: dict[str, Any]) -> dict[str, Any]:
    """Show failing suites by group and combine the remaining clean suites."""
    sections = [report_header(report), *slack_summary_sections(report)]
    report_url = report["run"]["report_url"]
    blocks = [{"type": "section", "text": {"type": "mrkdwn", "text": section}} for section in sections]
    blocks.append(
        {
            "type": "actions",
            "elements": [
                {"type": "button", "text": {"type": "plain_text", "text": "View Report"}, "url": report_url}
            ],
        }
    )
    return {
        "text": "\n\n".join([*sections, f"<{report_url}|View Report>"]),
        "unfurl_links": False,
        "unfurl_media": False,
        "blocks": blocks,
    }


def write_report(report: dict[str, Any], output: Path) -> None:
    """Write the Markdown summary and complete report data."""
    output.mkdir(parents=True, exist_ok=True)
    (output / "summary.md").write_text(render_markdown(report))
    (output / "results.json").write_text(json.dumps(report, indent=2) + "\n")


def read_json(path: Path, issues: list[str]) -> object:
    try:
        return json.loads(path.read_text())
    except (OSError, ValueError) as error:
        issues.append(f"Cannot read {path.name}: {error}")
        return None


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", type=Path, required=True)
    parser.add_argument("--jobs", type=Path, required=True)
    parser.add_argument("--artifacts", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--github-output", type=Path)
    parser.add_argument("--run-id", type=int, required=True)
    parser.add_argument("--attempt", type=int, required=True)
    parser.add_argument("--sha", required=True)
    parser.add_argument("--conclusion", required=True)
    parser.add_argument("--run-url", required=True)
    parser.add_argument("--report-url", required=True)
    parser.add_argument("--started-at", required=True)
    args = parser.parse_args()
    issues = []
    plan = read_json(args.plan, issues)
    jobs = read_json(args.jobs, issues)
    artifacts = read_json(args.artifacts, issues)
    run = {
        "run_id": args.run_id,
        "run_attempt": args.attempt,
        "sha": args.sha,
        "conclusion": args.conclusion,
        "url": args.run_url,
        "report_url": args.report_url,
        "started_at": args.started_at,
    }
    report = aggregate(plan, jobs, artifacts, run, issues)
    write_report(report, args.output)
    if args.github_output:
        with args.github_output.open("a") as stream:
            stream.write(f"slack_payload={json.dumps(render_slack(report))}\n")
    return int(report["status"] == "incomplete")


if __name__ == "__main__":
    raise SystemExit(main())
