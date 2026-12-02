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
shell metacharacters in a file name must not execute. The checker
mirrors everything Helm's side does to these lists before it reads
them: the recipes word-split and glob-expand them unquoted, Helm's
flag parser accepts the attached spellings (-f=x, --values=x) and
splits every value on commas, and Helm downloads values URLs itself -
a second download here could race Helm's own, so URLs are reported as
"values-url:<url>" lines and the Makefile gate rejects the spelling
outright.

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

import csv
import glob
import os
import shlex
import sys
from typing import Iterator

import yaml

PATH_KEYS = ("service", "ingress", "gatewayapi", "gatewayAddress")


def make_version() -> tuple[int, int]:
    """Return GNU Make's major.minor version as a comparable pair.

    GNU Make only started passing exported variables to $(shell ...) calls
    in 4.4; on older makes this checker would see empty values lists and
    wrongly report success. Reported through the "make-version:" marker.
    """
    parts = os.environ.get("MAKE_VERSION", "").split(".")[:2]
    try:
        major, minor = (int(part) for part in parts)
    except ValueError:
        return (0, 0)
    return (major, minor)


def split_csv(value: str) -> list[str]:
    """Split a values-file argument the way Helm's string-slice flag does.

    Helm decodes -f/--values values as CSV, so a quoted field keeps its
    commas: -f '"site,blue.yaml"' is one file. Fall back to the whole
    value when it is not decodable CSV.
    """
    try:
        return next(csv.reader([value]))
    except csv.Error:
        return [value]


def values_pieces() -> Iterator[str]:
    """Yield every values-file argument piece Helm receives.

    The recipes pass the lists to Helm unquoted, so the shell word-splits
    them with quote removal first; split the same way here (shlex, with a
    plain whitespace fallback when the quotes do not balance - the recipe
    shell would mangle those too, and Helm fails on its own). The shell
    then glob-expands the words; expand the same patterns here (sorted,
    like the shell) so a globbed overlay cannot slip past the check.
    Helm's flag parser accepts every attached spelling of the values flag
    (-f=x, -fx, --values=x) and, being a string-slice flag, decodes every
    value as CSV (commas split, quoted fields keep theirs) - mirror all
    of them. An attached value is not
    shell-globbed (the pattern would have to match the whole word
    including the flag), so it is not globbed here either. A glob pattern
    that matches nothing stays unmatched here and fails in Helm on its
    own.
    """
    combined = " ".join(
        [os.environ.get("INSTANCE_VALUES", ""), os.environ.get("INSTANCE_VALUES_EXTRA", "")]
    )
    try:
        words = shlex.split(combined)
    except ValueError:
        words = combined.split()
    for word in words:
        if word in ("-f", "--values"):
            continue
        attached = None
        for prefix in ("-f=", "--values=", "-f"):
            if word.startswith(prefix):
                attached = word[len(prefix) :]
                break
        if attached is not None:
            candidates = [attached]
        elif any(char in word for char in "*?[") and glob.glob(word):
            candidates = sorted(glob.glob(word))
        else:
            candidates = [word]
        for candidate in candidates:
            yield from split_csv(candidate)


def main() -> int:
    if make_version() < (4, 4):
        print(f"make-version:{os.environ.get('MAKE_VERSION') or 'unknown'}")
        return 0
    pieces = list(values_pieces())
    urls = [piece for piece in pieces if piece.startswith(("http://", "https://"))]
    for url in urls:
        print(f"values-url:{url}")
    hits = []
    for name in pieces:
        # A word that is not an existing file - an unmatched glob pattern,
        # a stray flag - reaches Helm unchanged and fails there on its own.
        if not os.path.isfile(name):
            continue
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
