"""Check that csi_driver_install refuses to install without a chart version.

An lvms-only dispatch installs the driver too, so it must be checked the same way.
"""

import json
import os
from pathlib import Path
import subprocess
import sys

import pytest


OSAC_AAP = Path(__file__).resolve().parents[2]


def run_role(tmp_path, provider, chart_version):
    playbook = tmp_path / "run.json"
    playbook.write_text(json.dumps([{
        "hosts": "localhost", "gather_facts": False,
        "vars": {"ansible_connection": "local", "ansible_python_interpreter": sys.executable},
        "tasks": [{
            "name": "Install the driver",
            "ansible.builtin.include_role": {"name": "osac.service.csi_driver_install"},
            "vars": {
                "csi_driver_install_enabled": True,
                "csi_driver_install_chart_version": chart_version,
                "csi_driver_install_tiers": [
                    {"name": "local", "protocol": "block", "provider": provider, "backend_id": "b1"},
                ],
            },
        }],
    }]))
    env = {k: v for k, v in os.environ.items() if not k.startswith("OSAC_CSI_")}
    env.update({
        "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
        "ANSIBLE_COLLECTIONS_PATH": f"{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
        "ANSIBLE_FORCE_COLOR": "false",
        # No cluster: any task after the check fails instead of reaching one.
        "KUBECONFIG": str(tmp_path / "missing.kubeconfig"),
    })
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook)], cwd=OSAC_AAP,
        env=env, capture_output=True, text=True, timeout=120, check=False,
    )
    return result.returncode, result.stdout + result.stderr


@pytest.mark.parametrize("provider", ["lvms", "vast"])
@pytest.mark.parametrize("chart_version", ["", "  "])
def test_refuses_an_install_without_a_chart_version(tmp_path, provider, chart_version):
    returncode, output = run_role(tmp_path, provider, chart_version)

    assert returncode != 0
    assert "OSAC_CSI_DRIVER_CHART_VERSION" in output, output[-3000:]
