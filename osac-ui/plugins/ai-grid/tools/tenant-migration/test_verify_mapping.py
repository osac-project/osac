import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

DIRECTORY = Path(__file__).resolve().parent
SCRIPT = DIRECTORY / "verify_mapping.py"


def check_mapping(path: Path) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(SCRIPT), str(path)],
        capture_output=True,
        text=True,
        check=False,
    )


class VerifyMappingTest(unittest.TestCase):
    def test_valid_mapping_leaves_live_gate_pending(self) -> None:
        result = check_mapping(DIRECTORY / "fixtures" / "mapped.json")

        self.assertEqual(result.returncode, 0, result.stderr)
        report = json.loads(result.stdout)
        self.assertEqual(report["mappingCheck"], "passed")
        self.assertEqual(report["activation"], "pending_live_verification")
        self.assertEqual(report["issues"], [])
        self.assertNotIn("synthetic-owner", result.stdout)
        self.assertNotIn("provider-001", result.stdout)
        self.assertNotIn("osac-701", result.stdout)

    def test_holds_entire_group_on_missing_or_ambiguous_mappings(self) -> None:
        result = check_mapping(DIRECTORY / "fixtures" / "hold.json")

        self.assertEqual(result.returncode, 1)
        report = json.loads(result.stdout)
        self.assertEqual(report["activation"], "hold_group")
        self.assertIn(
            {"collection": "mappings", "row": 1, "code": "ambiguous_mapping"},
            report["issues"],
        )
        self.assertIn(
            {"collection": "organizations", "row": 3, "code": "missing_mapping"},
            report["issues"],
        )
        self.assertIn(
            {"collection": "subscriptions", "row": 2, "code": "hold_on_original_source"},
            report["issues"],
        )

    def test_holds_mappings_for_different_owners_even_with_valid_ids(self) -> None:
        manifest = json.loads((DIRECTORY / "fixtures" / "mapped.json").read_text())
        manifest["mappings"][0]["tenantId"], manifest["mappings"][1]["tenantId"] = (
            manifest["mappings"][1]["tenantId"],
            manifest["mappings"][0]["tenantId"],
        )
        with tempfile.TemporaryDirectory() as base:
            path = Path(base) / "fixture.json"
            path.write_text(json.dumps(manifest))
            result = check_mapping(path)

        self.assertEqual(result.returncode, 1)
        report = json.loads(result.stdout)
        self.assertEqual(report["activation"], "hold_group")
        self.assertEqual(
            [issue["row"] for issue in report["issues"] if issue["code"] == "ownership_mismatch"],
            [1, 2],
        )

    def test_holds_when_ownership_evidence_identifies_multiple_tenants(self) -> None:
        manifest = json.loads((DIRECTORY / "fixtures" / "mapped.json").read_text())
        manifest["tenants"][1]["ownerRef"] = manifest["tenants"][0]["ownerRef"]
        with tempfile.TemporaryDirectory() as base:
            path = Path(base) / "fixture.json"
            path.write_text(json.dumps(manifest))
            result = check_mapping(path)

        self.assertEqual(result.returncode, 1)
        report = json.loads(result.stdout)
        self.assertEqual(report["activation"], "hold_group")
        self.assertIn(
            {"collection": "mappings", "row": 1, "code": "ambiguous_ownership"},
            report["issues"],
        )

    def test_rejects_duplicate_json_keys_without_echoing_input(self) -> None:
        with tempfile.TemporaryDirectory() as base:
            path = Path(base) / "fixture.json"
            path.write_text('{"synthetic-private-field": [], "synthetic-private-field": []}')
            result = check_mapping(path)

        self.assertEqual(result.returncode, 2)
        self.assertEqual(result.stdout, "")
        self.assertNotIn("synthetic-private-field", result.stderr)
