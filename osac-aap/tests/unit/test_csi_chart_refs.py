"""Check that the CSI roles take their chart refs and versions from the job environment.

The release pipeline stamps aap.csiCharts into the AAP chart, which writes the
OSAC_CSI_*_CHART_* variables into the instance group ConfigMaps.
"""

import json
import os
from pathlib import Path
import subprocess

from jinja2 import Environment
import pytest
import yaml


OSAC_AAP = Path(__file__).resolve().parents[2]
ROLES = OSAC_AAP / "collections/ansible_collections/osac"
DRIVER_REF = "oci://mirror.example.com/osac/osac-csi-driver-chart"
BACKENDS_REF = "oci://mirror.example.com/osac/osac-csi-backends-chart"
ENVIRONMENT = {
    "OSAC_CSI_DRIVER_CHART_REF": DRIVER_REF,
    "OSAC_CSI_DRIVER_CHART_VERSION": "1.2.3",
    "OSAC_CSI_BACKENDS_CHART_REF": BACKENDS_REF,
    "OSAC_CSI_BACKENDS_CHART_VERSION": "1.2.4",
}

# Role defaults file, variable, value with ENVIRONMENT, value without it.
CASES = [
    ("service/roles/cluster_csi_install", "cluster_csi_install_chart_ref",
     DRIVER_REF, "oci://ghcr.io/osac-project/charts/csi-driver"),
    ("service/roles/cluster_csi_install", "cluster_csi_install_chart_version", "1.2.3", ""),
    ("service/roles/cluster_csi_install", "cluster_csi_install_backends_chart_ref",
     BACKENDS_REF, "oci://ghcr.io/osac-project/charts/csi-backends"),
    ("service/roles/cluster_csi_install", "cluster_csi_install_backends_chart_version", "1.2.4", ""),
    ("templates/roles/osac_csi_storage", "osac_csi_driver_chart_ref",
     DRIVER_REF, "oci://ghcr.io/osac-project/charts/csi-driver"),
    ("templates/roles/osac_csi_storage", "osac_csi_driver_chart_version", "1.2.3", ""),
    ("service/roles/storage_provider", "storage_provider_csi_backends_chart_ref",
     BACKENDS_REF, "oci://ghcr.io/osac-project/charts/csi-backends"),
    ("service/roles/storage_provider", "storage_provider_csi_backends_chart_version", "1.2.4", ""),
    ("service/roles/csi_driver_install", "csi_driver_install_chart_ref",
     DRIVER_REF, "oci://ghcr.io/osac-project/charts/csi-driver"),
    ("service/roles/csi_driver_install", "csi_driver_install_chart_version", "1.2.3", ""),
]


def resolve(tmp_path, role, variable, environment, extra=None):
    """Load a role's defaults and return one variable, templated."""
    output = tmp_path / "value.json"
    playbook = tmp_path / "run.json"
    playbook.write_text(json.dumps([{
        "hosts": "localhost", "gather_facts": False,
        "vars_files": [str(ROLES / role / "defaults/main.yaml")],
        "tasks": [{
            "name": "Save the value",
            "ansible.builtin.copy": {
                "content": "{{ %s | to_json }}" % variable, "dest": str(output), "mode": "0600",
            },
        }],
    }]))
    env = {k: v for k, v in os.environ.items() if not k.startswith("OSAC_CSI_")}
    env.update(environment)
    env["ANSIBLE_COLLECTIONS_PATH"] = f"{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}"
    command = ["ansible-playbook", "-i", "localhost,", "-c", "local", str(playbook)]
    if extra:
        command += ["--extra-vars", json.dumps(extra)]
    result = subprocess.run(command, cwd=OSAC_AAP, env=env, capture_output=True,
                            text=True, check=False)
    assert result.returncode == 0, result.stdout + result.stderr
    return json.loads(output.read_text())


@pytest.mark.parametrize("role,variable,stamped,_", CASES)
def test_reads_the_environment(tmp_path, role, variable, stamped, _):
    assert resolve(tmp_path, role, variable, ENVIRONMENT) == stamped


@pytest.mark.parametrize("role,variable,_,fallback", CASES)
def test_falls_back_without_the_environment(tmp_path, role, variable, _, fallback):
    assert resolve(tmp_path, role, variable, {}) == fallback


def test_extra_vars_win_over_the_environment(tmp_path):
    value = resolve(tmp_path, "service/roles/cluster_csi_install", "cluster_csi_install_chart_version",
                    ENVIRONMENT, extra={"cluster_csi_install_chart_version": "9.9.9"})
    assert value == "9.9.9"


def test_csi_driver_install_keeps_a_registry_override(tmp_path):
    value = resolve(tmp_path, "service/roles/csi_driver_install", "csi_driver_install_chart_ref", {},
                    extra={"csi_driver_install_chart_registry": "oci://localhost:5000/charts"})
    assert value == "oci://localhost:5000/charts/csi-driver"


@pytest.mark.parametrize("role,variable,stamped", [
    ("csi_driver_install", "csi_driver_install_image", {"tag": "sha-abc1234"}),
    ("cluster_csi_install", "cluster_csi_install_controller_extra_values", {"image": {"tag": "sha-abc1234"}}),
    ("cluster_csi_install", "cluster_csi_install_node_extra_values", {"image": {"tag": "sha-abc1234"}}),
])
def test_image_override_leaves_out_empty_fields(tmp_path, role, variable, stamped):
    assert resolve(tmp_path, f"service/roles/{role}", variable,
                   {"OSAC_CSI_DRIVER_IMAGE_TAG": "sha-abc1234"}) == stamped
    assert resolve(tmp_path, f"service/roles/{role}", variable, {}) == {}


@pytest.mark.parametrize("task_file", [
    "service/roles/csi_driver_install/tasks/main.yaml",
    "service/roles/cluster_csi_install/tasks/hub_controller.yaml",
    "service/roles/cluster_csi_install/tasks/vast_nfs.yaml",
    "service/roles/storage_provider/tasks/ensure_csi_backends.yaml",
    "templates/roles/osac_csi_storage/tasks/install_driver.yaml",
])
def test_helm_gets_no_version_with_a_digest_ref(task_file):
    """Helm refuses a digest ref whose version is already a tag of another digest."""
    def helm_calls(tasks):
        for task in tasks:
            yield from helm_calls(task.get("block", []))
            if "kubernetes.core.helm" in task:
                yield task["kubernetes.core.helm"]

    [helm] = helm_calls(yaml.safe_load((ROLES / task_file).read_text()))
    ref_variable = helm["chart_ref"].strip("{} ")
    version_variable = ref_variable.removesuffix("_ref") + "_version"

    def version(ref):
        return Environment().from_string(helm["chart_version"]).render(
            {ref_variable: ref, version_variable: "1.2.3", "omit": "OMITTED"})

    assert version(DRIVER_REF) == "1.2.3"
    assert version(f"{DRIVER_REF}@sha256:{'a' * 64}") == "OMITTED"
