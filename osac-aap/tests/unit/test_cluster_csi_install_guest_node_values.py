"""Verify the guest node values that cluster_csi_install guest_node.yaml builds."""

import json
import os
from pathlib import Path
import subprocess

import pytest
import yaml


OSAC_AAP = Path(__file__).resolve().parents[2]

# Reports the guest node release from OSAC_RELEASE (JSON), or none.
HELM_INFO_STUB = """
import json
import os
from ansible.module_utils.basic import AnsibleModule, _load_params

module = AnsibleModule(argument_spec={k: {"type": "raw"} for k in _load_params()})
module.exit_json(changed=False, **json.loads(os.environ["OSAC_RELEASE"]))
"""

# Stands in for osac.templates.osac_csi_storage and saves the values it gets.
INSTALL_DRIVER_STUB = """---
- name: Save the extra values
  ansible.builtin.copy:
    content: "{{ osac_csi_driver_extra_values | to_json }}"
    dest: "{{ lookup('env', 'OSAC_CAPTURE') }}"
    mode: "0600"
"""


def guest_values(tmp_path, release, extra_values=None):
    """Run guest_node.yaml and return the extra values given to install_driver."""
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    (modules / "helm_info.py").write_text(HELM_INFO_STUB)
    tasks = tmp_path / "ansible_collections/osac/templates/roles/osac_csi_storage/tasks"
    tasks.mkdir(parents=True)
    (tasks / "install_driver.yaml").write_text(INSTALL_DRIVER_STUB)
    playbook = tmp_path / "run.yml"
    playbook.write_text(
        "---\n"
        "- hosts: localhost\n"
        "  gather_facts: false\n"
        "  tasks:\n"
        "    - ansible.builtin.include_role:\n"
        "        name: osac.service.cluster_csi_install\n"
        "        tasks_from: guest_node.yaml\n"
    )
    extra = {
        "cluster_csi_install_guest_kubeconfig": "/dev/null",
        "_cluster_csi_install_tenant": "tenant-a",
        "cluster_csi_install_node_extra_values": extra_values or {},
    }
    capture = tmp_path / "values.json"
    env = os.environ.copy()
    env["ANSIBLE_COLLECTIONS_PATH"] = f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}"
    env["OSAC_RELEASE"] = json.dumps(release)
    env["OSAC_CAPTURE"] = str(capture)
    result = subprocess.run(
        ["ansible-playbook", str(playbook), "--extra-vars", json.dumps(extra)],
        cwd=OSAC_AAP, env=env, capture_output=True, text=True, check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    return yaml.safe_load(capture.read_text())


VAST = {"vast": {"enabled": True}}


@pytest.mark.parametrize("release", [
    pytest.param({}, id="no-status"),
    pytest.param({"status": {}}, id="empty-status"),
    pytest.param({"status": {"values": {}}}, id="no-values"),
    pytest.param({"status": {"values": {"mode": "guestNode"}}}, id="no-vendors"),
])
def test_first_install_sets_only_the_mode(tmp_path, release):
    assert guest_values(tmp_path, release) == {"mode": "guestNode"}


def test_rerun_keeps_the_installed_vendors(tmp_path):
    release = {"status": {"values": {"mode": "guestNode", "vendors": VAST}}}
    assert guest_values(tmp_path, release) == {"mode": "guestNode", "vendors": VAST}


def test_extra_values_cannot_set_vendors_or_mode(tmp_path):
    extra = {"image": {"tag": "lab"}, "vendors": VAST, "mode": "hubController"}
    assert guest_values(tmp_path, {}, extra) == {"image": {"tag": "lab"}, "mode": "guestNode"}
