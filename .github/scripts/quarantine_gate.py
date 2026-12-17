"""Run a Ginkgo command and let it pass when every failed spec is quarantined.

Usage: quarantine_gate.py --suite <suite id> -- ginkgo run --junit-report=/abs/report.xml ...

The quarantine list (quarantine/quarantine.yml of osac-test-infra, fetched from its main branch) names flaky specs that still run but must not fail the
check. Ginkgo has no non-blocking mode, so the verdict is taken after the run from the JUnit report the
command itself writes (its --junit-report argument). The exit code of the command is kept unless ALL of
these hold, in which case the gate exits 0 and writes the ignored failures to the job summary:

  * the command failed and its JUnit report is fresh (written after the command started);
  * the report has at least one failed spec and no suite-level failure (compile error, timeout,
    interruption, focused specs) and no failed set-up or tear-down node (BeforeSuite and the like);
  * every failed spec matches a quarantine entry of this suite and merely failed or panicked: a spec that
    timed out, was interrupted or aborted, and any run with focused specs, never passes;
  * no plain Go test failed: in a serial run every failing Ginkgo suite prints exactly one `--- FAIL:` line
    (its Go test function), so more such lines than failing suites mean a plain test failed, also in the package
    of a suite that failed on a quarantined spec (a parallel run prints none and does not run them);
  * nothing failed outside the report: Ginkgo's own summary ("Ginkgo ran N suites", "There were
    failures detected in the following suites") must agree with it, so a plain Go test package that
    fails next to a quarantined spec is not hidden. A recursive run (-r) must say --keep-going,
    because without it Ginkgo stops at the first failing suite and the rest never runs.

A missing, stale or unreadable report, or a list that cannot be fetched or does not validate, returns the
command's own exit code: the gate fails closed. The list is fetched only after a failure, so a green run
makes no request. OSAC_QUARANTINE=off turns the gate into a plain pass-through, which flake
detection uses so it still sees the real failures.
"""

from __future__ import annotations

import argparse
import datetime
import http.client
import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET
from dataclasses import dataclass, field
from pathlib import Path

# The list lives in osac-test-infra, not here: a change to it then needs no osac pull request and no osac merge queue.
# GitHub's raw file cache keeps a changed list for up to about five minutes. OSAC_QUARANTINE_LIST (a file or an https URL)
# replaces it, for a trial or an emergency copy.
DEFAULT_SOURCE = "https://raw.githubusercontent.com/osac-project/osac-test-infra/main/quarantine/quarantine.yml"
MAX_LIST_BYTES = 256 * 1024
FETCH_ATTEMPTS = 3
FETCH_TIMEOUT = 10.0
FETCH_PAUSE = 2.0
TICKET = re.compile(r"^OSAC-\d+$")
REQUIRED = ("suite", "test", "ticket", "owner", "since")
# Ginkgo labels a spec "[It] <container text> <spec text> [label, label]".
LABELS_SUFFIX = re.compile(r"\s*\[[^\[\]]*\]$")
NODE_PREFIX = re.compile(r"^\[(\w+)\]\s*")
CLOCK_SKEW = 2.0


class QuarantineError(Exception):
    """The quarantine list or a report cannot be used."""


@dataclass(frozen=True)
class Entry:
    suite: str
    test: str
    ticket: str
    owner: str
    since: datetime.date
    reason: str = ""

    def matches(self, candidates: list[str]) -> bool:
        """True when `test` equals one of the names; `*` is the only wildcard (a test id may hold brackets)."""
        pattern = re.compile(".*".join(re.escape(part) for part in self.test.split("*")), re.DOTALL)
        return any(pattern.fullmatch(candidate) for candidate in candidates)


@dataclass
class Verdict:
    quarantined: list[tuple[str, Entry]] = field(default_factory=list)
    problems: list[str] = field(default_factory=list)

    @property
    def passes(self) -> bool:
        return bool(self.quarantined) and not self.problems


def list_source(explicit: str | os.PathLike[str] | None = None) -> str:
    """Where the list comes from: the argument, else OSAC_QUARANTINE_LIST, else the osac-test-infra default."""
    return str(explicit or os.environ.get("OSAC_QUARANTINE_LIST") or DEFAULT_SOURCE)


def _is_url(source: str) -> bool:
    return urllib.parse.urlparse(source).scheme in {"http", "https"}


def read_source(source: str, *, attempts: int | None = None, pause: float | None = None) -> str:
    """The text of the list: a file, or an https URL fetched with a timeout, a few retries and a size cap.

    Plain http is accepted only for a loopback address (the tests serve the list from one)."""
    if not _is_url(source):
        try:
            return Path(source).read_text()
        except OSError as error:
            raise QuarantineError(f"cannot read {source}: {error}") from error
    parsed = urllib.parse.urlparse(source)
    if parsed.scheme != "https" and parsed.hostname not in {"127.0.0.1", "localhost"}:
        raise QuarantineError(f"the quarantine list must be fetched over https, not {parsed.scheme}")
    attempts = FETCH_ATTEMPTS if attempts is None else attempts
    pause = FETCH_PAUSE if pause is None else pause
    last: Exception | None = None
    for attempt in range(1, attempts + 1):
        try:
            with urllib.request.urlopen(source, timeout=FETCH_TIMEOUT) as response:  # noqa: S310 (scheme checked above)
                body = response.read(MAX_LIST_BYTES + 1)
            if len(body) > MAX_LIST_BYTES:
                raise QuarantineError(f"the quarantine list at {source} is larger than {MAX_LIST_BYTES} bytes")
            return body.decode("utf-8")
        except QuarantineError:
            raise
        except (urllib.error.URLError, OSError, UnicodeDecodeError, TimeoutError, http.client.HTTPException) as error:
            last = error
            if isinstance(error, urllib.error.HTTPError):
                error.close()
            if attempt < attempts:
                time.sleep(pause)
    raise QuarantineError(f"cannot fetch the quarantine list from {source}: {last}")


def _no_duplicate_keys(pairs: list[tuple[object, object]]) -> dict:
    """json object hook that refuses a key repeated in one mapping (the json.loads default keeps the last)."""
    result: dict = {}
    for key, value in pairs:
        if key in result:
            raise QuarantineError(f"the key {key!r} appears twice in one mapping")
        result[key] = value
    return result


def _strict_loader(yaml_module: object) -> type:
    """A safe YAML loader that refuses a key repeated in one mapping: PyYAML would silently keep the last one, so
    `test: narrow` followed by `test: "*"` would quarantine every spec.

    Every original mapping is checked once, merge sources included (`<<: {..}`, `<<: [{..}, {..}]`, `<<: *anchor`), and
    before PyYAML flattens it: flattening moves the merged pairs into the using mapping, and those must never be taken
    for explicit keys (an explicit key may override a merged one)."""
    merge_tag = "tag:yaml.org,2002:merge"

    class Strict(yaml_module.SafeLoader):  # type: ignore[name-defined]
        def _check_keys(self, node, validated):  # type: ignore[no-untyped-def]
            if node in validated:
                return
            validated.add(node)
            seen: set = set()
            merged = False
            for key_node, value_node in node.value:
                if key_node.tag == merge_tag:
                    # One merge key per mapping, with a sequence for several sources: PyYAML would merge a second one
                    # too, and the later source would silently replace the earlier.
                    if merged:
                        raise QuarantineError("the merge key << appears twice in one mapping")
                    merged = True
                    sources = value_node.value if isinstance(value_node, yaml_module.SequenceNode) else [value_node]
                    for source in sources:
                        if isinstance(source, yaml_module.MappingNode):
                            self._check_keys(source, validated)
                    continue
                try:
                    key = self.construct_object(key_node, deep=True)
                    if key in seen:
                        raise QuarantineError(f"the key {key!r} appears twice in one mapping")
                    seen.add(key)
                except TypeError:
                    raise QuarantineError("a mapping key is not a plain scalar") from None

        def construct_mapping(self, node, deep=False):  # type: ignore[no-untyped-def]
            self._check_keys(node, self.__dict__.setdefault("_validated_nodes", set()))
            return super().construct_mapping(node, deep)

    return Strict


def _load_yaml(text: str, source: str = "the quarantine list") -> object:
    try:
        import yaml  # type: ignore[import-untyped]
    except ImportError:
        yq = shutil.which("yq")
        if not yq:
            raise QuarantineError("neither PyYAML nor yq is available to read the quarantine list") from None
        done = subprocess.run([yq, "-o=json", ".", "-"], input=text, capture_output=True, text=True, check=False)
        if done.returncode != 0:
            raise QuarantineError(f"yq could not read {source}: {done.stderr.strip()}")
        return json.loads(done.stdout, object_pairs_hook=_no_duplicate_keys)
    try:
        return yaml.load(text, Loader=_strict_loader(yaml))  # noqa: S506 (a SafeLoader subclass)
    except (yaml.YAMLError, ValueError) as error:
        # ValueError: an unquoted date that does not exist, such as 2026-13-01.
        raise QuarantineError(f"cannot read {source}: {error}") from error


def parse_entries(document: object) -> list[Entry]:
    """The entries of a loaded quarantine list; raises QuarantineError on anything malformed."""
    if not isinstance(document, dict) or document.get("version") != 1:
        raise QuarantineError("the quarantine list must be a mapping with `version: 1`")
    raw = document.get("tests") or []
    if not isinstance(raw, list):
        raise QuarantineError("`tests` must be a list")
    entries: list[Entry] = []
    seen: set[tuple[str, str]] = set()
    for index, item in enumerate(raw, 1):
        where = f"tests[{index}]"
        if not isinstance(item, dict):
            raise QuarantineError(f"{where} must be a mapping")
        unknown = set(item) - {*REQUIRED, "reason"}
        if unknown:
            raise QuarantineError(f"{where} has unknown keys: {', '.join(sorted(str(key) for key in unknown))}")
        missing = [key for key in REQUIRED if not item.get(key)]
        if missing:
            raise QuarantineError(f"{where} is missing: {', '.join(missing)}")
        if not TICKET.match(str(item["ticket"])):
            raise QuarantineError(f"{where} ticket must look like OSAC-1234, got {item['ticket']!r}")
        since = item["since"]
        if isinstance(since, str):
            try:
                since = datetime.date.fromisoformat(since)
            except ValueError:
                raise QuarantineError(f"{where} since must be a YYYY-MM-DD date, got {since!r}") from None
        if not isinstance(since, datetime.date):
            raise QuarantineError(f"{where} since must be a YYYY-MM-DD date, got {since!r}")
        key = (str(item["suite"]), str(item["test"]))
        if key in seen:
            raise QuarantineError(f"{where} repeats suite {key[0]!r} test {key[1]!r}")
        seen.add(key)
        entries.append(
            Entry(
                suite=key[0],
                test=key[1],
                ticket=str(item["ticket"]),
                owner=str(item["owner"]),
                since=since,
                reason=str(item.get("reason") or ""),
            )
        )
    return entries


def load_entries(source: str | os.PathLike[str] | None = None) -> list[Entry]:
    """The entries of the list at `source` (default: see list_source); raises QuarantineError when it cannot be used."""
    where = list_source(source)
    return parse_entries(_load_yaml(read_source(where), where))


def name_candidates(case_name: str) -> list[str]:
    """The names a quarantine entry may use for one JUnit test case: with or without the node type
    prefix ("[It] ") and the trailing label list ("[area:core, billing]")."""
    names = [case_name]
    without_type = NODE_PREFIX.sub("", case_name, count=1)
    names.append(without_type)
    for name in list(names):
        stripped = LABELS_SUFFIX.sub("", name)
        if stripped != name:
            names.append(stripped)
    return list(dict.fromkeys(names))


ANSI = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")
RAN = re.compile(r"^Ginkgo ran (\d+) suites?\b", re.M)
FAILED_HEADER = re.compile(r"^There were failures detected in the following suites:[ \t]*$", re.M)
FAILED_ROW = re.compile(r"^\s*(\S+)\s+(\S+)(?:\s+(\S.*?))?\s*$")
RECURSIVE = {"-r", "--r", "-recursive", "--recursive"}
GO_TEST_FAILURE = re.compile(r"^--- FAIL: ", re.M)
# Ginkgo says it either as a line of its own ("Running in parallel across 2 processes") or, with --succinct, at the end of the
# suite line ("[1797538664] Toy suite - 5/5 specs - 2 procs").
PARALLEL = re.compile(r"^(?:Running in parallel across \d+ processes?|\[\d+\] .*- \d+ procs?\b)", re.M)
# What a spec can do wrong and still be a flake. A timed out, interrupted or aborted spec means the run itself had a
# problem (a hung environment, a stop request, Abort()), which no list may hide.
QUARANTINABLE_FAILURES = {"failed", "panicked"}


@dataclass(frozen=True)
class RunSummary:
    """What Ginkgo says about the whole run: how many suites it ran and the paths of those that failed."""

    suites: int | None
    failed: tuple[str, ...]
    # Paths of the suites Ginkgo could not compile; they have no usable report.
    uncompiled: tuple[str, ...] = ()
    # Top-level `--- FAIL:` lines of go test: one per failing Ginkgo suite and one per failing plain test.
    failed_tests: int = 0
    parallel: bool = False


def parse_summary(output: str) -> RunSummary:
    """Read "Ginkgo ran N suites" and the rows under "There were failures detected in the following suites:".

    A row is `<package> <path>`, with a third `[Compilation failure]` column for a suite that did not build."""
    text = ANSI.sub("", output)
    ran = RAN.search(text)
    failed: list[str] = []
    uncompiled: list[str] = []
    header = FAILED_HEADER.search(text)
    if header:
        for line in text[header.end() :].splitlines()[1:]:
            if not line.strip():
                if failed:
                    break
                continue
            row = FAILED_ROW.match(line)
            if not row:
                break
            failed.append(row.group(2))
            if row.group(3) and "compilation" in row.group(3).lower():
                uncompiled.append(row.group(2))
    return RunSummary(
        int(ran.group(1)) if ran else None,
        tuple(failed),
        tuple(uncompiled),
        len(GO_TEST_FAILURE.findall(text)),
        bool(PARALLEL.search(text)),
    )


def check_summary(summary: RunSummary, command: list[str], suites: list[ET.Element]) -> list[str]:
    """Problems found by comparing Ginkgo's own run summary with the JUnit reports."""
    problems: list[str] = []
    if RECURSIVE & set(command) and "--keep-going" not in command and "-keep-going" not in command:
        problems.append("a recursive run must use --keep-going, or suites after the first failure never run")
    if summary.suites is None:
        problems.append("the output has no 'Ginkgo ran N suites' line: the run did not finish")
        return problems
    if summary.suites > 1 and not summary.failed:
        problems.append(f"Ginkgo ran {summary.suites} suites but does not say which failed")
    # Ginkgo prints the suite paths relative to the directory it ran in, which is also the gate's; the reports hold
    # absolute paths. Compare whole paths, never a suffix: ./foo and ./bar/foo are different suites.
    failing_dirs = {
        os.path.realpath(node.get("package") or "")
        for node in suites
        if node.get("package")
        and any(case.find("failure") is not None or case.find("error") is not None for case in node.iter("testcase"))
    }
    failing_suites = sum(
        1
        for node in suites
        if any(case.find("failure") is not None or case.find("error") is not None for case in node.iter("testcase"))
    )
    expected_lines = 0 if summary.parallel else failing_suites
    if summary.failed_tests != expected_lines:
        problems.append(
            f"{summary.failed_tests} Go test functions failed but {failing_suites} Ginkgo suites have failed specs: "
            "a plain Go test failed"
        )
    for path in summary.uncompiled:
        problems.append(f"suite {path} did not compile")
    for path in summary.failed:
        if path in summary.uncompiled:
            continue
        if os.path.realpath(path) not in failing_dirs:
            problems.append(f"suite {path} failed without failed specs in a JUnit report (plain Go tests, or a build failure)")
    return problems


def evaluate(
    reports: list[Path], entries: list[Entry], suite: str, summary: RunSummary | None = None, command: list[str] | None = None
) -> Verdict:
    """Judge the failures of Ginkgo JUnit reports against the entries of one suite."""
    mine = [entry for entry in entries if entry.suite == suite]
    verdict = Verdict()
    all_suites: list[ET.Element] = []
    for report in reports:
        try:
            root = ET.parse(report).getroot()
        except (OSError, ET.ParseError) as error:
            verdict.problems.append(f"{report.name}: unreadable report ({error})")
            continue
        suites = [root] if root.tag == "testsuite" else [child for child in root if child.tag == "testsuite"]
        all_suites.extend(suites)
        if not suites:
            verdict.problems.append(f"{report.name}: no testsuite in the report")
        for node in suites:
            properties = {
                prop.get("name"): prop.get("value") for prop in node.iter("property") if prop.get("name")
            }
            reason = (properties.get("SpecialSuiteFailureReason") or "").strip()
            suite_name = node.get("name") or report.name
            if properties.get("SuiteHasProgrammaticFocus") == "true":
                verdict.problems.append(f"{suite_name}: the suite has focused specs (FIt/FDescribe), so others did not run")
            if reason:
                verdict.problems.append(f"{suite_name}: suite-level failure: {reason.splitlines()[0]}")
            failed = 0
            for case in node.iter("testcase"):
                if case.find("failure") is None and case.find("error") is None:
                    continue
                failed += 1
                name = case.get("name") or ""
                if not name.startswith("[It]"):
                    verdict.problems.append(f"{suite_name}: a set-up or tear-down node failed: {name}")
                    continue
                kind = (case.find("failure") if case.find("failure") is not None else case.find("error")).get("type")
                if kind not in QUARANTINABLE_FAILURES:
                    verdict.problems.append(f"{suite_name}: a {kind} spec is never quarantined: {name}")
                    continue
                entry = next((e for e in mine if e.matches(name_candidates(name))), None)
                if entry is None:
                    verdict.problems.append(f"{suite_name}: not quarantined: {name}")
                else:
                    verdict.quarantined.append((name, entry))
            if properties.get("SuiteSucceeded") == "false" and not failed and not reason:
                verdict.problems.append(f"{suite_name}: the suite failed but no spec is marked as failed")
    if summary is not None:
        verdict.problems.extend(check_summary(summary, command or [], all_suites))
    return verdict


def report_paths(command: list[str]) -> list[Path]:
    """The --junit-report files named in the command line (relative ones resolve against --output-dir)."""
    paths: list[Path] = []
    output_dir = Path(".")
    for index, arg in enumerate(command):
        for flag in ("--output-dir", "-output-dir"):
            if arg == flag and index + 1 < len(command):
                output_dir = Path(command[index + 1])
            elif arg.startswith(flag + "="):
                output_dir = Path(arg.split("=", 1)[1])
    for index, arg in enumerate(command):
        for flag in ("--junit-report", "-junit-report"):
            value = None
            if arg == flag and index + 1 < len(command):
                value = command[index + 1]
            elif arg.startswith(flag + "="):
                value = arg.split("=", 1)[1]
            if value:
                path = Path(value)
                paths.append(path if path.is_absolute() else output_dir / path)
    return paths


def run_and_capture(command: list[str]) -> tuple[int, str]:
    """Run the command, echo its output as it comes, and return the exit code and the whole output."""
    lines: list[str] = []
    with subprocess.Popen(
        command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace", bufsize=1
    ) as process:
        assert process.stdout is not None
        for line in process.stdout:
            sys.stdout.write(line)
            sys.stdout.flush()
            lines.append(line)
    return process.returncode, "".join(lines)


def summary_table(verdict: Verdict, suite: str, today: datetime.date, source: str = "") -> str:
    rows = ["", f"### Quarantined failures ignored in `{suite}`", "", f"List: {source}" if source else "", "", "| Test | Ticket | Owner | Age (days) |", "|---|---|---|---|"]
    seen: set[str] = set()
    for name, entry in verdict.quarantined:
        if name in seen:
            continue
        seen.add(name)
        test = name.replace("|", "\\|")
        rows.append(f"| {test} | {entry.ticket} | {entry.owner} | {(today - entry.since).days} |")
    rows.append("")
    return "\n".join(rows)


def main(argv: list[str] | None = None) -> int:
    arguments = sys.argv[1:] if argv is None else argv
    if "--" not in arguments:
        print("usage: quarantine_gate.py --suite <id> [--list <file or URL>] -- <command...>", file=sys.stderr)
        return 2
    split = arguments.index("--")
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--suite", required=True)
    parser.add_argument("--list", default=None, help="a file or https URL instead of the osac-test-infra list")
    options = parser.parse_args(arguments[:split])
    command = arguments[split + 1 :]
    if not command:
        print("quarantine_gate.py: no command after --", file=sys.stderr)
        return 2

    started = time.time()
    if os.environ.get("OSAC_QUARANTINE", "on").lower() == "off":
        return subprocess.run(command, check=False).returncode
    code, output = run_and_capture(command)
    if code == 0:
        return code
    code = code if code > 0 else 128 - code

    try:
        entries = load_entries(options.list)
        reports = report_paths(command)
        stale = [path for path in reports if not path.is_file() or path.stat().st_mtime < started - CLOCK_SKEW]
        if not reports or stale:
            print(
                f"quarantine gate: keeping exit code {code}: no fresh JUnit report from the command "
                f"({', '.join(map(str, stale or reports)) or 'no --junit-report argument'})",
                file=sys.stderr,
            )
            return code
        verdict = evaluate(reports, entries, options.suite, parse_summary(output), command)
    except Exception as error:  # noqa: BLE001 (any trouble with the list or a report must keep the failing exit code)
        print(f"quarantine gate: keeping exit code {code}: {error}", file=sys.stderr)
        return code

    if not verdict.passes:
        for problem in verdict.problems:
            print(f"quarantine gate: {problem}", file=sys.stderr)
        print(f"quarantine gate: keeping exit code {code}", file=sys.stderr)
        return code

    table = summary_table(verdict, options.suite, datetime.date.today(), list_source(options.list))
    print(table)
    print(f"::warning title=Quarantined failures::{len({n for n, _ in verdict.quarantined})} failed spec(s) of {options.suite} are quarantined and were ignored")
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as handle:
            handle.write(table + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
