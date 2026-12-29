"""Verify cluster_csi_install guest_ready.yaml, the guest node readiness check."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


OSAC_AAP = Path(__file__).resolve().parents[2]

# Lists the DaemonSets in OSAC_DAEMONSETS or the pods in OSAC_PODS.
K8S_INFO_STUB = """
import json
import os
from ansible.module_utils.basic import AnsibleModule, _load_params

module = AnsibleModule(argument_spec={k: {"type": "raw"} for k in _load_params()})
key = "OSAC_DAEMONSETS" if module.params.get("kind") == "DaemonSet" else "OSAC_PODS"
module.exit_json(changed=False, resources=json.loads(os.environ.get(key, "[]")))
"""


def daemonset(name, desired, ready, updated=None, generation=1, observed=1):
    updated = ready if updated is None else updated
    return {
        "metadata": {"name": name, "generation": generation},
        "status": {
            "desiredNumberScheduled": desired,
            "numberReady": ready,
            "numberAvailable": ready,
            "updatedNumberScheduled": updated,
            "observedGeneration": observed,
        },
    }


def waiting_pod(reason):
    return {"status": {"containerStatuses": [
        {"name": "c", "ready": False, "state": {"waiting": {"reason": reason}}},
    ]}}


def run_guest_ready(daemonsets, pods=()):
    """Run guest_ready.yaml with a stubbed k8s_info; return (rc, output)."""
    with tempfile.TemporaryDirectory() as tmp:
        tmp_path = Path(tmp)
        modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
        modules.mkdir(parents=True)
        (modules / "k8s_info.py").write_text(K8S_INFO_STUB)
        playbook = tmp_path / "run.yml"
        playbook.write_text(
            "---\n"
            "- hosts: localhost\n"
            "  gather_facts: false\n"
            "  vars:\n"
            "    cluster_csi_install_guest_kubeconfig: /dev/null\n"
            "    cluster_csi_install_guest_namespace: osac-csi\n"
            "    cluster_csi_install_node_release: osac-csi-node\n"
            "    _cluster_csi_install_node_ready_retries: 1\n"
            "    _cluster_csi_install_node_ready_delay: 0\n"
            "  tasks:\n"
            "    - ansible.builtin.include_role:\n"
            "        name: osac.service.cluster_csi_install\n"
            "        tasks_from: guest_ready.yaml\n"
        )
        env = os.environ.copy()
        env["ANSIBLE_COLLECTIONS_PATH"] = (
            f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}"
        )
        env["OSAC_DAEMONSETS"] = json.dumps(list(daemonsets))
        env["OSAC_PODS"] = json.dumps(list(pods))
        result = subprocess.run(
            ["ansible-playbook", str(playbook)],
            cwd=OSAC_AAP,
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        return result.returncode, result.stdout + result.stderr


class TestGuestReady(unittest.TestCase):
    def test_all_node_daemonsets_ready_passes(self):
        rc, output = run_guest_ready([
            daemonset("osac-csi-node-csi-driver-node", 2, 2),
            daemonset("osac-csi-node-csi-driver-vast-node-nfs", 2, 2),
        ])
        self.assertEqual(rc, 0, output)

    def test_one_worker_with_no_ready_pod_fails_with_the_waiting_reason(self):
        # Helm --wait passes this case: maxUnavailable 1 of 1 desired.
        rc, output = run_guest_ready(
            [daemonset("osac-csi-node-csi-driver-node", 1, 0)],
            [waiting_pod("ImagePullBackOff")],
        )
        self.assertNotEqual(rc, 0)
        self.assertIn("osac-csi-node-csi-driver-node (0/1 ready)", output)
        self.assertIn("ImagePullBackOff", output)

    def test_one_unready_vendor_plugin_of_two_workers_fails(self):
        rc, output = run_guest_ready(
            [
                daemonset("osac-csi-node-csi-driver-node", 2, 2),
                daemonset("osac-csi-node-csi-driver-vast-node-nfs", 2, 1),
            ],
            [waiting_pod("CrashLoopBackOff")],
        )
        self.assertNotEqual(rc, 0)
        self.assertIn("vast-node-nfs (1/2 ready)", output)
        self.assertIn("CrashLoopBackOff", output)

    def test_daemonset_scheduled_on_no_node_fails(self):
        rc, output = run_guest_ready([daemonset("osac-csi-node-csi-driver-node", 0, 0)])
        self.assertNotEqual(rc, 0)
        self.assertIn("(0/0 ready)", output)

    def test_pods_of_an_older_template_fail(self):
        rc, output = run_guest_ready(
            [daemonset("osac-csi-node-csi-driver-node", 1, 1, updated=0)],
        )
        self.assertNotEqual(rc, 0)
        self.assertIn("(1/1 ready)", output)

    def test_no_daemonset_fails(self):
        rc, output = run_guest_ready([])
        self.assertNotEqual(rc, 0)
        self.assertIn("no DaemonSet found", output)


if __name__ == "__main__":
    unittest.main()
