"""Protect the operator integration step's Kind node image pin."""

import re
import shlex
from itertools import pairwise, takewhile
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
    assignment = re.compile(r"[A-Za-z_][A-Za-z0-9_]*=")
    make = next((index for index, arg in enumerate(command) if not assignment.match(arg)), len(command))
    assert command[make : make + 1] == ["make"]
    make_args = command[make + 1 :]
    assert "install-infra" in make_args
    assert (
        "-Cosac-installer" in make_args
        or "--directory=osac-installer" in make_args
        or any(
            option in {"-C", "--directory"} and Path(directory) == Path("osac-installer")
            for option, directory in pairwise(make_args)
        )
    )
    values = dict(arg.split("=", 1) for arg in command if assignment.match(arg))
    assert values.get("PLATFORM") == "kind"
    assert values.get("PROFILE") == "dev"

    image = step["env"]["KIND_NODE_IMAGE"]
    assert isinstance(image, str)
    assert re.fullmatch(r"quay\.io/osac-project/kind-node:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}@sha256:[0-9a-f]{64}", image)
