#!/usr/bin/env python3
"""Generate index.html and legacy dashboard redirects for the GitHub Pages site."""

import argparse
import glob
import html
import os
import re
import sys

DASHBOARDS_BASE_URL = "https://osac-project.github.io/osac-dashboards"
LEGACY_DASHBOARD_SLUGS = (
    "pr-dashboard",
    "storage-pr-dashboard",
    "connectivity-pr-dashboard",
)


def parse_frontmatter(path):
    """Extract key-value pairs from a YAML frontmatter block (``---`` delimited).

    Given a file like::

        ---
        marp: true
        title: AI-Assisted SDLC
        description: How OSAC uses Claude Code
        ---

    Returns ``{"marp": "true", "title": "AI-Assisted SDLC",
    "description": "How OSAC uses Claude Code"}``.
    """
    with open(path) as f:
        text = f.read()
    block = re.match(r"^---\s*\n(.*?)\n---", text, re.DOTALL)
    if not block:
        if text.startswith("---"):
            raise ValueError("has an unclosed frontmatter block")
        return {}
    fields = {}
    for line in block.group(1).splitlines():
        kv = re.match(r"^(\w[\w-]*):\s*(.+)$", line)
        if kv:
            value = kv.group(2).strip()
            if len(value) >= 2 and value[0] == value[-1] and value[0] in ('"', "'"):
                value = value[1:-1]
            fields[kv.group(1)] = value
    return fields


def card_html(href, title, description):
    return (
        f'    <a class="card" href="{html.escape(href)}">\n'
        f"      <h2>{html.escape(title)}</h2>\n"
        f"      <p>{html.escape(description)}</p>\n"
        f"    </a>"
    )


def redirect_html(target_url):
    escaped = html.escape(target_url, quote=True)
    return (
        "<!DOCTYPE html>\n"
        '<html lang="en">\n'
        "<head>\n"
        '  <meta charset="utf-8">\n'
        f'  <meta http-equiv="refresh" content="0; url={escaped}">\n'
        f'  <link rel="canonical" href="{escaped}">\n'
        "  <title>Moved to OSAC Dashboards</title>\n"
        "</head>\n"
        "<body>\n"
        f'  <p>This dashboard has moved to <a href="{escaped}">{escaped}</a>.</p>\n'
        "</body>\n"
        "</html>\n"
    )


def write_dashboard_redirects(redirects_dir):
    for slug in LEGACY_DASHBOARD_SLUGS:
        target_dir = os.path.join(redirects_dir, slug)
        os.makedirs(target_dir, exist_ok=True)
        target_url = f"{DASHBOARDS_BASE_URL}/{slug}/"
        with open(os.path.join(target_dir, "index.html"), "w") as f:
            f.write(redirect_html(target_url))


def main():
    parser = argparse.ArgumentParser(
        description="Generate index.html and optional legacy dashboard redirects."
    )
    parser.add_argument("presentations_dir", nargs="?", default="presentations")
    parser.add_argument("output_path", nargs="?", default="index.html")
    parser.add_argument(
        "--redirects-dir",
        help="Write static HTML redirects for legacy dashboard URLs under this directory",
    )
    args = parser.parse_args()
    presentations_dir = args.presentations_dir
    output_path = args.output_path

    cards = []
    for md in sorted(glob.glob(os.path.join(presentations_dir, "*.md"))):
        try:
            fm = parse_frontmatter(md)
        except ValueError as error:
            print(f"error: {md} {error}", file=sys.stderr)
            sys.exit(1)
        if fm.get("marp") != "true":
            continue
        slug = os.path.splitext(os.path.basename(md))[0]
        missing = [k for k in ("title", "description") if not fm.get(k)]
        if missing:
            print(f"error: {md} is missing frontmatter: {', '.join(missing)}", file=sys.stderr)
            sys.exit(1)
        title = fm["title"]
        description = fm["description"]
        cards.append(card_html(f"presentations/{slug}.html", title, description))

    if not cards:
        print("warning: no presentations found", file=sys.stderr)

    page = f"""\
<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>OSAC</title>
  <link href="https://fonts.googleapis.com/css2?family=Red+Hat+Display:wght@400;700&family=Red+Hat+Text:wght@400;500&display=swap" rel="stylesheet">
  <style>
    * {{ margin: 0; padding: 0; box-sizing: border-box; }}
    body {{
      font-family: 'Red Hat Text', sans-serif;
      background: #f2f2f2;
      color: #151515;
      min-height: 100vh;
    }}
    header {{
      background: #151515;
      border-top: 4px solid #ee0000;
      padding: 32px 40px;
    }}
    header h1 {{
      font-family: 'Red Hat Display', sans-serif;
      color: #fff;
      font-size: 1.8em;
      font-weight: 700;
    }}
    header p {{
      color: #a0a0a0;
      margin-top: 6px;
      font-size: 0.95em;
    }}
    .cards {{
      max-width: 900px;
      margin: 40px auto;
      padding: 0 24px;
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
      gap: 20px;
    }}
    .card {{
      background: #fff;
      border-radius: 8px;
      padding: 28px 24px;
      text-decoration: none;
      color: inherit;
      border: 1px solid #e0e0e0;
      transition: box-shadow 0.15s, border-color 0.15s;
    }}
    .card:hover {{
      border-color: #ee0000;
      box-shadow: 0 4px 12px rgba(0,0,0,0.08);
    }}
    .card h2 {{
      font-family: 'Red Hat Display', sans-serif;
      font-size: 1.2em;
      margin-bottom: 8px;
      color: #ee0000;
    }}
    .card p {{
      font-size: 0.9em;
      color: #4d4d4d;
      line-height: 1.5;
    }}
    .section-title {{
      max-width: 900px;
      margin: 40px auto 12px;
      padding: 0 24px;
      font-family: 'Red Hat Display', sans-serif;
      font-size: 0.85em;
      text-transform: uppercase;
      letter-spacing: 2px;
      color: #707070;
    }}
  </style>
</head>
<body>
  <header>
    <h1>OSAC</h1>
    <p>Developer tools and presentations</p>
  </header>

  <div class="section-title">Tools</div>
  <div class="cards" id="tools-cards">
{card_html(f"{DASHBOARDS_BASE_URL}/", "OSAC Dashboards", "Pull request dashboards for OSAC working groups (hosted in osac-project/osac-dashboards).")}
  </div>

  <div class="section-title">Presentations</div>
  <div class="cards">
{"".join(chr(10) + c for c in cards)}
  </div>
</body>
</html>
"""

    with open(output_path, "w") as f:
        f.write(page)
    if args.redirects_dir:
        write_dashboard_redirects(args.redirects_dir)
    print(f"wrote {output_path} with {len(cards)} presentation(s)")


if __name__ == "__main__":
    main()
