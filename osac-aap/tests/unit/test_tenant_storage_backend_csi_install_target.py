"""Stage 1 must not install the CSI driver when a remote target is configured.

Stage 1 is hub-side backend provisioning; when the hub carries a configured
remote workload cluster, Stage 2's dispatch owns the driver install on the
target (the driver installs where the DataVolumes are created). Without a
remote target (SNO: the hub is the workload cluster), Stage 1 keeps the
hub install.
"""

from pathlib import Path

import yaml

from .storage_runner import run_tasks


ROOT = Path(__file__).resolve().parents[2]
PLAYBOOK = ROOT / "playbook_osac_create_tenant_storage_backend.yml"

HELPER_INCLUDE = {
    "name": "osac.service.common",
    "tasks_from": "get_remote_cluster_kubeconfig.yaml",
}
INSTALL_TASK = "Install OSAC CSI driver (once per dispatch, regardless of provider count)"
MARKER_NAME = "csi-install-dispatch-marker"


def _play():
    return yaml.safe_load(PLAYBOOK.read_text())[0]


def _resolution_task():
    """The playbook's real remote-kubeconfig resolution, extracted verbatim."""
    return next(
        task
        for task in _play()["pre_tasks"]
        if _is_helper(task.get("ansible.builtin.include_role"))
    )


def _is_helper(include):
    return (
        isinstance(include, dict)
        and include.get("name") == HELPER_INCLUDE["name"]
        and include.get("tasks_from") == HELPER_INCLUDE["tasks_from"]
    )


def _install_when():
    """The install dispatch's real conditions, extracted verbatim."""
    install = next(task for task in _play()["tasks"] if task.get("name") == INSTALL_TASK)
    return install["when"]


def _run(tmp_path, environment=None):
    """Run the real resolution and dispatch conditions with a recordable marker.

    The marker task carries the install dispatch's exact ``when`` conditions,
    so the test follows the playbook's wiring rather than a copy of it.
    """
    result, calls = run_tasks(
        tmp_path,
        [
            _resolution_task(),
            {
                "name": "Marker: the CSI install dispatch",
                "when": _install_when(),
                "kubernetes.core.k8s": {
                    "state": "present",
                    "definition": {
                        "kind": "ConfigMap",
                        "metadata": {"name": MARKER_NAME, "namespace": "default"},
                    },
                },
            },
        ],
        {"csi_driver_install_enabled": True},
        environment=environment,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    return calls


def test_install_skipped_when_remote_target_configured(tmp_path):
    """A configured remote cluster means Stage 2 owns the install."""
    calls = _run(
        tmp_path, environment={"OSAC_REMOTE_CLUSTER_KUBECONFIG": "/fixture/remote"}
    )
    assert calls == []


def test_install_dispatches_on_the_hub_without_a_remote_target(tmp_path):
    """The SNO hub path keeps the Stage 1 install."""
    calls = _run(tmp_path)
    assert [call["definition"]["metadata"]["name"] for call in calls] == [MARKER_NAME]
