"""Protect the operator integration step's Kind node image pin."""

import re
import shlex
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]


def test_operator_infrastructure_uses_pinned_kind_image() -> None:
    workflow = yaml.safe_load((ROOT / ".github/workflows/tests.yml").read_text())
    assert "KIND_NODE_IMAGE" not in workflow.get("env", {})
    for job in workflow["jobs"].values():
        assert "KIND_NODE_IMAGE" not in job.get("env", {})

    pinned_steps = [
        (name, step)
        for name, job in workflow["jobs"].items()
        for step in job.get("steps", [])
        if "KIND_NODE_IMAGE" in step.get("env", {})
    ]
    assert len(pinned_steps) == 1, "Only the operator infrastructure step should set KIND_NODE_IMAGE"
    job_name, step = pinned_steps[0]
    assert job_name == "run"
    assert step["if"] == "inputs.kind == 'it-osac-operator'"
    command = "make -C osac-installer install-infra PLATFORM=kind PROFILE=dev NS=osac"
    assert shlex.split(step["run"]) == command.split()
    assert re.fullmatch(
        r"quay\.io/osac-project/kind-node:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}@sha256:[0-9a-f]{64}",
        step["env"]["KIND_NODE_IMAGE"],
    )
