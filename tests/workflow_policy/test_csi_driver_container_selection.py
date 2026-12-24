"""The csi-driver E2E finds the driver container whatever image it runs.

The PR and merge-queue suites build the driver into a localhost image, so
the tests must select the container by name, not by image.
"""

from __future__ import annotations

import os
from pathlib import Path
import shutil
import subprocess

import pytest
import yaml

from tests.e2e.vmaas.csi_driver import driver_container

ROOT = Path(__file__).resolve().parents[2]
CHART = ROOT / "osac-csi-driver/charts/csi-driver"
BUILT_IMAGE = "localhost/component-7-pr"


def _rendered_pod_specs() -> dict[str, dict]:
    helm = shutil.which("helm")
    if helm is None:
        if os.environ.get("CI"):
            pytest.fail("helm is required to render the csi-driver chart")
        pytest.skip("helm is not installed")
    rendered = subprocess.run(
        [
            helm, "template", "csi-driver", str(CHART),
            "--set", f"image.repository={BUILT_IMAGE}",
            "--set-string", "image.tag=12345",
            "--set", "image.pullPolicy=IfNotPresent",
        ],
        check=True, capture_output=True, text=True,
    ).stdout
    return {
        doc["metadata"]["name"]: doc["spec"]["template"]["spec"]
        for doc in yaml.safe_load_all(rendered)
        if doc and doc["kind"] in ("Deployment", "DaemonSet")
    }


@pytest.mark.parametrize("workload", ["csi-driver-controller", "csi-driver-node"])
def test_selects_the_driver_container_of_a_built_image(workload: str) -> None:
    container = driver_container(_rendered_pod_specs()[workload])
    assert container["name"] == "osac-csi-driver"
    assert container["image"] == f"{BUILT_IMAGE}:12345"
