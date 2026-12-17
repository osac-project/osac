"""Protect the operator integration step's Kind node image pin."""

import re
import shlex
from argparse import ArgumentError, ArgumentParser
from itertools import takewhile
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]


def test_operator_infrastructure_uses_pinned_kind_image() -> None:
    workflow = yaml.safe_load((ROOT / ".github/workflows/tests.yml").read_text())
    assert "KIND_NODE_IMAGE" not in (workflow.get("env") or {})
    for job in workflow["jobs"].values():
        assert "KIND_NODE_IMAGE" not in (job.get("env") or {})

    pinned_steps = [
        step
        for job in workflow["jobs"].values()
        for step in job.get("steps", [])
        if "KIND_NODE_IMAGE" in (step.get("env") or {})
    ]
    assert len(pinned_steps) == 1, "Only the operator infrastructure step should set KIND_NODE_IMAGE"
    step = pinned_steps[0]
    assert step.get("if") == "inputs.kind == 'it-osac-operator'"

    # Check the Make invocation without taking arguments from subsequent shell commands.
    script = (step.get("run") or "").replace("\\\n", "")
    first_line = next((line for line in script.splitlines() if line.strip() and not line.lstrip().startswith("#")), "")
    lexer = shlex.shlex(first_line, posix=True, punctuation_chars=";&|")
    lexer.whitespace_split = True
    command = list(takewhile(lambda arg: not re.fullmatch(r"[;&|]+", arg), lexer))
    if command[:1] == ["env"]:
        command = command[1:]
    shell_assignment = re.compile(r"[A-Za-z_][A-Za-z0-9_]*=")
    make = next((index for index, arg in enumerate(command) if not shell_assignment.match(arg)), len(command))
    assert command[make : make + 1] == ["make"]

    # Consume Make options with file or directory operands before checking the goal.
    parser = ArgumentParser(add_help=False, allow_abbrev=False, exit_on_error=False)
    parser.add_argument("-C", "--directory", type=Path, action="append", default=[])
    parser.add_argument("-I", "--include-dir", "-W", "--what-if", "--new-file", "--assume-new")
    parser.add_argument("-o", "--old-file", "--assume-old", action="append", default=[])
    parser.add_argument("-f", "--file", "--makefile", "-E", "--eval", dest="recipe_override")
    parser.add_argument("-B", "-d", "-e", "-i", "-k", "-L", "-p", "-r", "-R", "-s", "-S", "-w", action="store_true")
    parser.add_argument(
        "-n",
        "--just-print",
        "--dry-run",
        "--recon",
        "-q",
        "--question",
        "-t",
        "--touch",
        "-h",
        "--help",
        "-v",
        "--version",
        dest="skip_recipes",
        action="store_true",
    )
    try:
        options, operands = parser.parse_known_args(command[make + 1 :])
    except ArgumentError as exc:
        raise AssertionError("Expected a valid installer Make invocation") from exc

    assert options.recipe_override is None and not options.skip_recipes
    assert options.directory == [Path("osac-installer")]
    assert "install-infra" in operands and "install-infra" not in options.old_file

    make_assignment = re.compile(r"\s*([A-Za-z_][A-Za-z0-9_]*)\s*([:+?!]*=)\s*(.*)")
    values = {}
    for arg in [*command[:make], *operands]:
        match = make_assignment.fullmatch(arg)
        if match:
            name, operator, value = match.groups()
            assert name != "KIND_NODE_IMAGE", "Kind must receive the pin from the workflow step environment"
            if name in {"PLATFORM", "PROFILE"}:
                assert operator in {"=", ":=", "::=", ":::="}
                values[name] = value
    assert values.get("PLATFORM") == "kind"
    assert values.get("PROFILE") == "dev"

    image = step["env"]["KIND_NODE_IMAGE"]
    assert isinstance(image, str)
    assert re.fullmatch(r"quay\.io/osac-project/kind-node:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}@sha256:[0-9a-f]{64}", image)
