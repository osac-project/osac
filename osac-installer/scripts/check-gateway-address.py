#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["pyyaml==6.0.2"]
# ///
"""Report instance values files that set a non-empty
service.ingress.gatewayapi.gatewayAddress (OSAC-7866).

The chart's static bridge slices and the installer-managed bridge use
identical EndpointSlice names, so the two cannot coexist: the Makefile gate
fails the install when this script prints anything.

The values lists arrive through the environment (INSTANCE_VALUES,
INSTANCE_VALUES_EXTRA), never as command-line arguments and never
interpolated into a shell command: caller-supplied lists are data, and
shell metacharacters in a file name must not execute. The install
recipes word-split and glob-expand these lists unquoted before Helm
sees them, so the checker expands the same patterns the same way - a
globbed overlay is checked like the files Helm receives. Values URLs
are reported as "values-url:<url>" lines instead of checked: Helm
downloads them itself, and a second download here could race Helm's
own, so the Makefile gate rejects the spelling outright.

The files are parsed with a real YAML parser, so every valid spelling
of the setting counts - block and flow style, quoted keys, anchors and
aliases, tags, explicit "? key" keys and values on their own line. An
unset value means YAML null/~/empty (None) or an empty string; anything
else, including empty containers, is treated as set. A file that cannot
be read or parsed fails the run (exit 1) so the Makefile gate fails
closed instead of reading a broken lookup as "no gatewayAddress
anywhere".

Run: uv run --script scripts/check-gateway-address.py   (no arguments)
"""
from __future__ import annotations

import glob
import os
import sys
from typing import Iterator

import yaml

PATH_KEYS = ("service", "ingress", "gatewayapi", "gatewayAddress")


def candidate_files() -> Iterator[str]:
    """Yield the values files Helm receives, from the exported lists.

    The recipes pass the lists to Helm unquoted, so the shell word-splits
    and glob-expands them; expand the same patterns here (sorted, like the
    shell) so a globbed overlay cannot slip past the check. A pattern that
    matches nothing stays unmatched here and fails in Helm on its own.
    Values URLs are not yielded - main() reports them for rejection.
    """
    words = os.environ.get("INSTANCE_VALUES", "").split()
    words += os.environ.get("INSTANCE_VALUES_EXTRA", "").split()
    for name in words:
        if name in ("-f", "--values"):
            continue
        if name.startswith(("http://", "https://")):
            continue
        if any(char in name for char in "*?["):
            yield from sorted(glob.glob(name))
        elif os.path.isfile(name):
            yield name


def main() -> int:
    urls = [
        word
        for word in os.environ.get("INSTANCE_VALUES", "").split()
        + os.environ.get("INSTANCE_VALUES_EXTRA", "").split()
        if word.startswith(("http://", "https://"))
    ]
    for url in urls:
        print(f"values-url:{url}")
    hits = []
    for name in candidate_files():
        try:
            with open(name, encoding="utf-8") as handle:
                doc = yaml.safe_load(handle)
        except OSError as err:
            print(f"cannot read {name}: {err}", file=sys.stderr)
            return 1
        except yaml.YAMLError as err:
            print(f"{name} is not valid YAML: {err}", file=sys.stderr)
            return 1
        node: object = doc
        for key in PATH_KEYS:
            if not isinstance(node, dict):
                node = None
                break
            node = node.get(key)
        if node is None or node == "":
            continue
        hits.append(name)
    if hits:
        print(" ".join(hits))
    return 0


if __name__ == "__main__":
    sys.exit(main())
