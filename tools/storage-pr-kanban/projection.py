"""Public projection: positive evidence, explicit unknowns, no raw payloads."""

import json
from pathlib import Path
import re
from urllib.parse import quote

from jsonschema import Draft202012Validator, FormatChecker
from pathspec.patterns.gitwildmatch import GitWildMatchPattern

ROOT = Path(__file__).resolve().parents[2]
SCHEMA_PATH = ROOT / "docs/storage-pr-kanban/schema.json"
LOGIN = r"[A-Za-z0-9][A-Za-z0-9-]{0,99}"
USER_LOGIN = rf"{LOGIN}(?:\[bot\])?"
REPOSITORY = rf"{LOGIN}/[A-Za-z0-9_.-]+"
QUEUE_STATES = {"AWAITING_CHECKS", "LOCKED", "MERGEABLE", "QUEUED", "UNMERGEABLE"}
DECISIONS = {"APPROVED", "CHANGES_REQUESTED", "REVIEW_REQUIRED"}
CI_STATES = {"SUCCESS", "PENDING", "EXPECTED", "FAILURE", "ERROR"}
GQL_DOC = "https://docs.github.com/en/graphql/reference/objects#"


def observation(value, source, at):
    return {"status": "known" if value is not None and at else "unavailable",
            "value": value if at else None, "source": source,
            "observed_at": at}


def public_repository(repo, value):
    return (isinstance(value, dict) and value.get("full_name") == repo
            and value.get("private") is False
            and value.get("visibility", "public") == "public")


def mapping(value):
    return value if isinstance(value, dict) else {}


def complete(connection):
    return (isinstance(connection, dict)
            and isinstance(connection.get("nodes"), list)
            and mapping(connection.get("pageInfo")).get("hasNextPage") is False)


def graph_pr(repo, pr, graph):
    repository = mapping(mapping(graph).get("repository"))
    value = mapping(repository.get("pullRequest"))
    if (repository.get("nameWithOwner") == repo
            and repository.get("visibility") == "PUBLIC"
            and value.get("number") == pr["number"]
            and value.get("baseRefName") == pr["base"]["ref"]
            and value.get("headRefOid") == pr["head"]["sha"]):
        return value
    return {}


def queue_observation(repo, pr, graph, at):
    value = None
    if type(graph.get("isInMergeQueue")) is bool:
        value = {"member": graph["isInMergeQueue"], "position": None,
                 "state": None, "repository": repo, "base": pr["base"]["ref"]}
        entry = mapping(graph.get("mergeQueueEntry"))
        target = mapping(entry.get("pullRequest"))
        queue_repo = mapping(mapping(entry.get("mergeQueue")).get("repository"))
        matches = (target.get("number") == pr["number"]
                   and target.get("baseRefName") == pr["base"]["ref"]
                   and mapping(target.get("repository")).get("nameWithOwner") == repo
                   and queue_repo.get("nameWithOwner") == repo)
        if value["member"] and matches:
            position = entry.get("position")
            state = entry.get("state")
            if type(position) is int and position > 0 and isinstance(state, str) and state in QUEUE_STATES:
                value.update(position=position, state=state)
    return observation(value, GQL_DOC + "MergeQueueEntry", at)


def review_requests(repo, evidence, graph):
    source = f"https://api.github.com/repos/{repo}/pulls/{evidence['number']}/requested_reviewers"
    public = evidence.get("requests")
    value = None
    partial = False
    if isinstance(public, dict) and any(isinstance(public.get(k), list) for k in ("users", "teams")):
        value = []
        seen = set()
        withheld_teams = set()
        teams = public.get("teams")
        for item in teams if isinstance(teams, list) else []:
            if isinstance(item, dict) and item.get("privacy") == "secret" and isinstance(item.get("slug"), str):
                withheld_teams.add((repo.split("/")[0] + "/" + item["slug"]).lower())
        origins = {}
        requests = graph.get("reviewRequests")
        if isinstance(requests, dict) and isinstance(requests.get("nodes"), list):
            for node in requests["nodes"]:
                if not isinstance(node, dict):
                    continue
                reviewer = node.get("requestedReviewer") or {}
                if not isinstance(reviewer, dict):
                    continue
                if reviewer.get("__typename") == "User":
                    identifier = reviewer.get("login")
                elif reviewer.get("__typename") == "Team":
                    organization = mapping(reviewer.get("organization")).get("login")
                    slug = reviewer.get("slug")
                    if not isinstance(organization, str) or not isinstance(slug, str):
                        continue
                    identifier = f"{organization}/{slug}"
                else:
                    continue
                if isinstance(identifier, str):
                    if complete(requests):
                        origins[identifier.lower()] = node.get("asCodeOwner")
                    # Negative privacy evidence still applies to a partial page.
                    if reviewer.get("__typename") == "Team" and reviewer.get("privacy") == "SECRET":
                        withheld_teams.add(identifier.lower())
        for kind, items in (("user", public.get("users")), ("team", public.get("teams"))):
            if not isinstance(items, list):
                partial = True
                continue
            for item in items:
                name = item.get("login" if kind == "user" else "slug", "") if isinstance(item, dict) else None
                if not isinstance(name, str) or not re.fullmatch(USER_LOGIN if kind == "user" else LOGIN, name):
                    partial = True
                    continue
                identifier = name if kind == "user" else repo.split("/")[0] + "/" + name
                origin = origins.get(identifier.lower())
                if kind == "team" and identifier.lower() in withheld_teams:
                    partial = True
                    continue
                key = (kind, identifier.lower())
                if key in seen:
                    continue
                seen.add(key)
                value.append({"kind": kind, "identifier": identifier,
                              "as_code_owner": origin if type(origin) is bool else None})
    result = observation(value, source, evidence.get("requests_at"))
    if partial and result["status"] == "known":
        result["status"] = "partial"
    return result


def represented_teams(evidence):
    # REST proves that an empty public review history has no represented teams.
    # Authenticated onBehalfOf alone cannot prove that an association is public.
    value = [] if evidence.get("public_reviews") == [] else None
    return observation(value, GQL_DOC + "pullrequestreview", evidence.get("reviews_at"))


def policy_observation(repo, base, evidence, kind):
    suffix = f"rules/branches/{quote(base, safe='')}" if kind == "rules" else f"branches/{quote(base, safe='')}/protection"
    source = f"https://api.github.com/repos/{repo}/{suffix}"
    raw = evidence.get(kind)
    value = None
    if kind == "rules" and isinstance(raw, list):
        if any(not isinstance(r, dict) or not isinstance(r.get("type"), str) or not r["type"] for r in raw):
            return observation(None, source, evidence.get(kind + "_at"))
        rules = [r.get("parameters", {}) for r in raw if r.get("type") == "pull_request"]
        check_rules = [r.get("parameters") for r in raw if r.get("type") == "required_status_checks"]
        if any(not isinstance(r, dict) for r in check_rules):
            return observation(None, source, evidence.get(kind + "_at"))
        checks = [r.get("required_status_checks") for r in check_rules]
        if (any(not isinstance(r, dict) or type(r.get("require_code_owner_review")) is not bool for r in rules)
                or any(not isinstance(group, list) or any(not isinstance(c, dict) or not isinstance(c.get("context"), str) for c in group) for group in checks)):
            return observation(None, source, evidence.get(kind + "_at"))
        counts = [r.get("required_approving_review_count") for r in rules]
        if any(c is not None and (type(c) is not int or c < 0) for c in counts):
            return observation(None, source, evidence.get(kind + "_at"))
        value = {
            "code_owner_review": any(r.get("require_code_owner_review") is True for r in rules),
            "approving_reviews": max(counts or [0]) if all(type(c) is int and c >= 0 for c in counts) else None,
            "required_checks": sorted({c["context"] for group in checks for c in group if isinstance(c.get("context"), str)}),
            "additional_reviewers": any(bool(r.get("required_reviewers")) for r in rules),
        }
    elif kind == "classic" and isinstance(raw, dict):
        rule = raw.get("required_pull_request_reviews")
        checks = raw.get("required_status_checks")
        if (rule is not None and (not isinstance(rule, dict) or type(rule.get("require_code_owner_reviews")) is not bool)
                or checks is not None and not isinstance(checks, dict)):
            return observation(None, source, evidence.get(kind + "_at"))
        contexts = checks.get("contexts") if checks is not None else []
        count = rule.get("required_approving_review_count") if rule is not None else 0
        if (not isinstance(contexts, list) or any(not isinstance(c, str) for c in contexts)
                or count is not None and (type(count) is not int or count < 0)):
            return observation(None, source, evidence.get(kind + "_at"))
        value = {
            "code_owner_review": rule["require_code_owner_reviews"] if rule is not None else False,
            "approving_reviews": count,
            "required_checks": sorted(set(contexts)),
            "additional_reviewers": False,
        }
    return observation(value, source, evidence.get(kind + "_at"))


def file_revision(pr):
    pr = mapping(pr)
    base, head = mapping(pr.get("base")), mapping(pr.get("head"))
    if (type(pr.get("number")) is not int or pr["number"] <= 0
            or not isinstance(base.get("ref"), str) or not base["ref"]
            or any(not isinstance(sha, str) or not re.fullmatch(r"[0-9a-f]{40}", sha)
                   for sha in (base.get("sha"), head.get("sha")))
            or type(pr.get("changed_files")) is not int or pr["changed_files"] < 0):
        return None
    return {"number": pr["number"], "head_sha": head["sha"], "base_sha": base["sha"],
            "base": base["ref"], "changed_files": pr["changed_files"]}


def owner_groups(repo, pr, evidence, policy):
    owners, files = evidence.get("codeowners"), evidence.get("files")
    source = f"https://github.com/{repo}/pull/{pr['number']}/files"
    at = evidence.get("owners_at")
    revision = file_revision(pr)
    if (revision is None or evidence.get("files_revision") != revision
            or not isinstance(owners, dict) or not isinstance(files, list)
            or type(pr.get("changed_files")) is not int
            or len(files) != pr["changed_files"] or owners.get("sha") != pr["base"]["sha"]):
        return observation(None, source, at)
    text = owners.get("text")
    if not isinstance(text, str) or len(text.encode()) >= 3 * 1024 * 1024:
        return observation(None, source, at)
    if owners.get("path") not in (".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"):
        return observation(None, source, at)
    rules = []
    for line_no, line in enumerate(text.splitlines(), 1):
        fields = line.split("#", 1)[0].split()
        if not fields:
            continue
        pattern, *alternatives = fields
        # GitHub explicitly does not support these gitignore constructs.
        if any(char in pattern for char in "![]\\") or any(not re.fullmatch(rf"@{LOGIN}(/{LOGIN})?", owner) for owner in alternatives):
            return observation(None, source, at)
        try:
            matcher = GitWildMatchPattern(pattern)
        except ValueError:
            return observation(None, source, at)
        rules.append((matcher, list(dict.fromkeys(alternatives)), line_no))
    enforcing = next((p for p in policy.values() if p["status"] == "known" and p["value"]["code_owner_review"] is True), None)
    groups = {}
    for file in files:
        if not isinstance(file, dict):
            return observation(None, source, at)
        path = file.get("filename")
        if not isinstance(path, str) or file.get("status") == "renamed":
            return observation(None, source, at)
        match = next(((owners, number) for matcher, owners, number in reversed(rules)
                      if matcher.match_file(path)), None)
        if not match or not match[0]:
            continue
        alternatives, line_no = match
        if line_no not in groups:
            groups[line_no] = {
                "paths": [], "any_of": alternatives,
                "source": f"https://github.com/{repo}/blob/{owners['sha']}/{owners['path']}#L{line_no}",
                "requirement": "verified" if enforcing else "not_verified",
                "requirement_source": enforcing["source"] if enforcing else None,
                "satisfaction": "not_verified",
            }
        groups[line_no]["paths"].append(path)
    return observation(list(groups.values()), source, at)


def project_pull_request(repo, pr, evidence):
    if (not public_repository(repo, evidence.get("public_repository"))
            or not public_repository(repo, (pr.get("base") or {}).get("repo"))):
        return None
    if pr.get("state") != "open" and not pr.get("merged_at"):
        return None
    evidence = {**evidence, "number": pr["number"]}
    graph = graph_pr(repo, pr, evidence.get("graphql"))
    at = evidence.get("graphql_at")
    decision = graph.get("reviewDecision")
    approval = observation(decision if isinstance(decision, str) and decision in DECISIONS else None, GQL_DOC + "pullrequest", at)
    ci_state = None
    nodes = mapping(graph.get("commits")).get("nodes")
    for node in nodes if isinstance(nodes, list) else []:
        commit = mapping(mapping(node).get("commit"))
        if commit.get("oid") == pr["head"]["sha"]:
            ci_state = mapping(commit.get("statusCheckRollup")).get("state")
    ci = observation(ci_state if isinstance(ci_state, str) and ci_state in CI_STATES else None, GQL_DOC + "statuscheckrollup", at)
    queue = queue_observation(repo, pr, graph, at)
    hold = any(label.get("name", "").lower() in ("hold", "on-hold") for label in pr.get("labels", []))
    lane = "review"
    if approval["value"] == "APPROVED":
        lane = "waiting"
    if queue["value"] and queue["value"]["member"]:
        lane = "queued"
    if pr.get("draft"):
        lane = "draft"
    if hold:
        lane = "hold"
    if pr.get("merged_at"):
        lane = "merged"
    policy = {kind: policy_observation(repo, pr["base"]["ref"], evidence, kind)
              for kind in ("rules", "classic")}
    owners = owner_groups(repo, pr, evidence, policy)
    actions = {
        "draft": "Finish work and mark ready for review.",
        "review": "Resolve requested changes or obtain review; verify unknown approval rules.",
        "hold": "Resolve the public hold label before proceeding.",
        "waiting": "Check CI and queue eligibility; native approval is observed.",
        "queued": "Await the repository/base queue; watch entry checks.",
        "merged": "Merged within the selected recent-merge window.",
    }
    if lane == "waiting" and ci["value"] in ("FAILURE", "ERROR"):
        actions[lane] = "Repair failing head checks, then verify queue eligibility."
    user = pr.get("user")
    author = user.get("login") if isinstance(user, dict) else None
    if not isinstance(author, str) or not re.fullmatch(USER_LOGIN, author):
        author = None
    return {
        "repository": repo, "visibility": "public", "number": pr["number"],
        "title": pr["title"], "url": f"https://github.com/{repo}/pull/{pr['number']}",
        "author": observation(author, f"https://github.com/{repo}/pull/{pr['number']}", evidence.get("pr_at")),
        "base": pr["base"]["ref"], "head_sha": pr["head"]["sha"],
        "updated_at": pr["updated_at"], "merged_at": pr.get("merged_at"),
        "observed_at": evidence.get("pr_at", at), "lane": lane, "hold": hold,
        "next_action": actions[lane], "approval": approval, "ci": ci, "queue": queue,
        "review_requests": review_requests(repo, evidence, graph),
        "represented_teams": represented_teams(evidence), "owner_groups": owners,
        "policy": policy,
        "required_group_status": "verified" if any(g["requirement"] == "verified" for g in owners["value"] or []) else "not_verified",
    }


def validate_snapshot(snapshot, *, allow_fixture=False):
    schema = json.loads(SCHEMA_PATH.read_text())
    validator = Draft202012Validator(schema, format_checker=FormatChecker())
    if next(validator.iter_errors(snapshot), None) is not None:
        raise ValueError("Invalid public Storage kanban projection")
    if snapshot["mode"] == "fixture" and not allow_fixture:
        raise ValueError("Fixture projection requires explicit acknowledgment")
    if snapshot["recent_merges"]["since"] > snapshot["recent_merges"]["until"]:
        raise ValueError("Invalid recent-merge window")
    for name, merged in (("open_pull_requests", False), ("recent_merges", True)):
        collection = snapshot[name]
        expected = sum((card["lane"] == "merged") == merged for card in snapshot["cards"])
        if collection["status"] == "known" and collection["count"] != expected:
            raise ValueError("Known collection count must match its observed cards")
        if collection["status"] == "unavailable" and collection["count"] is not None:
            raise ValueError("Unavailable collections have no verified total")
    seen = set()
    for card in snapshot["cards"]:
        key = (card["repository"], card["number"])
        if key in seen or card["repository"] not in snapshot["scope"]["repositories"]:
            raise ValueError("PR is duplicated or outside the public scope")
        seen.add(key)
        if card["url"] != f"https://github.com/{key[0]}/pull/{key[1]}":
            raise ValueError("PR URL does not match its public identifier")
        for field in ("author", "approval", "ci", "queue", "review_requests", "represented_teams", "owner_groups"):
            if field == "author" and field not in card:
                continue
            value = card[field]
            if (value["status"] in ("known", "partial")) != (value["value"] is not None and value["observed_at"] is not None):
                raise ValueError("Unavailable observations must not look empty or known")
        if "author" in card and card["author"]["source"] != card["url"]:
            raise ValueError("Author observation must reference its public PR")
        queue = card["queue"]["value"]
        if queue and (queue["repository"] != card["repository"] or queue["base"] != card["base"]
                      or (queue["position"] is not None and (not queue["member"] or queue["state"] is None))):
            raise ValueError("Queue position lacks its exact repository/base evidence")
        if card["lane"] == "queued" and not (queue and queue["member"]):
            raise ValueError("Queue lane requires positive membership")
        if card["lane"] == "waiting" and card["approval"]["value"] != "APPROVED":
            raise ValueError("Waiting lane requires an observed native approval")
        if card["lane"] == "merged" and not (card["merged_at"] and snapshot["recent_merges"]["since"] <= card["merged_at"] <= snapshot["recent_merges"]["until"]):
            raise ValueError("Merged card is outside the explicit window")
