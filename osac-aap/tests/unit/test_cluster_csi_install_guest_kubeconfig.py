"""Verify the guest kubeconfig that cluster_csi_install gives the hub controller."""

import base64
import json
import os
from pathlib import Path
import subprocess

import pytest
import yaml


OSAC_AAP = Path(__file__).resolve().parents[2]

# Serves the token Secret and saves the Secret written on the hub.
STUB = """
import json
import os
from ansible.module_utils.basic import AnsibleModule, _load_params

module = AnsibleModule(argument_spec={k: {"type": "raw"} for k in _load_params()})
if MODULE == "k8s_info":
    data = {"token": "dG9rZW4=", "ca.crt": "dG9rZW4tY2E="}
    module.exit_json(changed=False, resources=[{"metadata": {"name": "x"}, "data": data}])
definition = module.params.get("definition") or {}
if "kubeconfig" in (definition.get("data") or {}):
    with open(os.environ["OSAC_CAPTURE"], "w") as capture:
        capture.write(definition["data"]["kubeconfig"])
module.exit_json(changed=True, result=definition)
"""


def guest_cluster(tmp_path, admin_cluster):
    """Run guest_access.yaml and return the cluster entry it generates."""
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    for module in ("k8s", "k8s_info"):
        (modules / f"{module}.py").write_text(f'MODULE = "{module}"\n' + STUB)
    playbook = tmp_path / "run.yml"
    playbook.write_text(
        "---\n"
        "- hosts: localhost\n"
        "  gather_facts: false\n"
        "  tasks:\n"
        "    - ansible.builtin.include_role:\n"
        "        name: osac.service.cluster_csi_install\n"
        "        tasks_from: guest_access.yaml\n"
    )
    admin = {
        "current-context": "admin",
        "contexts": [{"name": "admin", "context": {"cluster": "c", "user": "u"}}],
        "clusters": [{"name": "c", "cluster": {"server": "https://192.0.2.1:6443", **admin_cluster}}],
        "users": [{"name": "u", "user": {}}],
    }
    extra = {
        "cluster_csi_install_guest_kubeconfig": "/dev/null",
        "cluster_csi_install_guest_kubeconfig_content": yaml.safe_dump(admin),
        "_cluster_csi_install_hcp_namespace": "ns-hc",
        "_cluster_csi_install_tenant": "tenant-a",
    }
    capture = tmp_path / "kubeconfig"
    env = os.environ.copy()
    env["ANSIBLE_COLLECTIONS_PATH"] = f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}"
    env["OSAC_CAPTURE"] = str(capture)
    result = subprocess.run(
        ["ansible-playbook", str(playbook), "--extra-vars", json.dumps(extra)],
        cwd=OSAC_AAP, env=env, capture_output=True, text=True, check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    return yaml.safe_load(base64.b64decode(capture.read_text()))["clusters"][0]["cluster"]


SERVER = {"server": "https://192.0.2.1:6443"}


@pytest.mark.parametrize(("admin", "expected"), [
    pytest.param(
        {"certificate-authority-data": "Y2E="},
        {"certificate-authority-data": "Y2E="}, id="verified"),
    pytest.param(
        {}, {"certificate-authority-data": "dG9rZW4tY2E="}, id="ca-from-the-token-secret"),
    pytest.param(
        {"certificate-authority-data": "Y2E=", "tls-server-name": "api.guest.example"},
        {"certificate-authority-data": "Y2E=", "tls-server-name": "api.guest.example"},
        id="tls-server-name"),
    # client-go rejects a CA together with insecure-skip-tls-verify.
    pytest.param(
        {"insecure-skip-tls-verify": True, "certificate-authority-data": "Y2E="},
        {"insecure-skip-tls-verify": True}, id="insecure-without-ca"),
])
def test_guest_cluster_entry(tmp_path, admin, expected):
    assert guest_cluster(tmp_path, admin) == {**SERVER, **expected}
