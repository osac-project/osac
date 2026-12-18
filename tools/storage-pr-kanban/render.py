"""Render an escaped, offline-readable board from the strict public schema."""

import argparse
from html import escape
import json
from pathlib import Path

from projection import ROOT, validate_snapshot

TEMPLATE = ROOT / "docs/storage-pr-kanban/index.html"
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
    if observation["status"] != "known":
        return '<p>Review requests unavailable.</p>'
    if not observation["value"]:
        return '<p>No pending review requests observed.</p>'
    rows = []
    for request in observation["value"]:
        origin = ("Code-owner request · origin only" if request["as_code_owner"] is True
                  else "Non-code-owner origin" if request["as_code_owner"] is False
                  else "Request origin unavailable")
        rows.append(f'<li>{e(request["kind"].capitalize())}: <b>@{e(request["identifier"])}</b><span class="request-origin">{origin}</span></li>')
    return '<ul>' + ''.join(rows) + '</ul>'


def card_html(card, fixture):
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
    return f'''<article class="pr-card" data-pr="{e(card['repository'])}#{card['number']}">
      <div class="pr-top"><span class="pr-id">#{card['number']}</span><span class="ci ci-{e(ci.lower())}">Head CI · {e(ci.lower())}</span></div>
      <h4>{title}</h4><p class="repo">{e(card['repository'])}</p><p class="base">Base <b>{e(card['base'])}</b></p>
      <div class="requests"><p><b>Pending review requests</b></p>{requests_html(card['review_requests'])}</div>
      <p class="requirements">{requirement}</p>{queue_html}
      <p class="action"><strong>Next action</strong>{e(card['next_action'])}</p>
      <details><summary>Evidence &amp; approval context</summary><div class="evidence">
        <p>Native GitHub approval: <b>{e(approval)}</b><br>Observed {timestamp(card['approval']['observed_at'])}</p>
        <p>Head CI: {e(ci)} · observed {timestamp(card['ci']['observed_at'])}<br>Head <code>{e(card['head_sha'])}</code>. Merge-group checks are not collected.</p>
        <p>PR observed {timestamp(card['observed_at'])}<br>Updated {timestamp(card['updated_at'])}</p>{merged}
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
        board.append(f'<section class="lane" id="lane-{key}" data-lane="{key}" aria-labelledby="title-{key}"><div class="lane-header"><div class="lane-title"><h3 id="title-{key}">{e(title)}</h3><span class="count" aria-label="{count} observed cards">{count}</span></div><p>{note}</p></div>{cards or f"<p class=\"empty\">{empty}</p>"}</section>')
    content = f'''{notice}{metrics}<div class="toolbar"><h2>Pull requests <small>· {len(snapshot['cards'])} observed</small></h2><nav class="lane-links" aria-label="Jump to lane">{links}</nav></div><p class="board-note">Repositories: {e(repositories)}. PR allowlist additions: {len(snapshot['scope']['included_prs'])}.<br>Recent merges: {timestamp(merges['since'])} through {timestamp(merges['until'])}, inclusive. Each lane is a current observation, not a required sequence.</p><div class="board" id="board">{''.join(board)}</div>'''
    template = TEMPLATE.read_text()
    before, separator, remainder = template.partition('<!-- SNAPSHOT START -->')
    _, end, after = remainder.partition('<!-- SNAPSHOT END -->')
    if not separator or not end:
        raise ValueError("Pilot template lacks the snapshot boundary")
    return before + separator + '\n' + content + '\n' + end + after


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
