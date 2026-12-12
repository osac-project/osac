"""Run the real lvms_storage CaaS install against an LVMCluster that ends Failed."""

import json
import os
import subprocess
import sys
from pathlib import Path

OSAC_AAP = Path(__file__).resolve().parents[2]
REASON = "failed to create/extend volume group vg1: vg1 does not exist and no available devices"

K8S_STUB = """
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "kubeconfig": {"type": "str"},
    "validate_certs": {"type": "bool", "default": True},
    "state": {"type": "str"},
    "definition": {"type": "dict"},
})
module.exit_json(changed=False)
"""

K8S_INFO_STUB = """
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "kubeconfig": {"type": "str"},
    "validate_certs": {"type": "bool", "default": True},
    "api_version": {"type": "str"},
    "kind": {"type": "str"},
    "name": {"type": "str"},
    "namespace": {"type": "str"},
    "label_selectors": {"type": "list", "elements": "str"},
})
kind = module.params["kind"]
reason = %s
if kind == "ClusterServiceVersion":
    resources = [{"status": {"phase": "Succeeded"}}]
elif kind == "LVMCluster":
    resources = [{
        "metadata": {"name": "lvms-cluster"},
        "status": {
            "state": "Failed",
            "conditions": [
                {"type": "ResourcesAvailable", "status": "False", "message": reason},
            ],
            "deviceClassStatuses": [
                {"name": "vg1", "nodeStatus": [
                    {"node": "worker-0", "status": "Failed", "reason": reason},
                ]},
            ],
        },
    }]
else:
    resources = []
module.exit_json(changed=False, resources=resources)
""" % json.dumps(REASON)


def test_failed_lvmcluster_reason_is_in_the_failure_message(tmp_path):
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    (modules / "k8s.py").write_text(K8S_STUB)
    (modules / "k8s_info.py").write_text(K8S_INFO_STUB)

    kubeconfig = tmp_path / "guest.kubeconfig"
    kubeconfig.write_text("apiVersion: v1\nkind: Config\n")
    playbook = tmp_path / "lvms-failed-cluster.json"
    playbook.write_text(
        json.dumps(
            [
                {
                    "name": "Install LVMS on a guest whose LVMCluster fails",
                    "hosts": "localhost",
                    "gather_facts": False,
                    "vars": {
                        "ansible_connection": "local",
                        "ansible_python_interpreter": sys.executable,
                    },
                    "tasks": [
                        {
                            "name": "Run lvms_storage ensure_storage_class",
                            "block": [
                                {
                                    "name": "Include lvms_storage",
                                    "ansible.builtin.include_role": {
                                        "name": "osac.templates.lvms_storage",
                                        "tasks_from": "ensure_storage_class",
                                    },
                                    "vars": {
                                        "_remote_kubeconfig": str(kubeconfig),
                                        "lvms_storage_operator_channel": "stable-4.22",
                                        "_provider_tiers": [
                                            {"name": "local", "protocol": "block", "provider": "lvms",
                                             "backend_id": "be-lvms"},
                                        ],
                                        "tenant_name": "tenant-lvms",
                                        "tenant_namespace": "osac-tenants",
                                    },
                                }
                            ],
                            "rescue": [
                                {
                                    "name": "Show the failure message",
                                    "ansible.builtin.debug": {
                                        "msg": "FAILMSG: {{ ansible_failed_result.msg | default('') }}"
                                    },
                                }
                            ],
                        }
                    ],
                }
            ]
        )
    )

    environment = {
        **os.environ,
        "ANSIBLE_CONFIG": str(OSAC_AAP / "ansible.cfg"),
        "ANSIBLE_COLLECTIONS_PATH": f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}",
        "ANSIBLE_FORCE_COLOR": "false",
        "ANSIBLE_STDOUT_CALLBACK": "default",
    }
    result = subprocess.run(
        ["ansible-playbook", "-i", "localhost,", str(playbook)],
        cwd=OSAC_AAP,
        env=environment,
        capture_output=True,
        text=True,
        timeout=90,
        check=False,
    )
    output = result.stdout + result.stderr
    failure_lines = [line for line in output.splitlines() if "FAILMSG:" in line]

    assert failure_lines, output
    assert any("no available devices" in line for line in failure_lines), output
