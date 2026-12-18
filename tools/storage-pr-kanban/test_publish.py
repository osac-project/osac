"""Exercise collection through real assembly without services or deployments."""

from contextlib import redirect_stderr, redirect_stdout
from copy import deepcopy
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from collect import load_scope
from publish import assemble_site, build_live_site, main
from projection import validate_snapshot
from test_collect import FakeGitHub, NOW, SINCE
from test_support import REPO

FIXTURE = Path(__file__).parent / "fixtures/demo.json"


class AssemblyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.site = Path(self.tmp.name) / "site"
        self.site.mkdir()
        self.legacy = [{"slug": "storage-pr-dashboard", "title": "Storage", "description": "Existing dashboard"},
                       {"slug": "another-dashboard", "title": "Other", "description": "Other dashboard"}]
        (self.site / "dashboards.json").write_text(json.dumps(self.legacy))
        for entry in self.legacy:
            directory = self.site / entry["slug"]
            directory.mkdir()
            (directory / "data.json").write_text('{"unchanged": true}\n')
            (directory / "index.html").write_text('Existing dashboard template\n')
        (self.site / "index.html").write_text('Existing site index\n')
        self.snapshot = json.loads(FIXTURE.read_text())

    def contents(self):
        return {str(p.relative_to(self.site)): p.read_bytes() for p in self.site.rglob("*") if p.is_file()}

    def test_actual_assembly_preserves_other_dashboards_and_adds_one_index_entry(self):
        before = self.contents()
        target = assemble_site(self.site, self.snapshot, allow_fixture=True)
        self.assertEqual(target, self.site / "storage-pr-kanban")
        for path, content in before.items():
            if path != "dashboards.json":
                self.assertEqual((self.site / path).read_bytes(), content)
        manifest = json.loads((self.site / "dashboards.json").read_text())
        self.assertEqual(manifest[:-1], self.legacy)
        self.assertEqual(manifest[-1]["slug"], "storage-pr-kanban")
        self.assertIn("FICTIONAL", manifest[-1]["title"])
        self.assertEqual(set(p.name for p in target.iterdir()), {"index.html", "schema.json", "data.json"})
        self.assertEqual(json.loads((target / "data.json").read_text()), self.snapshot)
        self.assertIn("Position unavailable", (target / "index.html").read_text())
        assemble_site(self.site, self.snapshot, allow_fixture=True)
        self.assertEqual(json.loads((self.site / "dashboards.json").read_text()), manifest)

    def test_fixture_is_never_accepted_for_publication_even_with_acknowledgment(self):
        before = self.contents()
        with self.assertRaises(ValueError):
            assemble_site(self.site, self.snapshot, allow_fixture=True, for_publication=True)
        self.assertEqual(self.contents(), before)

    def test_private_metadata_and_invalid_queue_scope_leave_site_unchanged(self):
        before = self.contents()
        for mutate in (lambda data: data["cards"][0].update(private_notes="DO_NOT_EXPORT"),
                       lambda data: data["cards"][4]["queue"]["value"].update(base="unrelated")):
            data = deepcopy(self.snapshot)
            mutate(data)
            with self.assertRaises(ValueError):
                assemble_site(self.site, data, allow_fixture=True)
            self.assertEqual(self.contents(), before)

    def test_unknown_counts_cannot_be_presented_as_known_empty(self):
        self.snapshot["open_pull_requests"].update(status="unavailable", count=0)
        with self.assertRaises(ValueError):
            assemble_site(self.site, self.snapshot, allow_fixture=True)

    def test_real_collect_project_validate_render_assemble_path_with_synthetic_transport(self):
        config = Path(self.tmp.name) / "scope.toml"
        config.write_text(f'repos = ["{REPO}"]\nfilter_authors = ["fixture-contributor"]\n')
        client = FakeGitHub()
        client.fail_graphql = True
        before = self.contents()
        build_live_site(self.site, load_scope(config), SINCE, NOW, client=client, clock=lambda: NOW)
        data = json.loads((self.site / "storage-pr-kanban/data.json").read_text())
        validate_snapshot(data)
        self.assertEqual(data["mode"], "live")
        self.assertEqual(data["cards"][0]["queue"]["status"], "unavailable")
        self.assertIn("Queue membership and position unavailable", (self.site / "storage-pr-kanban/index.html").read_text())
        self.assertEqual((self.site / "storage-pr-dashboard/data.json").read_bytes(), before["storage-pr-dashboard/data.json"])

    def test_commit_failure_rolls_back_only_the_pilot(self):
        assemble_site(self.site, self.snapshot, allow_fixture=True)
        before = self.contents()
        self.snapshot["cards"][0]["title"] = "New fixture revision"
        with patch("publish.os.replace", side_effect=OSError("synthetic manifest failure")):
            with self.assertRaises(OSError):
                assemble_site(self.site, self.snapshot, allow_fixture=True)
        self.assertEqual(self.contents(), before)

    def test_symlink_target_and_unexpected_files_are_not_overwritten(self):
        target = self.site / "storage-pr-kanban"
        target.symlink_to(self.site / "storage-pr-dashboard", target_is_directory=True)
        with self.assertRaises(ValueError):
            assemble_site(self.site, self.snapshot, allow_fixture=True)
        target.unlink()
        target.mkdir()
        (target / "user-note.txt").write_text("Preserve this unrelated file")
        with self.assertRaises(ValueError):
            assemble_site(self.site, self.snapshot, allow_fixture=True)
        self.assertTrue((target / "user-note.txt").exists())

    def test_fixture_cli_is_explicit_network_free_and_blocked_in_publication_workflow(self):
        args = ["--site-root", str(self.site), "--fixture", str(FIXTURE)]
        with redirect_stderr(io.StringIO()), redirect_stdout(io.StringIO()), patch("publish.GitHubClient", side_effect=AssertionError("Network must not be used")):
            self.assertEqual(main(args), 1)
            self.assertEqual(main([*args, "--allow-fixture"]), 0)
            before = self.contents()
            with patch.dict(os.environ, {"GITHUB_WORKFLOW": "Publish site"}):
                self.assertEqual(main([*args, "--allow-fixture"]), 1)
            self.assertEqual(self.contents(), before)

    def test_fixture_cli_rejects_a_live_labeled_input(self):
        self.snapshot["mode"] = "live"
        source = Path(self.tmp.name) / "not-a-fixture.json"
        source.write_text(json.dumps(self.snapshot))
        before = self.contents()
        with redirect_stderr(io.StringIO()), redirect_stdout(io.StringIO()):
            self.assertEqual(main(["--site-root", str(self.site), "--fixture", str(source), "--allow-fixture"]), 1)
        self.assertEqual(self.contents(), before)


if __name__ == "__main__":
    unittest.main()
