"""The nightly replaces the CI overlay's source CSI charts with packaged ones.

No source path or :main image may survive the stamp: E2E would then test
something other than what the run ships.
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
DRIVER_REF = "oci://ghcr.io/osac-project/charts/csi-driver@sha256:" + "a" * 64
BACKENDS_REF = "oci://ghcr.io/osac-project/charts/csi-backends@sha256:" + "b" * 64


def test_stamp_replaces_every_source_chart_field(tmp_path: Path) -> None:
    if shutil.which("yq") is None:
        if os.environ.get("CI"):
            pytest.fail("yq is required to stamp the overlay")
        pytest.skip("yq is not installed")
    overlay = tmp_path / "source-csi-charts.yaml"
    shutil.copy(OVERLAY, overlay)
    subprocess.run(
        [
            "bash", "-c", 'source "$1"; stamp_ci_overlay_csi_charts "$2" "$3" "$4" 0.4.2 sha-abc1234',
            "stamp", str(SCRIPT), str(overlay), DRIVER_REF, BACKENDS_REF,
        ],
        check=True, cwd=ROOT,
    )
    assert yaml.safe_load(overlay.read_text())["aap"]["csiCharts"] == {
        "driver": {
            "ref": DRIVER_REF,
            "version": "0.4.2",
            "image": {"repository": "ghcr.io/osac-project/osac-csi-driver", "tag": "sha-abc1234"},
        },
        "backends": {"ref": BACKENDS_REF, "version": "0.4.2"},
    }
