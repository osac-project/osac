"""Validate rendered YAML before advisory scanners consume it."""

from __future__ import annotations

from pathlib import Path

import yaml
from yaml.nodes import MappingNode, Node, ScalarNode, SequenceNode


def _duplicate_keys(
    node: Node,
    source: str,
    document: int,
    loader: yaml.SafeLoader,
    visited: set[int],
) -> list[str]:
    if id(node) in visited:
        return []
    visited.add(id(node))

    issues: list[str] = []
    if isinstance(node, MappingNode):
        seen: dict[object, int] = {}
        merge_directives = 0
        for key_node, value_node in node.value:
            if key_node.tag == "tag:yaml.org,2002:merge":
                line = key_node.start_mark.line + 1
                merge_directives += 1
                if merge_directives > 1:
                    issues.append(
                        f"{source}: repeated YAML merge directive in document {document} at line {line}"
                    )
            elif isinstance(key_node, ScalarNode):
                # Compare the values PyYAML actually uses as mapping keys, so
                # alternate scalar spellings such as 1 and 01 collide.
                key = loader.construct_object(key_node, deep=True)
                line = key_node.start_mark.line + 1
                try:
                    first_line = seen.get(key)
                except TypeError:
                    # SafeLoader will report an unhashable key during the
                    # document construction below.
                    first_line = None
                if first_line is not None:
                    issues.append(
                        f"{source}: duplicate YAML key {key_node.value!r} in document {document} "
                        f"at line {line} (first at line {first_line})"
                    )
                else:
                    try:
                        seen[key] = line
                    except TypeError:
                        pass
            issues.extend(_duplicate_keys(key_node, source, document, loader, visited))
            issues.extend(_duplicate_keys(value_node, source, document, loader, visited))
    elif isinstance(node, SequenceNode):
        for child in node.value:
            issues.extend(_duplicate_keys(child, source, document, loader, visited))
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

        loader = None
        try:
            loader = yaml.SafeLoader(text)
            index = 0
            while loader.check_data():
                document = loader.get_node()
                index += 1
                if document is not None:
                    issues.extend(
                        _duplicate_keys(document, path.relative_to(root).as_posix(), index, loader, set())
                    )
                # Match the safe loader used by downstream input-counting and
                # catch constructor errors before a scanner can report CLEAN.
                loader.construct_document(document)
        except yaml.YAMLError as error:
            mark = getattr(error, "problem_mark", None)
            location = f" at line {mark.line + 1}" if mark else ""
            issues.append(f"{path.relative_to(root)}: invalid YAML{location}: {error}")
        except (OverflowError, TypeError, ValueError) as error:
            issues.append(f"{path.relative_to(root)}: invalid YAML value: {error}")
        finally:
            if loader is not None:
                loader.dispose()

    return len(files), issues
