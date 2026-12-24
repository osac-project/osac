"""The VMaaS E2E builds the csi-driver image only for commits whose schema accepts it.

A pull request run comes from the default branch against any commit, so
e2e-pr-vmaas.yml decides per commit and an older commit keeps its components.
The merge queue follows a suite by its deepest jobs, so the called workflow
must not hold a job that can finish before the E2E job is listed.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
import re
import stat
import subprocess

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
SUITE = ROOT / ".github/workflows/e2e-vmaas-full-install.yml"
PR_RUN = ROOT / ".github/workflows/e2e-pr-vmaas.yml"
REPO = "someone/osac"
SHA = "0123456789abcdef0123456789abcdef01234567"
CSI_COMPONENT = {
    "repo": REPO, "ref": SHA, "containerfile": "osac-csi-driver/Containerfile", "context": ".",
    "imageKey": "aap.csiCharts.driver.image.repository",
}


def jobs(path):
    return yaml.safe_load(path.read_text())["jobs"]


def schema(driver_properties):
    """An umbrella schema whose aap.csiCharts.driver has these properties."""
    driver = {"properties": driver_properties}
    return {"properties": {"aap": {"properties": {"csiCharts": {"properties": {"driver": driver}}}}}}


def decide(tmp_path, schema_text, gh_fails=0):
    """Run the pull request's decision step with a stub gh that fails its first gh_fails calls.

    Returns (returncode, output, outputs, gh calls)."""
    step = jobs(PR_RUN)["csi-driver-image"]["steps"][0]
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    body = tmp_path / "schema.json"
    body.write_text(schema_text)
    calls = tmp_path / "gh-calls"
    calls.write_text("")
    gh = bin_dir / "gh"
    gh.write_text(
        "#!/usr/bin/env bash\n"
        f'printf "%s\\n" "$*" >> "{calls}"\n'
        f'[[ $(wc -l < "{calls}") -le {gh_fails} ]] && {{ echo "HTTP 502" >&2; exit 1; }}\n'
        f'cat "{body}"\n'
    )
    gh.chmod(gh.stat().st_mode | stat.S_IEXEC)
    outputs = tmp_path / "outputs"
    outputs.touch()
    env = {"PATH": f"{bin_dir}:{os.environ['PATH']}", "GITHUB_OUTPUT": str(outputs), "GH_TOKEN": "unused",
           "REPO": REPO, "SHA": SHA}
    result = subprocess.run(["bash", "-c", step["run"]], env=env, capture_output=True, text=True, check=False)
    values = dict(line.split("=", 1) for line in outputs.read_text().splitlines())
    return result.returncode, result.stdout + result.stderr, values, calls.read_text().splitlines()


def components(choice):
    """The suite's components list for this csi-driver-image input (None when it is not called)."""
    text = jobs(SUITE)["e2e-vmaas-full-install"]["with"]["components"]
    text = text.replace("${{ inputs.repo || github.repository }}", REPO)
    text = text.replace("${{ inputs.sha || github.sha }}", SHA)
    appended = re.search(r"\$\{\{ inputs\.csi-driver-image != 'skip' && format\('(.*?)', "
                         r"inputs\.repo \|\| github\.repository, inputs\.sha \|\| github\.sha\) \|\| '' \}\}",
                         text, re.S)
    assert appended, "the csi-driver component is not appended from the csi-driver-image input"
    fragment = ""
    if choice != "skip":
        fragment = appended.group(1).replace("{{", "{").replace("}}", "}").replace("{0}", REPO).replace("{1}", SHA)
    return json.loads(text.replace(appended.group(0), fragment))


@pytest.mark.parametrize("choice", ["build", None])
def test_the_suite_builds_the_image_by_default(choice):
    assert components(choice)[-1] == CSI_COMPONENT


def test_the_suite_leaves_the_image_out_when_told():
    assert components("skip")[-1]["imageKey"] == "metering.echoAdapter.image.repository"


def test_the_suite_has_no_job_ahead_of_its_e2e_job():
    # A job that ends first would be the deepest listed `vmaas / ...` job of a
    # merge queue run for a moment, and read as a passed suite. Without `needs`,
    # a failed job of the caller cannot skip it either.
    assert list(jobs(SUITE)) == ["e2e-vmaas-full-install"]
    assert "needs" not in jobs(SUITE)["e2e-vmaas-full-install"]


def test_the_pull_request_run_passes_its_decision_to_the_suite():
    pr_jobs = jobs(PR_RUN)
    # The suite line follows jobs named `vmaas` or `vmaas / ...`; the decision is not one of them.
    shown = pr_jobs["csi-driver-image"].get("name", "csi-driver-image")
    assert shown != "vmaas" and not shown.startswith("vmaas / ")
    assert "csi-driver-image" in pr_jobs["vmaas"]["needs"]
    assert pr_jobs["vmaas"]["with"]["csi-driver-image"] == "${{ needs.csi-driver-image.outputs.choice }}"


NEW_SCHEMA = json.dumps(schema({"ref": {}, "version": {}, "image": {}}))


def test_builds_the_image_when_the_schema_accepts_it(tmp_path):
    returncode, output, values, calls = decide(tmp_path, NEW_SCHEMA)

    assert returncode == 0, output
    assert f"repos/{REPO}/contents/osac-installer/charts/osac/values.schema.json?ref={SHA}" in calls[0]
    assert values["choice"] == "build"


@pytest.mark.parametrize("old_schema", [
    schema({"ref": {}, "version": {}}),
    {"properties": {"aap": {"properties": {"instanceGroups": {}}}}},
])
def test_leaves_the_image_out_for_an_older_commit(tmp_path, old_schema):
    returncode, output, values, _ = decide(tmp_path, json.dumps(old_schema))

    assert returncode == 0, output
    assert values["choice"] == "skip"


def test_retries_a_failed_read(tmp_path):
    returncode, output, values, calls = decide(tmp_path, NEW_SCHEMA, gh_fails=2)

    assert returncode == 0, output
    assert len(calls) == 3
    assert values["choice"] == "build"


def test_fails_when_every_read_fails(tmp_path):
    returncode, output, values, calls = decide(tmp_path, NEW_SCHEMA, gh_fails=99)

    assert returncode != 0
    assert len(calls) == 4
    assert "::error::Could not read" in output
    assert "choice" not in values


@pytest.mark.parametrize("schema_text", ["{not json", "[1, 2]", "null", '"schema"'])
def test_fails_when_the_schema_is_not_readable(tmp_path, schema_text):
    returncode, output, values, _ = decide(tmp_path, schema_text)

    assert returncode != 0
    assert "::error::" in output
    assert "choice" not in values
