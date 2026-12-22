"""Balance Fulfillment integration tests by area and select one runner's group."""

import argparse
import json
import os
import sys
from collections import Counter
from collections.abc import Iterator
from itertools import combinations
from pathlib import Path
from typing import Any

WEIGHTS_FILE = Path(__file__).with_name("fulfillment_it_weights.json")


def load_weights(path: Path) -> dict[str, int | float]:
    weights = json.loads(path.read_text())
    if not isinstance(weights, dict) or any(
        type(weight) not in (int, float) or not 0.1 <= weight <= 10.0 or round(weight, 1) != weight
        for weight in weights.values()
    ):
        raise ValueError("Fulfillment area weights must be numbers from 0.1 to 10.0 with at most one decimal place")
    return weights


def area_specs(report: dict[str, Any]) -> Iterator[tuple[str, dict[str, Any]]]:
    for spec in report["SpecReports"]:
        if spec["LeafNodeType"] != "It":
            continue
        labels = [report.get("SuiteLabels"), *(spec.get("ContainerHierarchyLabels") or []), spec.get("LeafNodeLabels")]
        areas = {label for group in labels for label in group or [] if label.startswith("area:")}
        if len(areas) != 1:
            raise ValueError(f"{spec['LeafNodeText']}: expected exactly one area label")
        yield areas.pop(), spec


def count_areas(reports: list[dict[str, Any]]) -> Counter[str]:
    return Counter(area for report in reports for area, _ in area_specs(report))


def partitions(areas: list[str], count: int) -> Iterator[list[list[str]]]:
    if count == 1:
        yield [areas]
        return
    first, *rest = areas
    for size in range(len(areas) - count + 1):
        for selected in combinations(rest, size):
            remaining = [area for area in rest if area not in selected]
            for tail in partitions(remaining, count - 1):
                yield [[first, *selected], *tail]


def balance(counts: dict[str, int], group_count: int, weights: dict[str, int | float]) -> list[dict[str, Any]]:
    if not 1 <= group_count <= len(counts):
        raise ValueError(f"Group count must be between 1 and {len(counts)} available areas")
    # Integer tenths keep decimal-weight comparisons exact.
    costs = {area: count * round(weights.get(area, 1) * 10) for area, count in counts.items()}
    areas = sorted(counts, key=lambda area: (-costs[area], area))

    def score(groups: list[list[str]]) -> tuple[int, int]:
        totals = [sum(costs[area] for area in group) for group in groups]
        return max(totals), sum(total**2 for total in totals)

    groups = min(partitions(areas, group_count), key=score)
    return [{"group": index, "areas": sorted(group)} for index, group in enumerate(groups, 1)]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--report", type=Path, required=True)
    parser.add_argument("--groups", type=int, required=True)
    parser.add_argument("--group", type=int, required=True)
    args = parser.parse_args()
    if not 1 <= args.group <= args.groups:
        parser.error(f"Group number must be between 1 and {args.groups}")
    try:
        weights = load_weights(WEIGHTS_FILE)
    except (OSError, ValueError) as error:
        print(
            f"::error file={WEIGHTS_FILE}::Cannot load Fulfillment weights: {error}. Using weight 1.",
            file=sys.stderr,
            flush=True,
        )
        weights = {}
    try:
        counts = count_areas(json.loads(args.report.read_text()))
        matrix = balance(counts, args.groups, weights)
    except ValueError as error:
        parser.error(str(error))

    rows = [["Group", "Ginkgo label selector", "Test cases", "Weighted score"]]
    total_cost = 0
    for entry in matrix:
        selector = ",".join(entry["areas"])
        total = sum(counts[area] for area in entry["areas"])
        cost = sum(counts[area] * weights.get(area, 1) for area in entry["areas"])
        total_cost += cost
        rows.append([str(entry["group"]), f"`{selector}`", str(total), f"{cost:.1f}"])
    rows.append(["**Total**", "", f"**{sum(counts.values())}**", f"**{total_cost:.1f}**"])
    widths = [max(map(len, column)) for column in zip(*rows, strict=True)]
    rows.insert(1, ["-" * width for width in widths[:2]] + ["-" * (width - 1) + ":" for width in widths[2:]])
    table = "\n".join(
        f"| {row[0]:<{widths[0]}} | {row[1]:<{widths[1]}} | {row[2]:>{widths[2]}} | {row[3]:>{widths[3]}} |"
        for row in rows
    )
    print(table)
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
        output.write(f"areas={json.dumps(matrix[args.group - 1]['areas'], separators=(',', ':'))}\n")
    with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a") as summary:
        summary.write(table + "\n")


if __name__ == "__main__":
    main()
