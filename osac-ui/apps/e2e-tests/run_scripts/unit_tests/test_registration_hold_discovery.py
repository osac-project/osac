"""Prove the disruptive registration-hold journey is reachable only through
its dedicated Playwright config.

The default config must not list the journey even when every fixture and
deployment setting is present, so a default invocation can never arm the
hold and restart the fulfillment controller alongside unrelated projects.
The dedicated config must list the held journey together with its
prerequisite/teardown chain.

Runs real `playwright --list` discovery against both configs — discovery
needs no deployed UI and no cluster.
"""

import os
from pathlib import Path
import subprocess
import unittest


UI_DIR = Path(__file__).resolve().parents[4]
HOLD_SPEC = "storage.registration-hold.spec.ts"
PREREQ_CREATE_SPEC = "storage-prerequisites.create.spec.ts"
PREREQ_DELETE_SPEC = "storage-prerequisites.delete.spec.ts"
DEDICATED_CONFIG = "playwright.registration-hold.config.ts"


class RegistrationHoldDiscoveryTests(unittest.TestCase):
    def discover(self, *args):
        # Strip inherited OSAC_* configuration and KUBECONFIG so each test
        # controls exactly which inputs exist, then set every fixture and
        # deployment setting: the default config must exclude the journey
        # even when a run could otherwise arm the hold for real.
        env = {key: value for key, value in os.environ.items() if not key.startswith("OSAC_")}
        env.pop("KUBECONFIG", None)
        env.update(
            OSAC_UI_BASE_URL="http://localhost:5173",
            OSAC_REGISTRATION_HOLD_BIN="/usr/bin/true",
            OSAC_REGISTRATION_HOLD_KUBECONFIG="/dev/null",
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
        )
        return subprocess.run(
            [
                "pnpm",
                "--filter",
                "@osac/playwright",
                "exec",
                "playwright",
                "test",
                "--list",
                *args,
            ],
            cwd=UI_DIR,
            env=env,
            text=True,
            capture_output=True,
            check=False,
            timeout=240,
        )

    def test_default_config_excludes_the_journey(self):
        result = self.discover("--no-deps")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(
            HOLD_SPEC,
            result.stdout,
            "the default config must never list the disruptive journey",
        )

    def test_dedicated_config_lists_the_journey_and_its_chain(self):
        result = self.discover(f"--config={DEDICATED_CONFIG}")
        self.assertEqual(result.returncode, 0, result.stderr)
        for spec in (HOLD_SPEC, PREREQ_CREATE_SPEC, PREREQ_DELETE_SPEC):
            self.assertIn(spec, result.stdout, f"the dedicated config must list {spec}")


if __name__ == "__main__":
    unittest.main()
