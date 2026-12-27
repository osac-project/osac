"""Suggest Fulfillment area weights from recent CI, Integration Tests, and flake executions."""

import argparse
import heapq
import io
import json
import math
import re
import statistics
import subprocess
import sys
import time
import zipfile
from collections import Counter, defaultdict
from collections.abc import Iterator
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any

from plan_fulfillment_it import WEIGHTS_FILE, area_specs, balance, load_weights

REPO = "osac-project/osac"
WORKFLOWS = ("ci.yml", "integration-tests.yml", "flake-detection.yml", "nightly-build.yaml", "osac-release.yaml")
GROUP_JOB = re.compile(r"it-fulfillment-service(?:-group-([1-9][0-9]*))?")
AREA_PHASES = {
    "area:networking": "Run networking-operator tests",
    "area:core": "Run BMaaS-disabled tests",
    "area:storage": "Run compute-storage tests",
}


def gh(path: str) -> bytes:
    for attempt in range(3):
        try:
            return subprocess.check_output(["gh", "api", f"repos/{REPO}/{path}"], timeout=120)
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
            if attempt == 2:
                raise
            time.sleep(2**attempt)


def records(path: str, field: str) -> Iterator[dict[str, Any]]:
    page = 1
    while True:
        if page > 1:
            print(f"[fetch] {field.replace('_', ' ')}, page {page}", file=sys.stderr, flush=True)
        batch = json.loads(gh(f"{path}?per_page=100&page={page}"))[field]
        yield from batch
        if len(batch) < 100:
            return
        page += 1


def executions(run: dict[str, Any]) -> Iterator[tuple[str, dict[str, int], dict[str, float]]]:
    run_id, attempt = run["id"], run["run_attempt"]
    prefix = f"osac-logs-it-fulfillment-{run_id}"
    artifacts = {
        a["name"]: a
        for a in records(f"actions/runs/{run_id}/artifacts", "artifacts")
        if not a["expired"] and a["name"].startswith(prefix)
    }
    if not artifacts:
        return
    repetitions = defaultdict(list)
    for job in records(f"actions/runs/{run_id}/attempts/{attempt}/jobs", "jobs"):
        parent, _, test_job = job["name"].rpartition(" / ")
        match = GROUP_JOB.fullmatch(test_job)
        if match is None:
            continue
        suffix = ""
        if campaign := re.match(r"Integration repetition ([1-9][0-9]*) /", parent):
            suffix = f"-integration-{campaign[1]}-attempt-{attempt}"
        elif repeat := re.search(r" \(([1-9][0-9]*)/[1-9][0-9]*\)$", parent):
            suffix = f"-repeat-{repeat[1]}"
        group = match[1]
        name = prefix + (f"-group-{group}" if group else "") + suffix
        repetitions[parent].append((int(group or 1), name, job))

    ordered = sorted(
        repetitions.items(), key=lambda item: max(job["completed_at"] or "" for _, _, job in item[1]), reverse=True
    )
    for parent, jobs in ordered:
        if sorted(group for group, _, _ in jobs) != list(range(1, len(jobs) + 1)):
            continue
        if any(name not in artifacts or job["conclusion"] != "success" for _, name, job in jobs):
            continue
        result = execution([(artifacts[name], job) for _, name, job in jobs])
        if result is not None:
            yield parent, *result


def execution(groups: list[tuple[dict[str, Any], dict[str, Any]]]) -> tuple[dict[str, int], dict[str, float]] | None:
    counts = None
    times = {}
    for artifact, job in groups:
        if not job["started_at"] <= artifact["created_at"] <= job["completed_at"]:
            return None
        data = gh(f"actions/artifacts/{artifact['id']}/zip")
        with zipfile.ZipFile(io.BytesIO(data)) as archive:
            report = "ginkgo-reports/service-only.json"
            if report not in archive.namelist():
                return None
            reports = json.loads(archive.read(report))
        if len(reports) != 1 or not reports[0]["SuiteSucceeded"]:
            return None
        specs = list(area_specs(reports[0]))
        registered = Counter(area for area, _ in specs)
        if counts is not None and counts != registered:
            return None
        counts = registered
        group_times = defaultdict(float)
        for area, spec in specs:
            if spec["State"] == "passed":
                group_times[area] += spec["RunTime"] / 1e9

        steps = {step["name"]: step for step in job["steps"] if step["conclusion"] == "success"}
        for area, name in AREA_PHASES.items():
            if name in steps:
                step = steps[name]
                start = datetime.fromisoformat(step["started_at"])
                end = datetime.fromisoformat(step["completed_at"])
                group_times[area] += (end - start).total_seconds()
            elif area in group_times:
                return None
        if not group_times or times.keys() & group_times.keys():
            return None
        times.update(group_times)
    if not counts or times.keys() != counts.keys() or any(not math.isfinite(t) or t <= 0 for t in times.values()):
        return None
    return counts, times


def collect_samples(run_count: int, days: int) -> tuple[dict[str, int], dict[str, float], int]:
    since = (datetime.now(UTC) - timedelta(days=days)).strftime("%Y-%m-%dT%H:%M:%SZ")
    runs = heapq.merge(
        *(records(f"actions/workflows/{workflow}/runs", "workflow_runs") for workflow in WORKFLOWS),
        key=lambda run: run["created_at"],
        reverse=True,
    )
    samples = defaultdict(list)
    latest_counts = None
    checked = 0
    for run in runs:
        if run["created_at"] < since:
            break
        found = False
        for parent, counts, times in executions(run):
            found = True
            if latest_counts is None:
                latest_counts = counts
            for area, seconds in times.items():
                samples[area].append(seconds / counts[area])
            checked += 1
            print(
                f"[ok] {run['name']}/{run['event']} run {run['id']} / {parent}: {checked}/{run_count} executions",
                file=sys.stderr,
                flush=True,
            )
            if checked == run_count:
                return latest_counts, {area: statistics.mean(samples[area]) for area in latest_counts}, checked
        if not found:
            print(
                f"[skip] {run['name']}/{run['event']} run {run['id']}: no complete successful Fulfillment execution",
                file=sys.stderr,
                flush=True,
            )
    if latest_counts is None:
        raise ValueError(f"No complete Fulfillment executions in the last {days} days")
    return latest_counts, {area: statistics.mean(samples[area]) for area in latest_counts}, checked


def print_table(rows: list[list[str]], text_columns: int = 1) -> None:
    widths = [max(3, max(map(len, col))) for col in zip(*rows, strict=True)]
    separator = ["-" * width if i < text_columns else "-" * (width - 1) + ":" for i, width in enumerate(widths)]
    for row in [rows[0], separator, *rows[1:]]:
        cells = [f"{cell:{'<' if i < text_columns else '>'}{widths[i]}}" for i, cell in enumerate(row)]
        print("| " + " | ".join(cells) + " |")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--groups", type=int, required=True)
    parser.add_argument("--weights", type=Path, default=WEIGHTS_FILE, help="Weights JSON to read and update")
    parser.add_argument("--runs", type=int, default=20, help="Complete executions to sample (default: 20)")
    parser.add_argument("--days", type=int, default=30, help="Look back N days (default: 30)")
    parser.add_argument(
        "--min-improvement",
        type=float,
        default=60,
        help="Minimum projected improvement in seconds to apply (default: 60)",
    )
    parser.add_argument(
        "--apply", action="store_true", help="Update weights with all samples and sufficient projected improvement"
    )
    args = parser.parse_args()
    if args.groups < 1 or args.runs < 1 or args.days < 1:
        parser.error("--groups, --runs and --days must be positive")
    if not math.isfinite(args.min_improvement) or args.min_improvement < 0:
        parser.error("--min-improvement must be a finite, nonnegative number")
    try:
        weights = load_weights(args.weights)
        counts, per_spec, checked = collect_samples(args.runs, args.days)
        if "area:core" not in per_spec:
            raise ValueError("Fulfillment reports must include area:core")
        totals = {area: rate * counts[area] for area, rate in per_spec.items()}
        suggested = weights | {
            area: min(10.0, max(0.1, round(rate / per_spec["area:core"], 1))) for area, rate in per_spec.items()
        }
        current_groups = balance(counts, args.groups, weights)
        suggested_groups = balance(counts, args.groups, suggested)
    except (OSError, ValueError, subprocess.SubprocessError, zipfile.BadZipFile) as error:
        parser.error(str(error))

    def group_time(group: dict[str, Any]) -> float:
        return sum(totals[area] for area in group["areas"])

    current_max = max(map(group_time, current_groups))
    suggested_max = max(map(group_time, suggested_groups))
    improvement = current_max - suggested_max
    print(f"\nFulfillment weight analysis: {checked}/{args.runs} executions, {args.groups} groups\n")
    rows = [["Area", "Specs", "Projected test time", "Seconds/spec", "Current weight", "Suggested weight"]]
    for area in sorted(counts):
        rows.append(
            [
                area,
                str(counts[area]),
                str(timedelta(seconds=round(totals[area]))),
                f"{per_spec[area]:.1f}",
                str(weights.get(area, 1)),
                str(suggested[area]),
            ]
        )
    rows.append(
        [
            "Total",
            str(sum(counts.values())),
            str(timedelta(seconds=round(sum(totals.values())))),
            *[""] * (len(rows[0]) - 3),
        ]
    )
    print_table(rows)

    for title, groups, group_weights in [
        ("Current split", current_groups, weights),
        ("Suggested split", suggested_groups, suggested),
    ]:
        print(f"\n{title}\n")
        rows = [["Group", "Areas", "Specs", "Projected test time", "Weighted score"]]
        for group in groups:
            areas = group["areas"]
            rows.append(
                [
                    str(group["group"]),
                    ", ".join(area.removeprefix("area:") for area in areas),
                    str(sum(counts[area] for area in areas)),
                    str(timedelta(seconds=round(group_time(group)))),
                    f"{sum(counts[area] * group_weights.get(area, 1) for area in areas):.1f}",
                ]
            )
        print_table(rows, text_columns=2)

    print(f"\nProjected maximum: {current_max:.1f}s -> {suggested_max:.1f}s ({improvement:.1f}s improvement).")
    if checked < args.runs:
        print(f"Only {checked}/{args.runs} complete executions found. Applying weights requires all requested samples.")
    elif args.apply and improvement > 0 and improvement >= args.min_improvement:
        args.weights.write_text(json.dumps(suggested, indent=2) + "\n")
        print(f"Updated {args.weights}")
    elif args.apply:
        print(f"Weights unchanged: applying requires a positive improvement of at least {args.min_improvement:g}s.")


if __name__ == "__main__":
    main()
