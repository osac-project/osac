"""Exercise VM flow selection and preflight without a deployed cluster."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest

UI_DIR = Path(__file__).resolve().parents[4]
RUNNER = UI_DIR / "apps/e2e-tests/run_scripts/run-ui-e2e.sh"


class VmFlowTagTests(unittest.TestCase):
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

    def run_tag(self, tag, *args, **env_overrides):
        env = {key: value for key, value in os.environ.items() if not key.startswith("OSAC_")}
        env.update(
            PATH=f"{self.bin}:{env['PATH']}",
            OSAC_UI_BASE_URL="http://localhost:5173",
            OSAC_CLI_PATH="/usr/bin/true",
            TEST_ARGS=str(self.output),
        )
        env.update(env_overrides)
        return subprocess.run(
            ["/bin/bash", str(RUNNER), f"--tag={tag}", *args],
            cwd=UI_DIR,
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_list_selects_storage_project_with_prerequisite_dependencies(self):
        result = self.run_tag("vmaas_storage", "--list")
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-storage", args)
        self.assertNotIn("--no-deps", args)
        self.assertIn("--list", args)

    def test_full_flows_list_without_ssh_prerequisites(self):
        for tag, project in (
            ("vmaas_all", "vmaas-all-full-flows"),
            ("vmaas_full_happy_basic", "vmaas_full_happy_basic"),
        ):
            with self.subTest(tag=tag):
                result = self.run_tag(tag, "--list")
                self.assertEqual(result.returncode, 0, result.stderr)
                args = self.output.read_text().splitlines()
                self.assertIn(f"--project={project}", args)
                self.assertIn("--list", args)

    def test_run_requires_admin_credentials(self):
        """The storage flow needs the provider admin password like every other flow."""
        result = self.run_tag("vmaas_storage")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Admin password is required", result.stderr)
        self.assertFalse(self.output.exists())

    def test_full_flows_reject_a_missing_vm_kubeconfig(self):
        for tag in ("vmaas_full_happy_basic", "vmaas_all"):
            with self.subTest(tag=tag):
                result = self.run_tag(tag)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Set OSAC_VM_KUBECONFIG", result.stderr)
                self.assertFalse(self.output.exists())

    def test_full_flow_rejects_an_invalid_hub_kubeconfig(self):
        kubeconfig = self.root / "kubeconfig"
        kubeconfig.touch()
        result = self.run_tag(
            "vmaas_full_happy_basic",
            OSAC_VM_KUBECONFIG=str(kubeconfig),
            OSAC_HUB_KUBECONFIG=str(self.root),
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("OSAC_HUB_KUBECONFIG must point to a readable kubeconfig", result.stderr)
        self.assertFalse(self.output.exists())

    def test_full_flow_reports_a_missing_ssh_tool(self):
        kubeconfig = self.root / "kubeconfig"
        kubeconfig.touch()
        self.stub("ssh", "exit 0")
        result = self.run_tag(
            "vmaas_full_happy_basic", OSAC_VM_KUBECONFIG=str(kubeconfig), PATH=str(self.bin)
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("VM SSH requires 'virtctl' on PATH", result.stderr)
        self.assertFalse(self.output.exists())

    def test_standalone_vm_creation_does_not_require_ssh_prerequisites(self):
        result = self.run_tag("create_vm")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Admin password is required", result.stderr)
        self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()
