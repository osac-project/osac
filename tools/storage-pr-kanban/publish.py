"""Assemble the pilot in an existing site directory; never deploy or push."""

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import shutil
import sys
import tempfile

from collect import DEFAULT_SCOPE, collect_snapshot, load_scope, parse_time
from github_client import GitHubClient
from projection import SCHEMA_PATH, validate_snapshot
from render import render_snapshot

SLUG = "storage-pr-kanban"
PACKAGE_FILES = {"index.html", "data.json", "schema.json"}


def assemble_site(site_root, snapshot, *, allow_fixture=False, for_publication=False):
    if for_publication and snapshot.get("mode") != "live":
        raise ValueError("Only live public projections can enter publication")
    validate_snapshot(snapshot, allow_fixture=allow_fixture and not for_publication)
    page = render_snapshot(snapshot, allow_fixture=allow_fixture and not for_publication)
    site_root = Path(site_root)
    manifest_path = site_root / "dashboards.json"
    target = site_root / SLUG
    if site_root.is_symlink() or not site_root.is_dir() or manifest_path.is_symlink() or target.is_symlink():
        raise ValueError("Expected an existing site with ordinary manifest and pilot paths")
    manifest = json.loads(manifest_path.read_text())
    if not isinstance(manifest, list) or any(not isinstance(entry, dict) or not isinstance(entry.get("slug"), str) for entry in manifest):
        raise ValueError("Invalid existing dashboard manifest")
    if target.exists() and (not target.is_dir() or any(
            path.name not in PACKAGE_FILES or path.is_symlink() or not path.is_file()
            for path in target.iterdir())):
        raise ValueError("Pilot directory contains unexpected files; preserve them")
    fixture = snapshot["mode"] == "fixture"
    entry = {"title": "Storage PR Kanban" + (" · FICTIONAL FIXTURE" if fixture else " · pilot"),
             "description": "GitHub review requests, checks and scoped merge queues." + (" No live observations." if fixture else " Public observations and explicit unknowns."),
             "slug": SLUG}
    manifest = [item for item in manifest if item["slug"] != SLUG] + [entry]
    # Staging is outside the uploaded site; only validated projection files enter it.
    with tempfile.TemporaryDirectory(prefix="storage-kanban-", dir=site_root.parent) as temporary:
        scratch = Path(temporary)
        staged, backup = scratch / "new", scratch / "old"
        staged.mkdir()
        (staged / "index.html").write_text(page)
        (staged / "data.json").write_text(json.dumps(snapshot, indent=2) + "\n")
        shutil.copyfile(SCHEMA_PATH, staged / "schema.json")
        manifest_new = scratch / "dashboards.json"
        manifest_new.write_text(json.dumps(manifest, indent=2) + "\n")
        if target.exists():
            target.rename(backup)
        try:
            staged.rename(target)
            os.replace(manifest_new, manifest_path)
        except OSError:
            if target.exists():
                shutil.rmtree(target)
            if backup.exists():
                backup.rename(target)
            raise
    return target


def build_live_site(site_root, scope, since, until, *, client=None,
                    clock=lambda: datetime.now(timezone.utc)):
    snapshot = collect_snapshot(client if client is not None else GitHubClient(), scope, since, until, clock=clock)
    return assemble_site(site_root, snapshot, for_publication=True)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--site-root", type=Path, required=True)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--live", action="store_true")
    mode.add_argument("--fixture", type=Path)
    parser.add_argument("--allow-fixture", action="store_true")
    parser.add_argument("--scope", type=Path, default=DEFAULT_SCOPE)
    parser.add_argument("--include-pr", action="append", default=[])
    parser.add_argument("--since", type=parse_time)
    parser.add_argument("--until", type=parse_time)
    args = parser.parse_args(argv)
    try:
        if args.live:
            if not args.since or not args.until or args.allow_fixture:
                raise ValueError("Live assembly requires an explicit window and no fixture acknowledgment")
            target = build_live_site(args.site_root, load_scope(args.scope, include_prs=args.include_pr), args.since, args.until)
        else:
            if (not args.allow_fixture or os.environ.get("GITHUB_WORKFLOW") == "Publish site"
                    or args.since or args.until or args.include_pr or args.scope != DEFAULT_SCOPE):
                raise ValueError("Fixture mode requires acknowledgment and is not a publication mode")
            snapshot = json.loads(args.fixture.read_text())
            if not isinstance(snapshot, dict) or snapshot.get("mode") != "fixture":
                raise ValueError("The fixture path only accepts an explicitly fictional projection")
            target = assemble_site(args.site_root, snapshot, allow_fixture=True)
        print(f"Assembled {target.name}; other dashboard files preserved.")
        return 0
    except (ValueError, OSError, TypeError, KeyError):
        print("Storage kanban unavailable or rejected; existing dashboards preserved. No raw API diagnostics exported.", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
