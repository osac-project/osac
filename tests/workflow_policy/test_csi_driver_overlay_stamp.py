"""The nightly stamps the CI source CSI overlay to matching charts and image.

A rebuilt csi-driver runs this commit's source charts with the provisional
image. A pinned one runs its published charts and image, so the new source
charts never run an older driver binary.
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
OVERLAY = ROOT / "osac-installer/values/source-csi-charts.yaml"
DRIVER_REF = "oci://ghcr.io/osac-project/charts/csi-driver"
BACKENDS_REF = "oci://ghcr.io/osac-project/charts/csi-backends"


def _stamp(tmp_path: Path, needs_build: str) -> dict:
    if shutil.which("yq") is None:
        if os.environ.get("CI"):
            pytest.fail("yq is required to stamp the overlay")
        pytest.skip("yq is not installed")
    overlay = tmp_path / "source-csi-charts.yaml"
    shutil.copy(OVERLAY, overlay)
    subprocess.run(
        [
            "bash", "-c", 'source "$1"; stamp_ci_overlay_csi_driver "$2" "$3" sha-abc1234 0.4.2 "$4" "$5"',
            "stamp", str(SCRIPT), str(overlay), needs_build, DRIVER_REF, BACKENDS_REF,
        ],
        check=True, cwd=ROOT,
    )
    return yaml.safe_load(overlay.read_text())["aap"]["csiCharts"]


def test_rebuilt_driver_keeps_the_source_charts_with_the_provisional_image(tmp_path: Path) -> None:
    expected = yaml.safe_load(OVERLAY.read_text())["aap"]["csiCharts"]
    expected["driver"]["image"]["tag"] = "sha-abc1234"
    assert _stamp(tmp_path, "true") == expected


def test_pinned_driver_runs_its_published_charts_and_image(tmp_path: Path) -> None:
    charts = _stamp(tmp_path, "false")
    assert charts["driver"]["image"].pop("tag") == "0.4.2"
    del charts["driver"]["image"]
    assert charts == {
        "driver": {"ref": DRIVER_REF, "version": "0.4.2"},
        "backends": {"ref": BACKENDS_REF, "version": "0.4.2"},
    }
