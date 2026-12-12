#!/usr/bin/env python3
"""List the modes each job and step of osac-build-and-publish.yaml runs in.

The workflow has two modes, nightly and release. .github/pipeline-modes.yaml
holds the only per-mode configuration; `prepare` publishes it as outputs and
jobs gate on `needs.prepare.outputs.<key>`. This check:

- prints every job, and every step that differs from its job, with the modes
  it runs in;
- fails when one that does not run in both modes has no reason under
  `differences` in that file, or when a reason names something that does run
  in both modes or does not exist;
- fails when the workflow compares `inputs.mode` anywhere but the `config`
  step of `prepare`, or reads a configuration key that is not defined, or
  defines one nothing reads.

A job's modes come from the top-level `&&` terms of its `if`: a comparison of
a configuration output, and `needs.<job>.result == 'success'` of a job that
does not run in every mode. Anything else, including a term inside parentheses,
is taken as true, so the listing says where a job may run.

Run with PyYAML: uv run --no-project --with pyyaml==6.0.3 python <this file>
"""

import re
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github/workflows/osac-build-and-publish.yaml"
MODES_FILE = ROOT / ".github/pipeline-modes.yaml"
MODES = ("nightly", "release")

COMPARISON = re.compile(
    r"(?:needs\.prepare|steps\.config)\.outputs\.([a-z-]+)\s*(==|!=)\s*'([^']*)'"
)
JOB_SUCCEEDED = re.compile(r"needs\.([a-z0-9-]+)\.result\s*==\s*'success'")
CONFIG_READ = re.compile(r"(?:needs\.prepare|steps\.config)\.outputs\.([a-z-]+)")


def top_level_terms(expression):
    """Split an expression on `&&` outside parentheses and string literals."""
    terms, depth, quoted, start = [], 0, False, 0
    for i, char in enumerate(expression):
        if char == "'":
            quoted = not quoted
        elif quoted:
            continue
        elif char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
        elif depth == 0 and expression.startswith("&&", i):
            terms.append(expression[start:i])
            start = i + 2
    terms.append(expression[start:])
    return [term.strip() for term in terms if term.strip()]


def modes_allowed(condition, config, modes_of_job):
    """Modes in which the top-level terms of `condition` can hold."""
    allowed = set(MODES)
    for term in top_level_terms(str(condition or "")):
        comparison = COMPARISON.fullmatch(term)
        if comparison:
            key, operator, value = comparison.groups()
            if key not in config:
                raise ValueError(f"`{key}` is not a configuration key (in `{term}`)")
            allowed &= {
                mode
                for mode in MODES
                if (config[key][mode] == value) == (operator == "==")
            }
            continue
        succeeded = JOB_SUCCEEDED.fullmatch(term)
        if succeeded and succeeded.group(1) in jobs_known(modes_of_job):
            allowed &= modes_of_job(succeeded.group(1))
            continue
        # A term that reads a configuration key in any other form would be
        # taken as true. A group in parentheses is left alone, as documented.
        if not term.startswith("(") and any(
            key in config for key in CONFIG_READ.findall(term)
        ):
            raise ValueError(
                f"unsupported condition `{term}`: compare the key with == or != "
                "to a quoted string"
            )
    return allowed


def jobs_known(modes_of_job):
    return modes_of_job.known


def strings(node):
    """Every string in a parsed YAML value."""
    if isinstance(node, str):
        yield node
    elif isinstance(node, dict):
        for value in node.values():
            yield from strings(value)
    elif isinstance(node, list):
        for value in node:
            yield from strings(value)


def check_config(config, errors):
    if not isinstance(config, dict) or not config:
        errors.append(f"{MODES_FILE.name}: `config` must be a non-empty mapping")
        return {}
    valid = {}
    for key, values in config.items():
        if not isinstance(values, dict) or set(values) != set(MODES):
            errors.append(f"config.{key}: needs exactly the modes {', '.join(MODES)}")
            continue
        for mode, value in values.items():
            if not isinstance(value, str) or "\n" in value:
                errors.append(
                    f"config.{key}.{mode}: must be a single-line string "
                    "(quote true, false and empty values)"
                )
                break
        else:
            valid[key] = values
    return valid


def main():
    workflow = yaml.safe_load(WORKFLOW.read_text())
    modes_file = yaml.safe_load(MODES_FILE.read_text())
    jobs = workflow["jobs"]
    errors = []
    config = check_config(modes_file.get("config"), errors)
    differences = modes_file.get("differences") or {}

    # `prepare` exposes each configuration key as an output of the same name;
    # every key must be exposed, and read by some job or step.
    exposed = {}
    for output, value in (jobs["prepare"].get("outputs") or {}).items():
        for key in re.findall(r"steps\.config\.outputs\.([a-z-]+)", str(value)):
            exposed[output] = key
            if key not in config:
                errors.append(f"prepare.outputs.{output}: `{key}` is not defined under `config`")
            elif key != output:
                errors.append(f"prepare.outputs.{output}: expose `{key}` under its own name")
    for key in sorted(set(config) - set(exposed.values())):
        errors.append(f"config.{key}: `prepare` does not expose it as an output")
    used = set()
    for name, job in jobs.items():
        body = {key: value for key, value in job.items() if not (name == "prepare" and key == "outputs")}
        for text in strings(body):
            used.update(key for key in CONFIG_READ.findall(text) if key in exposed)
            for key in re.findall(r"steps\.config\.outputs\.([a-z-]+)", text):
                if key not in config:
                    errors.append(f"{name}: reads the undefined configuration key `{key}`")
    for key in sorted(set(config) - used):
        errors.append(f"config.{key}: nothing in the workflow reads it")

    # A misspelled `needs.prepare.outputs.<name>` reads as an empty string.
    prepare_outputs = set(jobs["prepare"].get("outputs") or {})
    for name, job in jobs.items():
        for text in strings(job):
            for key in re.findall(r"needs\.prepare\.outputs\.([a-z-]+)", text):
                if key not in prepare_outputs:
                    errors.append(f"{name}: reads `needs.prepare.outputs.{key}`, which prepare does not define")

    # The mode is compared in one place only.
    for name, job in jobs.items():
        for index, step in enumerate(job.get("steps") or []):
            if name == "prepare" and step.get("id") == "config":
                continue
            if any("inputs.mode" in text for text in strings(step)):
                errors.append(f"{name}: step {index + 1} reads `inputs.mode`; use a configuration key")
        outside_steps = {key: value for key, value in job.items() if key != "steps"}
        if any("inputs.mode" in text for text in strings(outside_steps)):
            errors.append(f"{name}: reads `inputs.mode`; use a configuration key")

    # Modes per job, following `needs.<job>.result == 'success'` terms.
    job_modes = {}

    def safe_modes(name, condition):
        try:
            return modes_allowed(condition, config, resolve)
        except ValueError as error:
            errors.append(f"{name}: {error}")
            return set(MODES)

    def resolve(name):
        if name not in job_modes:
            job_modes[name] = set(MODES)  # guards a cycle; GitHub rejects one anyway
            job_modes[name] = safe_modes(name, jobs[name].get("if"))
        return job_modes[name]

    resolve.known = jobs.keys()
    rows = []
    for name, job in jobs.items():
        modes = resolve(name)
        rows.append((name, modes))
        for step in job.get("steps") or []:
            step_modes = modes & safe_modes(name, step.get("if"))
            if step_modes != modes:
                rows.append((f"{name}::{step.get('name', step.get('id', '?'))}", step_modes))

    width = max(len(name) for name, _ in rows)
    print(f"{'job or step'.ljust(width)}  nightly  release")
    for name, modes in rows:
        cells = ["yes" if mode in modes else "-" for mode in MODES]
        print(f"{name.ljust(width)}  {cells[0]:<7}  {cells[1]}")

    differing = {name: modes for name, modes in rows if modes != set(MODES)}
    for name, modes in differing.items():
        if not modes:
            errors.append(f"{name}: runs in no mode")
        reason = differences.get(name)
        if not isinstance(reason, str) or not reason.strip():
            errors.append(f"{name}: runs only in {', '.join(sorted(modes)) or 'no mode'} and has no reason under `differences`")
    for name in differences:
        if name not in dict(rows):
            errors.append(f"differences.{name}: no such job or step")
        elif name not in differing:
            errors.append(f"differences.{name}: runs in both modes; remove the reason")

    print(f"\n{len(differing)} of {len(rows)} jobs and steps differ between the modes.")
    if errors:
        print("\nFAILED:", file=sys.stderr)
        for error in errors:
            print(f"- {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
