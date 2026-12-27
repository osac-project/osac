"""csi_driver_install fails clearly when the platform namespace has no CA bundle to copy."""

import json
import os
from pathlib import Path
import subprocess
import sys

import pytest
import yaml


OSAC_AAP = Path(__file__).resolve().parents[2]
ROLE = OSAC_AAP / "collections/ansible_collections/osac/service/roles/csi_driver_install"
PEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"


def require_task():
    tasks = yaml.safe_load((ROLE / "tasks/main.yaml").read_text())
    return next(t for t in tasks if t.get("name") == "Require the fulfillment CA bundle in the platform namespace")


def run(tmp_path, data):
    playbook = tmp_path / "run.json"
    playbook.write_text(json.dumps([{"hosts": "localhost", "gather_facts": False,
                                     "vars_files": [str(ROLE / "defaults/main.yaml")], "tasks": [require_task()]}]))
    inputs = tmp_path / "inputs.json"
    inputs.write_text(json.dumps({
        "ansible_connection": "local", "ansible_python_interpreter": sys.executable,
        "csi_driver_install_enabled": True, "_csi_driver_install_dispatched_servable": ["lvms"],
        "_csi_driver_install_ca_bundle_info": {"resources": [{"data": data}] if data is not None else []},
    }))
    return subprocess.run(
        ["ansible-playbook", "-i", "localhost,", "-e", f"@{inputs}", str(playbook)], cwd=OSAC_AAP,
        env={**os.environ, "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg")},
        capture_output=True, text=True, timeout=120, check=False,
    )


@pytest.mark.parametrize("data", [None, {}, {"bundle.pem": ""}, {"ca.crt": PEM}])
def test_a_missing_or_empty_source_bundle_fails_clearly(tmp_path, data):
    result = run(tmp_path, data)
    assert result.returncode != 0
    assert "osac/ca-bundle" in result.stdout
    assert "bundle.pem" in result.stdout


def test_a_present_source_bundle_passes(tmp_path):
    result = run(tmp_path, {"bundle.pem": PEM})
    assert result.returncode == 0, result.stdout + result.stderr
