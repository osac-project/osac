"""Render an escaped, offline-readable board from the strict public schema."""

import argparse
import base64
import hashlib
from html import escape
import json
from pathlib import Path

from projection import ROOT, validate_snapshot

TEMPLATE = ROOT / "docs/storage-pr-kanban/index.html"
FILTER_SCRIPT = TEMPLATE.with_name("filter.js")
LANES = [
    ("draft", "Draft/WIP", "Work in progress; not ready for review."),
    ("review", "Needs review/approval", "Review needed, changes requested, or approval unknown."),
    ("hold", "On hold", "Explicit hold label. Optional and independent."),
    ("waiting", "Approved → waiting on CI/queue", "Native approval observed; verify checks and queue eligibility."),
    ("queued", "Merge queued", "Membership observed; positions are repository/base scoped."),
    ("merged", "Recently merged", "Merged within the explicit window below."),
]


def e(value):
    return escape(str(value), quote=True)


def timestamp(value):
    return f'<time datetime="{e(value)}">{e(value)}</time>' if value else "Unavailable"


def source_link(url, label, fixture):
    if fixture:
        return e(label) + " (illustrated)"
    return f'<a href="{e(url)}" rel="noreferrer">{e(label)}</a>'


def requests_html(observation):
    if observation["status"] == "unavailable":
        return '<p>Review requests unavailable.</p>'
    note = '<p>Review requests incomplete; only known entries shown.</p>' if observation["status"] == "partial" else ''
    if not observation["value"]:
        return note or '<p>No pending review requests observed.</p>'
    rows = []
    for request in observation["value"]:
        origin = ("Code-owner request · origin only" if request["as_code_owner"] is True
                  else "Non-code-owner origin" if request["as_code_owner"] is False
                  else "Request origin unavailable")
        rows.append(f'<li>{e(request["kind"].capitalize())}: <b>@{e(request["identifier"])}</b><span class="request-origin">{origin}</span></li>')
    return note + '<ul>' + ''.join(rows) + '</ul>'


def card_html(card, fixture):
    author = card.get("author", {"status": "unavailable", "value": None, "observed_at": None})
    author_login = author["value"] or ''
    author_html = f'Author <b>@{e(author_login)}</b>' if author_login else 'Author unavailable'
    direct_reviewers = ' '.join(request["identifier"] for request in card["review_requests"]["value"] or []
                                if request["kind"] == "user")
    ci = card["ci"]["value"] or "unavailable"
    approval = card["approval"]["value"] or "unavailable"
    title = e(card["title"]) if fixture else source_link(card["url"], card["title"], False)
    queue = card["queue"]
    queue_value = queue["value"]
    queue_html = ''
    if queue_value and queue_value["member"]:
        position = queue_value["position"]
        caption = f"Position {position}" if position is not None else "Position unavailable"
        queue_html = f'<div class="queue{" unknown" if position is None else ""}"><strong>{caption}</strong><p>{e(queue_value["repository"])} · base <b>{e(queue_value["base"])}</b></p><p>Entry state: {e(queue_value["state"] or "unavailable")}</p><p>Observed {timestamp(queue["observed_at"])}</p></div>'
    elif queue["status"] == "unavailable":
        queue_html = '<p class="evidence">Queue membership and position unavailable.</p>'
    else:
        queue_html = f'<p class="evidence">Not in the merge queue at observation: {timestamp(queue["observed_at"])}.</p>'
    owners = card["owner_groups"]
    owner_html = '<p>Candidate owners unavailable.</p>'
    if owners["status"] == "known":
        owner_html = '<p>No candidate owners matched the observed paths.</p>'
        if owners["value"]:
            groups = []
            for group in owners["value"]:
                alternatives = ' <b>or</b> '.join(e(owner) for owner in group["any_of"])
                rule = (source_link(group["requirement_source"], "Native branch rule requires an owner alternative", fixture)
                        if group["requirement"] == "verified" else "Required group not verified")
                groups.append(f'<li>{alternatives}<br>{e(", ".join(group["paths"]))}<br>{source_link(group["source"], "Base CODEOWNERS", fixture)}. {rule}. Fulfillment and bypasses not verified.</li>')
            owner_html = '<ul>' + ''.join(groups) + '</ul>'
    policy_html = []
    for kind, label in (("rules", "Active branch rules"), ("classic", "Classic protection")):
        policy = card["policy"][kind]
        description = "Unavailable; no absence inferred."
        if policy["status"] == "known":
            value = policy["value"]
            owner_rule = "enabled" if value["code_owner_review"] else "not enabled in this source"
            required_checks = ", ".join(value["required_checks"]) or "none listed in this source"
            other = " Additional reviewers exist; identities not projected." if value["additional_reviewers"] else ""
            description = f'Code-owner review: {owner_rule}. Approval count: {value["approving_reviews"] if value["approving_reviews"] is not None else "unavailable"}. Required checks: {required_checks}.{other}'
        policy_html.append(f'<p>{source_link(policy["source"], label, fixture)}: {e(description)}<br>Observed {timestamp(policy["observed_at"])}</p>')
    requirement = ("Required owner alternatives evidenced; fulfillment not verified"
                   if card["required_group_status"] == "verified" else "Required group not verified")
    merged = f'<p>Merged {timestamp(card["merged_at"])}</p>' if card["merged_at"] else ''
    representation = "No public reviews observed." if card["represented_teams"]["status"] == "known" else "Represented teams unavailable: public association not proven."
    return f'''<article class="pr-card" data-pr="{e(card['repository'])}#{card['number']}" data-author="{e(author_login)}" data-author-status="{author['status']}" data-direct-reviewers="{e(direct_reviewers)}" data-review-status="{card['review_requests']['status']}">
      <div class="pr-top"><span class="pr-id">#{card['number']}</span><span class="ci ci-{e(ci.lower())}">Head CI · {e(ci.lower())}</span></div>
      <h4>{title}</h4><p class="repo">{e(card['repository'])}</p><p class="base">Base <b>{e(card['base'])}</b></p>
      <p class="author">{author_html}</p>
      <div class="requests"><p><b>Pending review requests</b></p>{requests_html(card['review_requests'])}</div>
      <p class="requirements">{requirement}</p>{queue_html}
      <p class="action"><strong>Next action</strong>{e(card['next_action'])}</p>
      <details><summary>Evidence &amp; approval context</summary><div class="evidence">
        <p>Native GitHub approval: <b>{e(approval)}</b><br>Observed {timestamp(card['approval']['observed_at'])}</p>
        <p>Head CI: {e(ci)} · observed {timestamp(card['ci']['observed_at'])}<br>Head <code>{e(card['head_sha'])}</code>. Merge-group checks are not collected.</p>
        <p>PR observed {timestamp(card['observed_at'])}<br>Updated {timestamp(card['updated_at'])}</p>{merged}
        <p>Actual PR author observed {timestamp(author['observed_at'])}; no attribution or team membership inferred.</p>
        <p>Pending requests observed {timestamp(card['review_requests']['observed_at'])}. Assignees are not review requests.</p>
        <p><b>Candidate owners · alternatives, not a team roster</b></p>{owner_html}
        {''.join(policy_html)}<p>{representation} Review history does not establish a current group requirement.</p>
        <p>{source_link(card['url'], 'Public PR', fixture)} · {source_link(queue['source'], 'Queue field reference', fixture)}</p>
      </div></details>
    </article>'''


def render_snapshot(snapshot, *, allow_fixture=False):
    validate_snapshot(snapshot, allow_fixture=allow_fixture)
    fixture = snapshot["mode"] == "fixture"
    notice = ''
    if fixture:
        notice = '<div class="notice"><strong>Fictional fixture · No live observations</strong><p>Every PR, team, result and timestamp below is synthetic. Example repository links are disabled.</p></div>'
    if snapshot["availability"] != "known":
        notice += '<div class="notice"><strong>Collection incomplete</strong><p>Only observed cards are shown. Unavailable sources do not mean no work or no recent merges.</p></div>'
    repositories = ', '.join(snapshot["scope"]["repositories"]) or 'No repository visibility verified'
    counts = [len([c for c in snapshot["cards"] if c["lane"] == key]) for key, _, _ in LANES]
    open_count = snapshot['open_pull_requests']['count']
    merges = snapshot['recent_merges']
    metrics = f'''<div class="metrics"><div class="metric"><strong>{open_count if open_count is not None else 'Unavailable'}</strong><span>Open PRs in scope</span></div><div class="metric"><strong>{merges['count'] if merges['count'] is not None else 'Unavailable'}</strong><span>Recent merges</span></div><div class="metric timestamp"><strong>{timestamp(snapshot['generated_at'])}</strong><span>Snapshot assembled · UTC · per-field observations on each card</span></div></div>'''
    links = ''.join(f'<a href="#lane-{key}">{e(title)}</a>' for key, title, _ in LANES)
    board = []
    for (key, title, note), count in zip(LANES, counts):
        cards = ''.join(card_html(c, fixture) for c in snapshot["cards"] if c["lane"] == key)
        complete = (merges if key == "merged" else snapshot["open_pull_requests"])["status"] == "known"
        empty = 'No PRs observed in this lane.' if complete else 'No cards available; collection is incomplete.'
        empty_html = f'<p class="empty" data-unfiltered="{e(empty)}"{" hidden" if count else ""}>{empty}</p>'
        board.append(f'<section class="lane" id="lane-{key}" data-lane="{key}" aria-labelledby="title-{key}"><div class="lane-header"><div class="lane-title"><h3 id="title-{key}">{e(title)}</h3><span class="count" aria-label="{count} observed cards">{count}</span></div><p>{note}</p></div>{cards}{empty_html}</section>')
    controls = '''<section class="work-filter" id="work-filter" aria-labelledby="filter-title" hidden>
      <h2 id="filter-title">Filter to your work</h2><div class="filter-fields">
        <fieldset class="filter-field" id="github-user" aria-describedby="filter-help"><legend>GitHub user</legend>
          <div class="user-search" id="user-search" hidden>
            <label for="user-search-query">Find a GitHub user</label>
            <div class="search-controls"><input type="search" id="user-search-query" autocomplete="off" autocapitalize="none" spellcheck="false" aria-controls="github-user-choices" aria-describedby="user-search-help"><button type="button" id="user-search-clear">Clear search</button></div>
            <p class="filter-help" id="user-search-help">Search these choices only. Everyone and your selected user stay available. Clear search to browse all users.</p>
            <p class="choice-summary" id="user-choice-summary" role="status" aria-live="polite"></p>
          </div><div class="filter-chips" id="github-user-choices">
          <label class="filter-chip"><input type="radio" name="github-user" value="" checked><span>Everyone</span></label>
        </div></fieldset>
        <fieldset class="filter-field" id="work-mode" aria-describedby="filter-help"><legend>Work shown</legend><div class="filter-chips">
          <label class="filter-chip"><input type="radio" name="work-mode" value="authored"><span>Authored PRs</span></label>
          <label class="filter-chip"><input type="radio" name="work-mode" value="review"><span>Direct review requests</span></label>
          <label class="filter-chip"><input type="radio" name="work-mode" value="both" checked><span>Both</span></label>
        </div></fieldset>
      </div><p class="filter-help" id="filter-help">Filter only the collected scope; no additional PRs are fetched. Both includes authored PRs or outstanding individual review requests, once per card. Team requests never identify individuals. Everyone shows all collected cards in every mode.</p>
      <div class="filter-feedback" role="status" aria-live="polite" aria-atomic="true"><p class="filter-summary" id="filter-summary"></p><p class="filter-coverage" id="filter-coverage" hidden></p><p class="filter-empty" id="filter-empty" hidden></p></div>
    </section><noscript><p class="board-note">Showing Everyone. Enable JavaScript to filter the cards already in this page.</p></noscript>'''
    incomplete = snapshot["availability"] != "known" or any(snapshot[k]["status"] != "known" for k in ("open_pull_requests", "recent_merges"))
    content = f'''{notice}{metrics}{controls}<div class="toolbar"><h2>Pull requests <small>· <span id="visible-card-count">{len(snapshot['cards'])}</span> of {len(snapshot['cards'])} observed</small></h2><nav class="lane-links" aria-label="Jump to lane">{links}</nav></div><p class="board-note">Repositories: {e(repositories)}. PR allowlist additions: {len(snapshot['scope']['included_prs'])}.<br>Recent merges: {timestamp(merges['since'])} through {timestamp(merges['until'])}, inclusive. Each lane is a current observation, not a required sequence.</p><div class="board" id="board" data-collection-incomplete="{str(incomplete).lower()}">{''.join(board)}</div>'''
    template = TEMPLATE.read_text()
    before, separator, remainder = template.partition('<!-- SNAPSHOT START -->')
    _, end, after = remainder.partition('<!-- SNAPSHOT END -->')
    if not separator or not end:
        raise ValueError("Pilot template lacks the snapshot boundary")
    script = FILTER_SCRIPT.read_text()
    digest = base64.b64encode(hashlib.sha256(script.encode()).digest()).decode()
    page = before + separator + '\n' + content + '\n' + end + after
    if '<!-- FILTER SCRIPT -->' not in page or "default-src 'none';" not in page:
        raise ValueError("Pilot template lacks the script or CSP boundary")
    return page.replace("default-src 'none';", f"default-src 'none'; script-src 'sha256-{digest}';", 1).replace('<!-- FILTER SCRIPT -->', '<script>' + script + '</script>', 1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--data", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--allow-fixture", action="store_true")
    args = parser.parse_args()
    try:
        page = render_snapshot(json.loads(args.data.read_text()), allow_fixture=args.allow_fixture)
        args.output.write_text(page)
    except (ValueError, OSError):
        parser.exit(1, "Invalid or unavailable public projection; no HTML written.\n")


if __name__ == "__main__":
    main()
