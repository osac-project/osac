"""The nightly stamps the vmaas-ci csi-driver overlay to a matching chart and image.

A rebuilt csi-driver runs this commit's source chart with the provisional
image. A pinned one runs its published chart and image, so the new source
chart never runs an older driver binary.
"""

from __future__ import annotations

import os
from pathlib import Path
import shutil
import subprocess

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "osac-installer/scripts/nightly-charts.sh"
OVERLAY = ROOT / "osac-installer/values/vmaas-ci/source-csi-driver.yaml"
CHART_REF = "oci://ghcr.io/osac-project/charts/csi-driver"


def _stamp(tmp_path: Path, needs_build: str) -> dict:
    if shutil.which("yq") is None:
        if os.environ.get("CI"):
            pytest.fail("yq is required to stamp the overlay")
        pytest.skip("yq is not installed")
    overlay = tmp_path / "source-csi-driver.yaml"
    shutil.copy(OVERLAY, overlay)
    subprocess.run(
        [
            "bash", "-c", 'source "$1"; stamp_ci_overlay_csi_driver "$2" "$3" sha-abc1234 0.4.2 "$4"',
            "stamp", str(SCRIPT), str(overlay), needs_build, CHART_REF,
        ],
        check=True, cwd=ROOT,
    )
    return yaml.safe_load(overlay.read_text())["aap"]["csiCharts"]["driver"]


def test_rebuilt_driver_keeps_the_source_chart_with_the_provisional_image(tmp_path: Path) -> None:
    source = yaml.safe_load(OVERLAY.read_text())["aap"]["csiCharts"]["driver"]
    driver = _stamp(tmp_path, "true")
    assert driver["ref"] == source["ref"]
    assert driver["version"] == source["version"]
    assert driver["image"]["tag"] == "sha-abc1234"


def test_pinned_driver_runs_its_published_chart_and_image(tmp_path: Path) -> None:
    driver = _stamp(tmp_path, "false")
    assert driver["ref"] == CHART_REF
    assert driver["version"] == "0.4.2"
    assert driver["image"]["tag"] == "0.4.2"
