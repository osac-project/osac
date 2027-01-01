"""Exercise the opt-in vm_create_validation flow tag without a deployed cluster."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest


UI_DIR = Path(__file__).resolve().parents[4]
RUNNER = UI_DIR / "apps/e2e-tests/run_scripts/run-ui-e2e.sh"


class VmCreateValidationTagTests(unittest.TestCase):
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
            'if [[ " $* " == *" test "* ]]; then\n'
            '  printf "%s\\n" "$@" > "$TEST_ARGS"\n'
            "fi",
        )
        # The runner probes the CLI login with coreutils timeout, which macOS
        # does not ship; the stub drops the duration and runs the command.
        self.stub("timeout", 'shift\nexec "$@"')

    def stub(self, name, body):
        path = self.bin / name
        path.write_text(f"#!/usr/bin/env bash\n{body}\n")
        path.chmod(0o755)

    def run_runner(self, *args, tag="vm_create_validation", **env_overrides):
        # Strip inherited OSAC_* configuration and KUBECONFIG so each test
        # controls exactly which inputs exist; a developer machine usually
        # has KUBECONFIG set, and the preflight falls back to it.
        env = {key: value for key, value in os.environ.items() if not key.startswith("OSAC_")}
        env.pop("KUBECONFIG", None)
        env.update(
            PATH=f"{self.bin}:{env['PATH']}",
            OSAC_UI_BASE_URL="http://localhost:5173",
            OSAC_CLI_PATH="/usr/bin/true",
            TEST_ARGS=str(self.output),
        )
        env.update(env_overrides)
        command = ["bash", str(RUNNER)]
        if tag is not None:
            command.append(f"--tag={tag}")
        return subprocess.run(
            [*command, *args],
            cwd=UI_DIR,
            env=env,
            text=True,
            capture_output=True,
            check=False,
        )

    def test_list_selects_the_vm_create_validation_project(self):
        """The tag must select the same project the --project invocation uses."""
        result = self.run_runner("--list")
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-vm-create-validation", args)
        # The suite's prerequisite/teardown chain is part of the project's
        # dependencies and must run; the tag must not disable them.
        self.assertNotIn("--no-deps", args)
        self.assertIn("--list", args)

    def test_help_documents_the_opt_in_flow(self):
        """The help text must say the flow is opt-in and excluded from vmaas_all."""
        result = self.run_runner("--help", tag=None)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("vm_create_validation", result.stdout)
        self.assertIn("OPT-IN", result.stdout)
        self.assertIn("NOT part of", result.stdout)
        self.assertIn("vmaas_all", result.stdout)
        self.assertIn("OSAC_QUOTA_TENANT", result.stdout)

    def test_vmaas_all_does_not_gain_the_suite(self):
        """Adding the tag must not pull the suite into the umbrella flow."""
        result = self.run_runner("--tag=vmaas_all", "--list")
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-all-full-flows", args)
        self.assertNotIn("--project=vmaas-vm-create-validation", args)


if __name__ == "__main__":
    unittest.main()
