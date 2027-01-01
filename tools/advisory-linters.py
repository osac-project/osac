#!/usr/bin/env python3
"""Run the pinned OSAC advisory linters and summarize findings."""

import argparse
import hashlib
import json
import os
import platform
import re
import shlex
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
from collections import Counter
from pathlib import Path


ROOT = Path(__file__).resolve().parent.parent
CACHE_ROOT = Path(
    os.environ.get("RUNNER_TEMP") or os.environ.get("XDG_CACHE_HOME") or Path.home() / ".cache"
) / "osac-advisory-linters"
SHELL_INTERPRETERS = {
    "ash", "bash", "bats", "dash", "ksh", "ksh93", "mksh", "oksh", "pdksh", "sh", "zsh",
}
THIRD_PARTY_PREFIXES = (
    "osac-aap/vendor/",
    "osac-aap/charts/",
    "osac-aap/execution-environment/ansible-builder-scripts/",
)

TOOLS = {
    "ShellCheck": {
        "version": "0.11.0",
        "url": "https://github.com/koalaman/shellcheck/releases/download/v0.11.0/shellcheck-v0.11.0.linux.x86_64.tar.xz",
        "asset_sha256": "8c3be12b05d5c177a04c29e3c78ce89ac86f1595681cab149b65b97c4e227198",
        "binary_sha256": "4da528ddb3a4d1b7b24a59d4e16eb2f5fd960f4bd9a3708a15baddbdf1d5a55b",
        "archive_member": "shellcheck-v0.11.0/shellcheck",
        "version_args": ["--version"],
        "version_marker": "version: 0.11.0",
    },
    "actionlint": {
        "version": "1.7.12",
        "url": "https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_amd64.tar.gz",
        "asset_sha256": "8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8",
        "binary_sha256": "c872d6db8c6bf83a8eaa704fc93999f027d55dffbc63b8a6abdccb47df5f4cd4",
        "archive_member": "actionlint",
        "version_args": ["-version"],
        "version_marker": "1.7.12",
    },
    "Hadolint": {
        "version": "2.16.1",
        "url": "https://github.com/hadolint/hadolint/releases/download/v2.16.1/hadolint-Linux-x86_64",
        "asset_sha256": "a61d39d96e6567f80066a978f37374116392ebae7024f1e09130eb1c96402244",
        "binary_sha256": "a61d39d96e6567f80066a978f37374116392ebae7024f1e09130eb1c96402244",
        "archive_member": None,
        "version_args": ["--version"],
        "version_marker": "2.16.1",
    },
}


def sha256_file(path):
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def check_platform():
    if platform.system() != "Linux" or platform.machine().lower() not in ("x86_64", "amd64"):
        raise RuntimeError("the pinned release assets currently support Linux x86_64")


def verify_version(binary, spec):
    completed = subprocess.run(
        [str(binary), *spec["version_args"]],
        cwd=ROOT,
        check=False,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        timeout=15,
    )
    if completed.returncode != 0 or spec["version_marker"] not in completed.stdout:
        raise RuntimeError(
            "version check failed for {}: {}".format(binary.name, completed.stdout.strip())
        )


def download_asset(url, destination, expected_sha256):
    request = urllib.request.Request(url, headers={"User-Agent": "osac-advisory-linters"})
    digest = hashlib.sha256()
    with urllib.request.urlopen(request, timeout=120) as response, destination.open("wb") as output:
        while True:
            chunk = response.read(1024 * 1024)
            if not chunk:
                break
            digest.update(chunk)
            output.write(chunk)
    actual = digest.hexdigest()
    if actual != expected_sha256:
        destination.unlink(missing_ok=True)
        raise RuntimeError(
            "SHA-256 mismatch for {}: expected {}, got {}".format(
                destination.name, expected_sha256, actual
            )
        )


def extract_binary(asset, spec, destination):
    if spec["archive_member"] is None:
        shutil.copyfile(asset, destination)
    else:
        with tarfile.open(asset, mode="r:*") as archive:
            try:
                member = archive.getmember(spec["archive_member"])
            except KeyError as error:
                raise RuntimeError("verified archive is missing its expected binary") from error
            if not member.isfile():
                raise RuntimeError("verified archive member is not a regular file")
            source = archive.extractfile(member)
            if source is None:
                raise RuntimeError("could not read verified archive member")
            with source, destination.open("wb") as output:
                shutil.copyfileobj(source, output)
    destination.chmod(0o755)
    actual = sha256_file(destination)
    if actual != spec["binary_sha256"]:
        destination.unlink(missing_ok=True)
        raise RuntimeError(
            "binary SHA-256 mismatch: expected {}, got {}".format(
                spec["binary_sha256"], actual
            )
        )


def ensure_cache_directory(cache):
    cache.mkdir(mode=0o700, parents=True, exist_ok=True)
    info = cache.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o022:
        raise RuntimeError(f"cache must be a user-owned directory without group or other write access: {cache}")


def install_tool(name, spec):
    check_platform()
    ensure_cache_directory(CACHE_ROOT)
    binary = CACHE_ROOT / "{}-{}".format(name.lower(), spec["version"])
    try:
        info = binary.lstat()
    except FileNotFoundError:
        info = None
    if (
        info is not None
        and stat.S_ISREG(info.st_mode)
        and info.st_uid == os.getuid()
        and not info.st_mode & 0o022
        and sha256_file(binary) == spec["binary_sha256"]
    ):
        verify_version(binary, spec)
        return binary

    with tempfile.TemporaryDirectory(prefix=".install-", dir=CACHE_ROOT) as temporary:
        asset = Path(temporary) / "asset"
        temporary_binary = Path(temporary) / "binary"
        download_asset(spec["url"], asset, spec["asset_sha256"])
        extract_binary(asset, spec, temporary_binary)
        temporary_binary.replace(binary)
    verify_version(binary, spec)
    return binary


def tracked_paths():
    completed = subprocess.run(
        ["git", "ls-files", "-z"],
        cwd=ROOT,
        check=False,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if completed.returncode != 0:
        raise RuntimeError("git ls-files failed: {}".format(completed.stderr.decode(errors="replace").strip()))
    return [os.fsdecode(item) for item in completed.stdout.split(b"\0") if item]


def is_first_party(path):
    return not path.startswith(THIRD_PARTY_PREFIXES)


def first_party_paths(paths, root=ROOT):
    tracked = set(paths)
    for path in paths:
        if not is_first_party(path):
            continue
        try:
            target = (root / path).resolve(strict=True)
            relative = target.relative_to(root).as_posix()
        except (OSError, RuntimeError, ValueError):
            continue
        if relative in tracked and is_first_party(relative) and target.is_file():
            yield path


def shell_shebang(line):
    if not line.startswith("#!"):
        return False
    try:
        words = shlex.split(line[2:])
    except ValueError:
        return False
    if words and Path(words[0]).name == "env":
        index = 1
        while index < len(words):
            option = words[index]
            if option in ("-u", "--unset", "-C", "--chdir"):
                index += 2
            elif option in ("-S", "--split-string", "-i", "--ignore-environment"):
                index += 1
            elif option == "--":
                index += 1
                break
            else:
                break
        words = words[index:]
        while words and re.fullmatch(r"[A-Za-z_][A-Za-z_0-9]*=.*", words[0]):
            words = words[1:]
    return bool(words and Path(words[0]).name in SHELL_INTERPRETERS)


def shell_inputs(paths, root=ROOT):
    extensions = {".sh", ".bash", ".bats", ".dash", ".ksh", ".zsh"}
    result = []
    for path in paths:
        candidate = Path(path)
        if candidate.suffix.lower() in extensions:
            result.append(path)
            continue
        try:
            with (root / candidate).open("rb") as source:
                first_line = source.readline(4096).decode("utf-8", errors="replace")
        except OSError:
            continue
        if shell_shebang(first_line):
            result.append(path)
    return result


def workflow_inputs(paths):
    return [
        path
        for path in paths
        if path.startswith(".github/workflows/") and path.lower().endswith((".yml", ".yaml"))
    ]


def containerfile_inputs(paths):
    result = []
    for path in paths:
        name = Path(path).name
        if name == "Containerfile" or name.startswith("Containerfile."):
            result.append(path)
    return result


def parse_findings(tool, output):
    if not output.strip():
        return []
    if tool == "actionlint":
        try:
            data = json.loads(output)
        except json.JSONDecodeError:
            data = [json.loads(line) for line in output.splitlines() if line.strip()]
    else:
        data = json.loads(output)
    if isinstance(data, dict):
        data = [data]
    if not isinstance(data, list):
        raise ValueError("expected a JSON array of findings")
    if any(not isinstance(item, dict) or not isinstance(item.get("message"), str) for item in data):
        raise ValueError("finding output has an unexpected shape")
    return data


def linter_argument(path):
    if not Path(path).is_absolute() and path.startswith("-"):
        return "./{}".format(path)
    return path


def run_linter(tool, binary, files, shellcheck=None):
    files = [linter_argument(path) for path in files]
    if tool == "ShellCheck":
        command = [str(binary), "--severity=warning", "--format=json", *files]
    elif tool == "actionlint":
        command = [str(binary), "-format", "{{json .}}"]
        if shellcheck is not None:
            command.extend(["-shellcheck", str(shellcheck)])
        command.extend(files)
    else:
        command = [str(binary), "--format", "json", *files]

    started = time.perf_counter()
    try:
        completed = subprocess.run(
            command,
            cwd=ROOT,
            check=False,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            errors="replace",
            timeout=300,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        return {"findings": [], "seconds": time.perf_counter() - started, "error": str(error)}

    seconds = time.perf_counter() - started
    errors = []
    try:
        findings = parse_findings(tool, completed.stdout)
    except ValueError as error:
        findings = []
        errors.append("could not parse diagnostics: {}".format(error))
        if completed.stdout.strip():
            errors.append("stdout: {}".format(completed.stdout.strip()[:2000]))
    if completed.returncode not in (0, 1):
        errors.append("unexpected exit status {}".format(completed.returncode))
    elif completed.returncode == 1 and not findings:
        errors.append("exit status 1 without machine-readable findings")
    if completed.stderr.strip():
        errors.append("stderr: {}".format(completed.stderr.strip()))
    return {"findings": findings, "seconds": seconds, "error": "; ".join(errors) or None}


def make_fixture(directory, name, content):
    path = directory / name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")
    return path


def run_self_tests(binaries):
    reports = {}
    errors = []
    if linter_argument("--example.sh") != "./--example.sh":
        errors.append("linter paths beginning with '-' were not made option-safe")
        reports["linter path option safety"] = {"findings": 0, "error": errors[-1]}
    else:
        reports["linter path option safety"] = {
            "findings": 0,
            "status": "option-like repository path is passed as a filename",
            "seconds": 0.0,
        }
    with tempfile.TemporaryDirectory(prefix="osac-advisory-lint-fixtures-") as temporary:
        directory = Path(temporary)
        repo = directory / "tracked"
        bats = make_fixture(repo, "bats-test", "#!/usr/bin/env bats\n")
        make_fixture(repo, "python", "#!/opt/bash-tools/bin/python3\n")
        make_fixture(repo, "korn-shell", "#!/usr/bin/env -S -i -u REVIEW_VAR -C / -- MODE=test oksh -e\n")
        vendored = make_fixture(repo, "osac-aap/vendor/script.sh", "#!/bin/sh\n")
        outside = make_fixture(directory, "outside", "#!/bin/sh\n")
        (repo / "Containerfile.external").symlink_to(outside)
        (repo / "vendored.sh").symlink_to(vendored)
        (repo / "tracked.sh").symlink_to(bats)
        paths = ["bats-test", "python", "korn-shell", "Containerfile.external",
                 "vendored.sh", "tracked.sh", "osac-aap/vendor/script.sh"]
        selected = list(first_party_paths(paths, repo))
        if shell_inputs(selected, repo) == ["bats-test", "korn-shell", "tracked.sh"] and not containerfile_inputs(selected):
            reports["input scope"] = {"findings": 0, "status": "interpreter and tracked-path fixtures passed"}
        else:
            errors.append("shell interpreter or tracked-path filtering did not match fixture expectations")
            reports["input scope"] = {"findings": 0, "error": errors[-1]}

        shell_clean = make_fixture(
            directory,
            "shell/clean.sh",
            "#!/usr/bin/env bash\n"
            "set -eu\n"
            "printf '%s\\n' \"${VALUE:-ok}\"\n",
        )
        shell_bad = make_fixture(directory, "shell/bad.sh", "#!/usr/bin/env bash\necho \"~/foo\"\n")
        workflow_clean = make_fixture(
            directory,
            "workflow/clean.yml",
            "name: advisory-lint-self-test\n"
            "on: push\n"
            "jobs:\n"
            "  clean:\n"
            "    runs-on: ubuntu-latest\n"
            "    steps:\n"
            "      - run: printf '%s\\n' ok\n",
        )
        workflow_bad = make_fixture(
            directory,
            "workflow/bad-inline-shell.yml",
            "name: advisory-lint-self-test\n"
            "on: push\n"
            "jobs:\n"
            "  bad:\n"
            "    runs-on: ubuntu-latest\n"
            "    steps:\n"
            "      - run: printf '%s\\n' $VALUE\n",
        )
        workflow_invalid = make_fixture(
            directory,
            "workflow/invalid-schema.yml",
            "name: advisory-lint-self-test\non: push\njobs: []\n",
        )
        container_clean = make_fixture(
            directory,
            "container/clean.Containerfile",
            "FROM alpine:3.20\nCMD [\"sh\"]\n",
        )
        container_bad = make_fixture(
            directory,
            "container/bad.Containerfile",
            "FROM alpine:latest\nUSER root\n",
        )

        tests = [
            ("ShellCheck clean", "ShellCheck", shell_clean, set()),
            ("ShellCheck warning", "ShellCheck", shell_bad, {"2088"}),
            ("actionlint clean", "actionlint", workflow_clean, set()),
            ("actionlint inline shell", "actionlint", workflow_bad, {"shellcheck"}),
            ("actionlint invalid workflow", "actionlint", workflow_invalid, None),
            ("Hadolint clean", "Hadolint", container_clean, set()),
            ("Hadolint findings", "Hadolint", container_bad, {"DL3002", "DL3007"}),
        ]
        for case, tool, fixture, expected_rules in tests:
            started = time.perf_counter()
            try:
                result = run_linter(
                    tool,
                    binaries[tool],
                    [str(fixture)],
                    shellcheck=binaries["ShellCheck"] if tool == "actionlint" else None,
                )
                if result.get("error"):
                    raise RuntimeError(result["error"])
                findings = result["findings"]
                rules = set()
                for finding in findings:
                    if tool == "ShellCheck":
                        rules.add(str(finding.get("code", "unknown")))
                    elif tool == "actionlint":
                        rules.add(str(finding.get("kind", "unknown")))
                    else:
                        rules.add(str(finding.get("code", "unknown")))
                if expected_rules == set() and findings:
                    raise RuntimeError("clean fixture produced findings: {}".format(sorted(rules)))
                if expected_rules is not None and expected_rules and not (rules & expected_rules):
                    raise RuntimeError("bad fixture did not produce expected rule(s): {}".format(sorted(expected_rules)))
                if expected_rules is None and not findings:
                    raise RuntimeError("invalid workflow fixture produced no actionlint findings")
                classification = "clean" if not findings else "reported finding(s), exit remains advisory"
                reports[case] = {
                    "seconds": time.perf_counter() - started,
                    "findings": len(findings),
                    "status": classification,
                }
            except (RuntimeError, ValueError) as error:
                message = "{} fixture check failed: {}".format(tool, error)
                errors.append(message)
                reports[case] = {"seconds": time.perf_counter() - started, "findings": 0, "error": message}
    return reports, errors


def finding_rule(tool, finding):
    if tool == "actionlint":
        return str(finding.get("kind", "unknown"))
    code = finding.get("code", "unknown")
    if tool == "ShellCheck":
        return "SC{}".format(code)
    return str(code)


def finding_file(tool, finding):
    return str(finding.get("filepath" if tool == "actionlint" else "file", "<unknown>"))


def flatten_console(value):
    text = re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]", "", str(value))
    return " ".join(text.split())


def markdown_code_span(value):
    text = flatten_console(value)
    longest = max((len(run) for run in re.findall(r"`+", text)), default=0)
    fence = "`" * (longest + 1)
    return "{} {} {}".format(fence, text, fence)


def safe_table_cell(value):
    text = flatten_console(value)
    text = text.replace("\\", "\\\\")
    text = text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")
    for character in "|[]()!":
        text = text.replace(character, "\\" + character)
    return text


def render_summary(scan_results, self_tests, errors):
    all_findings = sum(len(result.get("findings", [])) for result in scan_results.values())
    incomplete = bool(errors) or any(result.get("error") for result in scan_results.values())
    if incomplete:
        overall = "INCOMPLETE — see tool status and logs"
    elif not scan_results:
        overall = "Fixture checks passed; repository scan not run"
    elif all_findings:
        overall = "Completed with findings (advisory; nonblocking)"
    else:
        overall = "Clean — no findings"

    lines = [
        "## Advisory linters",
        "",
        "**Overall status:** {}".format(overall),
        "",
        "| Tool | Version | Result | Files scanned | Findings | Files with findings | Duration |",
        "|---|---:|---|---:|---:|---:|---:|",
    ]
    for tool, result in scan_results.items():
        findings = result.get("findings", [])
        files_scanned = result.get("files_scanned", 0)
        if result.get("error"):
            state = "INCOMPLETE: {}".format(result["error"])
        elif findings:
            state = "findings (advisory)"
        else:
            state = "clean"
        unique_files = len({finding_file(tool, finding) for finding in findings})
        lines.append(
            "| {} | {} | {} | {} | {} | {} | {:.3f}s |".format(
                tool,
                TOOLS[tool]["version"],
                safe_table_cell(state),
                files_scanned,
                len(findings),
                unique_files,
                result.get("seconds", 0.0),
            )
        )
    if not scan_results:
        lines.append("| All tools | pinned versions | not run (self-test only) | — | — | — | — |")

    lines.extend(["", "### Fixture self-tests", ""])
    if self_tests:
        for name, result in self_tests.items():
            state = result.get("error") or result.get("status", "INCOMPLETE")
            lines.append(
                "- {}: {}; {} finding(s), {:.3f}s".format(
                    markdown_code_span(name),
                    markdown_code_span(state),
                    result.get("findings", 0),
                    result.get("seconds", 0.0),
                )
            )
    else:
        lines.append("- Not run")

    for tool, result in scan_results.items():
        findings = result.get("findings", [])
        if not findings:
            continue
        rules = Counter(finding_rule(tool, finding) for finding in findings)
        files = Counter(finding_file(tool, finding) for finding in findings)
        lines.extend(["", "### {} breakdown".format(tool), "", "Rules:"])
        lines.extend(
            "- {}: {}".format(markdown_code_span(rule), count)
            for rule, count in sorted(rules.items())
        )
        lines.append("Files:")
        lines.extend(
            "- {}: {}".format(markdown_code_span(path), count)
            for path, count in sorted(files.items())
        )

    if errors:
        lines.extend(["", "### Incomplete checks", ""])
        lines.extend("- {}".format(markdown_code_span(error)) for error in errors)

    lines.extend(["", "Repository-scan findings are printed in workflow logs. Findings do not fail the required `CI` check.", ""])
    return "\n".join(lines), incomplete


def publish_summary(summary):
    print(summary)
    destination = os.environ.get("GITHUB_STEP_SUMMARY")
    if not destination:
        return None
    try:
        with Path(destination).open("a", encoding="utf-8") as output:
            output.write(summary)
    except OSError as error:
        return "could not write GitHub step summary: {}".format(error)
    return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--self-test-only",
        action="store_true",
        help="run clean and known-bad temporary fixtures without scanning the repository",
    )
    args = parser.parse_args()

    binaries = {}
    errors = []
    for tool, spec in TOOLS.items():
        try:
            binaries[tool] = install_tool(tool, spec)
        except Exception as error:  # A setup failure is advisory but must not look clean.
            message = "{} setup incomplete: {}".format(tool, error)
            print(flatten_console(message), file=sys.stderr)
            errors.append(message)

    self_tests = {}
    if len(binaries) == len(TOOLS):
        self_tests, self_test_errors = run_self_tests(binaries)
        for name, result in self_tests.items():
            if result.get("error"):
                print(flatten_console(result["error"]), file=sys.stderr)
            else:
                print(
                    "Fixture {}: {}; {} finding(s)".format(
                        name, result["status"], result["findings"]
                    )
                )
        errors.extend(self_test_errors)
    else:
        errors.append("fixture self-tests incomplete because not all pinned tools were available")

    scan_results = {}
    if not args.self_test_only:
        try:
            paths = list(first_party_paths(tracked_paths()))
            selected = {
                "ShellCheck": shell_inputs(paths),
                "actionlint": workflow_inputs(paths),
                "Hadolint": containerfile_inputs(paths),
            }
        except Exception as error:
            selected = {tool: [] for tool in TOOLS}
            errors.append("could not enumerate tracked inputs: {}".format(error))

        for tool in TOOLS:
            files = selected[tool]
            result = {"files_scanned": len(files), "findings": [], "seconds": 0.0, "error": None}
            if tool not in binaries:
                result["error"] = "pinned tool unavailable"
            elif tool == "actionlint" and "ShellCheck" not in binaries:
                result["error"] = "pinned ShellCheck dependency unavailable; inline shell was not checked"
            elif not files:
                result["error"] = "no tracked first-party inputs found"
            else:
                actual = run_linter(
                    tool,
                    binaries[tool],
                    files,
                    shellcheck=binaries.get("ShellCheck") if tool == "actionlint" else None,
                )
                result.update(actual)
            scan_results[tool] = result
            for finding in result["findings"]:
                message = " ".join(finding.get("message", "").split())
                print(
                    "{}: {}:{}: {}: {}".format(
                        flatten_console(tool),
                        flatten_console(finding_file(tool, finding)),
                        flatten_console(finding.get("line", "?")),
                        flatten_console(finding_rule(tool, finding)),
                        flatten_console(message),
                    )
                )
            if result.get("error"):
                message = "{} scan incomplete: {}".format(tool, result["error"])
                print(flatten_console(message), file=sys.stderr)
                errors.append(message)
    summary, incomplete = render_summary(scan_results, self_tests, errors)
    summary_error = publish_summary(summary)
    if summary_error:
        print(flatten_console(summary_error), file=sys.stderr)
        incomplete = True
    return 1 if incomplete else 0


if __name__ == "__main__":
    sys.exit(main())
