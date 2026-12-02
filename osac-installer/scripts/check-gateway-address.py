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
shell metacharacters in a file name must not execute.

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

import os
import sys

import yaml

PATH_KEYS = ("service", "ingress", "gatewayapi", "gatewayAddress")


def main() -> int:
    files = os.environ.get("INSTANCE_VALUES", "").split()
    files += os.environ.get("INSTANCE_VALUES_EXTRA", "").split()
    hits = []
    for name in files:
        if name in ("-f", "--values") or not os.path.isfile(name):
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
