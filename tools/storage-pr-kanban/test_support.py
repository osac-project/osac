"""Synthetic GitHub observations; no service calls or real identities."""

from copy import deepcopy

REPO = "example-storage/controller"
AT = "2026-12-17T14:00:00Z"
HEAD = "a" * 40
BASE = "b" * 40


def pull(number=701, **changes):
    value = {
        "number": number, "title": "Improve storage reconciliation",
        "state": "open", "draft": False, "merged_at": None,
        "updated_at": AT, "user": {"login": "fixture-contributor"},
        "body": "", "labels": [], "changed_files": 1,
        "head": {"sha": HEAD},
        "base": {"ref": "main", "sha": BASE,
                 "repo": {"full_name": REPO, "private": False}},
    }
    value.update(changes)
    return value


def connection(nodes=(), more=False):
    return {"nodes": list(nodes), "pageInfo": {"hasNextPage": more}}


def graph(number=701, **changes):
    pr = {
        "number": number, "baseRefName": "main", "headRefOid": HEAD,
        "reviewDecision": "REVIEW_REQUIRED", "isInMergeQueue": False,
        "mergeQueueEntry": None,
        "reviewRequests": connection(),
        "reviews": connection(),
        "commits": {"nodes": [{"commit": {"oid": HEAD,
                      "statusCheckRollup": {"state": "SUCCESS"}}}]},
    }
    pr.update(changes)
    return {"repository": {"nameWithOwner": REPO, "visibility": "PUBLIC",
                           "pullRequest": pr}}


def queued(number=701, position=2, base="main"):
    return graph(number, baseRefName=base, reviewDecision="APPROVED",
                 isInMergeQueue=True, mergeQueueEntry={
                     "position": position, "state": "AWAITING_CHECKS",
                     "pullRequest": {"number": number, "baseRefName": base,
                                     "repository": {"nameWithOwner": REPO}},
                     "mergeQueue": {"repository": {"nameWithOwner": REPO}},
                 })


def evidence(number=701, **changes):
    result = {
        "public_repository": {"full_name": REPO, "private": False,
                              "visibility": "public"},
        "graphql": graph(number), "graphql_at": AT,
        "requests": {"users": [], "teams": []}, "requests_at": AT,
        "public_reviews": [], "reviews_at": AT,
        "rules": [], "rules_at": AT, "classic": None, "classic_at": None,
        "codeowners": {"text": "* @example-storage/maintainers\n",
                       "path": "CODEOWNERS", "sha": BASE},
        "files": [{"filename": "driver/main.py", "status": "modified"}],
        "owners_at": AT,
    }
    result.update(changes)
    result.setdefault("files_revision", {"number": number, "head_sha": HEAD,
                      "base_sha": BASE, "base": "main",
                      "changed_files": len(result["files"]) if isinstance(result["files"], list) else 0})
    return deepcopy(result)


def team(slug, privacy="VISIBLE"):
    return {"__typename": "Team", "slug": slug, "privacy": privacy,
            "organization": {"login": "example-storage"}}
