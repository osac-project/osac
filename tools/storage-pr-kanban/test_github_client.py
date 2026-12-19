"""Transport contracts: bounded completeness and anonymous public probes."""

import io
from http.client import IncompleteRead
import json
import subprocess
import unittest
from unittest.mock import Mock, patch
from urllib.error import HTTPError, URLError

from github_client import GitHubClient, GitHubUnavailable


class GitHubClientTest(unittest.TestCase):
    def test_anonymous_quota_reserves_the_final_public_read(self):
        client = GitHubClient()
        first = io.BytesIO(b'{"private": false}')
        first.headers = {"X-RateLimit-Remaining": "1"}
        final = io.BytesIO(b'{"private": false}')
        final.headers = {"X-RateLimit-Remaining": "0"}
        client.opener = Mock()
        client.opener.open.side_effect = [first, final]
        client.get("repos/example-storage/controller", public=True)
        with self.assertRaises(GitHubUnavailable):
            client.get("repos/example-storage/controller/pulls/701/reviews", public=True)
        self.assertEqual(client.opener.open.call_count, 1)
        self.assertEqual(client.get("repos/example-storage/controller", public=True,
                                    final_check=True), {"private": False})
        self.assertEqual(client.opener.open.call_count, 2)

    def test_time_reserve_is_available_only_to_the_final_public_read(self):
        with patch("github_client.time.monotonic", return_value=100):
            client = GitHubClient(timeout=5, budget_seconds=20)
        client.opener = Mock()
        client.opener.open.return_value = io.BytesIO(b'{"private": false}')
        with patch("github_client.time.monotonic", return_value=116), patch("github_client.subprocess.run") as run:
            with self.assertRaises(GitHubUnavailable):
                client.get("repos/example-storage/controller/pulls/701/reviews", public=True)
            with self.assertRaises(GitHubUnavailable):
                client.graphql("query { repository { name } }", {})
            run.assert_not_called()
            client.opener.open.assert_not_called()
            client.get("repos/example-storage/controller", public=True, final_check=True)
        self.assertEqual(client.opener.open.call_args.kwargs["timeout"], 4)

    def test_visibility_reserve_cannot_be_used_for_other_reads(self):
        client = GitHubClient()
        client.opener = Mock()
        with patch("github_client.subprocess.run") as run:
            for endpoint, public in (("repos/example-storage/controller", False),
                                     ("repos/example-storage/controller/pulls", True)):
                with self.subTest(endpoint=endpoint, public=public), self.assertRaises(ValueError):
                    client.get(endpoint, public=public, final_check=True)
            run.assert_not_called()
            client.opener.open.assert_not_called()

    def test_exhausted_shared_quota_does_not_turn_the_final_check_into_success(self):
        client = GitHubClient()
        error = HTTPError("https://api.github.com/repos/example-storage/controller", 403,
                          "Synthetic quota exhausted", {"X-RateLimit-Remaining": "0"}, None)
        client.opener = Mock()
        client.opener.open.side_effect = error
        with self.assertRaises(GitHubUnavailable):
            client.get("repos/example-storage/controller", public=True)
        self.assertTrue(error.fp.closed)
        with self.assertRaises(GitHubUnavailable):
            client.get("repos/example-storage/controller", public=True, final_check=True)
        self.assertEqual(client.opener.open.call_count, 1)

    def test_truncated_public_response_is_unavailable_and_closed(self):
        response = io.BytesIO()
        response.read = Mock(side_effect=IncompleteRead(b'{"sample":', 20))
        client = GitHubClient()
        client.opener = Mock()
        client.opener.open.return_value = response
        with patch("github_client.subprocess.run") as run, self.assertRaises(GitHubUnavailable) as raised:
            client.get("repos/example-storage/controller/pulls/701/reviews", public=True)
        self.assertEqual(str(raised.exception), "GitHub observation unavailable")
        self.assertIsNone(raised.exception.status)
        self.assertTrue(response.closed)
        run.assert_not_called()

    def test_exhausted_total_budget_does_not_issue_more_requests(self):
        with patch("github_client.time.monotonic", return_value=100):
            client = GitHubClient(budget_seconds=1)
        with patch("github_client.time.monotonic", return_value=102), patch("github_client.subprocess.run") as run:
            with self.assertRaises(GitHubUnavailable):
                client.get("repos/example-storage/controller/pulls")
        run.assert_not_called()

    def test_public_probe_never_uses_credentials_or_gh(self):
        client = GitHubClient()
        client.opener = Mock()
        client.opener.open.return_value = io.BytesIO(b'{"private": false}')
        with patch("github_client.subprocess.run") as run:
            self.assertEqual(client.get("repos/example-storage/controller", public=True), {"private": False})
        run.assert_not_called()
        request = client.opener.open.call_args.args[0]
        self.assertNotIn("Authorization", request.headers)
        self.assertNotIn("Cookie", request.headers)

    def test_endpoint_cannot_redirect_reads_outside_github(self):
        client = GitHubClient()
        for endpoint in ["https://example.net/repos/a/b", "//example.net/x", "repos/a/../secrets", "repos/a/b\n"]:
            with self.subTest(endpoint=endpoint), self.assertRaises(ValueError):
                client.get(endpoint)

    def test_graphql_errors_never_echo_raw_output(self):
        for result in [subprocess.CompletedProcess([], 1, "DO_NOT_EXPORT", "DO_NOT_EXPORT"),
                       subprocess.CompletedProcess([], 0, json.dumps({"errors": [{"message": "DO_NOT_EXPORT"}]}), "")]:
            with patch("github_client.subprocess.run", return_value=result):
                with self.assertRaises(GitHubUnavailable) as raised:
                    GitHubClient().graphql("query { viewer { login } }", {})
                self.assertNotIn("DO_NOT_EXPORT", str(raised.exception))

    def test_pagination_is_all_or_unavailable_at_the_safety_limit(self):
        client = GitHubClient(max_pages=1)
        with patch.object(client, "get", return_value=[{}] * 100):
            with self.assertRaises(GitHubUnavailable):
                client.paginate("repos/example-storage/controller/pulls?state=open")

    def test_recent_merge_cutoff_stops_only_in_updated_descending_order(self):
        client = GitHubClient()
        with patch.object(client, "get", return_value=[{"updated_at": "2026-12-17T14:00:00Z"}, {"updated_at": "2026-12-01T00:00:00Z"}]) as get:
            result = client.paginate("repos/example-storage/controller/pulls?state=closed&sort=updated&direction=desc", updated_since="2026-12-10T00:00:00Z")
            self.assertEqual(len(result), 1)
            self.assertEqual(get.call_count, 1)
        with self.assertRaises(ValueError):
            client.paginate("repos/example-storage/controller/pulls", updated_since="2026-12-10T00:00:00Z")

    def test_public_denials_and_malformed_responses_have_sanitized_errors(self):
        client = GitHubClient()
        client.opener = Mock()
        for failure in (HTTPError("https://api.github.com/repos/example-storage/controller", 403,
                                  "PRIVATE_ERROR_MARKER", {}, None),
                        URLError("PRIVATE_ERROR_MARKER")):
            with self.subTest(failure=type(failure).__name__), patch("github_client.subprocess.run") as run:
                client.opener.open.side_effect = failure
                with self.assertRaises(GitHubUnavailable) as raised:
                    client.get("repos/example-storage/controller", public=True)
                self.assertNotIn("PRIVATE_ERROR_MARKER", str(raised.exception))
                run.assert_not_called()
                if isinstance(failure, HTTPError):
                    self.assertTrue(failure.fp.closed, "Discard the response without deferred cleanup diagnostics")
        client.opener.open.side_effect = None
        client.opener.open.return_value = io.BytesIO(b"PRIVATE_INVALID_JSON_MARKER")
        with self.assertRaises(GitHubUnavailable) as raised:
            client.get("repos/example-storage/controller", public=True)
        self.assertNotIn("PRIVATE_INVALID_JSON_MARKER", str(raised.exception))

    def test_paginated_public_lists_preserve_completeness_or_report_unavailable(self):
        endpoint = "repos/example-storage/controller/pulls?state=closed&sort=updated&direction=desc"
        client = GitHubClient()
        first = [{"number": n, "updated_at": "2026-12-17T14:00:00Z"} for n in range(100)]
        with patch.object(client, "get", side_effect=[first, [{"number": 100, "updated_at": "2026-12-17T14:00:00Z"}]]) as get:
            self.assertEqual(len(client.paginate(endpoint, public=True)), 101)
            self.assertTrue(all(call.kwargs["public"] for call in get.call_args_list))
            self.assertIn("page=2", get.call_args_list[1].args[0])
        for response in ({"message": "PRIVATE_ERROR_MARKER"}, [None], [{"number": 1}]):
            with patch.object(client, "get", return_value=response), self.assertRaises(GitHubUnavailable):
                client.paginate(endpoint, public=True, updated_since="2026-12-10T00:00:00Z")

    def test_graphql_success_and_transport_failure_do_not_export_raw_errors(self):
        with patch("github_client.subprocess.run", return_value=subprocess.CompletedProcess(
                [], 0, json.dumps({"data": {"repository": None}}), "")):
            self.assertEqual(GitHubClient().graphql("query { repository { name } }", {}), {"repository": None})
        with patch("github_client.subprocess.run", side_effect=subprocess.TimeoutExpired("gh", 15, output="PRIVATE_ERROR_MARKER")):
            with self.assertRaises(GitHubUnavailable) as raised:
                GitHubClient().graphql("query { repository { name } }", {})
        self.assertNotIn("PRIVATE_ERROR_MARKER", str(raised.exception))


if __name__ == "__main__":
    unittest.main()
