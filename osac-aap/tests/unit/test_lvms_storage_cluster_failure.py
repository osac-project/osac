"""Run the real lvms_storage CaaS install against an LVMCluster that is not Ready."""

import json
import os
import subprocess
import sys
from pathlib import Path

OSAC_AAP = Path(__file__).resolve().parents[2]
CONDITION_REASON = "One or more VGs are failed"
NODE_REASON = "vg1 does not exist and there were no available devices"
QUERY_ERROR = "lvmclusters.lvm.topolvm.io is forbidden"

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

# OSAC_LVMCLUSTER_STATUS is the LVMCluster's status; unset makes the query fail.
K8S_INFO_STUB = """
import json
import os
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
resources = []
if kind == "ClusterServiceVersion":
    resources = [{"status": {"phase": "Succeeded"}}]
elif kind == "LVMCluster":
    status = os.environ.get("OSAC_LVMCLUSTER_STATUS")
    if status is None:
        module.fail_json(msg=%s)
    resources = [{"metadata": {"name": "lvms-cluster"}, "status": json.loads(status)}]
module.exit_json(changed=False, resources=resources)
""" % json.dumps(QUERY_ERROR)


def failed_status(condition_message=None, node_reason=None):
    status = {"state": "Failed"}
    if condition_message is not None:
        status["conditions"] = [{"type": "ResourcesAvailable", "status": "False", "message": condition_message}]
    if node_reason is not None:
        status["deviceClassStatuses"] = [
            {"name": "vg1", "nodeStatus": [{"node": "worker-0", "status": "Failed", "reason": node_reason}]}
        ]
    return status


def failure_message(tmp_path, status):
    """Run ensure_storage_class and return the message it fails with."""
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
                    "name": "Install LVMS on a guest whose LVMCluster is not Ready",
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
    environment.pop("OSAC_LVMCLUSTER_STATUS", None)
    if status is not None:
        environment["OSAC_LVMCLUSTER_STATUS"] = json.dumps(status)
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
    assert len(failure_lines) == 1, output
    return failure_lines[0]


def test_condition_message_is_the_reason(tmp_path):
    message = failure_message(tmp_path, failed_status(condition_message=CONDITION_REASON))

    assert CONDITION_REASON in message


def test_node_reason_is_the_reason(tmp_path):
    message = failure_message(tmp_path, failed_status(node_reason=NODE_REASON))

    assert NODE_REASON in message


def test_same_reason_from_both_sources_is_shown_once(tmp_path):
    message = failure_message(tmp_path, failed_status(condition_message=NODE_REASON, node_reason=NODE_REASON))

    assert message.count(NODE_REASON) == 1


def test_blank_condition_message_falls_back(tmp_path):
    message = failure_message(tmp_path, failed_status(condition_message=""))

    assert "no reason reported in its status" in message


def test_failed_query_reports_the_query_error(tmp_path):
    message = failure_message(tmp_path, None)

    assert QUERY_ERROR in message
    assert "not created" not in message
