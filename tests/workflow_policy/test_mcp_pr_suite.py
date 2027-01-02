"""Workflow contracts for the manual MCP PR E2E suite."""

from __future__ import annotations

from pathlib import Path

import yaml
from _workflow_selector import evaluate_selector

ROOT = Path(__file__).resolve().parents[2]
SHA = "a" * 40


def _load(path: str) -> dict:
    """Load a repository-relative YAML file."""
    return yaml.safe_load((ROOT / path).read_text())


def _selection(expression: str, *, suite: str) -> str:
    """Evaluate a selector with the context of a pull-request run."""
    return evaluate_selector(
        expression,
        {"github.event_name": "workflow_call", "inputs.sha": SHA, "inputs.tier": "", "inputs.test-suite": suite},
    )


def test_mcp_pr_runs_select_the_mcp_suite_and_marker() -> None:
    """Keep the standalone MCP suite separate from required VMaaS coverage."""
    workflow = _load(".github/workflows/e2e-vmaas-full-install.yml")
    inputs = workflow["jobs"]["e2e-vmaas-full-install"]["with"]
    default_suite = workflow[True]["workflow_call"]["inputs"]["test-suite"]["default"]

    assert _selection(inputs["test-suite"], suite=default_suite) == "vmaas"
    assert _selection(inputs["test-marker"], suite=default_suite) == "sanity"
    assert _selection(inputs["test-suite"], suite="mcp") == "mcp"
    assert _selection(inputs["test-marker"], suite="mcp") == "mcp"


def test_mcp_is_registered_as_a_manual_only_pr_suite() -> None:
    """Register the MCP suite without adding it to the merge queue."""
    policy = _load(".github/e2e-policy.yml")
    workflow = _load(".github/workflows/e2e-pr-mcp.yml")
    job = policy["jobs"]["e2e-mcp"]

    assert job["suite"] == "mcp"
    assert job["workflow"] == "e2e-pr-mcp.yml"
    assert job["manual_only"] is True
    assert list(workflow[True]) == ["workflow_dispatch"]
    assert workflow["jobs"]["mcp"]["with"]["test-suite"] == "mcp"
