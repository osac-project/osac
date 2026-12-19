"""Exercise collection through real assembly without services or deployments."""

from contextlib import redirect_stderr, redirect_stdout
from copy import deepcopy
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import textwrap
import unittest
from unittest.mock import patch

from collect import load_scope
from publish import assemble_site, build_live_site, main
from projection import ROOT, validate_snapshot
from test_collect import FakeGitHub, NOW, SINCE
from test_support import REPO, connection, graph, queued, team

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

    def test_malformed_enrichment_preserves_verified_cards_through_live_assembly(self):
        config = Path(self.tmp.name) / "scope.toml"
        config.write_text(f'repos = ["{REPO}"]\nfilter_authors = ["fixture-contributor"]\n')
        client = FakeGitHub()
        public_get = client.get

        def get(endpoint, **kwargs):
            if endpoint.endswith("/requested_reviewers"):
                return {"users": [{"login": "fixture-reviewer"}], "teams": []}
            if "/rules/branches/" in endpoint:
                return [{"type": "required_status_checks", "parameters": None}]
            if endpoint.endswith("/protection"):
                return {"required_status_checks": {"contexts": None}}
            if "/contents/" in endpoint:
                return {"encoding": "base64", "content": None}
            return public_get(endpoint, **kwargs)

        gql = queued()
        gql["repository"]["pullRequest"].update(
            reviewDecision=[], commits={"nodes": None}, mergeQueueEntry=[],
            reviewRequests={"pageInfo": None, "nodes": []})
        before = self.contents()
        with patch.object(client, "get", side_effect=get), patch.object(client, "graphql", return_value=gql):
            build_live_site(self.site, load_scope(config), SINCE, NOW, client=client, clock=lambda: NOW)
        data = json.loads((self.site / "storage-pr-kanban/data.json").read_text())
        validate_snapshot(data)
        self.assertEqual(data["open_pull_requests"], {"status": "known", "count": 1})
        card = data["cards"][0]
        self.assertEqual(card["lane"], "queued")
        self.assertTrue(card["queue"]["value"]["member"])
        self.assertIsNone(card["queue"]["value"]["position"])
        for key in ("approval", "ci", "owner_groups"):
            self.assertEqual(card[key]["status"], "unavailable")
        for key in ("rules", "classic"):
            self.assertEqual(card["policy"][key]["status"], "unavailable")
        self.assertEqual(card["review_requests"]["status"], "known")
        self.assertEqual(card["review_requests"]["value"], [
            {"kind": "user", "identifier": "fixture-reviewer", "as_code_owner": None},
        ])
        self.assertIn("Position unavailable", (self.site / "storage-pr-kanban/index.html").read_text())
        for path, content in before.items():
            if path != "dashboards.json":
                self.assertEqual((self.site / path).read_bytes(), content)
        self.assertEqual(json.loads((self.site / "dashboards.json").read_text())[:-1], self.legacy)

    def test_truncated_origins_cannot_publish_a_team_identified_as_secret(self):
        config = Path(self.tmp.name) / "scope.toml"
        config.write_text(f'repos = ["{REPO}"]\nfilter_authors = ["fixture-contributor"]\n')
        client = FakeGitHub()
        public_get = client.get

        def get(endpoint, **kwargs):
            if endpoint.endswith("/requested_reviewers"):
                return {"users": [{"login": "fixture-reviewer"}],
                        "teams": [{"slug": "fixture-hidden"}]}
            return public_get(endpoint, **kwargs)

        for more in (False, True):
            with self.subTest(truncated=more), patch.object(client, "get", side_effect=get), patch.object(
                    client, "graphql", return_value=graph(reviewRequests=connection([
                        {"requestedReviewer": team("fixture-hidden", "SECRET"), "asCodeOwner": True},
                    ], more=more))):
                build_live_site(self.site, load_scope(config), SINCE, NOW, client=client, clock=lambda: NOW)
                data = json.loads((self.site / "storage-pr-kanban/data.json").read_text())
                requests = data["cards"][0]["review_requests"]
                self.assertEqual(requests["status"], "partial")
                self.assertEqual([r["identifier"] for r in requests["value"]], ["fixture-reviewer"])
                for content in self.contents().values():
                    self.assertNotIn(b"fixture-hidden", content)

    def test_workflow_assembly_cannot_copy_unvalidated_pilot_files(self):
        # Run the consumer's shell, not a parallel implementation of its copy loop.
        workflow = (ROOT / ".github/workflows/publish-site.yml").read_text()
        match = re.search(r"(?m)^      - name: Assemble site\n        run: \|\n((?:          .*\n|\n)+)", workflow)
        self.assertIsNotNone(match, "Locate the actual site assembly step")
        checkout = Path(self.tmp.name) / "checkout"
        for directory in ("docs/pr-dashboard", "docs/storage-pr-dashboard", "docs/connectivity-pr-dashboard",
                          "docs/storage-pr-kanban", "presentations", "fulfillment-service/pages/openapi"):
            (checkout / directory).mkdir(parents=True)
        shutil.copytree(ROOT / "tools/pr-notify", checkout / "tools/pr-notify")
        legacy = {}
        for slug in ("pr-dashboard", "storage-pr-dashboard", "connectivity-pr-dashboard"):
            for name in ("index.html", "data.json"):
                relative = f"{slug}/{name}"
                legacy[relative] = f"Fictional legacy fixture: {relative}\n".encode()
                (checkout / "docs" / relative).write_bytes(legacy[relative])
        (checkout / "docs/storage-pr-kanban/data.json").write_text(json.dumps(self.snapshot))
        (checkout / "docs/storage-pr-kanban/raw-response.txt").write_text("UNVALIDATED_PILOT_INPUT")
        (checkout / "index.html").write_text("Fictional site index")
        (checkout / "presentations/demo.html").write_text("Fictional presentation")
        (checkout / "fulfillment-service/pages/index.html").write_text("openapi/v3/demo.json")
        (checkout / "fulfillment-service/pages/openapi/demo.json").write_text("{}")
        result = subprocess.run(["bash", "-e", "-c", textwrap.dedent(match[1])],
                                cwd=checkout, capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        assembled = checkout / "_site"
        self.assertFalse((assembled / "storage-pr-kanban").exists())
        self.assertEqual({e["slug"] for e in json.loads((assembled / "dashboards.json").read_text())},
                         {"pr-dashboard", "storage-pr-dashboard", "connectivity-pr-dashboard"})
        for relative, expected in legacy.items():
            self.assertEqual((assembled / relative).read_bytes(), expected)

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

    def test_live_cli_uses_the_public_collector_and_refuses_fixture_acknowledgment(self):
        config = Path(self.tmp.name) / "scope.toml"
        config.write_text(f'repos = ["{REPO}"]\nfilter_authors = ["fixture-contributor"]\n')
        args = ["--site-root", str(self.site), "--live", "--scope", str(config),
                "--since", "2026-12-10T14:00:00Z", "--until", "2026-12-17T14:00:00Z"]
        with patch("publish.GitHubClient", return_value=FakeGitHub()), redirect_stdout(io.StringIO()):
            self.assertEqual(main(args), 0)
        data = json.loads((self.site / "storage-pr-kanban/data.json").read_text())
        self.assertEqual(data["mode"], "live")
        self.assertEqual(data["cards"][0]["number"], 701)
        before = self.contents()
        with patch("publish.GitHubClient", side_effect=AssertionError("Must reject before collection")), redirect_stderr(io.StringIO()):
            self.assertEqual(main([*args, "--allow-fixture"]), 1)
        self.assertEqual(self.contents(), before)


if __name__ == "__main__":
    unittest.main()
