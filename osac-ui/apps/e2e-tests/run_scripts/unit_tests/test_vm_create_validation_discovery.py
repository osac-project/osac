"""Prove the opt-in VM-10 suite stays out of the umbrella flow, including
transitive project dependencies.

The stubbed tag test pins the FLOW_CONFIG mapping only; it cannot see the
Playwright project graph. Real discovery resolves dependencies, so adding
vmaas-vm-create-validation as a dependency of any umbrella-chain project
would surface its spec here and fail this test — even when the quota journey
is fully configured.
"""

import os
from pathlib import Path
import subprocess
import unittest


UI_DIR = Path(__file__).resolve().parents[4]
VM10_SPEC = "vm-create-validation.spec.ts"


class VmCreateValidationDiscoveryTests(unittest.TestCase):
    def discover(self, project):
        # Strip inherited OSAC_* configuration and KUBECONFIG so the test
        # controls its inputs, then enable the quota journey: the exclusion
        # must hold even when the suite is fully configured.
        env = {key: value for key, value in os.environ.items() if not key.startswith("OSAC_")}
        env.pop("KUBECONFIG", None)
        env.update(
            OSAC_UI_BASE_URL="http://localhost:5173",
            OSAC_QUOTA_TENANT="tenant-item-e2e-discovery",
        )
        return subprocess.run(
            [
                "pnpm",
                "--filter",
                "@osac/playwright",
                "exec",
                "playwright",
                "test",
                f"--project={project}",
                "--list",
            ],
            cwd=UI_DIR,
            env=env,
            text=True,
            capture_output=True,
            check=False,
            timeout=240,
        )

    def test_umbrella_excludes_the_suite_transitively(self):
        result = self.discover("vmaas-all-full-flows")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(
            VM10_SPEC,
            result.stdout,
            "the umbrella project chain must not include the opt-in VM-10 suite, "
            "even as a transitive dependency",
        )

    def test_explicit_selection_discovers_the_suite(self):
        result = self.discover("vmaas-vm-create-validation")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(VM10_SPEC, result.stdout)


if __name__ == "__main__":
    unittest.main()
