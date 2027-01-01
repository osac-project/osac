"""Verify the csi-backends values, Lease and waits of ensure_csi_backends.yaml."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock


OSAC_AAP = Path(__file__).resolve().parents[2]

# Every stub accepts the arguments it is called with and records them, tagged
# with the module name, in the file named by OSAC_MODULE_CAPTURE.
STUB_HEADER = """
import json
import os
from ansible.module_utils.basic import AnsibleModule, _load_params

module = AnsibleModule(argument_spec={k: {"type": "raw"} for k in _load_params()})
with open(os.environ["OSAC_MODULE_CAPTURE"], "a") as capture:
    capture.write(json.dumps({"module": MODULE, "params": module.params}) + "\\n")
"""

# Without a name it lists the Deployments in OSAC_EXISTING_DEPLOYMENTS; with
# a name it reports one available replica. OSAC_CA_BUNDLE is the content of the
# hub's ca-bundle ConfigMap; empty means it does not exist.
K8S_INFO_STUB = 'MODULE = "k8s_info"\n' + STUB_HEADER + """
if module.params["kind"] == "ConfigMap":
    bundle = os.environ["OSAC_CA_BUNDLE"]
    module.exit_json(changed=False, resources=[{"data": {"bundle.pem": bundle}}] if bundle else [])
if module.params.get("name"):
    module.exit_json(changed=False, resources=[{"status": {"availableReplicas": 1}}])
existing = json.loads(os.environ.get("OSAC_EXISTING_DEPLOYMENTS", "[]"))
module.exit_json(changed=False, resources=[{"metadata": {"name": n}} for n in existing])
"""

# Reports the release values in OSAC_PRIOR_VALUES, or no release.
HELM_INFO_STUB = 'MODULE = "helm_info"\n' + STUB_HEADER + """
prior = os.environ.get("OSAC_PRIOR_VALUES")
if prior:
    module.exit_json(changed=False, status={"values": json.loads(prior)})
module.exit_json(changed=False)
"""

K8S_STUB = 'MODULE = "k8s"\n' + STUB_HEADER + "module.exit_json(changed=False)\n"
HELM_STUB = 'MODULE = "helm"\n' + STUB_HEADER + "module.exit_json(changed=True)\n"


def run_ensure_csi_backends(unique_providers, vast_protocols=None, existing=(), prior_values=None,
                            ca_bundle="hub-cas"):
    """Run ensure_csi_backends.yaml with stubbed modules and return the recorded calls."""
    with tempfile.TemporaryDirectory() as tmp:
        tmp_path = Path(tmp)
        modules = tmp_path / "ansible_collections/kubernetes/core/plugins/modules"
        modules.mkdir(parents=True)
        (modules / "k8s_info.py").write_text(K8S_INFO_STUB)
        (modules / "helm_info.py").write_text(HELM_INFO_STUB)
        (modules / "k8s.py").write_text(K8S_STUB)
        (modules / "helm.py").write_text(HELM_STUB)

        extra = {
            "_unique_providers": unique_providers,
            "storage_provider_csi_backends_enabled": True,
        }
        if vast_protocols is not None:
            extra["storage_provider_csi_backends_vast_protocols"] = vast_protocols
        playbook = tmp_path / "run.yml"
        playbook.write_text(
            "---\n"
            "- hosts: localhost\n"
            "  gather_facts: false\n"
            "  tasks:\n"
            "    - ansible.builtin.include_role:\n"
            "        name: osac.service.storage_provider\n"
            "        tasks_from: ensure_csi_backends.yaml\n"
        )
        capture = tmp_path / "calls.jsonl"
        env = os.environ.copy()
        # The stubs come first, so they replace kubernetes.core's modules;
        # vendor/ provides community.general for the lock holder name.
        env["ANSIBLE_COLLECTIONS_PATH"] = (
            f"{tmp_path}:{OSAC_AAP / 'collections'}:{OSAC_AAP / 'vendor'}"
        )
        env["OSAC_MODULE_CAPTURE"] = str(capture)
        env["OSAC_EXISTING_DEPLOYMENTS"] = json.dumps(list(existing))
        env["OSAC_CA_BUNDLE"] = ca_bundle
        env["POD_NAMESPACE"] = "osac-test"
        env["POD_NAME"] = "job-pod"
        env["POD_UID"] = "job-pod-uid"
        if prior_values is not None:
            env["OSAC_PRIOR_VALUES"] = json.dumps(prior_values)
        result = subprocess.run(
            ["ansible-playbook", str(playbook), "--extra-vars", json.dumps(extra)],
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


def helm_values(calls):
    upgrades = [c["params"] for c in calls if c["module"] == "helm"]
    if len(upgrades) != 1:
        raise AssertionError(f"expected one helm upgrade, got {len(upgrades)}")
    return upgrades[0]["release_values"]


def waited_deployments(calls):
    return sorted(
        c["params"]["name"]
        for c in calls
        if c["module"] == "k8s_info" and c["params"]["kind"] == "Deployment" and c["params"].get("name")
    )


class TestEnsureCSIBackendsValues(unittest.TestCase):
    def test_vast_tenant_without_request_enables_only_block(self):
        calls = run_ensure_csi_backends(["vast"])
        values = helm_values(calls)
        self.assertIs(values["vast"]["enabled"], True)
        self.assertEqual(
            values["vast"]["protocols"],
            {"block": {"enabled": True}, "nfs": {"enabled": False}},
        )
        self.assertEqual(waited_deployments(calls), ["vast-csi-controller"])

    def test_non_vast_keeps_vast_disabled_without_protocols(self):
        values = helm_values(run_ensure_csi_backends(["netapp"]))
        self.assertIs(values["trident"]["enabled"], True)
        self.assertIs(values["vast"]["enabled"], False)
        self.assertNotIn("protocols", values["vast"])

    def test_nfs_request_on_empty_hub_does_not_enable_block(self):
        calls = run_ensure_csi_backends(["vast"], vast_protocols={"nfs": {"enabled": True}})
        self.assertEqual(
            helm_values(calls)["vast"]["protocols"],
            {"block": {"enabled": False}, "nfs": {"enabled": True}},
        )
        self.assertEqual(waited_deployments(calls), ["vast-csi-controller-nfs"])

    def test_nfs_request_keeps_existing_block_controller(self):
        calls = run_ensure_csi_backends(
            ["vast"], vast_protocols={"nfs": {"enabled": True}}, existing=["vast-csi-controller"],
        )
        self.assertEqual(
            helm_values(calls)["vast"]["protocols"],
            {"block": {"enabled": True}, "nfs": {"enabled": True}},
        )
        self.assertEqual(
            waited_deployments(calls), ["vast-csi-controller", "vast-csi-controller-nfs"],
        )

    def test_block_only_tenant_keeps_existing_nfs_controller(self):
        calls = run_ensure_csi_backends(["vast"], existing=["vast-csi-controller-nfs"])
        self.assertEqual(
            helm_values(calls)["vast"]["protocols"],
            {"block": {"enabled": True}, "nfs": {"enabled": True}},
        )

    def test_non_vast_tenant_keeps_existing_nfs_controller(self):
        values = helm_values(
            run_ensure_csi_backends(["netapp"], existing=["vast-csi-controller-nfs"]),
        )
        self.assertIs(values["vast"]["enabled"], True)
        self.assertEqual(
            values["vast"]["protocols"],
            {"block": {"enabled": False}, "nfs": {"enabled": True}},
        )

    def test_keeps_release_settings_it_does_not_compute(self):
        prior = {"vast": {"enabled": True, "config": {"vmsHost": "vms.example"}}}
        values = helm_values(
            run_ensure_csi_backends(["vast"], vast_protocols={"nfs": {"enabled": True}}, prior_values=prior),
        )
        self.assertEqual(values["vast"]["config"]["vmsHost"], "vms.example")
        self.assertNotIn("verifySsl", values["vast"]["config"])

    def test_vast_validate_certs_sets_verify_ssl_and_keeps_the_rest(self):
        prior = {"vast": {"enabled": True, "config": {"vmsHost": "vms.example", "verifySsl": "true"}}}
        with mock.patch.dict(os.environ, {"VAST_VALIDATE_CERTS": "false"}):
            values = helm_values(run_ensure_csi_backends(["vast"], prior_values=prior))
        self.assertEqual(values["vast"]["config"]["vmsHost"], "vms.example")
        self.assertEqual(values["vast"]["config"]["verifySsl"], "false")

    def test_vast_controller_gets_a_copy_of_the_hub_ca_bundle(self):
        calls = run_ensure_csi_backends(["vast"], vast_protocols={"nfs": {"enabled": True}})
        read = next(c["params"] for c in calls if c["params"].get("kind") == "ConfigMap")
        self.assertEqual((read["namespace"], read["name"]), ("osac-test", "ca-bundle"))
        copy = next(
            i for i, c in enumerate(calls)
            if c["module"] == "k8s" and c["params"]["definition"]["kind"] == "ConfigMap"
        )
        definition = calls[copy]["params"]["definition"]
        self.assertEqual(definition["metadata"]["namespace"], "osac-csi-backends")
        self.assertEqual(definition["data"], {"bundle.pem": "hub-cas"})
        self.assertEqual(
            helm_values(calls)["vast"]["config"]["caBundle"],
            {"configMap": definition["metadata"]["name"], "key": "bundle.pem"},
        )
        self.assertLess(copy, [c["module"] for c in calls].index("helm"))

    def test_missing_ca_bundle_fails_a_vast_job_that_verifies(self):
        with self.assertRaisesRegex(AssertionError, r"osac-test/ca-bundle\s.*bundle\.pem"):
            run_ensure_csi_backends(["vast"], ca_bundle="")

    def test_missing_ca_bundle_is_accepted_without_verification(self):
        prior = {"vast": {"config": {"verifySsl": "false"}}}
        values = helm_values(run_ensure_csi_backends(["vast"], prior_values=prior, ca_bundle=""))
        self.assertEqual(values["vast"]["config"], {"verifySsl": "false"})

    def test_missing_ca_bundle_does_not_stop_another_vendor(self):
        values = helm_values(
            run_ensure_csi_backends(["netapp"], existing=["vast-csi-controller-nfs"], ca_bundle=""),
        )
        self.assertIs(values["trident"]["enabled"], True)

    def test_disabled_request_still_enables_block(self):
        calls = run_ensure_csi_backends(["vast"], vast_protocols={"nfs": {"enabled": False}})
        self.assertEqual(
            helm_values(calls)["vast"]["protocols"],
            {"block": {"enabled": True}, "nfs": {"enabled": False}},
        )
        self.assertEqual(waited_deployments(calls), ["vast-csi-controller"])

    def test_lease_is_held_around_the_reads_and_the_upgrade(self):
        calls = run_ensure_csi_backends(["vast"])
        lease_states = [
            (i, c["params"]["state"])
            for i, c in enumerate(calls)
            if c["module"] == "k8s" and (c["params"].get("definition") or {}).get("kind") == "Lease"
        ]
        self.assertEqual([s for _, s in lease_states], ["present", "absent"])
        guarded = [
            i for i, c in enumerate(calls)
            if c["module"] in ("helm", "helm_info")
            or c["module"] == "k8s_info" and c["params"]["kind"] == "Deployment"
            and not c["params"].get("name")
        ]
        self.assertEqual(
            [calls[i]["module"] for i in guarded], ["k8s_info", "helm_info", "helm"],
        )
        self.assertLess(lease_states[0][0], min(guarded))
        self.assertGreater(lease_states[1][0], max(guarded))
        # A controller can take minutes to start, longer than another job waits.
        waits = [
            i for i, c in enumerate(calls)
            if c["module"] == "k8s_info" and c["params"]["kind"] == "Deployment"
            and c["params"].get("name")
        ]
        self.assertLess(lease_states[1][0], min(waits))


if __name__ == "__main__":
    unittest.main()
