"""Exercise the opt-in registration-hold flow tag without a deployed cluster."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest


UI_DIR = Path(__file__).resolve().parents[4]
RUNNER = UI_DIR / "apps/e2e-tests/run_scripts/run-ui-e2e.sh"


class RegistrationHoldTagTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.output = self.root / "args"
        self.hold_kubeconfig_output = self.root / "hold-kubeconfig"
        self.oc_args = self.root / "oc-args"
        self.oc_kubeconfig = self.root / "oc-kubeconfig"
        self.stub("oc", "exit 1")
        self.stub("curl", "printf 200")
        self.stub(
            "pnpm",
            'if [[ " $* " == *" test "* ]]; then\n'
            '  printf "%s\\n" "$@" > "$TEST_ARGS"\n'
            '  printf "%s" "${OSAC_REGISTRATION_HOLD_KUBECONFIG:-}" > "$TEST_HOLD_KUBECONFIG"\n'
            'fi',
        )
        # The runner probes the CLI login with coreutils timeout, which macOS
        # does not ship; the stub drops the duration and runs the command.
        self.stub("timeout", 'shift\nexec "$@"')
        # The runner only checks that the fixture binary is an executable
        # regular file, so a no-op script stands in for the real Go binary.
        self.hold_bin = self.root / "registration-hold-fixture"
        self.hold_bin.write_text("#!/usr/bin/env bash\nexit 0\n")
        self.hold_bin.chmod(0o755)
        self.kubeconfig = self.root / "kubeconfig"
        self.kubeconfig.write_text("apiVersion: v1\n")
        self.password_file = self.root / "admin-password"
        self.password_file.write_text("test password\n")

    def stub(self, name, body):
        path = self.bin / name
        path.write_text(f"#!/usr/bin/env bash\n{body}\n")
        path.chmod(0o755)

    IDP = {
        "OSAC_STORAGE_E2E_IDP_URL": "https://idp.example.test",
        "OSAC_STORAGE_E2E_IDP_ADMIN_USERNAME": "idp-admin",
        "OSAC_STORAGE_E2E_IDP_ADMIN_PASSWORD": "idp-test-password",
    }

    def run_runner(self, *args, tag="full_vm_registration_hold", **env_overrides):
        # Strip the inherited OSAC_* configuration and KUBECONFIG so each test
        # controls exactly which registration-hold inputs exist; a developer
        # machine usually has KUBECONFIG set, and the preflight falls back to
        # it.
        env = {key: value for key, value in os.environ.items() if not key.startswith("OSAC_")}
        env.pop("KUBECONFIG", None)
        env.update(
            PATH=f"{self.bin}:{env['PATH']}",
            OSAC_UI_BASE_URL="http://localhost:5173",
            OSAC_CLI_PATH="/usr/bin/true",
            TEST_ARGS=str(self.output),
            TEST_HOLD_KUBECONFIG=str(self.hold_kubeconfig_output),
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

    def test_list_selects_registration_hold_project_without_inputs(self):
        """Listing needs no fixture inputs: the preflight only gates a real run."""
        result = self.run_runner("--list")
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-storage-registration-hold", args)
        # The disruptive journey lives only in its dedicated config; the
        # default config must never be able to arm the hold.
        self.assertIn("--config=playwright.registration-hold.config.ts", args)
        self.assertNotIn("--no-deps", args)
        self.assertIn("--list", args)

    def test_help_documents_the_opt_in_flow(self):
        """The help text must say the flow is opt-in and excluded from vmaas_all."""
        result = self.run_runner("--help", tag=None)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("full_vm_registration_hold", result.stdout)
        self.assertIn("OPT-IN", result.stdout)
        self.assertIn("NOT part of vmaas_all", result.stdout)

    def test_missing_binary_fails_preflight(self):
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            OSAC_REGISTRATION_HOLD_KUBECONFIG=str(self.kubeconfig),
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Set OSAC_REGISTRATION_HOLD_BIN", result.stderr)
        self.assertFalse(self.output.exists())

    def test_missing_kubeconfig_fails_preflight(self):
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("needs a kubeconfig", result.stderr)
        self.assertFalse(self.output.exists())

    def test_missing_context_fails_preflight(self):
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_KUBECONFIG=str(self.kubeconfig),
            **self.IDP,
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Set OSAC_REGISTRATION_HOLD_CONTEXT", result.stderr)
        self.assertFalse(self.output.exists())

    def test_missing_identity_provider_setting_fails_preflight(self):
        """A silent skip would look green; every missing IdP setting must fail fast, by name."""
        for missing in self.IDP:
            with self.subTest(missing=missing):
                idp = {key: value for key, value in self.IDP.items() if key != missing}
                result = self.run_runner(
                    f"--admin-password-file={self.password_file}",
                    "--allow-root-e2e",
                    OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
                    OSAC_REGISTRATION_HOLD_KUBECONFIG=str(self.kubeconfig),
                    OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
                    **idp,
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(missing, result.stderr)
                self.assertNotIn("idp-test-password", result.stderr + result.stdout)

    def test_valid_inputs_reach_the_registration_hold_project(self):
        """With all inputs present the run reaches Playwright with the flow project."""
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            "--allow-root-e2e",
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_KUBECONFIG=str(self.kubeconfig),
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-storage-registration-hold", args)
        self.assertNotIn("--list", args)

    def test_vmaas_all_does_not_include_the_registration_hold_flow(self):
        """The umbrella tag must keep working, and selecting it, without any registration-hold input."""
        result = self.run_runner("--list", tag="vmaas_all")
        self.assertEqual(result.returncode, 0, result.stderr)
        args = self.output.read_text().splitlines()
        self.assertIn("--project=vmaas-all-full-flows", args)
        self.assertNotIn("--project=vmaas-storage-registration-hold", args)

    def test_exports_the_original_kubeconfig_fallback_to_playwright(self):
        """The runner unsets KUBECONFIG; the fixture still needs its explicit target."""
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            "--allow-root-e2e",
            KUBECONFIG=str(self.kubeconfig),
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.hold_kubeconfig_output.read_text(), str(self.kubeconfig))

    def test_explicit_fixture_kubeconfig_wins_over_the_runner_kubeconfig(self):
        """Route-discovery credentials must never replace an explicit fixture target."""
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            "--allow-root-e2e",
            KUBECONFIG=str(self.root / "other-kubeconfig"),
            OSAC_REGISTRATION_HOLD_KUBECONFIG=str(self.kubeconfig),
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.hold_kubeconfig_output.read_text(), str(self.kubeconfig))

    def test_relative_fixture_kubeconfig_is_exported_absolute(self):
        """pnpm --filter exec runs Playwright from apps/playwright; a relative
        kubeconfig would identify a different file there, so the runner must
        export the absolutized path."""
        rel_name = "hold-kubeconfig-relative-test"
        rel_path = UI_DIR / rel_name
        rel_path.write_text("apiVersion: v1\n")
        self.addCleanup(lambda: rel_path.unlink(missing_ok=True))
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            "--allow-root-e2e",
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_KUBECONFIG=rel_name,
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.hold_kubeconfig_output.read_text(), str(rel_path))

    def test_fallback_derivation_uses_the_fixture_context(self):
        """When route lookup fails, the API-server fallback must honor the
        fixture context too: a kubeconfig whose current context points at
        cluster A must not derive cluster A's routes while the fixture
        targets cluster B."""
        self.stub(
            "oc",
            'printf "%s\\n" "$@" > "$TEST_OC_ARGS"\n'
            'if [[ "$*" == *" config view "* ]]; then\n'
            '  if [[ "$*" == *" --context test-context "* ]]; then\n'
            '    printf "https://api.cluster-b.test:6443"\n'
            "  else\n"
            '    printf "https://api.cluster-a.test:6443"\n'
            "  fi\n"
            "  exit 0\n"
            "fi\n"
            "exit 1",
        )
        ui_base_output = self.root / "ui-base"
        self.stub(
            "pnpm",
            'if [[ " $* " == *" test "* ]]; then\n'
            '  printf "%s\\n" "$@" > "$TEST_ARGS"\n'
            '  printf "%s" "${OSAC_REGISTRATION_HOLD_KUBECONFIG:-}" > "$TEST_HOLD_KUBECONFIG"\n'
            '  printf "%s" "${OSAC_UI_BASE_URL:-}" > "$TEST_UI_BASE_URL"\n'
            "fi",
        )
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            "--allow-root-e2e",
            OSAC_UI_BASE_URL="",
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_KUBECONFIG=str(self.kubeconfig),
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
            TEST_OC_ARGS=str(self.oc_args),
            TEST_UI_BASE_URL=str(ui_base_output),
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        # The derived route came from the fixture context's cluster, never
        # from the kubeconfig's current context.
        self.assertEqual(
            ui_base_output.read_text(), "https://osac-ui-osac.apps.cluster-b.test"
        )
        oc_args = self.oc_args.read_text().splitlines()
        self.assertIn("--context", oc_args)
        self.assertIn("test-context", oc_args)

    def test_discovery_uses_the_fixture_kubeconfig_and_context(self):
        """Route discovery must resolve the fixture kubeconfig and context, not
        the kubeconfig's current context or an ambient candidate, so the VM is
        created on the same cluster the hold restarts."""
        self.stub(
            "oc",
            'printf "%s\\n" "$@" > "$TEST_OC_ARGS"\n'
            'printf "%s" "${KUBECONFIG:-}" > "$TEST_OC_KUBECONFIG"\n'
            "printf ui-route.test",
        )
        result = self.run_runner(
            f"--admin-password-file={self.password_file}",
            "--allow-root-e2e",
            OSAC_REGISTRATION_HOLD_BIN=str(self.hold_bin),
            OSAC_REGISTRATION_HOLD_KUBECONFIG=str(self.kubeconfig),
            OSAC_REGISTRATION_HOLD_CONTEXT="test-context",
            **self.IDP,
            TEST_OC_ARGS=str(self.oc_args),
            TEST_OC_KUBECONFIG=str(self.oc_kubeconfig),
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.oc_kubeconfig.read_text(), str(self.kubeconfig))
        oc_args = self.oc_args.read_text().splitlines()
        self.assertIn("--context", oc_args)
        self.assertIn("test-context", oc_args)


if __name__ == "__main__":
    unittest.main()
