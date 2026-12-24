"""Run csi_driver_install's converged pre-check on its own: a release on another image must not read as converged."""

import json
import os
from pathlib import Path
import subprocess
import sys

import pytest
import yaml


OSAC_AAP = Path(__file__).resolve().parents[2]
TASKS = OSAC_AAP / "collections/ansible_collections/osac/service/roles/csi_driver_install/tasks/main.yaml"
FULFILLMENT = {"endpoint": "fulfillment-internal-api.osac:8001"}


def precheck_task():
    tasks = yaml.safe_load(TASKS.read_text())
    flat = [t for task in tasks for t in [task, *task.get("block", [])]]
    return next(t for t in flat if t.get("name") == "Determine whether this dispatch is already fully converged")


def converged(tmp_path, deployed_image, wanted_image):
    """Whether the pre-check calls an lvms-only release with deployed_image converged."""
    values = {"controller": {"vendorControllers": "lvms=none", "fulfillment": FULFILLMENT}}
    if deployed_image is not None:
        values["image"] = deployed_image
    output = tmp_path / "converged.json"
    playbook = tmp_path / "run.json"
    playbook.write_text(json.dumps([{
        "hosts": "localhost", "gather_facts": False,
        "vars": {
            "ansible_connection": "local", "ansible_python_interpreter": sys.executable,
            "csi_driver_install_chart_version": "1.2.3",
            "csi_driver_install_image": wanted_image,
            "csi_driver_install_provider_vendor_names": {},
            "_csi_driver_install_precheck_status": {"chart": "csi-driver-1.2.3", "values": values},
            "_csi_driver_install_expected_fulfillment": FULFILLMENT,
            "_csi_driver_install_dispatched_servable": ["lvms"],
            "_csi_driver_install_dispatched_vendors": [],
        },
        "tasks": [
            precheck_task(),
            {"name": "Save", "ansible.builtin.copy": {
                "content": "{{ _csi_driver_install_converged | to_json }}", "dest": str(output), "mode": "0600"}},
        ],
    }]))
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook)], cwd=OSAC_AAP,
        env={**os.environ, "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg")},
        capture_output=True, text=True, timeout=60, check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    return json.loads(output.read_text())


def test_a_release_without_an_override_stays_converged(tmp_path):
    assert converged(tmp_path, None, {}) is True


def test_the_same_image_stays_converged(tmp_path):
    image = {"repository": "localhost/component-7-pr", "tag": "1", "pullPolicy": "IfNotPresent"}
    assert converged(tmp_path, dict(image), image) is True


@pytest.mark.parametrize("deployed", [
    None,
    {"repository": "ghcr.io/osac-project/osac-csi-driver", "tag": "1"},
    {"repository": "localhost/component-7-pr", "tag": "0"},
])
def test_another_image_is_not_converged(tmp_path, deployed):
    assert converged(tmp_path, deployed, {"repository": "localhost/component-7-pr", "tag": "1"}) is False


def test_only_the_fields_set_are_compared(tmp_path):
    deployed = {"repository": "ghcr.io/osac-project/osac-csi-driver", "tag": "sha-1dac21b", "pullPolicy": "Always"}
    assert converged(tmp_path, deployed, {"tag": "sha-1dac21b"}) is True
