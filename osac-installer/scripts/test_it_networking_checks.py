"""Unit tests for the installer networking integration-check helpers."""

from __future__ import annotations

import json
import runpy
import subprocess
import unittest
from pathlib import Path


CHECKS = runpy.run_path(str(Path(__file__).with_name("it-networking-checks.py")))


class VmTargetProbeTests(unittest.TestCase):
    def test_probes_cover_add_change_remove_empty_and_unrelated(self) -> None:
        probes = {p["case"]: p for p in CHECKS["vm_target_probes"]()}
        self.assertEqual(
            set(probes),
            {"add", "change", "remove", "empty", "unrelated", "unrelated-absent"},
        )
        annotation = CHECKS["VM_TARGET_ANNOTATION"]
        self.assertIsNone(probes["add"]["target"])
        self.assertTrue(probes["add"]["denied"])
        self.assertEqual(
            probes["add"]["patch"]["metadata"]["annotations"][annotation], "vw1"
        )
        for case in ("change", "remove", "empty"):
            self.assertTrue(probes[case]["denied"], case)
            self.assertEqual(probes[case]["target"], "vw1", case)
        self.assertFalse(probes["unrelated"]["denied"])
        self.assertEqual(probes["unrelated"]["target"], "vw1")
        self.assertFalse(probes["unrelated-absent"]["denied"])
        self.assertIsNone(probes["unrelated-absent"]["target"])
        self.assertIsNone(
            probes["remove"]["patch"]["metadata"]["annotations"][annotation]
        )
        self.assertEqual(
            probes["change"]["patch"]["metadata"]["annotations"][annotation], "vw2"
        )
        self.assertEqual(
            probes["empty"]["patch"]["metadata"]["annotations"][annotation], ""
        )

    def test_fixtures_are_valid_for_every_kind(self) -> None:
        annotation = CHECKS["VM_TARGET_ANNOTATION"]
        for kind in CHECKS["VM_TARGET_KINDS"]:
            fixture = CHECKS["vm_target_fixture"](kind, "x", "osac", "vw1")
            self.assertEqual(fixture["kind"], kind)
            self.assertEqual(fixture["apiVersion"], "osac.openshift.io/v1alpha1")
            self.assertEqual(fixture["metadata"]["annotations"][annotation], "vw1")
            self.assertEqual(
                fixture["metadata"]["annotations"]["osac.openshift.io/management-state"],
                "unmanaged",
            )
            self.assertTrue(fixture["spec"], kind)

    def test_fixture_omits_the_annotation_when_no_target_is_set(self) -> None:
        annotation = CHECKS["VM_TARGET_ANNOTATION"]
        fixture = CHECKS["vm_target_fixture"]("Subnet", "x", "osac", None)
        self.assertNotIn(annotation, fixture["metadata"]["annotations"])


class DerivedImmutabilityPolicyTests(unittest.TestCase):
    def installed(self) -> dict:
        return {
            "spec": {
                "failurePolicy": "Fail",
                "matchConstraints": {"resourceRules": []},
                "variables": [{"name": "osacIdentity", "expression": "true"}],
                "validations": [
                    {
                        "expression": "variables.osacIdentity",
                        "message": "OSAC manages this resource; change it through the fulfillment API",
                        "reason": "Forbidden",
                    },
                    {
                        "expression": "!variables.vmTargetKind",
                        "message": "osac.openshift.io/vm-cluster is immutable after creation",
                        "reason": "Forbidden",
                    },
                ],
            }
        }

    def test_keeps_only_the_immutability_validation(self) -> None:
        policy, binding = CHECKS["derived_immutability_policy"](
            self.installed(), "probe-policy", "probe-ns"
        )
        self.assertEqual(policy["kind"], "ValidatingAdmissionPolicy")
        self.assertEqual(policy["metadata"], {"name": "probe-policy"})
        self.assertEqual(len(policy["spec"]["validations"]), 1)
        self.assertIn(
            "immutable after creation",
            policy["spec"]["validations"][0]["message"],
        )
        self.assertEqual(policy["spec"]["failurePolicy"], "Fail")
        self.assertEqual(
            policy["spec"]["variables"], [{"name": "osacIdentity", "expression": "true"}]
        )
        self.assertEqual(binding["kind"], "ValidatingAdmissionPolicyBinding")
        self.assertEqual(binding["spec"]["policyName"], "probe-policy")
        self.assertEqual(binding["spec"]["validationActions"], ["Deny"])
        self.assertEqual(
            binding["spec"]["matchResources"]["namespaceSelector"]["matchLabels"],
            {"kubernetes.io/metadata.name": "probe-ns"},
        )

    def test_rejects_a_policy_without_the_immutability_validation(self) -> None:
        policy = self.installed()
        policy["spec"]["validations"] = policy["spec"]["validations"][:1]
        with self.assertRaises(ValueError):
            CHECKS["derived_immutability_policy"](policy, "probe-policy", "probe-ns")


class ManifestsToJsonTests(unittest.TestCase):
    def test_parses_multiple_json_documents_from_kubectl(self) -> None:
        expected = [
            {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "registration"}},
            {"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": "network-class"}},
        ]
        manifest = """\
apiVersion: v1
kind: ConfigMap
metadata:
  name: registration
---
apiVersion: batch/v1
kind: Job
metadata:
  name: network-class
"""
        kubectl_output = "\n".join(json.dumps(doc, indent=2) for doc in expected) + "\n"
        script_globals = CHECKS["manifests_to_json"].__globals__
        original_run = script_globals["run"]

        def fake_run(args: list[str], stdin: str | None = None, check: bool = True) -> subprocess.CompletedProcess:
            self.assertEqual(args, ["kubectl", "create", "--dry-run=client", "-o", "json", "-f", "-"])
            self.assertEqual(stdin, manifest)
            return subprocess.CompletedProcess(args, 0, stdout=kubectl_output, stderr="")

        script_globals["run"] = fake_run
        try:
            self.assertEqual(CHECKS["manifests_to_json"](manifest), expected)
        finally:
            script_globals["run"] = original_run


if __name__ == "__main__":
    unittest.main()
