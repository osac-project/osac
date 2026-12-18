"""Scope and failure contracts using a synthetic GitHub transport."""

import base64
from contextlib import redirect_stderr
from copy import deepcopy
from datetime import datetime, timezone
import io
import json
import sys
import tempfile
from pathlib import Path
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

from collect import collect_snapshot, load_scope, main
from github_client import GitHubUnavailable
from projection import validate_snapshot
from test_support import AT, BASE, REPO, graph, pull

NOW = datetime(2026, 12, 17, 14, tzinfo=timezone.utc)
SINCE = datetime(2026, 12, 10, 14, tzinfo=timezone.utc)


class FakeGitHub:
    def __init__(self):
        self.open = [pull()]
        self.closed = []
        self.calls = []
        self.visibility = "public"
        self.fail_graphql = False
        self.fail_closed = False

    def get(self, endpoint, *, public=False):
        self.calls.append((endpoint, public))
        path = urlsplit(endpoint).path
        if path == f"repos/{REPO}":
            return {"full_name": REPO, "visibility": self.visibility, "private": self.visibility != "public"}
        if path.endswith("requested_reviewers"):
            return {"users": [], "teams": []}
        if "/rules/branches/" in path:
            return []
        if path.endswith("protection"):
            raise GitHubUnavailable(401)
        if path.endswith("contents/CODEOWNERS"):
            return {"encoding": "base64", "content": base64.b64encode(b"* @example-storage/maintainers\n").decode()}
        if "/contents/" in path:
            raise GitHubUnavailable(404)
        if "/pulls/" in path:
            return deepcopy(next(p for p in self.open + self.closed if str(p["number"]) == path.rsplit("/", 1)[1]))
        raise AssertionError(endpoint)

    def paginate(self, endpoint, *, public=False, updated_since=None):
        self.calls.append((endpoint, public))
        parts = urlsplit(endpoint)
        query = parse_qs(parts.query)
        if parts.path.endswith("/pulls"):
            if query.get("state") == ["closed"]:
                if self.fail_closed:
                    raise GitHubUnavailable(503)
                return deepcopy(self.closed)
            return deepcopy(self.open)
        if parts.path.endswith("/files"):
            return [{"filename": "driver/main.py", "status": "modified"}]
        if parts.path.endswith("/reviews"):
            return []
        raise AssertionError(endpoint)

    def graphql(self, query, variables):
        self.calls.append(("graphql", variables))
        if self.fail_graphql:
            raise GitHubUnavailable(403)
        return graph(variables["number"])


class CollectionTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.config = Path(self.tmp.name) / "scope.toml"
        self.config.write_text(f'repos = ["{REPO}"]\nfilter_authors = ["fixture-contributor"]\n')
        self.client = FakeGitHub()

    def snapshot(self, **kwargs):
        return collect_snapshot(self.client, load_scope(self.config, **kwargs), SINCE, NOW, clock=lambda: NOW)

    def test_scope_filters_authors_and_fetches_recent_merges_distinctly(self):
        self.client.open.append(pull(702, user={"login": "outside-author"}))
        self.client.closed = [pull(703, state="closed", merged_at=AT), pull(704, state="closed", merged_at="2026-12-01T00:00:00Z"), pull(705, state="closed", merged_at=None)]
        result = self.snapshot()
        self.assertEqual([card["number"] for card in result["cards"]], [701, 703])
        self.assertEqual(result["recent_merges"]["since"], "2026-12-10T14:00:00Z")
        self.assertEqual(result["recent_merges"]["until"], AT)
        states = [parse_qs(urlsplit(endpoint).query).get("state") for endpoint, _ in self.client.calls if urlsplit(endpoint).path.endswith("/pulls")]
        self.assertIn(["open"], states)
        self.assertIn(["closed"], states)
        validate_snapshot(result)

    def test_effective_author_compatibility_does_not_export_attribution_body(self):
        self.client.open = [pull(user={"login": "redhat-chai-bot"}, body="@fixture-contributor requested via an external source\nDO_NOT_EXPORT_BODY")]
        result = self.snapshot()
        self.assertEqual(len(result["cards"]), 1)
        self.assertNotIn("DO_NOT_EXPORT_BODY", str(result))
        self.assertEqual(result["cards"][0]["author"]["value"], "redhat-chai-bot")
        self.assertEqual(result["cards"][0]["author"]["observed_at"], AT)
        self.assertFalse(any('/users/' in endpoint or '/members' in endpoint
                             for endpoint, _ in self.client.calls))

    def test_explicit_pr_allowlist_can_include_a_dependency_across_authors(self):
        self.client.open = [pull(user={"login": "outside-author"})]
        self.assertEqual(self.snapshot()["cards"], [])
        result = self.snapshot(include_prs=[f"{REPO}#701"])
        self.assertEqual(len(result["cards"]), 1)
        self.assertEqual(result["scope"]["included_prs"], [f"https://github.com/{REPO}/pull/701"])

    def test_unobservable_allowlist_identity_is_not_exported(self):
        original_get = self.client.get

        def get(endpoint, **kwargs):
            if endpoint == f"repos/{REPO}/pulls/712":
                raise GitHubUnavailable(404)
            return original_get(endpoint, **kwargs)

        with patch.object(self.client, "get", side_effect=get):
            data = self.snapshot(include_prs=[f"{REPO}#712"])
        self.assertEqual(data["scope"]["included_prs"], [])
        self.assertNotIn("/pull/712", str(data))
        self.assertEqual(data["open_pull_requests"]["status"], "unavailable")

    def test_public_allowlist_fetches_dependency_missing_from_lists(self):
        original_get = self.client.get

        def get(endpoint, **kwargs):
            if endpoint == f"repos/{REPO}/pulls/712":
                self.assertTrue(kwargs.get("public"))
                return pull(712, user={"login": "fixture-other"})
            return original_get(endpoint, **kwargs)

        with patch.object(self.client, "get", side_effect=get):
            data = self.snapshot(include_prs=[f"{REPO}#712"])
        self.assertEqual([c["number"] for c in data["cards"]], [701, 712])
        self.assertEqual(data["scope"]["included_prs"], [f"https://github.com/{REPO}/pull/712"])

    def test_enrichment_failure_preserves_public_cards_with_unknown_fields(self):
        self.client.fail_graphql = True
        result = self.snapshot()
        self.assertEqual(len(result["cards"]), 1)
        self.assertEqual(result["cards"][0]["queue"]["status"], "unavailable")
        self.assertEqual(result["cards"][0]["review_requests"]["value"], [])
        validate_snapshot(result)

    def test_primary_metadata_and_paths_require_independent_public_reads(self):
        self.snapshot()
        rest_calls = [(endpoint, public) for endpoint, public in self.client.calls if endpoint != "graphql"]
        self.assertTrue(rest_calls)
        self.assertTrue(all(public is True for _, public in rest_calls))
        original_get = self.client.get

        def unavailable_pr(endpoint, **kwargs):
            if endpoint == f"repos/{REPO}/pulls/701":
                if kwargs.get("public"):
                    raise GitHubUnavailable(404)
                return pull(title="PR_METADATA_NOT_PUBLIC")
            return original_get(endpoint, **kwargs)

        with patch.object(self.client, "get", side_effect=unavailable_pr):
            data = self.snapshot()
        self.assertEqual(data["cards"], [])
        self.assertEqual(data["open_pull_requests"]["status"], "unavailable")
        self.assertNotIn("PR_METADATA_NOT_PUBLIC", str(data))

    def test_merged_fetch_failure_is_not_a_known_empty_recent_merge_window(self):
        self.client.fail_closed = True
        result = self.snapshot()
        self.assertEqual(result["availability"], "partial")
        self.assertEqual(result["recent_merges"]["status"], "unavailable")
        self.assertEqual(result["open_pull_requests"]["status"], "known")

    def test_private_repository_is_not_exported_or_enriched(self):
        self.client.visibility = "private"
        result = self.snapshot()
        self.assertEqual(result["cards"], [])
        self.assertEqual(result["scope"]["repositories"], [])
        self.assertEqual(result["availability"], "unavailable")
        self.assertEqual(len(self.client.calls), 1)
        self.assertNotIn(REPO, str(result))

    def test_revoked_public_visibility_discards_collected_cards_and_scope(self):
        original_get = self.client.get
        repository_reads = 0

        def get(endpoint, **kwargs):
            nonlocal repository_reads
            if endpoint == f"repos/{REPO}":
                repository_reads += 1
                if repository_reads == 2:
                    self.client.visibility = "private"
            return original_get(endpoint, **kwargs)

        with patch.object(self.client, "get", side_effect=get):
            data = self.snapshot(include_prs=[f"{REPO}#701"])
        self.assertEqual(data["cards"], [])
        self.assertEqual(data["availability"], "unavailable")
        self.assertNotIn(REPO, str(data))

    def test_cli_writes_only_projection_and_sanitizes_failure(self):
        output = Path(self.tmp.name) / "snapshot.json"
        argv = ["collect.py", "--scope", str(self.config), "--since", "2026-12-10T14:00:00Z",
                "--until", AT, "--output", str(output)]
        with patch.object(sys, "argv", argv), patch("collect.GitHubClient", return_value=self.client):
            main()
        validate_snapshot(json.loads(output.read_text()))
        output.unlink()
        self.config.write_text('repos = ["INVALID_SCOPE_NOT_FOR_DIAGNOSTICS"]')
        errors = io.StringIO()
        with patch.object(sys, "argv", argv), redirect_stderr(errors), self.assertRaises(SystemExit) as exit:
            main()
        self.assertEqual(exit.exception.code, 1)
        self.assertFalse(output.exists())
        self.assertNotIn("INVALID_SCOPE_NOT_FOR_DIAGNOSTICS", errors.getvalue())

    def test_schema_rejects_additional_private_metadata_and_unacknowledged_fixtures(self):
        result = self.snapshot()
        result["cards"][0]["private_notes"] = "DO_NOT_EXPORT"
        with self.assertRaises(ValueError):
            validate_snapshot(result)
        del result["cards"][0]["private_notes"]
        result["mode"] = "fixture"
        with self.assertRaises(ValueError):
            validate_snapshot(result)
        validate_snapshot(result, allow_fixture=True)

    def test_invalid_scope_and_window_do_not_silently_widen_collection(self):
        with self.assertRaises(ValueError):
            load_scope(self.config, include_prs=["private/project#1"])
        with self.assertRaises(ValueError):
            collect_snapshot(self.client, load_scope(self.config), NOW, SINCE)
        self.assertEqual(self.client.calls, [])


if __name__ == "__main__":
    unittest.main()
