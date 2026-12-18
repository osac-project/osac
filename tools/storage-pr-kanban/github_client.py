"""Bounded GitHub reads with an explicit anonymous visibility boundary."""

import json
import re
import subprocess
import time
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qsl, urlencode, urlsplit
from urllib.request import Request, build_opener, HTTPRedirectHandler


class GitHubUnavailable(RuntimeError):
    def __init__(self, status=None):
        super().__init__("GitHub observation unavailable")
        self.status = status


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class GitHubClient:
    """Only GitHub.com API endpoints; never return API errors or raw diagnostics."""

    def __init__(self, timeout=15, max_pages=40, budget_seconds=90):
        self.timeout = timeout
        self.max_pages = max_pages
        self.deadline = time.monotonic() + budget_seconds
        self.opener = build_opener(NoRedirect)

    def _remaining(self):
        remaining = self.deadline - time.monotonic()
        if remaining <= 0:
            raise GitHubUnavailable()
        return min(self.timeout, remaining)

    @staticmethod
    def _endpoint(endpoint):
        parts = urlsplit(endpoint)
        if (parts.scheme or parts.netloc or parts.fragment
                or not parts.path.startswith("repos/")
                or ".." in parts.path.split("/")
                or re.search(r"[\x00-\x20\\]", endpoint)):
            raise ValueError("Expected a repository-scoped GitHub API endpoint")
        return endpoint

    def _gh(self, args, payload=None):
        try:
            result = subprocess.run(
                ["gh", "api", "--hostname", "github.com", *args],
                input=json.dumps(payload) if payload is not None else None,
                capture_output=True, text=True, timeout=self._remaining(),
                check=False,
            )
            if result.returncode:
                raise GitHubUnavailable()
            return json.loads(result.stdout)
        except (OSError, subprocess.TimeoutExpired, ValueError):
            raise GitHubUnavailable() from None

    def get(self, endpoint, *, public=False):
        endpoint = self._endpoint(endpoint)
        if not public:
            return self._gh([endpoint])
        # No Authorization header, cookies, gh fallback, or redirects here.
        request = Request("https://api.github.com/" + endpoint, headers={
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "osac-storage-kanban-public-projection",
        })
        try:
            with self.opener.open(request, timeout=self._remaining()) as response:
                return json.load(response)
        except HTTPError as error:
            error.close()
            raise GitHubUnavailable(error.code) from None
        except (URLError, OSError, ValueError):
            raise GitHubUnavailable() from None

    def paginate(self, endpoint, *, public=False, updated_since=None):
        """Complete list or unavailable; cutoff requires updated-descending PRs."""
        endpoint = self._endpoint(endpoint)
        parts = urlsplit(endpoint)
        params = dict(parse_qsl(parts.query))
        if updated_since and (params.get("sort"), params.get("direction")) != ("updated", "desc"):
            raise ValueError("A cutoff requires descending updated order")
        result = []
        for page in range(1, self.max_pages + 1):
            params.update(per_page=100, page=page)
            items = self.get(parts.path + "?" + urlencode(params), public=public)
            if not isinstance(items, list):
                raise GitHubUnavailable()
            for item in items:
                if not isinstance(item, dict):
                    raise GitHubUnavailable()
                if updated_since:
                    updated = item.get("updated_at")
                    if not isinstance(updated, str):
                        raise GitHubUnavailable()
                    if updated < updated_since:
                        return result
                result.append(item)
            if len(items) < 100:
                return result
        raise GitHubUnavailable()

    def graphql(self, query, variables):
        result = self._gh(["graphql", "--input", "-"], {
            "query": query, "variables": variables,
        })
        if not isinstance(result, dict) or result.get("errors") or not isinstance(result.get("data"), dict):
            raise GitHubUnavailable()
        return result["data"]
