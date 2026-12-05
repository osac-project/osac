#!/usr/bin/env python3
"""Derive a Kind config from the CaaS base config and add one hostPath mount."""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

import yaml


def with_extra_mount(config: dict[str, object], host_path: str, node_path: str) -> dict[str, object]:
    """Return a copy of the Kind config with the mount on the first node."""
    nodes = config.get("nodes")
    if not isinstance(nodes, list) or not nodes:
        raise SystemExit("Kind config must declare at least one node")

    first = nodes[0]
    if not isinstance(first, dict):
        raise SystemExit("Kind config node entry must be an object")

    next_config = dict(config)
    next_nodes = list(nodes)
    next_node = dict(first)
    mounts = list(next_node.get("extraMounts") or [])
    mounts.append({"hostPath": host_path, "containerPath": node_path})
    next_node["extraMounts"] = mounts
    next_nodes[0] = next_node
    next_config["nodes"] = next_nodes
    return next_config


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base_config", type=Path)
    parser.add_argument("host_path")
    parser.add_argument("node_path")
    parser.add_argument("output", type=Path)
    args = parser.parse_args(argv)

    loaded = yaml.safe_load(args.base_config.read_text(encoding="utf-8"))
    if not isinstance(loaded, dict):
        raise SystemExit("Kind config must be a YAML object")

    rendered = with_extra_mount(loaded, args.host_path, args.node_path)
    args.output.write_text(
        yaml.safe_dump(rendered, sort_keys=False),
        encoding="utf-8",
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
