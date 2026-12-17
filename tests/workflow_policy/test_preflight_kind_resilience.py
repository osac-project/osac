"""Kind-creation contracts for the osac-installer preflight legs."""

from __future__ import annotations

from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
KIND_ACTION = "helm/kind-action@ea822c7bf1874f08e5a491df991c228edffc3376"  # v1.15.2
UPLOAD_ARTIFACT = "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9"  # v7
# Every preflight leg (helm3, helm322 and helm4) shares this one condition.
PREFLIGHT = "startsWith(inputs.kind, 'it-osac-installer-preflight')"
CREATE_SCRIPT = ".github/scripts/create-kind-cluster.sh"


def _load(path: str) -> dict:
    """Load a repository-relative YAML file."""
    return yaml.safe_load((ROOT / path).read_text())


def _preflight_steps() -> list[dict]:
    """Return the Tests workflow steps that run on every preflight leg."""
    steps = _load(".github/workflows/tests.yml")["jobs"]["run"]["steps"]
    return [step for step in steps if step.get("if") == PREFLIGHT]


def test_the_preflight_leg_installs_kind_exactly_once_and_only_installs() -> None:
    """Install kind separately so the retrying script owns cluster creation."""
    matches = [step for step in _preflight_steps() if str(step.get("uses", "")).startswith("helm/kind-action@")]
    assert len(matches) == 1, "exactly one helm/kind-action step may run on the preflight legs"
    step = matches[0]
    assert step["uses"] == KIND_ACTION, "keep the pinned kind-action"
    assert step["with"]["install_only"] is True, "kind-action itself must not create the one-shot cluster"
    assert (step["with"]["version"], step["with"]["kubectl_version"]) == ("v0.31.0", "v1.35.0")


def test_the_preflight_leg_creates_the_cluster_with_the_retry_script() -> None:
    """Create the cluster through the retry script instead of a one-shot action."""
    matches = [step for step in _preflight_steps() if step.get("name") == "Create Kind cluster"]
    assert len(matches) == 1, "exactly one 'Create Kind cluster' step may run on the preflight legs"
    step = matches[0]
    assert step["run"].strip() == CREATE_SCRIPT, "the run step must call the script and nothing else"
    assert "uses" not in step, "the retries must live in the script, not in kind-action"
    assert (ROOT / CREATE_SCRIPT).is_file()


def test_a_failed_or_cancelled_preflight_run_uploads_the_kind_creation_evidence() -> None:
    """Keep the retained node's etcd and apiserver output as an artifact."""
    steps = _load(".github/workflows/tests.yml")["jobs"]["run"]["steps"]
    matches = [
        step for step in steps
        if str((step.get("with") or {}).get("name", "")).startswith("kind-create-failure-evidence")
    ]
    assert matches, "a step must upload the kind-create-failure-evidence artifact"
    assert len(matches) == 1, "exactly one evidence upload step may exist"
    step = matches[0]
    assert steps[-1] is step, "the evidence upload must be the job's last step"
    assert step["uses"] == UPLOAD_ARTIFACT, "reuse the upload-artifact pin the rest of the file uses"
    # cancelled() too: a leg killed by its own timeout-minutes ends as
    # cancelled, and that scenario's evidence must survive.
    assert f"{PREFLIGHT} && (failure() || cancelled())" == step["if"], "upload on failure or cancellation only"
    name = step["with"]["name"]
    assert "${{ inputs.kind }}" in name and "${{ inputs.artifact_suffix }}" in name
    assert step["with"]["path"] == "${{ runner.temp }}/kind-create-evidence"
    assert step["with"]["retention-days"] == 1
    assert step["with"]["if-no-files-found"] == "ignore"


def test_the_preflight_legs_allow_the_retry_loop_the_time_it_needs() -> None:
    """The retry loop's bounded worst case must fit the leg timeout."""
    legs = _load(".github/ci-tests.yml")
    preflight = [leg for leg in legs if str(leg.get("kind", "")).startswith("it-osac-installer-preflight")]
    assert len(preflight) == 3, "three preflight legs (helm3, helm322, helm4)"
    for leg in preflight:
        assert leg["timeout"] >= 30, (
            f"{leg['kind']}: timeout must cover three bounded attempts (~18m) plus the preflight test"
        )
