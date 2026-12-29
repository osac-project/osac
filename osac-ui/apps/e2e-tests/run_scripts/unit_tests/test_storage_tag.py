"""Exercise storage flow selection without a deployed cluster."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest

UI_DIR = Path(__file__).resolve().parents[4]
RUNNER = UI_DIR / "apps/e2e-tests/run_scripts/run-ui-e2e.sh"


class StorageTagTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.output = self.root / "args"
        self.stub("oc", "exit 1")
        self.stub("curl", "printf 200")
        self.stub(
            "pnpm",
            'if [[ " $* " == *" test "* ]]; then printf "%s\\n" "$@" > "$TEST_ARGS"; fi',
        )

    def stub(self, name, body):
        path = self.bin / name
        path.write_text(f"#!/usr/bin/env bash\n{body}\n")
        path.chmod(0o755)

    def run_tag(self, *args):
        env = {key: value for key, value in os.environ.items() if not key.startswith("OSAC_")}
        env.update(
            PATH=f"{self.bin}:{env['PATH']}",
            OSAC_UI_BASE_URL="http://localhost:5173",
            OSAC_CLI_PATH="/usr/bin/true",
            TEST_ARGS=str(self.output),
        )
        return subprocess.run(
            ["bash", str(RUNNER), "--tag=vmaas_storage", *args],
            cwd=UI_DIR,
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_list_selects_storage_project_with_prerequisite_dependencies(self):
        result = self.run_tag("--list")
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-storage", args)
        self.assertNotIn("--no-deps", args)
        self.assertIn("--list", args)

    def test_full_flow_lists_without_preprovisioned_fixtures(self):
        env = {key: value for key, value in os.environ.items() if not key.startswith("OSAC_")}
        env.update(
            PATH=f"{self.bin}:{env['PATH']}",
            OSAC_UI_BASE_URL="http://localhost:5173",
            OSAC_CLI_PATH="/usr/bin/true",
            TEST_ARGS=str(self.output),
        )
        result = subprocess.run(
            ["bash", str(RUNNER), "--tag=vmaas_all", "--list"],
            cwd=UI_DIR,
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-all-full-flows", args)
        self.assertIn("--list", args)

    def test_run_requires_admin_credentials(self):
        """The storage flow needs the provider admin password like every other flow."""
        result = self.run_tag()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Admin password is required", result.stderr)
        self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()
