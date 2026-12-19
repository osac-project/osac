# Storage PR Kanban pilot

The separate `/osac/storage-pr-kanban/` view shows a GitHub-only projection of
Storage pull requests. It preserves the existing Storage author/repository
scope by default and does not replace the
[Storage dashboard](../../tools/pr-notify/config.storage.example.toml), its template, or any
other dashboard's data. The existing Storage collector is open-only;
this pilot fetches recent merges distinctly with an explicit UTC window.

The [tool guide](../../tools/storage-pr-kanban/README.md) has fixture commands,
the exact later publication-data-path procedure and privacy checks.
The [schema](schema.json) is the versioned public interface. The
[HTML source](index.html) is an honest unavailable-state template, populated
only by the pilot assembler.

## Filter to your work

The **GitHub user** chip group defaults to **Everyone**, which restores every
collected card in every mode. **Work shown** defaults to **Both**.
**Authored PRs** matches the actual public PR author. **Direct review requests**
matches only outstanding individual requests;
team requests, assignees, candidate owners and past reviewers do not establish
matches. **Both** includes either role, once per card. Login matching and choices
are case-insensitive. Each group uses native single-select radio chips: Tab
enters at the selected chip, arrow keys change the selection, and Tab leaves
the group. The radio indicator and bold label mark the selection; an outline
marks keyboard focus. The full chip is a touch target.

With more than 12 users, a local **Find a GitHub user** search and a scrollable
chip area keep the controls compact. All choices remain browsable; search
matches logins case-insensitively, with an optional leading `@`. It narrows
only the choices, not the board. Everyone and the selected user remain
available even when they do not match the search. **Clear search** restores
all choices without changing the selected user or work mode. Choose
**Everyone** to restore all collected cards, including while searching.

Choices come only from author and individual-request observations on these
cards. The author login is projected from the public PR data already fetched,
with its PR source and observation time; no profile or roster is collected.
It is the GitHub author, not an effective author inferred from body attribution.
Collection still uses the unchanged Storage effective-author/repository scope.
Selecting a user cannot add their other PRs or widen that scope.

Lane badges and the visible total count the displayed cards; the top metrics
remain whole-snapshot collection totals. Filtering only hides cards. It never
renumbers or relabels queue positions, changes observation times, or reassigns
lanes. With scripts disabled, every collected card remains visible.

Unavailable authors and review requests remain unknown. Partial request lists
retain safely verified entries, including direct matches, and disclose that
further matches or user choices may be missing. A known empty request list is
complete and has no direct matches. **Both** keeps authored cards even when
their requests are unavailable, and keeps direct matches when the author is
unknown. Incomplete collection is also disclosed. An empty filtered view means
no observed match, not proof that a person has no work. Older v1 snapshots that
omit the optional `author` observation remain readable with author unavailable.

The filter uses only the downloaded page. It adds no requests, authentication,
tracking, browser storage or URL persistence. Its fixed script is inlined with
an exact CSP hash so the preview is standalone and denies network connections.

## What each lane means

| Lane | Evidence |
| --- | --- |
| Draft/WIP | GitHub reports a draft PR. |
| Needs review/approval | Native review decision needs review/changes, or is unavailable. Unknown is not a proven unmet group requirement. |
| On hold | A public `hold` or `on-hold` label. Independent and optional; it overrides open draft/queue placement without discarding the queue observation. |
| Approved → waiting on CI/queue | GitHub's current `reviewDecision` is `APPROVED`, with no observed queue membership. Queue membership may still be unavailable. Custom approval gates are not certified. |
| Merge queued | Positive `PullRequest.isInMergeQueue` observation. Numeric position requires a separately bound `MergeQueueEntry`. |
| Recently merged | `merged_at` falls within the selected inclusive window. Closed without merge is excluded. |

Merged takes precedence over open lanes. The head status rollup is explicitly
**Head CI**, not merge-group CI, a proof of required-check success, or queue rank.
All states are snapshots. Collection is not atomic across API calls; timestamps
describe the individual observations, not a guaranteed simultaneous state.

## Requests, owners and enforcement

Pending individual and team review requests come from the public requested-
reviewers endpoint. They are not PR assignees. A complete matching GraphQL
observation can add `ReviewRequest.asCodeOwner`: **code-owner origin only**.
It does not mean required, unmet, or manually requested; `false` does not prove
a human manually made the request. Requested `wg-*` teams are never promoted
to required groups by name. Maintainers remain their own candidate/request;
no team membership is inferred from usernames or collected from rosters.

`PullRequestReview.onBehalfOf` identifies teams represented by a review; it
does not establish a current requirement or author affiliation. A public team
name and `privacy: VISIBLE` alone do not prove that this association is public.
This pilot withholds nonempty associations. A known empty public review history
can establish an empty representation list; otherwise it stays unavailable.
Review history is not used to infer current required groups or satisfaction.

Base CODEOWNERS provides **candidate path owners**. The pilot applies the last
matching rule and keeps alternatives as `any_of`: `@team-a @team-b` does not
mean both teams must approve. Unsupported patterns, email owners, renamed
paths, incomplete file lists or unavailable base content make this enrichment
unavailable. It uses the PR's observed base SHA and GitHub's file precedence:
`.github/CODEOWNERS`, root `CODEOWNERS`, then `docs/CODEOWNERS`.
Directory responses allow checking the next file location; malformed or
undecodable higher-precedence content makes ownership unavailable instead.

The files endpoint has no immutable revision parameter. Anonymous PR detail
rechecks before and after file pagination must match the card's PR number,
head SHA, base SHA/ref and changed-file count. A mismatch or unavailable recheck
withholds owner evidence while preserving other verified observations. These
surrounding observations do not make collection atomic or guarantee that a
revision could not change and revert between reads.

Only a positive native code-owner rule for the actual base branch, together
with complete matching changed paths and versioned base CODEOWNERS, produces
an evidenced owner-alternative requirement. The data retains the native rule
URL and CODEOWNERS commit/line. It does not certify owner eligibility, bypasses,
whether the requirement is unmet, or which alternative will satisfy it.
Other required-reviewer rules are signaled without exporting their identities.
Otherwise the display says **Code-owner request** or
**Required group not verified**. No requested team is presented as every
required owner.

### Public enforcement evidence and its limits

Implementation research on 2026-12-18 read the public
[`rules/branches/main` endpoint](https://api.github.com/repos/osac-project/osac/rules/branches/main).
The surfaced PR rule reported `require_code_owner_review=false`, zero required
approvals and no explicit required reviewers; its required checks included
`CI`, `jira-reference` and `E2E`, with a merge queue. This is a dated observation
of that source, **not** a conclusion that owner approval is optional.
The anonymous
[classic protection endpoint](https://api.github.com/repos/osac-project/osac/branches/main/protection)
returned 401, so classic protection remains unknown.

Complementary public evidence exists in [CI.md](../../.github/CI.md), the
[base E2E workflow](../../.github/workflows/e2e-pr.yml), and its pinned
`osac-ci` implementation at `17b6c4caeaecc8fb3dbd93e592bebc4bc17438e1`:
[approval evaluation](https://github.com/osac-project/osac-ci/blob/17b6c4caeaecc8fb3dbd93e592bebc4bc17438e1/src/osac_ci/rules/approval.py),
[planner](https://github.com/osac-project/osac-ci/blob/17b6c4caeaecc8fb3dbd93e592bebc4bc17438e1/src/osac_ci/planner.py), and
[rule documentation](https://github.com/osac-project/osac-ci/blob/17b6c4caeaecc8fb3dbd93e592bebc4bc17438e1/docs/RULES.md).
These contain exact-head/write-permission and code-owner approval machinery.
That machinery is not enough to assign a currently required WG to an arbitrary
PR. The pilot does not reconstruct custom CI/team membership policy; it keeps
custom requirements unverified rather than extrapolating from review history.

## Queue evidence

GitHub documents
[`MergeQueueEntry.position` and `state`](https://docs.github.com/en/graphql/reference/objects#mergequeueentry).
An exact position is exported only when the GraphQL repository is public,
the PR/head/base match the observed public PR, and the queue entry references
the same PR, repository and base. The queue object itself has no base-ref-name
field; the binding uses its PR. Positions require a positive integer, a known
entry state and an observation timestamp. They belong only to that repo/base.

Missing/denied/mismatched entry evidence yields **Position unavailable**, even
when membership is known. There is no global rank. Card order and CI run counts
never establish position. CI Observe event-derived membership does not supply
this position evidence and is not a data source for this pilot. The intended
publishing credential's GraphQL access has not been live-qualified.

## Public projection and remaining gates

The allowlist schema rejects extra fields and nonpublic visibility. Repository
visibility is checked anonymously before reads and again before export. Primary
PR metadata, changed paths and policy use anonymous REST reads too; inaccessible
allowlisted PRs are omitted from public scope links. Team requests require
anonymous public evidence; secret/unproven team details are withheld even when
GraphQL origin evidence is truncated. Bodies may be read for existing
effective-author filtering but are never emitted. Raw responses, credentials,
private metadata, assignees, team
rosters and internal groupings are not output fields. Policy and owner fields
are projections, not raw API blobs. Schema validation alone is not proof of a
source's public accessibility; the collector's visibility boundary is required.

`known` empty lists differ from `unavailable`/`null`; `partial` request lists
contain only safe known entries and never assert completeness. Collection totals are only
known when complete and must match the observed cards. Top-level availability
describes primary collection coverage; individual enrichment can be unavailable
even when the primary PR lists are complete. Enrichment failure cannot silently
erase the uncertainty or turn CI into an approval/queue observation.

This implementation has synthetic contract tests and a fictional standalone smoke
preview. Intended-credential access, live queue comparisons, rate-limit behavior,
custom enforcement coverage, full hosted workflow execution and Pages delivery
remain later validation/publication gates. Public scope and any dependency PR
allowlist need an explicit pilot review. Human DCO certification and contribution
ownership follow the [AI policy](../AI-POLICY.md) before publication. This pilot
adds no work-tracker integration, messaging content or scheduler.
