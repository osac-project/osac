"""Run the real osac_csi_storage install_driver tasks against a stub Helm module."""

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

OSAC_AAP = Path(__file__).resolve().parents[2]
INSTALL_DRIVER = (
    OSAC_AAP / "collections/ansible_collections/osac/templates/roles/osac_csi_storage/tasks/install_driver.yaml"
)
EXTRA_VALUE = "extra-value-that-must-stay-hidden"
# Contains EXTRA_VALUE, so redacting the shorter one first would leave a tail.
LONGER_VALUE = EXTRA_VALUE + "-and-longer"
# Differs from EXTRA_VALUE only in case.
UPPER_VALUE = EXTRA_VALUE.upper()
# Too short to hide: redacting it everywhere would garble Helm's own text.
SHORT_VALUE = "in"
# Kubernetes validation errors quote the rejected field value, so Helm's stderr
# can repeat a value the caller passed in osac_csi_driver_extra_values.
HELM_ERROR = (
    'UPGRADE FAILED: Unable to continue with update: Namespace "osac-csi" in namespace "" '
    "exists and cannot be imported into the current release: invalid ownership metadata; "
    'Deployment.apps "osac-csi-controller" is invalid: metadata.annotations: '
    'Invalid value: "' + LONGER_VALUE + '"; metadata.labels: Invalid value: "' + EXTRA_VALUE + '"; '
    'metadata.name: Invalid value: "' + UPPER_VALUE + '"'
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

# Returns the same keys as kubernetes.core.helm: status only on success, msg only
# on failure.
HELM_STUB = """
import os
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
command = "helm upgrade --install osac-csi"
if os.environ["OSAC_HELM_FAILS"] == "false":
    module.exit_json(changed=True, stdout="", stderr="", status={"status": "deployed"}, command=command)
stderr = %s
module.fail_json(
    msg="Failure when executing Helm command. Exited 1.\\nstdout: \\nstderr: " + stderr,
    stdout="",
    stderr=stderr,
    command=command,
)
""" % json.dumps(HELM_ERROR)


def run_install_driver(tmp_path, helm_fails, chart_version="1.2.3"):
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
                    "name": "Install the OSAC CSI driver against a stub Helm",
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
                                "osac_csi_driver_chart_version": chart_version,
                                "osac_csi_driver_extra_values": {
                                    "note": EXTRA_VALUE,
                                    "longer": LONGER_VALUE,
                                    "short": SHORT_VALUE,
                                    "upper": UPPER_VALUE,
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
        "OSAC_HELM_FAILS": str(helm_fails).lower(),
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
    return result.returncode, result.stdout + result.stderr


def errors(output):
    """The failure lines, with the fixture values replaced, for assertion messages."""
    text = "\n".join(line for line in output.splitlines() if "FAILED" in line or "ERROR" in line)
    for value in (LONGER_VALUE, EXTRA_VALUE, UPPER_VALUE):
        text = text.replace(value, "<fixture>")
    return text


def leaks(output):
    """How many of the fixture values the job output shows."""
    return sum(value in output for value in (EXTRA_VALUE, "-and-longer", UPPER_VALUE))


def test_helm_failure_reports_stderr_without_values(tmp_path):
    returncode, output = run_install_driver(tmp_path, helm_fails=True)
    shown = errors(output)

    assert returncode != 0
    assert "Helm deploy of the OSAC CSI driver" in shown
    assert "cannot be imported into the current release" in shown
    assert "invalid ownership metadata" in shown
    assert leaks(output) == 0, shown


def test_helm_success_does_not_fail_the_install(tmp_path):
    returncode, output = run_install_driver(tmp_path, helm_fails=False)

    assert returncode == 0, errors(output)
    assert leaks(output) == 0


@pytest.mark.parametrize("chart_version", ["", "   "])
def test_install_fails_without_a_chart_version(tmp_path, chart_version):
    returncode, output = run_install_driver(tmp_path, helm_fails=False, chart_version=chart_version)

    assert returncode != 0
    assert "OSAC_CSI_DRIVER_CHART_VERSION" in output
    assert "Deploy OSAC CSI driver via Helm" not in output


def test_helm_task_never_counts_as_failed():
    """ansible-core 2.20 prints a failed task's error text even with no_log.

    The job execution environment runs that version. Older versions censor the
    text, so the run above cannot show the leak there.
    """
    tasks = yaml.safe_load(INSTALL_DRIVER.read_text())
    helm_tasks = [task for task in tasks if "kubernetes.core.helm" in task]

    assert len(helm_tasks) == 1
    assert helm_tasks[0]["no_log"] is True
    assert helm_tasks[0].get("failed_when") is False
