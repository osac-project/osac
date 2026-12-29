#!/usr/bin/env python3
"""Attach the AgentlessNet fixture hostPath to the networking execution group."""

from __future__ import annotations

import argparse
import json
import sys

import yaml


def attach_hostpath(groups: list[object], group_name: str, node_path: str, job_path: str) -> list[object]:
    """Return execution groups with the fixture volume mounted on the networking worker."""
    updated: list[object] = []
    found = False

    for group in groups:
        if not isinstance(group, dict) or group.get("name") != group_name:
            updated.append(group)
            continue

        found = True
        next_group = dict(group)
        spec = yaml.safe_load(next_group["pod_spec_override"])
        container = spec["spec"]["containers"][0]
        mounts = list(container.get("volumeMounts") or [])
        mounts.append({"name": "agentless-net-fixture", "mountPath": job_path})
        container["volumeMounts"] = mounts
        volumes = list(spec["spec"].get("volumes") or [])
        volumes.append(
            {
                "name": "agentless-net-fixture",
                "hostPath": {"path": node_path, "type": "Directory"},
            }
        )
        spec["spec"]["volumes"] = volumes
        next_group["pod_spec_override"] = yaml.safe_dump(spec, sort_keys=False)
        updated.append(next_group)

    if not found:
        raise SystemExit(f"missing execution group {group_name}")

    return updated


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("group_name")
    parser.add_argument("node_path")
    parser.add_argument("job_path")
    args = parser.parse_args(argv)

    groups = json.load(sys.stdin)
    if not isinstance(groups, list):
        raise SystemExit("execution groups must be a JSON array")

    json.dump(attach_hostpath(groups, args.group_name, args.node_path, args.job_path), sys.stdout)
    return 0


if __name__ == "__main__":
    sys.exit(main())
