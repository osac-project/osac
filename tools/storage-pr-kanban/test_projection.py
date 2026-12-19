"""Contracts for public, uncertainty-preserving PR projections."""

import json
from copy import deepcopy
import unittest

from projection import project_pull_request
from test_support import AT, BASE, HEAD, REPO, connection, evidence, graph, pull, queued, team


class ProjectionTest(unittest.TestCase):
    def project(self, pr=None, proof=None):
        return project_pull_request(REPO, pr or pull(), proof or evidence())

    def test_six_lanes_use_positive_observations(self):
        cases = [
            (pull(draft=True), evidence(), "draft"),
            (pull(), evidence(), "review"),
            (pull(labels=[{"name": "on-hold"}]), evidence(), "hold"),
            (pull(), evidence(graphql=graph(reviewDecision="APPROVED")), "waiting"),
            (pull(), evidence(graphql=queued()), "queued"),
            (pull(state="closed", merged_at=AT), evidence(), "merged"),
        ]
        for pr, proof, lane in cases:
            with self.subTest(lane=lane):
                self.assertEqual(self.project(pr, proof)["lane"], lane)

    def test_hold_is_independent_of_approval_and_queue(self):
        card = self.project(pull(labels=[{"name": "hold"}]), evidence(graphql=queued()))
        self.assertEqual(card["lane"], "hold")
        self.assertTrue(card["queue"]["value"]["member"])

    def test_queue_position_is_bound_to_repository_base_pr_and_observation(self):
        card = self.project(proof=evidence(graphql=queued()))
        queue = card["queue"]
        self.assertEqual(queue["status"], "known")
        self.assertEqual(queue["observed_at"], AT)
        self.assertEqual(queue["value"], {
            "member": True, "position": 2, "state": "AWAITING_CHECKS",
            "repository": REPO, "base": "main",
        })
        self.assertIn("MergeQueueEntry", queue["source"])

    def test_membership_without_position_is_not_ranked(self):
        for entry in [None, {"position": 4}, {"position": 0}]:
            with self.subTest(entry=entry):
                card = self.project(proof=evidence(graphql=graph(
                    isInMergeQueue=True, mergeQueueEntry=entry)))
                self.assertEqual(card["lane"], "queued")
                self.assertIsNone(card["queue"]["value"]["position"])

    def test_queue_scope_mismatch_never_exports_position(self):
        for field, changed in [("baseRefName", "release/1"), ("number", 999)]:
            gql = queued()
            gql["repository"]["pullRequest"]["mergeQueueEntry"]["pullRequest"][field] = changed
            self.assertIsNone(self.project(proof=evidence(graphql=gql))["queue"]["value"]["position"])
        gql = queued()
        gql["repository"]["pullRequest"]["mergeQueueEntry"]["mergeQueue"]["repository"]["nameWithOwner"] = "elsewhere/project"
        self.assertIsNone(self.project(proof=evidence(graphql=gql))["queue"]["value"]["position"])

    def test_changed_head_invalidates_graphql_enrichment(self):
        card = self.project(proof=evidence(graphql=graph(headRefOid="c" * 40)))
        for key in ["approval", "ci", "queue"]:
            self.assertEqual(card[key]["status"], "unavailable")

    def test_malformed_graphql_wrappers_preserve_the_public_card(self):
        for gql in ([], "unavailable", {"repository": []}, {"repository": "unavailable"},
                    {"repository": {"nameWithOwner": REPO, "visibility": "PUBLIC", "pullRequest": []}},
                    {"repository": {"nameWithOwner": REPO, "visibility": "PUBLIC", "pullRequest": "unavailable"}}):
            with self.subTest(graphql=gql):
                card = self.project(proof=evidence(graphql=gql))
                self.assertEqual(card["number"], 701)
                self.assertEqual(card["review_requests"]["value"], [])
                for key in ("approval", "ci", "queue"):
                    self.assertEqual(card[key]["status"], "unavailable")

    def test_malformed_commit_enrichment_preserves_other_observations(self):
        for commits in (None, [], "unavailable", {"nodes": None}, {"nodes": [None]},
                        {"nodes": [{"commit": None}]}, {"nodes": [{"commit": []}]},
                        {"nodes": [{"commit": {"oid": HEAD, "statusCheckRollup": []}}]},
                        {"nodes": [{"commit": {"oid": HEAD, "statusCheckRollup": {"state": {}}}}]}):
            with self.subTest(commits=commits):
                gql = queued()
                gql["repository"]["pullRequest"]["commits"] = commits
                card = self.project(proof=evidence(graphql=gql))
                self.assertEqual(card["ci"]["status"], "unavailable")
                self.assertEqual(card["approval"]["value"], "APPROVED")
                self.assertEqual(card["queue"]["value"]["position"], 2)
                self.assertEqual(card["queue"]["observed_at"], AT)

    def test_malformed_review_decision_does_not_discard_valid_ci_and_queue(self):
        for decision in ([], {}, False):
            gql = queued()
            gql["repository"]["pullRequest"]["reviewDecision"] = decision
            card = self.project(proof=evidence(graphql=gql))
            self.assertEqual(card["approval"]["status"], "unavailable")
            self.assertEqual(card["ci"]["value"], "SUCCESS")
            self.assertEqual(card["queue"]["value"]["position"], 2)

    def test_malformed_queue_details_preserve_membership_without_rank(self):
        baseline = queued()["repository"]["pullRequest"]["mergeQueueEntry"]
        entries = [None, [], "unavailable"]
        for field, value in (("pullRequest", []), ("pullRequest", {"repository": []}),
                             ("mergeQueue", []), ("mergeQueue", {"repository": []}),
                             ("state", []), ("state", {})):
            entry = deepcopy(baseline)
            entry[field] = value
            entries.append(entry)
        for entry in entries:
            with self.subTest(entry=entry):
                gql = queued()
                gql["repository"]["pullRequest"]["mergeQueueEntry"] = entry
                card = self.project(proof=evidence(graphql=gql))
                self.assertEqual(card["lane"], "queued")
                self.assertEqual(card["queue"]["status"], "known")
                self.assertTrue(card["queue"]["value"]["member"])
                self.assertIsNone(card["queue"]["value"]["position"])
                self.assertEqual(card["queue"]["observed_at"], AT)

    def test_malformed_request_origin_does_not_erase_public_requests(self):
        requests = {"users": [{"login": "fixture-reviewer"}], "teams": [{"slug": "wg-storage"}]}
        for info in (None, [], "unavailable"):
            gql = graph(reviewRequests={"pageInfo": info, "nodes": [
                {"requestedReviewer": team("wg-storage"), "asCodeOwner": True},
            ]})
            card = self.project(proof=evidence(graphql=gql, requests=requests))
            self.assertEqual(card["review_requests"]["status"], "known")
            self.assertEqual(len(card["review_requests"]["value"]), 2)
            self.assertTrue(all(r["as_code_owner"] is None for r in card["review_requests"]["value"]))
        for organization in (None, [], "unavailable"):
            reviewer = team("wg-storage")
            reviewer["organization"] = organization
            gql = graph(reviewRequests=connection([{"requestedReviewer": reviewer, "asCodeOwner": True}]))
            card = self.project(proof=evidence(graphql=gql, requests=requests))
            self.assertEqual(len(card["review_requests"]["value"]), 2)
            self.assertIsNone(card["review_requests"]["value"][1]["as_code_owner"])

    def test_ci_runs_do_not_establish_queue_membership_or_approval(self):
        gql = graph(reviewDecision=None)
        gql["repository"]["pullRequest"]["commits"]["nodes"][0]["commit"]["statusCheckRollup"] = {"state": "PENDING", "queuedRuns": 20}
        card = self.project(proof=evidence(graphql=gql))
        self.assertEqual(card["lane"], "review")
        self.assertEqual(card["approval"]["status"], "unavailable")
        self.assertFalse(card["queue"]["value"]["member"])

    def test_requests_are_public_pending_users_and_teams_not_assignees(self):
        requests = {"users": [{"login": "fixture-reviewer"}], "teams": [{"slug": "wg-storage"}, {"slug": "maintainers"}]}
        gql = graph(reviewRequests=connection([
            {"asCodeOwner": True, "requestedReviewer": team("wg-storage")},
            {"asCodeOwner": False, "requestedReviewer": team("maintainers")},
            {"asCodeOwner": False, "requestedReviewer": {"__typename": "User", "login": "fixture-reviewer"}},
            {"asCodeOwner": True, "requestedReviewer": team("unpublished-team", "SECRET")},
        ]))
        card = self.project(pull(assignees=[{"login": "DO_NOT_EXPORT_ASSIGNEE"}]), evidence(requests=requests, graphql=gql))
        self.assertEqual(card["review_requests"]["value"], [
            {"kind": "user", "identifier": "fixture-reviewer", "as_code_owner": False},
            {"kind": "team", "identifier": "example-storage/wg-storage", "as_code_owner": True},
            {"kind": "team", "identifier": "example-storage/maintainers", "as_code_owner": False},
        ])
        self.assertNotIn("DO_NOT_EXPORT", json.dumps(card))
        self.assertNotIn("unpublished-team", json.dumps(card))
        self.assertEqual(card["required_group_status"], "not_verified")

    def test_unavailable_requests_and_known_empty_are_different(self):
        known = self.project()["review_requests"]
        unknown = self.project(proof=evidence(requests=None))["review_requests"]
        self.assertEqual((known["status"], known["value"]), ("known", []))
        self.assertEqual((unknown["status"], unknown["value"]), ("unavailable", None))

    def test_author_is_the_public_pr_login_with_observation_provenance(self):
        card = self.project(pull(user={"login": "Fixture-Author", "email": "DO_NOT_EXPORT"},
                                 body="@another-user requested this work"),
                            evidence(pr_at=AT))
        self.assertEqual(card["author"], {
            "status": "known", "value": "Fixture-Author",
            "source": f"https://github.com/{REPO}/pull/701", "observed_at": AT,
        })
        self.assertNotIn("DO_NOT_EXPORT", json.dumps(card))
        self.assertNotIn("another-user", json.dumps(card))
        self.assertEqual(self.project(pull(user={"login": "fixture-app[bot]"}),
                                      evidence(pr_at=AT))["author"]["value"], "fixture-app[bot]")

    def test_missing_or_invalid_author_stays_unavailable_without_dropping_card(self):
        for user in (None, {}, {"login": ""}, {"login": "org/team"}, {"login": '<script>'}):
            with self.subTest(user=user):
                card = self.project(pull(user=user), evidence(pr_at=AT))
                self.assertEqual(card["author"]["status"], "unavailable")
                self.assertIsNone(card["author"]["value"])
        self.assertEqual(self.project(proof=evidence(pr_at=None))["author"]["status"], "unavailable")

    def test_incomplete_requests_preserve_only_safe_known_individuals(self):
        for requests in (
            {"users": [{"login": "Fixture-Reviewer"}], "teams": [{"slug": "unpublished-team", "privacy": "secret"}]},
            {"users": [{"login": "Fixture-Reviewer"}, {"login": "DO_NOT_EXPORT!"}], "teams": []},
            {"users": [{"login": "Fixture-Reviewer"}], "teams": None},
            {"users": [{"login": "Fixture-Reviewer"}], "teams": 42},
        ):
            with self.subTest(requests=requests):
                observation = self.project(proof=evidence(requests=requests))["review_requests"]
                self.assertEqual(observation["status"], "partial")
                self.assertEqual(observation["value"], [
                    {"kind": "user", "identifier": "Fixture-Reviewer", "as_code_owner": None},
                ])
                self.assertEqual(observation["observed_at"], AT)
                self.assertNotIn("unpublished-team", json.dumps(observation))
                self.assertNotIn("DO_NOT_EXPORT", json.dumps(observation))

    def test_case_variants_do_not_duplicate_outstanding_individual_requests(self):
        card = self.project(proof=evidence(requests={
            "users": [{"login": "Fixture-Reviewer"}, {"login": "fixture-reviewer"}], "teams": [],
        }))
        self.assertEqual(len(card["review_requests"]["value"]), 1)
        self.assertEqual(card["review_requests"]["status"], "known")

    def test_conflicting_secret_team_evidence_withholds_all_case_variants(self):
        card = self.project(proof=evidence(requests={
            "users": [{"login": "fixture-reviewer"}],
            "teams": [{"slug": "withheld-team"}, {"slug": "WITHHELD-TEAM", "privacy": "secret"}],
        }))
        requests = card["review_requests"]
        self.assertEqual(requests["status"], "partial")
        self.assertEqual(requests["value"], [
            {"kind": "user", "identifier": "fixture-reviewer", "as_code_owner": None},
        ])
        self.assertNotIn("withheld-team", json.dumps(card).lower())

    def test_truncated_origins_do_not_guess_manual_or_required(self):
        gql = graph(reviewRequests=connection([
            {"asCodeOwner": True, "requestedReviewer": team("wg-storage")}
        ], more=True))
        card = self.project(proof=evidence(graphql=gql, requests={"users": [], "teams": [{"slug": "wg-storage"}]}))
        self.assertIsNone(card["review_requests"]["value"][0]["as_code_owner"])
        self.assertEqual(card["review_requests"]["status"], "known")

    def test_on_behalf_of_public_team_identity_does_not_prove_public_association(self):
        url = f"https://github.com/{REPO}/pull/701#pullrequestreview-31"
        review = {"url": url, "onBehalfOf": connection([team("maintainers")])}
        card = self.project(proof=evidence(
            graphql=graph(reviews=connection([review])),
            public_reviews=[{"html_url": url}],
        ))
        self.assertEqual(card["represented_teams"]["status"], "unavailable")
        self.assertIsNone(card["represented_teams"]["value"])
        self.assertEqual(card["lane"], "review")
        self.assertEqual(card["required_group_status"], "not_verified")

    def test_unpublished_or_secret_team_representation_is_unavailable(self):
        url = f"https://github.com/{REPO}/pull/701#pullrequestreview-31"
        for requested in [team("private-team", "SECRET"), team("unpublished-team")]:
            card = self.project(proof=evidence(
                graphql=graph(reviews=connection([{"url": url, "onBehalfOf": connection([requested])}])),
                public_reviews=[{"html_url": url}],
            ))
            self.assertEqual(card["represented_teams"]["status"], "unavailable")
            self.assertNotIn(requested["slug"], json.dumps(card))

    def test_codeowners_preserve_last_match_and_any_of_alternatives(self):
        text = "* @example-storage/maintainers\n/driver/ @example-storage/wg-storage @example-storage/wg-api\n/driver/readme.md\n"
        files = [{"filename": "driver/main.py", "status": "modified"}, {"filename": "driver/readme.md", "status": "modified"}]
        card = self.project(pull(changed_files=2), evidence(
            codeowners={"text": text, "path": "CODEOWNERS", "sha": BASE}, files=files))
        groups = card["owner_groups"]["value"]
        self.assertEqual(len(groups), 1)
        self.assertEqual(groups[0]["any_of"], ["@example-storage/wg-storage", "@example-storage/wg-api"])
        self.assertEqual(groups[0]["paths"], ["driver/main.py"])
        self.assertEqual(groups[0]["requirement"], "not_verified")
        self.assertIn(BASE, groups[0]["source"])
        self.assertTrue(groups[0]["source"].endswith("#L2"))

    def test_ruleset_false_does_not_prove_codeowners_are_optional(self):
        card = self.project(proof=evidence(rules=[{"type": "pull_request", "parameters": {"require_code_owner_review": False}}]))
        self.assertFalse(card["policy"]["rules"]["value"]["code_owner_review"])
        self.assertEqual(card["policy"]["classic"]["status"], "unavailable")
        self.assertEqual(card["owner_groups"]["value"][0]["requirement"], "not_verified")

    def test_positive_base_rule_and_complete_paths_can_prove_an_any_of_requirement(self):
        card = self.project(proof=evidence(rules=[{"type": "pull_request", "parameters": {"require_code_owner_review": True}}]))
        group = card["owner_groups"]["value"][0]
        self.assertEqual(group["requirement"], "verified")
        self.assertIn("rules/branches/main", group["requirement_source"])
        self.assertEqual(card["required_group_status"], "verified")
        self.assertEqual(group["satisfaction"], "not_verified")

    def test_incomplete_or_unsupported_owner_evidence_stays_unavailable(self):
        for proof in [evidence(files=None), evidence(files=[]), evidence(codeowners=None),
                      evidence(codeowners={"text": "[ab] @example-storage/wg-storage", "path": "CODEOWNERS", "sha": BASE})]:
            self.assertEqual(self.project(proof=proof)["owner_groups"]["status"], "unavailable")

    def test_file_evidence_without_matching_revision_cannot_establish_owners(self):
        for revision in (None, {}, {"head_sha": "c" * 40, "base_sha": BASE}):
            card = self.project(proof=evidence(files_revision=revision))
            self.assertEqual(card["owner_groups"]["status"], "unavailable")
            self.assertIsNone(card["owner_groups"]["value"])
            self.assertEqual(card["required_group_status"], "not_verified")

    def test_malformed_rules_policy_is_unavailable_without_erasing_classic(self):
        classic = {"required_pull_request_reviews": {
            "require_code_owner_reviews": True, "required_approving_review_count": 1},
            "required_status_checks": {"contexts": []}}
        for rule in ({}, {"type": None}, {"type": 42}, {"type": ""},
                     {"type": "required_status_checks", "parameters": None},
                     {"type": "required_status_checks", "parameters": []},
                     {"type": "required_status_checks", "parameters": {}},
                     {"type": "required_status_checks", "parameters": {"required_status_checks": None}},
                     {"type": "required_status_checks", "parameters": {"required_status_checks": [None]}},
                     {"type": "pull_request", "parameters": {"require_code_owner_review": True,
                                                               "required_approving_review_count": []}}):
            with self.subTest(rule=rule):
                card = self.project(proof=evidence(rules=[rule], classic=classic, classic_at=AT))
                self.assertEqual(card["policy"]["rules"]["status"], "unavailable")
                self.assertIsNone(card["policy"]["rules"]["value"])
                self.assertTrue(card["policy"]["classic"]["value"]["code_owner_review"])
                self.assertEqual(card["owner_groups"]["value"][0]["requirement"], "verified")

    def test_non_review_rules_do_not_invent_review_requirements(self):
        card = self.project(proof=evidence(rules=[{"type": "creation"}]))
        self.assertEqual(card["policy"]["rules"]["status"], "known")
        self.assertEqual(card["policy"]["rules"]["value"], {
            "code_owner_review": False, "approving_reviews": 0,
            "required_checks": [], "additional_reviewers": False,
        })
        self.assertEqual(card["required_group_status"], "not_verified")

    def test_malformed_classic_policy_is_unavailable_without_erasing_rules(self):
        rules = [{"type": "pull_request", "parameters": {"require_code_owner_review": True}}]
        for classic in ({"required_status_checks": {"contexts": None}},
                        {"required_status_checks": {"contexts": [None]}},
                        {"required_status_checks": {}},
                        {"required_status_checks": ["fixture-check"]},
                        {"required_pull_request_reviews": {"require_code_owner_reviews": True,
                                                           "required_approving_review_count": -1}}):
            with self.subTest(classic=classic):
                card = self.project(proof=evidence(rules=rules, classic=classic, classic_at=AT))
                self.assertEqual(card["policy"]["classic"]["status"], "unavailable")
                self.assertIsNone(card["policy"]["classic"]["value"])
                self.assertTrue(card["policy"]["rules"]["value"]["code_owner_review"])

    def test_explicit_empty_or_disabled_checks_stay_known_empty(self):
        for classic in ({"required_status_checks": {"contexts": []}}, {"required_status_checks": None}):
            card = self.project(proof=evidence(
                classic=classic, classic_at=AT,
                rules=[{"type": "required_status_checks", "parameters": {"required_status_checks": []}}]))
            for kind in ("rules", "classic"):
                self.assertEqual(card["policy"][kind]["status"], "known")
                self.assertEqual(card["policy"][kind]["value"]["required_checks"], [])

    def test_rename_and_malformed_policy_do_not_create_required_groups(self):
        card = self.project(proof=evidence(files=[{"filename": "driver/new.py", "status": "renamed", "previous_filename": "other/old.py"}]))
        self.assertEqual(card["owner_groups"]["status"], "unavailable")
        card = self.project(proof=evidence(rules=[{"type": "pull_request", "parameters": {}}]))
        self.assertEqual(card["policy"]["rules"]["status"], "unavailable")

    def test_known_classic_requirement_preserves_alternatives(self):
        card = self.project(proof=evidence(classic={"required_pull_request_reviews": {
            "require_code_owner_reviews": True, "required_approving_review_count": 1}}, classic_at=AT))
        self.assertEqual(card["owner_groups"]["value"][0]["requirement"], "verified")
        self.assertIn("branches/main/protection", card["owner_groups"]["value"][0]["requirement_source"])

    def test_duplicate_owner_tokens_are_one_alternative(self):
        card = self.project(proof=evidence(codeowners={
            "text": "* @example-storage/maintainers @example-storage/maintainers\n",
            "path": "CODEOWNERS", "sha": BASE}))
        self.assertEqual(card["owner_groups"]["value"][0]["any_of"], ["@example-storage/maintainers"])

    def test_private_repository_or_mismatched_public_pr_is_rejected(self):
        for proof in [evidence(public_repository={"visibility": "private", "private": True, "full_name": REPO}), evidence(public_repository=None)]:
            self.assertIsNone(self.project(proof=proof))
        pr = pull()
        pr["base"]["repo"]["private"] = True
        self.assertIsNone(self.project(pr))

    def test_projection_drops_bodies_internal_metadata_and_raw_responses(self):
        card = self.project(pull(body="DO_NOT_EXPORT_BODY", private_notes="DO_NOT_EXPORT_NOTES", credentials="DO_NOT_EXPORT_CREDENTIAL"))
        serialized = json.dumps(card)
        self.assertNotIn("DO_NOT_EXPORT", serialized)
        self.assertNotIn("assignees", serialized)
        self.assertNotIn("body", serialized)


if __name__ == "__main__":
    unittest.main()
