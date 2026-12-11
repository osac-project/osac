"""Verify ensure_csi_backends.yaml passes explicit VAST protocol flags to Helm."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


OSAC_AAP = Path(__file__).resolve().parents[2]

K8S_INFO_STUB = """
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "api_version": {"type": "str"},
    "kind": {"type": "str"},
    "name": {"type": "str"},
    "namespace": {"type": "str"},
})
if module.params.get("name"):
    module.exit_json(
        changed=False,
        resources=[{"status": {"availableReplicas": 1}}],
    )
module.exit_json(changed=False, resources=[])
"""

K8S_STUB = """
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "state": {"type": "str"},
    "definition": {"type": "dict"},
})
module.exit_json(changed=False)
"""

HELM_RECORDER = """
import json
import os
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "name": {"type": "str"},
    "chart_ref": {"type": "str"},
    "chart_version": {"type": "str"},
    "release_namespace": {"type": "str"},
    "create_namespace": {"type": "bool"},
    "release_state": {"type": "str"},
    "release_values": {"type": "dict"},
})
with open(os.environ["OSAC_HELM_CAPTURE"], "a") as capture:
    capture.write(json.dumps(module.params) + "\\n")
module.exit_json(changed=True)
"""


def run_ensure_csi_backends(unique_providers):
    """Run ensure_csi_backends.yaml with stubbed k8s/helm modules and return captured calls."""
    with tempfile.TemporaryDirectory() as tmp:
        tmp_path = Path(tmp)
        modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
        modules.mkdir(parents=True)
        (modules / "k8s_info.py").write_text(K8S_INFO_STUB)
        (modules / "k8s.py").write_text(K8S_STUB)
        (modules / "helm.py").write_text(HELM_RECORDER)

        capture = tmp_path / "helm.jsonl"
        playbook = tmp_path / "run.yml"
        playbook.write_text(
            "---\n"
            "- hosts: localhost\n"
            "  gather_facts: false\n"
            "  vars:\n"
            f"    _unique_providers: {json.dumps(unique_providers)}\n"
            "    storage_provider_csi_backends_enabled: true\n"
            "  tasks:\n"
            "    - ansible.builtin.include_role:\n"
            "        name: osac.service.storage_provider\n"
            "        tasks_from: ensure_csi_backends.yaml\n"
        )

        env = os.environ.copy()
        env["ANSIBLE_COLLECTIONS_PATH"] = f"{tmp_path}:{OSAC_AAP / 'collections'}"
        env["OSAC_HELM_CAPTURE"] = str(capture)
        result = subprocess.run(
            ["ansible-playbook", str(playbook)],
            cwd=OSAC_AAP,
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        if result.returncode != 0:
            raise AssertionError(
                f"ansible-playbook failed ({result.returncode}):\n"
                f"STDOUT:\n{result.stdout}\nSTDERR:\n{result.stderr}"
            )
        return [json.loads(line) for line in capture.read_text().splitlines() if line]


class TestEnsureCSIBackendsValues(unittest.TestCase):
    def test_vast_enables_block_protocol_explicitly(self):
        calls = run_ensure_csi_backends(["vast"])
        self.assertEqual(len(calls), 1)
        values = calls[0]["release_values"]
        self.assertIs(values["vast"]["enabled"], True)
        self.assertEqual(
            values["vast"]["protocols"],
            {"block": {"enabled": True}, "nfs": {"enabled": False}},
        )

    def test_non_vast_keeps_vast_and_protocols_disabled(self):
        calls = run_ensure_csi_backends(["netapp"])
        self.assertEqual(len(calls), 1)
        values = calls[0]["release_values"]
        self.assertIs(values["trident"]["enabled"], True)
        self.assertIs(values["vast"]["enabled"], False)
        self.assertEqual(
            values["vast"]["protocols"],
            {"block": {"enabled": False}, "nfs": {"enabled": False}},
        )


if __name__ == "__main__":
    unittest.main()
