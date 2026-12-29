"""Optional local image smoke test for the conformance Containerfile."""

from __future__ import annotations

import os
import subprocess
from pathlib import Path

import pytest

from tests.conformance.image import runtime_command

pytestmark = pytest.mark.skipif(
    os.environ.get("OSAC_CONFORMANCE_IMAGE_TEST") != "1",
    reason="set OSAC_CONFORMANCE_IMAGE_TEST=1 to build the local conformance image",
)


def test_containerfile_builds_and_starts(tmp_path: Path) -> None:
    runtime = runtime_command()
    if runtime is None:
        pytest.skip("neither podman nor docker is installed")
    # tests/conformance/unit/<this file>: the repository root is three parents up.
    repo = Path(__file__).resolve().parents[3]
    tag = f"osac-conformance:test-{tmp_path.name}"
    release = "0.0.1"
    build = subprocess.run(
        [
            runtime,
            "build",
            "--build-arg",
            f"OSAC_RELEASE={release}",
            "-f",
            "tests/conformance/Containerfile",
            "-t",
            tag,
            ".",
        ],
        cwd=repo,
        text=True,
        capture_output=True,
        check=False,
    )
    assert build.returncode == 0, f"image build failed: {build.stderr[-2000:]}"
    run = subprocess.run([runtime, "run", "--rm", tag, "--help"], text=True, capture_output=True, check=False)
    assert run.returncode == 0, run.stderr
    ip_version = subprocess.run(
        [runtime, "run", "--rm", "--entrypoint", "ip", tag, "-V"], text=True, capture_output=True, check=False
    )
    assert ip_version.returncode == 0, ip_version.stderr
    label = subprocess.run(
        [runtime, "image", "inspect", "--format", '{{index .Config.Labels "org.osac.conformance.release"}}', tag],
        text=True,
        capture_output=True,
        check=False,
    )
    assert label.returncode == 0, label.stderr
    assert label.stdout.strip() == release
