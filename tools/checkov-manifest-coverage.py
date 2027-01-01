"""Run inside the pinned Checkov image and verify source coverage before scanning."""

import json
import os
import sys
from collections import Counter, defaultdict
from copy import deepcopy
from pathlib import Path

import yaml
from checkov.kubernetes.graph_builder.local_graph import KubernetesLocalGraph
from checkov.kubernetes.kubernetes_graph_flags import K8sGraphFlags
from checkov.kubernetes.kubernetes_utils import (
    PARENT_RESOURCE_ID_KEY_NAME,
    PARENT_RESOURCE_KEY_NAME,
    create_definitions,
    get_resource_id,
)


def identity(path: str, document: object) -> tuple[str, str, str, str, str, str]:
    if not isinstance(document, dict):
        raise ValueError("expected a Kubernetes mapping")
    api_version = document.get("apiVersion")
    kind = document.get("kind")
    if not isinstance(api_version, str) or not api_version or not isinstance(kind, str) or not kind:
        raise ValueError("missing Kubernetes apiVersion or kind")
    metadata = document.get("metadata", {})
    if not isinstance(metadata, dict):
        raise ValueError("expected a metadata mapping")
    return (
        path, api_version, kind, str(metadata.get("namespace", "")),
        str(metadata.get("name", "")), str(metadata.get("generateName", "")),
    )


def coverage(root: Path) -> dict[str, object]:
    expected = Counter()
    rejected = []
    for path in sorted(root.rglob("*")):
        if path.suffix not in {".yaml", ".yml", ".json"} or not path.is_file():
            continue
        name = path.relative_to(root).as_posix()
        try:
            with path.open(encoding="utf-8") as handle:
                for document in yaml.safe_load_all(handle):
                    if document is not None:
                        expected[identity(name, document)] += 1
        except yaml.YAMLError as error:
            mark = getattr(error, "problem_mark", None)
            location = f" at line {mark.line + 1}" if mark else ""
            rejected.append(f"{name}: invalid YAML{location}")
        except (OSError, ValueError) as error:
            rejected.append(f"{name}: {error}")

    # The Kubernetes runner uses the same loader before adding synthetic
    # resources such as the Pod represented by a Deployment template.
    definitions, _ = create_definitions(str(root))
    loaded = Counter(
        identity(Path(path).relative_to(root).as_posix(), doc)
        for path, documents in definitions.items()
        for doc in documents
    )

    # Match the Kubernetes runner's List expansion before asking the same
    # pinned graph builder which source resources survived its graph filters.
    graph_definitions = deepcopy(definitions)
    unsupported = []
    graph_expected = Counter()
    graph_details = defaultdict(list)
    for path, documents in graph_definitions.items():
        relative_path = Path(path).relative_to(root).as_posix()
        for document in documents[:]:
            if document.get("kind") != "List":
                continue
            items = document.get("items", [])
            if not isinstance(items, list) or not items:
                unsupported.append({"file": relative_path, "kind": "List", "reason": "empty or invalid List"})
            documents.extend(item for item in items if item)
            documents.remove(document)

        for document in documents:
            kind = document.get("kind")
            if kind == "Kustomization":
                unsupported.append({
                    "file": relative_path,
                    "kind": kind,
                    "reason": "the Kubernetes runner skips Kustomization resources",
                })
                continue
            resource_id = get_resource_id(document)
            key = (relative_path, resource_id)
            graph_expected[key] += 1
            graph_details[key].append({
                "file": relative_path,
                "apiVersion": document.get("apiVersion"),
                "kind": kind,
                "resourceId": resource_id,
                "metadataName": (document.get("metadata") or {}).get("name"),
            })

    graph = KubernetesLocalGraph(graph_definitions)
    graph.build_graph(render_variables=False, graph_flags=K8sGraphFlags())
    graph_actual = Counter(
        (Path(vertex.path).relative_to(root).as_posix(), vertex.id)
        for vertex in graph.vertices
        if not any(key in vertex.config for key in (PARENT_RESOURCE_KEY_NAME, PARENT_RESOURCE_ID_KEY_NAME))
    )
    graph_matched = graph_expected & graph_actual
    graph_missing = []
    for key, count in (graph_expected - graph_actual).items():
        for detail in graph_details[key][:count]:
            if not key[1]:
                detail["reason"] = "no Checkov resource ID can be derived from metadata.name or metadata.labels"
            elif detail["kind"] != "Pod" and not detail["metadataName"]:
                detail["reason"] = "Checkov graph filtering requires metadata.name for non-Pod resources"
            else:
                detail["reason"] = "source resource root is absent after Checkov graph filtering"
            graph_missing.append(detail)

    return {
        "expected": sum(expected.values()),
        "matched": sum((expected & loaded).values()),
        "missing": sorted((expected - loaded).elements()),
        "unexpected": sorted((loaded - expected).elements()),
        "rejected": rejected,
        "graph_expected": sum(graph_expected.values()),
        "graph_matched": sum(graph_matched.values()),
        "graph_resource_count": len(graph.vertices),
        "graph_missing": graph_missing,
        "unsupported": unsupported,
    }


if __name__ == "__main__":
    root = Path(sys.argv[1])
    print("OSAC_CHECKOV_COVERAGE=" + json.dumps(coverage(root)), flush=True)
    os.execvp("checkov", [
        "checkov", "--framework", "kubernetes", "--directory", str(root), "--output", "json",
    ])
