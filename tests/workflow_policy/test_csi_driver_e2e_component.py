"""The VMaaS E2E builds the csi-driver image only for commits whose schema accepts it.

A pull request run comes from the default branch against any commit, so
e2e-pr-vmaas.yml decides per commit and an older commit keeps its components.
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
PR_RUN = ROOT / ".github/workflows/e2e-pr-vmaas.yml"
VMAAS_CI = ROOT / "osac-installer/values/vmaas-ci/instance.yaml"
REPO = "someone/osac"
SHA = "0123456789abcdef0123456789abcdef01234567"


def schema(driver_properties):
    """An umbrella schema whose aap.csiCharts.driver has these properties."""
    driver = {"properties": driver_properties}
    return {"properties": {"aap": {"properties": {"csiCharts": {"properties": {"driver": driver}}}}}}


NEW_SCHEMA = json.dumps(schema({"ref": {}, "version": {}, "image": {}}))


def decide(tmp_path, schema_text, gh_fails=0):
    """Run the pull request's decision step with a stub gh that fails its first gh_fails calls.

    Returns (returncode, output, outputs, gh calls)."""
    step = yaml.safe_load(PR_RUN.read_text())["jobs"]["csi-driver-image"]["steps"][0]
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


@pytest.mark.parametrize(("schema_text", "gh_fails"), [
    ("{not json", 0), ("[1, 2]", 0), ("null", 0), (NEW_SCHEMA, 99),
], ids=["not-json", "array", "null", "every-read-fails"])
def test_fails_when_it_cannot_read_the_schema(tmp_path, schema_text, gh_fails):
    returncode, output, values, _ = decide(tmp_path, schema_text, gh_fails)

    assert returncode != 0
    assert "::error::" in output
    assert "choice" not in values


def test_vmaas_ci_keeps_the_hub_csi_driver_install_on():
    # The CSI install E2E skips when this is off, so turning it off would
    # leave a green suite that tests nothing.
    assert yaml.safe_load(VMAAS_CI.read_text())["operator"]["vmaasCsiDriverInstall"]["enabled"] is True
