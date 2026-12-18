"""Static rendering contracts for the public pilot and fictional smoke data."""

from copy import deepcopy
from html.parser import HTMLParser
import json
from pathlib import Path
import unittest

from render import render_snapshot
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
        self.assertNotIn("<script>", page)
        self.assertFalse(any(tag in ("script", "img", "iframe") for tag, _ in Document(page).elements))
        self.snapshot["cards"][0]["url"] = "javascript:alert(1)"
        with self.assertRaises(ValueError):
            self.render()

    def test_fixture_does_not_link_to_fictional_pull_requests_or_fetch_assets(self):
        elements = Document(self.render()).elements
        for tag, attrs in elements:
            if tag == "a":
                self.assertNotIn("https://github.com/example-storage/", attrs.get("href", ""))
            self.assertNotIn("src", attrs)
        self.assertFalse(any(tag in ("script", "iframe", "link") for tag, _ in elements))

    def test_render_is_static_and_does_not_change_the_projection(self):
        before = deepcopy(self.snapshot)
        page = self.render()
        self.assertEqual(self.snapshot, before)
        self.assertNotIn("hidden", " ".join(str(a) for tag, a in Document(page).elements if a.get("data-lane")))
        self.assertIn("Recent merges", page)
        self.assertIn("2026-12-10T14:00:00Z", page)

    def test_unassembled_template_is_honest_and_usable(self):
        page = (Path(__file__).resolve().parents[2] / "docs/storage-pr-kanban/index.html").read_text()
        self.assertIn("No snapshot has been assembled", page)
        self.assertEqual(len([1 for _, attrs in Document(page).elements if "data-lane" in attrs]), 6)


if __name__ == "__main__":
    unittest.main()
