"""Independent Storage scope collection; no legacy dashboard output writes."""

import argparse
import base64
from datetime import datetime, timezone
import importlib.util
import json
from pathlib import Path
import re
import tomllib
from urllib.parse import quote

from github_client import GitHubClient, GitHubUnavailable
from projection import ROOT, LOGIN, REPOSITORY, file_revision, project_pull_request, public_repository, validate_snapshot

DEFAULT_SCOPE = ROOT / "tools/pr-notify/config.storage.example.toml"
SPEC = importlib.util.spec_from_file_location("kanban_attribution", ROOT / "tools/pr-notify/attribution.py")
ATTRIBUTION = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ATTRIBUTION)

QUERY = """
query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    nameWithOwner visibility
    pullRequest(number: $number) {
      number baseRefName headRefOid reviewDecision isInMergeQueue
      mergeQueueEntry {
        position state
        pullRequest { number baseRefName repository { nameWithOwner } }
        mergeQueue { repository { nameWithOwner } }
      }
      reviewRequests(first: 100) {
        pageInfo { hasNextPage }
        nodes {
          asCodeOwner
          requestedReviewer {
            __typename
            ... on User { login }
            ... on Team { slug privacy organization { login } }
          }
        }
      }
      commits(last: 1) { nodes { commit { oid statusCheckRollup { state } } } }
    }
  }
}
"""


def utc(value):
    if value.tzinfo is None:
        raise ValueError("An explicit timezone is required")
    return value.astimezone(timezone.utc).isoformat(timespec="seconds").replace("+00:00", "Z")


def parse_time(value):
    parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    utc(parsed)
    return parsed


def load_scope(path=DEFAULT_SCOPE, *, include_prs=()):
    with open(path, "rb") as stream:
        config = tomllib.load(stream)
    repos, authors = config.get("repos"), config.get("filter_authors")
    if (not isinstance(repos, list) or not repos or len(repos) != len(set(repos))
            or any(not isinstance(r, str) or not re.fullmatch(REPOSITORY, r) for r in repos)
            or not isinstance(authors, list) or not authors
            or any(not isinstance(a, str) or not re.fullmatch(LOGIN, a) for a in authors)):
        raise ValueError("An explicit repository and author scope is required")
    included = set()
    for value in include_prs:
        match = re.fullmatch(rf"({REPOSITORY})#([1-9][0-9]*)", value)
        if not match or match[1] not in repos:
            raise ValueError("PR allowlist entries must belong to the explicit repository scope")
        included.add((match[1], int(match[2])))
    return {"repos": repos, "authors": {a.lower() for a in authors}, "included": included}


def attempt(call, clock):
    try:
        return call(), utc(clock())
    except GitHubUnavailable:
        return None, None


def collect_files(client, endpoint, pr):
    # The files endpoint has no immutable revision parameter. Check both sides.
    revision = file_revision(pr)
    if revision is None or file_revision(client.get(endpoint, public=True)) != revision:
        raise GitHubUnavailable()
    files = client.paginate(endpoint + "/files", public=True)
    if file_revision(client.get(endpoint, public=True)) != revision:
        raise GitHubUnavailable()
    return files, revision


def collect_snapshot(client, scope, since, until, *, clock=lambda: datetime.now(timezone.utc)):
    since, until = utc(since), utc(until)
    if since > until:
        raise ValueError("Merge window start must precede its end")
    public_repos, cards, included = [], [], []
    open_ok, merged_ok = True, True
    cache = {}

    def cached(key, callback):
        if key not in cache:
            cache[key] = attempt(callback, clock)
        return cache[key]

    for repo in scope["repos"]:
        prefix = f"repos/{repo}"
        public, _ = attempt(lambda: client.get(prefix, public=True), clock)
        if not public_repository(repo, public):
            open_ok = merged_ok = False
            continue
        public_repos.append(repo)
        opened, _ = attempt(lambda: client.paginate(prefix + "/pulls?state=open", public=True), clock)
        closed, _ = attempt(lambda: client.paginate(
            prefix + "/pulls?state=closed&sort=updated&direction=desc", public=True, updated_since=since), clock)
        open_ok &= isinstance(opened, list)
        merged_ok &= isinstance(closed, list)
        candidates = {p["number"]: p for p in (opened or []) + (closed or [])}
        for included_repo, number in sorted(scope["included"]):
            if included_repo == repo:
                if number not in candidates:
                    candidate, _ = attempt(lambda: client.get(f"{prefix}/pulls/{number}", public=True), clock)
                    if candidate:
                        candidates[number] = candidate
                    else:
                        open_ok = merged_ok = False
        primary = []
        for number, candidate in sorted(candidates.items()):
            if candidate.get("state") != "open" and not (candidate.get("merged_at") and since <= candidate["merged_at"] <= until):
                continue
            author = ATTRIBUTION.resolve_effective_author((candidate.get("user") or {}).get("login", ""), candidate.get("body") or "")
            if author.lower() not in scope["authors"] and (repo, number) not in scope["included"]:
                continue
            pr, pr_at = attempt(lambda: client.get(f"{prefix}/pulls/{number}", public=True), clock)
            if pr is None:
                open_ok = merged_ok = False
                continue
            if pr.get("state") != "open" and not (pr.get("merged_at") and since <= pr["merged_at"] <= until):
                continue
            primary.append((number, pr, pr_at))
        for number, pr, pr_at in primary:
            base = (pr.get("base") or {}).get("ref")
            base_sha = (pr.get("base") or {}).get("sha")
            proof = {"public_repository": public, "pr_at": pr_at}
            owner, name = repo.split("/")
            proof["graphql"], proof["graphql_at"] = attempt(lambda: client.graphql(QUERY, {"owner": owner, "name": name, "number": number}), clock)
            proof["requests"], proof["requests_at"] = attempt(lambda: client.get(f"{prefix}/pulls/{number}/requested_reviewers", public=True), clock)
            proof["public_reviews"], proof["reviews_at"] = attempt(lambda: client.paginate(f"{prefix}/pulls/{number}/reviews", public=True), clock)
            files, proof["owners_at"] = attempt(lambda: collect_files(client, f"{prefix}/pulls/{number}", pr), clock)
            proof["files"], proof["files_revision"] = files if files is not None else (None, None)
            for kind, path in (("rules", f"rules/branches/{quote(base, safe='')}"), ("classic", f"branches/{quote(base, safe='')}/protection")):
                proof[kind], proof[kind + "_at"] = cached((repo, base, kind), lambda path=path: client.get(f"{prefix}/{path}", public=True))

            def codeowners():
                for path in (".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"):
                    try:
                        content = client.get(f"{prefix}/contents/{path}?ref={quote(base_sha, safe='')}", public=True)
                    except GitHubUnavailable as error:
                        if error.status == 404:
                            continue
                        raise
                    if isinstance(content, list) or (isinstance(content, dict) and content.get("type") == "dir"):
                        continue
                    if (not isinstance(content, dict) or content.get("type", "file") != "file"
                            or content.get("encoding") != "base64" or not isinstance(content.get("content"), str)):
                        raise GitHubUnavailable()
                    try:
                        text = base64.b64decode("".join(content["content"].split()), validate=True).decode("utf-8")
                    except (ValueError, UnicodeError):
                        raise GitHubUnavailable() from None
                    return {"text": text, "sha": base_sha, "path": path}
                # Absence is uncertain when visibility or permissions can mask 404s.
                raise GitHubUnavailable(404)

            proof["codeowners"], _ = cached((repo, base_sha, "owners"), codeowners)
            card = project_pull_request(repo, pr, proof)
            if card:
                cards.append(card)
                if (repo, number) in scope["included"]:
                    included.append(card["url"])
            else:
                open_ok = merged_ok = False
        # Recheck before export in case the repository became private during reads.
        public_after, _ = attempt(lambda: client.get(prefix, public=True, final_check=True), clock)
        if not public_repository(repo, public_after):
            public_repos.remove(repo)
            cards = [c for c in cards if c["repository"] != repo]
            included = [url for url in included if not url.startswith(f"https://github.com/{repo}/")]
            open_ok = merged_ok = False
    statuses = [open_ok, merged_ok]
    snapshot = {
        "schema_version": 1, "mode": "live", "generated_at": utc(clock()),
        "availability": "known" if all(statuses) else "partial" if public_repos else "unavailable",
        "scope": {"repositories": public_repos, "included_prs": included,
                  "author_filter": "Configured effective authors; explicit PR allowlist additions"},
        "open_pull_requests": {"status": "known" if open_ok else "unavailable",
                               "count": sum(c["lane"] != "merged" for c in cards) if open_ok else None},
        "recent_merges": {"status": "known" if merged_ok else "unavailable",
                          "count": sum(c["lane"] == "merged" for c in cards) if merged_ok else None,
                          "since": since, "until": until},
        "cards": sorted(cards, key=lambda c: (c["repository"], c["number"])),
    }
    validate_snapshot(snapshot)
    return snapshot


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--scope", type=Path, default=DEFAULT_SCOPE)
    parser.add_argument("--include-pr", action="append", default=[])
    parser.add_argument("--since", required=True, type=parse_time)
    parser.add_argument("--until", required=True, type=parse_time)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    try:
        result = collect_snapshot(GitHubClient(), load_scope(args.scope, include_prs=args.include_pr), args.since, args.until)
        args.output.write_text(json.dumps(result, indent=2) + "\n")
    except (ValueError, OSError, KeyError, TypeError):
        parser.exit(1, "Storage kanban collection unavailable; no raw API diagnostics exported.\n")


if __name__ == "__main__":
    main()
