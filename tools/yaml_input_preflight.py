"""Validate rendered YAML before advisory scanners consume it."""

from __future__ import annotations

from pathlib import Path

import yaml
from yaml.nodes import MappingNode, Node, ScalarNode, SequenceNode


def _duplicate_keys(node: Node, source: str, document: int, visited: set[int]) -> list[str]:
    if id(node) in visited:
        return []
    visited.add(id(node))

    issues: list[str] = []
    if isinstance(node, MappingNode):
        seen: dict[tuple[str, str], int] = {}
        for key_node, value_node in node.value:
            if key_node.tag != "tag:yaml.org,2002:merge" and isinstance(key_node, ScalarNode):
                key = (key_node.tag, key_node.value)
                line = key_node.start_mark.line + 1
                if key in seen:
                    issues.append(
                        f"{source}: duplicate YAML key {key_node.value!r} in document {document} "
                        f"at line {line} (first at line {seen[key]})"
                    )
                else:
                    seen[key] = line
            issues.extend(_duplicate_keys(key_node, source, document, visited))
            issues.extend(_duplicate_keys(value_node, source, document, visited))
    elif isinstance(node, SequenceNode):
        for child in node.value:
            issues.extend(_duplicate_keys(child, source, document, visited))
    return issues


def preflight_manifest_tree(root: Path) -> tuple[int, list[str]]:
    """Return the YAML file count and diagnostics for unreadable, malformed, or duplicate-key input."""
    if not root.is_dir():
        return 0, [f"manifest directory is missing: {root}"]

    files = sorted(
        path for path in root.rglob("*") if path.is_file() and path.suffix.lower() in {".yaml", ".yml", ".json"}
    )
    issues: list[str] = []
    for path in files:
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeError) as error:
            issues.append(f"{path.relative_to(root)}: could not read YAML input: {error}")
            continue

        try:
            documents = list(yaml.compose_all(text, Loader=yaml.SafeLoader))
            for index, document in enumerate(documents, start=1):
                if document is not None:
                    issues.extend(
                        _duplicate_keys(document, path.relative_to(root).as_posix(), index, set())
                    )
            # Match the safe loader used by downstream input-counting and catch
            # constructor errors before a scanner can report a partial CLEAN.
            list(yaml.safe_load_all(text))
        except yaml.YAMLError as error:
            mark = getattr(error, "problem_mark", None)
            location = f" at line {mark.line + 1}" if mark else ""
            issues.append(f"{path.relative_to(root)}: invalid YAML{location}: {error}")

    return len(files), issues
