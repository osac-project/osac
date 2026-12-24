"""The VMaaS E2E builds the csi-driver image only for commits whose schema accepts it.

The workflow runs from the default branch against any commit, so an older
commit must keep its components list unchanged.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
import stat
import subprocess

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github/workflows/e2e-vmaas-full-install.yml"
REPO = "someone/osac"
SHA = "0123456789abcdef0123456789abcdef01234567"


def jobs():
    return yaml.safe_load(WORKFLOW.read_text())["jobs"]


def schema(driver_properties):
    """An umbrella schema whose aap.csiCharts.driver has these properties."""
    driver = {"properties": driver_properties}
    return {"properties": {"aap": {"properties": {"csiCharts": {"properties": {"driver": driver}}}}}}


def decide(tmp_path, schema_text, gh_fails=False):
    """Run the decision step with a stub gh; return (returncode, output, outputs)."""
    step = jobs()["csi-driver-component"]["steps"][0]
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    gh = bin_dir / "gh"
    body = tmp_path / "schema.json"
    body.write_text(schema_text)
    gh.write_text(
        "#!/usr/bin/env bash\n"
        f'printf "%s\\n" "$*" > "{tmp_path}/gh-args"\n'
        + ("exit 1\n" if gh_fails else f'cat "{body}"\n')
    )
    gh.chmod(gh.stat().st_mode | stat.S_IEXEC)
    outputs = tmp_path / "outputs"
    outputs.touch()
    env = {
        "PATH": f"{bin_dir}:{os.environ['PATH']}",
        "GITHUB_OUTPUT": str(outputs),
        "GH_TOKEN": "unused",
        "REPO": REPO,
        "SHA": SHA,
    }
    result = subprocess.run(["bash", "-c", step["run"]], env=env, capture_output=True, text=True, check=False)
    values = dict(line.split("=", 1) for line in outputs.read_text().splitlines())
    return result.returncode, result.stdout + result.stderr, values


def components(fragment):
    """The e2e job's components list with this run's values filled in."""
    text = jobs()["e2e-vmaas-full-install"]["with"]["components"]
    text = text.replace("${{ inputs.repo || github.repository }}", REPO)
    text = text.replace("${{ inputs.sha || github.sha }}", SHA)
    text = text.replace("${{ needs.csi-driver-component.outputs.component }}", fragment)
    return json.loads(text)


def test_builds_the_image_when_the_schema_accepts_it(tmp_path):
    returncode, output, values = decide(tmp_path, json.dumps(schema({"ref": {}, "version": {}, "image": {}})))

    assert returncode == 0, output
    assert f"repos/{REPO}/contents/osac-installer/charts/osac/values.schema.json?ref={SHA}" in (
        tmp_path / "gh-args").read_text()
    listed = components(values["component"])
    assert listed[-1] == {
        "repo": REPO, "ref": SHA, "containerfile": "osac-csi-driver/Containerfile", "context": ".",
        "imageKey": "aap.csiCharts.driver.image.repository",
    }


@pytest.mark.parametrize("old_schema", [
    schema({"ref": {}, "version": {}}),
    {"properties": {"aap": {"properties": {"instanceGroups": {}}}}},
])
def test_keeps_the_components_of_an_older_commit(tmp_path, old_schema):
    returncode, output, values = decide(tmp_path, json.dumps(old_schema))

    assert returncode == 0, output
    assert values["component"] == ""
    assert [c["imageKey"] for c in components(values["component"])][-1] == "metering.echoAdapter.image.repository"


@pytest.mark.parametrize("schema_text,gh_fails", [
    ("", True),
    ("{not json", False),
    ("[1, 2]", False),
])
def test_fails_when_the_schema_cannot_be_read(tmp_path, schema_text, gh_fails):
    returncode, output, values = decide(tmp_path, schema_text, gh_fails=gh_fails)

    assert returncode != 0
    assert "::error::" in output
    assert "component" not in values


def test_reads_the_schema_without_checking_out_code():
    job = jobs()["csi-driver-component"]

    assert job["permissions"] == {"contents": "read"}
    assert all("uses" not in step for step in job["steps"])
    assert jobs()["e2e-vmaas-full-install"]["needs"] == ["csi-driver-component"]
