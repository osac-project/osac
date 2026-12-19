"""Standalone rendering contracts for the public pilot and fictional data."""

import base64
from contextlib import redirect_stderr
from copy import deepcopy
import hashlib
from html.parser import HTMLParser
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

from render import FILTER_SCRIPT, main, render_snapshot
from projection import validate_snapshot

FIXTURE = Path(__file__).parent / "fixtures/demo.json"


class Document(HTMLParser):
    def __init__(self, content):
        super().__init__()
        self.elements = []
        self.feed(content)

    def handle_starttag(self, tag, attrs):
        self.elements.append((tag, dict(attrs)))


class RenderTest(unittest.TestCase):
    def setUp(self):
        self.snapshot = json.loads(FIXTURE.read_text())

    def render(self):
        return render_snapshot(self.snapshot, allow_fixture=True)

    def test_fixture_has_all_six_lanes_and_explicit_acknowledgment(self):
        validate_snapshot(self.snapshot, allow_fixture=True)
        with self.assertRaises(ValueError):
            render_snapshot(self.snapshot)
        page = self.render()
        lanes = [attrs["data-lane"] for tag, attrs in Document(page).elements if "data-lane" in attrs]
        self.assertEqual(lanes, ["draft", "review", "hold", "waiting", "queued", "merged"])
        self.assertEqual(set(c["lane"] for c in self.snapshot["cards"]), set(lanes))
        self.assertIn("Fictional fixture", page)
        self.assertIn("No live observations", page)

    def test_queue_positions_are_scoped_and_unknown_is_explicit(self):
        page = self.render()
        self.assertIn("Position 2", page)
        self.assertIn("Position 5", page)
        self.assertIn("Position unavailable", page)
        self.assertIn("example-storage/controller", page)
        self.assertIn("release/v1", page)
        self.assertIn("2026-12-17T14:00:00Z", page)
        self.assertIn("Card order is not queue rank", page)

    def test_pending_requests_and_requirements_are_separate(self):
        page = self.render()
        self.assertIn("fixture-reviewer", page)
        self.assertIn("example-storage/wg-storage", page)
        self.assertIn("Code-owner request", page)
        self.assertIn("Required group not verified", page)
        self.assertIn("Native GitHub approval", page)
        self.assertIn("Head CI", page)
        self.assertIn("Candidate owners", page)

    def test_unknown_requests_differ_from_known_empty(self):
        card = self.snapshot["cards"][0]
        card["review_requests"].update(status="unavailable", value=None)
        page = self.render()
        self.assertIn("Review requests unavailable", page)
        self.assertIn("No pending review requests observed", page)

    def test_negative_queue_observation_has_its_own_timestamp(self):
        self.snapshot["cards"][0]["queue"]["observed_at"] = "2026-12-17T13:55:00Z"
        self.assertTrue("2026-12-17T13:55:00Z" in self.render(), "Queue non-membership needs its observation time")

    def test_untrusted_public_title_is_escaped_and_links_are_validated(self):
        self.snapshot["cards"][0]["title"] = '<script>alert("title")</script><img src=x onerror=alert(1)>'
        page = self.render()
        self.assertIn("&lt;script&gt;", page)
        self.assertEqual(page.count("<script>"), 1)
        self.assertNotIn('alert("title")', page.split("<script>")[1])
        self.assertFalse(any(tag in ("img", "iframe") for tag, _ in Document(page).elements))
        self.snapshot["cards"][0]["url"] = "javascript:alert(1)"
        with self.assertRaises(ValueError):
            self.render()

    def test_fixture_does_not_link_to_fictional_pull_requests_or_fetch_assets(self):
        elements = Document(self.render()).elements
        for tag, attrs in elements:
            if tag == "a":
                self.assertNotIn("https://github.com/example-storage/", attrs.get("href", ""))
            self.assertNotIn("src", attrs)
        self.assertFalse(any(tag in ("iframe", "link") for tag, _ in elements))

    def test_script_is_self_contained_and_allowed_by_its_exact_csp_hash(self):
        page = self.render()
        script = page.split("<script>")[1].split("</script>")[0]
        self.assertEqual(script, FILTER_SCRIPT.read_text())
        digest = base64.b64encode(hashlib.sha256(script.encode()).digest()).decode()
        csp = next(attrs["content"] for tag, attrs in Document(page).elements
                   if tag == "meta" and attrs.get("http-equiv") == "Content-Security-Policy")
        self.assertIn(f"script-src 'sha256-{digest}';", csp)
        self.assertIn("default-src 'none';", csp)
        self.assertNotIn("script-src 'unsafe-inline'", csp)

    def test_render_defaults_to_all_cards_and_does_not_change_the_projection(self):
        before = deepcopy(self.snapshot)
        page = self.render()
        self.assertEqual(self.snapshot, before)
        self.assertNotIn("hidden", " ".join(str(a) for tag, a in Document(page).elements if a.get("data-lane")))
        self.assertIn("Recent merges", page)
        self.assertIn("2026-12-10T14:00:00Z", page)
        cards = [attrs for tag, attrs in Document(page).elements if tag == "article"]
        self.assertEqual(len(cards), 11)
        self.assertTrue(all("hidden" not in card for card in cards))

    def test_filter_metadata_uses_only_actual_author_and_direct_requests(self):
        elements = Document(self.render()).elements
        cards = {attrs["data-pr"]: attrs for tag, attrs in elements if tag == "article"}
        self.assertEqual(cards["example-storage/controller#702"]["data-author"], "Fixture-Reviewer")
        self.assertEqual(cards["example-storage/controller#703"]["data-direct-reviewers"], "")
        self.assertEqual(cards["example-storage/controller#704"]["data-direct-reviewers"], "fixture-reviewer")
        self.assertEqual(cards["example-storage/controller#704"]["data-review-status"], "partial")
        self.assertEqual(cards["example-storage/controller#710"]["data-review-status"], "unavailable")
        self.assertEqual(cards["example-storage/controller#705"]["data-review-status"], "known")

    def test_older_snapshot_without_author_renders_as_unavailable(self):
        del self.snapshot["cards"][0]["author"]
        attrs = next(attrs for tag, attrs in Document(self.render()).elements if tag == "article")
        self.assertEqual(attrs["data-author-status"], "unavailable")
        self.assertEqual(attrs["data-author"], "")

    def test_author_and_partial_requests_must_preserve_observation_contracts(self):
        invalid = [
            ("author", {"status": "known", "value": "org/team"}),
            ("author", {"status": "known", "value": ""}),
            ("author", {"status": "unavailable", "value": "fixture-author"}),
            ("author", {"source": "https://github.com/example-storage/controller/pull/999"}),
            ("author", {"private_profile": "DO_NOT_EXPORT"}),
            ("review_requests", {"status": "partial", "value": None}),
            ("review_requests", {"status": "partial", "value": [], "observed_at": None}),
            ("review_requests", {"value": [{"kind": "user", "identifier": "org/team", "as_code_owner": False}]}),
        ]
        for field, changes in invalid:
            with self.subTest(field=field, changes=changes):
                snapshot = deepcopy(self.snapshot)
                snapshot["cards"][0][field].update(changes)
                with self.assertRaises(ValueError):
                    render_snapshot(snapshot, allow_fixture=True)
        self.snapshot["cards"][0]["review_requests"].update(status="partial", value=[])
        self.assertIn("Review requests incomplete", self.render())

    def test_unassembled_template_is_honest_and_usable(self):
        page = (Path(__file__).resolve().parents[2] / "docs/storage-pr-kanban/index.html").read_text()
        self.assertIn("No snapshot has been assembled", page)
        self.assertEqual(len([1 for _, attrs in Document(page).elements if "data-lane" in attrs]), 6)

    def test_render_cli_requires_fixture_acknowledgment_before_writing(self):
        with tempfile.TemporaryDirectory() as temporary:
            target = Path(temporary) / "index.html"
            argv = ["render.py", "--data", str(FIXTURE), "--output", str(target)]
            with patch.object(sys, "argv", argv), redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as exit:
                main()
            self.assertEqual(exit.exception.code, 1)
            self.assertFalse(target.exists())
            with patch.object(sys, "argv", [*argv, "--allow-fixture"]):
                main()
            self.assertIn("Fictional fixture", target.read_text())
            self.assertEqual(len([1 for tag, _ in Document(target.read_text()).elements if tag == "article"]), 11)


if __name__ == "__main__":
    unittest.main()
