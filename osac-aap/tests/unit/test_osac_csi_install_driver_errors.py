"""Run the real osac_csi_storage install_driver tasks against a failing Helm module."""

import json
import os
import subprocess
import sys
from pathlib import Path

OSAC_AAP = Path(__file__).resolve().parents[2]
EXTRA_VALUE = "extra-value-that-must-stay-hidden"
# Contains EXTRA_VALUE, so redacting the shorter one first would leave a tail.
LONGER_VALUE = EXTRA_VALUE + "-and-longer"
# Too short to hide: redacting it everywhere would garble Helm's own text.
SHORT_VALUE = "in"
# Kubernetes validation errors quote the rejected field value, so Helm's stderr
# can repeat a value the caller passed in osac_csi_driver_extra_values.
HELM_ERROR = (
    'UPGRADE FAILED: Unable to continue with update: Namespace "osac-csi" in namespace "" '
    "exists and cannot be imported into the current release: invalid ownership metadata; "
    'Deployment.apps "osac-csi-controller" is invalid: metadata.annotations: '
    'Invalid value: "' + LONGER_VALUE + '"; metadata.labels: Invalid value: "' + EXTRA_VALUE + '"'
)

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

HELM_STUB = """
from ansible.module_utils.basic import AnsibleModule

module = AnsibleModule(argument_spec={
    "kubeconfig": {"type": "str"},
    "validate_certs": {"type": "bool", "default": True},
    "release_name": {"type": "str"},
    "chart_ref": {"type": "str"},
    "chart_version": {"type": "str"},
    "release_namespace": {"type": "str"},
    "create_namespace": {"type": "bool"},
    "wait": {"type": "bool"},
    "wait_timeout": {"type": "str"},
    "values": {"type": "dict"},
})
stderr = %s
module.fail_json(
    msg="Failure when executing Helm command. Exited 1.\\nstdout: \\nstderr: " + stderr,
    stdout="",
    stderr=stderr,
    command="helm upgrade --install osac-csi",
)
""" % json.dumps(HELM_ERROR)


def test_helm_failure_reports_stderr_without_values(tmp_path):
    modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
    modules.mkdir(parents=True)
    (modules / "k8s.py").write_text(K8S_STUB)
    (modules / "helm.py").write_text(HELM_STUB)

    kubeconfig = tmp_path / "guest.kubeconfig"
    kubeconfig.write_text("apiVersion: v1\nkind: Config\n")
    playbook = tmp_path / "install-driver.json"
    playbook.write_text(
        json.dumps(
            [
                {
                    "name": "Install the OSAC CSI driver against a failing Helm",
                    "hosts": "localhost",
                    "gather_facts": False,
                    "vars": {
                        "ansible_connection": "local",
                        "ansible_python_interpreter": sys.executable,
                    },
                    "tasks": [
                        {
                            "name": "Install the driver",
                            "ansible.builtin.include_role": {
                                "name": "osac.templates.osac_csi_storage",
                                "tasks_from": "install_driver",
                            },
                            "vars": {
                                "_remote_kubeconfig": str(kubeconfig),
                                "tenant_name": "tenant-helm",
                                "osac_csi_driver_extra_values": {
                                    "note": EXTRA_VALUE,
                                    "longer": LONGER_VALUE,
                                    "short": SHORT_VALUE,
                                },
                            },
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

    assert result.returncode != 0, output
    assert "Helm deploy of the OSAC CSI driver" in output, output
    assert "cannot be imported into the current release" in output, output
    assert "invalid ownership metadata" in output, output
    assert EXTRA_VALUE not in output, output
    assert "-and-longer" not in output, output
